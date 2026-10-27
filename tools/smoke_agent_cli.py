"""Bounded native daemon smoke test; no services installed or external traffic."""
import argparse
import json
import pathlib
import subprocess
import tempfile

def console_print(*values, **options):
    from datetime import datetime, timezone
    import builtins
    separator = options.pop("sep", " ")
    text = separator.join(str(value) for value in values)
    for line in text.split("\n"):
        builtins.print(f"[{datetime.now(timezone.utc).isoformat(timespec='milliseconds')}] {line}", **options)


class TimestampArgumentParser(argparse.ArgumentParser):
    def _print_message(self, message, file=None):
        if message:
            import sys
            console_print(message.rstrip("\n"), file=file or sys.stderr)


parser = TimestampArgumentParser()
parser.add_argument("--binary", required=True)
args = parser.parse_args()
binary = pathlib.Path(args.binary).resolve(strict=True)
directory = pathlib.Path(tempfile.mkdtemp(prefix="agent-cli-smoke-"))
config = directory / "config.json"
config.write_text(json.dumps({
    "manager_url": "http://127.0.0.1:9",
    "runtime_token": "disposable-smoke-test-value",
    "executors": [{"id": "api", "kind": "api", "model": {
        "base_url": "http://127.0.0.1:9", "model": "unused-test-model"
    }}]
}), encoding="utf-8")

def execute(*command, check=True):
    result = subprocess.run([str(binary), *command, "--config", str(config)],
                            capture_output=True, text=True, timeout=15)
    if check and result.returncode:
        raise RuntimeError("command failed: " + " ".join(command) + "\n" + result.stderr)
    console_print(result.stdout.strip())
    return result

execute("check")
try:
    execute("daemon", "start")
    status = execute("daemon", "status")
    assert json.loads(status.stdout)["pid"] > 0
    duplicate = execute("daemon", "start", check=False)
    assert duplicate.returncode != 0, "duplicate daemon start unexpectedly succeeded"
finally:
    execute("daemon", "stop")
assert execute("daemon", "status", check=False).returncode != 0
console_print("Native daemon start/status/single-instance/stop passed")
# Retain the tiny test directory for diagnostics. Never delete an arbitrary path
# or install a startup service as part of a smoke test.
console_print("Test state: " + str(directory))
