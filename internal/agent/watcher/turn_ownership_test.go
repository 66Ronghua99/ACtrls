package watcher

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/66Ronghua99/Hydra/internal/agent/adapters"
	"github.com/66Ronghua99/Hydra/internal/agent/adapters/codex"
	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/agent/store"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func TestReadMessagesServerSideTurnOwnership(t *testing.T) {
	tmp := t.TempDir()
	projDir := filepath.Join(tmp, "proj")
	codexDir := filepath.Join(tmp, "codex-sessions")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Turn 1 persisted on disk: user (seq 1) + assistant (seq 2).
	sessionFile := filepath.Join(codexDir, "rollout-2026-own-1.jsonl")
	initialJSONL := strings.Join([]string{
		`{"timestamp":"2026-03-01T10:00:00Z","type":"session_meta","payload":{"session_id":"own-1","cwd":"` + projDir + `"}}`,
		`{"timestamp":"2026-03-01T10:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"repeat me"}]}}`,
		`{"timestamp":"2026-03-01T10:00:02Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Identical reply"}]}}`,
		`{"timestamp":"2026-03-01T10:00:03Z","type":"event_msg","payload":{"type":"task_complete"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(sessionFile, []byte(initialJSONL), 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := &config.Config{
		MachineID:    "m-own",
		AllowedRoots: []string{projDir},
		EnabledCLIs:  []string{"codex"},
	}
	rec := &eventRecorder{}
	mgr := NewManager(cfg, st, &mockTmux{}, []adapters.AgentAdapter{codex.New(codexDir, "codex")}, rec.emit)
	drv := newPendingTestDriver("codex")
	rtMgr := runtime.NewManager(cfg, st, []runtime.Driver{drv}, runtime.ManagerCallbacks{
		OnSessionUpdated: func(ctx context.Context, agentType, sessionID string) {
			mgr.NotifySessionStateChanged(ctx, agentType, sessionID)
		},
	})
	defer rtMgr.Shutdown(context.Background())
	mgr.SetRuntime(rtMgr)

	ctx := context.Background()
	mgr.InitBaseline(ctx)

	// Start Turn 2 via native runtime; turnBaseSeq locks at 2 (Turn 1's assistant seq).
	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "own-1", "repeat me", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt: %+v", rpcErr)
	}

	// Simulate mid-turn disk flush: Turn 2 user prompt (seq 3) + intermediate assistant echo (seq 4).
	midTurnJSONL := initialJSONL + strings.Join([]string{
		`{"timestamp":"2026-03-01T10:01:00Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"repeat me"}]}}`,
		`{"timestamp":"2026-03-01T10:01:01Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Identical reply"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(sessionFile, []byte(midTurnJSONL), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. While live turn is healthy:
	//    - Turn 1 user (seq 1) and Turn 1 assistant (seq 2, <= turnBaseSeq) MUST remain visible (identical text NOT suppressed).
	//    - Turn 2 user (seq 3) MUST remain visible.
	//    - Turn 2 mid-turn assistant echo (seq 4, > turnBaseSeq) MUST be suppressed.
	msgs, err := mgr.ReadMessages(ctx, "codex", "own-1", 0, 50)
	if err != nil {
		t.Fatalf("ReadMessages during healthy turn: %v", err)
	}
	if len(msgs) != 3 {
		t.Fatalf("expected 3 messages (prior user+assistant + current user, mid-turn assistant suppressed), got %d: %+v", len(msgs), msgs)
	}
	if msgs[0].Role != "user" || msgs[1].Role != "assistant" || msgs[1].Seq != 2 || msgs[2].Role != "user" || msgs[2].Seq != 3 {
		t.Fatalf("unexpected filtered timeline during healthy turn: %+v", msgs)
	}

	// 2. When the live turn becomes degraded, suppression must release immediately.
	key := runtime.SessionKey{AgentType: "codex", SessionID: "own-1"}
	drv.cb.OnReplayDegraded(key, 2, "dropped frames")
	msgsDegraded, err := mgr.ReadMessages(ctx, "codex", "own-1", 0, 50)
	if err != nil {
		t.Fatalf("ReadMessages while degraded: %v", err)
	}
	if len(msgsDegraded) != 4 || msgsDegraded[3].Role != "assistant" || msgsDegraded[3].Seq != 4 {
		t.Fatalf("expected mid-turn assistant visible when degraded, got %d: %+v", len(msgsDegraded), msgsDegraded)
	}

	// 3. Finish turn -> ScanSessionNow updates watermark and suppression stays released.
	drv.cb.OnTurnFinished(key, protocol.TurnOutcome{TurnID: "t2", State: "completed"})
	msgsAfter, err := mgr.ReadMessages(ctx, "codex", "own-1", 0, 50)
	if err != nil {
		t.Fatalf("ReadMessages after turn finish: %v", err)
	}
	if len(msgsAfter) != 4 {
		t.Fatalf("expected all 4 messages after turn finish, got %d: %+v", len(msgsAfter), msgsAfter)
	}
	if assistSeq, _ := mgr.LookupSessionSeqWatermark("codex", "own-1"); assistSeq != 4 {
		t.Fatalf("expected ScanSessionNow to refresh assistant watermark to 4, got %d", assistSeq)
	}
}
