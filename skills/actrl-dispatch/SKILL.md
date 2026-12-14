---
name: actrl-dispatch
description: Dispatch a discussed idea, bugfix, or workflow task from any coding session into the local ACtrls Typed Task Hub via the `actrl` CLI so autonomous Bots claim and execute it.
---

# Dispatching Tasks to the ACtrls Task Hub

Use this skill whenever the Owner finishes discussing an idea or plan in any session and asks you to hand it off to ACtrls background Bots.

## Procedure

1. **Discover live Task Types and Bots for the current project** (never guess type names or required fields):
   ```bash
   actrl --json task-type list --project "$(pwd)"
   actrl --json bot list --project "$(pwd)"
   ```
   - If zero trusted Bots exist in this project or global scope, tell the Owner and offer to run the `actrl-bot-init` skill or `actrl bot init --pack dev-pr-flow --project "$(pwd)"`.

2. **Match the right Task Type & Bot Group**:
   - Inspect each Bot Group's `entry_types` and `accepts -> emits` chain.
   - Pick the entry Task Type that matches the Owner's goal (e.g., `dev.code` for repository changes, `general.task` for standalone non-code tasks).
   - Verify all `required: true` fields declared in that Task Type's schema.

3. **Write a crisp Markdown specification** (optional temp file when multiline):
   - Summarize the agreed goal, key design constraints, relevant file paths, and verifiable acceptance criteria—avoid dumping raw chat history.

4. **Dispatch via `actrl task create`**:
   ```bash
   actrl --json task create \
     --type "<task-type>" \
     --title "<concise title>" \
     --project "$(pwd)" \
     --field key=value \
     --body "<markdown spec>"
   ```
   - Optional flags:
     - `--body-file <path>` for longer Markdown specs
     - `--bot <bot-id>` to pin a specific Bot
     - `--depends-on <task-id>` (repeatable) to chain tasks into a DAG
     - `--grant-workspace readonly` or `--grant-approval-complete` to narrow permissions / strengthen approval gates
     - `--model <id> --effort <low|medium|high|xhigh>` for an optional runtime override

5. **Confirm handoff to the Owner**:
   - Report the created `task_id`, `status` (`ready` or `pending_approval`), assigned Bot Group / expected downstream flow, and let the Owner know they can monitor progress and approvals in the Web `Tasks` tab or via `actrl task trace <task-id>`.
