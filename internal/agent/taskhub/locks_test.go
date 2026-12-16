package taskhub

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"testing"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
)

func TestValidateLockTemplate(t *testing.T) {
	valid := []string{
		"gpu-slot",
		"git-branch:{{fields.target_branch}}",
		"deploy:{{fields.env}}:{{task.project_root}}",
		"group:{{task.task_group_id}}:{{task.type}}:{{task.id}}",
		"svc:{{fields.service_name}}:{{fields.shard-id}}",
	}
	for _, tmpl := range valid {
		if err := ValidateLockTemplate(tmpl); err != nil {
			t.Errorf("ValidateLockTemplate(%q) unexpected error: %v", tmpl, err)
		}
	}

	invalid := []string{
		"",
		"   ",
		"bad\nkey",
		"bad\rkey",
		"bad\x00key",
		"deploy:{{fields.env",
		"deploy:fields.env}}",
		"deploy:{{}}",
		"deploy:{{{fields.env}}}",
		"deploy:{{fields.env}}}",
		"deploy:{fields.env}}",
		"deploy:{{ fields.env }}",
		"deploy:{{unknown.foo}}",
		"deploy:{{task.title}}",
		"deploy:{{fields.}}",
		"deploy:{{fields.a.b}}",
		"deploy:{{fields.1bad}}",
		"deploy:{{fields.bad/name}}",
	}
	for _, tmpl := range invalid {
		if err := ValidateLockTemplate(tmpl); err == nil {
			t.Errorf("ValidateLockTemplate(%q) expected error, got nil", tmpl)
		}
	}
}

func TestResolveTargetBranch(t *testing.T) {
	defaultBot := BotSpec{
		ID:        "dev-bot",
		Workspace: BotWorkspaceSpec{Mode: WorkspaceBranchWorktree},
	}

	// 1. Default reads target_branch from task.Fields before groupCtx and base_branch.
	br, cf := ResolveTargetBranch(defaultBot, Task{
		Fields: map[string]any{"target_branch": "feat/task", "base_branch": "dev"},
	}, map[string]any{"target_branch": "feat/group", "base_branch": "main"})
	if br != "feat/task" || cf != "" {
		t.Fatalf("got (%q, %q), want (feat/task, \"\")", br, cf)
	}

	// 2. Default falls back to groupCtx target_branch before task base_branch.
	br, _ = ResolveTargetBranch(defaultBot, Task{
		Fields: map[string]any{"base_branch": "dev"},
	}, map[string]any{"target_branch": "feat/group"})
	if br != "feat/group" {
		t.Fatalf("got %q, want feat/group", br)
	}

	// 3. Default falls back to base_branch in task.Fields then groupCtx.
	br, _ = ResolveTargetBranch(defaultBot, Task{
		Fields: map[string]any{"base_branch": "feat/from-task-base"},
	}, map[string]any{"base_branch": "feat/from-group-base"})
	if br != "feat/from-task-base" {
		t.Fatalf("got %q, want feat/from-task-base", br)
	}
	br, _ = ResolveTargetBranch(defaultBot, Task{}, map[string]any{"base_branch": "feat/from-group-base"})
	if br != "feat/from-group-base" {
		t.Fatalf("got %q, want feat/from-group-base", br)
	}

	// 4. Custom BranchField & CreateFromField.
	customBot := BotSpec{
		ID: "feature-bot",
		Workspace: BotWorkspaceSpec{
			Mode:            WorkspaceBranchWorktree,
			BranchField:     "feature_branch",
			CreateFromField: "create_from",
		},
	}
	br, cf = ResolveTargetBranch(customBot, Task{
		Fields: map[string]any{"feature_branch": "feat/custom"},
	}, map[string]any{"create_from": "dev"})
	if br != "feat/custom" || cf != "dev" {
		t.Fatalf("got (%q, %q), want (feat/custom, dev)", br, cf)
	}

	// Custom BranchField must NOT silently hijack base_branch when missing.
	br, _ = ResolveTargetBranch(customBot, Task{
		Fields: map[string]any{"base_branch": "dev"},
	}, map[string]any{"base_branch": "main"})
	if br != "" {
		t.Fatalf("expected empty branch when custom branch_field is missing, got %q", br)
	}
}

func TestResolveTaskLocksPrimitivesMergeImplicitAndFailClosed(t *testing.T) {
	bot := BotSpec{
		ID: "deploy-bot",
		Workspace: BotWorkspaceSpec{
			Mode: WorkspaceBranchWorktree,
		},
		Budget: BotBudgetSpec{
			Locks: []ResourceLockSpec{
				{Key: "git-branch:{{fields.target_branch}}", Limit: 4},
				{Key: "deploy:{{fields.env}}:{{fields.shard}}:{{fields.dry_run}}:{{fields.pr_num}}", Limit: 3},
				{Key: "deploy:{{fields.env}}:{{fields.shard}}:{{fields.dry_run}}:{{fields.pr_num}}", Limit: 2},
				{Key: "group:{{task.task_group_id}}:{{task.type}}:{{task.id}}", Limit: 0}, // defaults to 1
			},
		},
	}

	task := Task{
		ID:          "tsk-1",
		Type:        "deploy.run",
		ProjectRoot: "/repo/a",
		TaskGroupID: "tg-42",
		Fields: map[string]any{
			"env":     "prod",
			"shard":   float64(7),
			"dry_run": false,
		},
	}
	groupCtx := map[string]any{
		"target_branch": "feat/issue-5",
		"pr_num":        json.Number("128"),
	}

	locks, err := ResolveTaskLocks(bot, task, groupCtx)
	if err != nil {
		t.Fatalf("ResolveTaskLocks: %v", err)
	}
	want := []ResolvedLock{
		{Key: "deploy:prod:7:false:128", Limit: 2},
		{Key: "git-branch:feat/issue-5", Limit: 1}, // implicit limit 1 beats explicit limit 4
		{Key: "group:tg-42:deploy.run:tsk-1", Limit: 1},
	}
	if len(locks) != len(want) {
		t.Fatalf("got %d locks %+v, want %+v", len(locks), locks, want)
	}
	for i := range want {
		if locks[i] != want[i] {
			t.Fatalf("locks[%d] = %+v, want %+v", i, locks[i], want[i])
		}
	}

	// Implicit WorkspaceDirect locks: project root and global.
	directBot := BotSpec{
		ID:        "direct-bot",
		Workspace: BotWorkspaceSpec{Mode: WorkspaceDirect},
	}
	projLocks, err := ResolveTaskLocks(directBot, Task{ID: "tsk-p", ProjectRoot: "/repo/a"}, nil)
	if err != nil || len(projLocks) != 1 || projLocks[0] != (ResolvedLock{Key: "workspace-direct:/repo/a", Limit: 1}) {
		t.Fatalf("unexpected direct project locks: %+v err=%v", projLocks, err)
	}
	globalLocks, err := ResolveTaskLocks(directBot, Task{ID: "tsk-g", ProjectRoot: ""}, nil)
	if err != nil || len(globalLocks) != 1 || globalLocks[0] != (ResolvedLock{Key: "workspace-direct:global", Limit: 1}) {
		t.Fatalf("unexpected direct global locks: %+v err=%v", globalLocks, err)
	}

	// Fail-closed cases:
	// 1. Missing placeholder -> error (never silently skip).
	if _, err := ResolveTaskLocks(BotSpec{
		ID:     "b",
		Budget: BotBudgetSpec{Locks: []ResourceLockSpec{{Key: "env:{{fields.missing}}", Limit: 1}}},
	}, Task{ID: "t1"}, nil); err == nil {
		t.Fatalf("expected error for missing placeholder")
	}

	// 2. Empty task.task_group_id -> error.
	if _, err := ResolveTaskLocks(BotSpec{
		ID:     "b",
		Budget: BotBudgetSpec{Locks: []ResourceLockSpec{{Key: "grp:{{task.task_group_id}}", Limit: 1}}},
	}, Task{ID: "t1", TaskGroupID: ""}, nil); err == nil {
		t.Fatalf("expected error for empty task_group_id")
	}

	// 3. Reject non-primitive map/slice even when groupCtx has string fallback.
	for _, badVal := range []any{[]string{"a"}, map[string]any{"k": "v"}, math.NaN(), math.Inf(1)} {
		if _, err := ResolveTaskLocks(BotSpec{
			ID:     "b",
			Budget: BotBudgetSpec{Locks: []ResourceLockSpec{{Key: "x:{{fields.v}}", Limit: 1}}},
		}, Task{ID: "t1", Fields: map[string]any{"v": badVal}}, map[string]any{"v": "fallback"}); err == nil {
			t.Fatalf("expected error for non-primitive value %#v", badVal)
		}
	}

	// 4. branch_worktree without target branch -> error.
	if _, err := ResolveTaskLocks(BotSpec{
		ID:        "b",
		Workspace: BotWorkspaceSpec{Mode: WorkspaceBranchWorktree},
	}, Task{ID: "t1"}, nil); err == nil {
		t.Fatalf("expected error for branch_worktree missing target branch")
	}

	// 5. branch_worktree with unsafe git ref -> error.
	if _, err := ResolveTaskLocks(BotSpec{
		ID:        "b",
		Workspace: BotWorkspaceSpec{Mode: WorkspaceBranchWorktree},
	}, Task{ID: "t1", Fields: map[string]any{"target_branch": "../evil"}}, nil); err == nil {
		t.Fatalf("expected error for branch_worktree invalid git ref")
	}
}

func TestConfigHashBackwardCompatibilityAndValidateRegistry(t *testing.T) {
	legacyBot := BotSpec{
		ID:      "dev-bot",
		Name:    "Dev Bot",
		Accepts: []string{"dev.code"},
		Emits:   []string{"code.review"},
		Runtime: BotRuntimeSpec{CLI: "agy", Model: "gemini-4-neon", Effort: "high"},
		Workspace: BotWorkspaceSpec{
			Mode:        WorkspaceWorktree,
			SharedPaths: []string{"node_modules"},
			RetainHours: 24,
		},
		Permissions: BotPermissionsSpec{
			CLIPermission: CLIPermWorkspaceWrite,
			Actions:       BotActionsSpec{EmitTasks: true, Network: true, NotifyOwner: true},
		},
		Budget: BotBudgetSpec{
			MaxConcurrency: 2,
			MaxRetries:     1,
			MaxHops:        8,
		},
	}
	refTypes := map[string]TaskTypeSpec{
		"dev.code": {Name: "dev.code", Description: "Dev task"},
	}

	// Compute the exact legacy JSON hash envelope (before BranchField, CreateFromField, and Budget.Locks existed).
	type legacyWorkspace struct {
		Mode        string   `json:"mode"`
		SharedPaths []string `json:"shared_paths,omitempty"`
		RetainHours int      `json:"retain_hours,omitempty"`
	}
	type legacyBudget struct {
		MaxConcurrency int    `json:"max_concurrency,omitempty"`
		MaxRetries     int    `json:"max_retries,omitempty"`
		RetryStrategy  string `json:"retry_strategy,omitempty"`
		MaxHops        int    `json:"max_hops,omitempty"`
		MaxQueued      int    `json:"max_queued,omitempty"`
		RateLimitPerHr int    `json:"rate_limit_per_hour,omitempty"`
	}
	type legacyEnvelope struct {
		ID          string                  `json:"id"`
		Name        string                  `json:"name"`
		Accepts     []string                `json:"accepts"`
		Emits       []string                `json:"emits"`
		Runtime     BotRuntimeSpec          `json:"runtime"`
		Workspace   legacyWorkspace         `json:"workspace"`
		Permissions BotPermissionsSpec      `json:"permissions"`
		Gates       BotGatesSpec            `json:"gates"`
		Triggers    []CronTriggerSpec       `json:"triggers"`
		Budget      legacyBudget            `json:"budget"`
		SoulMD      string                  `json:"soul_md"`
		Types       map[string]TaskTypeSpec `json:"types"`
	}
	legacyBytes, err := json.Marshal(legacyEnvelope{
		ID:      legacyBot.ID,
		Name:    legacyBot.Name,
		Accepts: legacyBot.Accepts,
		Emits:   legacyBot.Emits,
		Runtime: legacyBot.Runtime,
		Workspace: legacyWorkspace{
			Mode:        legacyBot.Workspace.Mode,
			SharedPaths: legacyBot.Workspace.SharedPaths,
			RetainHours: legacyBot.Workspace.RetainHours,
		},
		Permissions: legacyBot.Permissions,
		Gates:       legacyBot.Gates,
		Triggers:    legacyBot.Triggers,
		Budget: legacyBudget{
			MaxConcurrency: legacyBot.Budget.MaxConcurrency,
			MaxRetries:     legacyBot.Budget.MaxRetries,
			RetryStrategy:  legacyBot.Budget.RetryStrategy,
			MaxHops:        legacyBot.Budget.MaxHops,
			MaxQueued:      legacyBot.Budget.MaxQueued,
			RateLimitPerHr: legacyBot.Budget.RateLimitPerHr,
		},
		SoulMD: "# Soul\n",
		Types:  refTypes,
	})
	if err != nil {
		t.Fatal(err)
	}
	legacySum := sha256.Sum256(legacyBytes)
	wantHash := hex.EncodeToString(legacySum[:])

	gotHash, err := ComputeBotConfigHash(legacyBot, "# Soul\n", refTypes)
	if err != nil {
		t.Fatalf("ComputeBotConfigHash: %v", err)
	}
	if gotHash != wantHash {
		t.Fatalf("ComputeBotConfigHash backward compatibility broken:\ngot:  %s\nwant: %s", gotHash, wantHash)
	}

	// Adding locks or branch_field must change ConfigHash.
	withLock := legacyBot
	withLock.Budget.Locks = []ResourceLockSpec{{Key: "deploy:{{fields.env}}", Limit: 1}}
	lockHash, err := ComputeBotConfigHash(withLock, "# Soul\n", refTypes)
	if err != nil || lockHash == gotHash {
		t.Fatalf("expected adding budget.locks to change ConfigHash, err=%v", err)
	}

	// ValidateRegistry checks for branch_worktree, field identifiers, and locks.
	cfg := &config.Config{EnabledCLIs: []string{"agy"}}
	mkReg := func(scopeRoot string, isGit bool, bot BotSpec) *ScopeRegistry {
		return &ScopeRegistry{
			ScopeRoot: scopeRoot,
			IsGitRepo: isGit,
			TaskTypes: map[string]TaskTypeSpec{"dev.code": {Name: "dev.code"}},
			Bots:      map[string]BotSpec{bot.ID: bot},
		}
	}

	validBranchBot := BotSpec{
		ID:          "branch-bot",
		Accepts:     []string{"dev.code"},
		Runtime:     BotRuntimeSpec{CLI: "agy"},
		Workspace:   BotWorkspaceSpec{Mode: WorkspaceBranchWorktree, BranchField: "target_branch", CreateFromField: "base_branch"},
		Permissions: BotPermissionsSpec{CLIPermission: CLIPermWorkspaceWrite},
		Budget:      BotBudgetSpec{Locks: []ResourceLockSpec{{Key: "deploy:{{fields.env}}", Limit: 2}}},
	}
	if rep := ValidateRegistry(mkReg("/repo", true, validBranchBot), cfg); !rep.Valid {
		t.Fatalf("expected valid branch_worktree bot in git repo, got errors: %v", rep.Errors)
	}
	if rep := ValidateRegistry(mkReg("/non-git", false, validBranchBot), cfg); rep.Valid {
		t.Fatalf("expected branch_worktree rejected on non-Git project")
	}

	// Non-Git project & Global scope continue allowing none | readonly | direct.
	for _, mode := range []string{WorkspaceNone, WorkspaceReadOnly, WorkspaceDirect} {
		b := validBranchBot
		b.Workspace = BotWorkspaceSpec{Mode: mode}
		if rep := ValidateRegistry(mkReg("/non-git", false, b), cfg); !rep.Valid {
			t.Fatalf("expected mode %q allowed on non-Git project, got %v", mode, rep.Errors)
		}
		if rep := ValidateRegistry(mkReg("", false, b), cfg); !rep.Valid {
			t.Fatalf("expected mode %q allowed on Global scope, got %v", mode, rep.Errors)
		}
	}

	// Invalid branch_field / create_from_field / lock template / negative limit rejected.
	badFieldBot := validBranchBot
	badFieldBot.Workspace.BranchField = "bad.field"
	if rep := ValidateRegistry(mkReg("/repo", true, badFieldBot), cfg); rep.Valid {
		t.Fatalf("expected invalid branch_field rejected")
	}

	badCreateFromBot := validBranchBot
	badCreateFromBot.Workspace.CreateFromField = "../bad"
	if rep := ValidateRegistry(mkReg("/repo", true, badCreateFromBot), cfg); rep.Valid {
		t.Fatalf("expected invalid create_from_field rejected")
	}

	badLockBot := validBranchBot
	badLockBot.Budget.Locks = []ResourceLockSpec{{Key: "bad:{{unknown.key}}", Limit: 1}}
	if rep := ValidateRegistry(mkReg("/repo", true, badLockBot), cfg); rep.Valid {
		t.Fatalf("expected invalid lock template rejected")
	}

	negLimitBot := validBranchBot
	negLimitBot.Budget.Locks = []ResourceLockSpec{{Key: "gpu-slot", Limit: -1}}
	if rep := ValidateRegistry(mkReg("/repo", true, negLimitBot), cfg); rep.Valid {
		t.Fatalf("expected negative lock limit rejected")
	}
}
