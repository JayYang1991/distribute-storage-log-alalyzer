#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"

echo "==> Building logkb..."
cd "${ROOT_DIR}"
go build -v -o "${ROOT_DIR}/../../bin/logkb" ./cmd/logkb
echo "==> Successfully built logkb binary at bin/logkb"

echo "==> Running logkb tests..."
go test -v ./...
echo "==> All tests passed!"
