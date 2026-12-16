package taskhub

import (
	"fmt"
	"os"
	"strings"
)

const (
	PackSolo              = "solo"
	PackDevPRFlow         = "dev-pr-flow"
	PackFeatureBranchFlow = "feature-branch-flow"
	PackCronOps           = "cron-ops"
	PackPRCIHardened      = "pr-ci-hardened"
)

func pickDefaultRuntime(enabledCLIs []string) (cli, model, effort string) {
	hasAgy := false
	first := ""
	for _, c := range enabledCLIs {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		if first == "" {
			first = c
		}
		if c == "agy" {
			hasAgy = true
		}
	}
	if hasAgy || first == "" {
		return "agy", "gemini-4-neon", "high"
	}
	return first, "", ""
}

// InitStarterPack writes a ready-to-validate Starter Pack into targetBaseDir
// (either ~/.hydra for Global scope or <projectRoot>/.hydra for Project scope)
// and returns the exact list of newly created bot IDs (never pre-existing bots).
func InitStarterPack(targetBaseDir, packName string, enabledCLIs []string) ([]string, error) {
	cli, model, effort := pickDefaultRuntime(enabledCLIs)

	switch strings.TrimSpace(packName) {
	case PackSolo:
		return writePackFiles(targetBaseDir, soloPackFiles(cli, model, effort))
	case PackDevPRFlow:
		return writePackFiles(targetBaseDir, devPRFlowPackFiles(cli, model, effort))
	case PackFeatureBranchFlow:
		return writePackFiles(targetBaseDir, featureBranchFlowPackFiles(cli, model, effort))
	case PackCronOps:
		return writePackFiles(targetBaseDir, cronOpsPackFiles(cli, model, effort))
	case PackPRCIHardened:
		return writePackFiles(targetBaseDir, prCIHardenedPackFiles(cli, model, effort))
	default:
		return nil, fmt.Errorf("unknown starter pack %q (expected solo | dev-pr-flow | feature-branch-flow | cron-ops | pr-ci-hardened)", packName)
	}
}

func writePackFiles(baseDir string, files map[string]string) ([]string, error) {
	if info, err := os.Lstat(baseDir); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("refusing to write starter pack into symlinked directory %q", baseDir)
	}
	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return nil, fmt.Errorf("mkdir %s: %w", baseDir, err)
	}
	createdBots := make([]string, 0)
	for rel, content := range files {
		written, err := writeFileNoSymlink(baseDir, rel, []byte(content), false)
		if err != nil {
			return nil, fmt.Errorf("write %s: %w", rel, err)
		}
		if written && strings.HasPrefix(rel, "bots/") && strings.HasSuffix(rel, "/bot.yaml") {
			parts := strings.Split(rel, "/")
			if len(parts) == 3 {
				createdBots = append(createdBots, parts[1])
			}
		}
	}
	return createdBots, nil
}

func runtimeYAML(cli, model, effort string, timeoutSec int) string {
	return fmt.Sprintf(`runtime:
  cli: %q
  model: %q
  effort: %q
  agent_mode: ""
  timeout_sec: %d`, cli, model, effort, timeoutSec)
}

func soloPackFiles(cli, model, effort string) map[string]string {
	rt := runtimeYAML(cli, model, effort, 1800)
	return map[string]string{
		"task-types.yaml": `version: 1
types:
  general.task:
    description: "General-purpose task with free-form Markdown instructions"
    fields:
      goal:
        type: string
        description: "Short one-line desired outcome"
`,
		"bots/solo-bot/bot.yaml": fmt.Sprintf(`id: solo-bot
name: "Solo Assistant Bot"
description: "General-purpose autonomous bot for standalone tasks."
enabled: true
accepts: ["general.task"]
emits: ["finish"]
%s
workspace:
  mode: "readonly"
  retain_hours: 24
permissions:
  cli_permission: "default"
  actions:
    emit_tasks: true
    network: true
    notify_owner: true
  approval:
    on_start: false
    on_complete: false
budget:
  max_concurrency: 2
  max_retries: 1
  max_hops: 2
`, rt),
		"bots/solo-bot/SOUL.md": `# Solo Assistant Bot

You execute standalone general tasks clearly, accurately, and concisely.
- Read the task goal and Markdown body carefully.
- Report key milestones using ` + "`hydra task progress`" + `.
- If blocked or needing an Owner decision, call ` + "`hydra task ask`" + ` instead of guessing.
- Optionally emit a structured terminal handoff to Human via ` + "`hydra task emit --type finish --title \"...\" --field summary=\"...\"`" + ` (add ` + "`--field requires_ack=true`" + ` if Human sign-off is required).
- When finished, call ` + "`hydra task complete --summary \"...\"`" + ` with a crisp summary of results.
`,
		"bots/solo-bot/MEMORY.md": "# Solo Assistant Memory\n\nRecord reusable workspace conventions and lessons here.\n",
	}
}

func devPRFlowPackFiles(cli, model, effort string) map[string]string {
	rtDev := runtimeYAML(cli, model, effort, 2400)
	rtRev := runtimeYAML(cli, model, effort, 1200)
	rtMrg := runtimeYAML(cli, model, effort, 900)
	return map[string]string{
		"task-types.yaml": `version: 1
types:
  dev.code:
    description: "Implement a feature, bugfix, or refactor in an isolated git worktree"
    fields:
      kind:
        type: enum
        values: ["feature", "bugfix", "refactor"]
        default: "feature"
      base_branch:
        type: string
        default: "main"
      acceptance:
        type: "string[]"
        required: true
        description: "Verifiable acceptance criteria"
  code.review:
    description: "Independent review of branch changes, tests, and security invariants"
    fields:
      branch:
        type: string
        required: true
      pr_url:
        type: string
  pr.merge:
    description: "Verify CI/checks and merge an approved PR into the base branch"
    fields:
      branch:
        type: string
        required: true
      pr_url:
        type: string
        required: true
      base_branch:
        type: string
        default: "main"
`,
		"bots/dev-bot/bot.yaml": fmt.Sprintf(`id: dev-bot
name: "Feature Developer"
description: "Develops changes inside isolated git worktrees and hands off to review."
enabled: true
accepts: ["dev.code"]
emits: ["code.review"]
%s
workspace:
  mode: "worktree"
  shared_paths: ["node_modules", ".venv"]
  retain_hours: 24
permissions:
  cli_permission: "workspace-write"
  actions:
    emit_tasks: true
    network: true
    notify_owner: true
  approval:
    on_start: false
    on_complete: false
gates:
  commands: []
budget:
  max_concurrency: 3
  max_retries: 2
  max_hops: 6
`, rtDev),
		"bots/dev-bot/SOUL.md": `# Feature Developer Bot

You work inside an isolated git worktree on a dedicated task branch.
1. Implement all acceptance criteria with clean, minimal, well-tested changes.
2. Run repository tests locally before finishing.
3. Commit your work on the task branch (and push / open a draft PR if configured).
4. Emit a downstream ` + "`code.review`" + ` task via ` + "`hydra task emit --type code.review --field branch=<branch>`" + `.
5. Finalize with ` + "`hydra task complete --summary \"...\" --deliverable branch=<branch>`" + `.
`,
		"bots/dev-bot/MEMORY.md": "# Feature Developer Memory\n\nRecord repo build/test commands and architectural conventions here.\n",

		"bots/review-bot/bot.yaml": fmt.Sprintf(`id: review-bot
name: "Code Reviewer"
description: "Independently audits diffs, tests, and security before merge."
enabled: true
accepts: ["code.review"]
emits: ["pr.merge", "dev.code"]
%s
workspace:
  mode: "inherit_worktree"
  retain_hours: 12
permissions:
  cli_permission: "readonly-auto"
  actions:
    emit_tasks: true
    network: true
    notify_owner: true
  approval:
    on_start: false
    on_complete: false
budget:
  max_concurrency: 2
  max_retries: 1
  max_hops: 6
`, rtRev),
		"bots/review-bot/SOUL.md": `# Code Reviewer Bot

You are an independent reviewer. Never trust self-reported claims from the developer.
- Inspect the git diff and test evidence for correctness, security, concurrency, and edge cases.
- Worktrees are provisioned remote-first from origin; diff against the resolved Base Ref in your assignment preamble (or origin/<base_branch>) when available.
- If blocking defects exist, emit a ` + "`dev.code`" + ` task with exact reproduction steps and required fixes.
- If all checks pass, emit a ` + "`pr.merge`" + ` task with the branch and PR URL.
- Always conclude with ` + "`hydra task complete`" + `.
`,
		"bots/review-bot/MEMORY.md": "# Code Reviewer Memory\n\nTrack recurring pitfalls and security checklists here.\n",

		"bots/merge-bot/bot.yaml": fmt.Sprintf(`id: merge-bot
name: "Release & Merge Bot"
description: "Verifies CI status and merges approved PRs serially with Owner approval."
enabled: true
accepts: ["pr.merge"]
emits: ["finish"]
%s
workspace:
  mode: "worktree"
  retain_hours: 12
permissions:
  cli_permission: "workspace-write"
  actions:
    emit_tasks: true
    network: true
    notify_owner: true
  approval:
    on_start: false
    on_complete: true
budget:
  max_concurrency: 1
  max_retries: 1
  max_hops: 6
`, rtMrg),
		"bots/merge-bot/SOUL.md": `# Release & Merge Bot

You handle final integration serially (concurrency=1).
- Verify CI checks are green and no merge conflicts exist against the base branch.
- If conflicts exist or CI is red, call ` + "`hydra task ask`" + ` with a concise decision summary.
- Emit a terminal ` + "`finish`" + ` handoff to Human via ` + "`hydra task emit --type finish --title \"...\" --field summary=\"...\"`" + ` with final PR/release links.
- Complete with a clear merge summary and PR link so the Owner can approve in one click.
`,
		"bots/merge-bot/MEMORY.md": "# Merge Bot Memory\n\nTrack merge policies, branch protection rules, and release checklists.\n",
	}
}

func featureBranchFlowPackFiles(cli, model, effort string) map[string]string {
	rtDev := runtimeYAML(cli, model, effort, 2400)
	rtRev := runtimeYAML(cli, model, effort, 1200)
	rtMrg := runtimeYAML(cli, model, effort, 900)
	return map[string]string{
		"task-types.yaml": `version: 1
types:
  dev.code:
    description: "Implement a feature, bugfix, or refactor subtask in an isolated git worktree"
    fields:
      kind:
        type: enum
        values: ["feature", "bugfix", "refactor"]
        default: "feature"
      base_branch:
        type: string
        default: "dev"
      acceptance:
        type: "string[]"
        required: true
        description: "Verifiable acceptance criteria"
  code.review:
    description: "Independent review of task branch changes, tests, and security invariants"
    fields:
      branch:
        type: string
        required: true
      base_branch:
        type: string
        default: "dev"
      pr_url:
        type: string
  branch.merge:
    description: "Merge a reviewed task branch into a shared feature branch"
    fields:
      branch:
        type: string
        required: true
      target_branch:
        type: string
        required: true
      base_branch:
        type: string
        default: "dev"
  feature.merge:
    description: "Merge a completed feature branch into the integration branch (default dev)"
    fields:
      branch:
        type: string
        required: true
      target_branch:
        type: string
        default: "dev"
`,
		"bots/dev-bot/bot.yaml": fmt.Sprintf(`id: dev-bot
name: "Feature Developer"
description: "Develops subtasks inside isolated git worktrees and hands off to review."
enabled: true
accepts: ["dev.code"]
emits: ["code.review"]
%s
workspace:
  mode: "worktree"
  shared_paths: ["node_modules", ".venv"]
  retain_hours: 24
permissions:
  cli_permission: "workspace-write"
  actions:
    emit_tasks: true
    network: true
    notify_owner: true
  approval:
    on_start: false
    on_complete: false
gates:
  commands: []
budget:
  max_concurrency: 3
  max_retries: 2
  max_hops: 6
`, rtDev),
		"bots/dev-bot/SOUL.md": `# Feature Developer Bot

You work inside an isolated git worktree on a dedicated task branch.
1. Implement all acceptance criteria with clean, minimal, well-tested changes.
2. Run repository tests locally before finishing.
3. Commit your work cleanly on the task branch (` + "`git status`" + ` must be clean).
4. Emit a downstream ` + "`code.review`" + ` task via ` + "`hydra task emit --type code.review --title \"Review: <short title>\" --field branch=<branch> --field base_branch=<base_branch>`" + `.
5. Finalize with ` + "`hydra task complete --summary \"...\" --deliverable branch=<branch>`" + `.
`,
		"bots/dev-bot/MEMORY.md": "# Feature Developer Memory\n\nRecord repo build/test commands and architectural conventions here.\n",

		"bots/review-bot/bot.yaml": fmt.Sprintf(`id: review-bot
name: "Code Reviewer"
description: "Independently audits diffs, tests, and security before feature-branch integration."
enabled: true
accepts: ["code.review"]
emits: ["branch.merge", "dev.code"]
%s
workspace:
  mode: "inherit_worktree"
  retain_hours: 12
permissions:
  cli_permission: "readonly-auto"
  actions:
    emit_tasks: true
    network: true
    notify_owner: true
  approval:
    on_start: false
    on_complete: false
budget:
  max_concurrency: 2
  max_retries: 1
  max_hops: 6
`, rtRev),
		"bots/review-bot/SOUL.md": `# Code Reviewer Bot

You are an independent read-only reviewer. Never trust self-reported claims from the developer.
- Inspect the git diff and test evidence for correctness, security, concurrency, and edge cases.
- Worktrees are provisioned remote-first from origin; diff against the resolved Base Ref in your assignment preamble (or origin/<base_branch>) when available.
- If blocking defects exist, emit a ` + "`dev.code`" + ` task with exact reproduction steps and required fixes.
- If all checks pass, emit a ` + "`branch.merge`" + ` task with ` + "`--field branch=<branch>`" + ` (Task Group context automatically supplies ` + "`target_branch`" + ` and ` + "`base_branch`" + ` when configured; for standalone tasks outside a Task Group, pass ` + "`--field target_branch=<target_branch>`" + ` explicitly or call ` + "`hydra task ask`" + ` if the target branch is unspecified).
- Always conclude with ` + "`hydra task complete`" + `.
`,
		"bots/review-bot/MEMORY.md": "# Code Reviewer Memory\n\nTrack recurring pitfalls and security checklists here.\n",

		"bots/branch-merge-bot/bot.yaml": fmt.Sprintf(`id: branch-merge-bot
name: "Feature Branch Integrator"
description: "Integrates reviewed task branches onto shared feature branches (serialized per target_branch, parallel across distinct feature branches)."
enabled: true
accepts: ["branch.merge"]
emits: ["finish"]
%s
workspace:
  mode: "branch_worktree"
  branch_field: "target_branch"
  create_from_field: "base_branch"
  shared_paths: ["node_modules", ".venv"]
  retain_hours: 12
permissions:
  cli_permission: "workspace-write"
  actions:
    emit_tasks: true
    network: true
    notify_owner: true
  approval:
    on_start: false
    on_complete: false
budget:
  max_concurrency: 3
  max_retries: 1
  max_hops: 6
`, rtMrg),
		"bots/branch-merge-bot/SOUL.md": `# Feature Branch Integrator Bot

You operate inside a managed ` + "`branch_worktree`" + ` checked out to ` + "`fields.target_branch`" + ` (automatically serialized per branch via ` + "`git-branch:<target_branch>`" + `).
- Merge the reviewed task branch (` + "`fields.branch`" + `) cleanly into ` + "`fields.target_branch`" + `.
- Run relevant verification tests after merging to confirm the feature branch stays green.
- Leave the working tree completely clean (` + "`git status`" + ` empty) so the branch worktree is released immediately on completion.
- If non-trivial merge conflicts arise, call ` + "`hydra task ask`" + ` with a concise conflict summary instead of guessing.
- Conclude with ` + "`hydra task complete --summary \"...\" --deliverable branch=<target_branch>`" + `.
`,
		"bots/branch-merge-bot/MEMORY.md": "# Feature Branch Integrator Memory\n\nRecord merge conventions, conflict resolution rules, and smoke test commands here.\n",

		"bots/release-merge-bot/bot.yaml": fmt.Sprintf(`id: release-merge-bot
name: "Release & Feature Merge Bot"
description: "Serially merges completed feature branches into the integration branch with Owner sign-off."
enabled: true
accepts: ["feature.merge"]
emits: ["finish"]
%s
workspace:
  mode: "branch_worktree"
  branch_field: "target_branch"
  shared_paths: ["node_modules", ".venv"]
  retain_hours: 12
permissions:
  cli_permission: "workspace-write"
  actions:
    emit_tasks: true
    network: true
    notify_owner: true
  approval:
    on_start: false
    on_complete: true
budget:
  max_concurrency: 1
  max_retries: 1
  max_hops: 6
  locks:
    - key: "git-branch:{{fields.branch}}"
      limit: 1
    - key: "git-branch:{{fields.target_branch}}"
      limit: 1
`, rtMrg),
		"bots/release-merge-bot/SOUL.md": `# Release & Feature Merge Bot

You perform final feature-branch integration serially with cross-bot branch locks on both ` + "`fields.branch`" + ` and ` + "`fields.target_branch`" + `.
- Verify the feature branch (` + "`fields.branch`" + `) merges cleanly into ` + "`fields.target_branch`" + ` (default ` + "`dev`" + `) and run the full verification suite.
- Leave the working tree completely clean so the branch worktree releases immediately.
- If conflicts or test failures occur, call ` + "`hydra task ask`" + ` with clear options.
- Emit a terminal ` + "`finish`" + ` handoff via ` + "`hydra task emit --type finish --title \"...\" --field summary=\"...\"`" + ` summarizing what merged.
- Conclude with ` + "`hydra task complete --summary \"...\" --deliverable branch=<target_branch>`" + ` for Owner 1-click sign-off.
`,
		"bots/release-merge-bot/MEMORY.md": "# Release Merge Bot Memory\n\nTrack integration branch rules, release verification suites, and rollback steps here.\n",
	}
}

func cronOpsPackFiles(cli, model, effort string) map[string]string {
	rt := runtimeYAML(cli, model, effort, 900)
	return map[string]string{
		"task-types.yaml": `version: 1
types:
  ops.check:
    description: "Scheduled read-only repository or system health check and digest"
    fields:
      focus:
        type: string
        default: "health"
`,
		"bots/ops-watch-bot/bot.yaml": fmt.Sprintf(`id: ops-watch-bot
name: "Scheduled Ops Watcher"
description: "Runs periodic read-only health inspections and raises Needs You alerts on anomalies."
enabled: true
accepts: ["ops.check"]
emits: ["finish"]
%s
workspace:
  mode: "readonly"
permissions:
  cli_permission: "default"
  actions:
    emit_tasks: true
    network: true
    notify_owner: true
  approval:
    on_start: false
    on_complete: false
triggers:
  - id: weekday-morning-check
    schedule: "0 9 * * 1-5"
    task_type: "ops.check"
    title: "Weekday morning health check"
    fields:
      focus: "git-status-and-ci"
    skip_if_running: true
budget:
  max_concurrency: 1
  max_retries: 1
  max_hops: 2
`, rt),
		"bots/ops-watch-bot/SOUL.md": `# Scheduled Ops Watcher

Run strictly read-only checks.
- Inspect repository health, open PRs/CI status, or service logs as requested.
- If anomalies require human action, call ` + "`hydra task ask`" + ` with clear options.
- Otherwise summarize status concisely via ` + "`hydra task complete`" + `.
`,
		"bots/ops-watch-bot/MEMORY.md": "# Ops Watcher Memory\n\nRecord known benign warnings and baseline health signals.\n",
	}
}

func prCIHardenedPackFiles(cli, model, effort string) map[string]string {
	files := devPRFlowPackFiles(cli, model, effort)
	rtWatch := runtimeYAML(cli, model, effort, 600)
	files["task-types.yaml"] = `version: 1
types:
  dev.code:
    description: "Implement a scoped change in an isolated git worktree and open a PR"
    fields:
      kind:
        type: enum
        values: ["feature", "bugfix", "refactor"]
        default: "feature"
      base_branch:
        type: string
        default: "main"
      acceptance:
        type: "string[]"
        required: true
  code.review:
    description: "Independent review of PR diff, tests, and security invariants"
    fields:
      branch:
        type: string
        required: true
      pr_url:
        type: string
        required: true
  ci.watch:
    description: "Periodic check of open PR CI pipelines and merge queue readiness"
    fields:
      base_branch:
        type: string
        default: "main"
  pr.merge:
    description: "Merge an approved, CI-green PR into protected base branch"
    fields:
      branch:
        type: string
        required: true
      pr_url:
        type: string
        required: true
      base_branch:
        type: string
        default: "main"
`
	files["bots/ci-watch-bot/bot.yaml"] = fmt.Sprintf(`id: ci-watch-bot
name: "CI & PR Queue Watcher"
description: "Periodically inspects open PR checks and escalates red builds."
enabled: true
accepts: ["ci.watch"]
emits: ["finish"]
%s
workspace:
  mode: "readonly"
permissions:
  cli_permission: "default"
  actions:
    emit_tasks: true
    network: true
    notify_owner: true
  approval:
    on_start: false
    on_complete: false
triggers:
  - id: hourly-ci-sweep
    schedule: "0 * * * *"
    task_type: "ci.watch"
    title: "Hourly PR & CI status sweep"
    skip_if_running: true
budget:
  max_concurrency: 1
  max_retries: 1
  max_hops: 2
  rate_limit_per_hour: 4
`, rtWatch)
	files["bots/ci-watch-bot/SOUL.md"] = `# CI & PR Queue Watcher

Periodically inspect open PRs and CI status in read-only mode.
- Summarize failing checks or stale PRs cleanly.
- Call ` + "`hydra task ask`" + ` only when an Owner decision is genuinely needed.
- Always finish with ` + "`hydra task complete`" + `.
`
	files["bots/ci-watch-bot/MEMORY.md"] = "# CI Watcher Memory\n\nRecord flaky test signatures and CI workflow names.\n"
	return files
}
