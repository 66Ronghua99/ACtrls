# Hydra Bots & Typed Task Hub Guide

Hydra lets you run autonomous CLI coding agent Bots (`agy`, `codex`, `omp`, `kimi-code`) locally on your development machines while keeping the **Pure Relay Hub** zero-persistence and requiring **Ed25519 Owner sign-off** for trusting Bot definitions and approving privileged mutations.

Every Bot team is configured as plain YAML + Markdown under `<project>/.hydra/` (Project scope) or `~/.hydra/` (Global scope):

```text
.hydra/
├── task-types.yaml          # Typed task contracts (fields, defaults, required)
└── bots/
    └── <bot-id>/
        ├── bot.yaml         # accepts/emits, runtime, workspace, permissions, gates, locks
        ├── SOUL.md          # Role norms & workflow instructions
        └── MEMORY.md        # Persistent repo/role conventions
```

---

## 1. Choosing a Starter Pack

Bootstrap a ready-to-validate team with `hydra bot init --pack <pack>` (pass `--project "$(pwd)"` for a project, or omit `--project` for Global scope `~/.hydra/`):

| Starter Pack | Requires Git | Bots & Flow | Best For |
| --- | --- | --- | --- |
| **`solo`** | No | `solo-bot` (`general.task -> finish`) | Standalone research, audits, docs, or single-bot tasks in any folder or Global scope |
| **`dev-pr-flow`** | Yes | `dev-bot` (`dev.code`) -> `review-bot` (`code.review`) -> `merge-bot` (`pr.merge -> finish`) | One isolated branch / PR per task with automated review and Owner-approved serial merge |
| **`feature-branch-flow`** | Yes | `dev-bot` (`dev.code`) -> `review-bot` (`code.review`) -> `branch-merge-bot` (`branch.merge`), plus `release-merge-bot` (`feature.merge -> finish`) | Multi-subtask features developed in parallel, integrated serially onto a shared feature branch (`feat/<slug>`), and merged atomically into `dev` with 1-click Owner sign-off |
| **`cron-ops`** | No | `ops-watch-bot` (`ops.check -> finish`, scheduled cron) | Periodic read-only repo/system health digests that raise `Needs You` alerts only on anomalies |
| **`pr-ci-hardened`** | Yes | `dev-pr-flow` + `ci-watch-bot` (`ci.watch`, hourly read-only cron) | Teams that want full PR automation plus continuous CI/PR queue monitoring |

```bash
# Initialize feature-branch-flow in a Git repository
hydra bot init --pack feature-branch-flow --project "$(pwd)"

# Validate statically (must report valid=true with zero errors)
hydra bot validate --project "$(pwd)"
```

After initializing or editing any Bot file, `agent-server` hashes `bot.yaml`, `SOUL.md`, and referenced Task Types into a SHA-256 fingerprint. Activate trust in the Web **`Tasks`** tab (Ed25519 **Trust** button) or locally on the host via `agent-server bot-trust --bot <bot-id> --project "$(pwd)"`.

### How `feature-branch-flow` Works

1. **`dev-bot`** (`workspace: worktree`, `max_concurrency: 3`) implements subtasks concurrently on isolated branches (`hydra/dev-bot/<task-id>`) and emits `code.review`.
2. **`review-bot`** (`workspace: inherit_worktree`, `cli_permission: workspace-write`, `max_concurrency: 2`) inspects the developer's worktree (enforced by post-run `readonly-clean-tree` verification) and either sends fixes back (`dev.code`) or approves integration (`branch.merge`).
3. **`branch-merge-bot`** (`workspace: branch_worktree`, `branch_field: target_branch`, `create_from_field: base_branch`, `max_concurrency: 3`) checks out `target_branch` (creating it from `base_branch` if missing), merges the reviewed subtask, and releases the worktree immediately when clean. Tasks targeting the **same** feature branch serialize automatically via the implicit `git-branch:<target_branch>` lock, while distinct feature branches run in parallel.
4. **`release-merge-bot`** (`workspace: branch_worktree`, `branch_field: target_branch`, `max_concurrency: 1`, `approval.on_complete: true`) holds cross-bot locks on **both** `git-branch:{{fields.branch}}` and `git-branch:{{fields.target_branch}}`, merges the completed feature branch into `dev`, and pauses for Owner sign-off.

> **Branch default note**: `feature-branch-flow` defaults `base_branch` and `feature.merge.target_branch` to `dev`. If your repository integrates directly on `main`, either pass `--context base_branch=main` (and `--field target_branch=main` on `feature.merge`) or update the defaults in `.hydra/task-types.yaml`.

---

## 2. Git vs. Non-Git & Global Workspace Modes

Choose the narrowest `workspace.mode` that fits the Bot's role:

| `workspace.mode` | Requires Git | Implicit Resource Lock | Behavior & Use Case |
| --- | --- | --- | --- |
| **`none`** | No | — | Empty ephemeral temp directory with no repo access. Ideal for pure synthesis, web/API tasks, or Global assistants. |
| **`readonly`** | No | — | Read-only access to the project root (verified clean-tree on completion). Ideal for watchers, auditors, and health digests. |
| **`direct`** | No | `workspace-direct:<project_root>` | Direct write access in the project root, serialized per directory. Ideal for non-Git folders (notes, docs, scripts, ops configs). |
| **`worktree`** | Yes | — | Fresh managed Git worktree on a dedicated task branch (`hydra/<bot>/<task>`). Ideal for parallel feature/bugfix development. |
| **`inherit_worktree`** | Yes | — | Read-only attachment to the parent task's worktree (falls back to a detached worktree) with post-run `readonly-clean-tree` verification. Ideal for independent code review. |
| **`branch_worktree`** | Yes | `git-branch:<target_branch>` | Managed Git worktree checking out a named branch (`branch_field`, optional `create_from_field`). Serialized per branch and released immediately when clean on completion. |

### `branch_worktree` Safety Guarantees

- **Branch creation**: If `branch_field` (default `target_branch`, fallback `base_branch`) does not exist yet locally, `agent-server` creates it from `create_from_field` when configured.
- **No branch stealing**: If the target branch is already checked out in another worktree (for example your main checkout or an uncleaned dirty worktree), `agent-server` fails closed without mutating it or burning retries, opening a **`Needs You`** card (`reason: "branch_checked_out"`) with the conflicting path. Switch or clean that checkout, then click **Retry**.
- **Immediate clean release**: Once a run completes with a clean `git status`, `agent-server` removes the temporary branch worktree immediately so the next queued task on that branch can claim it right away.

### Non-Git & Global Scope (`~/.hydra/`) Pattern

Non-Git directories and Global scope (`~/.hydra/`) cannot use Git worktree modes (`bot validate` rejects them statically). Use:
- `mode: "none"` for stateless assistants,
- `mode: "readonly"` for inspection and cron digests,
- `mode: "direct"` when editing files in place (automatically serialized per directory), combined with `budget.locks` when coordinating across multiple Bots or external resources.

---

## 3. Cross-Bot Declarative Resource Locks (`budget.locks`)

`budget.max_concurrency` limits concurrency within a **single** Bot. Use `budget.locks` when **different Bots** (or multiple tasks across a team) must coordinate exclusive or bounded access to a shared resource—such as a Git branch, deployment environment, database, GPU, or shared document.

```yaml
budget:
  max_concurrency: 1
  max_hops: 6
  locks:
    - key: "git-branch:{{fields.branch}}"
      limit: 1
    - key: "git-branch:{{fields.target_branch}}"
      limit: 1
```

Key rules:
- **Allowlisted placeholders**:
  - `{{fields.<name>}}` — primitive (`string`, `number`, `boolean`) value from task fields, falling back to Task Group `context`
  - `{{task.task_group_id}}` — owning Task Group ID
  - `{{task.project_root}}` — canonical project root path
  - `{{task.type}}` — task type identifier
  - `{{task.id}}` — unique task ID
- **Default & merge semantics**: `limit` defaults to `1` (mutex). When a task acquires both an implicit lock (e.g., `branch_worktree`'s `git-branch:<target_branch>`) and an explicit `budget.locks` entry with the same key, Hydra deduplicates the key using the strictest `min(limit)`.
- **Fail-closed validation**: Unknown placeholders, non-primitive values, or templates resolving to empty strings are rejected instead of silently skipping the lock.
- **Observability**: While a lock is saturated, queued tasks report `waiting_reason: "waiting_lock:<key>"` in `hydra task-group status`, `hydra task list`, and the Web UI.

Non-Git example (limiting concurrent deploys per environment across `build-bot` and `deploy-bot`):

```yaml
budget:
  max_concurrency: 4
  locks:
    - key: "deploy-env:{{fields.env}}"
      limit: 1
```

---

## 4. Task Groups, Context Inheritance & 1-Click Approval

For multi-task features, bugfixes, or refactors, group subtasks in a **Task Group** instead of approving each task individually:

```bash
# 1. Create a draft Task Group with shared context (and optional per-bot throttling)
TG_ID=$(hydra --json task-group create \
  --title "Add OAuth device flow" \
  --project "$(pwd)" \
  --context base_branch=dev \
  --context target_branch=feat/oauth-device \
  --limit dev-bot=2 | jq -r '.id')

# 2. Enqueue subtasks into the draft group (base_branch is inherited from --context)
T1=$(hydra --json task create \
  --task-group "$TG_ID" \
  --type dev.code \
  --title "Implement device code endpoint" \
  --project "$(pwd)" \
  --field kind=feature \
  --field 'acceptance=["go test -race ./... passes"]' \
  --body-file /tmp/t1.md | jq -r '.id')

T2=$(hydra --json task create \
  --task-group "$TG_ID" \
  --type dev.code \
  --title "Add Web UI device flow screen" \
  --project "$(pwd)" \
  --depends-on "$T1" \
  --field kind=feature \
  --field 'acceptance=["pnpm --dir web test passes"]' \
  --body-file /tmp/t2.md | jq -r '.id')

# 3. Append a chain-aware fan-in merge into dev
#    Explicit --field target_branch=dev overrides the group's target_branch=feat/oauth-device.
hydra --json task create \
  --task-group "$TG_ID" \
  --type feature.merge \
  --title "Merge feat/oauth-device into dev" \
  --project "$(pwd)" \
  --field branch=feat/oauth-device \
  --field target_branch=dev \
  --depends-mode chain \
  --depends-on "$T1" \
  --depends-on "$T2" \
  --body "Merge feat/oauth-device into dev after all subtask chains finish."

# 4. Submit for 1-click Owner Ed25519 approval in the Web Tasks tab
hydra task-group submit "$TG_ID"
```

How Task Group primitives work together:
- **Context inheritance**: Every key in `--context` automatically fills any matching unset field on tasks created in—or emitted downstream inside—the group (e.g., `review-bot` emits `branch.merge` with just `--field branch=<branch>` and inherits `target_branch` and `base_branch`). Passing `--field key=val` explicitly always takes precedence.
- **1-click batch approval**: Tasks added to a `draft` group remain `staged` (`waiting_group_approval`). Calling `task-group submit <tg-id>` moves the group to `pending_approval` so the Owner approves the entire batch with a single Ed25519 click in the Web **`Tasks`** tab.
- **Chain-aware fan-in (`--depends-mode chain`)**: Standard `--depends-mode task` unblocks as soon as each listed task finishes. `--depends-mode chain` (or shorthand `--depends-on-chain <id>`) holds the fan-in task until every listed task **and all downstream tasks emitted in its causal subtree** (`dev.code -> code.review -> branch.merge`) complete.
- **Monitoring & diagnostics**:
  ```bash
  hydra task-group list --project "$(pwd)"
  hydra task-group status "$TG_ID"
  ```
  Queued tasks surface exact `waiting_reason` codes:
  - `waiting_group_approval` — group is `draft` or `pending_approval`
  - `waiting_group_paused` — group is `paused` in Web UI
  - `waiting_group_limit` — group `--limit bot=n` cap is currently full
  - `waiting_dependencies` — upstream `depends_on` tasks or chains have not finished
  - `waiting_lock:<key>` — another active run holds resource lock `<key>`

---

## 5. Discovering Live Engine Capabilities (`hydra bot schema`)

Instead of relying on memorized YAML keys, query the running `agent-server` directly for its authoritative capability schema:

```bash
# Human-readable overview
hydra bot schema

# Machine-readable JSON (used automatically by bundled Hydra Skills)
hydra --json bot schema
```

`hydra bot schema` returns the live list of supported:
- `workspace_modes` (including `requires_git` and `implicit_lock`)
- `cli_permissions` (`default`, `workspace-write`, `full-access`)
- `lock_placeholders` (`budget.locks` template allowlist)
- `depends_modes` (`task`, `chain`)
- `starter_packs` (`solo`, `dev-pr-flow`, `feature-branch-flow`, `cron-ops`, `pr-ci-hardened`)

Combine `hydra bot schema` with `hydra bot validate --project "$(pwd)"` whenever authoring or customizing `.hydra/` configurations to guarantee compatibility with your installed `agent-server` version.
