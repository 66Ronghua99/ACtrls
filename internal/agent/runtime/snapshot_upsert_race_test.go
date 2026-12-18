package runtime

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime/broker"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func readBrokerSessionMeta(t *testing.T, ctx context.Context, bc *broker.Client, procID, sessionID string) json.RawMessage {
	t.Helper()
	st, err := bc.Status(ctx)
	if err != nil {
		t.Fatalf("broker Status: %v", err)
	}
	for _, p := range st.Procs {
		if p.ProcID != procID {
			continue
		}
		if raw, ok := p.Sessions[sessionID]; ok {
			return raw
		}
	}
	return nil
}

func spawnSleepBrokerProc(t *testing.T, ctx context.Context, _ *brokerTestEnv, bc *broker.Client, agentType, _ string) *broker.ProcSnapshot {
	t.Helper()
	procSnap, err := bc.EnsureProc(ctx, broker.EnsureProcRequest{
		AgentType: agentType,
	})
	if err != nil {
		t.Fatalf("EnsureProc(%s): %v", agentType, err)
	}
	return procSnap
}

// TestSyncActiveTurnSnapshot_RejectsStaleTurnAndMonotonicLiveRev verifies that both
// ACPDriver.SyncActiveTurnSnapshot and CodexDriver.SyncActiveTurnSnapshot:
//  1. Reject delayed Turn-1 snapshots after Turn-2 starts (both by TurnID mismatch
//     and by the session-level monotonic lastSnapshotLiveRev watermark when activeTurnSnapshot
//     has been cleared to nil).
//  2. Reject snapshots matching cancelledTurnID or targeting an already-cancelled turn.
//  3. Preserve the lastSnapshotLiveRev watermark across AttachExisting restore.
func TestSyncActiveTurnSnapshot_RejectsStaleTurnAndMonotonicLiveRev(t *testing.T) {
	t.Run("acp", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		bc, _, err := broker.Dial(ctx, env.sockPath, broker.ClientHandlers{})
		if err != nil {
			t.Fatalf("broker.Dial: %v", err)
		}
		defer bc.Close()

		procSnap := spawnSleepBrokerProc(t, ctx, env, bc, "agy", "acp-snap-guard")
		conn := newBrokerJSONRPCConn(ctx, bc, procSnap.ProcID, "", 0, rpcHandlers{})
		defer conn.Detach()

		drv := NewACPDriver(ACPDriverOptions{AgentType: "agy"})
		defer drv.Shutdown(context.Background())

		const sid = "acp-sess-stale-guard"
		drv.mu.Lock()
		drv.sessions[sid] = &acpSessionMeta{
			sessionID:   sid,
			projectPath: env.projDir,
			conn:        conn,
			activeTurn:  true,
			turnID:      "turn-1",
		}
		drv.mu.Unlock()

		// Turn 1 persists snapshot at LiveRevision=10.
		drv.SyncActiveTurnSnapshot(sid, &ActiveTurnSnapshot{
			LiveRevision:       10,
			TurnID:             "turn-1",
			LastAckedBrokerSeq: 5,
			Segments:           []protocol.LiveSegment{{SegmentID: "s1", Status: "streaming", Markdown: "turn-1-body"}},
		})
		raw := readBrokerSessionMeta(t, ctx, bc, procSnap.ProcID, sid)
		var ps acpPersistedSession
		if err := json.Unmarshal(raw, &ps); err != nil {
			t.Fatalf("unmarshal turn-1 meta: %v", err)
		}
		if ps.ActiveTurnSnapshot == nil || ps.ActiveTurnSnapshot.TurnID != "turn-1" || ps.ActiveTurnSnapshot.LiveRevision != 10 {
			t.Fatalf("expected turn-1 snapshot persisted, got %+v", ps.ActiveTurnSnapshot)
		}

		// Turn 1 finishes (clearing activeTurnSnapshot) and Turn 2 starts.
		drv.mu.Lock()
		meta := drv.sessions[sid]
		meta.activeTurn = true
		meta.turnID = "turn-2"
		meta.cancelledTurnID = ""
		meta.activeTurnSnapshot = nil
		drv.mu.Unlock()
		drv.syncLatestSessionMeta(sid)

		// Delayed Turn-1 snapshot with mismatched TurnID (even with higher LiveRevision) must be rejected.
		drv.SyncActiveTurnSnapshot(sid, &ActiveTurnSnapshot{
			LiveRevision:       25,
			TurnID:             "turn-1",
			LastAckedBrokerSeq: 9,
			Segments:           []protocol.LiveSegment{{SegmentID: "s1", Status: "streaming", Markdown: "stale-turn-1"}},
		})
		// Delayed Turn-1 snapshot with empty TurnID and <= lastSnapshotLiveRev (10) must be rejected.
		drv.SyncActiveTurnSnapshot(sid, &ActiveTurnSnapshot{
			LiveRevision:       10,
			TurnID:             "",
			LastAckedBrokerSeq: 6,
			Segments:           []protocol.LiveSegment{{SegmentID: "s1", Status: "streaming", Markdown: "stale-equal-rev"}},
		})
		drv.SyncActiveTurnSnapshot(sid, &ActiveTurnSnapshot{
			LiveRevision:       8,
			TurnID:             "",
			LastAckedBrokerSeq: 4,
			Segments:           []protocol.LiveSegment{{SegmentID: "s1", Status: "streaming", Markdown: "stale-lower-rev"}},
		})

		raw = readBrokerSessionMeta(t, ctx, bc, procSnap.ProcID, sid)
		ps = acpPersistedSession{}
		if err := json.Unmarshal(raw, &ps); err != nil {
			t.Fatalf("unmarshal post-stale meta: %v", err)
		}
		if ps.ActiveTurnSnapshot != nil {
			t.Fatalf("expected stale Turn-1 snapshots to be rejected, got %+v", ps.ActiveTurnSnapshot)
		}

		// Genuine Turn-2 snapshot with higher LiveRevision is accepted.
		drv.SyncActiveTurnSnapshot(sid, &ActiveTurnSnapshot{
			LiveRevision:       12,
			TurnID:             "turn-2",
			LastAckedBrokerSeq: 10,
			Segments:           []protocol.LiveSegment{{SegmentID: "s2", Status: "streaming", Markdown: "turn-2-body"}},
		})
		raw = readBrokerSessionMeta(t, ctx, bc, procSnap.ProcID, sid)
		ps = acpPersistedSession{}
		if err := json.Unmarshal(raw, &ps); err != nil {
			t.Fatalf("unmarshal turn-2 meta: %v", err)
		}
		if ps.ActiveTurnSnapshot == nil || ps.ActiveTurnSnapshot.TurnID != "turn-2" || ps.ActiveTurnSnapshot.LiveRevision != 12 {
			t.Fatalf("expected turn-2 snapshot persisted, got %+v", ps.ActiveTurnSnapshot)
		}

		// Once Turn 2 is cancelled, subsequent snapshots for Turn 2 must be rejected even while activeTurn is still true.
		drv.mu.Lock()
		drv.sessions[sid].cancelledTurnID = "turn-2"
		drv.mu.Unlock()
		drv.SyncActiveTurnSnapshot(sid, &ActiveTurnSnapshot{
			LiveRevision:       30,
			TurnID:             "turn-2",
			LastAckedBrokerSeq: 15,
			Segments:           []protocol.LiveSegment{{SegmentID: "s2", Status: "streaming", Markdown: "post-cancel-turn-2"}},
		})
		drv.mu.Lock()
		gotRev := drv.sessions[sid].activeTurnSnapshot.LiveRevision
		drv.mu.Unlock()
		if gotRev != 12 {
			t.Fatalf("expected post-cancel snapshot to be rejected (rev still 12), got %d", gotRev)
		}

		// Verify AttachFromBroker initializes lastSnapshotLiveRev from restored ActiveTurnSnapshot.
		st, err := bc.Status(ctx)
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		drv2 := NewACPDriver(ACPDriverOptions{AgentType: "agy"})
		defer drv2.Shutdown(context.Background())
		drv2.AttachFromBroker(bc, st.Procs, nil)
		drv2.mu.Lock()
		restored := drv2.sessions[sid]
		if restored == nil {
			drv2.mu.Unlock()
			t.Fatalf("expected session %s restored", sid)
		}
		if restored.lastSnapshotLiveRev != 12 {
			drv2.mu.Unlock()
			t.Fatalf("expected restored lastSnapshotLiveRev=12, got %d", restored.lastSnapshotLiveRev)
		}
		// Simulate Turn 3 starting with activeTurnSnapshot cleared: stale rev <= 12 must still be rejected.
		restored.turnID = "turn-3"
		restored.cancelledTurnID = ""
		restored.activeTurn = true
		restored.activeTurnSnapshot = nil
		drv2.mu.Unlock()

		drv2.SyncActiveTurnSnapshot(sid, &ActiveTurnSnapshot{
			LiveRevision:       12,
			TurnID:             "",
			LastAckedBrokerSeq: 20,
			Segments:           []protocol.LiveSegment{{SegmentID: "old", Status: "streaming", Markdown: "stale-after-attach"}},
		})
		drv2.mu.Lock()
		if drv2.sessions[sid].activeTurnSnapshot != nil {
			drv2.mu.Unlock()
			t.Fatalf("expected stale snapshot after attach to be rejected")
		}
		drv2.mu.Unlock()
	})

	t.Run("codex", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		bc, _, err := broker.Dial(ctx, env.sockPath, broker.ClientHandlers{})
		if err != nil {
			t.Fatalf("broker.Dial: %v", err)
		}
		defer bc.Close()

		procSnap := spawnSleepBrokerProc(t, ctx, env, bc, "codex", "codex-snap-guard")
		conn := newBrokerJSONRPCConn(ctx, bc, procSnap.ProcID, "", 0, rpcHandlers{})
		defer conn.Detach()

		drv := NewCodexDriver(CodexDriverOptions{})
		defer drv.Shutdown(context.Background())

		const tid = "codex-thread-stale-guard"
		drv.mu.Lock()
		drv.conn = conn
		drv.threads[tid] = &codexThreadMeta{
			threadID:     tid,
			projectPath:  env.projDir,
			conn:         conn,
			turnActive:   true,
			activeTurnID: "turn-1",
		}
		drv.mu.Unlock()

		// Turn 1 persists snapshot at LiveRevision=10.
		drv.SyncActiveTurnSnapshot(tid, &ActiveTurnSnapshot{
			LiveRevision:       10,
			TurnID:             "turn-1",
			LastAckedBrokerSeq: 5,
			Segments:           []protocol.LiveSegment{{SegmentID: "s1", Status: "streaming", Markdown: "turn-1-body"}},
		})
		raw := readBrokerSessionMeta(t, ctx, bc, procSnap.ProcID, tid)
		var pt codexPersistedThread
		if err := json.Unmarshal(raw, &pt); err != nil {
			t.Fatalf("unmarshal turn-1 meta: %v", err)
		}
		if pt.ActiveTurnSnapshot == nil || pt.ActiveTurnSnapshot.TurnID != "turn-1" || pt.ActiveTurnSnapshot.LiveRevision != 10 {
			t.Fatalf("expected turn-1 snapshot persisted, got %+v", pt.ActiveTurnSnapshot)
		}

		// Turn 1 ends (clearing activeTurnSnapshot) and Turn 2 starts.
		drv.mu.Lock()
		meta := drv.threads[tid]
		meta.turnActive = true
		meta.activeTurnID = "turn-2"
		meta.cancelledTurnID = ""
		meta.activeTurnSnapshot = nil
		drv.mu.Unlock()
		drv.syncLatestThreadMeta(tid)

		// Delayed Turn-1 snapshot with mismatched TurnID (even with higher LiveRevision) must be rejected.
		drv.SyncActiveTurnSnapshot(tid, &ActiveTurnSnapshot{
			LiveRevision:       25,
			TurnID:             "turn-1",
			LastAckedBrokerSeq: 9,
			Segments:           []protocol.LiveSegment{{SegmentID: "s1", Status: "streaming", Markdown: "stale-turn-1"}},
		})
		// Delayed Turn-1 snapshot with empty TurnID and <= lastSnapshotLiveRev (10) must be rejected.
		drv.SyncActiveTurnSnapshot(tid, &ActiveTurnSnapshot{
			LiveRevision:       10,
			TurnID:             "",
			LastAckedBrokerSeq: 6,
			Segments:           []protocol.LiveSegment{{SegmentID: "s1", Status: "streaming", Markdown: "stale-equal-rev"}},
		})
		drv.SyncActiveTurnSnapshot(tid, &ActiveTurnSnapshot{
			LiveRevision:       8,
			TurnID:             "",
			LastAckedBrokerSeq: 4,
			Segments:           []protocol.LiveSegment{{SegmentID: "s1", Status: "streaming", Markdown: "stale-lower-rev"}},
		})

		raw = readBrokerSessionMeta(t, ctx, bc, procSnap.ProcID, tid)
		pt = codexPersistedThread{}
		if err := json.Unmarshal(raw, &pt); err != nil {
			t.Fatalf("unmarshal post-stale meta: %v", err)
		}
		if pt.ActiveTurnSnapshot != nil {
			t.Fatalf("expected stale Turn-1 snapshots to be rejected, got %+v", pt.ActiveTurnSnapshot)
		}

		// Genuine Turn-2 snapshot with higher LiveRevision is accepted.
		drv.SyncActiveTurnSnapshot(tid, &ActiveTurnSnapshot{
			LiveRevision:       12,
			TurnID:             "turn-2",
			LastAckedBrokerSeq: 10,
			Segments:           []protocol.LiveSegment{{SegmentID: "s2", Status: "streaming", Markdown: "turn-2-body"}},
		})
		raw = readBrokerSessionMeta(t, ctx, bc, procSnap.ProcID, tid)
		pt = codexPersistedThread{}
		if err := json.Unmarshal(raw, &pt); err != nil {
			t.Fatalf("unmarshal turn-2 meta: %v", err)
		}
		if pt.ActiveTurnSnapshot == nil || pt.ActiveTurnSnapshot.TurnID != "turn-2" || pt.ActiveTurnSnapshot.LiveRevision != 12 {
			t.Fatalf("expected turn-2 snapshot persisted, got %+v", pt.ActiveTurnSnapshot)
		}

		// Snapshot matching cancelledTurnID must be rejected even if a new turn is starting (activeTurnID == "").
		drv.mu.Lock()
		drv.threads[tid].cancelledTurnID = "turn-2"
		drv.threads[tid].activeTurnID = ""
		drv.threads[tid].activeTurnSnapshot = nil
		drv.mu.Unlock()
		drv.SyncActiveTurnSnapshot(tid, &ActiveTurnSnapshot{
			LiveRevision:       30,
			TurnID:             "turn-2",
			LastAckedBrokerSeq: 15,
			Segments:           []protocol.LiveSegment{{SegmentID: "s2", Status: "streaming", Markdown: "cancelled-turn-2"}},
		})
		drv.mu.Lock()
		if drv.threads[tid].activeTurnSnapshot != nil {
			drv.mu.Unlock()
			t.Fatalf("expected cancelledTurnID snapshot to be rejected")
		}
		drv.mu.Unlock()

		// Verify AttachFromBroker initializes lastSnapshotLiveRev from restored ActiveTurnSnapshot.
		st, err := bc.Status(ctx)
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		drv2 := NewCodexDriver(CodexDriverOptions{})
		defer drv2.Shutdown(context.Background())
		drv2.AttachFromBroker(bc, st.Procs, nil)
		drv2.mu.Lock()
		restored := drv2.threads[tid]
		if restored == nil {
			drv2.mu.Unlock()
			t.Fatalf("expected thread %s restored", tid)
		}
		if restored.lastSnapshotLiveRev != 12 {
			drv2.mu.Unlock()
			t.Fatalf("expected restored lastSnapshotLiveRev=12, got %d", restored.lastSnapshotLiveRev)
		}
		restored.activeTurnID = "turn-3"
		restored.cancelledTurnID = ""
		restored.turnActive = true
		restored.activeTurnSnapshot = nil
		drv2.mu.Unlock()

		drv2.SyncActiveTurnSnapshot(tid, &ActiveTurnSnapshot{
			LiveRevision:       12,
			TurnID:             "",
			LastAckedBrokerSeq: 20,
			Segments:           []protocol.LiveSegment{{SegmentID: "old", Status: "streaming", Markdown: "stale-after-attach"}},
		})
		drv2.mu.Lock()
		if drv2.threads[tid].activeTurnSnapshot != nil {
			drv2.mu.Unlock()
			t.Fatalf("expected stale snapshot after attach to be rejected")
		}
		drv2.mu.Unlock()
	})
}

// TestUpsertSerialization_CancelTurnAndSetConfigVsSyncActiveTurnSnapshot verifies that
// CancelTurn and UpdateConfig (SetSessionConfig) serialize their broker UpsertSession writes
// through upsertMu against SyncActiveTurnSnapshot and turn completion, preventing out-of-order
// broker metadata overwrites.
func TestUpsertSerialization_CancelTurnAndSetConfigVsSyncActiveTurnSnapshot(t *testing.T) {
	t.Run("codex_cancel_and_config_serialized_via_upsertMu", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		var connMu sync.Mutex
		var conn *jsonrpcConn
		bc, _, err := broker.Dial(ctx, env.sockPath, broker.ClientHandlers{
			OnStdout: func(_ string, seq uint64, line []byte, _ bool) {
				connMu.Lock()
				c := conn
				connMu.Unlock()
				if c != nil {
					c.InjectIncomingLineWithSeq(seq, line)
				}
			},
		})
		if err != nil {
			t.Fatalf("broker.Dial: %v", err)
		}
		defer bc.Close()

		procSnap := spawnSleepBrokerProc(t, ctx, env, bc, "codex", "codex-upsert-race")
		connMu.Lock()
		conn = newBrokerJSONRPCConn(ctx, bc, procSnap.ProcID, "", 0, rpcHandlers{})
		connMu.Unlock()
		defer conn.Detach()

		drv := NewCodexDriver(CodexDriverOptions{})
		defer drv.Shutdown(context.Background())

		const tid = "codex-thread-upsert-race"
		drv.mu.Lock()
		drv.conn = conn
		drv.catalog = &protocol.CLICatalog{
			AgentType: "codex",
			Models: []protocol.ModelOption{
				{ID: "o3"},
			},
		}
		drv.catalogFetchedAt = time.Now()
		drv.threads[tid] = &codexThreadMeta{
			threadID:     tid,
			projectPath:  env.projDir,
			conn:         conn,
			turnActive:   true,
			activeTurnID: "turn-1",
			config: protocol.SessionConfigState{
				PermissionMode: "default",
				CurrentModel:   "o3",
				CurrentEffort:  "medium",
			},
		}
		drv.mu.Unlock()

		// Deterministic serialization proof: hold upsertMu while CancelTurn runs; CancelTurn
		// must block on upsertMu instead of issuing an unserialized syncBrokerUpsert.
		drv.upsertMu.Lock()
		cancelDone := make(chan error, 1)
		go func() {
			cancelDone <- drv.CancelTurn(ctx, tid)
		}()
		select {
		case err := <-cancelDone:
			drv.upsertMu.Unlock()
			t.Fatalf("CancelTurn returned while upsertMu was held (bypassed upsertMu): err=%v", err)
		case <-time.After(40 * time.Millisecond):
		}
		drv.upsertMu.Unlock()
		if err := <-cancelDone; err != nil {
			t.Fatalf("CancelTurn: %v", err)
		}

		// Concurrent stress: race SyncActiveTurnSnapshot, UpdateConfig, and CancelTurn across turns.
		for iter := 1; iter <= 15; iter++ {
			turnID := "turn-iter-" + string(rune('a'+iter))
			drv.mu.Lock()
			m := drv.threads[tid]
			m.turnActive = true
			m.activeTurnID = turnID
			m.cancelledTurnID = ""
			m.pendingCancel = false
			m.activeTurnSnapshot = nil
			drv.mu.Unlock()
			drv.syncLatestThreadMeta(tid)

			var wg sync.WaitGroup
			for g := 0; g < 4; g++ {
				rev := uint64(iter*100 + g + 1)
				wg.Add(1)
				go func(r uint64) {
					defer wg.Done()
					drv.SyncActiveTurnSnapshot(tid, &ActiveTurnSnapshot{
						LiveRevision:       r,
						TurnID:             turnID,
						LastAckedBrokerSeq: r,
						Segments:           []protocol.LiveSegment{{SegmentID: "seg", Status: "streaming", Markdown: "chunk"}},
					})
				}(rev)
			}
			wg.Add(2)
			go func(allowFull bool) {
				defer wg.Done()
				_, _ = drv.UpdateConfig(ctx, tid, ConfigPatch{}, config.CLIPolicy{AllowFullAccess: allowFull})
			}(iter%2 == 0)
			go func() {
				defer wg.Done()
				cCtx, cCancel := context.WithTimeout(ctx, 25*time.Millisecond)
				defer cCancel()
				_ = drv.CancelTurn(cCtx, tid)
			}()
			wg.Wait()

			raw := readBrokerSessionMeta(t, ctx, bc, procSnap.ProcID, tid)
			var pt codexPersistedThread
			if err := json.Unmarshal(raw, &pt); err != nil {
				t.Fatalf("iter %d unmarshal: %v", iter, err)
			}
			if pt.ActiveTurn || pt.TurnActive || pt.ActiveTurnSnapshot != nil {
				t.Fatalf("iter %d: broker metadata resurrected active turn after CancelTurn: activeTurn=%v turnActive=%v snap=%+v",
					iter, pt.ActiveTurn, pt.TurnActive, pt.ActiveTurnSnapshot)
			}
		}
	})

	t.Run("acp_cancel_finish_and_config_serialized_via_upsertMu", func(t *testing.T) {
		env := startBrokerTestEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		bc, _, err := broker.Dial(ctx, env.sockPath, broker.ClientHandlers{})
		if err != nil {
			t.Fatalf("broker.Dial: %v", err)
		}
		defer bc.Close()

		procSnap := spawnSleepBrokerProc(t, ctx, env, bc, "agy", "acp-upsert-race")
		conn := newBrokerJSONRPCConn(ctx, bc, procSnap.ProcID, "", 0, rpcHandlers{})
		defer conn.Detach()

		drv := NewACPDriver(ACPDriverOptions{AgentType: "agy"})
		defer drv.Shutdown(context.Background())

		const sid = "acp-sess-upsert-race"
		drv.mu.Lock()
		drv.sessions[sid] = &acpSessionMeta{
			sessionID:   sid,
			projectPath: env.projDir,
			conn:        conn,
			activeTurn:  true,
			turnID:      "turn-1",
			config: protocol.SessionConfigState{
				PermissionMode: "default",
			},
		}
		drv.mu.Unlock()

		// Deterministic serialization proof: hold upsertMu while CancelTurn runs; CancelTurn
		// must block on upsertMu instead of bypassing it.
		drv.upsertMu.Lock()
		cancelDone := make(chan error, 1)
		go func() {
			cancelDone <- drv.CancelTurn(ctx, sid)
		}()
		select {
		case err := <-cancelDone:
			drv.upsertMu.Unlock()
			t.Fatalf("ACP CancelTurn returned while upsertMu was held (bypassed upsertMu): err=%v", err)
		case <-time.After(40 * time.Millisecond):
		}
		drv.upsertMu.Unlock()
		if err := <-cancelDone; err != nil {
			t.Fatalf("ACP CancelTurn: %v", err)
		}

		// Concurrent stress: race SyncActiveTurnSnapshot, UpdateConfig, CancelTurn, and turn completion.
		for iter := 1; iter <= 15; iter++ {
			turnID := "acp-turn-iter-" + string(rune('a'+iter))
			drv.mu.Lock()
			m := drv.sessions[sid]
			m.activeTurn = true
			m.turnID = turnID
			m.cancelledTurnID = ""
			m.activeTurnSnapshot = nil
			drv.mu.Unlock()
			drv.syncLatestSessionMeta(sid)

			var wg sync.WaitGroup
			for g := 0; g < 4; g++ {
				rev := uint64(iter*100 + g + 1)
				wg.Add(1)
				go func(r uint64) {
					defer wg.Done()
					drv.SyncActiveTurnSnapshot(sid, &ActiveTurnSnapshot{
						LiveRevision:       r,
						TurnID:             turnID,
						LastAckedBrokerSeq: r,
						Segments:           []protocol.LiveSegment{{SegmentID: "seg", Status: "streaming", Markdown: "chunk"}},
					})
				}(rev)
			}
			wg.Add(3)
			go func() {
				defer wg.Done()
				mode := "full"
				_, _ = drv.UpdateConfig(ctx, sid, ConfigPatch{PermissionMode: &mode}, config.CLIPolicy{AllowFullAccess: true})
			}()
			go func() {
				defer wg.Done()
				_ = drv.CancelTurn(ctx, sid)
			}()
			go func() {
				defer wg.Done()
				drv.mu.Lock()
				if cur, ok := drv.sessions[sid]; ok && cur.turnID == turnID {
					cur.activeTurn = false
					cur.turnID = ""
					cur.promptRPCID = 0
					cur.activeTurnSnapshot = nil
				}
				drv.mu.Unlock()
				drv.syncLatestSessionMeta(sid)
			}()
			wg.Wait()

			raw := readBrokerSessionMeta(t, ctx, bc, procSnap.ProcID, sid)
			var ps acpPersistedSession
			if err := json.Unmarshal(raw, &ps); err != nil {
				t.Fatalf("iter %d unmarshal: %v", iter, err)
			}
			if ps.ActiveTurn || ps.ActiveTurnSnapshot != nil {
				t.Fatalf("iter %d: broker metadata resurrected finished ACP turn: activeTurn=%v snap=%+v",
					iter, ps.ActiveTurn, ps.ActiveTurnSnapshot)
			}
		}
	})
}
