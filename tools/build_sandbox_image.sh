#!/usr/bin/env bash

log_message() {
    local console_message console_line
    console_message=$(builtin echo "$@")
    while IFS= read -r console_line; do
        builtin printf '[%s] %s\n' "$(date -u '+%Y-%m-%dT%H:%M:%SZ')" "$console_line"
    done <<< "$console_message"
}

set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
sandbox_dir="$repo_root/tools/sandbox"
output_dir="${SANDBOX_OUTPUT_DIR:-$repo_root/dist/sandbox}"
image_name="${SANDBOX_IMAGE_NAME:-dla-log-sandbox}"
version="${SANDBOX_VERSION:-$(git -C "$repo_root" describe --tags --always --dirty 2>/dev/null || echo "v1.1.7")}"
targets="${SANDBOX_TARGETS:-linux-amd64}"
skip_smoke="${SANDBOX_SKIP_SMOKE:-0}"

if ! command -v docker >/dev/null 2>&1; then
    log_message "ERROR: docker is required to build the sandbox image."
    exit 1
fi

mkdir -p "$output_dir"

for target in $targets; do
    os_name="${target%-*}"
    arch_name="${target#*-}"
    if [ "$os_name" != "linux" ]; then
        log_message "ERROR: unsupported sandbox target OS: $target (only linux-* supported)"
        exit 1
    fi
    platform="linux/$arch_name"
    tag="${image_name}:${version}-${arch_name}"
    archive_name="${image_name}-${version}-${arch_name}.tar.gz"
    archive_path="$output_dir/$archive_name"

    log_message "==> Building sandbox image $tag for platform $platform..."
    if docker buildx version >/dev/null 2>&1; then
        docker buildx build --platform "$platform" --load -t "$tag" -f "$sandbox_dir/Dockerfile" "$sandbox_dir"
    else
        docker build --platform "$platform" -t "$tag" -f "$sandbox_dir/Dockerfile" "$sandbox_dir"
    fi

    if [ "$skip_smoke" != "1" ] && [ "$arch_name" = "$(docker info --format '{{.Architecture}}' 2>/dev/null | sed 's/x86_64/amd64/;s/aarch64/arm64/')" ]; then
        log_message "==> Running smoke test on $tag..."
        docker run --rm --network=none --read-only --user 65534:65534 \
            --cap-drop=ALL --security-opt no-new-privileges \
            "$tag" python3 -c "import sys; print('python3 ok:', sys.version.split()[0])"
        rg_ver="$(docker run --rm --network=none --read-only --user 65534:65534 \
            --cap-drop=ALL --security-opt no-new-privileges \
            "$tag" rg --version)"
        printf '%s\n' "${rg_ver%%$'\n'*}"
    fi

    log_message "==> Exporting offline archive to $archive_path..."
    docker save "$tag" | gzip -n -9 > "$archive_path"

    if command -v sha256sum >/dev/null 2>&1; then
        (cd "$output_dir" && sha256sum "$archive_name" > "${archive_name}.sha256")
    elif command -v shasum >/dev/null 2>&1; then
        (cd "$output_dir" && shasum -a 256 "$archive_name" > "${archive_name}.sha256")
    fi

    log_message "==> Built $archive_path ($(du -h "$archive_path" | awk '{print $1}'))"
done

log_message "==> Sandbox image build completed."
