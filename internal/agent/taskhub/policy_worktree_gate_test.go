package taskhub

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func TestPolicyIntersectionAndEscalationRejection(t *testing.T) {
	cfg := &config.Config{
		EnabledCLIs: []string{"agy"},
		CLIPolicies: map[string]config.CLIPolicy{
			"agy": {
				DefaultPermission: "workspace-write",
				AllowFullAccess:   false,
				AllowedModels:     []string{"gemini-4-neon", "gemini-4-flash"},
			},
		},
	}
	bot := BotSpec{
		ID:        "dev-bot",
		Runtime:   BotRuntimeSpec{CLI: "agy", Model: "gemini-4-neon", Effort: "high"},
		Workspace: BotWorkspaceSpec{Mode: WorkspaceWorktree},
		Permissions: BotPermissionsSpec{
			CLIPermission: "workspace-write",
			Actions:       BotActionsSpec{EmitTasks: true, NotifyOwner: true},
			Approval:      BotApprovalSpec{OnStart: false, OnComplete: false},
		},
	}

	// Narrowing worktree -> readonly and enabling approval.on_complete succeeds.
	tTrue := true
	eff, err := ResolveEffectivePolicy(cfg, bot, &protocol.TaskPermissionGrant{
		WorkspaceMode:      WorkspaceReadOnly,
		ApprovalOnComplete: &tTrue,
	}, &protocol.TaskRuntimeOverride{
		Model:  "gemini-4-flash",
		Effort: "low",
	})
	if err != nil {
		t.Fatalf("narrowing failed: %v", err)
	}
	if eff.WorkspaceMode != WorkspaceReadOnly || eff.CLIPermission != CLIPermWorkspaceWrite || !eff.ApprovalOnComplete || eff.Model != "gemini-4-flash" {
		t.Fatalf("unexpected effective policy: %+v", eff)
	}

	// Escalating workspace_mode worktree -> direct must fail.
	if _, err := ResolveEffectivePolicy(cfg, bot, &protocol.TaskPermissionGrant{WorkspaceMode: WorkspaceDirect}, nil); err == nil {
		t.Fatalf("expected workspace escalation error")
	}

	// Escalating cli_permission to full-access must fail.
	if _, err := ResolveEffectivePolicy(cfg, bot, &protocol.TaskPermissionGrant{CLIPermission: "full-access"}, nil); err == nil {
		t.Fatalf("expected cli_permission escalation error")
	}

	// Disallowed model override must fail.
	if _, err := ResolveEffectivePolicy(cfg, bot, nil, &protocol.TaskRuntimeOverride{Model: "forbidden-model"}); err == nil {
		t.Fatalf("expected disallowed model error")
	}

	// inherit_worktree + workspace-write must be preserved (backed by post-run readonly-clean-tree).
	reviewBot := BotSpec{
		ID:        "review-bot",
		Runtime:   BotRuntimeSpec{CLI: "agy", Model: "gemini-4-neon", Effort: "high"},
		Workspace: BotWorkspaceSpec{Mode: WorkspaceInheritWorktree},
		Permissions: BotPermissionsSpec{
			CLIPermission: CLIPermWorkspaceWrite,
			Actions:       BotActionsSpec{EmitTasks: true, NotifyOwner: true},
		},
	}
	effRev, err := ResolveEffectivePolicy(cfg, reviewBot, nil, nil)
	if err != nil {
		t.Fatalf("resolve review-bot policy: %v", err)
	}
	if effRev.WorkspaceMode != WorkspaceInheritWorktree || effRev.CLIPermission != CLIPermWorkspaceWrite {
		t.Fatalf("expected inherit_worktree + workspace-write preserved, got %+v", effRev)
	}
	// Escalating inherit_worktree -> worktree must fail.
	if _, err := ResolveEffectivePolicy(cfg, reviewBot, &protocol.TaskPermissionGrant{WorkspaceMode: WorkspaceWorktree}, nil); err == nil {
		t.Fatalf("expected inherit_worktree -> worktree escalation error")
	}
	// Escalating workspace-write -> full-access must fail.
	if _, err := ResolveEffectivePolicy(cfg, reviewBot, &protocol.TaskPermissionGrant{CLIPermission: CLIPermFullAccess}, nil); err == nil {
		t.Fatalf("expected workspace-write -> full-access escalation error")
	}
	// Empty enabled_clis must fail closed.
	if _, err := ResolveEffectivePolicy(&config.Config{}, reviewBot, nil, nil); err == nil {
		t.Fatalf("expected empty enabled_clis to fail closed")
	}
}

func TestWorktreeProvisionSharedPathsEscapeAndCleanup(t *testing.T) {
	ctx := context.Background()
	repo := initTempGitRepo(t)

	// Create valid shared dependency dir inside repo.
	depsDir := filepath.Join(repo, "node_modules")
	if err := os.MkdirAll(depsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(depsDir, "marker.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create malicious symlink pointing outside repo.
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(repo, "evil_link")); err != nil {
		t.Fatal(err)
	}

	wtMgr := NewWorktreeManager(filepath.Join(t.TempDir(), "worktrees"), func(p string) bool {
		return isSubPath(p, repo)
	})

	// Escape via shared_paths symlink must fail cleanly.
	if _, _, err := wtMgr.Provision(ctx, repo, "dev-bot", "tsk-evil", "main", []string{"evil_link"}); err == nil {
		t.Fatalf("expected symlink escape shared_path to fail")
	}

	// Valid provision succeeds and symlinks node_modules.
	wtPath, branch, err := wtMgr.Provision(ctx, repo, "dev-bot", "tsk-123", "main", []string{"node_modules"})
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if branch != "hydra/dev-bot/tsk-123" {
		t.Fatalf("unexpected branch %q", branch)
	}
	if data, err := os.ReadFile(filepath.Join(wtPath, "node_modules", "marker.txt")); err != nil || string(data) != "ok" {
		t.Fatalf("expected symlinked node_modules/marker.txt, err=%v data=%q", err, data)
	}

	// Refusing to cleanup unmanaged directory outside baseDir.
	if err := wtMgr.Cleanup(ctx, repo, outside); err == nil {
		t.Fatalf("expected cleanup of unmanaged dir to be rejected")
	}

	// Detached worktree fallback succeeds even for a branch already checked out in wtPath.
	detPath, err := wtMgr.ProvisionDetached(ctx, repo, "tsk-review-fallback", branch, []string{"node_modules"})
	if err != nil {
		t.Fatalf("ProvisionDetached on checked-out branch: %v", err)
	}
	if err := wtMgr.Cleanup(ctx, repo, detPath); err != nil {
		t.Fatalf("Cleanup detached: %v", err)
	}

	// Cleanup managed worktree succeeds.
	if err := wtMgr.Cleanup(ctx, repo, wtPath); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Fatalf("expected worktree dir removed")
	}
}

func TestCommandGatesPassFailTimeout(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	res, ok := RunCommandGates(ctx, dir, []CommandGateSpec{
		{Name: "pass-check", Cmd: "echo hello-ok", TimeoutSec: 5},
		{Name: "fail-check", Cmd: "echo boom >&2; exit 2", TimeoutSec: 5},
		{Name: "should-not-run", Cmd: "echo skipped", TimeoutSec: 5},
	})
	if ok || len(res) != 2 || !res[0].Passed || res[1].Passed || res[1].ExitCode != 2 {
		t.Fatalf("unexpected gate results: ok=%v res=%+v", ok, res)
	}

	// Timeout check kills child cleanly.
	resTO, okTO := RunCommandGates(ctx, dir, []CommandGateSpec{
		{Name: "slow-check", Cmd: "sleep 10", TimeoutSec: 1},
	})
	if okTO || len(resTO) != 1 || !resTO[0].TimedOut {
		t.Fatalf("expected timeout gate failure, got ok=%v res=%+v", okTO, resTO)
	}
}

func TestCronScheduleParsingAndDue(t *testing.T) {
	cs, err := ParseCron("30 9 * * 1-5")
	if err != nil {
		t.Fatalf("ParseCron: %v", err)
	}
	// Monday 2026-12-14 09:30 UTC
	mon := time.Date(2026, 12, 14, 9, 30, 12, 0, time.UTC)
	due, fireAt, err := cs.IsDue(0, mon, "UTC")
	if err != nil || !due {
		t.Fatalf("expected due on Monday 09:30, got due=%v err=%v", due, err)
	}
	// Already fired at this minute -> not due again.
	due2, _, err := cs.IsDue(fireAt.Unix(), mon.Add(20*time.Second), "UTC")
	if err != nil || due2 {
		t.Fatalf("expected not due twice in same minute, got due=%v err=%v", due2, err)
	}
	// Sunday -> not due.
	sun := time.Date(2026, 12, 13, 9, 30, 0, 0, time.UTC)
	due3, _, _ := cs.IsDue(0, sun, "UTC")
	if due3 {
		t.Fatalf("expected not due on Sunday")
	}
}
