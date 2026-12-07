#!/usr/bin/env bash
set -euo pipefail

PROJECT_ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
cd -- "$PROJECT_ROOT"

# Read the version without importing MinerU or installing its dependencies on the host.
VERSION=$(python3 -c 'from runpy import run_path; print(run_path("mineru/version.py")["__version__"])')
if [[ ! "$VERSION" =~ ^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$ ]]; then
    printf 'MinerU version is not a valid Docker tag: %s\n' "$VERSION" >&2
    exit 1
fi

IMAGE="registry.kaihang.net:10000/ai-agent/mineru:$VERSION"
exec docker build --target source -f docker/china/Dockerfile -t "$IMAGE" .
