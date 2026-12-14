package taskhub

import (
	"fmt"
	"os"
	"strings"
)

const (
	PackSolo         = "solo"
	PackDevPRFlow    = "dev-pr-flow"
	PackCronOps      = "cron-ops"
	PackPRCIHardened = "pr-ci-hardened"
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
// (either ~/.actrl for Global scope or <projectRoot>/.actrl for Project scope)
// and returns the exact list of newly created bot IDs (never pre-existing bots).
func InitStarterPack(targetBaseDir, packName string, enabledCLIs []string) ([]string, error) {
	cli, model, effort := pickDefaultRuntime(enabledCLIs)

	switch strings.TrimSpace(packName) {
	case PackSolo:
		return writePackFiles(targetBaseDir, soloPackFiles(cli, model, effort))
	case PackDevPRFlow:
		return writePackFiles(targetBaseDir, devPRFlowPackFiles(cli, model, effort))
	case PackCronOps:
		return writePackFiles(targetBaseDir, cronOpsPackFiles(cli, model, effort))
	case PackPRCIHardened:
		return writePackFiles(targetBaseDir, prCIHardenedPackFiles(cli, model, effort))
	default:
		return nil, fmt.Errorf("unknown starter pack %q (expected solo | dev-pr-flow | cron-ops | pr-ci-hardened)", packName)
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
- Report key milestones using ` + "`actrl task progress`" + `.
- If blocked or needing an Owner decision, call ` + "`actrl task ask`" + ` instead of guessing.
- Optionally emit a structured terminal handoff to Human via ` + "`actrl task emit --type finish --title \"...\" --field summary=\"...\"`" + ` (add ` + "`--field requires_ack=true`" + ` if Human sign-off is required).
- When finished, call ` + "`actrl task complete --summary \"...\"`" + ` with a crisp summary of results.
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
4. Emit a downstream ` + "`code.review`" + ` task via ` + "`actrl task emit --type code.review --field branch=<branch>`" + `.
5. Finalize with ` + "`actrl task complete --summary \"...\" --deliverable branch=<branch>`" + `.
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
- If blocking defects exist, emit a ` + "`dev.code`" + ` task with exact reproduction steps and required fixes.
- If all checks pass, emit a ` + "`pr.merge`" + ` task with the branch and PR URL.
- Always conclude with ` + "`actrl task complete`" + `.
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
- If conflicts exist or CI is red, call ` + "`actrl task ask`" + ` with a concise decision summary.
- Emit a terminal ` + "`finish`" + ` handoff to Human via ` + "`actrl task emit --type finish --title \"...\" --field summary=\"...\"`" + ` with final PR/release links.
- Complete with a clear merge summary and PR link so the Owner can approve in one click.
`,
		"bots/merge-bot/MEMORY.md": "# Merge Bot Memory\n\nTrack merge policies, branch protection rules, and release checklists.\n",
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
- If anomalies require human action, call ` + "`actrl task ask`" + ` with clear options.
- Otherwise summarize status concisely via ` + "`actrl task complete`" + `.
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
- Call ` + "`actrl task ask`" + ` only when an Owner decision is genuinely needed.
- Always finish with ` + "`actrl task complete`" + `.
`
	files["bots/ci-watch-bot/MEMORY.md"] = "# CI Watcher Memory\n\nRecord flaky test signatures and CI workflow names.\n"
	return files
}
