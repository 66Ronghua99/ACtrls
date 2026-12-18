package runtime

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func TestACPDriverReactiveWakeupPromotionAndFinish(t *testing.T) {
	ctx := context.Background()
	cfg := &config.Config{
		MachineID:   "m-acp-wakeup",
		Mode:        config.ModeControl,
		EnabledCLIs: []string{"agy"},
	}
	drv := NewACPDriver(ACPDriverOptions{AgentType: "agy"})

	var bgRunning atomic.Bool
	var finishedMu sync.Mutex
	var finishedCount int

	rtMgr := NewManager(cfg, nil, []Driver{drv}, ManagerCallbacks{
		CheckAdapterStillRunning: func(agentType, sessionID string) bool {
			return agentType == "agy" && bgRunning.Load()
		},
		OnTurnFinished: func(_ context.Context, agentType, sessionID string, _ error) {
			if agentType == "agy" && sessionID == "s-wakeup" {
				finishedMu.Lock()
				finishedCount++
				finishedMu.Unlock()
			}
		},
	})
	t.Cleanup(func() { rtMgr.Shutdown(ctx) })

	const sid = "s-wakeup"
	key := SessionKey{AgentType: "agy", SessionID: sid}

	// Simulate an agy session whose foreground ACP session/prompt already returned
	// (activeTurn == false, stale turnID still populated on acpSessionMeta).
	drv.mu.Lock()
	drv.sessions[sid] = &acpSessionMeta{
		sessionID:  sid,
		activeTurn: false,
		turnID:     "turn-prev-1",
	}
	drv.mu.Unlock()

	rtMgr.mu.Lock()
	rtMgr.sessions[key] = &managedSession{
		key:             key,
		status:          "idle",
		hasExecutedTurn: true,
		pending:         make(map[string]protocol.PendingInteraction),
		resolving:       make(map[string]bool),
		lastActiveAt:    time.Now(),
	}
	rtMgr.mu.Unlock()

	getLive := func() *protocol.SessionLiveState {
		live, rpcErr := rtMgr.GetSessionLiveState(ctx, "agy", sid, "", false)
		if rpcErr != nil || live == nil {
			t.Fatalf("GetSessionLiveState: live=%+v err=%+v", live, rpcErr)
		}
		return live
	}

	makeChunkParams := func(text string) json.RawMessage {
		raw, _ := json.Marshal(map[string]any{
			"sessionId": sid,
			"update": map[string]any{
				"sessionUpdate": "agent_message_chunk",
				"content": map[string]any{
					"type": "text",
					"text": text,
				},
			},
		})
		return raw
	}

	// 1. When adapter is NOT running background work, unsolicited updates must stay suppressed.
	bgRunning.Store(false)
	drv.handleNotification("session/update", makeChunkParams("should be ignored while idle"))
	if live := getLive(); live.Status != "idle" || len(live.LiveSegments) != 0 {
		t.Fatalf("expected idle session to suppress unsolicited chunk when bgRunning=false, got live=%+v", live)
	}

	// 2. When the previous turn was explicitly cancelled, unsolicited updates must remain suppressed.
	bgRunning.Store(true)
	drv.mu.Lock()
	drv.sessions[sid].cancelledTurnID = "turn-prev-1"
	drv.mu.Unlock()
	drv.handleNotification("session/update", makeChunkParams("should be ignored after cancel"))
	if live := getLive(); live.Status != "idle" || len(live.LiveSegments) != 0 {
		t.Fatalf("expected cancelled session to suppress unsolicited chunk, got live=%+v", live)
	}

	// 3. When background work is active and turn was NOT cancelled, ACPDriver must forward
	//    the unsolicited notification with empty turnID, and runtime.Manager must promote it
	//    into a synthetic "wakeup-*" turn.
	drv.mu.Lock()
	drv.sessions[sid].cancelledTurnID = ""
	drv.mu.Unlock()
	drv.handleNotification("session/update", makeChunkParams("Background job finished cleanly"))

	live := getLive()
	if live.Status != "running" {
		t.Fatalf("expected promoted status=running, got %q", live.Status)
	}
	if !strings.HasPrefix(live.TurnID, "wakeup-") {
		t.Fatalf("expected synthetic wakeup-* turnID on promotion, got %q", live.TurnID)
	}
	if len(live.LiveSegments) == 0 || live.LiveSegments[0].Markdown != "Background job finished cleanly" {
		t.Fatalf("expected reactive-wakeup chunk streamed live, got segs=%+v", live.LiveSegments)
	}

	// 4. FinishBackgroundWakeup must seal the wakeup-* turn, bump TurnFinishedSeq, and fire OnTurnFinished.
	if seqBefore := rtMgr.TurnFinishedSeq("agy", sid); seqBefore != 0 {
		t.Fatalf("expected TurnFinishedSeq=0 before FinishBackgroundWakeup, got %d", seqBefore)
	}
	bgRunning.Store(false)
	rtMgr.FinishBackgroundWakeup("agy", sid)

	if seqAfter := rtMgr.TurnFinishedSeq("agy", sid); seqAfter != 1 {
		t.Fatalf("expected TurnFinishedSeq=1 after FinishBackgroundWakeup, got %d", seqAfter)
	}
	if liveAfter := getLive(); liveAfter.Status != "idle" {
		t.Fatalf("expected session returned to idle after FinishBackgroundWakeup, got live=%+v", liveAfter)
	}
	finishedMu.Lock()
	gotFinished := finishedCount
	finishedMu.Unlock()
	if gotFinished != 1 {
		t.Fatalf("expected OnTurnFinished called once after FinishBackgroundWakeup, got %d", gotFinished)
	}
}

func TestACPPermissionRequestCancelWithEmptyValidOpts(t *testing.T) {
	drv := NewACPDriver(ACPDriverOptions{AgentType: "agy"})
	defer drv.Shutdown(context.Background())

	requestedCh := make(chan protocol.PendingInteraction, 4)
	drv.SetCallbacks(DriverCallbacks{
		OnInteractionRequested: func(_ SessionKey, item protocol.PendingInteraction) {
			requestedCh <- item
		},
	})

	drv.mu.Lock()
	drv.sessions["s-empty-opts"] = &acpSessionMeta{
		sessionID:  "s-empty-opts",
		activeTurn: true,
		turnID:     "t-1",
	}
	drv.mu.Unlock()

	params, _ := json.Marshal(map[string]any{
		"sessionId": "s-empty-opts",
		"toolCall": map[string]any{
			"title": "Confirm action",
		},
		"options": []any{},
	})

	resCh := make(chan map[string]any, 1)
	go func() {
		res, err := drv.handlePermissionRequest(context.Background(), params)
		if err != nil {
			t.Errorf("handlePermissionRequest err: %v", err)
			return
		}
		resMap, _ := res.(map[string]any)
		resCh <- resMap
	}()

	var item protocol.PendingInteraction
	select {
	case item = <-requestedCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for permission interaction")
	}

	if err := drv.RespondInteraction(context.Background(), "s-empty-opts", InteractionResponse{
		InteractionID: item.InteractionID,
		Decision:      "cancel",
	}); err != nil {
		t.Fatalf("RespondInteraction(cancel): %v", err)
	}

	select {
	case res := <-resCh:
		outcome, _ := res["outcome"].(map[string]any)
		if outcome["outcome"] != "cancelled" {
			t.Fatalf("expected outcome=cancelled even when validOpts is empty, got %+v", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for permission response")
	}
}

func TestReactiveWakeupPromotionTOCTOUClosesOrphanedTurn(t *testing.T) {
	cases := []struct {
		name    string
		trigger func(rtMgr *Manager, key SessionKey)
	}{
		{
			name: "handleActivity",
			trigger: func(rtMgr *Manager, key SessionKey) {
				rtMgr.handleActivity(key, protocol.LiveActivity{
					Phase: "running",
					Label: "Background tool output",
				})
			},
		},
		{
			name: "handleContentDelta",
			trigger: func(rtMgr *Manager, key SessionKey) {
				rtMgr.handleContentDelta(key, "", "seg-1", "late background delta")
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			cfg := &config.Config{
				MachineID:   "m-wakeup-toctou",
				Mode:        config.ModeControl,
				EnabledCLIs: []string{"agy"},
			}

			const sid = "s-toctou"
			key := SessionKey{AgentType: "agy", SessionID: sid}

			var bgRunning atomic.Bool
			bgRunning.Store(true)

			var finishedMu sync.Mutex
			var finishedCount int
			var rtMgr *Manager

			rtMgr = NewManager(cfg, nil, nil, ManagerCallbacks{
				CheckAdapterStillRunning: func(agentType, sessionID string) bool {
					return agentType == "agy" && sessionID == sid && bgRunning.Load()
				},
				LookupSessionSeqWatermark: func(agentType, sessionID string) (int64, int64) {
					// Simulate watcher observing adapter background running -> idle and calling
					// FinishBackgroundWakeup right in the TOCTOU window between the initial
					// checkAdapterStillRunning(key) and reacquiring m.mu to promote wakeup-*.
					if agentType == "agy" && sessionID == sid && bgRunning.CompareAndSwap(true, false) {
						rtMgr.FinishBackgroundWakeup(agentType, sessionID)
					}
					return 0, 0
				},
				OnTurnFinished: func(_ context.Context, agentType, sessionID string, _ error) {
					if agentType == "agy" && sessionID == sid {
						finishedMu.Lock()
						finishedCount++
						finishedMu.Unlock()
					}
				},
			})
			t.Cleanup(func() { rtMgr.Shutdown(ctx) })

			rtMgr.mu.Lock()
			rtMgr.sessions[key] = &managedSession{
				key:             key,
				status:          "idle",
				hasExecutedTurn: true,
				pending:         make(map[string]protocol.PendingInteraction),
				resolving:       make(map[string]bool),
				lastActiveAt:    time.Now(),
			}
			rtMgr.mu.Unlock()

			tc.trigger(rtMgr, key)

			if rtMgr.IsSessionBusy("agy", sid) {
				t.Fatalf("expected session NOT to remain stuck busy after TOCTOU promotion")
			}
			live, rpcErr := rtMgr.GetSessionLiveState(ctx, "agy", sid, "", false)
			if rpcErr != nil || live == nil {
				t.Fatalf("GetSessionLiveState: live=%+v err=%+v", live, rpcErr)
			}
			if live.Status != "idle" {
				t.Fatalf("expected session status=idle after post-promotion settlement, got %q", live.Status)
			}
			if seq := rtMgr.TurnFinishedSeq("agy", sid); seq != 1 {
				t.Fatalf("expected TurnFinishedSeq=1 after post-promotion settlement, got %d", seq)
			}
			finishedMu.Lock()
			gotFinished := finishedCount
			finishedMu.Unlock()
			if gotFinished != 1 {
				t.Fatalf("expected OnTurnFinished called once, got %d", gotFinished)
			}
		})
	}
}
