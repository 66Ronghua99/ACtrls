package watcher

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cory/actrls/internal/agent/adapters"
	"github.com/cory/actrls/internal/agent/config"
	"github.com/cory/actrls/internal/agent/runtime"
	"github.com/cory/actrls/internal/agent/store"
	"github.com/cory/actrls/internal/protocol"
)

func TestBotWorktreeSessionVisibilityAndIsolation(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	allowedRepo := filepath.Join(tmp, "allowed-repo")
	forbiddenRepo := filepath.Join(tmp, "forbidden-repo")
	worktreeBase := filepath.Join(tmp, "worktrees")
	botWT := filepath.Join(worktreeBase, "repo1", "tsk-1")
	rogueWT := filepath.Join(worktreeBase, "repo1", "rogue")
	forbiddenWT := filepath.Join(worktreeBase, "repo2", "tsk-bad")
	for _, d := range []string{allowedRepo, forbiddenRepo, botWT, rogueWT, forbiddenWT} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	watchRoot := filepath.Join(tmp, "transcripts")
	if err := os.MkdirAll(watchRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	botFile := filepath.Join(watchRoot, "bot-sess.jsonl")
	rogueFile := filepath.Join(watchRoot, "rogue-sess.jsonl")
	for _, f := range []string{botFile, rogueFile} {
		if err := os.WriteFile(f, []byte("ok\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	st, err := store.Open(filepath.Join(tmp, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ad := &stubRewindAdapter{
		name:       "agy",
		watchRoots: []string{watchRoot},
		records: map[string]adapters.SessionRecord{
			botFile: {
				AgentType:   "agy",
				SessionID:   "bot-sess",
				ProjectPath: botWT,
				FilePath:    botFile,
				Title:       "Bot Task 1",
				Status:      "running",
				UpdatedAt:   time.Now().Unix(),
				Messages: []protocol.ContentMessage{
					{Seq: 1, Role: "user", Markdown: "Bot assignment"},
					{Seq: 2, Role: "assistant", Markdown: "Working on Task 1"},
				},
			},
			rogueFile: {
				AgentType:   "agy",
				SessionID:   "rogue-sess",
				ProjectPath: rogueWT,
				FilePath:    rogueFile,
				Title:       "Unregistered Worktree Session",
				Status:      "idle",
				UpdatedAt:   time.Now().Unix(),
			},
		},
	}

	cfg := &config.Config{
		MachineID:    "m1",
		AllowedRoots: []string{allowedRepo},
		EnabledCLIs:  []string{"agy"},
		CLIPolicies: map[string]config.CLIPolicy{
			"agy": {DefaultPermission: "default", AllowFullAccess: false},
		},
	}

	drv := &stubRewindDriver{agentType: "agy"}
	rtMgr := runtime.NewManager(cfg, st, []runtime.Driver{drv}, runtime.ManagerCallbacks{})
	defer rtMgr.Shutdown(ctx)

	mgr := NewManager(cfg, st, nil, []adapters.AgentAdapter{ad}, nil)
	mgr.SetRuntime(rtMgr)
	mgr.SetBotSessionResolver(worktreeBase, func(agentType, sessionID string) (string, string, bool) {
		switch sessionID {
		case "bot-sess":
			return botWT, allowedRepo, true
		case "forbidden-bot-sess":
			return forbiddenWT, forbiddenRepo, true
		default:
			return "", "", false
		}
	})

	// 1. Even BEFORE the first watcher scan runs, GetSessionLiveState must succeed for a live Bot session
	// running in a managed worktree outside allowed_roots (since its owning projectRoot is allowed).
	liveBeforeScan, rpcErr := mgr.GetSessionLiveState(ctx, "agy", "bot-sess")
	if rpcErr != nil {
		t.Fatalf("expected GetSessionLiveState to succeed for managed Bot session before scan, got %+v", rpcErr)
	}
	if liveBeforeScan == nil || liveBeforeScan.SessionID != "bot-sess" {
		t.Fatalf("unexpected live state: %+v", liveBeforeScan)
	}

	// 2. Bot session whose owning projectRoot is outside allowed_roots must still be rejected.
	if _, rpcErr := mgr.GetSessionLiveState(ctx, "agy", "forbidden-bot-sess"); rpcErr == nil {
		t.Fatalf("expected forbidden-bot-sess (projectRoot outside allowed_roots) to be rejected")
	}

	// 3. After scan, managed Bot session is discovered with IsAutomated=true and ReadMessages works,
	// while unregistered rogue session in the same worktree directory is strictly filtered out.
	mgr.InitBaseline(ctx)
	sessions, err := mgr.ListSessions(ctx)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	var foundBot, foundRogue bool
	for _, s := range sessions {
		if s.SessionID == "bot-sess" {
			foundBot = true
			if !s.IsAutomated {
				t.Fatalf("expected bot-sess to stay IsAutomated=true so it stays out of human Inbox")
			}
		}
		if s.SessionID == "rogue-sess" {
			foundRogue = true
		}
	}
	if !foundBot {
		t.Fatalf("expected bot-sess to be discovered in managed worktree")
	}
	if foundRogue {
		t.Fatalf("expected unregistered rogue-sess in worktree dir to be filtered out")
	}

	msgs, err := mgr.ReadMessages(ctx, "agy", "bot-sess", 0, 50)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("expected ReadMessages to return 2 Bot messages, got len=%d err=%v", len(msgs), err)
	}
	if _, rpcErr := mgr.GetSessionLiveState(ctx, "agy", "rogue-sess"); rpcErr == nil {
		t.Fatalf("expected rogue-sess GetSessionLiveState to fail")
	}
}
