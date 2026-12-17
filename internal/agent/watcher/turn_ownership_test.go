package watcher

import (
	"context"
	"encoding/json"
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

func TestReadMessagesForkedSessionHistoryPrefixWatermarkAndScan(t *testing.T) {
	tmp := t.TempDir()
	projDir := filepath.Join(tmp, "proj")
	codexDir := filepath.Join(tmp, "codex-sessions")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Seed a forked/rebound session with 4 prefix messages (display seqs 1..4) and no disk file yet.
	prefixMsgs := []protocol.ContentMessage{
		{Seq: 1, Role: "user", Markdown: "prefix q1", Timestamp: 1_700_000_001},
		{Seq: 2, Role: "assistant", Markdown: "prefix a1", Timestamp: 1_700_000_002},
		{Seq: 3, Role: "user", Markdown: "prefix q2", Timestamp: 1_700_000_003},
		{Seq: 4, Role: "assistant", Markdown: "prefix a2", Timestamp: 1_700_000_004},
	}
	prefixJSON, err := json.Marshal(prefixMsgs)
	if err != nil {
		t.Fatal(err)
	}
	forkState := store.SessionState{
		AgentType:         "codex",
		SessionID:         "fork-1",
		SeededProjectPath: projDir,
		SeededTitle:       "Forked session",
		HistoryPrefixJSON: string(prefixJSON),
		LastContentSeq:    0,
		LastUserSeq:       0,
	}
	if err := st.SaveReboundSession(forkState); err != nil {
		t.Fatalf("SaveReboundSession: %v", err)
	}

	cfg := &config.Config{
		MachineID:    "m-fork",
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

	// Insert synthetic cached session (FilePath == "", LatestAssistantSeq=4, LatestUserSeq=3),
	// matching ForkSession and rewind-rebind.
	forkCS := mgr.syntheticCachedSession(forkState)
	if forkCS.rec.FilePath != "" || forkCS.rec.LatestAssistantSeq != 4 || forkCS.rec.LatestUserSeq != 3 {
		t.Fatalf("unexpected synthetic cached session: %+v", forkCS.rec)
	}
	mgr.mu.Lock()
	mgr.sessions[mgr.runs.Key("codex", "fork-1")] = forkCS
	mgr.mu.Unlock()

	// Watermark on synthetic session must NOT double-add prefixLen (must be 4, 3; not 8, 7).
	if aSeq, uSeq := mgr.LookupSessionSeqWatermark("codex", "fork-1"); aSeq != 4 || uSeq != 3 {
		t.Fatalf("expected synthetic watermark (4, 3), got (%d, %d)", aSeq, uSeq)
	}

	// Start Turn 1 via SendPrompt -> turnBaseSeq locks at 4.
	ctx := context.Background()
	if _, rpcErr := mgr.SendPrompt(ctx, "codex", "fork-1", "follow up", nil, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt: %+v", rpcErr)
	}
	active, baseSeq, suppress := rtMgr.ActiveTurnOwnership("codex", "fork-1")
	if !active || baseSeq != 4 || !suppress {
		t.Fatalf("expected active turn ownership (true, 4, true), got (%v, %d, %v)", active, baseSeq, suppress)
	}

	// First disk transcript file appears mid-turn: raw user seq 1 (display seq 5) + raw assistant seq 2 (display seq 6).
	sessionFile := filepath.Join(codexDir, "rollout-2026-fork-1.jsonl")
	midTurnJSONL := strings.Join([]string{
		`{"timestamp":"2026-03-01T10:05:00Z","type":"session_meta","payload":{"session_id":"fork-1","cwd":"` + projDir + `"}}`,
		`{"timestamp":"2026-03-01T10:05:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"follow up"}]}}`,
		`{"timestamp":"2026-03-01T10:05:02Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"mid-turn echo"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(sessionFile, []byte(midTurnJSONL), 0o600); err != nil {
		t.Fatal(err)
	}

	// ScanSessionNow attaches the disk file and replaces synthetic seqs (4, 3) with raw disk seqs (2, 1),
	// so display watermarks become (2+4=6, 1+4=5) rather than (4+4=8, 3+4=7).
	mgr.ScanSessionNow(ctx, "codex", "fork-1")
	if aSeq, uSeq := mgr.LookupSessionSeqWatermark("codex", "fork-1"); aSeq != 6 || uSeq != 5 {
		t.Fatalf("expected disk-backed watermark (6, 5) after ScanSessionNow, got (%d, %d)", aSeq, uSeq)
	}

	// During healthy Turn 1, prefix messages (1..4) and Turn 1 user (5) remain visible,
	// while Turn 1 mid-turn assistant echo (display seq 6 > turnBaseSeq 4) MUST be suppressed.
	msgsMid, err := mgr.ReadMessages(ctx, "codex", "fork-1", 0, 50)
	if err != nil {
		t.Fatalf("ReadMessages mid-turn: %v", err)
	}
	if len(msgsMid) != 5 {
		t.Fatalf("expected 5 messages (4 prefix + 1 new user, mid-turn assistant seq 6 suppressed), got %d: %+v", len(msgsMid), msgsMid)
	}
	if msgsMid[4].Role != "user" || msgsMid[4].Seq != 5 {
		t.Fatalf("expected last visible message to be user seq 5, got %+v", msgsMid[4])
	}

	// Finish Turn 1 -> suppression releases, all 6 messages visible, watermark remains (6, 5).
	key := runtime.SessionKey{AgentType: "codex", SessionID: "fork-1"}
	drv.cb.OnTurnFinished(key, protocol.TurnOutcome{TurnID: "t1", State: "completed"})
	msgsAfter, err := mgr.ReadMessages(ctx, "codex", "fork-1", 0, 50)
	if err != nil {
		t.Fatalf("ReadMessages after finish: %v", err)
	}
	if len(msgsAfter) != 6 || msgsAfter[5].Role != "assistant" || msgsAfter[5].Seq != 6 {
		t.Fatalf("expected all 6 messages after finish with assistant seq 6, got %d: %+v", len(msgsAfter), msgsAfter)
	}
	if aSeq, uSeq := mgr.LookupSessionSeqWatermark("codex", "fork-1"); aSeq != 6 || uSeq != 5 {
		t.Fatalf("expected final watermark (6, 5), got (%d, %d)", aSeq, uSeq)
	}
}

func TestUserEndedHistoryPrefixWatermarkPreservesUnpersistedPartialOnError(t *testing.T) {
	cases := []struct {
		name              string
		sessionID         string
		prefixMsgs        []protocol.ContentMessage
		wantInitAssistSeq int64
		wantInitUserSeq   int64
		wantDiskAssistSeq int64
		wantDiskUserSeq   int64
	}{
		{
			name:      "user_assistant_user_prefix",
			sessionID: "fork-uau",
			prefixMsgs: []protocol.ContentMessage{
				{Seq: 1, Role: "user", Markdown: "prefix q1", Timestamp: 1_700_000_001},
				{Seq: 2, Role: "assistant", Markdown: "prefix a1", Timestamp: 1_700_000_002},
				{Seq: 3, Role: "user", Markdown: "prefix q2", Timestamp: 1_700_000_003},
			},
			wantInitAssistSeq: 2,
			wantInitUserSeq:   3,
			wantDiskAssistSeq: 2,
			wantDiskUserSeq:   4,
		},
		{
			name:      "single_user_prefix",
			sessionID: "fork-u",
			prefixMsgs: []protocol.ContentMessage{
				{Seq: 1, Role: "user", Markdown: "prefix q1", Timestamp: 1_700_000_001},
			},
			wantInitAssistSeq: 0,
			wantInitUserSeq:   1,
			wantDiskAssistSeq: 0,
			wantDiskUserSeq:   2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			projDir := filepath.Join(tmp, "proj")
			codexDir := filepath.Join(tmp, "codex-sessions")
			if err := os.MkdirAll(projDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(codexDir, 0o755); err != nil {
				t.Fatal(err)
			}

			st, err := store.Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()

			prefixJSON, err := json.Marshal(tc.prefixMsgs)
			if err != nil {
				t.Fatal(err)
			}
			forkState := store.SessionState{
				AgentType:         "codex",
				SessionID:         tc.sessionID,
				SeededProjectPath: projDir,
				SeededTitle:       "User-ended fork",
				HistoryPrefixJSON: string(prefixJSON),
			}
			if err := st.SaveReboundSession(forkState); err != nil {
				t.Fatalf("SaveReboundSession: %v", err)
			}

			cfg := &config.Config{
				MachineID:    "m-uend",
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

			forkCS := mgr.syntheticCachedSession(forkState)
			mgr.mu.Lock()
			mgr.sessions[mgr.runs.Key("codex", tc.sessionID)] = forkCS
			mgr.mu.Unlock()

			if aSeq, uSeq := mgr.LookupSessionSeqWatermark("codex", tc.sessionID); aSeq != tc.wantInitAssistSeq || uSeq != tc.wantInitUserSeq {
				t.Fatalf("expected initial synthetic watermark (%d, %d), got (%d, %d)", tc.wantInitAssistSeq, tc.wantInitUserSeq, aSeq, uSeq)
			}

			ctx := context.Background()
			if _, rpcErr := mgr.SendPrompt(ctx, "codex", tc.sessionID, "new user turn", nil, runtime.ConfigPatch{}); rpcErr != nil {
				t.Fatalf("SendPrompt: %+v", rpcErr)
			}
			active, baseSeq, _ := rtMgr.ActiveTurnOwnership("codex", tc.sessionID)
			if !active || baseSeq != tc.wantInitAssistSeq {
				t.Fatalf("expected turnBaseSeq=%d, got active=%v baseSeq=%d", tc.wantInitAssistSeq, active, baseSeq)
			}

			key := runtime.SessionKey{AgentType: "codex", SessionID: tc.sessionID}
			drv.cb.OnTurnStarted(key, "t-err")
			drv.cb.OnContentDelta(key, "t-err", "seg-1", "Partial assistant output before error")

			// Disk transcript writes ONLY the new user message (LatestUserSeq=1, LatestAssistantSeq=0).
			sessionFile := filepath.Join(codexDir, "rollout-2026-"+tc.sessionID+".jsonl")
			userOnlyJSONL := strings.Join([]string{
				`{"timestamp":"2026-03-01T10:10:00Z","type":"session_meta","payload":{"session_id":"` + tc.sessionID + `","cwd":"` + projDir + `"}}`,
				`{"timestamp":"2026-03-01T10:10:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"new user turn"}]}}`,
			}, "\n") + "\n"
			if err := os.WriteFile(sessionFile, []byte(userOnlyJSONL), 0o600); err != nil {
				t.Fatal(err)
			}

			// Turn fails before persisting any assistant message.
			drv.cb.OnTurnFinished(key, protocol.TurnOutcome{
				TurnID: "t-err",
				State:  "error",
				Error:  "stream disconnected",
			})

			// LookupSessionSeqWatermark must NOT inflate assistantSeq to prefixLen.
			if aSeq, uSeq := mgr.LookupSessionSeqWatermark("codex", tc.sessionID); aSeq != tc.wantDiskAssistSeq || uSeq != tc.wantDiskUserSeq {
				t.Fatalf("expected disk-backed watermark (%d, %d), got (%d, %d)", tc.wantDiskAssistSeq, tc.wantDiskUserSeq, aSeq, uSeq)
			}

			live, rpcErr := rtMgr.GetSessionLiveState(ctx, "codex", tc.sessionID, projDir, false)
			if rpcErr != nil {
				t.Fatalf("GetSessionLiveState: %+v", rpcErr)
			}
			if live.Status != "error" || live.LastError != "stream disconnected" {
				t.Fatalf("expected error state, got %+v", live)
			}
			if len(live.UnpersistedPartialSegments) != 1 || live.UnpersistedPartialSegments[0].Markdown != "Partial assistant output before error" {
				t.Fatalf("expected unpersisted partial segment retained when only user message landed on disk, got %+v", live.UnpersistedPartialSegments)
			}
		})
	}
}
