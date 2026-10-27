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
LOGKB_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
DIST_DIR="${LOGKB_ROOT}/dist"
VERSION="1.0.0"
TARGET_NAME="logkb-v${VERSION}-linux-amd64"
STAGE_DIR="${DIST_DIR}/${TARGET_NAME}"

log_message "==> Packaging logkb release ${VERSION}..."
rm -rf "${STAGE_DIR}" "${DIST_DIR}/${TARGET_NAME}.tar.gz"
mkdir -p "${STAGE_DIR}/bin" "${STAGE_DIR}/configs" "${STAGE_DIR}/schemas" "${STAGE_DIR}/prompts" "${STAGE_DIR}/docs"

# 1. Build binary
log_message "==> Compiling static binary..."
cd "${LOGKB_ROOT}"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o "${STAGE_DIR}/bin/logkb" ./cmd/logkb

# 2. Copy assets
log_message "==> Copying configs, schemas, prompts, and docs..."
cp "${LOGKB_ROOT}/configs/"*.json "${STAGE_DIR}/configs/"
cp "${LOGKB_ROOT}/schemas/"*.json "${STAGE_DIR}/schemas/"
cp "${LOGKB_ROOT}/prompts/"*.txt "${STAGE_DIR}/prompts/"
cp "${LOGKB_ROOT}/docs/"*.md "${STAGE_DIR}/docs/"

# 3. Create tar.gz archive
log_message "==> Creating distribution archive..."
cd "${DIST_DIR}"
tar -czvf "${TARGET_NAME}.tar.gz" "${TARGET_NAME}"

# 4. Generate SHA-256 checksum
sha256sum "${TARGET_NAME}.tar.gz" > "${TARGET_NAME}.tar.gz.sha256"

log_message "==> Package created successfully:"
log_message "    Archive:  ${DIST_DIR}/${TARGET_NAME}.tar.gz"
log_message "    Checksum: $(cat "${DIST_DIR}/${TARGET_NAME}.tar.gz.sha256")"
