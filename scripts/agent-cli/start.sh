#!/usr/bin/env bash

# Timestamp human messages only; keep captured values and generated files raw.
log_message() {
    local console_message console_line
    console_message=$(builtin echo "$@")
    while IFS= read -r console_line; do
        builtin printf '[%s] %s\n' "$(date -u '+%Y-%m-%dT%H:%M:%SZ')" "$console_line"
    done <<< "$console_message"
}
set -e
cd "$(dirname "$0")"
if [ ! -f config.json ] && [ -f config.example.json ]; then
    log_message "[Agent-CLI] config.json not found. Initializing from config.example.json..."
    cp config.example.json config.json
fi
log_message "[Agent-CLI] Starting background daemon..."
./agent-cli daemon start
log_message
./agent-cli daemon status
