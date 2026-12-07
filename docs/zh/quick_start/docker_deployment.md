# Docker 部署（MinerU 4.x / NVIDIA）

通用 Docker 面向 Linux NVIDIA 环境（Windows 使用 WSL2）。Apple Silicon 使用 macOS 原生安装；此 Docker 流程不提供 MPS 加速。非 NVIDIA 设备的 Docker 部署方案待更新，期间可参考[旧平台指南](../usage/compatibility.md)，其专用 Docker 保持 `mineru<4`。

## 构建镜像

在包含本次 4.x Dockerfile 的仓库根目录执行：

```bash
docker build -t mineru:4 -f docker/china/Dockerfile .
```

基础镜像保留 vLLM 0.21.0，Dockerfile 安装 `mineru[torch]>=4.0,<5`，复用基础镜像中的 vLLM。默认镜像使用 CUDA 13.0；需要 CUDA 12.9 时启用文件中注释的 `v0.21.0-cu129` 基础镜像，并确保主机驱动支持所选运行时。

镜像本身不包含模型权重。容器启动时，入口脚本先校验挂载目录中的模型仓库；Torch 小模型或 vLLM 原始权重缺失、不完整时才执行下载，然后启动指定服务。运行时固定 `MINERU_MODEL_SMALL_BACKEND=torch`、`MINERU_MODEL_VLM_ENGINE=vllm`。国内 Dockerfile 使用 ModelScope，国际版本使用 Hugging Face。

### 镜像版本来源与确认

默认正式版阶段从包索引安装 `mineru[torch]>=4.0,<5`，重建同一镜像 tag 时可能装到不同的 4.x 版本。需要打包当前 checkout 时，可以用中国版 Dockerfile 的 `source` 阶段。

| 路径 | 版本来源 | 适用场景 |
| --- | --- | --- |
| 正式版镜像（`docker/global/Dockerfile`、`docker/china/Dockerfile`） | 包索引区间 `mineru[torch]>=4.0,<5` | 生产部署 |
| 源码镜像（`docker/china/Dockerfile --target source`） | 构建时的工作树 | 部署包含本地改动的版本 |
| 源码调试容器（正式版镜像 + 挂载 checkout） | 你的工作副本 / 提交 | 验证开发分支、调试、复现补丁 |

先构建区间版本镜像，再读取实际安装版本并添加相应 tag。镜像 tag 本身不固定 pip 的依赖选择：

```bash
docker build -t mineru:4 -f docker/china/Dockerfile .
MINERU_IMAGE_VERSION=$(docker run --rm mineru:4 python3 -c 'from mineru.version import __version__; print(__version__)')
docker tag mineru:4 "mineru:${MINERU_IMAGE_VERSION}"
```

需要固定 MinerU 版本时，在所用 Dockerfile 的安装行将 `mineru[torch]>=4.0,<5` 改为经过验证的精确版本，例如 `mineru[torch]==4.1.2`，然后重新构建并核对安装版本。完整可复现构建还需要固定基础镜像 digest 和依赖解析结果。

要测试特定源码版本，先构建正式版镜像，再在**源码调试容器**内安装 checkout。它依赖宿主机挂载，不可分发：

```bash
docker run --gpus all --shm-size 32g --ipc=host -it \
  -v "$PWD":/src mineru:4 /bin/bash -c \
  "python3 -m pip install -e '/src[torch]' && mineru-kit parse /src/document.pdf -o /src/document.md"
```

构建可分发的源码镜像，tag 可以记录提交 SHA：

```bash
docker build --target source -t "mineru:$(git rev-parse --short HEAD)" -f docker/china/Dockerfile .
```

替换安装包为其他源码版本后，重新确认缓存中的模型是否仍满足要求：`mineru-kit models verify --tier standard --small-backend torch --vlm-engine vllm` 在模型文件不完整时以非零退出码失败。`verify` 是文件检查，不是推理验收。

## 交互式容器

```bash
docker run --gpus all --shm-size 32g --ipc=host \
  -p 7860:7860 -p 8000:8000 -p 8002:8002 -p 30000:30000 \
  -it mineru:4 /bin/bash
```

容器内启动 WebUI：

```bash
mineru-kit webui --server-name 0.0.0.0 --server-port 7860
```

## Docker Compose

以下命令使用同一仓库中的 Compose 配置和本地构建的 `mineru:4`。按需要选择一个服务 profile；同时启动多个模型服务时需规划显存和 GPU 分配。

```bash
docker compose -f docker/compose.yaml --profile webui up -d
docker compose -f docker/compose.yaml --profile api up -d
docker compose -f docker/compose.yaml --profile router up -d
docker compose -f docker/compose.yaml --profile openai-server up -d
```

| Profile | 地址 / 健康检查 | 用途 |
| --- | --- | --- |
| `webui` | `http://127.0.0.1:7860` | 文档解析界面，服务名 `mineru-webui` |
| `api` | `http://127.0.0.1:8000/v1/health` | V1 文档解析 API |
| `gpu-release` | `http://127.0.0.1:8000/v1/health` | 从当前源码构建，可手动释放本地解析 worker 的显存 |
| `router` | `http://127.0.0.1:8002/v1/health` | 多服务 / 多 GPU V1 入口 |
| `openai-server` | `http://127.0.0.1:30000/health` | OpenAI 兼容 VLM 推理，不是文档解析 API |

检查配置与日志：

```bash
docker compose -f docker/compose.yaml --profile webui config
docker compose -f docker/compose.yaml logs mineru-webui
```

从旧 Compose 升级时，将 `gradio` profile 改为 `webui`，服务名改为 `mineru-webui`。容器挂载目录、GPU `device_ids` 和端口按部署环境调整。更多接口用法见[SDK 与 API](../usage/sdk_api.md)。

Compose 将 MinerU 4 配置和模型持久化到 `docker/model-cache/mineru`（容器内 `/root/.mineru`），同时保留 ModelScope、Hugging Face 缓存。旧的 `/root/mineru.json` 挂载已不再使用。Compose 会保留镜像入口，因此模型校验与同步会在所选服务命令之前执行。

### 手动释放本地解析 worker 的显存

从仓库根目录构建并运行 `gpu-release` profile。它使用 `docker/china/Dockerfile` 的 `source` 阶段，将当前工作树安装到 `mineru:local`。它和 `api` profile 共用宿主机 8000 端口，同一时间运行其中一个。`mineru-cli` 继续访问 `http://127.0.0.1:8000`。

```bash
docker compose -f docker/compose.yaml --profile gpu-release up -d --build

mineru-cli release-gpu --backend local --api-url http://127.0.0.1:8000
curl -fsS http://127.0.0.1:8000/v1/health
nvidia-smi
```

`release-gpu` 可以沿用已保存的本地 API 地址。此接口仅在启用 `--enable-gpu-release` 时开放，无需管理 Key。也可以用 `curl -fsS -X POST http://127.0.0.1:8000/v1/admin/gpu/release` 直接调用。Compose 默认绑定宿主机回环地址，局域网客户端可将端口映射中的 `127.0.0.1` 换成宿主机的局域网 IP。

有待上传、排队或执行中的任务时返回 `409`。空闲时返回 `204`，此时托管进程已退出，健康检查仍可访问，已完成结果在原保留期内仍可下载。下一次 `POST /v1/tasks` 自动启动 worker，首次推理需要重新加载模型。管理接口只控制这个 Router 托管的解析进程。结果保留在常驻 Router 的临时目录，重建容器会结束这些任务和结果的可访问期。
