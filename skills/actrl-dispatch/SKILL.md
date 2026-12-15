---
name: actrl-dispatch
description: Dispatch a discussed feature, bugfix, refactor, or standalone task from any coding session into the local ACtrls Typed Task Hub via `actrl` so autonomous background Bots claim and execute it. Use when the Owner asks to hand off work to Bots, create a Bot task or Task Group, run tasks in parallel worktrees, or delegate a finalized plan.
---

# Dispatching Tasks to ACtrls Bots (`actrl-dispatch`)

Use this skill when the Owner wants to delegate scoped work from the current interactive session into ACtrls's local Typed Task Hub so autonomous Bots execute it in the background.

## When to Dispatch vs. Do Directly

- **Good fit for Bot dispatch**:
  - Multi-task features, bugfixes, or refactors with clear acceptance criteria that benefit from isolated Git worktrees, parallel execution, automated review/test gates, and 1-click Task Group approval (`dev.code -> code.review -> branch.merge` + `feature.merge`, or `dev.code -> code.review -> pr.merge`).
  - Parallelizable workstreams running concurrently without touching the Owner's active working tree.
  - Standalone research, audits, or single quick tasks (`general.task` or a single-task `dev.code`).
- **Keep in the current session**:
  - Rapid interactive exploration where requirements are still changing turn by turn.
  - One-line edits the Owner wants applied immediately to the current checkout.
- If the Owner finishes discussing a concrete plan that fits background execution, proactively offer to dispatch it via `actrl-dispatch` (never dispatch silently without Owner intent).

## Procedure

### 1. Discover Live Task Types and Bots (Never Guess)

```bash
actrl --json task-type list --project "$(pwd)"
actrl --json bot list --project "$(pwd)"
```

- If zero trusted, enabled Bots exist in this project or global scope, tell the Owner and offer to run `actrl-bot-init` (for example `actrl bot init --pack feature-branch-flow --project "$(pwd)"` or `--pack dev-pr-flow` for Git repos, `--pack solo` for standalone/non-Git workspaces) first.
- If matching Bots exist but are `untrusted` or `modified`, inform the Owner they must activate trust in the Web **`Tasks`** tab (Ed25519) or via `agent-server bot-trust` before tasks will be claimed.
- Check each Bot's `accepts -> emits` chain and every `required: true` field in the target Task Type schema (`string[]` fields accept JSON arrays like `--field 'acceptance=["go test -race ./... passes"]'`).

### 2. Choose Dispatch Shape: Task Group (Default for Multi-Task Work) vs. Standalone Task

#### Path A — Multi-Task Features, Bugfixes & Refactors (Default: Task Group)

Use a **Task Group** (`task-group create` -> `task create --task-group` -> `task-group submit`) whenever work spans 2+ subtasks, shares a target feature branch, or needs a coordinated fan-in merge:

1. **Confirm plan with the Owner**:
   - Confirm the integration base branch and target feature branch (e.g. `base_branch=dev`, `target_branch=feat/<slug>`), subtask breakdown, ordering dependencies, and whether the Owner wants per-group concurrency throttling (`--limit bot=n`).

2. **Create a draft Task Group with shared `--context`**:
   ```bash
   actrl --json task-group create \
     --title "<feature or milestone title>" \
     --project "$(pwd)" \
     --description "<concise goal>" \
     --context base_branch=dev \
     --context target_branch=feat/<slug>
   # Optional per-group throttling: --limit dev-bot=2
   ```
   - Shared `--context` keys automatically populate matching fields on every task created in (or emitted inside) the group (for example `base_branch` on `dev.code` and `target_branch` / `base_branch` on `branch.merge`).
   - Tasks added while the group is `draft` stay `staged` so the Owner is not bombarded with N individual approval popups.

3. **Write crisp, self-contained specs and enqueue subtasks into `--task-group <tg-id>`**:
   - Summarize the agreed goal, constraints, relevant file paths, and verifiable acceptance criteria (never dump raw conversation logs; use `--body-file <path>` for multi-line specs).
   - Use `--depends-on <task-id>` (repeatable) for intra-feature ordering.
   ```bash
   actrl --json task create \
     --task-group "<tg-id>" \
     --type "dev.code" \
     --title "<subtask title>" \
     --project "$(pwd)" \
     --field kind=feature \
     --field 'acceptance=["<verifiable criterion 1>","<verifiable criterion 2>"]' \
     --body-file /tmp/subtask-1.md
   ```

4. **Append a chain-aware fan-in task when `feature.merge` (or an equivalent fan-in type) exists**:
   - Use `--depends-mode chain --depends-on <subtask-id>` (repeatable, or shorthand `--depends-on-chain <subtask-id>`) so the fan-in waits until **every upstream subtask's entire causal chain** (`dev.code -> code.review -> branch.merge`) has completed.
   - **Important**: Pass `--field branch=feat/<slug> --field target_branch=dev` explicitly on `feature.merge` so `target_branch` overrides the group context's `feat/<slug>` and merges `feat/<slug>` into `dev`.
   ```bash
   actrl --json task create \
     --task-group "<tg-id>" \
     --type "feature.merge" \
     --title "Merge feat/<slug> into dev" \
     --project "$(pwd)" \
     --field branch=feat/<slug> \
     --field target_branch=dev \
     --depends-mode chain \
     --depends-on "<subtask-1-id>" \
     --depends-on "<subtask-2-id>" \
     --body "Merge completed feature branch feat/<slug> into dev after all subtasks are reviewed and integrated."
   ```

5. **Submit the Task Group for 1-click Owner approval**:
   ```bash
   actrl --json task-group submit "<tg-id>"
   ```
   - Submitting transitions the group to `pending_approval` so the Owner can review and approve the entire feature in **one click** in the Web **`Tasks`** tab (Ed25519 sign-off).

#### Path B — Single Standalone Task (Quick & Direct)

For a single standalone task (`general.task` or a one-off scoped task with no shared branch/fan-in), dispatch directly via `actrl task create` (note: if the workspace uses `feature-branch-flow`, wrap even a single `dev.code` task in a Task Group with `--context target_branch=feat/<slug> --context base_branch=<base>` so downstream `branch.merge` automatically inherits `target_branch`):

```bash
actrl --json task create \
  --type "<task-type>" \
  --title "<concise title>" \
  --project "$(pwd)" \
  --field key=value \
  --body "<markdown spec>"
```

Useful optional flags on `actrl task create`:
- `--body-file <path>` for structured multi-line Markdown specs
- `--bot <bot-id>` to pin a specific Bot
- `--depends-on <task-id>` (repeatable) and `--depends-mode <task|chain>` (or `--depends-on-chain <task-id>`) for DAG / subtree ordering
- `--grant-workspace readonly` or `--grant-approval-complete` to narrow permissions or require Owner sign-off on completion
- `--model <id> --effort <low|medium|high|xhigh>` for an optional per-task runtime override

### 3. Confirm Handoff Clearly

- Report the created `task_group_id` (if using a Task Group), each `task_id`, `status` (`pending_approval` / `ready` / `staged`), target Bot / expected downstream flow, and any branch/context settings.
- Tell the Owner they can approve in one click and monitor progress in the Web **`Tasks`** tab, or inspect live state anytime via `actrl-task-ops` (`actrl task-group status <tg-id>` or `actrl task trace <task-id>`).
