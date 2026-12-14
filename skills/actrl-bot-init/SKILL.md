---
name: actrl-bot-init
description: Set up or customize an ACtrls autonomous Bot team for a repository or Global scope by inspecting repo tooling, scaffolding or editing `.actrl/task-types.yaml` and `.actrl/bots/<id>/{bot.yaml,SOUL.md,MEMORY.md}`, validating with `actrl bot validate`, and guiding Owner trust activation. Use when initializing Bots, adding a new Bot role, editing gates/schedules, or customizing `accepts -> emits` workflows.
---

# Initializing & Customizing ACtrls Bots (`actrl-bot-init`)

Use this skill when the Owner wants to set up autonomous Bots for a repository (or Global scope `~/.actrl/`) for the first time, or add/modify Bots, Task Types, gates, or schedules in an existing `.actrl/` configuration.

## Procedure

1. **Inspect the workspace and existing Bot registry first**:
   - Check whether this directory is a Git repo (`git rev-parse --show-toplevel`) and detect its default branch (`main` / `master`).
   - Inspect build, test, and lint commands (`go.mod`, `package.json`, `Makefile`, `pyproject.toml`, `AGENTS.md`).
   - Inspect any existing Bots and Task Types:
     ```bash
     actrl --json bot list --project "$(pwd)"
     actrl --json task-type list --project "$(pwd)"
     ```

2. **Ask 2–3 concise preference questions** (skip anything already specified or already decided in the repo):
   - **Workflow shape** (for new setups) or **target change** (for edits):
     - `solo`: 1 general-purpose Bot (`general.task -> finish`)
     - `dev-pr-flow`: `dev.code -> code.review -> pr.merge -> finish` with isolated Git worktrees
     - `cron-ops`: Scheduled read-only health check / digest Bot (`ops.check -> finish`)
     - `pr-ci-hardened`: Full Dev/Review/Merge team + hourly CI/PR watcher (`ci.watch`)
     - Custom roles / adding or modifying a specific Bot
   - **Deterministic verification gates**: Which commands should `agent-server` run automatically when `dev-bot` calls `complete` (e.g., `go test -race ./...`, `go vet ./...`, `pnpm test`, `pnpm build`)?
   - **Human approval gates (`Needs You`)**: Which step(s) should pause for Owner Ed25519 sign-off (recommended: `approval.on_complete: true` on merge/release Bots)?

3. **Scaffold or update configuration files**:
   - For a cold start, bootstrap with:
     ```bash
     actrl --json bot init --pack <solo|dev-pr-flow|cron-ops|pr-ci-hardened> --project "$(pwd)"
     ```
     (Omit `--project` for Global scope `~/.actrl/`.)
   - Then tailor the files cleanly:
     - **`.actrl/task-types.yaml`**: Keep Task Types flat and minimal (typically 1–4 types); split only when owning Bot, permission/gate boundary, or required fields differ. Note built-in types:
       - `general.task` (built-in fallback)
       - `finish` (reserved terminal type consumed by **Human**, never accepted by a Bot; terminal Bots may emit `finish` with `summary` and optional `requires_ack=true`).
     - **`.actrl/bots/<bot-id>/bot.yaml`**:
       - Set `runtime.cli` to an enabled CLI (default `agy`, `model: "gemini-4-neon"`, `effort: "high"`, unless the Owner specifies another CLI/model).
       - Set `budget.max_hops > 0` on every Bot participating in any cycle (e.g., `dev.code <-> code.review`).
       - Configure `gates.commands` with explicit `name`, `cmd`, and realistic `timeout_sec`.
       - Keep `permissions.cli_permission` and `workspace.mode` minimal (`readonly` for reviewers/watchers, `worktree` for code-writing Bots).
     - **`.actrl/bots/<bot-id>/SOUL.md` & `MEMORY.md`**:
       - Write concise role norms, quality bars, and handoff conventions.
       - Reference Bot control commands cleanly as `actrl task progress`, `actrl task emit`, `actrl task ask`, and `actrl task complete` (do **not** hardcode `--token` or socket paths—`agent-server` automatically injects the exact `--sock` and `--token-file` command prefix in the runtime preamble).

4. **Validate statically until zero errors**:
   ```bash
   actrl --json bot validate --project "$(pwd)"
   ```
   - Fix every error (unknown task types, disabled CLI, disallowed permission level, cyclic graph missing `max_hops`) and review warnings (dead-end `emits`, duplicate `accepts` in the same scope).

5. **Hand off trust activation to the Owner** (NEVER claim trust is active automatically):
   - Any newly created or modified Bot enters `untrusted` / `modified` status because `agent-server` locks each Bot to the SHA-256 hash of `bot.yaml`, `SOUL.md`, and its referenced Task Types.
   - Present a crisp summary of the validated Bot Groups (`entry_types`, `accepts -> emits` flow, workspace modes, gate commands, approval points).
   - Tell the Owner to activate/re-trust the Bot(s) either:
     - In the Web **`Tasks`** tab (Ed25519-signed **Trust** button), or
     - Directly on the host via `agent-server bot-trust --bot <bot-id> --project "$(pwd)"`.
