---
name: hydra-bot-init
description: Set up or customize a Hydra autonomous Bot team for a repository or Global scope by querying live engine capabilities with `hydra bot schema`, inspecting repo tooling, scaffolding or editing `.hydra/task-types.yaml` and `.hydra/bots/<id>/{bot.yaml,SOUL.md,MEMORY.md}`, validating with `hydra bot validate`, and guiding Owner trust activation. Use when initializing Bots, adding a new Bot role, configuring workspaces or resource locks, editing gates/schedules, or customizing `accepts -> emits` workflows.
---

# Initializing & Customizing Hydra Bots (`hydra-bot-init`)

Use this skill when the Owner wants to set up autonomous Bots for a Git repository, a non-Git project directory, or Global scope (`~/.hydra/`), or modify existing Bots, Task Types, workspace modes, resource locks, gates, or schedules.

## Procedure

### 1. Inspect Live Engine Capabilities and Workspace First

Always query the live engine schema before writing or editing YAML—never guess supported workspace modes, lock placeholders, permission levels, or starter packs:

```bash
hydra --json bot schema
hydra --json bot list --project "$(pwd)"
hydra --json task-type list --project "$(pwd)"
```

- Check whether this directory is a Git repo (`git rev-parse --show-toplevel`) and detect its default/integration branch (`dev` / `main` / `master`).
- Inspect build, test, and lint tooling (`go.mod`, `package.json`, `Makefile`, `pyproject.toml`, `AGENTS.md`).

### 2. Translate Desired Outcomes into Engine Primitives

Let the Owner describe their goal in plain language, then map it using this decision table:

| Environment | Desired Outcome | Recommended Engine Primitives |
| --- | --- | --- |
| **Git Repo** | Parallel subtask dev + review + shared feature branch integration + final merge to `dev` | Starter pack **`feature-branch-flow`**: `dev-bot` (`worktree`), `review-bot` (`inherit_worktree` + `workspace-write` backed by `readonly-clean-tree`), `branch-merge-bot` (`branch_worktree`, `branch_field: target_branch`, `create_from_field: base_branch`), `release-merge-bot` (`branch_worktree` + cross-bot `budget.locks` on `git-branch:{{fields.branch}}` and `git-branch:{{fields.target_branch}}`, `approval.on_complete: true`) |
| **Git Repo** | One PR per task (`dev -> review -> PR merge`) | Starter pack **`dev-pr-flow`** (or **`pr-ci-hardened`** to add hourly `ci-watch-bot` in `readonly` mode) |
| **Git Repo** | Independent read-only code review of a developer Bot's task worktree | `workspace.mode: "inherit_worktree"` + `permissions.cli_permission: "workspace-write"` (backed by `readonly-clean-tree` verification) |
| **Git Repo** | Multiple Bots safely touching the same shared branch without stomping on each other | `workspace.mode: "branch_worktree"` (auto-locks `git-branch:<target_branch>`, releases cleanly on completion) + optional `budget.locks` for extra branches |
| **Non-Git Dir / Global (`~/.hydra/`)** | Pure chat, synthesis, web/API research, or report drafting with no local repo access | `workspace.mode: "none"` (ephemeral empty directory) + starter pack **`solo`** |
| **Non-Git Dir / Global (`~/.hydra/`)** | Read-only audits, log/doc inspection, or periodic health digests | `workspace.mode: "readonly"` (verified clean-tree) + starter pack **`solo`** or **`cron-ops`** |
| **Non-Git Dir / Global (`~/.hydra/`)** | Direct file editing in a non-Git folder (notes, docs, scripts, ops configs) | `workspace.mode: "direct"` (implicitly serialized per project root via `workspace-direct:<project_root>`) + `cli_permission: "workspace-write"` |
| **Git or Non-Git / Global** | Serialize or bound access to a shared external resource across **different** Bots (DB, staging env, GPU, target doc, deploy target) | `budget.locks: [{ key: "deploy:{{fields.env}}", limit: 1 }]` using placeholders from `hydra bot schema` (`{{fields.<name>}}`, `{{task.task_group_id}}`, `{{task.project_root}}`, `{{task.type}}`, `{{task.id}}`) |

### 3. Ask 2–3 Concise Preference Questions

Skip anything already specified by the Owner or obvious from the repo:
- **Workflow shape** (for new setups) or **target change** (for edits):
  - `solo`: 1 general-purpose Bot (`general.task -> finish`, works in Git, non-Git, or Global scope)
  - `dev-pr-flow`: `dev.code -> code.review -> pr.merge -> finish` with isolated Git worktrees
  - `feature-branch-flow`: Parallel subtasks integrated onto a shared feature branch (`dev.code -> code.review -> branch.merge`) plus gated `feature.merge` into `dev`
  - `cron-ops`: Scheduled read-only health check / digest Bot (`ops.check -> finish`)
  - `pr-ci-hardened`: `dev-pr-flow` + hourly CI/PR watcher (`ci.watch`)
  - Custom roles / non-Git direct workflow / adding or editing a specific Bot
- **Deterministic verification gates**: Which commands should `agent-server` run automatically when a code-writing Bot calls `complete` (e.g., `go test -race ./...`, `go vet ./...`, `pnpm test`, `pnpm build`)?
- **Human approval gates (`Needs You`)**: Which step(s) should pause for Owner Ed25519 sign-off (recommended: `approval.on_complete: true` on merge/release/deploy Bots)?

### 4. Scaffold or Update `.hydra/` Configuration Files

- For a cold start, bootstrap with:
  ```bash
  hydra --json bot init --pack <solo|dev-pr-flow|feature-branch-flow|cron-ops|pr-ci-hardened> --project "$(pwd)"
  ```
  (Omit `--project` for Global scope `~/.hydra/`.)
- Then tailor the generated files cleanly:
  - **`.hydra/task-types.yaml`**: Keep Task Types flat and minimal (typically 1–4 types); split only when owning Bot, permission/gate boundary, or required fields differ. Remember built-in types:
    - `general.task` (built-in fallback)
    - `finish` (reserved terminal type consumed by **Human**, never accepted by a Bot; terminal Bots may emit `finish` with `summary` and optional `requires_ack=true`).
  - **`.hydra/bots/<bot-id>/bot.yaml`**:
    - Set `runtime.cli` to an enabled CLI (default `agy`, `model: "gemini-4-neon"`, `effort: "high"`, unless the Owner requests another CLI/model).
    - Set `budget.max_hops > 0` on every Bot participating in any cycle (e.g., `dev.code <-> code.review`).
    - For `branch_worktree`, set `workspace.branch_field` (e.g. `target_branch`) and optional `workspace.create_from_field` (e.g. `base_branch`). Never use Git-only modes (`worktree`, `inherit_worktree`, `branch_worktree`) in non-Git directories.
    - Declare cross-bot resource locks under `budget.locks` using only allowlisted placeholders from `hydra bot schema` (invalid or empty resolutions fail closed).
    - Configure `gates.commands` with explicit `name`, `cmd`, and realistic `timeout_sec`.
    - Keep `permissions.cli_permission` and `workspace.mode` minimal (`workspace-write` + `inherit_worktree`/`readonly` for reviewers backed by `readonly-clean-tree`, `default` + `readonly`/`none` for watchers, `workspace-write` for builders/mergers).
  - **`.hydra/bots/<bot-id>/SOUL.md` & `MEMORY.md`**:
    - Write concise role norms, quality bars, and handoff conventions.
    - Reference Bot control commands cleanly as `hydra task progress`, `hydra task emit`, `hydra task ask`, and `hydra task complete` (never hardcode `--token` or socket paths—`agent-server` injects the exact `--sock` and `--token-file` prefix automatically).

### 5. Validate Statically Until Zero Errors

```bash
hydra --json bot validate --project "$(pwd)"
```

- Fix every error (unknown task types, disabled CLI, Git workspace mode in non-Git dir, invalid `branch_field` or `budget.locks` template, disallowed permission level, cyclic graph missing `max_hops`) and review warnings (dead-end `emits`, duplicate `accepts` in the same scope).

### 6. Hand Off Trust Activation to the Owner (Never Claim Auto-Trust)

- Any newly created or modified Bot enters `untrusted` / `modified` status because `agent-server` locks each Bot to the SHA-256 hash of `bot.yaml`, `SOUL.md`, and its referenced Task Types.
- Present a crisp summary of the validated Bot Groups (`entry_types`, `accepts -> emits` flow, workspace modes, resource locks, gate commands, approval points).
- Instruct the Owner to activate/re-trust the Bot(s) either:
  - In the Web **`Tasks`** tab (Ed25519-signed **Trust** button), or
  - Directly on the host via `agent-server bot-trust --bot <bot-id> --project "$(pwd)"`.
