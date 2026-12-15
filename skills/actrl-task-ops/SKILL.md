---
name: actrl-task-ops
description: Inspect ACtrls Task Hub queues and Task Groups, trace task execution events, check Bot trust/health, inspect managed worktrees and metrics, and diagnose stuck, waiting, blocked, or failed Bot tasks via `actrl`. Use when the Owner asks for Bot task or Task Group status, why a task is waiting or failed, or how to unblock a pipeline.
---

# Inspecting & Troubleshooting ACtrls Tasks (`actrl-task-ops`)

Use this skill whenever the Owner asks to check running/recent Bot tasks or Task Groups, trace a causal workflow chain (`root_id`), inspect worktrees or metrics, or diagnose why a Bot task is stuck, waiting, blocked, or failed.

## Procedure

### 1. Gather Live State via Read-Only `actrl` Commands

```bash
# Overview of Task Groups and per-group task breakdown (includes waiting_reason)
actrl --json task-group list --project "$(pwd)"
actrl --json task-group status <tg-id>

# Overview of tasks in this project (or omit --project for all scopes)
actrl --json task list --project "$(pwd)"
actrl --json task list --task-group <tg-id>

# Filter by status when investigating specific queues
# Valid statuses: staged | pending_approval | ready | running | gate_checking | needs_you | completed | failed | cancelled
actrl --json task list --project "$(pwd)" --status needs_you
actrl --json task list --project "$(pwd)" --status failed

# Inspect a specific task and its full chronological audit trace
actrl --json task status <task-id>
actrl --json task trace <task-id>

# Inspect an entire causal chain by root_id
actrl --json task list --root <root-id>

# Check Bot registry, trust status, validation, worktrees, and metrics
actrl --json bot list --project "$(pwd)"
actrl --json bot validate --project "$(pwd)"
actrl --json worktree list --project "$(pwd)"
actrl --json task metrics --project "$(pwd)"
```

### 2. Diagnose Common Failure, Waiting & Conflict Patterns

- **Task has a `waiting_reason` (visible in `task-group status`, `task list`, and `task status`)**:
  - `waiting_lock:<key>`: Another running task (possibly owned by a *different* Bot) currently holds resource lock `<key>` (for example `git-branch:feat/auth`, `workspace-direct:<project_root>`, or a custom `budget.locks` key). Run `actrl --json task list --status running` to identify the active holder; the waiting task claims automatically once the lock releases.
  - `waiting_group_approval`: The parent Task Group is still `draft` (run `actrl task-group submit <tg-id>`) or `pending_approval` (Owner must click **Approve** in the Web **`Tasks`** tab with Ed25519 sign-off).
  - `waiting_group_paused`: The parent Task Group is `paused`; Owner must resume it in the Web **`Tasks`** tab.
  - `waiting_group_limit`: The Task Group's per-bot concurrency cap (`bot_limits` from `--limit bot=n`) is currently saturated by peer running tasks in the same group.
  - `waiting_dependencies`: One or more upstream `depends_on` tasks are still unfinished or failed. If `depends_mode` is `chain`, inspect the full upstream subtree with `actrl --json task list --root <upstream-root-id>`—every emitted downstream child in that chain must complete (or a failed/cancelled child must be retried/resolved).

- **Task stays `ready` with no `waiting_reason` and is never claimed**:
  1. Check `actrl --json bot list --project "$(pwd)"`: Is a matching Bot `enabled: true` AND `trust_status: "trusted"`?
     - If `untrusted` or `modified`, its `bot.yaml`, `SOUL.md`, or referenced `task-types.yaml` changed; Owner must re-trust it in Web **`Tasks`** or via `agent-server bot-trust`.
  2. Check `active_runs` vs `max_concurrency` (or hourly `rate_limit_per_hour`) on the target Bot.
  3. Check whether the machine is in `readonly` kill-switch mode (which freezes all Bot claiming and cron triggers).

- **`branch_worktree` checked-out branch conflict (`needs_you` with `reason: "branch_checked_out"`)**:
  - When a `branch_worktree` Bot tries to check out a target branch that is already checked out in another Git worktree (such as the Owner's main repo checkout or an uncleaned dirty worktree), `agent-server` refuses to mutate or steal it, preserves retries, and pauses the task in `needs_you` with `context.branch` and `context.checked_out_path`.
  - Inspect `actrl --json task status <task-id>`, `actrl --json worktree list --project "$(pwd)"`, and `git worktree list`.
  - To unblock: switch the conflicting checkout to another branch (or clean up a stale/dirty managed worktree in Web **`Tasks`**), then resolve the `Needs You` ask with **Retry** (or **Cancel**).

- **Task is `pending_approval` or `needs_you`**:
  - Inspect open asks in `task status` / `task trace` (`approval_start`, `approval_complete`, `bot_question`, `gate_exhausted`, `human_finish`).
  - Summarize the exact decision or blocker concisely and direct the Owner to resolve it in the Web **`Tasks`** tab (`Needs You` card).

- **Task is `staged` and not starting**:
  - If `parent_id` is empty and `task_group_id` is set, check `waiting_group_approval` above (`actrl task-group status <tg-id>`).
  - Otherwise it is a Bot-emitted child waiting for its parent task (`parent_id`) to finish `running` / `gate_checking` and pass all command and approval gates.

- **Task failed during `gate_checking` or `running`**:
  - Read `actrl --json task trace <task-id>` to locate the exact failing command gate, exit code, stdout/stderr tail, lock template resolution error, runtime timeout, or `max_hops` cutoff.
  - Check whether `bot.yaml` gate commands, `budget.locks`, `timeout_sec`, or `SOUL.md` instructions need adjustment (if so, hand off to `actrl-bot-init` + re-trust).

- **Socket connection errors (`connect to agent-server socket ...`)**:
  - Verify `agent-server` is running and inspect `~/.actrl/logs/agent-server.log` (or `journalctl --user -u actrls-agent` on Linux).

### 3. Respect Privileged Mutation Boundaries

- `actrl` intentionally blocks privileged Owner mutations (`task cancel`, `task retry`, `task resume`, `task archive`, `task-group approve/update/cancel/archive`, `bot trust`, `worktree cleanup`) over the local unauthenticated socket.
- Present a clear diagnosis, root cause, and exact recommended Owner action (for example: approve/resume/retry/cancel/cleanup in the Web **`Tasks`** tab, switch a conflicting local Git branch, or run `agent-server bot-trust` locally).
