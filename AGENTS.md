# Repository Guidelines

## Project Structure & Module Organization

This Go application uses a Manager–Worker architecture with web assets embedded into one binary.

- `cmd/analyzer/`: CLI entry point and Manager/Worker startup.
- `internal/manager/`: HTTP APIs, scheduling, permissions, and high availability.
- `internal/worker/`: extraction, log parsing, search, and chart generation.
- `internal/ai/`, `internal/indexer/`, `internal/rules/`: AI analysis, indexing, and diagnosis engines.
- `internal/store/`, `internal/model/`, `internal/config/`, `internal/diskutil/`: persistence, shared models, configuration, and disk utilities.
- `internal/web/static/`: embedded HTML, JavaScript, CSS, and other browser assets.
- `testdata/`: shared fixtures; Go tests live beside implementation files.
- `tools/`, `scripts/`, `docs/`: conversion utilities, operational scripts, and documentation.

## Build, Test, and Development Commands

Use Go 1.22.6 or later. Run commands from the repository root.

- `go build -o bin/dist-log-analyzer ./cmd/analyzer`: build locally.
- `go run ./cmd/analyzer manager --host=127.0.0.1 --port=8080 --data-dir=./data`: start a local Manager.
- `go test ./...`: run the Go suite, also used by release CI.
- `go test ./internal/worker -run TestName`: run a focused test.
- `go test -cover ./...`: inspect coverage; no numeric minimum is configured.
- `node tools/js_linter/check_js.js --strict`: check frontend syntax and variable references. Install Node.js to avoid skipped JavaScript checks in Go tests.
- `bash tools/install-hooks.sh`: enable the JavaScript pre-commit hook.
- `bash package.sh`: build a static Linux/amd64 release and recreate `dist/` with an archive and checksum.

## Coding Style & Naming Conventions

Format Go changes with `gofmt`; use tabs, lowercase package names, exported `PascalCase` identifiers, and unexported `camelCase` identifiers. Follow existing descriptive underscore-separated filenames such as `config_diff_engine.go`. Match surrounding frontend formatting and run the strict JavaScript checker after asset changes.

## Testing Guidelines

Use Go’s `testing` package with `*_test.go`, `TestXxx`, and `BenchmarkXxx` conventions. Add regression tests near changed behavior and keep fixtures in `testdata/`. Run `python3 test_e2e_cluster.py` only against a disposable local cluster: it expects a Manager at port 8080, default administrator credentials, and at least one Worker, and modifies cluster state.

## Commit & Pull Request Guidelines

Follow recent history: `feat(scope): description` or `fix(scope): description`, using scopes such as `ui`, `ai`, or `charts`. English and Chinese descriptions both appear. Keep commits focused. PRs should explain the problem, resulting behavior, validation, and linked issues; include screenshots for UI changes.

## Security & Configuration Tips

Keep credentials, cluster tokens, uploaded logs, and runtime databases out of commits. Replace default credentials before exposing a deployment. Reserve installation scripts and disk-formatting options for explicitly provisioned environments.
