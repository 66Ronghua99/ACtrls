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
	if liveErr != nil || live == nil || (live.Status != "background_running" && live.Status != "running") {
		t.Fatalf("expected GetSessionLiveState status=background_running|running, got live=%+v err=%+v", live, liveErr)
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

func (a *agyBgFakeAdapter) SetRecord(sessionID string, fn func(*adapters.SessionRecord)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.records {
		if a.records[i].SessionID == sessionID {
			fn(&a.records[i])
		}
	}
}

func TestStreamingMidTurnSuppressesHasUnreadUntilTurnSettlesIdle(t *testing.T) {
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
		MachineID:    "m-unread-suppress",
		Mode:         config.ModeControl,
		EnabledCLIs:  []string{"agy"},
		AllowedRoots: []string{projDir},
	}

	const sid = "agy-streaming-unread-1"
	adp := &agyBgFakeAdapter{
		records: []adapters.SessionRecord{
			{
				AgentType:               "agy",
				SessionID:               sid,
				ProjectPath:             projDir,
				Title:                   "Streaming Session",
				Status:                  "idle",
				UpdatedAt:               nowUnix,
				LatestUserSeq:           1,
				LatestAssistantSeq:      2,
				LatestAssistantMarkdown: "Initial reply",
			},
		},
	}

	var evMu sync.Mutex
	var updatedSummaries []protocol.SessionSummary
	var turnCompletedCount int
	emit := func(_ context.Context, action string, payload any) error {
		evMu.Lock()
		defer evMu.Unlock()
		switch action {
		case "session.updated":
			if sum, ok := payload.(protocol.SessionSummary); ok {
				updatedSummaries = append(updatedSummaries, sum)
			}
		case "session.turn_completed":
			turnCompletedCount++
		}
		return nil
	}

	drv := newQueueTestDriver("agy")
	var mgr *Manager
	rtMgr := runtime.NewManager(cfg, st, []runtime.Driver{drv}, runtime.ManagerCallbacks{
		OnSessionUpdated: func(evCtx context.Context, agentType, sessionID string) {
			if mgr != nil {
				mgr.NotifySessionStateChanged(evCtx, agentType, sessionID)
			}
		},
		OnTurnFinished: func(evCtx context.Context, agentType, sessionID string, turnErr error) {
			if mgr != nil {
				mgr.OnNativeTurnFinished(evCtx, agentType, sessionID, turnErr)
			}
		},
	})
	t.Cleanup(func() { rtMgr.Shutdown(context.Background()) })

	mgr = NewManager(cfg, st, nil, []adapters.AgentAdapter{adp}, emit)
	mgr.SetRuntime(rtMgr)
	t.Cleanup(func() { mgr.Stop() })

	mgr.InitBaseline(ctx)
	if err := st.MarkRemoteOrigin("agy", sid, true); err != nil {
		t.Fatalf("MarkRemoteOrigin: %v", err)
	}

	// 1. Start a native streaming turn.
	if rpcErr := rtMgr.SendPrompt(ctx, "agy", sid, projDir, runtime.PromptInput{Text: "do long streaming task"}, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("rtMgr.SendPrompt: %+v", rpcErr)
	}
	select {
	case <-drv.sendCh:
	case <-time.After(time.Second):
		t.Fatalf("expected prompt dispatched")
	}

	// 2. CLI flushes intermediate assistant prose to disk mid-turn while still running.
	adp.SetRecord(sid, func(r *adapters.SessionRecord) {
		r.Status = "running"
		r.LatestUserSeq = 3
		r.LatestAssistantSeq = 4
		r.LatestAssistantMarkdown = "Working on step 1..."
		r.UpdatedAt = time.Now().Unix()
	})
	mgr.scanAll(ctx, false)

	// state.db must preserve unread watermark (LastContentSeq=4 > LastReadSeq=2),
	// while emitted SessionSummary and ListSessions suppress HasUnread while running.
	dbSt, err := st.Get("agy", sid)
	if err != nil || dbSt == nil || !dbSt.HasUnread() || dbSt.LastContentSeq != 4 || dbSt.LastReadSeq != 2 {
		t.Fatalf("expected state.db to preserve unread watermark during running, got %+v err=%v", dbSt, err)
	}
	list, err := mgr.ListSessions(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListSessions: len=%d err=%v", len(list), err)
	}
	if list[0].Status != "running" || list[0].HasUnread {
		t.Fatalf("expected Status=running HasUnread=false mid-turn, got %+v", list[0])
	}
	if !mgr.NotifySessionStateChanged(ctx, "agy", sid) {
		t.Fatalf("expected NotifySessionStateChanged to find cached session")
	}
	evMu.Lock()
	for _, s := range updatedSummaries {
		if s.Status == "running" && s.HasUnread {
			evMu.Unlock()
			t.Fatalf("emitted session.updated with HasUnread=true while running: %+v", s)
		}
	}
	if turnCompletedCount != 0 {
		evMu.Unlock()
		t.Fatalf("expected 0 turn_completed events while running, got %d", turnCompletedCount)
	}
	evMu.Unlock()

	// 3. Turn finishes cleanly and disk transitions to idle -> HasUnread flips true & turn_completed fires.
	adp.SetRecord(sid, func(r *adapters.SessionRecord) {
		r.Status = "idle"
		r.UpdatedAt = time.Now().Unix()
	})
	drv.mu.Lock()
	cb := drv.cb
	drv.mu.Unlock()
	cb.OnTurnFinished(runtime.SessionKey{AgentType: "agy", SessionID: sid}, protocol.TurnOutcome{
		TurnID: "turn-stream-1",
		State:  "completed",
	})
	mgr.scanAll(ctx, false)

	listAfter, err := mgr.ListSessions(ctx)
	if err != nil || len(listAfter) != 1 {
		t.Fatalf("ListSessions after idle: len=%d err=%v", len(listAfter), err)
	}
	if listAfter[0].Status != "idle" || !listAfter[0].HasUnread {
		t.Fatalf("expected Status=idle HasUnread=true once settled, got %+v", listAfter[0])
	}
	evMu.Lock()
	gotTC := turnCompletedCount
	evMu.Unlock()
	if gotTC != 1 {
		t.Fatalf("expected 1 turn_completed after settling idle, got %d", gotTC)
	}
}

func TestAgyBackgroundRunningNoIdleFlickerBeyondTwoSecondGapAndSilentSettlement(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	projDir := filepath.Join(tmp, "proj")
	baseTime := time.Now().Truncate(time.Second)

	var clockMu sync.Mutex
	curTime := baseTime
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curTime = curTime.Add(d)
		clockMu.Unlock()
	}

	st, err := store.Open(filepath.Join(tmp, "state.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := &config.Config{
		MachineID:    "m-agy-no-flicker",
		Mode:         config.ModeControl,
		EnabledCLIs:  []string{"agy"},
		AllowedRoots: []string{projDir},
	}

	const sid = "agy-bg-gap-1"
	adp := &agyBgFakeAdapter{
		records: []adapters.SessionRecord{
			{
				AgentType:               "agy",
				SessionID:               sid,
				ProjectPath:             projDir,
				Title:                   "Background Gap Session",
				Status:                  "idle",
				UpdatedAt:               baseTime.Unix() - 30,
				LatestUserSeq:           1,
				LatestAssistantSeq:      2,
				LatestAssistantMarkdown: "Prior turn",
			},
		},
	}

	var evMu sync.Mutex
	var updatedSummaries []protocol.SessionSummary
	var liveEvents []protocol.SessionLiveUpdateEvent
	emit := func(_ context.Context, action string, payload any) error {
		evMu.Lock()
		defer evMu.Unlock()
		if action == "session.updated" {
			if sum, ok := payload.(protocol.SessionSummary); ok {
				updatedSummaries = append(updatedSummaries, sum)
			}
		}
		return nil
	}

	drv := newQueueTestDriver("agy")
	var mgr *Manager
	rtMgr := runtime.NewManager(cfg, st, []runtime.Driver{drv}, runtime.ManagerCallbacks{
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			evMu.Lock()
			liveEvents = append(liveEvents, ev)
			evMu.Unlock()
		},
		OnSessionUpdated: func(evCtx context.Context, agentType, sessionID string) {
			if mgr != nil {
				mgr.NotifySessionStateChanged(evCtx, agentType, sessionID)
			}
		},
		OnTurnFinished: func(evCtx context.Context, agentType, sessionID string, turnErr error) {
			if mgr != nil {
				mgr.OnNativeTurnFinished(evCtx, agentType, sessionID, turnErr)
			}
		},
	})
	t.Cleanup(func() { rtMgr.Shutdown(context.Background()) })

	mgr = NewManager(cfg, st, nil, []adapters.AgentAdapter{adp}, emit)
	mgr.nowFunc = nowFn
	mgr.SetRuntime(rtMgr)
	t.Cleanup(func() { mgr.Stop() })

	mgr.InitBaseline(ctx)

	// 1. Start ACP turn at T=0.
	if rpcErr := rtMgr.SendPrompt(ctx, "agy", sid, projDir, runtime.PromptInput{Text: "run slow bg task"}, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("rtMgr.SendPrompt: %+v", rpcErr)
	}
	select {
	case <-drv.sendCh:
	case <-time.After(time.Second):
		t.Fatalf("expected prompt dispatched")
	}

	// 2. At T=+1s, agy writes intermediate output and sets DB status=RUNNING (UpdatedAt = T+1).
	advance(1 * time.Second)
	adp.SetRecord(sid, func(r *adapters.SessionRecord) {
		r.Status = "running"
		r.LatestUserSeq = 3
		r.LatestAssistantSeq = 4
		r.LatestAssistantMarkdown = "Started background command..."
		r.UpdatedAt = nowFn().Unix()
	})
	mgr.scanAll(ctx, false)

	// 3. Advance 15 seconds (> 2s!) without new DB writes, then ACP session/prompt returns
	//    while DB is still RUNNING. Must NOT flicker to idle/unread!
	advance(15 * time.Second)
	evMu.Lock()
	updatedSummaries = nil
	liveEvents = nil
	evMu.Unlock()

	drv.mu.Lock()
	cb := drv.cb
	drv.mu.Unlock()
	cb.OnTurnFinished(runtime.SessionKey{AgentType: "agy", SessionID: sid}, protocol.TurnOutcome{
		TurnID: "turn-bg-1",
		State:  "completed",
	})
	mgr.scanAll(ctx, false)

	evMu.Lock()
	for _, sum := range updatedSummaries {
		if sum.Status != "running" || sum.HasUnread {
			evMu.Unlock()
			t.Fatalf("unexpected idle/unread flicker while agy background task is still RUNNING (>2s after DB write): %+v", sum)
		}
	}
	sawBgRunningLive := false
	for _, ev := range liveEvents {
		if ev.Status == "idle" {
			evMu.Unlock()
			t.Fatalf("runtime emitted status=idle live_update while agy background task is still running: %+v", ev)
		}
		if ev.Status == "background_running" {
			sawBgRunningLive = true
		}
	}
	evMu.Unlock()
	if !sawBgRunningLive {
		t.Fatalf("expected session.live_update with status=background_running when ACP turn returns with active DB RUNNING")
	}
	liveDuringBg, liveErr := mgr.GetSessionLiveState(ctx, "agy", sid)
	if liveErr != nil || liveDuringBg == nil || liveDuringBg.Status != "background_running" {
		t.Fatalf("expected GetSessionLiveState status=background_running during silent background run, got live=%+v err=%+v", liveDuringBg, liveErr)
	}

	// 4. Silent background completion (no reactive wakeup delta): DB transitions RUNNING -> idle.
	//    FinishBackgroundWakeup must settle live projection from background_running -> idle,
	//    and watcher must expose Status=idle, HasUnread=true.
	advance(5 * time.Second)
	evMu.Lock()
	liveEvents = nil
	evMu.Unlock()
	adp.SetRecord(sid, func(r *adapters.SessionRecord) {
		r.Status = "idle"
		r.UpdatedAt = nowFn().Unix()
	})
	mgr.scanAll(ctx, false)

	evMu.Lock()
	sawIdleLive := false
	for _, ev := range liveEvents {
		if ev.Status == "idle" {
			sawIdleLive = true
		}
	}
	evMu.Unlock()
	if !sawIdleLive {
		t.Fatalf("expected silent background completion to emit status=idle live_update")
	}
	liveAfterBg, liveErr := mgr.GetSessionLiveState(ctx, "agy", sid)
	if liveErr != nil || liveAfterBg == nil || liveAfterBg.Status != "idle" {
		t.Fatalf("expected GetSessionLiveState status=idle after silent background completion, got live=%+v err=%+v", liveAfterBg, liveErr)
	}
	listFinal, err := mgr.ListSessions(ctx)
	if err != nil || len(listFinal) != 1 {
		t.Fatalf("ListSessions final: len=%d err=%v", len(listFinal), err)
	}
	if listFinal[0].Status != "idle" || !listFinal[0].HasUnread {
		t.Fatalf("expected Status=idle HasUnread=true after background settled, got %+v", listFinal[0])
	}

	// 5. Stale pre-turn RUNNING row (UpdatedAt < turnStartedAt - 2) must still be rejected as idle.
	staleUpdatedAt := time.Now().Unix() - 20
	adp.SetRecord(sid, func(r *adapters.SessionRecord) {
		r.Status = "running"
		r.UpdatedAt = staleUpdatedAt
	})
	if rpcErr := rtMgr.SendPrompt(ctx, "agy", sid, projDir, runtime.PromptInput{Text: "new turn over stale DB"}, runtime.ConfigPatch{}); rpcErr != nil {
		t.Fatalf("rtMgr.SendPrompt 2: %+v", rpcErr)
	}
	select {
	case <-drv.sendCh:
	case <-time.After(time.Second):
		t.Fatalf("expected second prompt dispatched")
	}
	advance(2 * time.Second)
	cb.OnTurnFinished(runtime.SessionKey{AgentType: "agy", SessionID: sid}, protocol.TurnOutcome{
		TurnID: "turn-stale-check",
		State:  "completed",
	})
	mgr.scanAll(ctx, false)
	listStale, err := mgr.ListSessions(ctx)
	if err != nil || len(listStale) != 1 {
		t.Fatalf("ListSessions stale check: len=%d err=%v", len(listStale), err)
	}
	if listStale[0].Status != "idle" {
		t.Fatalf("expected stale pre-turn RUNNING (UpdatedAt < turnStartedAt-2) to settle idle, got %+v", listStale[0])
	}
}
