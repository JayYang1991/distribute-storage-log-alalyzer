#!/usr/bin/env python3
"""Deterministic large-file correctness/latency acceptance. Synthetic data only.
Usage: python3 tools/large_log_acceptance.py --agent /path/agent-cli --dir /disk/test --gib .5 2 10
Creates large files exclusively, retains fixtures and JSONL for independent review.
"""
import argparse
import hashlib
import json
from pathlib import Path
import subprocess
import time

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("--agent", required=True)
parser.add_argument("--dir", required=True)
parser.add_argument("--gib", type=float, nargs="+", default=[.5])
args = parser.parse_args()
root = Path(args.dir).resolve()
root.mkdir(parents=True, exist_ok=True)
reports = []
for gib in args.gib:
    size = int(gib * (1 << 30))
    if size < 65536 or size % 65536:
        raise SystemExit("Fixture size must be a positive multiple of 65536 bytes")
    total = size // 65536
    source = root / f"fixture-{size}.log"
    markers = {1: "critical_start", total // 2: "critical_middle", total: "critical_tail"}
    digest = hashlib.sha256()
    # Exclusive create intentionally refuses accidental overwrite of existing data.
    with source.open("xb") as output:
        for line in range(1, total + 1):
            text = f"2026-10-25 10:00:01 [{'WARN' if line in markers else 'INFO'}] {markers.get(line, 'normal')} "
            raw = text.encode() + b"y" * (65535 - len(text)) + b"\n"
            digest.update(raw)
            output.write(raw)
    started = time.monotonic()
    command = [args.agent, "analyze-log", "--input", str(source), "--output-dir", str(root / "results"), "--query", "critical_"]
    data = json.loads(subprocess.check_output(command, text=True))
    elapsed = time.monotonic() - started
    result = data["result"]
    assert result["scan_complete"] and result["match_count_exact"] and result["result_set_complete"]
    assert result["bytes_scanned"] == size and result["match_count"] == len(markers)
    assert result["source_sha256"] == digest.hexdigest()
    with Path(data["result_path"]).open(encoding="utf-8") as matches:
        records = [json.loads(line) for line in matches]
    assert [row["line"] for row in records] == sorted(markers)
    for row in records:
        assert markers[row["line"]] in row["content"]
    warm = json.loads(subprocess.check_output(command, text=True))["result"]
    assert warm["cache_hit"] and warm["source_sha256"] == digest.hexdigest()
    report = {"bytes": size, "lines": total, "seconds": round(elapsed, 3), "source_sha256": digest.hexdigest(), "matches": len(records), "tail_line": records[-1]["line"], "complete": True, "warm_cache_hit": True}
    reports.append(report)
    print(json.dumps(report), flush=True)
(root / "acceptance.json").write_text(json.dumps(reports, indent=2), encoding="utf-8")
