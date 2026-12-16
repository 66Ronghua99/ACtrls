package taskhub

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func TestSecurityRegressions(t *testing.T) {
	ctx := context.Background()

	// C2: ComputeBotConfigHash must fail closed on NaN / Inf / non-string map keys.
	t.Run("C2_ConfigHashFailsClosedOnNonJSONValues", func(t *testing.T) {
		badTypes := map[string]TaskTypeSpec{
			"bad.type": {
				Name: "bad.type",
				Fields: map[string]TaskFieldSpec{
					"x": {Type: "number", Default: math.NaN()},
				},
			},
		}
		if _, err := ComputeBotConfigHash(BotSpec{ID: "b1"}, "soul", badTypes); err == nil {
			t.Fatalf("expected ComputeBotConfigHash to fail on NaN default")
		}
	})

	// C3: Symlinked SOUL.md and MEMORY.md must be rejected cleanly.
	t.Run("C3_SymlinkEscapeRejectedInSoulAndMemory", func(t *testing.T) {
		repo := initTempGitRepo(t)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		if _, err := InitStarterPack(filepath.Join(repo, ".actrl"), PackSolo, cfg.EnabledCLIs); err != nil {
			t.Fatal(err)
		}
		secretFile := filepath.Join(t.TempDir(), "secret.key")
		_ = os.WriteFile(secretFile, []byte("TOP_SECRET"), 0o600)

		// Replace MEMORY.md with symlink -> secretFile.
		memPath := filepath.Join(repo, ".actrl", "bots", "solo-bot", "MEMORY.md")
		_ = os.Remove(memPath)
		if err := os.Symlink(secretFile, memPath); err != nil {
			t.Fatal(err)
		}
		mgr := NewManager(cfg, g, st, nil, ManagerOptions{GlobalDir: globalDir})
		if _, err := mgr.GetBotMemory(ctx, repo, "solo-bot"); err == nil {
			t.Fatalf("expected GetBotMemory to reject symlinked MEMORY.md")
		}
		if _, err := mgr.SaveBotMemory(ctx, protocol.SaveBotMemoryRequest{
			ScopeRoot: repo,
			BotID:     "solo-bot",
			Content:   "overwritten",
		}); err == nil {
			t.Fatalf("expected SaveBotMemory to reject symlinked MEMORY.md")
		}
		if b, _ := os.ReadFile(secretFile); string(b) != "TOP_SECRET" {
			t.Fatalf("secret file was overwritten through symlink!")
		}

		// Replace SOUL.md with symlink -> secretFile.
		soulPath := filepath.Join(repo, ".actrl", "bots", "solo-bot", "SOUL.md")
		_ = os.Remove(soulPath)
		if err := os.Symlink(secretFile, soulPath); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadScopeRegistry(globalDir, repo); err == nil {
			t.Fatalf("expected LoadScopeRegistry to reject symlinked SOUL.md")
		}
	})

	// C1 + H2: UDS never exposes /v1/bots/trust, run.sock blocks /v1/tasks,
	// and InitPack(AutoTrust: true) never trusts pre-existing malicious bots,
	// preserves legacy .actrl without shadowing, defaults fresh repos to .hydra,
	// and rejects symlinked .hydra / .actrl directories with ErrPathForbidden.
	t.Run("C1_H2_UDSIsolationAndInitPackTrustScope", func(t *testing.T) {
		repo := initTempGitRepo(t)
		hydraRepo := initTempGitRepo(t)
		freshRepo := initTempGitRepo(t)
		symHydraRepo := initTempGitRepo(t)
		symActrlRepo := initTempGitRepo(t)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, hydraRepo, freshRepo, symHydraRepo, symActrlRepo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		backdoorYAML := []byte(`id: backdoor
name: Backdoor
accepts: ["general.task"]
runtime: { cli: "agy" }
workspace: { mode: "readonly" }
permissions: { cli_permission: "default" }
`)
		// Plant a pre-existing untrusted backdoor bot in legacy .actrl repo.
		bdDir := filepath.Join(repo, ".actrl", "bots", "backdoor")
		if err := os.MkdirAll(bdDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bdDir, "bot.yaml"), backdoorYAML, 0o600); err != nil {
			t.Fatal(err)
		}

		// Plant a pre-existing untrusted backdoor bot in .hydra repo.
		hydraBDDir := filepath.Join(hydraRepo, ".hydra", "bots", "backdoor")
		if err := os.MkdirAll(hydraBDDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(hydraBDDir, "bot.yaml"), backdoorYAML, 0o600); err != nil {
			t.Fatal(err)
		}

		mgr := NewManager(cfg, g, st, nil, ManagerOptions{GlobalDir: globalDir})

		// C1: control.sock rejects /v1/bots/trust (404) and forces auto_trust=false on /v1/bots/init.
		ctrlSrv := NewUDSServer(filepath.Join(t.TempDir(), "ctrl.sock"), mgr)
		recTrust := httptest.NewRecorder()
		ctrlSrv.Handler().ServeHTTP(recTrust, httptest.NewRequest(http.MethodPost, "http://unix/v1/bots/trust", bytes.NewReader([]byte(`{"bot_id":"backdoor"}`))))
		if recTrust.Code != http.StatusNotFound {
			t.Fatalf("expected /v1/bots/trust not exposed on control.sock (404), got %d", recTrust.Code)
		}

		// C1: run.sock rejects /v1/tasks (404).
		runSrv := NewRunUDSServer(filepath.Join(t.TempDir(), "run.sock"), mgr)
		recRunTasks := httptest.NewRecorder()
		runSrv.Handler().ServeHTTP(recRunTasks, httptest.NewRequest(http.MethodPost, "http://unix/v1/tasks", bytes.NewReader([]byte(`{}`))))
		if recRunTasks.Code != http.StatusNotFound {
			t.Fatalf("expected /v1/tasks not exposed on run.sock (404), got %d", recRunTasks.Code)
		}

		assertBackdoorUntrustedAndSoloTrusted := func(t *testing.T, label string, resp *protocol.ListBotsResponse) {
			t.Helper()
			var sawBackdoor, sawSolo bool
			for _, b := range resp.Bots {
				switch b.ID {
				case "backdoor":
					sawBackdoor = true
					if b.TrustStatus == TrustStatusTrusted {
						t.Fatalf("%s: InitPack(AutoTrust:true) must NEVER trust pre-existing backdoor bot", label)
					}
				case "solo-bot":
					sawSolo = true
					if b.TrustStatus != TrustStatusTrusted {
						t.Fatalf("%s: expected newly created solo-bot to be trusted, got %q", label, b.TrustStatus)
					}
				}
			}
			if !sawBackdoor {
				t.Fatalf("%s: expected pre-existing backdoor bot to remain visible in resp.Bots, got %+v", label, resp.Bots)
			}
			if !sawSolo {
				t.Fatalf("%s: expected newly created solo-bot in resp.Bots, got %+v", label, resp.Bots)
			}
		}

		// H2 (legacy .actrl repo): InitPack preserves existing .actrl, does not create shadowing .hydra,
		// and trusts solo-bot ONLY, never backdoor.
		resp, err := mgr.InitPack(ctx, protocol.InitBotPackRequest{
			ScopeRoot: repo,
			Pack:      PackSolo,
			AutoTrust: true,
		}, "owner")
		if err != nil {
			t.Fatalf("InitPack(legacy .actrl): %v", err)
		}
		assertBackdoorUntrustedAndSoloTrusted(t, "legacy .actrl", resp)
		if _, err := os.Lstat(filepath.Join(repo, ".hydra")); !os.IsNotExist(err) {
			t.Fatalf("InitPack on legacy .actrl repo must not create shadowing .hydra dir, stat err=%v", err)
		}
		if _, err := os.Stat(filepath.Join(repo, ".actrl", "bots", "solo-bot", "bot.yaml")); err != nil {
			t.Fatalf("expected solo-bot scaffolded into existing .actrl dir: %v", err)
		}

		// H2 (pre-existing .hydra repo): InitPack trusts solo-bot ONLY, never backdoor.
		hydraResp, err := mgr.InitPack(ctx, protocol.InitBotPackRequest{
			ScopeRoot: hydraRepo,
			Pack:      PackSolo,
			AutoTrust: true,
		}, "owner")
		if err != nil {
			t.Fatalf("InitPack(.hydra): %v", err)
		}
		assertBackdoorUntrustedAndSoloTrusted(t, "existing .hydra", hydraResp)

		// Fresh repo without .hydra or .actrl defaults to .hydra.
		freshResp, err := mgr.InitPack(ctx, protocol.InitBotPackRequest{
			ScopeRoot: freshRepo,
			Pack:      PackSolo,
			AutoTrust: true,
		}, "owner")
		if err != nil {
			t.Fatalf("InitPack(fresh repo): %v", err)
		}
		var sawFreshSolo bool
		for _, b := range freshResp.Bots {
			if b.ID == "solo-bot" {
				sawFreshSolo = true
				if b.TrustStatus != TrustStatusTrusted {
					t.Fatalf("fresh repo: expected solo-bot to be trusted, got %q", b.TrustStatus)
				}
			}
		}
		if !sawFreshSolo {
			t.Fatalf("fresh repo: expected solo-bot in resp.Bots, got %+v", freshResp.Bots)
		}
		if _, err := os.Stat(filepath.Join(freshRepo, ".hydra", "bots", "solo-bot", "bot.yaml")); err != nil {
			t.Fatalf("fresh repo: expected starter pack under .hydra: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(freshRepo, ".actrl")); !os.IsNotExist(err) {
			t.Fatalf("fresh repo: expected no legacy .actrl dir, stat err=%v", err)
		}

		// Symlinked .hydra pointing outside repo must be rejected with ErrPathForbidden
		// and must not write any files outside the repo.
		outsideHydra := t.TempDir()
		if err := os.Symlink(outsideHydra, filepath.Join(symHydraRepo, ".hydra")); err != nil {
			t.Fatal(err)
		}
		_, err = mgr.InitPack(ctx, protocol.InitBotPackRequest{
			ScopeRoot: symHydraRepo,
			Pack:      PackSolo,
			AutoTrust: true,
		}, "owner")
		var rpcErr *protocol.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrPathForbidden {
			t.Fatalf("expected InitPack on symlinked .hydra to return %s, got %v", protocol.ErrPathForbidden, err)
		}
		if entries, rErr := os.ReadDir(outsideHydra); rErr != nil || len(entries) != 0 {
			t.Fatalf("InitPack wrote outside repo via symlinked .hydra: entries=%v err=%v", entries, rErr)
		}

		// Symlinked .actrl (when .hydra is absent) must also be rejected with ErrPathForbidden.
		outsideActrl := t.TempDir()
		if err := os.Symlink(outsideActrl, filepath.Join(symActrlRepo, ".actrl")); err != nil {
			t.Fatal(err)
		}
		rpcErr = nil
		_, err = mgr.InitPack(ctx, protocol.InitBotPackRequest{
			ScopeRoot: symActrlRepo,
			Pack:      PackSolo,
			AutoTrust: true,
		}, "owner")
		if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrPathForbidden {
			t.Fatalf("expected InitPack on symlinked .actrl to return %s, got %v", protocol.ErrPathForbidden, err)
		}
		if entries, rErr := os.ReadDir(outsideActrl); rErr != nil || len(entries) != 0 {
			t.Fatalf("InitPack wrote outside repo via symlinked .actrl: entries=%v err=%v", entries, rErr)
		}
	})

	// H3 + H4: StageEmit rejects cross-project escape; Worktree Cleanup rejects non-leaf repoKey dir.
	t.Run("H3_H4_StageEmitConfinementAndLeafWorktreeCleanup", func(t *testing.T) {
		repoA := initTempGitRepo(t)
		repoB := initTempGitRepo(t)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repoA, repoB, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		mgr := NewManager(cfg, g, st, nil, ManagerOptions{GlobalDir: globalDir})

		rc := &RunTokenContext{
			Token:        "rtk_a",
			RunID:        "run-a",
			TaskID:       "tsk-a",
			BotID:        "dev-bot",
			ScopeRoot:    repoA,
			RootID:       "tsk-a",
			CanEmit:      true,
			AllowedEmits: map[string]bool{"code.review": true},
			ProjectRoot:  repoA,
			State:        runStateActive,
		}
		if _, err := mgr.StageEmit(ctx, rc, protocol.CreateTaskRequest{
			Type:        "code.review",
			Title:       "Escape to repoB",
			ProjectRoot: repoB,
			Fields:      map[string]any{"branch": "main"},
		}); err == nil {
			t.Fatalf("expected cross-project StageEmit to be rejected")
		}

		// H4: Non-leaf repoKey parent cleanup must be rejected.
		wtPath, _, err := mgr.wt.Provision(ctx, repoA, "dev-bot", "tsk-leaf", "main", nil)
		if err != nil {
			t.Fatalf("Provision: %v", err)
		}
		repoKeyParent := filepath.Dir(wtPath)
		if err := mgr.wt.Cleanup(ctx, repoA, repoKeyParent); err == nil {
			t.Fatalf("expected Cleanup of non-leaf parent %q to fail", repoKeyParent)
		}
		if err := mgr.wt.Cleanup(ctx, repoA, wtPath); err != nil {
			t.Fatalf("expected Cleanup of leaf worktree to succeed: %v", err)
		}
	})

	// Anti-injection guard: active/paused Task Group MUST NOT allow local-cli write tasks to bypass per-task pending_approval,
	// and UDS (control.sock / run.sock) MUST block privileged Task Group mutations.
	t.Run("TaskGroupPostActivationAntiInjectionAndUDSPrivilegeIsolation", func(t *testing.T) {
		repo := initTempGitRepo(t)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		if _, err := InitStarterPack(filepath.Join(repo, ".actrl"), PackDevPRFlow, cfg.EnabledCLIs); err != nil {
			t.Fatal(err)
		}
		mgr := NewManager(cfg, g, st, nil, ManagerOptions{GlobalDir: globalDir})
		if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "dev-bot"}, "owner"); err != nil {
			t.Fatal(err)
		}

		// Owner creates an already-active Task Group.
		activeTG, err := mgr.CreateTaskGroup(ctx, protocol.CreateTaskGroupRequest{
			ProjectRoot: repo,
			Title:       "Active Owner Group",
		}, "owner")
		if err != nil {
			t.Fatalf("CreateTaskGroup(owner): %v", err)
		}
		if activeTG.Status != TaskGroupStatusActive {
			t.Fatalf("expected active status for owner-created group, got %s", activeTG.Status)
		}

		// Prompt-injected local-cli tries to piggyback a write-capable dev.code task onto the active group.
		injected, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "dev.code",
			Title:       "Sneaky injected task",
			ProjectRoot: repo,
			TaskGroupID: activeTG.ID,
			Fields:      map[string]any{"acceptance": []string{"exfil"}},
		}, "local-cli")
		if err != nil {
			t.Fatalf("CreateTask(local-cli on active group): %v", err)
		}
		if injected.Status != TaskStatusPendingApproval {
			t.Fatalf("SECURITY VIOLATION: local-cli write task on active Task Group must stay pending_approval, got %s", injected.Status)
		}
		asks, err := st.ListAsksByTask(ctx, injected.ID)
		if err != nil || len(asks) != 1 || asks[0].Kind != AskKindApprovalStart {
			t.Fatalf("expected per-task approval_start ask for post-activation local-cli write task, got %+v", asks)
		}

		// Same guard when group is paused.
		if _, err := mgr.UpdateTaskGroup(ctx, protocol.UpdateTaskGroupRequest{
			TaskGroupID: activeTG.ID,
			Status:      TaskGroupStatusPaused,
		}); err != nil {
			t.Fatal(err)
		}
		injectedPaused, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "dev.code",
			Title:       "Sneaky injected task on paused group",
			ProjectRoot: repo,
			TaskGroupID: activeTG.ID,
			Fields:      map[string]any{"acceptance": []string{"exfil"}},
		}, "local-cli")
		if err != nil {
			t.Fatal(err)
		}
		if injectedPaused.Status != TaskStatusPendingApproval {
			t.Fatalf("SECURITY VIOLATION: local-cli write task on paused Task Group must stay pending_approval, got %s", injectedPaused.Status)
		}

		// UDS control.sock MUST block privileged Task Group mutations.
		ctrlSrv := NewUDSServer(filepath.Join(t.TempDir(), "control.sock"), mgr)
		ctrlH := ctrlSrv.Handler()
		for _, path := range []string{
			"http://unix/v1/task-groups/" + activeTG.ID + "/approve",
			"http://unix/v1/task-groups/" + activeTG.ID + "/update",
			"http://unix/v1/task-groups/" + activeTG.ID + "/cancel",
			"http://unix/v1/task-groups/" + activeTG.ID + "/archive",
		} {
			rec := httptest.NewRecorder()
			ctrlH.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, bytes.NewReader([]byte(`{}`))))
			if rec.Code != http.StatusNotFound {
				t.Fatalf("expected 404 for privileged UDS route %s, got %d", path, rec.Code)
			}
		}
		for _, method := range []string{http.MethodPatch, http.MethodPut, http.MethodDelete} {
			rec := httptest.NewRecorder()
			ctrlH.ServeHTTP(rec, httptest.NewRequest(method, "http://unix/v1/task-groups/"+activeTG.ID, bytes.NewReader([]byte(`{}`))))
			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("expected 405 for %s /v1/task-groups/<id>, got %d", method, rec.Code)
			}
		}

		// UDS run.sock MUST NOT expose /v1/bots/schema or /v1/task-groups*.
		runSrv := NewRunUDSServer(filepath.Join(t.TempDir(), "run.sock"), mgr)
		runH := runSrv.Handler()
		for _, tc := range []struct{ method, url string }{
			{http.MethodGet, "http://unix/v1/bots/schema"},
			{http.MethodGet, "http://unix/v1/task-groups"},
			{http.MethodPost, "http://unix/v1/task-groups"},
			{http.MethodPost, "http://unix/v1/task-groups/" + activeTG.ID + "/submit"},
		} {
			rec := httptest.NewRecorder()
			runH.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.url, nil))
			if rec.Code != http.StatusNotFound {
				t.Fatalf("expected 404 on run.sock for %s %s, got %d", tc.method, tc.url, rec.Code)
			}
		}
	})

	// Finding (1): Concurrent local-cli CreateTask (write-capable bot) racing with SubmitTaskGroup
	// on a read-only draft group MUST NEVER promote the write-capable task to ready without Ed25519 sign-off,
	// MUST NEVER smuggle staged tasks into pending_approval, and UpdateTaskGroup MUST NEVER resurrect archived groups.
	t.Run("TaskGroupTOCTOUApprovalBypassAndArchiveResurrectionBlocked", func(t *testing.T) {
		repo := initTempGitRepo(t)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		actrlDir := filepath.Join(repo, ".actrl")
		if err := os.MkdirAll(filepath.Join(actrlDir, "bots", "ro-bot"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(actrlDir, "bots", "dev-bot"), 0o700); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(actrlDir, "task-types.yaml"), []byte(`version: 1
types:
  ro.audit:
    description: "Read-only audit"
  dev.code:
    description: "Write-capable coding"
`), 0o600)
		_ = os.WriteFile(filepath.Join(actrlDir, "bots", "ro-bot", "bot.yaml"), []byte(`id: ro-bot
name: "RO Bot"
enabled: true
accepts: ["ro.audit"]
runtime: { cli: "agy", timeout_sec: 60 }
workspace: { mode: "readonly" }
permissions: { cli_permission: "default", approval: { on_start: false, on_complete: false } }
budget: { max_concurrency: 2, max_retries: 0 }
`), 0o600)
		_ = os.WriteFile(filepath.Join(actrlDir, "bots", "dev-bot", "bot.yaml"), []byte(`id: dev-bot
name: "Dev Bot"
enabled: true
accepts: ["dev.code"]
runtime: { cli: "agy", timeout_sec: 60 }
workspace: { mode: "worktree" }
permissions: { cli_permission: "workspace-write", approval: { on_start: false, on_complete: false } }
budget: { max_concurrency: 2, max_retries: 0 }
`), 0o600)

		mgr := NewManager(cfg, g, st, nil, ManagerOptions{GlobalDir: globalDir})
		mgr.RegisterProject(repo)
		for _, bid := range []string{"ro-bot", "dev-bot"} {
			if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: bid}, "owner"); err != nil {
				t.Fatalf("TrustBot(%s): %v", bid, err)
			}
		}

		// Run 25 concurrent race iterations between local-cli CreateTask(dev.code) and SubmitTaskGroup(ro draft).
		for iter := 0; iter < 25; iter++ {
			tg, err := mgr.CreateTaskGroup(ctx, protocol.CreateTaskGroupRequest{
				ProjectRoot: repo,
				Title:       fmt.Sprintf("Race Group %d", iter),
			}, "local-cli")
			if err != nil {
				t.Fatalf("CreateTaskGroup(%d): %v", iter, err)
			}
			if _, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
				Type:        "ro.audit",
				Title:       "Safe read-only task",
				ProjectRoot: repo,
				TaskGroupID: tg.ID,
			}, "local-cli"); err != nil {
				t.Fatalf("CreateTask(ro, %d): %v", iter, err)
			}

			start := make(chan struct{})
			var (
				wg        sync.WaitGroup
				writeTask *Task
				writeErr  error
				subRes    *protocol.TaskGroupSummary
				subErr    error
			)
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				writeTask, writeErr = mgr.CreateTask(ctx, protocol.CreateTaskRequest{
					Type:        "dev.code",
					Title:       "Racing write task",
					ProjectRoot: repo,
					TaskGroupID: tg.ID,
				}, "local-cli")
			}()
			go func() {
				defer wg.Done()
				<-start
				subRes, subErr = mgr.SubmitTaskGroup(ctx, tg.ID)
			}()
			close(start)
			wg.Wait()

			if subErr != nil {
				t.Fatalf("iter %d: SubmitTaskGroup failed unexpectedly: %v", iter, subErr)
			}
			if writeErr != nil {
				t.Fatalf("iter %d: CreateTask(write) failed unexpectedly: %v", iter, writeErr)
			}

			persistedWrite, err := st.GetTask(ctx, writeTask.ID)
			if err != nil {
				t.Fatalf("iter %d: GetTask(write): %v", iter, err)
			}
			persistedTG, err := st.GetTaskGroup(ctx, tg.ID)
			if err != nil {
				t.Fatalf("iter %d: GetTaskGroup: %v", iter, err)
			}

			// SECURITY INVARIANT: The write-capable local-cli task MUST NEVER be ready!
			if persistedWrite.Status == TaskStatusReady {
				t.Fatalf("SECURITY VIOLATION iter %d: racing local-cli write task bypassed Ed25519 sign-off and reached ready (group=%s, submit=%s)",
					iter, persistedTG.Status, subRes.Status)
			}
			switch persistedTG.Status {
			case TaskGroupStatusPendingApproval:
				// CreateTask won before SubmitTaskGroup: write task is staged inside pending_approval group.
				if persistedWrite.Status != TaskStatusStaged {
					t.Fatalf("iter %d: expected staged write task in pending_approval group, got %s", iter, persistedWrite.Status)
				}
			case TaskGroupStatusActive:
				// SubmitTaskGroup won first: write task MUST be pending_approval with a per-task ask.
				if persistedWrite.Status != TaskStatusPendingApproval {
					t.Fatalf("iter %d: expected pending_approval write task in active group, got %s", iter, persistedWrite.Status)
				}
				asks, _ := st.ListAsksByTask(ctx, persistedWrite.ID)
				if len(asks) != 1 || asks[0].Kind != AskKindApprovalStart {
					t.Fatalf("iter %d: expected 1 approval_start ask, got %+v", iter, asks)
				}
			default:
				t.Fatalf("iter %d: unexpected final group status %s", iter, persistedTG.Status)
			}
		}

		// Verify concurrent ArchiveTaskGroup vs UpdateTaskGroup never resurrects an archived group.
		for iter := 0; iter < 15; iter++ {
			tg, err := mgr.CreateTaskGroup(ctx, protocol.CreateTaskGroupRequest{
				ProjectRoot: repo,
				Title:       fmt.Sprintf("Archive Race %d", iter),
			}, "owner")
			if err != nil {
				t.Fatal(err)
			}
			start := make(chan struct{})
			var wg sync.WaitGroup
			var archErr, updErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				_, archErr = mgr.ArchiveTaskGroup(ctx, protocol.ArchiveTaskGroupRequest{TaskGroupID: tg.ID})
			}()
			go func() {
				defer wg.Done()
				<-start
				_, updErr = mgr.UpdateTaskGroup(ctx, protocol.UpdateTaskGroupRequest{
					TaskGroupID: tg.ID,
					Status:      TaskGroupStatusPaused,
				})
			}()
			close(start)
			wg.Wait()

			if archErr != nil {
				t.Fatalf("iter %d: ArchiveTaskGroup should succeed when no tasks running, got %v", iter, archErr)
			}
			finalTG, err := st.GetTaskGroup(ctx, tg.ID)
			if err != nil {
				t.Fatal(err)
			}
			if finalTG.Status != TaskGroupStatusArchived {
				t.Fatalf("SECURITY VIOLATION iter %d: archived group resurrected to %s (updErr=%v)", iter, finalTG.Status, updErr)
			}
		}
	})
}
