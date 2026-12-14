---
name: actrl-task-ops
description: Inspect ACtrls Task Hub queues, trace task execution events, check Bot trust/health, inspect managed worktrees and metrics, and diagnose stuck, blocked, or failed Bot tasks via `actrl`. Use when the Owner asks for Bot task status, why a task failed or isn't running, or how to unblock a pipeline.
---

# Inspecting & Troubleshooting ACtrls Tasks (`actrl-task-ops`)

Use this skill whenever the Owner asks to check running/recent Bot tasks, trace a causal workflow chain (`root_id`), inspect worktrees or metrics, or diagnose why a Bot task is stuck, failed, or waiting.

## Procedure

1. **Gather live state via read-only `actrl` commands**:
   ```bash
   # Overview of tasks in this project (or omit --project for all scopes)
   actrl --json task list --project "$(pwd)"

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

2. **Diagnose common failure & stall patterns**:
   - **Task stays `ready` and is never claimed**:
     1. Check `actrl --json bot list --project "$(pwd)"`: Is a matching Bot `enabled: true` AND `trust_status: "trusted"`?
        - If `untrusted` or `modified`, its `bot.yaml`, `SOUL.md`, or referenced `task-types.yaml` changed; Owner must re-trust it in Web `Tasks` or via `agent-server bot-trust`.
     2. Check `depends_on` in `actrl --json task status <task-id>`: Are upstream dependency tasks still unfinished or failed?
     3. Check `active_runs` vs `max_concurrency` (or hourly `rate_limit_per_hour`) on the target Bot.
     4. Check whether the machine is in `readonly` kill-switch mode (which freezes all Bot claiming and cron triggers).
   - **Task is `pending_approval` or `needs_you`**:
     - Inspect open asks in `task status` / `task trace` (`approval_start`, `approval_complete`, `bot_question`, `gate_exhausted`).
     - Summarize the exact decision or blocker concisely and direct the Owner to resolve it in the Web `Tasks` tab (`Needs You` card).
   - **Task is `staged` and not starting**:
     - Normal while its parent task is still `running` or `gate_checking`. Inspect `parent_id` via `actrl --json task status <parent-id>`; staged children only promote to `ready` once the parent passes all command and approval gates.
   - **Task failed during `gate_checking` or `running`**:
     - Read `actrl --json task trace <task-id>` to locate the exact failing command gate, exit code, stdout/stderr tail, runtime timeout, or `max_hops` cutoff.
     - Check whether `bot.yaml` gate commands, `timeout_sec`, or `SOUL.md` instructions need adjustment (if so, hand off to `actrl-bot-init` + re-trust).
   - **Socket connection errors (`connect to agent-server socket ...`)**:
     - Verify `agent-server` is running and inspect `~/.actrl/logs/agent-server.log` (or `journalctl --user -u actrls-agent` on Linux).

3. **Respect privileged mutation boundaries**:
   - `actrl` intentionally blocks privileged Owner mutations (`task cancel`, `task retry`, `task resume`, `task archive`, `bot trust`, `worktree cleanup`) over the local unauthenticated socket.
   - Present a clear diagnosis, root cause, and exact recommended Owner action (e.g., approve/retry/cancel/cleanup in Web `Tasks` tab, or run `agent-server bot-trust` locally).
