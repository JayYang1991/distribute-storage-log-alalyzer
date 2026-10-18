# Project Execution Policy

The user changed the workflow after the final Gemini invocation completed on 2026-10-19. **Codex now owns planning, design, implementation, fixes, review, testing, and acceptance.** Gemini CLI and `agy` are no longer the default implementation executors. Do not start or resume Gemini work unless the user explicitly requests delegation again.

Read `AGENTS.md` and `docs/AI_WORKFLOW.md` for the current policy. Earlier Gemini model/effort defaults and delegation requirements have been superseded; they must not trigger further Gemini invocations. Existing Gemini changes require Codex review and independent validation before acceptance.

Codex must commit and push each accepted batch under the user's standing authorization, preserving unrelated or unaccepted working-tree changes. This file is retained to prevent old Gemini-specific instructions from restoring the retired workflow.
