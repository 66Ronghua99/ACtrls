package taskhub

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func extractTokenFromPrompt(t *testing.T, prompt string) string {
	t.Helper()
	const marker = `--token-file "`
	idx := strings.Index(prompt, marker)
	if idx < 0 {
		t.Fatalf("missing %s in prompt", marker)
	}
	rest := prompt[idx+len(marker):]
	end := strings.Index(rest, `"`)
	if end <= 0 {
		t.Fatalf("unterminated token file path in prompt")
	}
	b, err := os.ReadFile(rest[:end])
	if err != nil {
		t.Fatalf("read token file %q: %v", rest[:end], err)
	}
	return strings.TrimSpace(string(b))
}

func trustAllBots(t *testing.T, mgr *Manager, scopeRoot string) {
	t.Helper()
	ctx := context.Background()
	resp, err := mgr.ListBots(ctx, scopeRoot)
	if err != nil {
		t.Fatalf("ListBots(%q): %v", scopeRoot, err)
	}
	for _, b := range resp.Bots {
		if b.ScopeRoot != scopeRoot {
			continue
		}
		if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{
			ScopeRoot:  b.ScopeRoot,
			BotID:      b.ID,
			ConfigHash: b.ConfigHash,
		}, "owner"); err != nil {
			t.Fatalf("TrustBot(%s): %v", b.ID, err)
		}
	}
}

func TestStoreMigrateLegacyPermissionGrants(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "tasks.db")
	st, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	task, err := st.CreateTask(ctx, Task{
		Type:        "code.review",
		Title:       "Legacy readonly-auto task",
		ProjectRoot: "/tmp/proj",
		Status:      TaskStatusReady,
		CreatedBy:   "owner",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	legacyJSON := `{"workspace_mode":"inherit_worktree","cli_permission":"readonly-auto","network":true,"emit_tasks":true}`
	if _, err := st.db.Exec(`UPDATE tasks SET permission_grant_json = ? WHERE id = ?`, legacyJSON, task.ID); err != nil {
		t.Fatalf("inject legacy permission_grant_json: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// First re-open runs migration.
	st2, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("re-open Store (1): %v", err)
	}
	var rawAfter string
	if err := st2.db.QueryRow(`SELECT permission_grant_json FROM tasks WHERE id = ?`, task.ID).Scan(&rawAfter); err != nil {
		t.Fatalf("query migrated row: %v", err)
	}
	if strings.Contains(rawAfter, "readonly-auto") || strings.Contains(rawAfter, `"network"`) {
		t.Fatalf("expected readonly-auto rewritten and network stripped, got %s", rawAfter)
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(rawAfter), &obj); err != nil {
		t.Fatalf("unmarshal migrated json: %v", err)
	}
	if obj["cli_permission"] != CLIPermWorkspaceWrite {
		t.Fatalf("expected cli_permission=%q, got %v", CLIPermWorkspaceWrite, obj["cli_permission"])
	}
	loaded, err := st2.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if loaded.PermissionGrant == nil || loaded.PermissionGrant.CLIPermission != CLIPermWorkspaceWrite {
		t.Fatalf("unexpected loaded PermissionGrant: %+v", loaded.PermissionGrant)
	}

	// Verify migrated grant passes ResolveEffectivePolicy cleanly.
	cfg := &config.Config{EnabledCLIs: []string{"agy"}}
	bot := BotSpec{
		ID:        "review-bot",
		Runtime:   BotRuntimeSpec{CLI: "agy"},
		Workspace: BotWorkspaceSpec{Mode: WorkspaceInheritWorktree},
		Permissions: BotPermissionsSpec{
			CLIPermission: CLIPermWorkspaceWrite,
			Actions:       BotActionsSpec{EmitTasks: true},
		},
	}
	eff, err := ResolveEffectivePolicy(cfg, bot, loaded.PermissionGrant, nil)
	if err != nil {
		t.Fatalf("ResolveEffectivePolicy on migrated grant: %v", err)
	}
	if eff.CLIPermission != CLIPermWorkspaceWrite || eff.WorkspaceMode != WorkspaceInheritWorktree {
		t.Fatalf("unexpected effective policy: %+v", eff)
	}
	if err := st2.Close(); err != nil {
		t.Fatalf("Close st2: %v", err)
	}

	// Second re-open is idempotent.
	st3, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("re-open Store (2): %v", err)
	}
	defer st3.Close()
	var rawAfterSecond string
	if err := st3.db.QueryRow(`SELECT permission_grant_json FROM tasks WHERE id = ?`, task.ID).Scan(&rawAfterSecond); err != nil {
		t.Fatalf("query second open: %v", err)
	}
	if rawAfterSecond != rawAfter {
		t.Fatalf("expected idempotent migration: first=%s second=%s", rawAfter, rawAfterSecond)
	}
}

func TestCleanTreeNonGitSkippedAndGatePassedDetail(t *testing.T) {
	ctx := context.Background()
	nonGitDir := t.TempDir()
	// Resolve symlinks on macOS (/var -> /private/var) so CanonicalProjectRoot matches.
	if resolved, err := filepath.EvalSymlinks(nonGitDir); err == nil {
		nonGitDir = resolved
	}
	gitRepo := initTempGitRepo(t)
	globalDir := t.TempDir()

	cfg, g := newTestGuard(t, []string{nonGitDir, gitRepo})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// 1. Non-git readonly bot with workspace-write -> emits explicit skipped (non-git) gate event.
	roDir := filepath.Join(nonGitDir, ".hydra", "bots", "ro-bot")
	if err := os.MkdirAll(roDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nonGitDir, ".hydra", "task-types.yaml"), []byte("version: 1\ntypes:\n  audit.check:\n    description: audit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roDir, "bot.yaml"), []byte(`id: ro-bot
name: RO Bot
accepts: [audit.check]
runtime:
  cli: agy
workspace:
  mode: readonly
permissions:
  cli_permission: workspace-write
  actions: { emit_tasks: false, notify_owner: false }
  approval: { on_start: false, on_complete: false }
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roDir, "SOUL.md"), []byte("Inspect read-only."), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Git worktree bot with command gate -> NEVER runs readonly-clean-tree, populates Detail["passed"] boolean.
	wtDir := filepath.Join(gitRepo, ".hydra", "bots", "wt-bot")
	if err := os.MkdirAll(wtDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitRepo, ".hydra", "task-types.yaml"), []byte("version: 1\ntypes:\n  dev.code:\n    description: dev\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, "bot.yaml"), []byte(`id: wt-bot
name: WT Bot
accepts: [dev.code]
runtime:
  cli: agy
workspace:
  mode: worktree
permissions:
  cli_permission: workspace-write
  actions: { emit_tasks: false, notify_owner: false }
  approval: { on_start: false, on_complete: false }
gates:
  commands:
    - name: smoke-check
      cmd: "echo ok"
      timeout_sec: 5
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, "SOUL.md"), []byte("Build features."), 0o600); err != nil {
		t.Fatal(err)
	}

	rt := &fakeRuntime{}
	var mu sync.Mutex
	tokByTask := make(map[string]string)
	startedCh := make(chan string, 4)
	rt.onCreate = func(_, _, _, prompt string, patch runtime.ConfigPatch) {
		if !patch.UseBotBroker {
			t.Errorf("expected UseBotBroker=true on Bot session create, got %+v", patch)
		}
		tok := extractTokenFromPrompt(t, prompt)
		mu.Lock()
		tokByTask[prompt] = tok
		mu.Unlock()
		startedCh <- tok
	}

	mgr := NewManager(cfg, g, st, rt, ManagerOptions{
		GlobalDir:   globalDir,
		WorktreeDir: filepath.Join(globalDir, "worktrees"),
		RunSockPath: filepath.Join(globalDir, "run.sock"),
		TokenDir:    filepath.Join(globalDir, "tokens"),
	})
	mgr.Start(ctx)
	defer mgr.Shutdown()

	trustAllBots(t, mgr, nonGitDir)
	trustAllBots(t, mgr, gitRepo)

	// Run non-git readonly task
	roTask, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		ProjectRoot: nonGitDir,
		Type:        "audit.check",
		Title:       "Non-git readonly audit",
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask(ro): %v", err)
	}
	var roTok string
	select {
	case roTok = <-startedCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for ro-bot start")
	}
	roRC, ok := mgr.LookupRunToken(roTok)
	if !ok {
		t.Fatalf("ro-bot run token missing")
	}
	compRO, gatesRO, err := mgr.CompleteRun(ctx, roRC, "audited", nil)
	if err != nil {
		t.Fatalf("CompleteRun(ro): %v", err)
	}
	if compRO.Status != TaskStatusCompleted {
		t.Fatalf("expected ro task completed, got %s", compRO.Status)
	}
	if len(gatesRO) != 1 || gatesRO[0].Name != "readonly-clean-tree" || !gatesRO[0].Passed || !gatesRO[0].Skipped {
		t.Fatalf("expected skipped readonly-clean-tree gate result, got %+v", gatesRO)
	}
	roDetail, err := mgr.GetTaskDetail(ctx, roTask.ID)
	if err != nil {
		t.Fatalf("GetTaskDetail(ro): %v", err)
	}
	var sawSkippedGateEvent bool
	for _, ev := range roDetail.Events {
		if ev.Kind == "gate" && ev.Summary == `Gate "readonly-clean-tree" skipped (non-git)` {
			if passed, ok := ev.Detail["passed"].(bool); !ok || !passed {
				t.Fatalf("expected Detail[passed]=true boolean on skipped gate event, got %+v", ev.Detail)
			}
			if skipped, ok := ev.Detail["skipped"].(bool); !ok || !skipped {
				t.Fatalf("expected Detail[skipped]=true boolean on skipped gate event, got %+v", ev.Detail)
			}
			sawSkippedGateEvent = true
		}
	}
	if !sawSkippedGateEvent {
		t.Fatalf("missing explicit non-git skipped gate event; events=%+v", roDetail.Events)
	}

	// Run git worktree task: modify worktree (committing worktree must NEVER fail/run readonly-clean-tree!)
	wtTask, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		ProjectRoot: gitRepo,
		Type:        "dev.code",
		Title:       "Worktree commit task",
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask(wt): %v", err)
	}
	var wtTok string
	select {
	case wtTok = <-startedCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for wt-bot start")
	}
	wtRC, ok := mgr.LookupRunToken(wtTok)
	if !ok {
		t.Fatalf("wt-bot run token missing")
	}
	// Dirty the worktree intentionally; worktree bots are allowed to write!
	if err := os.WriteFile(filepath.Join(wtRC.WorkDir, "feature.txt"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	compWT, gatesWT, err := mgr.CompleteRun(ctx, wtRC, "implemented", nil)
	if err != nil {
		t.Fatalf("CompleteRun(wt): %v", err)
	}
	if compWT.Status != TaskStatusCompleted {
		t.Fatalf("expected wt task completed, got %s", compWT.Status)
	}
	if len(gatesWT) != 1 || gatesWT[0].Name != "smoke-check" || !gatesWT[0].Passed {
		t.Fatalf("expected only smoke-check gate on worktree bot, got %+v", gatesWT)
	}
	wtDetail, err := mgr.GetTaskDetail(ctx, wtTask.ID)
	if err != nil {
		t.Fatalf("GetTaskDetail(wt): %v", err)
	}
	var sawCmdGateEvent bool
	for _, ev := range wtDetail.Events {
		if ev.Kind == "gate" {
			if strings.Contains(ev.Summary, "readonly-clean-tree") {
				t.Fatalf("committing worktree bot must NEVER run readonly-clean-tree, got %+v", ev)
			}
			if passed, ok := ev.Detail["passed"].(bool); !ok || !passed {
				t.Fatalf("expected Detail[passed]=true boolean on command gate event, got %+v", ev.Detail)
			}
			sawCmdGateEvent = true
		}
	}
	if !sawCmdGateEvent {
		t.Fatalf("missing command gate event; events=%+v", wtDetail.Events)
	}
}

func TestBotSummarySoulPreviewAndPermissionDecisionEvent(t *testing.T) {
	ctx := context.Background()
	repo := initTempGitRepo(t)
	globalDir := t.TempDir()

	cfg, g := newTestGuard(t, []string{repo})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	botDir := filepath.Join(repo, ".hydra", "bots", "obs-bot")
	if err := os.MkdirAll(botDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".hydra", "task-types.yaml"), []byte("version: 1\ntypes:\n  obs.task:\n    description: obs\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(botDir, "bot.yaml"), []byte(`id: obs-bot
name: Obs Bot
accepts: [obs.task]
runtime:
  cli: agy
workspace:
  mode: worktree
permissions:
  cli_permission: workspace-write
  actions: { emit_tasks: false, notify_owner: false }
  approval: { on_start: false, on_complete: false }
`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Write > 1500 multi-byte runes into SOUL.md.
	longSoul := strings.Repeat("测", 1800)
	if err := os.WriteFile(filepath.Join(botDir, "SOUL.md"), []byte(longSoul), 0o600); err != nil {
		t.Fatal(err)
	}

	rt := &fakeRuntime{}
	var evMu sync.Mutex
	var emittedEvents []string
	started := make(chan string, 1)
	rt.onCreate = func(sid, _, _, _ string, _ runtime.ConfigPatch) {
		started <- sid
	}

	mgr := NewManager(cfg, g, st, rt, ManagerOptions{
		GlobalDir:   globalDir,
		WorktreeDir: filepath.Join(globalDir, "worktrees"),
		RunSockPath: filepath.Join(globalDir, "run.sock"),
		TokenDir:    filepath.Join(globalDir, "tokens"),
		OnEvent: func(action string, payload any) {
			evMu.Lock()
			emittedEvents = append(emittedEvents, action)
			evMu.Unlock()
		},
	})
	mgr.Start(ctx)
	defer mgr.Shutdown()

	// 1. Verify SoulPreview is fresh and capped at <= 1500 UTF-8 runes.
	listResp, err := mgr.ListBots(ctx, repo)
	if err != nil {
		t.Fatalf("ListBots: %v", err)
	}
	var found *protocol.BotSummary
	for i := range listResp.Bots {
		if listResp.Bots[i].ID == "obs-bot" {
			found = &listResp.Bots[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("obs-bot not found in ListBots")
	}
	if !utf8.ValidString(found.SoulPreview) || utf8.RuneCountInString(found.SoulPreview) != 1500 {
		t.Fatalf("expected SoulPreview to be valid UTF-8 with 1500 runes, got %d runes", utf8.RuneCountInString(found.SoulPreview))
	}
	origHash := found.ConfigHash

	// Update SOUL.md on disk and verify ListBots reflects updated SoulPreview + ConfigHash immediately.
	if err := os.WriteFile(filepath.Join(botDir, "SOUL.md"), []byte("Fresh updated soul."), 0o600); err != nil {
		t.Fatal(err)
	}
	listResp2, err := mgr.ListBots(ctx, repo)
	if err != nil {
		t.Fatalf("ListBots(2): %v", err)
	}
	for _, b := range listResp2.Bots {
		if b.ID == "obs-bot" {
			if b.SoulPreview != "Fresh updated soul." {
				t.Fatalf("expected fresh SoulPreview, got %q", b.SoulPreview)
			}
			if b.ConfigHash == origHash {
				t.Fatalf("expected ConfigHash to change alongside SoulPreview")
			}
		}
	}

	// 2. Verify OnPermissionDecision emits structured permission.decision TaskEvent.
	trustAllBots(t, mgr, repo)
	task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		ProjectRoot: repo,
		Type:        "obs.task",
		Title:       "Permission decision observability",
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	var sid string
	select {
	case sid = <-started:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for obs-bot start")
	}

	// Wait until run session binding is registered in runsBySession.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.IsBotSession("agy", sid) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	rt.emitPermissionDecision("agy", sid, runtime.PermissionDecision{
		ToolTitle: "Run go test",
		ToolKind:  "execute",
		Verdict:   "auto_approved",
		OptionID:  "allow_once",
		Reason:    "auto_approve_tools",
	})

	detail, err := mgr.GetTaskDetail(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTaskDetail: %v", err)
	}
	var sawPermEvent bool
	for _, ev := range detail.Events {
		if ev.Kind == "permission.decision" {
			if ev.Detail["tool_title"] != "Run go test" || ev.Detail["tool_kind"] != "execute" ||
				ev.Detail["verdict"] != "auto_approved" || ev.Detail["option_id"] != "allow_once" ||
				ev.Detail["reason"] != "auto_approve_tools" {
				t.Fatalf("unexpected permission.decision detail: %+v", ev.Detail)
			}
			sawPermEvent = true
		}
	}
	if !sawPermEvent {
		t.Fatalf("expected permission.decision event in task detail, got %+v", detail.Events)
	}
}

func TestStageEmitMaxQueuedAndFanOutCap(t *testing.T) {
	ctx := context.Background()
	repo := initTempGitRepo(t)
	globalDir := t.TempDir()

	cfg, g := newTestGuard(t, []string{repo})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	typesYAML := `version: 1
types:
  parent.job:
    description: parent
  child.capped:
    description: child with max_queued
  child.fanout:
    description: child without max_queued
`
	if err := os.MkdirAll(filepath.Join(repo, ".hydra", "bots", "parent-bot"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".hydra", "bots", "capped-bot"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".hydra", "bots", "fanout-bot"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".hydra", "task-types.yaml"), []byte(typesYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".hydra", "bots", "parent-bot", "bot.yaml"), []byte(`id: parent-bot
name: Parent Bot
accepts: [parent.job]
emits: [child.capped, child.fanout]
runtime:
  cli: agy
workspace:
  mode: worktree
permissions:
  cli_permission: workspace-write
  actions: { emit_tasks: true, notify_owner: false }
  approval: { on_start: false, on_complete: false }
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".hydra", "bots", "capped-bot", "bot.yaml"), []byte(`id: capped-bot
name: Capped Bot
accepts: [child.capped]
runtime:
  cli: agy
workspace:
  mode: readonly
permissions:
  cli_permission: default
  actions: { emit_tasks: false, notify_owner: false }
  approval: { on_start: false, on_complete: false }
budget:
  max_queued: 2
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".hydra", "bots", "fanout-bot", "bot.yaml"), []byte(`id: fanout-bot
name: Fanout Bot
accepts: [child.fanout]
runtime:
  cli: agy
workspace:
  mode: readonly
permissions:
  cli_permission: default
  actions: { emit_tasks: false, notify_owner: false }
  approval: { on_start: false, on_complete: false }
`), 0o600); err != nil {
		t.Fatal(err)
	}

	rt := &fakeRuntime{}
	tokCh := make(chan string, 2)
	rt.onCreate = func(_, _, _, prompt string, _ runtime.ConfigPatch) {
		tokCh <- extractTokenFromPrompt(t, prompt)
	}

	mgr := NewManager(cfg, g, st, rt, ManagerOptions{
		GlobalDir:   globalDir,
		WorktreeDir: filepath.Join(globalDir, "worktrees"),
		RunSockPath: filepath.Join(globalDir, "run.sock"),
		TokenDir:    filepath.Join(globalDir, "tokens"),
	})
	mgr.Start(ctx)
	defer mgr.Shutdown()
	trustAllBots(t, mgr, repo)
	// Disable capped-bot so queued tasks stay queued during test.
	if err := mgr.SetBotEnabled(ctx, protocol.SetBotEnabledRequest{ScopeRoot: repo, BotID: "capped-bot", Enabled: false}); err != nil {
		t.Fatal(err)
	}

	// Pre-create 1 queued task for child.capped.
	if _, err := st.CreateTask(ctx, Task{
		Type:        "child.capped",
		Title:       "Already queued",
		ProjectRoot: repo,
		Status:      TaskStatusReady,
		CreatedBy:   "owner",
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		ProjectRoot: repo,
		Type:        "parent.job",
		Title:       "Parent fanout test",
	}, "owner"); err != nil {
		t.Fatalf("CreateTask(parent): %v", err)
	}
	var tok string
	select {
	case tok = <-tokCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for parent-bot start")
	}
	rc, ok := mgr.LookupRunToken(tok)
	if !ok {
		t.Fatalf("missing parent run token")
	}
	if rc.BotID != "parent-bot" {
		t.Fatalf("expected parent-bot run token, got bot %q", rc.BotID)
	}

	// 1. max_queued=2 counts both queued (1) + staged (1) = 2, so 2nd StageEmit for child.capped must fail!
	if _, err := mgr.StageEmit(ctx, rc, protocol.CreateTaskRequest{
		Type:  "child.capped",
		Title: "Staged #1 (reaches max_queued=2)",
	}); err != nil {
		t.Fatalf("first StageEmit(child.capped) failed: %v", err)
	}
	if _, err := mgr.StageEmit(ctx, rc, protocol.CreateTaskRequest{
		Type:  "child.capped",
		Title: "Staged #2 (exceeds max_queued=2)",
	}); err == nil || !strings.Contains(err.Error(), "queue limit (2)") {
		t.Fatalf("expected max_queued error counting queued+staged, got %v", err)
	}

	// 2. Per-run fan-out cap (32): 1 staged so far, 31 more succeed, 33rd fails!
	for i := 2; i <= maxStageEmitPerRun; i++ {
		if _, err := mgr.StageEmit(ctx, rc, protocol.CreateTaskRequest{
			Type:  "child.fanout",
			Title: fmt.Sprintf("Fanout #%d", i),
		}); err != nil {
			t.Fatalf("StageEmit #%d unexpectedly failed: %v", i, err)
		}
	}
	if _, err := mgr.StageEmit(ctx, rc, protocol.CreateTaskRequest{
		Type:  "child.fanout",
		Title: "Fanout #33 (exceeds cap)",
	}); err == nil || !strings.Contains(err.Error(), "fan-out limit (32)") {
		t.Fatalf("expected per-run emit fan-out limit error, got %v", err)
	}
}

func TestValidateRegistryEmptyEnabledCLIsFailClosed(t *testing.T) {
	reg := &ScopeRegistry{
		ScopeRoot: "/tmp/repo",
		IsGitRepo: true,
		TaskTypes: map[string]TaskTypeSpec{
			"dev.code": {Name: "dev.code"},
		},
		Bots: map[string]BotSpec{
			"dev-bot": {
				ID:          "dev-bot",
				Accepts:     []string{"dev.code"},
				Runtime:     BotRuntimeSpec{CLI: "agy"},
				Workspace:   BotWorkspaceSpec{Mode: WorkspaceWorktree},
				Permissions: BotPermissionsSpec{CLIPermission: CLIPermWorkspaceWrite},
			},
		},
	}
	rep := ValidateRegistry(reg, &config.Config{EnabledCLIs: nil})
	if rep.Valid || len(rep.Errors) == 0 {
		t.Fatalf("expected empty enabled_clis to fail closed in ValidateRegistry, got %+v", rep)
	}
}
