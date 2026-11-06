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

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
export GOCACHE="${GOCACHE:-$repo_root/.gocache}"
mkdir -p "$GOCACHE"
logkb_root="$repo_root/tools/logkb"
logkb_version="${LOGKB_VERSION:-$(git -C "$repo_root" describe --tags --always --dirty 2>/dev/null || echo "v1.0.0")}"
logkb_output="$repo_root/dist/logkb"

log_message "==> Running unit tests for LogKB module..."
(cd "$logkb_root" && go test -v ./...)

log_message "==> Building LogKB releases (Version: $logkb_version)..."
mkdir -p "$logkb_output"

for target in ${LOGKB_TARGETS:-linux-amd64 linux-arm64 windows-amd64}; do
    target_os="${target%-*}"
    target_arch="${target#*-}"
    bin_name="logkb"
    if [ "$target_os" = "windows" ]; then
        bin_name="logkb.exe"
    fi

    target_dir="$logkb_output/$target"
    rm -rf "$target_dir"
    mkdir -p "$target_dir/bin" "$target_dir/configs" "$target_dir/schemas" "$target_dir/prompts" "$target_dir/docs"

    log_message "==> Compiling for $target ($target_os/$target_arch)..."
    (
        cd "$logkb_root"
        CGO_ENABLED=0 GOOS="$target_os" GOARCH="$target_arch" go build -trimpath \
            -ldflags="-s -w -X main.ToolVersion=${logkb_version#v}" \
            -o "$target_dir/bin/$bin_name" ./cmd/logkb
    )

    cp "$logkb_root/configs/"*.json "$target_dir/configs/"
    cp "$logkb_root/schemas/"*.json "$target_dir/schemas/"
    cp "$logkb_root/prompts/"*.txt "$target_dir/prompts/"
    cp "$logkb_root/docs/"*.md "$target_dir/docs/"
    cp "$logkb_root/docs/USER_GUIDE.md" "$target_dir/README.md"
done

log_message "==> Packaging archives and generating checksums..."
python3 - "$logkb_output" <<'PY'
import hashlib, pathlib, sys, tarfile, zipfile
from datetime import datetime, timezone

root = pathlib.Path(sys.argv[1])
artifacts = []

for directory in sorted(root.iterdir()):
    if not directory.is_dir() or directory.name not in {'linux-amd64', 'linux-arm64', 'windows-amd64'}:
        continue
    prefix = 'logkb-' + directory.name
    if directory.name.startswith('windows-'):
        target = root / (prefix + '.zip')
        with zipfile.ZipFile(target, 'w', zipfile.ZIP_DEFLATED) as archive:
            for item in sorted(directory.rglob('*')):
                if item.is_file():
                    rel = item.relative_to(directory)
                    archive.write(item, f"{prefix}/{rel}")
    else:
        target = root / (prefix + '.tar.gz')
        with tarfile.open(target, 'w:gz') as archive:
            archive.add(directory, arcname=prefix)
    artifacts.append(target)

checksum_content = "".join(f"{hashlib.sha256(item.read_bytes()).hexdigest()}  {item.name}\n" for item in artifacts)
(root / 'SHA256SUMS').write_text(checksum_content, encoding='ascii')
(root / 'logkb-SHA256SUMS.txt').write_text(checksum_content, encoding='ascii')

print(f"[{datetime.now(timezone.utc).isoformat(timespec='milliseconds')}] LogKB artifacts generated in {root}: {[a.name for a in artifacts]}")
PY
