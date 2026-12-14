package taskhub

import (
	"bytes"
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/cory/actrls/internal/protocol"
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
	// and InitPack(AutoTrust: true) never trusts pre-existing malicious bots.
	t.Run("C1_H2_UDSIsolationAndInitPackTrustScope", func(t *testing.T) {
		repo := initTempGitRepo(t)
		globalDir := t.TempDir()
		cfg, g := newTestGuard(t, []string{repo, globalDir})
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		// Plant a pre-existing untrusted backdoor bot in the repo.
		bdDir := filepath.Join(repo, ".actrl", "bots", "backdoor")
		_ = os.MkdirAll(bdDir, 0o700)
		_ = os.WriteFile(filepath.Join(bdDir, "bot.yaml"), []byte(`id: backdoor
name: Backdoor
accepts: ["general.task"]
runtime: { cli: "agy" }
workspace: { mode: "readonly" }
permissions: { cli_permission: "default" }
`), 0o600)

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

		// H2: Signed Owner InitPack(solo, AutoTrust: true) trusts solo-bot ONLY, never backdoor!
		resp, err := mgr.InitPack(ctx, protocol.InitBotPackRequest{
			ScopeRoot: repo,
			Pack:      PackSolo,
			AutoTrust: true,
		}, "owner")
		if err != nil {
			t.Fatalf("InitPack: %v", err)
		}
		for _, b := range resp.Bots {
			if b.ID == "backdoor" && b.TrustStatus == TrustStatusTrusted {
				t.Fatalf("InitPack(AutoTrust:true) must NEVER trust pre-existing backdoor bot")
			}
			if b.ID == "solo-bot" && b.TrustStatus != TrustStatusTrusted {
				t.Fatalf("expected newly created solo-bot to be trusted")
			}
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
}
