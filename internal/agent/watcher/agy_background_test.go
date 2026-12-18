package watcher

import (
	"context"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/adapters"
	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/agent/store"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

type agyBgFakeAdapter struct {
	mu      sync.Mutex
	records []adapters.SessionRecord
}

func (a *agyBgFakeAdapter) Name() string        { return "agy" }
func (a *agyBgFakeAdapter) BinaryName() string  { return "agy" }
func (a *agyBgFakeAdapter) WatchRoots() []string { return nil }
func (a *agyBgFakeAdapter) Discover(_ context.Context, _ []string) ([]adapters.SessionRecord, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]adapters.SessionRecord, len(a.records))
	copy(out, a.records)
	return out, nil
}
func (a *agyBgFakeAdapter) ParseSessionFile(_ string) (*adapters.SessionRecord, error) {
	return nil, nil
}
func (a *agyBgFakeAdapter) RunFollowUp(_ context.Context, _ adapters.SessionRecord, _ string, _ adapters.PromptOptions) (*exec.Cmd, error) {
	return nil, nil
}
func (a *agyBgFakeAdapter) RunNewSession(_ context.Context, _, _ string, _ adapters.PromptOptions) (*exec.Cmd, error) {
	return nil, nil
}
func (a *agyBgFakeAdapter) SetStatus(sessionID, status string, updatedAt int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.records {
		if a.records[i].SessionID == sessionID {
			a.records[i].Status = status
			a.records[i].UpdatedAt = updatedAt
		}
	}
}

func TestAgyBackgroundRunningStatusWakeupAndPromptQueueDeferral(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	projDir := filepath.Join(tmp, "proj")
	nowUnix := time.Now().Unix()

	st, err := store.Open(filepath.Join(tmp, "state.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := &config.Config{
		MachineID:    "m-agy-bg",
		Mode:         config.ModeControl,
		EnabledCLIs:  []string{"agy"},
		AllowedRoots: []string{projDir},
	}

	const sid = "agy-bg-sess-1"
	adp := &agyBgFakeAdapter{
		records: []adapters.SessionRecord{
			{
				AgentType:          "agy",
				SessionID:          sid,
				ProjectPath:        projDir,
				Title:              "Background Task Session",
				Status:             "running",
				UpdatedAt:          nowUnix,
				LatestAssistantSeq: 1,
				LatestUserSeq:      1,
			},
		},
	}

	drv := newQueueTestDriver("agy")
	var liveEventsMu sync.Mutex
	var liveEvents []protocol.SessionLiveUpdateEvent

	var mgr *Manager
	rtMgr := runtime.NewManager(cfg, st, []runtime.Driver{drv}, runtime.ManagerCallbacks{
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			liveEventsMu.Lock()
			liveEvents = append(liveEvents, ev)
			liveEventsMu.Unlock()
		},
		OnTurnFinished: func(evCtx context.Context, agentType, sessionID string, turnErr error) {
			if mgr != nil {
				mgr.OnNativeTurnFinished(evCtx, agentType, sessionID, turnErr)
			}
		},
	})
	t.Cleanup(func() { rtMgr.Shutdown(context.Background()) })

	mgr = NewManager(cfg, st, nil, []adapters.AgentAdapter{adp}, nil)
	mgr.SetRuntime(rtMgr)
	t.Cleanup(func() { mgr.Stop() })

	var bgIdleCalled atomic.Int32
	mgr.AddBackgroundIdleListener(func(agentType, sessionID string) {
		if agentType == "agy" && sessionID == sid {
			bgIdleCalled.Add(1)
		}
	})

	// 1. Baseline scan discovers agy session with DB status "running".
	mgr.InitBaseline(ctx)
	if !mgr.IsAdapterBackgroundRunning("agy", sid) {
		t.Fatalf("expected IsAdapterBackgroundRunning=true while adapter reports running")
	}

	// 2. Start a native ACP turn, enqueue a follow-up prompt, then finish the ACP turn
	//    while agy's conversation_summaries.db remains RUNNING.
	if rpcErr := rtMgr.SendPrompt(ctx, "agy", sid, projDir, runtime.PromptInput{Text: "launch background command"}, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("rtMgr.SendPrompt: %+v", rpcErr)
	}
	// Drain the initial prompt from sendCh.
	select {
	case <-drv.sendCh:
	case <-time.After(time.Second):
		t.Fatalf("expected initial prompt sent to driver")
	}

	// Enqueue a follow-up prompt while running.
	resp, rpcErr := mgr.SendPrompt(ctx, "agy", sid, "follow-up after background", nil, runtime.ConfigPatch{})
	if rpcErr != nil || resp == nil || !resp.Queued {
		t.Fatalf("expected follow-up prompt to be queued, got resp=%+v err=%+v", resp, rpcErr)
	}

	// ACP session/prompt returns while DB stays RUNNING.
	adp.SetStatus(sid, "running", time.Now().Unix())
	drv.mu.Lock()
	cb := drv.cb
	drv.mu.Unlock()
	cb.OnTurnFinished(runtime.SessionKey{AgentType: "agy", SessionID: sid}, protocol.TurnOutcome{
		TurnID: "turn-1",
		State:  "completed",
	})

	// Rescan: OverlaySummary is "idle", but watcher MUST preserve "running" for agy background work!
	mgr.scanAll(ctx, false)
	sessions, err := mgr.ListSessions(ctx)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("ListSessions: len=%d err=%v", len(sessions), err)
	}
	if sessions[0].Status != "running" {
		t.Fatalf("expected agy session status preserved as running while background task is active, got %q", sessions[0].Status)
	}
	live, liveErr := mgr.GetSessionLiveState(ctx, "agy", sid)
	if liveErr != nil || live == nil || live.Status != "running" {
		t.Fatalf("expected GetSessionLiveState status=running, got live=%+v err=%+v", live, liveErr)
	}

	// Queued prompt MUST NOT have fired early!
	select {
	case unexpected := <-drv.sendCh:
		t.Fatalf("queued prompt fired prematurely while agy background task was running: %+v", unexpected)
	case <-time.After(120 * time.Millisecond):
	}

	// 3. Reactive wakeup: unsolicited OnContentDelta arrives after ACP turn returned.
	//    Runtime MUST promote session into active live streaming ("wakeup-*") instead of dropping!
	cb.OnContentDelta(runtime.SessionKey{AgentType: "agy", SessionID: sid}, "", "seg-wakeup", "Background command finished with exit 0")
	liveAfterWakeup, liveErr := mgr.GetSessionLiveState(ctx, "agy", sid)
	if liveErr != nil || liveAfterWakeup == nil {
		t.Fatalf("GetSessionLiveState after wakeup: %+v", liveErr)
	}
	if liveAfterWakeup.Status != "running" || len(liveAfterWakeup.LiveSegments) == 0 ||
		liveAfterWakeup.LiveSegments[0].Markdown != "Background command finished with exit 0" {
		t.Fatalf("expected reactive wakeup delta streamed live, got status=%q segs=%+v", liveAfterWakeup.Status, liveAfterWakeup.LiveSegments)
	}

	// 4. Adapter transitions out of RUNNING -> idle:
	//    - background-idle listener fires
	//    - synthetic wakeup turn completes
	//    - deferred queued prompt auto-dispatches!
	adp.SetStatus(sid, "idle", time.Now().Unix())
	mgr.scanAll(ctx, false)

	if bgIdleCalled.Load() != 1 {
		t.Fatalf("expected AddBackgroundIdleListener called once on transition to idle, got %d", bgIdleCalled.Load())
	}
	select {
	case dispatched := <-drv.sendCh:
		if dispatched.Text != "follow-up after background" {
			t.Fatalf("expected queued follow-up dispatched, got %q", dispatched.Text)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for deferred queued prompt to dispatch after agy background work settled")
	}
}

func TestAgyScanSessionNowSettlementAndEnqueueDuringBackground(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	projDir := filepath.Join(tmp, "proj")
	nowUnix := time.Now().Unix()

	st, err := store.Open(filepath.Join(tmp, "state.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := &config.Config{
		MachineID:    "m-agy-scan-now",
		Mode:         config.ModeControl,
		EnabledCLIs:  []string{"agy"},
		AllowedRoots: []string{projDir},
	}

	const sid = "agy-bg-scan-now-1"
	adp := &agyBgFakeAdapter{
		records: []adapters.SessionRecord{
			{
				AgentType:          "agy",
				SessionID:          sid,
				ProjectPath:        projDir,
				Title:              "Background ScanNow Session",
				Status:             "running",
				UpdatedAt:          nowUnix,
				LatestAssistantSeq: 1,
				LatestUserSeq:      1,
			},
		},
	}

	drv := newQueueTestDriver("agy")
	var mgr *Manager
	rtMgr := runtime.NewManager(cfg, st, []runtime.Driver{drv}, runtime.ManagerCallbacks{
		OnTurnFinished: func(evCtx context.Context, agentType, sessionID string, turnErr error) {
			if mgr != nil {
				mgr.OnNativeTurnFinished(evCtx, agentType, sessionID, turnErr)
			}
		},
	})
	t.Cleanup(func() { rtMgr.Shutdown(context.Background()) })

	mgr = NewManager(cfg, st, nil, []adapters.AgentAdapter{adp}, nil)
	mgr.SetRuntime(rtMgr)
	t.Cleanup(func() { mgr.Stop() })

	var bgIdleCalled atomic.Int32
	mgr.AddBackgroundIdleListener(func(agentType, sessionID string) {
		if agentType == "agy" && sessionID == sid {
			bgIdleCalled.Add(1)
		}
	})

	mgr.InitBaseline(ctx)

	// Run initial ACP turn and finish it while adapter DB stays RUNNING.
	if rpcErr := rtMgr.SendPrompt(ctx, "agy", sid, projDir, runtime.PromptInput{Text: "kick off bg"}, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("rtMgr.SendPrompt: %+v", rpcErr)
	}
	select {
	case <-drv.sendCh:
	case <-time.After(time.Second):
		t.Fatalf("expected initial prompt dispatched")
	}

	adp.SetStatus(sid, "running", time.Now().Unix())
	drv.mu.Lock()
	cb := drv.cb
	drv.mu.Unlock()
	cb.OnTurnFinished(runtime.SessionKey{AgentType: "agy", SessionID: sid}, protocol.TurnOutcome{
		TurnID: "turn-1",
		State:  "completed",
	})
	if !mgr.IsAdapterBackgroundRunning("agy", sid) {
		t.Fatalf("expected IsAdapterBackgroundRunning=true after ACP turn ended")
	}

	// 1. First prompt sent on empty queue while background is running MUST be queued (not dispatched).
	resp1, rpcErr := mgr.SendPrompt(ctx, "agy", sid, "first bg-deferred prompt", nil, runtime.ConfigPatch{})
	if rpcErr != nil || resp1 == nil || !resp1.Queued {
		t.Fatalf("expected first prompt queued during agy background run, got resp=%+v err=%+v", resp1, rpcErr)
	}

	// 2. Second prompt sent while background is still running MUST also queue without triggering FIFO dispatch.
	resp2, rpcErr := mgr.SendPrompt(ctx, "agy", sid, "second bg-deferred prompt", nil, runtime.ConfigPatch{})
	if rpcErr != nil || resp2 == nil || !resp2.Queued {
		t.Fatalf("expected second prompt queued during agy background run, got resp=%+v err=%+v", resp2, rpcErr)
	}

	select {
	case unexpected := <-drv.sendCh:
		t.Fatalf("prompt dispatched prematurely while agy background was running: %+v", unexpected)
	case <-time.After(120 * time.Millisecond):
	}

	// 3. Adapter settles to idle and ScanSessionNow observes it (before periodic scanAll).
	//    ScanSessionNow MUST fire onAdapterBackgroundIdle and auto-dispatch the first queued prompt!
	adp.SetStatus(sid, "idle", time.Now().Unix())
	mgr.ScanSessionNow(ctx, "agy", sid)

	if bgIdleCalled.Load() != 1 {
		t.Fatalf("expected ScanSessionNow to trigger onAdapterBackgroundIdle once, got %d", bgIdleCalled.Load())
	}
	select {
	case dispatched := <-drv.sendCh:
		if dispatched.Text != "first bg-deferred prompt" {
			t.Fatalf("expected first queued prompt dispatched after ScanSessionNow settled background, got %q", dispatched.Text)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for queued prompt dispatch after ScanSessionNow")
	}
}

func TestPromptQueueTOCTOURecoveryOnBackgroundIdleSettlement(t *testing.T) {
	cases := []struct {
		name string
		call func(ctx context.Context, mgr *Manager, sid string)
	}{
		{
			name: "OnNativeTurnFinished",
			call: func(ctx context.Context, mgr *Manager, sid string) {
				mgr.OnNativeTurnFinished(ctx, "agy", sid, nil)
			},
		},
		{
			name: "tryStartFIFOOrTargetDispatch",
			call: func(_ context.Context, mgr *Manager, sid string) {
				mgr.tryStartFIFOOrTargetDispatch("agy", sid, "")
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			tmp := t.TempDir()
			projDir := filepath.Join(tmp, "proj")
			nowUnix := time.Now().Unix()

			st, err := store.Open(filepath.Join(tmp, "state.db"))
			if err != nil {
				t.Fatalf("store.Open: %v", err)
			}
			t.Cleanup(func() { _ = st.Close() })

			cfg := &config.Config{
				MachineID:    "m-toctou-" + tc.name,
				Mode:         config.ModeControl,
				EnabledCLIs:  []string{"agy"},
				AllowedRoots: []string{projDir},
			}
			sid := "agy-toctou-" + tc.name
			adp := &agyBgFakeAdapter{
				records: []adapters.SessionRecord{
					{
						AgentType:          "agy",
						SessionID:          sid,
						ProjectPath:        projDir,
						Title:              "TOCTOU Test Session",
						Status:             "running",
						UpdatedAt:          nowUnix,
						LatestAssistantSeq: 1,
						LatestUserSeq:      1,
					},
				},
			}

			drv := newQueueTestDriver("agy")
			rtMgr := runtime.NewManager(cfg, st, []runtime.Driver{drv}, runtime.ManagerCallbacks{})
			t.Cleanup(func() { rtMgr.Shutdown(context.Background()) })

			mgr := NewManager(cfg, st, nil, []adapters.AgentAdapter{adp}, nil)
			mgr.SetRuntime(rtMgr)
			t.Cleanup(func() { mgr.Stop() })

			mgr.InitBaseline(ctx)
			if !mgr.IsAdapterBackgroundRunning("agy", sid) {
				t.Fatalf("expected IsAdapterBackgroundRunning=true initially")
			}

			// Seed a queued prompt while waitingBackgroundIdle is false (as if queued during active native turn).
			key := mgr.runs.Key("agy", sid)
			mgr.queueMu.Lock()
			mgr.promptQueues = map[string]*sessionPromptQueue{
				key: {
					agentType: "agy",
					sessionID: sid,
					items: []*queuedPrompt{
						{
							QueueID:     "q-toctou-1",
							AgentType:   "agy",
							SessionID:   sid,
							ProjectPath: projDir,
							Text:        "must not strand in waitingBackgroundIdle",
							State:       "queued",
						},
					},
				},
			}
			// Hold queueMu while launching the caller so it reads IsAdapterBackgroundRunning()==true
			// and blocks on m.queueMu.Lock().
			done := make(chan struct{})
			go func() {
				defer close(done)
				tc.call(ctx, mgr, sid)
			}()

			// Wait briefly for goroutine to pass IsAdapterBackgroundRunning() and block on queueMu.Lock().
			time.Sleep(30 * time.Millisecond)

			// Simulate background work settling to idle in the TOCTOU window BEFORE the caller
			// acquires queueMu and sets waitingBackgroundIdle=true (no further onAdapterBackgroundIdle will fire).
			mgr.mu.Lock()
			if cs, ok := mgr.sessions[key]; ok {
				cs.rawAdapterStatus = "idle"
				cs.rec.Status = "idle"
				mgr.sessions[key] = cs
			}
			mgr.mu.Unlock()
			mgr.queueMu.Unlock()

			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatalf("timed out waiting for %s to finish", tc.name)
			}

			select {
			case dispatched := <-drv.sendCh:
				if dispatched.Text != "must not strand in waitingBackgroundIdle" {
					t.Fatalf("unexpected dispatched prompt: %q", dispatched.Text)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("queued prompt stranded in waitingBackgroundIdle=true after TOCTOU race in %s", tc.name)
			}
		})
	}
}
