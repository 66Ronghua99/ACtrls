package taskhub

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func setupRuntimeInteractionManager(
	t *testing.T,
	timeoutSec int,
	optsMut func(*ManagerOptions),
) (*Manager, *fakeRuntime, string) {
	t.Helper()
	ctx := context.Background()
	tmp := t.TempDir()
	globalDir := filepath.Join(tmp, "global")
	projDir := filepath.Join(tmp, "proj")
	if err := os.MkdirAll(filepath.Join(projDir, ".hydra", "bots", "dev-bot"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	if timeoutSec <= 0 {
		timeoutSec = 60
	}
	botYAML := `id: dev-bot
name: Dev Bot
accepts: [dev.code]
runtime:
  cli: agy
  timeout_sec: ` + intToStr(timeoutSec) + `
workspace:
  mode: readonly
permissions:
  cli_permission: default
  actions:
    emit_tasks: false
    notify_owner: true
budget:
  max_concurrency: 1
  max_retries: 0
`
	if err := os.WriteFile(filepath.Join(projDir, ".hydra", "bots", "dev-bot", "bot.yaml"), []byte(botYAML), 0o600); err != nil {
		t.Fatalf("WriteFile bot.yaml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(projDir, ".hydra", "bots", "dev-bot", "SOUL.md"), []byte("# Dev Bot"), 0o600); err != nil {
		t.Fatalf("WriteFile SOUL.md: %v", err)
	}
	taskTypesYAML := "version: 1\ntypes:\n  dev.code:\n    description: Dev task\n"
	if err := os.WriteFile(filepath.Join(projDir, ".hydra", "task-types.yaml"), []byte(taskTypesYAML), 0o600); err != nil {
		t.Fatalf("WriteFile task-types.yaml: %v", err)
	}

	cfg, g := newTestGuard(t, []string{projDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	rt := &fakeRuntime{}
	opts := ManagerOptions{
		GlobalDir:              globalDir,
		SchedTick:              20 * time.Millisecond,
		CronTick:               time.Hour,
		JanitorTick:            time.Hour,
		SessionDrainTimeout:    -1,
		HumanWaitTimeout:       24 * time.Hour,
		BackgroundPollInterval: 15 * time.Millisecond,
		BackgroundWaitCap:      5 * time.Second,
	}
	if optsMut != nil {
		optsMut(&opts)
	}
	mgr := NewManager(cfg, g, st, rt, opts)
	mgr.RegisterProject(projDir)
	if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: projDir, BotID: "dev-bot"}, "owner"); err != nil {
		t.Fatalf("TrustBot: %v", err)
	}
	mgr.Start(ctx)
	t.Cleanup(func() { mgr.Shutdown() })
	return mgr, rt, projDir
}

func intToStr(v int) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

func waitForActiveSession(t *testing.T, mgr *Manager, taskID string) (string, string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		det, err := mgr.GetTaskDetail(context.Background(), taskID)
		if err == nil && det != nil && det.Task.Status == TaskStatusRunning && det.Task.ActiveSessionID != "" {
			return det.Task.AssignedCLI, det.Task.ActiveSessionID
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for task %s to enter running with active session", taskID)
	return "", ""
}

func TestBotRuntimeInteractionApprovalAndQuestionBridge(t *testing.T) {
	ctx := context.Background()
	var eventsMu sync.Mutex
	var askOpenedEvents []protocol.TaskAskOpenedEvent

	// Short 1s execution timeout to prove pausing watchdog prevents timeout during needs_you.
	mgr, rt, projDir := setupRuntimeInteractionManager(t, 1, func(o *ManagerOptions) {
		o.OnEvent = func(action string, payload any) {
			if action == protocol.EventTaskAskOpened {
				if ev, ok := payload.(protocol.TaskAskOpenedEvent); ok {
					eventsMu.Lock()
					askOpenedEvents = append(askOpenedEvents, ev)
					eventsMu.Unlock()
				}
			}
		}
	})

	var sendPromptCalls atomic.Int32
	rt.onSendPrompt = func(_, _, _, _ string, _ runtime.ConfigPatch) *protocol.RPCError {
		sendPromptCalls.Add(1)
		return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "waiting_input"}
	}

	var gotRespMu sync.Mutex
	var gotResponses []runtime.InteractionResponse
	rt.onRespondInteraction = func(agentType, sessionID string, resp runtime.InteractionResponse) *protocol.RPCError {
		gotRespMu.Lock()
		gotResponses = append(gotResponses, resp)
		gotRespMu.Unlock()
		rt.emitInteractionResolved(agentType, sessionID, resp.InteractionID)
		return nil
	}

	task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Approval & question bridge test",
		ProjectRoot: projDir,
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	cli, sid := waitForActiveSession(t, mgr, task.ID)

	// 1. Emit ACP/Codex approval interaction.
	approval := protocol.PendingInteraction{
		InteractionID: "int-perm-det-1",
		AgentType:     cli,
		SessionID:     sid,
		Kind:          "approval",
		Title:         "Run go test",
		Summary:       "go test ./...",
		Options: []protocol.InteractionOption{
			{ID: "allow_once", Label: "Allow Once", Scope: "once", Style: "primary"},
			{ID: "reject_once", Label: "Reject", Scope: "reject", Style: "danger"},
		},
	}
	rt.emitInteractionRequested(cli, sid, approval)

	// Re-emit same deterministic interaction_id (simulating broker hot-reload replay) -> MUST NOT duplicate!
	rt.emitInteractionRequested(cli, sid, approval)

	det, err := mgr.GetTaskDetail(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTaskDetail: %v", err)
	}
	if det.Task.Status != TaskStatusNeedsYou {
		t.Fatalf("expected task status=%q, got %q", TaskStatusNeedsYou, det.Task.Status)
	}
	if len(det.Asks) != 1 {
		t.Fatalf("expected exactly 1 deduplicated runtime_interaction ask, got %d", len(det.Asks))
	}
	ask := det.Asks[0]
	if ask.Kind != AskKindRuntimeInteraction || ask.Status != AskStatusOpen {
		t.Fatalf("unexpected ask: %+v", ask)
	}
	if ask.Interaction == nil || ask.Interaction.InteractionID != "int-perm-det-1" || len(ask.Interaction.Options) != 2 {
		t.Fatalf("expected projected TaskAskItem.Interaction, got %+v", ask.Interaction)
	}

	eventsMu.Lock()
	openedCount := len(askOpenedEvents)
	eventsMu.Unlock()
	if openedCount != 1 {
		t.Fatalf("expected 1 task.ask event (deduped), got %d", openedCount)
	}

	// Wait >1.2s (longer than the 1s execution timeout) -> watchdog MUST be paused!
	time.Sleep(1200 * time.Millisecond)
	detAfterWait, err := mgr.GetTaskDetail(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTaskDetail after wait: %v", err)
	}
	if detAfterWait.Task.Status != TaskStatusNeedsYou {
		t.Fatalf("execution watchdog should be paused while awaiting human approval; got status=%q", detAfterWait.Task.Status)
	}

	// 2. Resolve approval ask via ResolveAsk -> MUST call RespondInteraction (never SendPrompt) with exact option_id.
	resolvedTask, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
		AskID:    ask.ID,
		Decision: "allow_once",
		OptionID: "allow_once",
	}, "owner")
	if err != nil {
		t.Fatalf("ResolveAsk(approval): %v", err)
	}
	if resolvedTask.Status != TaskStatusRunning {
		t.Fatalf("expected task restored to running after approval, got %q", resolvedTask.Status)
	}
	if sendPromptCalls.Load() != 0 {
		t.Fatalf("ResolveAsk(runtime_interaction) must NEVER call SendPrompt; got %d calls", sendPromptCalls.Load())
	}
	gotRespMu.Lock()
	if len(gotResponses) != 1 || gotResponses[0].InteractionID != "int-perm-det-1" || gotResponses[0].Decision != "allow_once" {
		t.Fatalf("unexpected RespondInteraction call: %+v", gotResponses)
	}
	gotRespMu.Unlock()

	// 3. Emit multi-question interaction and resolve with answers + custom_texts.
	question := protocol.PendingInteraction{
		InteractionID: "int-q-det-2",
		AgentType:     cli,
		SessionID:     sid,
		Kind:          "question",
		Title:         "Choose deployment target",
		Questions: []protocol.InteractionQuestion{
			{
				ID:     "env",
				Prompt: "Which environment?",
				Options: []protocol.InteractionOption{
					{ID: "staging", Label: "Staging"},
					{ID: "prod", Label: "Production"},
				},
			},
			{
				ID:              "notes",
				Prompt:          "Extra notes?",
				AllowCustomText: true,
			},
		},
	}
	rt.emitInteractionRequested(cli, sid, question)

	detQ, err := mgr.GetTaskDetail(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTaskDetail(question): %v", err)
	}
	var qAsk *protocol.TaskAskItem
	for i := range detQ.Asks {
		if detQ.Asks[i].Status == AskStatusOpen && detQ.Asks[i].Kind == AskKindRuntimeInteraction {
			qAsk = &detQ.Asks[i]
			break
		}
	}
	if qAsk == nil || qAsk.Interaction == nil || len(qAsk.Interaction.Questions) != 2 {
		t.Fatalf("expected open question runtime_interaction ask, got %+v", detQ.Asks)
	}

	_, err = mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
		AskID:       qAsk.ID,
		Decision:    "submit_answers",
		Answers:     map[string][]string{"env": {"staging"}},
		CustomTexts: map[string]string{"notes": "rollout gradually"},
	}, "owner")
	if err != nil {
		t.Fatalf("ResolveAsk(question): %v", err)
	}

	gotRespMu.Lock()
	if len(gotResponses) != 2 ||
		gotResponses[1].InteractionID != "int-q-det-2" ||
		gotResponses[1].Decision != "" ||
		len(gotResponses[1].Answers["env"]) != 1 || gotResponses[1].Answers["env"][0] != "staging" ||
		gotResponses[1].CustomTexts["notes"] != "rollout gradually" {
		t.Fatalf("expected empty Decision with answers/custom_texts forwarded to RespondInteraction, got %+v", gotResponses)
	}
	gotRespMu.Unlock()
}

func TestBotRuntimeInteractionConcurrentDoubleResolveAndChatCrossResolve(t *testing.T) {
	ctx := context.Background()
	mgr, rt, projDir := setupRuntimeInteractionManager(t, 60, nil)

	task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Concurrent & cross-resolve test",
		ProjectRoot: projDir,
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	cli, sid := waitForActiveSession(t, mgr, task.ID)

	// 1. Concurrent double-resolve on the same ask_id: RespondInteraction must be invoked only once,
	//    and both ResolveAsk calls succeed idempotently.
	var respondCalls atomic.Int32
	rt.onRespondInteraction = func(agentType, sessionID string, resp runtime.InteractionResponse) *protocol.RPCError {
		respondCalls.Add(1)
		time.Sleep(40 * time.Millisecond)
		rt.emitInteractionResolved(agentType, sessionID, resp.InteractionID)
		return nil
	}

	rt.emitInteractionRequested(cli, sid, protocol.PendingInteraction{
		InteractionID: "int-race-1",
		AgentType:     cli,
		SessionID:     sid,
		Kind:          "approval",
		Title:         "Approve write",
	})
	det, _ := mgr.GetTaskDetail(ctx, task.ID)
	askID := det.Asks[0].ID

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, errs[idx] = mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
				AskID:    askID,
				Decision: "accept",
				OptionID: "accept",
			}, "owner")
		}(i)
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("expected idempotent concurrent ResolveAsk, got errs=%v", errs)
	}
	if respondCalls.Load() != 1 {
		t.Fatalf("expected RespondInteraction called once, got %d", respondCalls.Load())
	}

	// 2. Chat-side cross-resolution via onRuntimeInteractionResolved marks ask resolved_by=session_chat
	//    and restores task to running.
	rt.emitInteractionRequested(cli, sid, protocol.PendingInteraction{
		InteractionID: "int-chat-2",
		AgentType:     cli,
		SessionID:     sid,
		Kind:          "approval",
		Title:         "Chat-side approval",
	})
	det2, _ := mgr.GetTaskDetail(ctx, task.ID)
	if det2.Task.Status != TaskStatusNeedsYou {
		t.Fatalf("expected needs_you, got %q", det2.Task.Status)
	}

	rt.emitInteractionResolved(cli, sid, "int-chat-2")

	det3, _ := mgr.GetTaskDetail(ctx, task.ID)
	if det3.Task.Status != TaskStatusRunning {
		t.Fatalf("expected task restored to running after chat-side resolution, got %q", det3.Task.Status)
	}
	var chatAsk *protocol.TaskAskItem
	for i := range det3.Asks {
		if det3.Asks[i].Interaction != nil && det3.Asks[i].Interaction.InteractionID == "int-chat-2" {
			chatAsk = &det3.Asks[i]
			break
		}
	}
	if chatAsk == nil || chatAsk.Status != AskStatusResolved || chatAsk.ResolvedBy != "session_chat" {
		t.Fatalf("expected ask resolved by session_chat, got %+v", chatAsk)
	}

	// 3. Transient error keeps ask open so Owner can retry.
	rt.onRespondInteraction = func(_, _ string, _ runtime.InteractionResponse) *protocol.RPCError {
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: "transient pipe error"}
	}
	rt.emitInteractionRequested(cli, sid, protocol.PendingInteraction{
		InteractionID: "int-transient-3",
		AgentType:     cli,
		SessionID:     sid,
		Kind:          "question",
		Title:         "Transient question",
	})
	det4, _ := mgr.GetTaskDetail(ctx, task.ID)
	var transAskID string
	for _, a := range det4.Asks {
		if a.Status == AskStatusOpen {
			transAskID = a.ID
		}
	}
	if _, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
		AskID:    transAskID,
		Decision: "cancel",
	}, "owner"); err == nil {
		t.Fatalf("expected transient error from ResolveAsk")
	}
	askStillOpen, _ := mgr.store.GetAsk(ctx, transAskID)
	if askStillOpen.Status != AskStatusOpen {
		t.Fatalf("expected ask to remain open after transient error, got %q", askStillOpen.Status)
	}

	// 4. ReconcilePendingRuntimeAsks expires orphaned asks no longer pending in runtime.
	rt.mu.Lock()
	delete(rt.pendingInteractions[runtime.SessionKey{AgentType: cli, SessionID: sid}], "int-transient-3")
	rt.mu.Unlock()
	mgr.ReconcilePendingRuntimeAsks(ctx)

	askExpired, _ := mgr.store.GetAsk(ctx, transAskID)
	if askExpired.Status != AskStatusExpired {
		t.Fatalf("expected orphaned ask expired after reconciliation, got %q", askExpired.Status)
	}
	det5, _ := mgr.GetTaskDetail(ctx, task.ID)
	if det5.Task.Status != TaskStatusRunning {
		t.Fatalf("expected task restored to running after orphan ask expired, got %q", det5.Task.Status)
	}
}

func TestBotTurnFinishedAbnormalOutcomeAndAgyBackgroundDeferral(t *testing.T) {
	ctx := context.Background()
	var bgRunning atomic.Bool
	bgRunning.Store(true)

	mgr, rt, projDir := setupRuntimeInteractionManager(t, 60, func(o *ManagerOptions) {
		o.CheckAdapterStillRunning = func(agentType, sessionID string) bool {
			return agentType == "agy" && bgRunning.Load()
		}
	})

	var reminderCalls atomic.Int32
	rt.onSendPrompt = func(_, _, _, prompt string, _ runtime.ConfigPatch) *protocol.RPCError {
		reminderCalls.Add(1)
		return nil
	}

	// 1. Background RUNNING defers premature-idle Reminder until OnAdapterBackgroundIdle fires.
	task1, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Background deferral test",
		ProjectRoot: projDir,
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	cli, sid := waitForActiveSession(t, mgr, task1.ID)

	rt.emitTurnFinished(cli, sid, nil)
	time.Sleep(80 * time.Millisecond)
	if reminderCalls.Load() != 0 {
		t.Fatalf("expected premature-idle reminder deferred while agy background task is running, got %d calls", reminderCalls.Load())
	}

	// Once background settles to idle, deferred reminder fires.
	bgRunning.Store(false)
	mgr.OnAdapterBackgroundIdle(cli, sid)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && reminderCalls.Load() == 0 {
		time.Sleep(15 * time.Millisecond)
	}
	if reminderCalls.Load() != 1 {
		t.Fatalf("expected 1 reminder once agy background task settled, got %d", reminderCalls.Load())
	}

	// 2. Abnormal TurnOutcome (truncated) fails immediately WITHOUT sending a reminder.
	rt.mu.Lock()
	if rt.lastOutcomes == nil {
		rt.lastOutcomes = make(map[runtime.SessionKey]protocol.TurnOutcome)
	}
	rt.lastOutcomes[runtime.SessionKey{AgentType: cli, SessionID: sid}] = protocol.TurnOutcome{
		TurnID:     "t-trunc",
		State:      "truncated",
		StopReason: "max_tokens",
	}
	rt.mu.Unlock()

	rt.emitTurnFinished(cli, sid, nil)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		det, _ := mgr.GetTaskDetail(ctx, task1.ID)
		if det != nil && det.Task.Status == TaskStatusFailed {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	detFail, _ := mgr.GetTaskDetail(ctx, task1.ID)
	if detFail.Task.Status != TaskStatusFailed {
		t.Fatalf("expected task to fail immediately on truncated TurnOutcome, got %q", detFail.Task.Status)
	}
	if reminderCalls.Load() != 1 {
		t.Fatalf("expected no additional reminder on abnormal TurnOutcome, got %d", reminderCalls.Load())
	}
}

func TestBotAgyBackgroundDeferralAndFinishBackgroundWakeupSingleReminder(t *testing.T) {
	ctx := context.Background()
	var bgRunning atomic.Bool
	bgRunning.Store(true)

	mgr, rt, projDir := setupRuntimeInteractionManager(t, 60, func(o *ManagerOptions) {
		o.CheckAdapterStillRunning = func(agentType, sessionID string) bool {
			return agentType == "agy" && bgRunning.Load()
		}
		o.BackgroundPollInterval = 15 * time.Millisecond
		o.BackgroundWaitCap = 5 * time.Second
	})

	var reminderCalls atomic.Int32
	rt.onSendPrompt = func(_, _, _, _ string, _ runtime.ConfigPatch) *protocol.RPCError {
		reminderCalls.Add(1)
		return nil
	}

	task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Double idle reminder regression test",
		ProjectRoot: projDir,
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	cli, sid := waitForActiveSession(t, mgr, task.ID)

	// 1. Initial ACP turn ends while agy background DB is still RUNNING -> defers reminder.
	rt.emitTurnFinished(cli, sid, nil)
	time.Sleep(60 * time.Millisecond)
	if reminderCalls.Load() != 0 {
		t.Fatalf("expected reminder deferred while background running, got %d", reminderCalls.Load())
	}

	// 2. Background settles (running -> idle): watcher calls FinishBackgroundWakeup (which triggers
	//    onRuntimeTurnFinished) immediately followed by OnAdapterBackgroundIdle (which wakes the
	//    deferred waiter goroutine). Only ONE handleNormalTurnEndedWithoutFinalize may run!
	//    Model the active reactive-wakeup turn (rtBusy=true) before bgRunning flips to false,
	//    matching real runtime.Manager where FinishBackgroundWakeup atomically clears busy + bumps TurnFinishedSeq.
	rt.setSessionBusy(cli, sid, true)
	bgRunning.Store(false)
	rt.emitTurnFinished(cli, sid, nil)
	mgr.OnAdapterBackgroundIdle(cli, sid)

	// Wait long enough for both the reminder goroutine and any background ticker to fire.
	time.Sleep(150 * time.Millisecond)

	if reminderCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 reminder sent across FinishBackgroundWakeup + OnAdapterBackgroundIdle, got %d", reminderCalls.Load())
	}
	det, err := mgr.GetTaskDetail(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTaskDetail: %v", err)
	}
	if det.Task.Status != TaskStatusRunning {
		t.Fatalf("expected task to stay running (not killed by double handleNormalTurnEndedWithoutFinalize), got %q", det.Task.Status)
	}
}

func TestBotReminderInFlightIgnoresLateFinishBackgroundWakeup(t *testing.T) {
	t.Run("SendPromptSucceedsAfterOverlap", func(t *testing.T) {
		ctx := context.Background()
		mgr, rt, projDir := setupRuntimeInteractionManager(t, 60, nil)

		inFlight := make(chan struct{}, 1)
		release := make(chan struct{})
		var reminderCalls atomic.Int32
		rt.onSendPrompt = func(_, _, _, _ string, _ runtime.ConfigPatch) *protocol.RPCError {
			reminderCalls.Add(1)
			select {
			case inFlight <- struct{}{}:
			default:
			}
			<-release
			return nil
		}

		task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "dev.code",
			Title:       "Reminder in-flight overlap test",
			ProjectRoot: projDir,
		}, "owner")
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		cli, sid := waitForActiveSession(t, mgr, task.ID)

		// Initial turn finishes -> spawns reminder SendPrompt goroutine (blocks on release).
		rt.emitTurnFinished(cli, sid, nil)
		select {
		case <-inFlight:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for reminder SendPrompt to start")
		}

		// While reminder SendPrompt is in flight, a late FinishBackgroundWakeup fires
		// onRuntimeTurnFinished (with synthetic wakeup-* TurnID) -> must NOT fail the running task.
		rt.mu.Lock()
		if rt.lastOutcomes == nil {
			rt.lastOutcomes = make(map[runtime.SessionKey]protocol.TurnOutcome)
		}
		rt.lastOutcomes[runtime.SessionKey{AgentType: cli, SessionID: sid}] = protocol.TurnOutcome{
			TurnID: "wakeup-overlap-1",
			State:  "completed",
		}
		rt.mu.Unlock()
		rt.emitTurnFinished(cli, sid, nil)
		detMid, err := mgr.GetTaskDetail(ctx, task.ID)
		if err != nil {
			t.Fatalf("GetTaskDetail mid: %v", err)
		}
		if detMid.Task.Status != TaskStatusRunning {
			t.Fatalf("expected task to remain running during in-flight reminder overlap, got %q", detMid.Task.Status)
		}

		// Release the reminder SendPrompt -> task stays running until reminder turn completes.
		close(release)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			mgr.mu.Lock()
			rc := mgr.runsBySession[runtime.SessionKey{AgentType: cli, SessionID: sid}]
			stillInFlight := rc != nil && rc.ReminderInFlight
			mgr.mu.Unlock()
			if !stillInFlight {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		if reminderCalls.Load() != 1 {
			t.Fatalf("expected exactly 1 reminder call, got %d", reminderCalls.Load())
		}
		detAfter, err := mgr.GetTaskDetail(ctx, task.ID)
		if err != nil {
			t.Fatalf("GetTaskDetail after: %v", err)
		}
		if detAfter.Task.Status != TaskStatusRunning {
			t.Fatalf("expected task to stay running after reminder SendPrompt succeeded, got %q", detAfter.Task.Status)
		}

		// Now when the reminder turn itself finishes without finalizing (normal turnID), the task must fail.
		rt.mu.Lock()
		rt.lastOutcomes[runtime.SessionKey{AgentType: cli, SessionID: sid}] = protocol.TurnOutcome{
			TurnID: "turn-reminder-1",
			State:  "completed",
		}
		rt.mu.Unlock()
		rt.emitTurnFinished(cli, sid, nil)
		deadline = time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			det, _ := mgr.GetTaskDetail(ctx, task.ID)
			if det != nil && det.Task.Status == TaskStatusFailed {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		detFinal, _ := mgr.GetTaskDetail(ctx, task.ID)
		if detFinal == nil || detFinal.Task.Status != TaskStatusFailed {
			t.Fatalf("expected task to fail after reminder turn ended without finalize, got %+v", detFinal)
		}
	})

	t.Run("ErrSessionBusyRetriesWhenTurnEndedDuringFlight", func(t *testing.T) {
		ctx := context.Background()
		mgr, rt, projDir := setupRuntimeInteractionManager(t, 60, nil)

		firstInFlight := make(chan struct{}, 1)
		releaseFirst := make(chan struct{})
		secondDone := make(chan struct{}, 1)
		var reminderCalls atomic.Int32
		rt.onSendPrompt = func(_, _, _, _ string, _ runtime.ConfigPatch) *protocol.RPCError {
			n := reminderCalls.Add(1)
			if n == 1 {
				select {
				case firstInFlight <- struct{}{}:
				default:
				}
				<-releaseFirst
				return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "busy"}
			}
			select {
			case secondDone <- struct{}{}:
			default:
			}
			return nil
		}

		task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "dev.code",
			Title:       "Reminder busy retry during flight test",
			ProjectRoot: projDir,
		}, "owner")
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		cli, sid := waitForActiveSession(t, mgr, task.ID)

		rt.emitTurnFinished(cli, sid, nil)
		select {
		case <-firstInFlight:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for first reminder SendPrompt")
		}

		// Late FinishBackgroundWakeup (wakeup-* TurnID) arrives while first SendPrompt is blocked (and about to return ErrSessionBusy).
		rt.mu.Lock()
		if rt.lastOutcomes == nil {
			rt.lastOutcomes = make(map[runtime.SessionKey]protocol.TurnOutcome)
		}
		rt.lastOutcomes[runtime.SessionKey{AgentType: cli, SessionID: sid}] = protocol.TurnOutcome{
			TurnID: "wakeup-overlap-2",
			State:  "completed",
		}
		rt.mu.Unlock()
		rt.emitTurnFinished(cli, sid, nil)
		close(releaseFirst)

		select {
		case <-secondDone:
		case <-time.After(2 * time.Second):
			t.Fatalf("expected immediate retry of reminder SendPrompt after overlapping turn ended")
		}
		if reminderCalls.Load() != 2 {
			t.Fatalf("expected 2 SendPrompt attempts (1 busy + 1 retry), got %d", reminderCalls.Load())
		}
		det, err := mgr.GetTaskDetail(ctx, task.ID)
		if err != nil {
			t.Fatalf("GetTaskDetail: %v", err)
		}
		if det.Task.Status != TaskStatusRunning {
			t.Fatalf("expected task to remain running after retry succeeded, got %q", det.Task.Status)
		}
	})
}

func TestBotRuntimeInteractionRaceOrphanedNeedsYouAndWatchdogInit(t *testing.T) {
	ctx := context.Background()
	mgr, rt, projDir := setupRuntimeInteractionManager(t, 1, nil)

	task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Interaction race and orphan reconciliation test",
		ProjectRoot: projDir,
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	cli, sid := waitForActiveSession(t, mgr, task.ID)

	// 1. Late/racy onRuntimeInteractionRequested after the interaction is no longer pending
	//    in runtime MUST NOT create an orphaned ask or transition task to needs_you.
	key := runtime.SessionKey{AgentType: cli, SessionID: sid}
	mgr.onRuntimeInteractionRequested(key, protocol.PendingInteraction{
		InteractionID: "int-already-gone",
		AgentType:     cli,
		SessionID:     sid,
		Kind:          "approval",
		Title:         "Already answered in chat",
	})
	det1, err := mgr.GetTaskDetail(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTaskDetail: %v", err)
	}
	if det1.Task.Status != TaskStatusRunning {
		t.Fatalf("expected task to stay running when interaction is no longer pending, got %q", det1.Task.Status)
	}
	if len(det1.Asks) != 0 {
		t.Fatalf("expected 0 asks created for already-resolved interaction, got %d", len(det1.Asks))
	}

	// 2. Verify watchdog metadata is populated on RunTokenContext and startRunTimeoutWatchdog
	//    respects rc.WatchdogPaused == true.
	mgr.mu.Lock()
	rc := mgr.runsBySession[key]
	if rc == nil || rc.WatchdogRun.ID == "" || rc.TimeoutSec <= 0 {
		mgr.mu.Unlock()
		t.Fatalf("expected WatchdogRun and TimeoutSec populated on runsBySession registration, got rc=%+v", rc)
	}
	mgr.mu.Unlock()

	mgr.pauseRunTimeoutWatchdog(rc)
	mgr.mu.Lock()
	pausedGen := rc.WatchdogGen
	mgr.mu.Unlock()
	mgr.startRunTimeoutWatchdog(ctx, *task, rc.WatchdogRun, rc.WatchdogBot, rc, rc.TimeoutSec)
	mgr.mu.Lock()
	afterGen := rc.WatchdogGen
	stillPaused := rc.WatchdogPaused
	mgr.mu.Unlock()
	if !stillPaused || afterGen != pausedGen {
		t.Fatalf("expected startRunTimeoutWatchdog to preserve paused watchdog state, paused=%v gen=%d->%d", stillPaused, pausedGen, afterGen)
	}
	mgr.resumeRunTimeoutWatchdog(rc)

	// 3. Orphaned needs_you task with dead run: ReconcilePendingRuntimeAsks must expire the ask
	//    and transition the task out of needs_you to failed with cleared active_run_id.
	rt.emitInteractionRequested(cli, sid, protocol.PendingInteraction{
		InteractionID: "int-orphan-dead-run",
		AgentType:     cli,
		SessionID:     sid,
		Kind:          "approval",
		Title:         "Approval before crash",
	})
	detNeedsYou, _ := mgr.GetTaskDetail(ctx, task.ID)
	if detNeedsYou.Task.Status != TaskStatusNeedsYou {
		t.Fatalf("expected needs_you, got %q", detNeedsYou.Task.Status)
	}

	// Simulate run dying on crash/restart: remove from runsByID/runsBySession and clear pending interaction.
	mgr.mu.Lock()
	delete(mgr.runsByID, rc.RunID)
	delete(mgr.runsBySession, key)
	rc.State = runStateClosed
	mgr.mu.Unlock()
	rt.mu.Lock()
	delete(rt.pendingInteractions[key], "int-orphan-dead-run")
	rt.mu.Unlock()

	mgr.ReconcilePendingRuntimeAsks(ctx)

	detReconciled, err := mgr.GetTaskDetail(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTaskDetail after reconcile: %v", err)
	}
	if detReconciled.Task.Status != TaskStatusFailed {
		t.Fatalf("expected orphaned needs_you task with dead run to transition to failed, got %q", detReconciled.Task.Status)
	}
	if detReconciled.Task.ActiveRunID != "" {
		t.Fatalf("expected active_run_id cleared on failed orphaned task, got %q", detReconciled.Task.ActiveRunID)
	}

	// 4. Same dead-run orphan case triggered via ResolveAsk hitting ErrNotFound.
	task2, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "ResolveAsk dead run orphan test",
		ProjectRoot: projDir,
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask(task2): %v", err)
	}
	cli2, sid2 := waitForActiveSession(t, mgr, task2.ID)
	key2 := runtime.SessionKey{AgentType: cli2, SessionID: sid2}

	rt.emitInteractionRequested(cli2, sid2, protocol.PendingInteraction{
		InteractionID: "int-orphan-resolve",
		AgentType:     cli2,
		SessionID:     sid2,
		Kind:          "approval",
		Title:         "Orphan resolve test",
	})
	det2, _ := mgr.GetTaskDetail(ctx, task2.ID)
	ask2ID := det2.Asks[0].ID

	mgr.mu.Lock()
	rc2 := mgr.runsBySession[key2]
	delete(mgr.runsByID, rc2.RunID)
	delete(mgr.runsBySession, key2)
	rc2.State = runStateClosed
	mgr.mu.Unlock()

	rt.onRespondInteraction = func(_, _ string, _ runtime.InteractionResponse) *protocol.RPCError {
		return &protocol.RPCError{Code: protocol.ErrNotFound, Message: "interaction not found"}
	}
	resolved2, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
		AskID:    ask2ID,
		Decision: "allow_once",
		OptionID: "allow_once",
	}, "owner")
	if err != nil {
		t.Fatalf("ResolveAsk(orphan dead run): %v", err)
	}
	if resolved2.Status != TaskStatusFailed || resolved2.ActiveRunID != "" {
		t.Fatalf("expected orphaned task failed with empty active_run_id on ResolveAsk ErrNotFound, got status=%q active_run_id=%q", resolved2.Status, resolved2.ActiveRunID)
	}
}

// TestHelperTaskHubInteractionServer is a subprocess helper speaking real ACP or Codex
// JSON-RPC over stdio to exercise real ACPDriver & CodexDriver through taskhub.ResolveAsk.
func TestHelperTaskHubInteractionServer(t *testing.T) {
	mode := os.Getenv("GO_WANT_TASKHUB_INTERACTION_HELPER")
	if mode == "" {
		return
	}
	resultLog := os.Getenv("HELPER_RESULT_LOG")
	logLine := func(v any) {
		b, _ := json.Marshal(v)
		f, err := os.OpenFile(resultLog, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = f.Write(append(b, '\n'))
			_ = f.Close()
		}
	}

	enc := json.NewEncoder(os.Stdout)
	var writeMu sync.Mutex
	sendMsg := func(v any) {
		writeMu.Lock()
		_ = enc.Encode(v)
		writeMu.Unlock()
	}

	respCh := make(chan map[string]any, 16)
	var nextSrvID atomic.Int64
	callClient := func(method string, params any) map[string]any {
		id := nextSrvID.Add(1)
		sendMsg(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  method,
			"params":  params,
		})
		return <-respCh
	}

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var msg map[string]any
		if json.Unmarshal([]byte(line), &msg) != nil {
			continue
		}
		method, _ := msg["method"].(string)
		if method == "" {
			// Response to a server-initiated request.
			if res, ok := msg["result"].(map[string]any); ok {
				respCh <- res
			} else {
				respCh <- map[string]any{"raw": msg}
			}
			continue
		}
		id := msg["id"]
		switch mode {
		case "acp":
			switch method {
			case "initialize":
				sendMsg(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": "fake-agy", "version": "1.0"},
				}})
			case "session/new":
				sendMsg(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
					"sessionId": "acp-real-sess-1",
				}})
			case "session/prompt":
				reqID := id
				go func() {
					// 1. session/request_permission question -> expect submit_answers selects opt_yes
					r1 := callClient("session/request_permission", map[string]any{
						"sessionId": "acp-real-sess-1",
						"toolCall":  map[string]any{"title": "Pick approach", "kind": "question"},
						"options": []map[string]any{
							{"optionId": "opt_yes", "name": "Proceed", "kind": "allow_once"},
							{"optionId": "opt_no", "name": "Abort", "kind": "reject_once"},
						},
					})
					logLine(map[string]any{"step": "perm_submit", "result": r1})

					// 2. session/request_permission question -> expect cancel returns cancelled
					r2 := callClient("session/request_permission", map[string]any{
						"sessionId": "acp-real-sess-1",
						"toolCall":  map[string]any{"title": "Cancelable permission", "kind": "question"},
						"options": []map[string]any{
							{"optionId": "opt_yes", "name": "Proceed", "kind": "allow_once"},
						},
					})
					logLine(map[string]any{"step": "perm_cancel", "result": r2})

					// 3. elicitation/create -> expect submit_answers returns action=accept with content
					r3 := callClient("elicitation/create", map[string]any{
						"sessionId": "acp-real-sess-1",
						"mode":      "form",
						"message":   "Choose mode",
						"requestedSchema": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"choice": map[string]any{
									"type":  "string",
									"title": "Mode",
									"oneOf": []map[string]any{
										{"const": "fast", "title": "Fast"},
										{"const": "safe", "title": "Safe"},
									},
								},
							},
						},
					})
					logLine(map[string]any{"step": "elicit_submit", "result": r3})

					// 4. elicitation/create -> expect cancel returns action=cancel
					r4 := callClient("elicitation/create", map[string]any{
						"sessionId": "acp-real-sess-1",
						"mode":      "form",
						"message":   "Optional notes",
						"requestedSchema": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"note": map[string]any{"type": "string", "title": "Note"},
							},
						},
					})
					logLine(map[string]any{"step": "elicit_cancel", "result": r4})

					sendMsg(map[string]any{"jsonrpc": "2.0", "id": reqID, "result": map[string]any{"stopReason": "end_turn"}})
				}()
			}
		case "codex":
			switch method {
			case "initialize":
				sendMsg(map[string]any{"id": id, "result": map[string]any{"userAgent": "fake-codex"}})
			case "initialized":
				// notification
			case "model/list":
				sendMsg(map[string]any{"id": id, "result": map[string]any{"data": []any{}}})
			case "skills/list":
				sendMsg(map[string]any{"id": id, "result": map[string]any{"data": []any{}}})
			case "thread/start":
				sendMsg(map[string]any{"id": id, "result": map[string]any{
					"thread": map[string]any{"id": "codex-real-thread-1"},
				}})
			case "turn/start":
				sendMsg(map[string]any{"id": id, "result": map[string]any{
					"turn": map[string]any{"id": "codex-turn-1", "status": "inProgress"},
				}})
				go func() {
					r1 := callClient("item/tool/requestUserInput", map[string]any{
						"threadId": "codex-real-thread-1",
						"turnId":   "codex-turn-1",
						"itemId":   "item-q-1",
						"questions": []map[string]any{
							{
								"id":       "env",
								"header":   "Target",
								"question": "Which env?",
								"options": []map[string]any{
									{"label": "staging", "description": "Staging"},
									{"label": "prod", "description": "Prod"},
								},
							},
						},
					})
					logLine(map[string]any{"step": "codex_submit", "result": r1})
					sendMsg(map[string]any{
						"method": "turn/completed",
						"params": map[string]any{
							"threadId": "codex-real-thread-1",
							"turn":     map[string]any{"id": "codex-turn-1", "status": "completed"},
						},
					})
				}()
			default:
				if id != nil {
					sendMsg(map[string]any{"id": id, "result": map[string]any{}})
				}
			}
		}
	}
	os.Exit(0)
}

func TestBotRuntimeInteractionRealACPAndCodexDecisionMapping(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	waitOpenAsk := func(tb testing.TB, mgr *Manager, taskID, prevAskID string) protocol.TaskAskItem {
		tb.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			det, err := mgr.GetTaskDetail(ctx, taskID)
			if err == nil && det != nil {
				for _, a := range det.Asks {
					if a.Status == AskStatusOpen && a.Kind == AskKindRuntimeInteraction && a.ID != prevAskID {
						return a
					}
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		tb.Fatalf("timed out waiting for open runtime_interaction ask on task %s", taskID)
		return protocol.TaskAskItem{}
	}

	readLogSteps := func(tb testing.TB, path string, expected int) map[string]map[string]any {
		tb.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			raw, err := os.ReadFile(path)
			if err == nil {
				lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
				if len(lines) >= expected && lines[0] != "" {
					out := make(map[string]map[string]any, len(lines))
					for _, ln := range lines {
						var row struct {
							Step   string         `json:"step"`
							Result map[string]any `json:"result"`
						}
						if json.Unmarshal([]byte(ln), &row) == nil && row.Step != "" {
							out[row.Step] = row.Result
						}
					}
					if len(out) >= expected {
						return out
					}
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		tb.Fatalf("timed out waiting for %d logged steps in %s", expected, path)
		return nil
	}

	// --- Part A: Real ACPDriver (request_permission submit+cancel, elicitation/create submit+cancel) ---
	t.Run("RealACPDriver", func(t *testing.T) {
		tmp := t.TempDir()
		globalDir := filepath.Join(tmp, "global")
		projDir := filepath.Join(tmp, "proj")
		resultLog := filepath.Join(tmp, "acp-results.jsonl")
		if err := os.MkdirAll(filepath.Join(projDir, ".hydra", "bots", "dev-bot"), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		botYAML := "id: dev-bot\nname: Dev Bot\naccepts: [dev.code]\nruntime:\n  cli: agy\n  timeout_sec: 60\nworkspace:\n  mode: readonly\npermissions:\n  cli_permission: default\n  actions:\n    emit_tasks: false\nbudget:\n  max_concurrency: 1\n  max_retries: 0\n"
		_ = os.WriteFile(filepath.Join(projDir, ".hydra", "bots", "dev-bot", "bot.yaml"), []byte(botYAML), 0o600)
		_ = os.WriteFile(filepath.Join(projDir, ".hydra", "bots", "dev-bot", "SOUL.md"), []byte("# Dev"), 0o600)
		_ = os.WriteFile(filepath.Join(projDir, ".hydra", "task-types.yaml"), []byte("version: 1\ntypes:\n  dev.code:\n    description: Dev\n"), 0o600)

		cfg, g := newTestGuard(t, []string{projDir})
		cfg.EnabledCLIs = []string{"agy", "codex"}
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatalf("OpenStore: %v", err)
		}
		t.Cleanup(func() { _ = st.Close() })

		acpDrv := runtime.NewACPDriver(runtime.ACPDriverOptions{
			AgentType:     "agy",
			DefaultBinary: os.Args[0],
			ACPArgs:       []string{"-test.run=^TestHelperTaskHubInteractionServer$"},
			ExtraEnv: []string{
				"GO_WANT_TASKHUB_INTERACTION_HELPER=acp",
				"HELPER_RESULT_LOG=" + resultLog,
			},
		})
		rtMgr := runtime.NewManager(cfg, nil, []runtime.Driver{acpDrv}, runtime.ManagerCallbacks{})
		t.Cleanup(func() { rtMgr.Shutdown(context.Background()) })

		mgr := NewManager(cfg, g, st, rtMgr, ManagerOptions{
			GlobalDir:           globalDir,
			SchedTick:           20 * time.Millisecond,
			CronTick:            time.Hour,
			JanitorTick:         time.Hour,
			SessionDrainTimeout: -1,
		})
		mgr.RegisterProject(projDir)
		if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: projDir, BotID: "dev-bot"}, "owner"); err != nil {
			t.Fatalf("TrustBot: %v", err)
		}
		mgr.Start(ctx)
		t.Cleanup(func() { mgr.Shutdown() })

		task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "dev.code",
			Title:       "Real ACP interaction mapping",
			ProjectRoot: projDir,
		}, "owner")
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}

		// Step 1: request_permission submit_answers
		ask1 := waitOpenAsk(t, mgr, task.ID, "")
		if _, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
			AskID:    ask1.ID,
			Decision: "submit_answers",
			Answers:  map[string][]string{"q1": {"opt_yes"}},
		}, "owner"); err != nil {
			t.Fatalf("ResolveAsk(perm_submit): %v", err)
		}

		// Step 2: request_permission cancel
		ask2 := waitOpenAsk(t, mgr, task.ID, ask1.ID)
		if _, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
			AskID:    ask2.ID,
			Decision: "cancel",
		}, "owner"); err != nil {
			t.Fatalf("ResolveAsk(perm_cancel): %v", err)
		}

		// Step 3: elicitation/create submit_answers
		ask3 := waitOpenAsk(t, mgr, task.ID, ask2.ID)
		if _, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
			AskID:    ask3.ID,
			Decision: "submit_answers",
			Answers:  map[string][]string{"choice": {"safe"}},
		}, "owner"); err != nil {
			t.Fatalf("ResolveAsk(elicit_submit): %v", err)
		}

		// Step 4: elicitation/create cancel
		ask4 := waitOpenAsk(t, mgr, task.ID, ask3.ID)
		if _, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
			AskID:    ask4.ID,
			Decision: "cancel",
		}, "owner"); err != nil {
			t.Fatalf("ResolveAsk(elicit_cancel): %v", err)
		}

		steps := readLogSteps(t, resultLog, 4)
		permSubmitOutcome, _ := steps["perm_submit"]["outcome"].(map[string]any)
		if permSubmitOutcome["outcome"] != "selected" || permSubmitOutcome["optionId"] != "opt_yes" {
			t.Fatalf("expected perm_submit outcome=selected optionId=opt_yes, got %+v", steps["perm_submit"])
		}
		permCancelOutcome, _ := steps["perm_cancel"]["outcome"].(map[string]any)
		if permCancelOutcome["outcome"] != "cancelled" {
			t.Fatalf("expected perm_cancel outcome=cancelled, got %+v", steps["perm_cancel"])
		}
		elicitSubmitContent, _ := steps["elicit_submit"]["content"].(map[string]any)
		if steps["elicit_submit"]["action"] != "accept" || elicitSubmitContent["choice"] != "safe" {
			t.Fatalf("expected elicit_submit action=accept choice=safe, got %+v", steps["elicit_submit"])
		}
		if steps["elicit_cancel"]["action"] != "cancel" {
			t.Fatalf("expected elicit_cancel action=cancel, got %+v", steps["elicit_cancel"])
		}
	})

	// --- Part B: Real CodexDriver (item/tool/requestUserInput submit_answers) ---
	t.Run("RealCodexDriver", func(t *testing.T) {
		tmp := t.TempDir()
		globalDir := filepath.Join(tmp, "global")
		projDir := filepath.Join(tmp, "proj")
		resultLog := filepath.Join(tmp, "codex-results.jsonl")
		if err := os.MkdirAll(filepath.Join(projDir, ".hydra", "bots", "dev-bot"), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		botYAML := "id: dev-bot\nname: Dev Bot\naccepts: [dev.code]\nruntime:\n  cli: codex\n  timeout_sec: 60\nworkspace:\n  mode: readonly\npermissions:\n  cli_permission: default\n  actions:\n    emit_tasks: false\nbudget:\n  max_concurrency: 1\n  max_retries: 0\n"
		_ = os.WriteFile(filepath.Join(projDir, ".hydra", "bots", "dev-bot", "bot.yaml"), []byte(botYAML), 0o600)
		_ = os.WriteFile(filepath.Join(projDir, ".hydra", "bots", "dev-bot", "SOUL.md"), []byte("# Dev"), 0o600)
		_ = os.WriteFile(filepath.Join(projDir, ".hydra", "task-types.yaml"), []byte("version: 1\ntypes:\n  dev.code:\n    description: Dev\n"), 0o600)

		cfg, g := newTestGuard(t, []string{projDir})
		cfg.EnabledCLIs = []string{"agy", "codex"}
		st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			t.Fatalf("OpenStore: %v", err)
		}
		t.Cleanup(func() { _ = st.Close() })

		codexDrv := runtime.NewCodexDriver(runtime.CodexDriverOptions{
			DefaultBinary: os.Args[0],
			Args:          []string{"-test.run=^TestHelperTaskHubInteractionServer$"},
			ExtraEnv: []string{
				"GO_WANT_TASKHUB_INTERACTION_HELPER=codex",
				"HELPER_RESULT_LOG=" + resultLog,
			},
		})
		rtMgr := runtime.NewManager(cfg, nil, []runtime.Driver{codexDrv}, runtime.ManagerCallbacks{})
		t.Cleanup(func() { rtMgr.Shutdown(context.Background()) })

		mgr := NewManager(cfg, g, st, rtMgr, ManagerOptions{
			GlobalDir:           globalDir,
			SchedTick:           20 * time.Millisecond,
			CronTick:            time.Hour,
			JanitorTick:         time.Hour,
			SessionDrainTimeout: -1,
		})
		mgr.RegisterProject(projDir)
		if _, err := mgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: projDir, BotID: "dev-bot"}, "owner"); err != nil {
			t.Fatalf("TrustBot: %v", err)
		}
		mgr.Start(ctx)
		t.Cleanup(func() { mgr.Shutdown() })

		task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "dev.code",
			Title:       "Real Codex interaction mapping",
			ProjectRoot: projDir,
		}, "owner")
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}

		ask1 := waitOpenAsk(t, mgr, task.ID, "")
		if _, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
			AskID:    ask1.ID,
			Decision: "submit_answers",
			Answers:  map[string][]string{"env": {"staging"}},
		}, "owner"); err != nil {
			t.Fatalf("ResolveAsk(codex_submit): %v", err)
		}

		steps := readLogSteps(t, resultLog, 1)
		ansMap, _ := steps["codex_submit"]["answers"].(map[string]any)
		envObj, _ := ansMap["env"].(map[string]any)
		envArr, _ := envObj["answers"].([]any)
		if len(envArr) != 1 || fmt.Sprint(envArr[0]) != "staging" {
			t.Fatalf("expected codex_submit answers.env=[staging], got %+v", steps["codex_submit"])
		}
	})
}

func TestRehydratedNeedsYouRuntimeInteractionWatchdogFires(t *testing.T) {
	ctx := context.Background()
	repo := setupRehydrateBotRepo(t, "", 1, 0, 60)
	globalDir := t.TempDir()
	cfg, g := newTestGuard(t, []string{repo, globalDir})
	st, err := OpenStore(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	rt := newBrokerFakeRuntime()
	opts := ManagerOptions{
		GlobalDir:           globalDir,
		SchedTick:           20 * time.Millisecond,
		CronTick:            time.Hour,
		JanitorTick:         time.Hour,
		SessionDrainTimeout: -1,
		HumanWaitTimeout:    24 * time.Hour,
	}
	mgr1 := NewManager(cfg, g, st, rt, opts)
	if _, err := mgr1.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: repo, BotID: "worker-bot"}, "owner"); err != nil {
		t.Fatal(err)
	}
	mgr1.Start(ctx)

	task, err := mgr1.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "work.item",
		Title:       "Rehydrated paused HumanWaitTimeout test",
		ProjectRoot: repo,
		Fields:      map[string]any{"slot": "rehydrate-watchdog"},
	}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	run := waitForRunBound(t, st, task.ID)

	// Bridge a runtime_interaction ask so the run is paused in TaskStatusNeedsYou.
	rt.emitInteractionRequested(run.AgentType, run.SessionID, protocol.PendingInteraction{
		InteractionID: "int-rehydrate-timeout",
		AgentType:     run.AgentType,
		SessionID:     run.SessionID,
		Kind:          "approval",
		Title:         "Approve before restart",
	})
	det1, err := mgr1.GetTaskDetail(ctx, task.ID)
	if err != nil || det1.Task.Status != TaskStatusNeedsYou {
		t.Fatalf("expected task in needs_you before restart, got detail=%+v err=%v", det1, err)
	}

	mgr1.DetachShutdown()

	// Restart with a short HumanWaitTimeout; rehydrated paused run MUST spawn its
	// HumanWaitTimeout watchdog and populate watchdog metadata before registration.
	opts2 := opts
	opts2.HumanWaitTimeout = 200 * time.Millisecond
	mgr2 := NewManager(cfg, g, st, rt, opts2)
	mgr2.Start(ctx)
	defer mgr2.Shutdown()

	key := runtime.SessionKey{AgentType: run.AgentType, SessionID: run.SessionID}
	mgr2.mu.Lock()
	rc2 := mgr2.runsBySession[key]
	if rc2 == nil {
		mgr2.mu.Unlock()
		t.Fatalf("expected rehydrated run registered in runsBySession")
	}
	if rc2.WatchdogTask.ID != task.ID || rc2.WatchdogRun.ID != run.ID || rc2.TimeoutSec <= 0 {
		mgr2.mu.Unlock()
		t.Fatalf("expected watchdog metadata populated on rehydrated rc, got task=%q run=%q timeout=%d",
			rc2.WatchdogTask.ID, rc2.WatchdogRun.ID, rc2.TimeoutSec)
	}
	if !rc2.WatchdogPaused || rc2.WatchdogGen == 0 {
		mgr2.mu.Unlock()
		t.Fatalf("expected rehydrated paused watchdog active (paused=true, gen>0), got paused=%v gen=%d",
			rc2.WatchdogPaused, rc2.WatchdogGen)
	}
	mgr2.mu.Unlock()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got, gErr := st.GetTask(ctx, task.ID)
		if gErr == nil && got != nil && got.Status == TaskStatusFailed {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	got, _ := st.GetTask(ctx, task.ID)
	t.Fatalf("expected rehydrated needs_you run to time out under HumanWaitTimeout, got status=%q", got.Status)
}

func TestEarlyPauseAndResumeBeforeStartRunTimeoutWatchdog(t *testing.T) {
	ctx := context.Background()
	mgr, _, projDir := setupRuntimeInteractionManager(t, 60, nil)

	task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Early pause+resume before startRunTimeoutWatchdog",
		ProjectRoot: projDir,
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	cli, sid := waitForActiveSession(t, mgr, task.ID)
	key := runtime.SessionKey{AgentType: cli, SessionID: sid}

	// Reset rc to simulate the window right after m.runsBySession[key] = rc and
	// BEFORE launchRun calls startRunTimeoutWatchdog(origCtx, ...).
	origCtx, origCancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer origCancel()

	mgr.mu.Lock()
	rc := mgr.runsBySession[key]
	if rc == nil {
		mgr.mu.Unlock()
		t.Fatalf("expected active rc")
	}
	if rc.CancelTimeout != nil {
		rc.CancelTimeout()
	}
	rc.WatchdogGen = 0
	rc.WatchdogPaused = false
	rc.WatchdogRemaining = 0
	rc.TimeoutSec = 1
	rc.DeadlineUnix = time.Now().Unix() + 1
	rc.CancelTimeout = origCancel
	wTask := rc.WatchdogTask
	wRun := rc.WatchdogRun
	wBot := rc.WatchdogBot
	mgr.mu.Unlock()

	// Early interaction arrives AND resolves before startRunTimeoutWatchdog runs.
	mgr.pauseRunTimeoutWatchdog(rc)
	mgr.resumeRunTimeoutWatchdog(rc)

	mgr.mu.Lock()
	resumedGen := rc.WatchdogGen
	paused := rc.WatchdogPaused
	mgr.mu.Unlock()
	if paused || resumedGen != 2 {
		t.Fatalf("expected resumed watchdog with gen=2 paused=false, got paused=%v gen=%d", paused, resumedGen)
	}

	// Late startRunTimeoutWatchdog with the already-cancelled origCtx MUST NOT clobber gen=2.
	mgr.startRunTimeoutWatchdog(origCtx, wTask, wRun, wBot, rc, 1)

	mgr.mu.Lock()
	afterGen := rc.WatchdogGen
	mgr.mu.Unlock()
	if afterGen != resumedGen {
		t.Fatalf("startRunTimeoutWatchdog clobbered resumed watchdog gen: %d -> %d", resumedGen, afterGen)
	}

	// The resumed watchdog (gen=2) must still fire and fail the task.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		det, dErr := mgr.GetTaskDetail(ctx, task.ID)
		if dErr == nil && det != nil && det.Task.Status == TaskStatusFailed {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	det, _ := mgr.GetTaskDetail(ctx, task.ID)
	t.Fatalf("expected resumed watchdog to fire after late startRunTimeoutWatchdog, got status=%q", det.Task.Status)
}

func TestBackgroundWaiterDefersWhileRuntimeBusyAndDeliversSingleReminder(t *testing.T) {
	ctx := context.Background()
	var adapterRunning atomic.Bool
	adapterRunning.Store(true)

	mgr, rt, projDir := setupRuntimeInteractionManager(t, 60, func(o *ManagerOptions) {
		o.CheckAdapterStillRunning = func(_, _ string) bool {
			return adapterRunning.Load()
		}
		o.BackgroundPollInterval = 10 * time.Millisecond
		o.BackgroundWaitCap = 5 * time.Second
	})

	var reminderCalls atomic.Int32
	rt.onSendPrompt = func(agentType, sid, _, _ string, _ runtime.ConfigPatch) *protocol.RPCError {
		if rt.IsSessionBusy(agentType, sid) {
			return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session is currently running"}
		}
		reminderCalls.Add(1)
		return nil
	}

	task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Background waiter busy race test",
		ProjectRoot: projDir,
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	cli, sid := waitForActiveSession(t, mgr, task.ID)

	// Main turn ends while adapter reports background running -> enters bgWaiter.
	rt.emitTurnFinished(cli, sid, nil)
	time.Sleep(40 * time.Millisecond)

	// Simulate watcher setting rawAdapterStatus="idle" BEFORE FinishBackgroundWakeup finishes
	// an active wakeup-* turn (runtime IsSessionBusy is still true!).
	rt.setSessionBusy(cli, sid, true)
	adapterRunning.Store(false)

	// Wait across several BackgroundPollInterval ticks: bgWaiter MUST stay deferred while rtBusy.
	time.Sleep(80 * time.Millisecond)
	if got := reminderCalls.Load(); got != 0 {
		t.Fatalf("expected 0 reminders while runtime session is still busy, got %d", got)
	}

	// FinishBackgroundWakeup completes the wakeup-* turn and fires onRuntimeTurnFinished + OnAdapterBackgroundIdle.
	rt.setSessionBusy(cli, sid, false)
	rt.emitTurnFinished(cli, sid, nil)
	mgr.OnAdapterBackgroundIdle(cli, sid)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if reminderCalls.Load() == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	time.Sleep(60 * time.Millisecond)

	if got := reminderCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 reminder delivered after FinishBackgroundWakeup, got %d", got)
	}
	det, err := mgr.GetTaskDetail(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTaskDetail: %v", err)
	}
	if det.Task.Status != TaskStatusRunning {
		t.Fatalf("expected task to remain running after single reminder, got %q", det.Task.Status)
	}
}

func TestFastReminderTurnCompletionNotSwallowedAndBusyFallback(t *testing.T) {
	ctx := context.Background()

	t.Run("FastReminderTurnFinishesDuringSendPrompt", func(t *testing.T) {
		mgr, rt, projDir := setupRuntimeInteractionManager(t, 60, nil)
		rt.onSendPrompt = func(agentType, sid, _, _ string, _ runtime.ConfigPatch) *protocol.RPCError {
			// Simulate an ultra-fast reminder turn that completes BEFORE SendPrompt returns.
			rt.emitTurnFinished(agentType, sid, nil)
			return nil
		}

		task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "dev.code",
			Title:       "Fast reminder turn completion test",
			ProjectRoot: projDir,
		}, "owner")
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		cli, sid := waitForActiveSession(t, mgr, task.ID)

		rt.emitTurnFinished(cli, sid, nil)

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			det, dErr := mgr.GetTaskDetail(ctx, task.ID)
			if dErr == nil && det != nil && det.Task.Status == TaskStatusFailed {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		det, _ := mgr.GetTaskDetail(ctx, task.ID)
		t.Fatalf("expected fast reminder turn completion to finalize failed task (not swallowed), got status=%q", det.Task.Status)
	})

	t.Run("ErrSessionBusyRevertsReminderSent", func(t *testing.T) {
		mgr, rt, projDir := setupRuntimeInteractionManager(t, 60, nil)
		var attempt atomic.Int32
		rt.onSendPrompt = func(_, _, _, _ string, _ runtime.ConfigPatch) *protocol.RPCError {
			if attempt.Add(1) == 1 {
				return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session is currently running"}
			}
			return nil
		}

		task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "dev.code",
			Title:       "ErrSessionBusy reminder retry test",
			ProjectRoot: projDir,
		}, "owner")
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		cli, sid := waitForActiveSession(t, mgr, task.ID)
		key := runtime.SessionKey{AgentType: cli, SessionID: sid}

		// First turn end hits ErrSessionBusy -> ReminderSent must revert to false.
		rt.emitTurnFinished(cli, sid, nil)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			mgr.mu.Lock()
			rc := mgr.runsBySession[key]
			sent := rc != nil && rc.ReminderSent
			mgr.mu.Unlock()
			if attempt.Load() >= 1 && !sent {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if attempt.Load() != 1 {
			t.Fatalf("expected 1 failed busy SendPrompt attempt, got %d", attempt.Load())
		}

		// Next turn end (from the active turn completing) MUST deliver the reminder and keep task running.
		rt.emitTurnFinished(cli, sid, nil)
		deadline = time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if attempt.Load() == 2 {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if attempt.Load() != 2 {
			t.Fatalf("expected second reminder SendPrompt after ErrSessionBusy revert, got %d", attempt.Load())
		}
		det, err := mgr.GetTaskDetail(ctx, task.ID)
		if err != nil || det.Task.Status != TaskStatusRunning {
			t.Fatalf("expected task to remain running after reminder delivery, got detail=%+v err=%v", det, err)
		}
	})
}

func TestFailOrphanedNeedsYouTaskCancelsStagedChildrenAndNotifiesDependents(t *testing.T) {
	ctx := context.Background()
	mgr, rt, projDir := setupRuntimeInteractionManager(t, 60, nil)

	parent, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Parent orphaned needs_you task",
		ProjectRoot: projDir,
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask parent: %v", err)
	}
	cli, sid := waitForActiveSession(t, mgr, parent.ID)
	key := runtime.SessionKey{AgentType: cli, SessionID: sid}

	// Create a staged child owned by parent and a queued dependent task waiting on parent.
	stagedChild, err := mgr.store.CreateTask(ctx, Task{
		ID:          "tsk-staged-orphan-child",
		ProjectRoot: projDir,
		Type:        "dev.code",
		Title:       "Staged child of orphaned parent",
		Status:      TaskStatusStaged,
		ParentID:    parent.ID,
		RootID:      parent.RootID,
		CreatedBy:   "dev-bot",
	})
	if err != nil {
		t.Fatalf("CreateTask stagedChild: %v", err)
	}
	dependent, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Dependent waiting on parent",
		ProjectRoot: projDir,
		DependsOn:   []string{parent.ID},
		DependsMode: "chain",
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask dependent: %v", err)
	}

	// Transition parent into needs_you via runtime_interaction, then simulate dead run + gone interaction.
	rt.emitInteractionRequested(cli, sid, protocol.PendingInteraction{
		InteractionID: "int-orphan-cleanup",
		AgentType:     cli,
		SessionID:     sid,
		Kind:          "approval",
		Title:         "Approval before crash",
	})
	mgr.mu.Lock()
	rc := mgr.runsBySession[key]
	delete(mgr.runsByID, rc.RunID)
	delete(mgr.runsBySession, key)
	rc.State = runStateClosed
	mgr.mu.Unlock()
	rt.mu.Lock()
	delete(rt.pendingInteractions[key], "int-orphan-cleanup")
	rt.mu.Unlock()

	mgr.ReconcilePendingRuntimeAsks(ctx)

	gotParent, err := mgr.store.GetTask(ctx, parent.ID)
	if err != nil || gotParent.Status != TaskStatusFailed {
		t.Fatalf("expected parent failed, got %+v err=%v", gotParent, err)
	}
	gotChild, err := mgr.store.GetTask(ctx, stagedChild.ID)
	if err != nil || gotChild.Status != TaskStatusCancelled {
		t.Fatalf("expected staged child cancelled on orphaned parent failure, got %+v err=%v", gotChild, err)
	}
	depDetail, err := mgr.GetTaskDetail(ctx, dependent.ID)
	if err != nil {
		t.Fatalf("GetTaskDetail dependent: %v", err)
	}
	foundBlocked := false
	for _, ev := range depDetail.Events {
		if ev.Kind == "lifecycle" && strings.Contains(ev.Summary, "Blocked: upstream chain task") {
			foundBlocked = true
			break
		}
	}
	if !foundBlocked {
		t.Fatalf("expected dependent task to receive blocked lifecycle event, got events=%+v", depDetail.Events)
	}
}

func TestBackgroundWaiterYieldsOnTurnFinishedSeqAndCapReachedWhileBusy(t *testing.T) {
	ctx := context.Background()

	t.Run("InterleavingA_PostUnlockCallbackWindow", func(t *testing.T) {
		var adapterRunning atomic.Bool
		adapterRunning.Store(true)

		mgr, rt, projDir := setupRuntimeInteractionManager(t, 60, func(o *ManagerOptions) {
			o.CheckAdapterStillRunning = func(_, _ string) bool {
				return adapterRunning.Load()
			}
			o.BackgroundPollInterval = 10 * time.Millisecond
			o.BackgroundWaitCap = 5 * time.Second
		})

		var reminderCalls atomic.Int32
		rt.onSendPrompt = func(agentType, sid, _, _ string, _ runtime.ConfigPatch) *protocol.RPCError {
			if rt.IsSessionBusy(agentType, sid) {
				return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session is currently running"}
			}
			reminderCalls.Add(1)
			return nil
		}

		task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "dev.code",
			Title:       "Background waiter post-unlock callback window test",
			ProjectRoot: projDir,
		}, "owner")
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		cli, sid := waitForActiveSession(t, mgr, task.ID)

		// Foreground turn 1 ends while background work is active -> arms bgWaiter with initialTurnSeq=1.
		rt.emitTurnFinished(cli, sid, nil)
		time.Sleep(35 * time.Millisecond)

		// Background output promotes a reactive wakeup-* turn, then settles on disk.
		rt.setSessionBusy(cli, sid, true)
		adapterRunning.Store(false)

		// Simulate runtime.Manager.handleTurnFinished unlocking m.mu (IsSessionBusy=false,
		// turnFinishedSeq incremented to 2) BEFORE turnFinishedListeners (onRuntimeTurnFinished) runs.
		rt.setSessionBusy(cli, sid, false)
		rt.bumpTurnFinishedSeq(cli, sid)

		// Exercise both ticker.C (> BackgroundPollInterval) and wakeCh during the pre-listener window.
		mgr.OnAdapterBackgroundIdle(cli, sid)
		time.Sleep(60 * time.Millisecond)

		if got := reminderCalls.Load(); got != 0 {
			t.Fatalf("expected bgWaiter to yield when TurnFinishedSeq advanced, got %d reminder calls", got)
		}

		// Now handleTurnFinished reaches turnFinishedListeners -> onRuntimeTurnFinished runs for wakeup-*.
		rt.notifyTurnFinishedListeners(cli, sid, nil)

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if reminderCalls.Load() == 1 {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)

		if got := reminderCalls.Load(); got != 1 {
			t.Fatalf("expected exactly 1 reminder delivered by onRuntimeTurnFinished, got %d", got)
		}
		det, err := mgr.GetTaskDetail(ctx, task.ID)
		if err != nil {
			t.Fatalf("GetTaskDetail: %v", err)
		}
		if det.Task.Status != TaskStatusRunning {
			t.Fatalf("expected task to remain running (not prematurely failed), got %q", det.Task.Status)
		}
	})

	t.Run("InterleavingB_CapReachedWhileRuntimeBusy", func(t *testing.T) {
		var adapterRunning atomic.Bool
		adapterRunning.Store(true)

		mgr, rt, projDir := setupRuntimeInteractionManager(t, 60, func(o *ManagerOptions) {
			o.CheckAdapterStillRunning = func(_, _ string) bool {
				return adapterRunning.Load()
			}
			o.BackgroundPollInterval = 10 * time.Millisecond
			o.BackgroundWaitCap = 40 * time.Millisecond
		})

		var reminderCalls atomic.Int32
		rt.onSendPrompt = func(agentType, sid, _, _ string, _ runtime.ConfigPatch) *protocol.RPCError {
			if rt.IsSessionBusy(agentType, sid) {
				return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session is currently running"}
			}
			reminderCalls.Add(1)
			return nil
		}

		task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
			Type:        "dev.code",
			Title:       "Background waiter capReached while runtime busy test",
			ProjectRoot: projDir,
		}, "owner")
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		cli, sid := waitForActiveSession(t, mgr, task.ID)
		key := runtime.SessionKey{AgentType: cli, SessionID: sid}

		// Foreground turn 1 ends while background work is active -> arms bgWaiter with 40ms cap.
		rt.emitTurnFinished(cli, sid, nil)
		// Reactive wakeup-* turn becomes active in runtime before capTimer fires.
		rt.setSessionBusy(cli, sid, true)

		// Wait past BackgroundWaitCap while rtBusy == true.
		time.Sleep(100 * time.Millisecond)

		if got := reminderCalls.Load(); got != 0 {
			t.Fatalf("expected 0 reminder calls when capReached fired while rtBusy=true, got %d", got)
		}
		mgr.mu.Lock()
		rc := mgr.runsBySession[key]
		reminderSent := rc != nil && rc.ReminderSent
		bgWaiting := rc != nil && rc.BackgroundWaiting
		mgr.mu.Unlock()
		if reminderSent {
			t.Fatalf("expected ReminderSent=false when bgWaiter yielded on capReached while rtBusy=true")
		}
		if bgWaiting {
			t.Fatalf("expected BackgroundWaiting=false after bgWaiter exited on capReached while rtBusy=true")
		}

		// Active runtime turn completes -> onRuntimeTurnFinished delivers the single reminder cleanly.
		adapterRunning.Store(false)
		rt.setSessionBusy(cli, sid, false)
		rt.emitTurnFinished(cli, sid, nil)

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if reminderCalls.Load() == 1 {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)

		if got := reminderCalls.Load(); got != 1 {
			t.Fatalf("expected exactly 1 reminder after active runtime turn finished, got %d", got)
		}
		det, err := mgr.GetTaskDetail(ctx, task.ID)
		if err != nil {
			t.Fatalf("GetTaskDetail: %v", err)
		}
		if det.Task.Status != TaskStatusRunning {
			t.Fatalf("expected task to remain running after reminder, got %q", det.Task.Status)
		}
	})
}

func TestCreateSessionEarlyInteractionReconciledWithoutLoss(t *testing.T) {
	ctx := context.Background()
	mgr, rt, projDir := setupRuntimeInteractionManager(t, 60, nil)

	// Emit a runtime interaction synchronously BEFORE CreateSession returns (while
	// mgr.runsBySession[sKey] is still nil). Without post-bind reconciliation, this
	// interaction would be dropped and the Bot run would hang until timeout.
	rt.mu.Lock()
	rt.onCreateSync = func(sid, agentType, _, _ string, _ runtime.ConfigPatch) {
		rt.emitInteractionRequested(agentType, sid, protocol.PendingInteraction{
			InteractionID: "int-early-1",
			Kind:          "question",
			Title:         "Early startup question",
			Summary:       "Choose target environment",
		})
	}
	rt.mu.Unlock()

	task, err := mgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "dev.code",
		Title:       "Early interaction before CreateSession return",
		ProjectRoot: projDir,
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	var ask protocol.TaskAskItem
	var sKey runtime.SessionKey
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		det, err := mgr.GetTaskDetail(ctx, task.ID)
		if err == nil && det != nil && det.Task.Status == TaskStatusNeedsYou && len(det.Runs) > 0 && det.Runs[0].SessionID != "" {
			var openAsk protocol.TaskAskItem
			for _, a := range det.Asks {
				if a.Status == AskStatusOpen && a.Kind == AskKindRuntimeInteraction {
					openAsk = a
					break
				}
			}
			candKey := runtime.SessionKey{AgentType: det.Runs[0].AgentType, SessionID: det.Runs[0].SessionID}
			mgr.mu.Lock()
			rc := mgr.runsBySession[candKey]
			paused := rc != nil && rc.WatchdogPaused
			mgr.mu.Unlock()
			if openAsk.ID != "" && paused {
				ask = openAsk
				sKey = candKey
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if ask.ID == "" {
		t.Fatalf("timed out waiting for reconciled open runtime_interaction ask with paused watchdog on task %s", task.ID)
	}
	if cid, _ := ask.Context["interaction_id"].(string); cid != "int-early-1" {
		t.Fatalf("expected interaction_id=int-early-1, got %q", cid)
	}

	// Duplicate reconciliation must not create a second ask.
	mgr.reconcilePendingRuntimeInteractions(sKey)
	det2, err := mgr.GetTaskDetail(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTaskDetail after second reconcile: %v", err)
	}
	openCount := 0
	for _, a := range det2.Asks {
		if a.Status == AskStatusOpen && a.Kind == AskKindRuntimeInteraction {
			openCount++
		}
	}
	if openCount != 1 {
		t.Fatalf("expected exactly 1 open runtime_interaction ask after idempotent reconcile, got %d", openCount)
	}

	// Resolving the ask must resume the task cleanly back to running.
	if _, err := mgr.ResolveAsk(ctx, protocol.ResolveTaskAskRequest{
		AskID:    ask.ID,
		Decision: "submit_answers",
		Answers:  map[string][]string{"env": {"staging"}},
	}, "owner"); err != nil {
		t.Fatalf("ResolveAsk: %v", err)
	}
	det3, err := mgr.GetTaskDetail(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTaskDetail after resolve: %v", err)
	}
	if det3.Task.Status != TaskStatusRunning {
		t.Fatalf("expected task status running after ResolveAsk, got %q", det3.Task.Status)
	}
}
