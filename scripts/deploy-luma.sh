#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
# Registry host/namespace and credentials come from the active Luma Control context.
exec luma build local . --workflow-app codex-gitea --platform linux/amd64 --timeout 3000 "$@"
