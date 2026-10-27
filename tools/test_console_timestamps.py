#!/usr/bin/env python3
"""Safe console contracts: no deployment, disk actions or live cluster requests."""
import ast
import contextlib
import io
import pathlib
import re
import subprocess
import unittest

ROOT = pathlib.Path(__file__).resolve().parents[1]
STAMP = re.compile(r"^\[\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)\] ")


def shell_files():
    return [path for pattern in ("*.sh", "scripts/**/*.sh", "tools/**/*.sh")
            for path in ROOT.glob(pattern)
            if not any(part in ("dist", "node_modules") for part in path.relative_to(ROOT).parts)]


class ConsoleTimestampTests(unittest.TestCase):
    def test_shell_syntax_and_helpers(self):
        for path in [*shell_files(), ROOT / ".githooks/pre-commit"]:
            with self.subTest(path=path.relative_to(ROOT)):
                subprocess.run(["bash", "-n", str(path)], check=True, capture_output=True)
                match = re.search(r"(?ms)^log_message\(\) \{.*?^\}", path.read_text())
                if not match:
                    continue
                # Extract only the pure helper; never source a service script.
                command = match.group() + '\nlog_message "first\nsecond"\necho raw-value\n'
                result = subprocess.run(["bash", "-c", command], check=True, capture_output=True, text=True)
                lines = result.stdout.splitlines()
                self.assertEqual(len(lines), 3)
                self.assertRegex(lines[0], STAMP)
                self.assertRegex(lines[1], STAMP)
                self.assertTrue(lines[0].endswith(" first"))
                self.assertTrue(lines[1].endswith(" second"))
                self.assertEqual(lines[2], "raw-value")

    def test_installer_help_is_timestamped(self):
        for name in ("install.sh", "scripts/install.sh", "uninstall.sh", "scripts/uninstall.sh"):
            with self.subTest(script=name):
                result = subprocess.run(["bash", str(ROOT / name), "--help"],
                                        check=True, capture_output=True, text=True, timeout=10)
                self.assertTrue(result.stdout)
                for line in result.stdout.splitlines():
                    self.assertRegex(line, STAMP)

    def test_hook_messages(self):
        for line in (ROOT / ".githooks/pre-commit").read_text().splitlines():
            if not line.lstrip().startswith("echo "):
                continue
            result = subprocess.run(["bash", "-c", line], check=True,
                                    capture_output=True, text=True)
            self.assertRegex(result.stdout, STAMP)

    def test_python_human_messages(self):
        for name in ("tools/convert_rules.py", "tools/perf_flamegraph.py",
                     "tools/smoke_agent_cli.py", "test_e2e_cluster.py"):
            with self.subTest(script=name):
                tree = ast.parse((ROOT / name).read_text())
                helper = next(node for node in tree.body if isinstance(node, ast.FunctionDef)
                              and node.name == "console_print")
                # Compile only this function: the cluster E2E entry point must never run here.
                namespace = {}
                exec(compile(ast.Module(body=[helper], type_ignores=[]), name, "exec"), namespace)
                output = io.StringIO()
                with contextlib.redirect_stdout(output):
                    namespace["console_print"]("first\nsecond")
                self.assertEqual(len(output.getvalue().splitlines()), 2)
                for line in output.getvalue().splitlines():
                    self.assertRegex(line, STAMP)

    def test_python_help(self):
        for name in ("tools/convert_rules.py", "tools/perf_flamegraph.py", "tools/smoke_agent_cli.py"):
            result = subprocess.run(["python3", str(ROOT / name), "--help"],
                                    check=True, capture_output=True, text=True, timeout=10)
            for line in result.stdout.splitlines():
                self.assertRegex(line, STAMP)


if __name__ == "__main__":
    unittest.main()
