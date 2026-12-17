package runtime

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime/broker"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func TestDeterministicInteractionID(t *testing.T) {
	idInt := DeterministicInteractionID("codex", "sess-1", json.RawMessage(`42`))
	idFloat := DeterministicInteractionID("codex", "sess-1", json.RawMessage(`42.0`))
	idStr := DeterministicInteractionID("codex", "sess-1", json.RawMessage(`"42"`))
	if !strings.HasPrefix(idInt, "int-") || len(idInt) != 20 {
		t.Fatalf("expected int-<16-hex>, got %q", idInt)
	}
	if idInt != idFloat {
		t.Fatalf("expected canonical JSON numeric equivalence, got %q vs %q", idInt, idFloat)
	}
	if idInt == idStr {
		t.Fatalf("expected number 42 and string \"42\" to hash distinctly, got %q", idInt)
	}

	// Agent type alias normalization ("kimi" == "kimi-code").
	idKimi := DeterministicInteractionID("kimi", "sess-1", json.RawMessage(`"rpc-9"`))
	idKimiCode := DeterministicInteractionID("kimi-code", "sess-1", json.RawMessage(`"rpc-9"`))
	if idKimi != idKimiCode {
		t.Fatalf("expected kimi alias normalization, got %q vs %q", idKimi, idKimiCode)
	}

	// Empty or null rawRPCID falls back to unique random IDs.
	emptyA := DeterministicInteractionID("agy", "sess-1", nil)
	emptyB := DeterministicInteractionID("agy", "sess-1", json.RawMessage(`null`))
	if !strings.HasPrefix(emptyA, "int-") || !strings.HasPrefix(emptyB, "int-") || emptyA == emptyB {
		t.Fatalf("expected distinct random fallback IDs, got %q and %q", emptyA, emptyB)
	}
}

func TestSessionLiveProjectionMonotonicRevisionAndSegmentation(t *testing.T) {
	drv := newFakeDriver("agy")
	var mu sync.Mutex
	var liveEvents []protocol.SessionLiveUpdateEvent
	var reqEvents []protocol.InteractionRequestedEvent
	var resEvents []protocol.InteractionResolvedEvent
	var resolvedListenerIDs []string

	mgr := NewManager(&config.Config{
		MachineID:   "m-proj",
		MachineName: "DevMac",
	}, nil, []Driver{drv}, ManagerCallbacks{
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			mu.Lock()
			liveEvents = append(liveEvents, ev)
			mu.Unlock()
		},
		OnInteractionRequested: func(_ context.Context, ev protocol.InteractionRequestedEvent) {
			mu.Lock()
			reqEvents = append(reqEvents, ev)
			mu.Unlock()
		},
		OnInteractionResolved: func(_ context.Context, ev protocol.InteractionResolvedEvent) {
			mu.Lock()
			resEvents = append(resEvents, ev)
			mu.Unlock()
		},
		LookupSessionSeqWatermark: func(_, _ string) (int64, int64) {
			return 4, 3
		},
	})
	defer mgr.Shutdown(context.Background())

	now := time.Unix(1_700_001_000, 0)
	mgr.nowFunc = func() time.Time { return now }
	mgr.streamThrottle = 500 * time.Millisecond

	mgr.AddInteractionResolvedListener(func(_ SessionKey, interactionID string) {
		mu.Lock()
		resolvedListenerIDs = append(resolvedListenerIDs, interactionID)
		mu.Unlock()
	})

	ctx := context.Background()
	key := SessionKey{AgentType: "agy", SessionID: "s-proj"}
	if rpcErr := mgr.SendPrompt(ctx, "agy", "s-proj", "/proj", PromptInput{Text: "plan"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt: %+v", rpcErr)
	}

	// Turn started binds turnID and locks turnBaseSeq=4.
	drv.cb.OnTurnStarted(key, "turn-1")

	// First delta emits immediately; second delta is throttled (dirty).
	drv.cb.OnContentDelta(key, "turn-1", "", "Part A1 ")
	drv.cb.OnContentDelta(key, "turn-1", "", "Part A2")

	// Segment boundary flushes dirty buffer and seals segment 1.
	drv.cb.OnSegmentBoundary(key, "turn-1", "", "tool_call")

	liveMid, rpcErr := mgr.GetSessionLiveState(ctx, "agy", "s-proj", "/proj", false)
	if rpcErr != nil {
		t.Fatalf("GetSessionLiveState: %+v", rpcErr)
	}
	if liveMid.TurnID != "turn-1" || liveMid.TurnBaseSeq != 4 {
		t.Fatalf("expected turn_id=turn-1 turn_base_seq=4, got %+v", liveMid)
	}
	if len(liveMid.LiveSegments) != 1 || liveMid.LiveSegments[0].Status != "sealed" || liveMid.LiveSegments[0].Markdown != "Part A1 Part A2" {
		t.Fatalf("expected 1 sealed segment with flushed text, got %+v", liveMid.LiveSegments)
	}

	// Next delta starts segment 2; second chunk is throttled (dirty).
	now = now.Add(time.Second)
	drv.cb.OnContentDelta(key, "turn-1", "", "Part B1 ")
	drv.cb.OnContentDelta(key, "turn-1", "", "Part B2")

	// Interaction requested must flush dirty buffer, seal segment 2, transition to waiting_input,
	// and emit both OnLiveUpdate(status=waiting_input) and OnInteractionRequested(live_revision).
	drv.cb.OnInteractionRequested(key, protocol.PendingInteraction{
		InteractionID: "int-seg-1",
		Kind:          "approval",
		Title:         "Run go test",
	})

	liveWait, _ := mgr.GetSessionLiveState(ctx, "agy", "s-proj", "/proj", false)
	if liveWait.Status != "waiting_input" {
		t.Fatalf("expected waiting_input, got %q", liveWait.Status)
	}
	if len(liveWait.LiveSegments) != 2 ||
		liveWait.LiveSegments[0].Status != "sealed" ||
		liveWait.LiveSegments[1].Status != "sealed" ||
		liveWait.LiveSegments[1].Markdown != "Part B1 Part B2" {
		t.Fatalf("expected 2 sealed segments on waiting_input, got %+v", liveWait.LiveSegments)
	}
	if liveWait.StreamingMarkdown != "Part A1 Part A2\n\nPart B1 Part B2" {
		t.Fatalf("expected legacy streaming_markdown joined by \\n\\n, got %q", liveWait.StreamingMarkdown)
	}

	// Verify waiting_input live_update and interaction_requested share the same bumped revision.
	mu.Lock()
	if len(reqEvents) != 1 || reqEvents[0].LiveRevision == 0 || reqEvents[0].Status != "waiting_input" {
		mu.Unlock()
		t.Fatalf("expected interaction_requested with live_revision and waiting_input status, got %+v", reqEvents)
	}
	reqRev := reqEvents[0].LiveRevision
	foundWaitLive := false
	for _, ev := range liveEvents {
		if ev.LiveRevision == reqRev && ev.Status == "waiting_input" && len(ev.LiveSegments) == 2 && ev.LiveSegments[1].Status == "sealed" {
			foundWaitLive = true
		}
	}
	mu.Unlock()
	if !foundWaitLive {
		t.Fatalf("expected waiting_input live_update carrying sealed segments at revision %d", reqRev)
	}

	// RespondInteraction resolves interaction, bumps revision, and notifies AddInteractionResolvedListener.
	if rpcErr := mgr.RespondInteraction(ctx, "agy", "s-proj", InteractionResponse{
		InteractionID: "int-seg-1",
		Decision:      "allow_once",
	}); rpcErr != nil {
		t.Fatalf("RespondInteraction: %+v", rpcErr)
	}

	// Finish turn -> idle + ResetStream + Outcome.
	drv.cb.OnTurnFinished(key, protocol.TurnOutcome{
		TurnID:     "turn-1",
		State:      "completed",
		StopReason: "end_turn",
	})

	liveDone, _ := mgr.GetSessionLiveState(ctx, "agy", "s-proj", "/proj", false)
	if liveDone.Status != "idle" || liveDone.TurnID != "" || len(liveDone.LiveSegments) != 0 {
		t.Fatalf("expected idle cleared projection after finish, got %+v", liveDone)
	}
	if liveDone.LastOutcome == nil || liveDone.LastOutcome.State != "completed" || liveDone.LastOutcome.StopReason != "end_turn" {
		t.Fatalf("expected completed LastOutcome, got %+v", liveDone.LastOutcome)
	}

	// Verify strictly monotonic live_revision across all emitted live_update events.
	mu.Lock()
	defer mu.Unlock()
	if len(liveEvents) < 5 {
		t.Fatalf("expected >=5 live update events, got %d", len(liveEvents))
	}
	var prevRev uint64
	for i, ev := range liveEvents {
		if ev.LiveRevision == 0 || ev.LiveRevision <= prevRev {
			t.Fatalf("event[%d] live_revision=%d not strictly > prev=%d (ev=%+v)", i, ev.LiveRevision, prevRev, ev)
		}
		prevRev = ev.LiveRevision
	}
	if len(resEvents) != 1 || resEvents[0].LiveRevision == 0 || resEvents[0].Status != "running" {
		t.Fatalf("expected InteractionResolvedEvent with live_revision and running status, got %+v", resEvents)
	}
	if len(resolvedListenerIDs) != 1 || resolvedListenerIDs[0] != "int-seg-1" {
		t.Fatalf("expected AddInteractionResolvedListener to fire for int-seg-1, got %+v", resolvedListenerIDs)
	}
	lastLive := liveEvents[len(liveEvents)-1]
	if !lastLive.ResetStream || lastLive.Status != "idle" || lastLive.Outcome == nil || lastLive.Outcome.State != "completed" {
		t.Fatalf("expected final live_update with ResetStream=true, idle status, and Outcome, got %+v", lastLive)
	}
}

func TestSessionLiveProjectionTruncationLatchUTF8Safe(t *testing.T) {
	drv := newFakeDriver("codex")
	mgr := NewManager(&config.Config{MachineID: "m-trunc"}, nil, []Driver{drv}, ManagerCallbacks{
		LookupSessionSeqWatermark: func(_, _ string) (int64, int64) { return 2, 2 },
	})
	defer mgr.Shutdown(context.Background())

	ctx := context.Background()
	key := SessionKey{AgentType: "codex", SessionID: "s-trunc"}
	if rpcErr := mgr.SendPrompt(ctx, "codex", "s-trunc", "/proj", PromptInput{Text: "big"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt: %+v", rpcErr)
	}

	// Before truncation, active turn owns live output and suppresses mid-turn assistant echoes.
	active, baseSeq, suppress := mgr.ActiveTurnOwnership("codex", "s-trunc")
	if !active || baseSeq != 2 || !suppress {
		t.Fatalf("expected healthy active turn ownership (true, 2, true), got (%v, %d, %v)", active, baseSeq, suppress)
	}

	// Fill to maxStreamingBytes - 2 bytes, then push a 3-byte CJK rune ("中") + ASCII tail.
	prefix := strings.Repeat("a", maxStreamingBytes-2)
	drv.cb.OnContentDelta(key, "t1", "item-1", prefix)
	drv.cb.OnContentDelta(key, "t1", "item-1", "中文TAIL")

	// Subsequent small delta MUST be dropped once truncated latch is set (never spliced).
	drv.cb.OnContentDelta(key, "t1", "item-1", "SHOULD_NOT_APPEAR")
	drv.cb.OnContentDelta(key, "t1", "item-2", "SHOULD_NOT_START_NEW_SEG")

	live, rpcErr := mgr.GetSessionLiveState(ctx, "codex", "s-trunc", "/proj", false)
	if rpcErr != nil {
		t.Fatalf("GetSessionLiveState: %+v", rpcErr)
	}
	if !live.StreamTruncated {
		t.Fatalf("expected stream_truncated=true")
	}
	if len(live.LiveSegments) != 1 || !live.LiveSegments[0].Truncated {
		t.Fatalf("expected single truncated segment, got %d segments", len(live.LiveSegments))
	}
	gotMD := live.LiveSegments[0].Markdown
	if len(gotMD) != maxStreamingBytes-2 {
		t.Fatalf("expected UTF-8 safe truncation at %d bytes (cannot fit 3-byte rune in 2 bytes), got %d", maxStreamingBytes-2, len(gotMD))
	}
	if !utf8.ValidString(gotMD) {
		t.Fatalf("truncated markdown is not valid UTF-8")
	}
	if strings.Contains(gotMD, "SHOULD_NOT_APPEAR") || strings.Contains(gotMD, "TAIL") {
		t.Fatalf("unexpected trailing delta spliced after truncation latch")
	}

	// Once truncated, server-side suppression must release immediately so disk transcript can take over.
	active, _, suppress = mgr.ActiveTurnOwnership("codex", "s-trunc")
	if !active || suppress {
		t.Fatalf("expected truncated turn to release mid-turn suppression (active=true, suppress=false), got (%v, %v)", active, suppress)
	}
}

func TestSessionLiveProjectionDegradedAndUnpersistedPartialSegments(t *testing.T) {
	drv := newFakeDriver("kimi-code")
	var diskAssistantSeq atomic.Int64
	diskAssistantSeq.Store(5)
	var scanCalls atomic.Int32

	mgr := NewManager(&config.Config{MachineID: "m-deg"}, nil, []Driver{drv}, ManagerCallbacks{
		LookupSessionSeqWatermark: func(_, _ string) (int64, int64) {
			return diskAssistantSeq.Load(), 5
		},
		ScanSessionNow: func(_ context.Context, _, _ string) {
			scanCalls.Add(1)
		},
	})
	defer mgr.Shutdown(context.Background())

	ctx := context.Background()
	key := SessionKey{AgentType: "kimi-code", SessionID: "s-deg"}
	if rpcErr := mgr.SendPrompt(ctx, "kimi-code", "s-deg", "/proj", PromptInput{Text: "go"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt: %+v", rpcErr)
	}
	drv.cb.OnContentDelta(key, "t1", "", "Partial answer before crash")

	// Degraded replay releases mid-turn suppression immediately and triggers a targeted rescan.
	drv.cb.OnReplayDegraded(key, 3, "ring buffer overflow")
	if scanCalls.Load() != 1 {
		t.Fatalf("expected ScanSessionNow called once on replay degradation, got %d", scanCalls.Load())
	}
	active, _, suppress := mgr.ActiveTurnOwnership("kimi-code", "s-deg")
	if !active || suppress {
		t.Fatalf("expected degraded turn to stop suppressing mid-turn echoes, got active=%v suppress=%v", active, suppress)
	}
	liveDeg, _ := mgr.GetSessionLiveState(ctx, "kimi-code", "s-deg", "/proj", false)
	if !liveDeg.StreamDegraded || liveDeg.StreamDegradedReason != "ring buffer overflow" {
		t.Fatalf("expected degraded state in live snapshot, got %+v", liveDeg)
	}

	// Turn fails with no disk progress (diskAssistantSeq stays 5 == turnBaseSeq) -> keep unpersisted_partial_segments.
	drv.cb.OnTurnFinished(key, protocol.TurnOutcome{
		TurnID: "t1",
		State:  "error",
		Error:  "upstream timeout",
	})
	if scanCalls.Load() != 2 {
		t.Fatalf("expected ScanSessionNow called twice (degrade + turn finish), got %d", scanCalls.Load())
	}
	liveErr, _ := mgr.GetSessionLiveState(ctx, "kimi-code", "s-deg", "/proj", false)
	if liveErr.Status != "error" || len(liveErr.UnpersistedPartialSegments) != 1 ||
		liveErr.UnpersistedPartialSegments[0].Markdown != "Partial answer before crash" {
		t.Fatalf("expected unpersisted partial segments preserved on error with no disk flush, got %+v", liveErr)
	}

	// Dismissing error clears unpersisted_partial_segments.
	if _, cleared := mgr.ClearSessionError(ctx, "kimi-code", "s-deg"); !cleared {
		t.Fatalf("expected ClearSessionError to clear error and partial segments")
	}
	liveCleared, _ := mgr.GetSessionLiveState(ctx, "kimi-code", "s-deg", "/proj", false)
	if len(liveCleared.UnpersistedPartialSegments) != 0 || liveCleared.Status != "idle" {
		t.Fatalf("expected partial segments cleared after dismiss, got %+v", liveCleared)
	}

	// Second turn: error happens AFTER disk already persisted seq=6 (> turnBaseSeq=5) -> no unpersisted_partial_segments.
	if rpcErr := mgr.SendPrompt(ctx, "kimi-code", "s-deg", "/proj", PromptInput{Text: "go2"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("second SendPrompt: %+v", rpcErr)
	}
	drv.cb.OnContentDelta(key, "t2", "", "Flushed answer")
	diskAssistantSeq.Store(6)
	drv.cb.OnTurnFinished(key, protocol.TurnOutcome{
		TurnID: "t2",
		State:  "error",
		Error:  "post-flush error",
	})
	liveAfterFlush, _ := mgr.GetSessionLiveState(ctx, "kimi-code", "s-deg", "/proj", false)
	if len(liveAfterFlush.UnpersistedPartialSegments) != 0 {
		t.Fatalf("expected no unpersisted partial segments when disk seq advanced past turnBaseSeq, got %+v", liveAfterFlush.UnpersistedPartialSegments)
	}
}

func TestSessionLiveProjectionCancelWatchdog(t *testing.T) {
	drv := newFakeDriver("agy")
	var mu sync.Mutex
	var liveEvents []protocol.SessionLiveUpdateEvent
	turnFinishedCh := make(chan error, 2)

	mgr := NewManager(&config.Config{MachineID: "m-cancel"}, nil, []Driver{drv}, ManagerCallbacks{
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			mu.Lock()
			liveEvents = append(liveEvents, ev)
			mu.Unlock()
		},
		OnTurnFinished: func(_ context.Context, _, _ string, err error) {
			turnFinishedCh <- err
		},
	})
	mgr.cancelGraceTimeout = 40 * time.Millisecond
	defer mgr.Shutdown(context.Background())

	ctx := context.Background()
	key := SessionKey{AgentType: "agy", SessionID: "s-stuck"}
	if rpcErr := mgr.SendPrompt(ctx, "agy", "s-stuck", "/proj", PromptInput{Text: "hang"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt: %+v", rpcErr)
	}
	drv.cb.OnContentDelta(key, "t-hang", "", "Working...")

	// CancelTurn emits ResetStream immediately, and the unresponsive CLI never calls OnTurnFinished.
	if rpcErr := mgr.CancelTurn(ctx, "agy", "s-stuck"); rpcErr != nil {
		t.Fatalf("CancelTurn: %+v", rpcErr)
	}

	// Watchdog must recover the session within cancelGraceTimeout.
	select {
	case err := <-turnFinishedCh:
		if err != nil {
			t.Fatalf("expected nil turn error on cancel_timeout, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for cancel watchdog to fire synthetic handleTurnFinished")
	}

	live, _ := mgr.GetSessionLiveState(ctx, "agy", "s-stuck", "/proj", false)
	if live.Status != "idle" || live.LastOutcome == nil || live.LastOutcome.State != "cancelled" || live.LastOutcome.StopReason != "cancel_timeout" {
		t.Fatalf("expected idle + cancel_timeout outcome, got %+v", live)
	}

	// Session must NOT be wedged in ERR_SESSION_BUSY; next SendPrompt must succeed.
	if rpcErr := mgr.SendPrompt(ctx, "agy", "s-stuck", "/proj", PromptInput{Text: "recover"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("expected SendPrompt after cancel watchdog recovery to succeed, got %+v", rpcErr)
	}

	mu.Lock()
	defer mu.Unlock()
	sawCancelReset := false
	for _, ev := range liveEvents {
		if ev.ResetStream && ev.Status == "cancelling" {
			sawCancelReset = true
			break
		}
	}
	if !sawCancelReset {
		t.Fatalf("expected CancelTurn to emit OnLiveUpdate(ResetStream: true, Status: cancelling)")
	}
}

func TestHandleTurnFinishedCancelWatchdogAndDriverRaceNoDuplicateOrClobber(t *testing.T) {
	drv := newFakeDriver("agy")
	var mu sync.Mutex
	var liveEvents []protocol.SessionLiveUpdateEvent
	var turnFinishedCount atomic.Int32
	var listenerCount atomic.Int32
	turnFinishedCh := make(chan struct{}, 4)

	var scanCallNum atomic.Int32
	scan1Entered := make(chan struct{})
	releaseScan1 := make(chan struct{})
	scan2Entered := make(chan struct{})
	releaseScan2 := make(chan struct{})

	mgr := NewManager(&config.Config{MachineID: "m-race"}, nil, []Driver{drv}, ManagerCallbacks{
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			mu.Lock()
			liveEvents = append(liveEvents, ev)
			mu.Unlock()
		},
		OnTurnFinished: func(_ context.Context, _, _ string, _ error) {
			turnFinishedCount.Add(1)
			turnFinishedCh <- struct{}{}
		},
		ScanSessionNow: func(_ context.Context, _, _ string) {
			switch scanCallNum.Add(1) {
			case 1:
				close(scan1Entered)
				<-releaseScan1
			case 2:
				close(scan2Entered)
				<-releaseScan2
			}
		},
	})
	mgr.cancelGraceTimeout = 25 * time.Millisecond
	defer mgr.Shutdown(context.Background())

	mgr.AddTurnFinishedListener(func(_ SessionKey, _ error) {
		listenerCount.Add(1)
	})

	ctx := context.Background()
	key := SessionKey{AgentType: "agy", SessionID: "s-race"}
	if rpcErr := mgr.SendPrompt(ctx, "agy", "s-race", "/proj", PromptInput{Text: "turn 1"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt turn 1: %+v", rpcErr)
	}
	drv.cb.OnTurnStarted(key, "turn-1")
	drv.cb.OnContentDelta(key, "turn-1", "", "Turn 1 partial")

	if rpcErr := mgr.CancelTurn(ctx, "agy", "s-race"); rpcErr != nil {
		t.Fatalf("CancelTurn: %+v", rpcErr)
	}

	// Wait for watchdog to enter ScanSessionNow.
	select {
	case <-scan1Entered:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for watchdog to enter ScanSessionNow")
	}

	// Concurrently invoke driver OnTurnFinished while cancelling & watchdog is in ScanSessionNow.
	driverDone := make(chan struct{})
	go func() {
		defer close(driverDone)
		drv.cb.OnTurnFinished(key, protocol.TurnOutcome{
			TurnID:     "turn-1",
			State:      "cancelled",
			StopReason: "cancelled",
		})
	}()

	select {
	case <-scan2Entered:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for driver OnTurnFinished to enter ScanSessionNow")
	}

	// Let watchdog finish first -> transitions session to idle and emits OnTurnFinished once.
	close(releaseScan1)
	select {
	case <-turnFinishedCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for watchdog OnTurnFinished")
	}

	// Start Turn 2 immediately while the concurrent driver OnTurnFinished is still paused in ScanSessionNow.
	if rpcErr := mgr.SendPrompt(ctx, "agy", "s-race", "/proj", PromptInput{Text: "turn 2"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt turn 2: %+v", rpcErr)
	}
	drv.cb.OnTurnStarted(key, "turn-2")
	drv.cb.OnContentDelta(key, "turn-2", "", "Turn 2 active output")

	// Resume concurrent driver OnTurnFinished: it MUST NOT emit a duplicate OnTurnFinished or clobber Turn 2.
	close(releaseScan2)
	select {
	case <-driverDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for concurrent driver OnTurnFinished to return")
	}

	if got := turnFinishedCount.Load(); got != 1 {
		t.Fatalf("expected exactly 1 OnTurnFinished callback, got %d", got)
	}
	if got := listenerCount.Load(); got != 1 {
		t.Fatalf("expected exactly 1 turnFinishedListener call, got %d", got)
	}

	live, rpcErr := mgr.GetSessionLiveState(ctx, "agy", "s-race", "/proj", false)
	if rpcErr != nil {
		t.Fatalf("GetSessionLiveState: %+v", rpcErr)
	}
	if live.Status != "running" || live.TurnID != "turn-2" || len(live.LiveSegments) != 1 || live.LiveSegments[0].Markdown != "Turn 2 active output" {
		t.Fatalf("expected Turn 2 to remain intact after concurrent cancel finish, got %+v", live)
	}

	// Finish Turn 2 cleanly and verify monotonic live_revision across all emitted live updates.
	drv.cb.OnTurnFinished(key, protocol.TurnOutcome{TurnID: "turn-2", State: "completed"})
	if got := turnFinishedCount.Load(); got != 2 {
		t.Fatalf("expected 2 total OnTurnFinished callbacks after Turn 2 completes, got %d", got)
	}

	mu.Lock()
	defer mu.Unlock()
	var prevRev uint64
	for i, ev := range liveEvents {
		if ev.LiveRevision == 0 || ev.LiveRevision <= prevRev {
			t.Fatalf("liveEvents[%d] live_revision=%d not strictly > prev=%d", i, ev.LiveRevision, prevRev)
		}
		prevRev = ev.LiveRevision
	}
}

func TestHandleTurnFinishedIgnoresStaleTurnIDAndClearPartialEmitsLiveUpdate(t *testing.T) {
	drv := newFakeDriver("agy")
	var mu sync.Mutex
	var liveEvents []protocol.SessionLiveUpdateEvent
	var turnFinishedCount atomic.Int32
	turnFinishedCh := make(chan struct{}, 4)

	mgr := NewManager(&config.Config{MachineID: "m-stale"}, nil, []Driver{drv}, ManagerCallbacks{
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			mu.Lock()
			liveEvents = append(liveEvents, ev)
			mu.Unlock()
		},
		OnTurnFinished: func(_ context.Context, _, _ string, _ error) {
			turnFinishedCount.Add(1)
			turnFinishedCh <- struct{}{}
		},
		LookupSessionSeqWatermark: func(_, _ string) (int64, int64) {
			return 2, 2
		},
	})
	mgr.cancelGraceTimeout = 25 * time.Millisecond
	defer mgr.Shutdown(context.Background())

	ctx := context.Background()
	key := SessionKey{AgentType: "agy", SessionID: "s-stale"}
	if rpcErr := mgr.SendPrompt(ctx, "agy", "s-stale", "/proj", PromptInput{Text: "turn 1"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt turn 1: %+v", rpcErr)
	}
	drv.cb.OnTurnStarted(key, "turn-1")

	// Cancel Turn 1 and wait for watchdog to reset session to idle.
	if rpcErr := mgr.CancelTurn(ctx, "agy", "s-stale"); rpcErr != nil {
		t.Fatalf("CancelTurn: %+v", rpcErr)
	}
	select {
	case <-turnFinishedCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for watchdog finish")
	}

	// Start Turn 2.
	if rpcErr := mgr.SendPrompt(ctx, "agy", "s-stale", "/proj", PromptInput{Text: "turn 2"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt turn 2: %+v", rpcErr)
	}
	drv.cb.OnTurnStarted(key, "turn-2")
	drv.cb.OnContentDelta(key, "turn-2", "", "Turn 2 streaming")

	// Late driver OnTurnFinished carrying Turn 1's TurnID must be ignored and must NOT terminate Turn 2.
	drv.cb.OnTurnFinished(key, protocol.TurnOutcome{
		TurnID:     "turn-1",
		State:      "cancelled",
		StopReason: "cancelled",
	})
	if got := turnFinishedCount.Load(); got != 1 {
		t.Fatalf("expected stale turn-1 finish to be ignored (count=1), got %d", got)
	}
	liveMid, _ := mgr.GetSessionLiveState(ctx, "agy", "s-stale", "/proj", false)
	if liveMid.Status != "running" || liveMid.TurnID != "turn-2" || len(liveMid.LiveSegments) != 1 {
		t.Fatalf("expected Turn 2 still running after stale turn-1 finish, got %+v", liveMid)
	}

	// Finish Turn 2 as truncated (status becomes idle, hadErrActivity == false, unpersistedPartialSegments non-empty).
	drv.cb.OnTurnFinished(key, protocol.TurnOutcome{
		TurnID: "turn-2",
		State:  "truncated",
	})
	liveTrunc, _ := mgr.GetSessionLiveState(ctx, "agy", "s-stale", "/proj", false)
	if liveTrunc.Status != "idle" || len(liveTrunc.UnpersistedPartialSegments) != 1 {
		t.Fatalf("expected idle status with 1 unpersisted partial segment, got %+v", liveTrunc)
	}

	// ClearSessionError must emit OnLiveUpdate even when hadErrActivity is false.
	mu.Lock()
	beforeClear := len(liveEvents)
	mu.Unlock()

	if _, cleared := mgr.ClearSessionError(ctx, "agy", "s-stale"); !cleared {
		t.Fatalf("expected ClearSessionError to clear unpersisted partial segments")
	}
	mu.Lock()
	afterClear := len(liveEvents)
	var lastEv protocol.SessionLiveUpdateEvent
	if afterClear > 0 {
		lastEv = liveEvents[afterClear-1]
	}
	mu.Unlock()
	if afterClear != beforeClear+1 {
		t.Fatalf("expected ClearSessionError to emit OnLiveUpdate when clearing partial segments, before=%d after=%d", beforeClear, afterClear)
	}
	if len(lastEv.UnpersistedPartialSegments) != 0 {
		t.Fatalf("expected cleared unpersisted partial segments in live update, got %+v", lastEv.UnpersistedPartialSegments)
	}
}

type syncSendDriver struct {
	*fakeDriver
	onSend func(ctx context.Context, sessionID string, input PromptInput) error
}

func (d *syncSendDriver) SendPrompt(ctx context.Context, sessionID string, input PromptInput, patch *ConfigPatch, policy config.CLIPolicy) error {
	if err := d.fakeDriver.SendPrompt(ctx, sessionID, input, patch, policy); err != nil {
		return err
	}
	if d.onSend != nil {
		return d.onSend(ctx, sessionID, input)
	}
	return nil
}

func TestSendPromptSkipsStaleStartEventWhenDriverEmitsSynchronously(t *testing.T) {
	t.Run("streaming_during_send_prompt", func(t *testing.T) {
		base := newFakeDriver("agy")
		key := SessionKey{AgentType: "agy", SessionID: "s-sync-stream"}
		drv := &syncSendDriver{
			fakeDriver: base,
			onSend: func(_ context.Context, _ string, _ PromptInput) error {
				base.cb.OnTurnStarted(key, "turn-sync-1")
				base.cb.OnContentDelta(key, "turn-sync-1", "seg-1", "Already streamed")
				return nil
			},
		}

		var mu sync.Mutex
		var liveEvents []protocol.SessionLiveUpdateEvent
		mgr := NewManager(&config.Config{MachineID: "m-sync"}, nil, []Driver{drv}, ManagerCallbacks{
			OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
				mu.Lock()
				liveEvents = append(liveEvents, ev)
				mu.Unlock()
			},
		})
		defer mgr.Shutdown(context.Background())

		ctx := context.Background()
		if rpcErr := mgr.SendPrompt(ctx, "agy", "s-sync-stream", "/proj", PromptInput{Text: "hello"}, ConfigPatch{}); rpcErr != nil {
			t.Fatalf("SendPrompt: %+v", rpcErr)
		}

		mu.Lock()
		evs := append([]protocol.SessionLiveUpdateEvent(nil), liveEvents...)
		mu.Unlock()

		if len(evs) < 2 {
			t.Fatalf("expected at least 2 live events (turn started + delta), got %d: %+v", len(evs), evs)
		}
		var prevRev uint64
		for i, ev := range evs {
			if ev.LiveRevision == 0 || ev.LiveRevision <= prevRev {
				t.Fatalf("liveEvents[%d] live_revision=%d not strictly > prev=%d (events=%+v)", i, ev.LiveRevision, prevRev, evs)
			}
			prevRev = ev.LiveRevision
			if ev.ResetStream {
				t.Fatalf("unexpected stale ResetStream=true event at index %d: %+v", i, ev)
			}
		}
		last := evs[len(evs)-1]
		if last.Status != "running" || len(last.LiveSegments) != 1 || last.LiveSegments[0].Markdown != "Already streamed" {
			t.Fatalf("expected last live event to preserve streamed content without Thinking clobber, got %+v", last)
		}
	})

	t.Run("turn_finished_during_send_prompt", func(t *testing.T) {
		base := newFakeDriver("agy")
		key := SessionKey{AgentType: "agy", SessionID: "s-sync-done"}
		drv := &syncSendDriver{
			fakeDriver: base,
			onSend: func(_ context.Context, _ string, _ PromptInput) error {
				base.cb.OnTurnStarted(key, "turn-sync-done")
				base.cb.OnContentDelta(key, "turn-sync-done", "seg-1", "Fast slash reply")
				base.cb.OnTurnFinished(key, protocol.TurnOutcome{TurnID: "turn-sync-done", State: "completed"})
				return nil
			},
		}

		var mu sync.Mutex
		var liveEvents []protocol.SessionLiveUpdateEvent
		mgr := NewManager(&config.Config{MachineID: "m-sync-done"}, nil, []Driver{drv}, ManagerCallbacks{
			OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
				mu.Lock()
				liveEvents = append(liveEvents, ev)
				mu.Unlock()
			},
		})
		defer mgr.Shutdown(context.Background())

		ctx := context.Background()
		if rpcErr := mgr.SendPrompt(ctx, "agy", "s-sync-done", "/proj", PromptInput{Text: "/status"}, ConfigPatch{}); rpcErr != nil {
			t.Fatalf("SendPrompt: %+v", rpcErr)
		}

		mu.Lock()
		evs := append([]protocol.SessionLiveUpdateEvent(nil), liveEvents...)
		mu.Unlock()

		if len(evs) < 3 {
			t.Fatalf("expected at least 3 live events (start, delta, finish), got %d: %+v", len(evs), evs)
		}
		var prevRev uint64
		for i, ev := range evs {
			if ev.LiveRevision == 0 || ev.LiveRevision <= prevRev {
				t.Fatalf("liveEvents[%d] live_revision=%d not strictly > prev=%d (events=%+v)", i, ev.LiveRevision, prevRev, evs)
			}
			prevRev = ev.LiveRevision
		}
		last := evs[len(evs)-1]
		if last.Status != "idle" || last.Outcome == nil || last.Outcome.State != "completed" {
			t.Fatalf("expected final event to be idle/completed without stale startEv clobber, got %+v", last)
		}
		if last.Activity != nil && last.Activity.Phase == "thinking" {
			t.Fatalf("expected final event not to clobber activity back to thinking, got %+v", last.Activity)
		}

		live, rpcErr := mgr.GetSessionLiveState(ctx, "agy", "s-sync-done", "/proj", false)
		if rpcErr != nil {
			t.Fatalf("GetSessionLiveState: %+v", rpcErr)
		}
		if live.Status != "idle" {
			t.Fatalf("expected session to remain idle, got %+v", live)
		}
	})
}

func TestHandleTurnFinishedIgnoresLateCallbackInTerminalErrorState(t *testing.T) {
	drv := newFakeDriver("agy")
	var mu sync.Mutex
	var liveEvents []protocol.SessionLiveUpdateEvent
	var turnFinishedCount atomic.Int32

	mgr := NewManager(&config.Config{MachineID: "m-err-guard"}, nil, []Driver{drv}, ManagerCallbacks{
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			mu.Lock()
			liveEvents = append(liveEvents, ev)
			mu.Unlock()
		},
		OnTurnFinished: func(_ context.Context, _, _ string, _ error) {
			turnFinishedCount.Add(1)
		},
		LookupSessionSeqWatermark: func(_, _ string) (int64, int64) {
			return 2, 2
		},
	})
	defer mgr.Shutdown(context.Background())

	ctx := context.Background()
	key := SessionKey{AgentType: "agy", SessionID: "s-err-guard"}
	if rpcErr := mgr.SendPrompt(ctx, "agy", "s-err-guard", "/proj", PromptInput{Text: "do work"}, ConfigPatch{}); rpcErr != nil {
		t.Fatalf("SendPrompt: %+v", rpcErr)
	}
	drv.cb.OnTurnStarted(key, "turn-err")
	drv.cb.OnContentDelta(key, "turn-err", "seg-1", "Partial before boom")
	drv.cb.OnTurnFinished(key, protocol.TurnOutcome{
		TurnID: "turn-err",
		State:  "error",
		Error:  "upstream timeout",
	})

	if got := turnFinishedCount.Load(); got != 1 {
		t.Fatalf("expected 1 OnTurnFinished callback after error, got %d", got)
	}
	liveBefore, rpcErr := mgr.GetSessionLiveState(ctx, "agy", "s-err-guard", "/proj", false)
	if rpcErr != nil {
		t.Fatalf("GetSessionLiveState before late callback: %+v", rpcErr)
	}
	if liveBefore.Status != "error" || liveBefore.LastError != "upstream timeout" || liveBefore.LastOutcome == nil || liveBefore.LastOutcome.State != "error" {
		t.Fatalf("expected terminal error state, got %+v", liveBefore)
	}
	if len(liveBefore.UnpersistedPartialSegments) != 1 || liveBefore.UnpersistedPartialSegments[0].Markdown != "Partial before boom" {
		t.Fatalf("expected unpersisted partial segment retained on error, got %+v", liveBefore.UnpersistedPartialSegments)
	}

	mu.Lock()
	eventsBefore := len(liveEvents)
	mu.Unlock()

	// Late/duplicate OnTurnFinished callbacks while in terminal error state must be ignored.
	drv.cb.OnTurnFinished(key, protocol.TurnOutcome{TurnID: "turn-err", State: "completed"})
	drv.cb.OnTurnFinished(key, protocol.TurnOutcome{State: "completed"})

	if got := turnFinishedCount.Load(); got != 1 {
		t.Fatalf("expected late OnTurnFinished callbacks to be ignored (count=1), got %d", got)
	}
	mu.Lock()
	eventsAfter := len(liveEvents)
	mu.Unlock()
	if eventsAfter != eventsBefore {
		t.Fatalf("expected no additional OnLiveUpdate events for ignored late finishes, before=%d after=%d", eventsBefore, eventsAfter)
	}

	liveAfter, rpcErr := mgr.GetSessionLiveState(ctx, "agy", "s-err-guard", "/proj", false)
	if rpcErr != nil {
		t.Fatalf("GetSessionLiveState after late callback: %+v", rpcErr)
	}
	if liveAfter.Status != "error" || liveAfter.LastError != "upstream timeout" || liveAfter.LastOutcome == nil || liveAfter.LastOutcome.State != "error" {
		t.Fatalf("expected terminal error state preserved after late OnTurnFinished, got %+v", liveAfter)
	}
	if len(liveAfter.UnpersistedPartialSegments) != 1 || liveAfter.UnpersistedPartialSegments[0].Markdown != "Partial before boom" {
		t.Fatalf("expected unpersisted partial segment preserved after late OnTurnFinished, got %+v", liveAfter.UnpersistedPartialSegments)
	}
}

func TestDetectReplayDegradationEmptyBufferAfterAckEviction(t *testing.T) {
	cursor := procReplayCursor{
		afterSeq:         10,
		baselineDropped:  0,
		activeSessionIDs: []string{"s1"},
	}

	// Clean Detach: BufferEndSeq == cursor.afterSeq, no frames lost -> zero false positives.
	if gap, reason := detectReplayDegradation(cursor, &broker.ReplayResult{
		Frames:         nil,
		BufferStartSeq: 0,
		BufferEndSeq:   10,
		DroppedFrames:  0,
	}); gap != 0 || reason != "" {
		t.Fatalf("clean detach should not report degradation, got gap=%d reason=%q", gap, reason)
	}

	// Crash after Ack(11) evicted all frames from empty ring+critical while snapshot stayed at 10.
	gap, reason := detectReplayDegradation(cursor, &broker.ReplayResult{
		Frames:         nil,
		BufferStartSeq: 0,
		BufferEndSeq:   11,
		DroppedFrames:  0,
	})
	if gap != 1 || !strings.Contains(reason, "1 missing frames") {
		t.Fatalf("expected gap=1 on empty-buffer Ack eviction past cursor.afterSeq, got gap=%d reason=%q", gap, reason)
	}

	// Multiple frames (11..14) evicted past snapshot cursor 10.
	gap, reason = detectReplayDegradation(cursor, &broker.ReplayResult{
		Frames:         nil,
		BufferStartSeq: 0,
		BufferEndSeq:   14,
		DroppedFrames:  0,
	})
	if gap != 4 || !strings.Contains(reason, "4 missing frames") {
		t.Fatalf("expected gap=4 on empty-buffer Ack eviction, got gap=%d reason=%q", gap, reason)
	}
}

func TestSyncActiveTurnSnapshotNoLastSeqFallbackAndExactProjectionCursor(t *testing.T) {
	env := startBrokerTestEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	bc, _, err := broker.Dial(ctx, env.sockPath, broker.ClientHandlers{})
	if err != nil {
		t.Fatalf("broker.Dial: %v", err)
	}
	defer bc.Close()

	t.Run("acp_no_lastseq_fallback_when_zero", func(t *testing.T) {
		drv := NewACPDriver(ACPDriverOptions{AgentType: "agy"})
		conn := newBrokerJSONRPCConn(context.Background(), bc, "proc-1", "", 0, rpcHandlers{})
		conn.noteSeq(5) // simulates frame 5 in-flight, ackedSeq still 0

		drv.mu.Lock()
		drv.sessions["s1"] = &acpSessionMeta{
			sessionID:  "s1",
			conn:       conn,
			activeTurn: true,
			turnID:     "t1",
		}
		drv.mu.Unlock()

		drv.SyncActiveTurnSnapshot("s1", &ActiveTurnSnapshot{
			LiveRevision:       1,
			TurnID:             "t1",
			LastAckedBrokerSeq: 0,
		})

		drv.mu.Lock()
		got := drv.sessions["s1"].activeTurnSnapshot
		drv.mu.Unlock()
		if got == nil {
			t.Fatalf("expected activeTurnSnapshot to be stored")
		}
		if got.LastAckedBrokerSeq != 0 {
			t.Fatalf("expected LastAckedBrokerSeq=0 (no LastSeq fallback), got %d", got.LastAckedBrokerSeq)
		}

		// Equal LiveRevision with lower LastAckedBrokerSeq must not regress cursor.
		drv.SyncActiveTurnSnapshot("s1", &ActiveTurnSnapshot{
			LiveRevision:       1,
			TurnID:             "t1",
			LastAckedBrokerSeq: 5,
		})
		drv.SyncActiveTurnSnapshot("s1", &ActiveTurnSnapshot{
			LiveRevision:       1,
			TurnID:             "t1",
			LastAckedBrokerSeq: 3,
		})
		drv.mu.Lock()
		got = drv.sessions["s1"].activeTurnSnapshot
		drv.mu.Unlock()
		if got.LastAckedBrokerSeq != 5 {
			t.Fatalf("expected LastAckedBrokerSeq to stay 5 on equal-rev stale write, got %d", got.LastAckedBrokerSeq)
		}
	})

	t.Run("codex_no_lastseq_fallback_when_zero", func(t *testing.T) {
		drv := NewCodexDriver(CodexDriverOptions{})
		conn := newBrokerJSONRPCConn(context.Background(), bc, "proc-c1", "", 0, rpcHandlers{})
		conn.noteSeq(9)

		drv.mu.Lock()
		drv.conn = conn
		drv.threads["th-1"] = &codexThreadMeta{
			threadID:     "th-1",
			turnActive:   true,
			activeTurnID: "turn-1",
		}
		drv.mu.Unlock()

		drv.SyncActiveTurnSnapshot("th-1", &ActiveTurnSnapshot{
			LiveRevision:       2,
			TurnID:             "turn-1",
			LastAckedBrokerSeq: 0,
		})

		drv.mu.Lock()
		got := drv.threads["th-1"].activeTurnSnapshot
		drv.mu.Unlock()
		if got == nil {
			t.Fatalf("expected activeTurnSnapshot to be stored")
		}
		if got.LastAckedBrokerSeq != 0 {
			t.Fatalf("expected LastAckedBrokerSeq=0 (no LastSeq fallback), got %d", got.LastAckedBrokerSeq)
		}
	})

	t.Run("manager_binds_exact_dispatch_seq_and_off_read_loop_preserves_it", func(t *testing.T) {
		drv := NewCodexDriver(CodexDriverOptions{})
		mgr := NewManager(&config.Config{MachineID: "m-cursor"}, nil, []Driver{drv}, ManagerCallbacks{})
		defer mgr.Shutdown(context.Background())

		conn := newBrokerJSONRPCConn(context.Background(), bc, "proc-c2", "", 0, rpcHandlers{
			OnNotification: drv.handleNotification,
		})
		drv.mu.Lock()
		drv.conn = conn
		drv.threads["th-2"] = &codexThreadMeta{
			threadID:     "th-2",
			turnActive:   true,
			activeTurnID: "turn-2",
		}
		drv.mu.Unlock()

		key := SessionKey{AgentType: "codex", SessionID: "th-2"}
		mgr.mu.Lock()
		mgr.sessions[key] = &managedSession{
			key:     key,
			status:  "running",
			pending: make(map[string]protocol.PendingInteraction),
		}
		mgr.mu.Unlock()

		// Simulate frame 12 already seen on conn.lastSeq (in-flight), before any delta is projected.
		conn.noteSeq(12)

		// Off-read-loop handleTurnStarted must record LastAckedBrokerSeq=0, NOT 12.
		mgr.handleTurnStarted(key, "turn-2")
		drv.mu.Lock()
		snap := drv.threads["th-2"].activeTurnSnapshot
		drv.mu.Unlock()
		if snap == nil || snap.LastAckedBrokerSeq != 0 {
			t.Fatalf("handleTurnStarted should record LastAckedBrokerSeq=0, got %+v", snap)
		}

		// Now dispatch frame 13 synchronously via InjectIncomingLineWithSeq -> handleContentDelta.
		deltaLine := []byte(`{"jsonrpc":"2.0","method":"item/agentMessage/delta","params":{"threadId":"th-2","turnId":"turn-2","itemId":"item-1","delta":"hello"}}`)
		if !conn.InjectIncomingLineWithSeq(13, deltaLine) {
			t.Fatalf("InjectIncomingLineWithSeq(13) returned false")
		}

		// Simulate frame 14 advancing conn.lastSeq without being projected into th-2.
		conn.noteSeq(14)

		// Off-read-loop handleInteractionRequested + markInteractionResolved must stamp exact projected seq=13 (NOT 14!).
		mgr.handleInteractionRequested(key, protocol.PendingInteraction{
			InteractionID: "int-1",
			Kind:          "approval",
			Title:         "Approve",
		})
		drv.mu.Lock()
		snapAfterReq := drv.threads["th-2"].activeTurnSnapshot
		drv.mu.Unlock()
		if snapAfterReq == nil || snapAfterReq.LastAckedBrokerSeq != 13 {
			t.Fatalf("handleInteractionRequested should stamp exact projected seq=13, got %+v", snapAfterReq)
		}

		mgr.markInteractionResolved(context.Background(), key, "int-1")
		drv.mu.Lock()
		snapAfterRes := drv.threads["th-2"].activeTurnSnapshot
		drv.mu.Unlock()
		if snapAfterRes == nil || snapAfterRes.LastAckedBrokerSeq != 13 {
			t.Fatalf("markInteractionResolved should stamp exact projected seq=13, got %+v", snapAfterRes)
		}
	})
}

func TestCodexWaitReattachedTurnStartResponseGuardsByRPCID(t *testing.T) {
	drv := NewCodexDriver(CodexDriverOptions{})
	var startedTurns []string
	var startedMu sync.Mutex
	drv.SetCallbacks(DriverCallbacks{
		OnTurnStarted: func(_ SessionKey, turnID string) {
			startedMu.Lock()
			startedTurns = append(startedTurns, turnID)
			startedMu.Unlock()
		},
	})

	conn := newBrokerJSONRPCConn(context.Background(), nil, "proc-race", "", 100, rpcHandlers{})
	turn2Ctx, turn2Cancel := context.WithCancel(context.Background())
	defer turn2Cancel()

	// Thread has moved on to Turn 2 (turnStartRPCID=202, activeTurnID="").
	drv.mu.Lock()
	drv.conn = conn
	drv.threads["th-race"] = &codexThreadMeta{
		threadID:        "th-race",
		turnActive:      true,
		activeTurnID:    "",
		turnStartRPCID:  202,
		turnStartCancel: turn2Cancel,
	}
	drv.mu.Unlock()

	// Start a stale Turn 1 reattached waiter with rpcID=101 and deliver Turn 1's response.
	ch := make(chan rpcEnvelope, 1)
	ch <- rpcEnvelope{
		ID:     json.RawMessage(`101`),
		Result: json.RawMessage(`{"turn":{"id":"turn-1-stale"}}`),
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		drv.waitReattachedTurnStartResponse(context.Background(), conn, "th-race", 101, ch, func() {})
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for waitReattachedTurnStartResponse to exit")
	}

	drv.mu.Lock()
	cur := drv.threads["th-race"]
	gotRPCID := cur.turnStartRPCID
	gotActiveTurnID := cur.activeTurnID
	gotTurnActive := cur.turnActive
	gotCancelNil := cur.turnStartCancel == nil
	drv.mu.Unlock()

	if gotRPCID != 202 || gotActiveTurnID != "" || !gotTurnActive || gotCancelNil {
		t.Fatalf("stale Turn 1 response clobbered Turn 2 state: rpcID=%d activeTurnID=%q turnActive=%v cancelNil=%v",
			gotRPCID, gotActiveTurnID, gotTurnActive, gotCancelNil)
	}
	if turn2Ctx.Err() != nil {
		t.Fatalf("stale Turn 1 response cancelled Turn 2 context: %v", turn2Ctx.Err())
	}
	startedMu.Lock()
	defer startedMu.Unlock()
	if len(startedTurns) != 0 {
		t.Fatalf("expected no OnTurnStarted for stale Turn 1 response, got %+v", startedTurns)
	}
}
