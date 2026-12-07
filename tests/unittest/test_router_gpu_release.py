"""覆盖实际托管 worker 的休眠、结果保留和按需启动。"""

from __future__ import annotations

import asyncio
from pathlib import Path

import httpx
import pytest

from mineru.kit.router import RouterSettings, create_app
from test_router_cascade import HTML, _check_download, _submit, _terminal

_RELEASE = "/v1/admin/gpu/release"


def test_gpu_release_preserves_results_and_uses_a_new_worker(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    """Flash 用真实解析和进程退出覆盖完整协议，显存测量留给 NVIDIA 测试。"""
    config = tmp_path / "config.yaml"
    config.write_text("{}\n", encoding="utf-8")
    monkeypatch.setenv("MINERU_CONFIG", str(config))
    monkeypatch.setenv("MINERU_API_ENABLE_FASTAPI_DOCS", "0")
    monkeypatch.setenv("CI", "1")

    async def scenario() -> None:
        app = create_app(
            RouterSettings(
                local_gpus="inherit",
                worker_tier="flash",
                enable_gpu_release=True,
                worker_refresh_interval_seconds=0.1,
                worker_startup_timeout_seconds=30,
            )
        )
        async with app.router.lifespan_context(app):
            async with httpx.AsyncClient(transport=httpx.ASGITransport(app=app), base_url="http://router") as client:
                (worker,) = app.state.worker_pool.workers
                local = worker.local_worker
                assert local.process is not None
                old_process = local.process

                task = await _submit(client, filename="warm.html")
                refused = await client.post(_RELEASE)
                assert refused.status_code == 409, refused.text
                assert local.process is old_process
                link = task["files"][0]["upload"]
                uploaded = await client.put(link["url"], headers=link["headers"], content=HTML)
                assert uploaded.status_code == 200, uploaded.text
                completed = await _terminal(client, task, timeout=30)
                assert completed["status"] == "completed", completed
                await _check_download(client, completed)

                async with asyncio.timeout(10):
                    while (released := await client.post(_RELEASE)).status_code == 409:
                        await asyncio.sleep(0.02)
                assert released.status_code == 204, released.text
                assert old_process.poll() is not None and local.process is None
                assert (await client.post(_RELEASE)).status_code == 204

                await asyncio.sleep(0.35)
                health = await client.get("/v1/health")
                assert health.status_code == 200 and health.json()["gpu_worker"] == "suspended"
                assert (await client.get("/v1/tiers")).status_code == 200
                assert (await _terminal(client, task))["status"] == "completed"
                await _check_download(client, completed)
                content = completed["files"][0]["result_url"]
                metadata = await client.get(content.removesuffix("/content"))
                assert metadata.status_code == 200 and metadata.json()["purpose"] == "parse_output"
                assert local.process is None

                # 并发缓存命中走日常 Tasks 入口，只启动一个新 worker。
                generation = worker.generation
                start = local.start
                starts = 0

                async def count_start(http: httpx.AsyncClient) -> None:
                    nonlocal starts
                    starts += 1
                    await start(http)

                monkeypatch.setattr(local, "start", count_start)
                first, second = await asyncio.gather(
                    _submit(client, filename="cold-one.html"), _submit(client, filename="cold-two.html")
                )
                assert starts == 1 and worker.generation == generation
                assert local.process is not None and local.process.pid != old_process.pid
                for submitted in (first, second):
                    await _check_download(client, await _terminal(client, submitted, timeout=30))
                await _check_download(client, completed)

    asyncio.run(scenario())
