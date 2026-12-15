package watcher

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cory/actrls/internal/agent/adapters"
	"github.com/cory/actrls/internal/agent/config"
	"github.com/cory/actrls/internal/agent/runtime"
	"github.com/cory/actrls/internal/agent/store"
	"github.com/cory/actrls/internal/protocol"
)

type pathFilteringStubAdapter struct {
	*stubRewindAdapter
}

func (a *pathFilteringStubAdapter) Discover(ctx context.Context, allowedRoots []string) ([]adapters.SessionRecord, error) {
	recs, err := a.stubRewindAdapter.Discover(ctx, allowedRoots)
	if err != nil {
		return nil, err
	}
	out := make([]adapters.SessionRecord, 0, len(recs))
	for _, r := range recs {
		if strings.TrimSpace(r.ProjectPath) == "" || !adapters.IsProjectPathAllowedInContext(ctx, r.ProjectPath, allowedRoots) {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

func TestBotWorktreeSessionVisibilityAndIsolation(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	allowedRepo := filepath.Join(tmp, "allowed-repo")
	forbiddenRepo := filepath.Join(tmp, "forbidden-repo")
	// Mirror the real daemon layout (~/.actrl/worktrees) so sensitive .actrl filtering is exercised end-to-end.
	actrlDir := filepath.Join(tmp, ".actrl")
	worktreeBase := filepath.Join(actrlDir, "worktrees")
	botWT := filepath.Join(worktreeBase, "repo1", "tsk-1")
	rogueWT := filepath.Join(worktreeBase, "repo1", "rogue")
	forbiddenWT := filepath.Join(worktreeBase, "repo2", "tsk-bad")
	siblingActrl := filepath.Join(actrlDir, "run")
	for _, d := range []string{allowedRepo, forbiddenRepo, botWT, rogueWT, forbiddenWT, siblingActrl} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	watchRoot := filepath.Join(tmp, "transcripts")
	if err := os.MkdirAll(watchRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	botFile := filepath.Join(watchRoot, "bot-sess.jsonl")
	humanFile := filepath.Join(watchRoot, "human-sess.jsonl")
	rogueFile := filepath.Join(watchRoot, "rogue-sess.jsonl")
	secretFile := filepath.Join(watchRoot, "secret-sess.jsonl")
	for _, f := range []string{botFile, humanFile, rogueFile, secretFile} {
		if err := os.WriteFile(f, []byte("ok\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	st, err := store.Open(filepath.Join(tmp, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ad := &pathFilteringStubAdapter{
		stubRewindAdapter: &stubRewindAdapter{
			name:       "agy",
			watchRoots: []string{watchRoot},
			records: map[string]adapters.SessionRecord{
				botFile: {
					AgentType:   "agy",
					SessionID:   "bot-sess",
					ProjectPath: botWT,
					FilePath:    botFile,
					Title:       "Bot Task 1",
					Status:      "idle",
					UpdatedAt:   time.Now().Unix(),
					Messages: []protocol.ContentMessage{
						{Seq: 1, Role: "user", Markdown: "Bot assignment"},
						{Seq: 2, Role: "assistant", Markdown: "Working on Task 1"},
					},
				},
				humanFile: {
					AgentType:   "agy",
					SessionID:   "human-sess",
					ProjectPath: allowedRepo,
					FilePath:    humanFile,
					Title:       "Human Task",
					Status:      "idle",
					UpdatedAt:   time.Now().Unix(),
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
				secretFile: {
					AgentType:   "agy",
					SessionID:   "secret-sess",
					ProjectPath: siblingActrl,
					FilePath:    secretFile,
					Title:       "Sensitive .actrl Sibling Session",
					Status:      "idle",
					UpdatedAt:   time.Now().Unix(),
				},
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
		case "secret-sess":
			return siblingActrl, allowedRepo, true
		default:
			return "", "", false
		}
	})

	// 1. Even BEFORE the first watcher scan runs, GetSessionLiveState must succeed for a managed Bot session
	// running in ~/.actrl/worktrees outside allowed_roots, and an inactive Bot session must report "idle"
	// (never falsely hardcoded "running") without spawning a fresh runtime session.
	liveBeforeScan, rpcErr := mgr.GetSessionLiveState(ctx, "agy", "bot-sess")
	if rpcErr != nil {
		t.Fatalf("expected GetSessionLiveState to succeed for managed Bot session before scan, got %+v", rpcErr)
	}
	if liveBeforeScan == nil || liveBeforeScan.SessionID != "bot-sess" {
		t.Fatalf("unexpected live state: %+v", liveBeforeScan)
	}
	if liveBeforeScan.Status != "idle" {
		t.Fatalf("expected inactive Bot session fallback status 'idle', got %q", liveBeforeScan.Status)
	}
	if liveBeforeScan.Config.RuntimeActive {
		t.Fatalf("expected inactive Bot session GetSessionLiveState not to spawn a new runtime process")
	}

	// 2. Bot session whose owning projectRoot is outside allowed_roots, or whose workDir points to
	// a sibling ~/.actrl directory outside worktrees, must still be rejected.
	if _, rpcErr := mgr.GetSessionLiveState(ctx, "agy", "forbidden-bot-sess"); rpcErr == nil {
		t.Fatalf("expected forbidden-bot-sess (projectRoot outside allowed_roots) to be rejected")
	}
	if _, rpcErr := mgr.GetSessionLiveState(ctx, "agy", "secret-sess"); rpcErr == nil {
		t.Fatalf("expected secret-sess (~/.actrl/run outside worktrees) to be rejected")
	}

	// 3. After scan, managed Bot session in ~/.actrl/worktrees is discovered with IsBot=true, IsAutomated=true
	// and ReadMessages works, regular human session has IsBot=false, while unregistered rogue and sensitive
	// sibling sessions are strictly filtered out.
	mgr.InitBaseline(ctx)
	sessions, err := mgr.ListSessions(ctx)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	var foundBot, foundHuman, foundRogue, foundSecret bool
	for _, s := range sessions {
		if s.SessionID == "bot-sess" {
			foundBot = true
			if !s.IsBot {
				t.Fatalf("expected bot-sess to have IsBot=true, got %+v", s)
			}
			if !s.IsAutomated {
				t.Fatalf("expected bot-sess to stay IsAutomated=true so it stays out of human Inbox")
			}
			if s.Status != "idle" {
				t.Fatalf("expected completed bot-sess status 'idle', got %q", s.Status)
			}
		}
		if s.SessionID == "human-sess" {
			foundHuman = true
			if s.IsBot {
				t.Fatalf("expected human-sess to have IsBot=false, got %+v", s)
			}
			if s.IsAutomated {
				t.Fatalf("expected human-sess to have IsAutomated=false, got %+v", s)
			}
		}
		if s.SessionID == "rogue-sess" {
			foundRogue = true
		}
		if s.SessionID == "secret-sess" {
			foundSecret = true
		}
	}
	if !foundBot {
		t.Fatalf("expected bot-sess to be discovered in ~/.actrl/worktrees managed worktree")
	}
	if !foundHuman {
		t.Fatalf("expected human-sess to be discovered in allowed repo")
	}
	if foundRogue {
		t.Fatalf("expected unregistered rogue-sess in worktree dir to be filtered out")
	}
	if foundSecret {
		t.Fatalf("expected sensitive sibling .actrl session to be filtered out")
	}

	msgs, err := mgr.ReadMessages(ctx, "agy", "bot-sess", 0, 50)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("expected ReadMessages to return 2 Bot messages, got len=%d err=%v", len(msgs), err)
	}
	if _, rpcErr := mgr.GetSessionLiveState(ctx, "agy", "rogue-sess"); rpcErr == nil {
		t.Fatalf("expected rogue-sess GetSessionLiveState to fail")
	}
}
