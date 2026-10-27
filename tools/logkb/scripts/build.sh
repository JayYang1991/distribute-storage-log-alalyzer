#!/usr/bin/env bash

# Timestamp human messages only; keep captured values and generated files raw.
log_message() {
    local console_message console_line
    console_message=$(builtin echo "$@")
    while IFS= read -r console_line; do
        builtin printf '[%s] %s\n' "$(date -u '+%Y-%m-%dT%H:%M:%SZ')" "$console_line"
    done <<< "$console_message"
}
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"

log_message "==> Building logkb..."
cd "${ROOT_DIR}"
go build -v -o "${ROOT_DIR}/../../bin/logkb" ./cmd/logkb
log_message "==> Successfully built logkb binary at bin/logkb"

log_message "==> Running logkb tests..."
go test -v ./...
log_message "==> All tests passed!"
