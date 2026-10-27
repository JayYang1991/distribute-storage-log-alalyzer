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
# Run on the documented performance host; no cluster or login is required.
project_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$project_root"
report_dir="${1:-$(mktemp -d /tmp/chart-guard-report.XXXXXX)}"
mkdir -p "$report_dir"
report_dir="$(realpath "$report_dir")"
scratch_dir="$(mktemp -d /tmp/chart-guard-run.XXXXXX)"
server_pid=""
cleanup() {
  if [[ -n "$server_pid" ]]; then
    kill "$server_pid" 2>/dev/null || true
    wait "$server_pid" 2>/dev/null || true
  fi
  rm -rf "$scratch_dir"
}
trap cleanup EXIT
export TMPDIR="$scratch_dir"
node -e "require('playwright')" >/dev/null 2>&1 || {
  log_message 'Playwright is required. Set NODE_PATH to an existing installation; no checks were skipped.' >&2
  exit 2
}
go build -o "$scratch_dir/chart-perf" ./tools/chart_perf
failed=0
for size in 512 1024; do
  "$scratch_dir/chart-perf" --size-mib "$size" --enforce --report "$report_dir/backend-$size.json" || failed=1
  "$scratch_dir/chart-perf" --engine perf --perf-variant script --size-mib "$size" --enforce --report "$report_dir/perf-script-$size.json" || failed=1
done
"$scratch_dir/chart-perf" --serve-browser 127.0.0.1:0 > "$scratch_dir/server.log" 2>&1 &
server_pid=$!
for attempt in {1..100}; do
  if rg -q '^BROWSER_BENCHMARK_URL=' "$scratch_dir/server.log"; then break; fi
  kill -0 "$server_pid" 2>/dev/null || { cat "$scratch_dir/server.log" >&2; exit 2; }
  sleep 0.1
done
browser_url="$(sed -n 's/^BROWSER_BENCHMARK_URL=//p' "$scratch_dir/server.log")"
[[ -n "$browser_url" ]] || { log_message 'Benchmark server did not become ready' >&2; exit 2; }
node tools/chart_perf/browser_guard.cjs --url "$browser_url" --report "$report_dir/browser.json" || failed=1
log_message "Reports: $report_dir"
exit "$failed"
