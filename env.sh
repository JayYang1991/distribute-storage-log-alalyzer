#!/usr/bin/env bash
# Source this script to configure development environment for distribute-storage-log-alalyzer
# Usage: source env.sh

PROJECT_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
export GOCACHE="$PROJECT_ROOT/.gocache"
mkdir -p "$GOCACHE"
echo "[OK] Go build cache set to: $GOCACHE"
