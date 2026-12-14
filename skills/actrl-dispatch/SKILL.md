---
name: actrl-dispatch
description: Dispatch a discussed feature, bugfix, refactor, or standalone task from any coding session into the local ACtrls Typed Task Hub via `actrl` so autonomous background Bots claim and execute it. Use when the Owner asks to hand off work to Bots, create a Bot task, run tasks in parallel worktrees, or delegate a finalized plan.
---

# Dispatching Tasks to ACtrls Bots (`actrl-dispatch`)

Use this skill when the Owner wants to delegate scoped work from the current interactive session into ACtrls's local Typed Task Hub so autonomous Bots execute it in the background.

## When to Dispatch vs. Do Directly

- **Good fit for Bot dispatch**:
  - Well-scoped feature, bugfix, or refactor with clear acceptance criteria that benefits from an isolated Git worktree and automated review/test gates (`dev.code -> code.review -> pr.merge`).
  - Parallelizable workstreams (multiple independent tasks running concurrently without touching the main working tree).
  - Long-running research, audits, or standalone non-coding tasks (`general.task`).
- **Keep in the current session**:
  - Rapid interactive exploration where requirements are still changing turn by turn.
  - One-line edits the Owner wants applied immediately to the current checkout.
- If the Owner finishes discussing a concrete plan that fits background execution, proactively offer to dispatch it via `actrl-dispatch` (never dispatch silently without Owner intent).

## Procedure

1. **Discover live Task Types and Bots for this workspace** (never guess type names or required fields):
   ```bash
   actrl --json task-type list --project "$(pwd)"
   actrl --json bot list --project "$(pwd)"
   ```
   - If zero trusted, enabled Bots exist in this project or global scope, tell the Owner and offer to run `actrl-bot-init` (or `actrl bot init --pack dev-pr-flow --project "$(pwd)"`) first.
   - If matching Bots exist but are `untrusted` or `modified`, inform the Owner they must activate trust in the Web `Tasks` tab (Ed25519) or via `agent-server bot-trust` before the task will be claimed.

2. **Match the right Task Type & Bot Group**:
   - Check each Bot's `accepts -> emits` chain and `trust_status` / `enabled`.
   - Pick the entry Task Type matching the Owner's goal (e.g., `dev.code` for repository changes, `general.task` for standalone tasks).
   - Prepare values for every `required: true` field in that Task Type's schema (`string[]` fields accept JSON arrays like `--field 'acceptance=["go test -race ./... passes"]'`).

3. **Write a crisp Markdown specification**:
   - Summarize the agreed goal, constraints, relevant file paths, and verifiable acceptance criteria.
   - Do **not** dump raw conversation logs; keep the body concise and self-contained.
   - For multi-line specs, write to a temporary file and pass `--body-file <path>` (then delete the temp file if desired).

4. **Dispatch via `actrl task create`**:
   ```bash
   actrl --json task create \
     --type "<task-type>" \
     --title "<concise title>" \
     --project "$(pwd)" \
     --field key=value \
     --body "<markdown spec>"
   ```
   - Useful optional flags:
     - `--body-file <path>` for structured multi-line Markdown specs
     - `--bot <bot-id>` to pin a specific Bot
     - `--depends-on <task-id>` (repeatable) to chain tasks into a DAG
     - `--grant-workspace readonly` or `--grant-approval-complete` to narrow permissions or require Owner sign-off on completion
     - `--model <id> --effort <low|medium|high|xhigh>` for an optional per-task runtime override

5. **Confirm handoff clearly**:
   - Report the created `task_id`, `status` (`ready` or `pending_approval`), target Bot / expected downstream flow, and let the Owner know they can monitor progress and approvals in the Web `Tasks` tab or diagnose via `actrl-task-ops` (`actrl task trace <task-id>`).
