package taskhub

import (
	"context"
	"os"
	"path/filepath"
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
		len(gotResponses[1].Answers["env"]) != 1 || gotResponses[1].Answers["env"][0] != "staging" ||
		gotResponses[1].CustomTexts["notes"] != "rollout gradually" {
		t.Fatalf("expected answers/custom_texts forwarded to RespondInteraction, got %+v", gotResponses)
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
