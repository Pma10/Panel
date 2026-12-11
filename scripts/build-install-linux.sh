#!/usr/bin/env bash
# Build Go locally, run the test suite, then install/update through systemd.
set -Eeuo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
command -v go >/dev/null || { echo "Install Go 1.24 or newer first." >&2; exit 1; }
command -v sudo >/dev/null || { echo "sudo is required for the systemd installation." >&2; exit 1; }

echo "[1/4] Static checks"
go vet ./...
echo "[2/4] Go unit and integration tests"
go test -count=1 -timeout=180s ./...
echo "[3/4] Single binary build"
build_dir="$(mktemp -d)"
trap 'rm -rf "$build_dir"' EXIT
version="$(git -C "$(dirname "$0")/.." describe --tags --always --dirty 2>/dev/null || echo dev)"
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=$version" -o "$build_dir/panel" .
"$build_dir/panel" --version

echo "[4/4] systemd install or safe update"
if sudo test -x /opt/panel/panel; then
  sudo bash scripts/panelctl-linux.sh update-local "$build_dir/panel"
else
  sudo bash scripts/panelctl-linux.sh install-local "$build_dir/panel"
fi
