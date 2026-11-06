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
agent_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
export GOCACHE="${GOCACHE:-$agent_root/.gocache}"
mkdir -p "$GOCACHE"
cd "$agent_root"
git_commit="$(git rev-parse --short HEAD 2>/dev/null || echo "")"
is_dirty=""
if [ -n "$(git status --porcelain 2>/dev/null)" ]; then
    is_dirty="-dirty"
fi

base_ver="${AGENT_CLI_VERSION:-}"
if [ -z "$base_ver" ]; then
    base_ver="$(git describe --tags --abbrev=0 2>/dev/null || echo "v1.1.4")"
fi
if [[ "$base_ver" != v* ]]; then
    base_ver="v$base_ver"
fi

if [ -n "$git_commit" ] && [[ "$base_ver" != *"$git_commit"* ]]; then
    agent_version="${base_ver}-${git_commit}${is_dirty}"
else
    agent_version="${base_ver}${is_dirty}"
fi
agent_output="$agent_root/dist/agent-cli"
mkdir -p "$agent_output"
# This script does not delete dist/ or other release artifacts.
for agent_target in ${AGENT_CLI_TARGETS:-linux-amd64 linux-arm64 windows-amd64 windows-arm64}; do
    agent_os="${agent_target%-*}"
    agent_arch="${agent_target#*-}"
    case "$agent_target" in linux-amd64|linux-arm64|windows-amd64|windows-arm64) ;; *) log_message "Unsupported target: $agent_target" >&2; exit 1 ;; esac
    agent_name=agent-cli
    if [ "$agent_os" = windows ]; then agent_name=agent-cli.exe; fi
    mkdir -p "$agent_output/$agent_target"
    log_message "Building $agent_target"
    CGO_ENABLED=0 GOOS="$agent_os" GOARCH="$agent_arch" go build -trimpath -ldflags="-s -w -X main.Version=$agent_version" -o "$agent_output/$agent_target/$agent_name" ./cmd/agent-cli
    python3 - "$agent_output/$agent_target" "$agent_name" "$agent_version" "$agent_os" "$agent_arch" <<'MANIFEST'
import hashlib,json,pathlib,sys
folder=pathlib.Path(sys.argv[1])
manifest={'version':sys.argv[3],'os':sys.argv[4],'arch':sys.argv[5],'binary_sha256':hashlib.sha256((folder/sys.argv[2]).read_bytes()).hexdigest()}
(folder/'agent-cli-release.json').write_text(json.dumps(manifest),encoding='utf-8')
MANIFEST
    cp docs/AGENT_CLI.md "$agent_output/$agent_target/README.md"
    cp docs/AGENT_CLI.md "$agent_output/$agent_target/AGENT_CLI.md"
    cp docs/AGENT_TOOLS.md "$agent_output/$agent_target/AGENT_TOOLS.md"
    cp docs/MULTI_AGENT_DIAGNOSIS.md "$agent_output/$agent_target/MULTI_AGENT_DIAGNOSIS.md"
    cp docs/AGENT_SQUADS.md "$agent_output/$agent_target/AGENT_SQUADS.md"
    cp scripts/agent-cli/config.example.json "$agent_output/$agent_target/config.example.json"
    cp scripts/agent-cli/config.opencode.example.json "$agent_output/$agent_target/config.opencode.example.json"
    if [ "$agent_os" = windows ]; then
        cp scripts/agent-cli/install-windows-service.ps1 "$agent_output/$agent_target/"
        cp scripts/agent-cli/uninstall-windows-service.ps1 "$agent_output/$agent_target/"
        cp scripts/agent-cli/start.bat "$agent_output/$agent_target/"
        cp scripts/agent-cli/stop.bat "$agent_output/$agent_target/"
        cp scripts/agent-cli/status.bat "$agent_output/$agent_target/"
        cp scripts/agent-cli/run.bat "$agent_output/$agent_target/"
        sed -i 's/\r$//; s/$/\r/' "$agent_output/$agent_target"/*.bat "$agent_output/$agent_target"/*.ps1
    else
        cp scripts/agent-cli/agent-cli.service "$agent_output/$agent_target/"
        cp scripts/agent-cli/start.sh "$agent_output/$agent_target/"
        cp scripts/agent-cli/stop.sh "$agent_output/$agent_target/"
        cp scripts/agent-cli/status.sh "$agent_output/$agent_target/"
        cp scripts/agent-cli/run.sh "$agent_output/$agent_target/"
        chmod +x "$agent_output/$agent_target"/*.sh
    fi
done
python3 - "$agent_output" <<'PY'
import hashlib,pathlib,sys,tarfile,zipfile
root=pathlib.Path(sys.argv[1])
artifacts=[]
for directory in sorted(root.iterdir()):
    if not directory.is_dir() or directory.name not in {'linux-amd64','linux-arm64','windows-amd64','windows-arm64'}:continue
    prefix='agent-cli-'+directory.name
    if directory.name.startswith('windows-'):
        target=root/(prefix+'.zip')
        with zipfile.ZipFile(target,'w',zipfile.ZIP_DEFLATED) as archive:
            for item in sorted(directory.iterdir()):archive.write(item,prefix+'/'+item.name)
    else:
        target=root/(prefix+'.tar.gz')
        with tarfile.open(target,'w:gz') as archive:archive.add(directory,arcname=prefix)
    artifacts.append(target)
content=''.join(hashlib.sha256(item.read_bytes()).hexdigest()+'  '+item.name+'\n' for item in artifacts)
(root/'SHA256SUMS').write_text(content,encoding='ascii')
(root/'agent-cli-SHA256SUMS.txt').write_text(content,encoding='ascii')
print('Artifacts: '+str(root))
PY
