---
name: actrl-bot-init
description: Guide a user through zero-bot cold-start onboarding for a repository or global ACtrls Task Hub by scanning repo tooling, scaffolding `.actrl/task-types.yaml` and `.actrl/bots/<id>/{bot.yaml,SOUL.md,MEMORY.md}`, and validating with `actrl bot validate`.
---

# Initializing an ACtrls Bot Team (`actrl-bot-init`)

Use this skill when a user wants to set up autonomous Bots for a project (or Global scope) for the first time, or customize their `accepts -> emits` workflow.

## Procedure

1. **Inspect the workspace first**:
   - Check whether the directory is a Git repository (`git rev-parse --show-toplevel`) and detect its default branch (`main` / `master`).
   - Inspect build, test, and lint commands (e.g., `go.mod`, `package.json`, `Makefile`, `pyproject.toml`) and check what CLIs are enabled locally (`actrl --json bot list --project "$(pwd)"`).

2. **Ask 2–3 concise preference questions** (skip any the user already answered):
   - Which workflow shape do they want?
     - `solo`: 1 general-purpose assistant Bot (`general.task`)
     - `dev-pr-flow`: `dev.code -> code.review -> pr.merge` with isolated Git worktrees
     - `cron-ops`: Scheduled read-only health check / digest Bot
     - `pr-ci-hardened`: Full Dev/Review/Merge pipeline + hourly CI/PR watcher
     - Custom roles
   - Which deterministic verification commands should gate `dev-bot` completion (e.g. `go test -race ./...`, `pnpm test`, `pnpm build`)?
   - Which step(s) should pause for Owner `Needs You` Ed25519 approval (recommended: `approval.on_complete: true` on `merge-bot`)?

3. **Scaffold configuration files**:
   - You may bootstrap with `actrl bot init --pack <pack> --project "$(pwd)"` and then tailor:
     - `.actrl/task-types.yaml` — keep Task Types flat, minimal (typically 1–4 types), splitting only when owning Bot, permission/gate boundary, or required fields differ. Note that `general.task` and `finish` are built-in: `finish` is a reserved terminal Task Type whose fixed consumer is **Human** (never accepted by a Bot; terminal Bots may declare `emits: ["finish"]` to deliver final summaries/artifacts to Human, optionally with `requires_ack: true`).
     - `.actrl/bots/<bot-id>/bot.yaml` — default runtime to `cli: "agy"`, `model: "gemini-4-neon"`, `effort: "high"` (unless user specifies another CLI/model), set `budget.max_hops > 0` for any cyclic `accepts <-> emits` pair, and configure `gates.commands` with realistic timeouts.
     - `.actrl/bots/<bot-id>/SOUL.md` & `MEMORY.md` — concise role norms and CLI completion instructions (`actrl --token ... task progress|emit|ask|complete`).

4. **Validate statically until zero errors**:
   ```bash
   actrl bot validate --project "$(pwd)"
   ```
   - Fix every validation error (unknown types, disallowed CLI permissions, cyclic graphs missing `max_hops`).

5. **Hand off trust activation to the Owner** (NEVER auto-trust without explicit Owner intent):
   - Show the validated Bot Groups (`entry_types` and `accepts -> emits` flow) and security summary (workspace modes, gate commands, approval points).
   - Instruct the Owner to activate trust either in the Web `Tasks` tab (Ed25519-signed `Trust` button) or physically on the host via `agent-server bot-trust --bot <bot-id> --project "$(pwd)"`.
