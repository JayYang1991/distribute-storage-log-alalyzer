# Repository Guidelines

## AI Collaboration Workflow

This project uses **Codex for planning, design, review, and acceptance**, and **Gemini CLI for implementation**. Apply this workflow by default unless the user explicitly changes it.

Persistent Gemini execution preference: use `agy --model gemini-3.8-flash-medium --effort medium` for all subsequent implementation and revision invocations, including resumed conversations. Both flags must be explicit so an existing conversation's High setting cannot override this project default. The user requested this switch after the Phase 3b implementation run completed. Do not switch back to High unless the user changes this preference.

- Codex investigates the repository, clarifies requirements, designs the solution, and prepares a scoped task brief with the goal, design decisions, allowed changes, acceptance criteria, and validation commands. Codex may write planning, orchestration instructions, and review documents and run read-only inspection and authorized verification commands.
- Delegate implementation of application code, tests, assets, scripts, and implementation fixes to Gemini through the user's configured `agy` CLI entry point. Codex must not silently implement those changes itself. Invoke `agy` outside the Codex sandbox with the applicable execution authorization, from this repository root with an explicit task brief; see `docs/AI_WORKFLOW.md`. Do not substitute `/usr/bin/gemini`, which uses a separate client/authentication path. Explicitly instruct the executor to read `AGENTS.md` and `GEMINI.md`; do not assume `agy` automatically loads Gemini's instruction filename. Use the user's configured Gemini model, confirming the model when needed rather than inventing an identifier.
- Before delegation, inspect the working tree and identify existing user changes. Do not overwrite or revert unrelated work. Keep each delegation scoped and inspect its resulting diff before starting another implementation task.
- After launching Gemini, wait for that invocation to finish. During execution, Codex must not query Git status/diffs, read source or Gemini logs/conversation databases, run checks, edit files, or perform other independent work. Only wait for the existing process and handle an explicit user interruption or required tool approval. Inspect changes and run acceptance checks together after Gemini exits. Apply the same rule to every revision round; do not poll the repository for progress.
- Keep waiting inside the command-line process: silently wait for the exact launched `agy` process to exit (or check that process internally), then return its final output and exit code once. Do not repeatedly wake Codex with short tool waits, empty-output polling, progress messages, or model-driven process checks. A tool yielding a session ID is not completion; retain the process handle and wait within the execution layer. If completion notification is unavailable, state that limitation instead of promising automatic review. Explicit user interruptions and required tool approvals remain exceptions.
- Codex reviews the actual changes for correctness, design compliance, regressions, and test coverage. Return concrete findings to Gemini CLI for correction, then review again until the acceptance criteria are met.
- Codex independently verifies the relevant checks and owns the final acceptance decision. Report checks as passed, failed, or not run, with reasons and remaining risks. Gemini's completion report and process exit code alone are not acceptance evidence.
- After each batch passes Codex review and acceptance, Codex must immediately create a focused Git commit and push it to the current branch's configured remote/upstream before delegating the next batch. The user has authorized this commit-and-push workflow. Stage only accepted task changes, preserve unrelated/unaccepted work, and follow the repository's commit convention. Do not commit a failed batch, bypass hooks, force-push, or rewrite history. If commit/push is blocked, report the exact blocker; do not claim publication succeeded.
- If the configured `agy` execution path is missing, unauthenticated, or blocked, report the exact blocker and continue only independent planning/review work. Failure of a different CLI entry point does not establish that `agy` is unavailable. Do not silently switch implementation to Codex or claim execution succeeded.
- Routine work already authorized by the user does not need an additional approval gate. CLI/sandbox permissions still apply; do not bypass them. Commits, pushes, deployments, destructive actions, and real cluster/disk operations require the authorization applicable to that action.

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
