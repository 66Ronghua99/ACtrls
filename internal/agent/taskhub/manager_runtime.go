package taskhub

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

// --- Runtime Event Listeners, Background Idle Handoff & Bot Interaction Bridge ---

// OnAdapterBackgroundIdle wakes any deferred premature-idle reminder waiter for (agentType, sessionID)
// when watcher observes that an out-of-band background runner (e.g. agy) has settled out of RUNNING.
func (m *Manager) OnAdapterBackgroundIdle(agentType, sessionID string) {
	if m == nil {
		return
	}
	key := runtime.SessionKey{AgentType: strings.TrimSpace(agentType), SessionID: strings.TrimSpace(sessionID)}
	m.mu.Lock()
	ch := m.bgIdleWaiters[key]
	m.mu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (m *Manager) resolveRuntimeInteractionAskLocked(
	ctx context.Context,
	ask *TaskAsk,
	req protocol.ResolveTaskAskRequest,
	resolvedBy string,
) (*Task, error) {
	// Idempotent handling when already resolved/expired (e.g. concurrent double-submit
	// or already answered directly in SessionChatView).
	if ask.Status != AskStatusOpen {
		task, err := m.store.GetTask(ctx, ask.TaskID)
		if err != nil {
			return nil, mapStoreErr(err)
		}
		return task, nil
	}

	interactionID, _ := ask.Context["interaction_id"].(string)
	agentType, _ := ask.Context["agent_type"].(string)
	sessionID, _ := ask.Context["session_id"].(string)
	interactionID = strings.TrimSpace(interactionID)
	agentType = strings.TrimSpace(agentType)
	sessionID = strings.TrimSpace(sessionID)

	resp := runtime.InteractionResponse{
		InteractionID: interactionID,
		Answers:       req.Answers,
		CustomTexts:   req.CustomTexts,
	}
	optID := strings.TrimSpace(req.OptionID)
	dec := strings.TrimSpace(req.Decision)
	decLower := strings.ToLower(dec)
	switch {
	case optID != "":
		resp.Decision = optID
	case decLower == "cancel" || decLower == "cancelled" || decLower == "canceled" ||
		decLower == "decline" || decLower == "declined" || decLower == "reject" || decLower == "rejected":
		resp.Decision = dec
	case decLower == "submit_answers" || len(req.Answers) > 0 || len(req.CustomTexts) > 0:
		resp.Decision = ""
	default:
		resp.Decision = dec
	}

	m.mu.Lock()
	m.resolvingRuntimeAsks[ask.ID] = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.resolvingRuntimeAsks, ask.ID)
		m.mu.Unlock()
	}()

	alreadyGone := false
	if m.rt != nil && interactionID != "" && agentType != "" && sessionID != "" {
		if rpcErr := m.rt.RespondInteraction(ctx, agentType, sessionID, resp); rpcErr != nil {
			if rpcErr.Code == protocol.ErrNotFound {
				alreadyGone = true
			} else {
				// Transient runtime error: keep ask open so Owner can retry.
				return nil, rpcErr
			}
		}
	} else {
		alreadyGone = true
	}

	m.mu.Lock()
	rc := m.runsByID[ask.RunID]
	runActive := rc != nil && rc.State == runStateActive
	m.mu.Unlock()

	if alreadyGone && !runActive {
		_ = m.store.ExpireAsk(ctx, ask.ID)
	} else {
		resMap := map[string]any{
			"decision": dec,
		}
		if req.Note != "" {
			resMap["note"] = req.Note
		}
		if optID != "" {
			resMap["option_id"] = optID
		}
		if len(req.Answers) > 0 {
			resMap["answers"] = req.Answers
		}
		if len(req.CustomTexts) > 0 {
			resMap["custom_texts"] = req.CustomTexts
		}
		if alreadyGone {
			resMap["already_resolved"] = true
		}
		if _, err := m.store.ResolveAsk(ctx, ask.ID, resolvedBy, resMap); err != nil && !errors.Is(err, ErrNotFound) {
			return nil, mapStoreErr(err)
		}
	}

	_, _ = m.store.AppendEvent(ctx, TaskEvent{
		TaskID:  ask.TaskID,
		RunID:   ask.RunID,
		Kind:    "ask",
		Summary: fmt.Sprintf("Owner resolved %s: %s", ask.Kind, firstNonEmptyStr(optID, dec, "answered")),
		Detail: map[string]any{
			"interaction_id": interactionID,
			"decision":       dec,
			"option_id":      optID,
		},
	})

	if runActive {
		if !m.hasOtherOpenAsks(ctx, ask.TaskID, ask.ID) {
			m.resumeRunTimeoutWatchdog(rc)
			if curTask, tErr := m.store.GetTask(ctx, ask.TaskID); tErr == nil && curTask != nil && curTask.Status == TaskStatusNeedsYou {
				_ = m.store.UpdateTaskStatus(ctx, ask.TaskID, TaskStatusRunning)
			}
		}
	} else if alreadyGone {
		if !m.hasOtherOpenAsks(ctx, ask.TaskID, ask.ID) {
			if curTask, tErr := m.store.GetTask(ctx, ask.TaskID); tErr == nil && curTask != nil && curTask.Status == TaskStatusNeedsYou {
				m.failOrphanedNeedsYouTask(ctx, *curTask, "runtime interaction expired after Bot run ended")
			}
		}
	}

	updated, err := m.store.GetTask(ctx, ask.TaskID)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	if updated != nil {
		m.emitTaskUpdated(*updated)
	}
	return updated, nil
}

func (m *Manager) hasOtherOpenAsks(ctx context.Context, taskID, excludeAskID string) bool {
	asks, err := m.store.ListAsksByTask(ctx, taskID)
	if err != nil {
		return false
	}
	for _, a := range asks {
		if a.Status == AskStatusOpen && a.ID != excludeAskID {
			return true
		}
	}
	return false
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// --- Runtime Listeners ---

func (m *Manager) onRuntimeActivity(key runtime.SessionKey, act protocol.LiveActivity) {
	m.mu.Lock()
	if m.shuttingDown {
		m.mu.Unlock()
		return
	}
	rc := m.runsBySession[key]
	if rc == nil || rc.State != runStateActive {
		m.mu.Unlock()
		return
	}
	label := strings.TrimSpace(act.Label)
	if label == "" || act.Phase == "idle" || act.Phase == "thinking" {
		m.mu.Unlock()
		return
	}
	dedupKey := act.Phase + "|" + label
	if rc.LastActivityKey == dedupKey {
		m.mu.Unlock()
		return
	}
	rc.LastActivityKey = dedupKey
	taskID := rc.TaskID
	runID := rc.RunID
	m.mu.Unlock()

	kind := "tool"
	lower := strings.ToLower(act.Phase + " " + label)
	if strings.Contains(lower, "command") || strings.Contains(lower, "bash") || strings.Contains(lower, "shell") {
		kind = "command"
	} else if strings.Contains(lower, "edit") || strings.Contains(lower, "write") || strings.Contains(lower, "file") {
		kind = "file"
	}
	ev, err := m.store.AppendEvent(m.baseCtx, TaskEvent{
		TaskID:  taskID,
		RunID:   runID,
		Kind:    kind,
		Summary: label,
		Detail:  map[string]any{"phase": act.Phase},
	})
	if err == nil && ev != nil {
		m.emitEvent(protocol.EventTaskEventAppended, ev)
	}
}

func (m *Manager) reconcilePendingRuntimeInteractions(key runtime.SessionKey) {
	lister, ok := m.rt.(PendingInteractionLister)
	if !ok || lister == nil {
		return
	}
	for _, item := range lister.PendingInteractions(key.AgentType, key.SessionID) {
		m.onRuntimeInteractionRequested(key, item)
	}
}

func (m *Manager) onRuntimeInteractionRequested(key runtime.SessionKey, item protocol.PendingInteraction) {
	m.mu.Lock()
	if m.shuttingDown {
		m.mu.Unlock()
		return
	}
	rc := m.runsBySession[key]
	if rc == nil || rc.State != runStateActive {
		m.mu.Unlock()
		return
	}
	taskID := rc.TaskID
	runID := rc.RunID
	m.wg.Add(1)
	m.mu.Unlock()
	defer m.wg.Done()

	interactionID := strings.TrimSpace(item.InteractionID)
	if interactionID != "" {
		unlockInt := m.lockAsk("interaction:" + taskID + ":" + interactionID)
		defer unlockInt()
		// Re-check runtime state inside the per-interaction lock: if the interaction was
		// already answered/cancelled concurrently (e.g. via SessionChatView or CancelTurn),
		// do not create an orphaned open ask or pause the watchdog.
		if m.rt != nil && !m.rt.HasPendingInteraction(key.AgentType, key.SessionID, interactionID) {
			return
		}
		// Idempotent dedup: if an open runtime_interaction ask with the same deterministic
		// interaction_id already exists (e.g. broker hot-reload replay), skip duplicate creation.
		if existing, err := m.store.ListAsksByTask(m.baseCtx, taskID); err == nil {
			for _, a := range existing {
				if a.Status == AskStatusOpen && a.Kind == AskKindRuntimeInteraction {
					if cid, _ := a.Context["interaction_id"].(string); strings.TrimSpace(cid) == interactionID {
						return
					}
				}
			}
		}
	}

	prompt := firstNonEmptyStr(item.Title, item.Summary, "Agent requires input")
	ask, askErr := m.store.CreateAsk(m.baseCtx, TaskAsk{
		TaskID: taskID,
		RunID:  runID,
		Kind:   AskKindRuntimeInteraction,
		Prompt: prompt,
		Context: map[string]any{
			"interaction_id": interactionID,
			"agent_type":     key.AgentType,
			"session_id":     key.SessionID,
			"interaction":    item,
		},
	})
	if askErr != nil {
		return
	}

	if curTask, tErr := m.store.GetTask(m.baseCtx, taskID); tErr == nil && curTask != nil && curTask.Status == TaskStatusRunning {
		_ = m.store.UpdateTaskStatus(m.baseCtx, taskID, TaskStatusNeedsYou)
	}
	m.pauseRunTimeoutWatchdog(rc)

	title := strings.TrimSpace(item.Title)
	if title == "" {
		title = "CLI permission approval"
	}
	summary := "Waiting for session approval: " + title
	if item.Kind == "question" {
		summary = "Waiting for session input: " + title
	}
	ev, err := m.store.AppendEvent(m.baseCtx, TaskEvent{
		TaskID:  taskID,
		RunID:   runID,
		Kind:    "ask",
		Summary: summary,
		Detail: map[string]any{
			"ask_id":         ask.ID,
			"interaction_id": interactionID,
			"kind":           item.Kind,
			"title":          title,
		},
	})
	if err == nil && ev != nil {
		m.emitEvent(protocol.EventTaskEventAppended, ev)
	}

	if updated, uErr := m.store.GetTask(m.baseCtx, taskID); uErr == nil && updated != nil {
		m.emitAskOpened(*updated, *ask, true)
		m.emitTaskUpdated(*updated)
	}
}

func (m *Manager) onRuntimeInteractionResolved(key runtime.SessionKey, interactionID string) {
	interactionID = strings.TrimSpace(interactionID)
	if interactionID == "" {
		return
	}
	m.mu.Lock()
	if m.shuttingDown {
		m.mu.Unlock()
		return
	}
	rc := m.runsBySession[key]
	if rc == nil || rc.State != runStateActive {
		m.mu.Unlock()
		return
	}
	taskID := rc.TaskID
	runID := rc.RunID
	m.wg.Add(1)
	m.mu.Unlock()
	defer m.wg.Done()

	// Serialize with any concurrent onRuntimeInteractionRequested for the same
	// (taskID, interactionID) before reading open asks, then release before taking
	// any per-ask lock to prevent lock-order cycles with ResolveAsk.
	unlockInt := m.lockAsk("interaction:" + taskID + ":" + interactionID)
	asks, err := m.store.ListAsksByTask(m.baseCtx, taskID)
	unlockInt()
	if err != nil {
		return
	}
	resolvedAny := false
	for _, a := range asks {
		if a.Status != AskStatusOpen || a.Kind != AskKindRuntimeInteraction {
			continue
		}
		cid, _ := a.Context["interaction_id"].(string)
		if strings.TrimSpace(cid) != interactionID {
			continue
		}
		m.mu.Lock()
		inFlight := m.resolvingRuntimeAsks[a.ID]
		m.mu.Unlock()
		if inFlight {
			continue
		}
		unlock := m.lockAsk(a.ID)
		m.mu.Lock()
		inFlight = m.resolvingRuntimeAsks[a.ID]
		m.mu.Unlock()
		if inFlight {
			unlock()
			continue
		}
		_, rErr := m.store.ResolveAsk(m.baseCtx, a.ID, "session_chat", map[string]any{
			"decision":       "resolved_in_session_chat",
			"interaction_id": interactionID,
		})
		unlock()
		if rErr == nil {
			resolvedAny = true
			ev, evErr := m.store.AppendEvent(m.baseCtx, TaskEvent{
				TaskID:  taskID,
				RunID:   runID,
				Kind:    "ask",
				Summary: "Runtime interaction resolved in session chat",
				Detail: map[string]any{
					"ask_id":         a.ID,
					"interaction_id": interactionID,
				},
			})
			if evErr == nil && ev != nil {
				m.emitEvent(protocol.EventTaskEventAppended, ev)
			}
		}
	}
	if !resolvedAny {
		return
	}
	if !m.hasOtherOpenAsks(m.baseCtx, taskID, "") {
		m.resumeRunTimeoutWatchdog(rc)
		if curTask, tErr := m.store.GetTask(m.baseCtx, taskID); tErr == nil && curTask != nil && curTask.Status == TaskStatusNeedsYou {
			_ = m.store.UpdateTaskStatus(m.baseCtx, taskID, TaskStatusRunning)
		}
	}
	if updated, uErr := m.store.GetTask(m.baseCtx, taskID); uErr == nil && updated != nil {
		m.emitTaskUpdated(*updated)
	}
}

// ReconcilePendingRuntimeAsks expires any open runtime_interaction asks whose
// underlying runtime interaction no longer exists after startup rehydration and
// broker replay.
func (m *Manager) ReconcilePendingRuntimeAsks(ctx context.Context) {
	if m == nil || m.store == nil {
		return
	}
	if ctx == nil {
		ctx = m.baseCtx
	}
	openAsks, err := m.store.ListOpenAsks(ctx, "")
	if err != nil || len(openAsks) == 0 {
		return
	}
	affectedTasks := make(map[string]bool)
	for _, a := range openAsks {
		if a.Kind != AskKindRuntimeInteraction {
			continue
		}
		interactionID, _ := a.Context["interaction_id"].(string)
		agentType, _ := a.Context["agent_type"].(string)
		sessionID, _ := a.Context["session_id"].(string)
		stillPending := m.rt != nil &&
			strings.TrimSpace(interactionID) != "" &&
			strings.TrimSpace(agentType) != "" &&
			strings.TrimSpace(sessionID) != "" &&
			m.rt.HasPendingInteraction(agentType, sessionID, interactionID)
		if stillPending {
			continue
		}
		if err := m.store.ExpireAsk(ctx, a.ID); err == nil {
			affectedTasks[a.TaskID] = true
		}
	}
	for taskID := range affectedTasks {
		task, tErr := m.store.GetTask(ctx, taskID)
		if tErr != nil || task == nil {
			continue
		}
		if task.Status == TaskStatusNeedsYou && !m.hasOtherOpenAsks(ctx, taskID, "") {
			m.mu.Lock()
			rc := m.runsByID[task.ActiveRunID]
			active := rc != nil && rc.State == runStateActive
			m.mu.Unlock()
			if active {
				m.resumeRunTimeoutWatchdog(rc)
				_ = m.store.UpdateTaskStatus(ctx, taskID, TaskStatusRunning)
			} else {
				m.failOrphanedNeedsYouTask(ctx, *task, "runtime interaction expired after Bot run ended")
			}
		}
		if updated, uErr := m.store.GetTask(ctx, taskID); uErr == nil && updated != nil {
			m.emitTaskUpdated(*updated)
		}
	}
}

func (m *Manager) failOrphanedNeedsYouTask(ctx context.Context, task Task, reason string) {
	if task.ActiveRunID != "" {
		_ = m.store.FinishRun(ctx, task.ActiveRunID, RunStatusInterrupted, reason)
	}
	changed, err := m.store.FailOrphanedNeedsYouTask(ctx, task.ID, reason)
	if err != nil || !changed {
		return
	}
	_ = m.store.CancelStagedChildren(ctx, task.ID)
	ev, evErr := m.store.AppendEvent(ctx, TaskEvent{
		TaskID:  task.ID,
		RunID:   task.ActiveRunID,
		Kind:    "lifecycle",
		Summary: reason,
	})
	if evErr == nil && ev != nil {
		m.emitEvent(protocol.EventTaskEventAppended, ev)
	}
	m.notifyChainDependentsBlocked(ctx, task, "failed")
	m.triggerSchedule()
}

func (m *Manager) onRuntimePermissionDecision(key runtime.SessionKey, dec runtime.PermissionDecision) {
	m.mu.Lock()
	if m.shuttingDown {
		m.mu.Unlock()
		return
	}
	rc := m.runsBySession[key]
	if rc == nil || rc.State != runStateActive {
		m.mu.Unlock()
		return
	}
	taskID := rc.TaskID
	runID := rc.RunID
	m.mu.Unlock()

	title := strings.TrimSpace(dec.ToolTitle)
	if title == "" {
		title = strings.TrimSpace(dec.ToolKind)
	}
	if title == "" {
		title = "tool permission"
	}
	summary := fmt.Sprintf("Permission %s: %s", dec.Verdict, truncateUTF8(title, 120))
	if dec.Reason != "" {
		summary += fmt.Sprintf(" (%s)", dec.Reason)
	}
	ev, err := m.store.AppendEvent(m.baseCtx, TaskEvent{
		TaskID:  taskID,
		RunID:   runID,
		Kind:    "permission.decision",
		Summary: summary,
		Detail: map[string]any{
			"tool_title": dec.ToolTitle,
			"tool_kind":  dec.ToolKind,
			"verdict":    dec.Verdict,
			"option_id":  dec.OptionID,
			"reason":     dec.Reason,
		},
	})
	if err == nil && ev != nil {
		m.emitEvent(protocol.EventTaskEventAppended, ev)
	}
}

func (m *Manager) onRuntimeTurnFinished(key runtime.SessionKey, turnErr error) {
	m.mu.Lock()
	if m.shuttingDown {
		m.mu.Unlock()
		return
	}
	if ds := m.drainingSessions[key]; ds != nil {
		delete(m.drainingSessions, key)
		m.mu.Unlock()
		ds.signal()
		return
	}
	rc := m.runsBySession[key]
	if rc == nil || rc.State != runStateActive {
		m.mu.Unlock()
		return
	}
	taskID := rc.TaskID
	runID := rc.RunID
	botID := rc.BotID
	attempt := rc.Attempt
	cli := rc.CLI
	sessID := rc.SessionID
	workDir := rc.WorkDir
	tokenFile := rc.TokenFile
	m.wg.Add(1)
	m.mu.Unlock()
	defer m.wg.Done()

	if m.isReadOnly() || m.isShuttingDown() {
		return
	}
	task, err := m.store.GetTask(m.baseCtx, taskID)
	if err != nil || task.Status != TaskStatusRunning {
		return
	}
	if turnErr != nil {
		if m.isShuttingDown() {
			return
		}
		_, bot, _, _ := m.resolveBotForTask(m.baseCtx, task.ProjectRoot, task.Type, botID)
		var bSpec BotSpec
		if bot != nil {
			bSpec = *bot
		}
		errMsg := "runtime turn error: " + turnErr.Error()
		// Keep the runtime session warm when auto-retry will attempt an in-place resume via the scheduler.
		m.failRunAndMaybeRetryWithStatus(m.baseCtx, *task, TaskRun{ID: runID, TaskID: taskID, BotID: botID, Attempt: attempt}, bSpec, RunStatusInterrupted, false, errMsg)
		return
	}

	// Inspect structured TurnOutcome when available: abnormal outcomes (error/interrupted/truncated)
	// fail/retry immediately with the structured reason instead of sending a premature-idle Reminder.
	isWakeupTurn := false
	if m.rt != nil {
		if ol, ok := m.rt.(interface {
			LastTurnOutcome(agentType, sessionID string) (protocol.TurnOutcome, bool)
		}); ok {
			if outcome, hasOutcome := ol.LastTurnOutcome(key.AgentType, key.SessionID); hasOutcome {
				isWakeupTurn = strings.HasPrefix(outcome.TurnID, "wakeup-")
				switch outcome.State {
				case "error", "interrupted", "truncated":
					if m.isShuttingDown() {
						return
					}
					_, bot, _, _ := m.resolveBotForTask(m.baseCtx, task.ProjectRoot, task.Type, botID)
					var bSpec BotSpec
					if bot != nil {
						bSpec = *bot
					}
					reason := strings.TrimSpace(outcome.Error)
					if reason == "" {
						reason = strings.TrimSpace(outcome.StopReason)
					}
					if reason == "" {
						reason = fmt.Sprintf("runtime turn ended with state %q", outcome.State)
					}
					m.failRunAndMaybeRetryWithStatus(m.baseCtx, *task, TaskRun{ID: runID, TaskID: taskID, BotID: botID, Attempt: attempt}, bSpec, RunStatusInterrupted, false, "runtime turn "+outcome.State+": "+reason)
					return
				case "cancelled":
					return
				}
			}
		}
	}

	// For CLIs with out-of-band background execution (e.g. agy background commands/subagents),
	// defer the premature-idle Reminder until the adapter leaves its background RUNNING state.
	if m.opts.CheckAdapterStillRunning != nil && m.opts.CheckAdapterStillRunning(key.AgentType, key.SessionID) {
		m.deferPrematureIdleReminderForBackground(key, rc, taskID, runID, botID, attempt, cli, sessID, workDir, tokenFile)
		return
	}

	m.handleNormalTurnEndedWithoutFinalize(key, rc, task, runID, botID, attempt, cli, sessID, workDir, tokenFile, false, 0, isWakeupTurn)
}

func (m *Manager) deferPrematureIdleReminderForBackground(
	key runtime.SessionKey,
	rc *RunTokenContext,
	taskID, runID, botID string,
	attempt int,
	cli, sessID, workDir, tokenFile string,
) {
	var initialTurnSeq uint64
	var turnSeqProvider interface {
		TurnFinishedSeq(agentType, sessionID string) uint64
	}
	if m.rt != nil {
		if tp, ok := m.rt.(interface {
			TurnFinishedSeq(agentType, sessionID string) uint64
		}); ok {
			turnSeqProvider = tp
			initialTurnSeq = tp.TurnFinishedSeq(key.AgentType, key.SessionID)
		}
	}

	m.mu.Lock()
	if m.shuttingDown || m.runsBySession[key] != rc || rc.State != runStateActive {
		m.mu.Unlock()
		return
	}
	if prevCh := m.bgIdleWaiters[key]; prevCh != nil {
		select {
		case prevCh <- struct{}{}:
		default:
		}
	}
	rc.BackgroundWaiting = true
	rc.BackgroundWaitGen++
	waitGen := rc.BackgroundWaitGen
	wakeCh := make(chan struct{}, 1)
	m.bgIdleWaiters[key] = wakeCh
	pollInterval := m.opts.BackgroundPollInterval
	waitCap := m.opts.BackgroundWaitCap
	m.wg.Add(1)
	m.mu.Unlock()

	go func() {
		defer m.wg.Done()
		defer func() {
			m.mu.Lock()
			if rc.BackgroundWaitGen == waitGen {
				rc.BackgroundWaiting = false
				if m.bgIdleWaiters[key] == wakeCh {
					delete(m.bgIdleWaiters, key)
				}
			}
			m.mu.Unlock()
		}()

		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		capTimer := time.NewTimer(waitCap)
		defer capTimer.Stop()

		for {
			capReached := false
			select {
			case <-m.baseCtx.Done():
				return
			case <-capTimer.C:
				capReached = true
			case <-wakeCh:
			case <-ticker.C:
			}

			if m.isReadOnly() || m.isShuttingDown() {
				return
			}
			m.mu.Lock()
			stillActive := !m.shuttingDown && m.runsBySession[key] == rc && rc.State == runStateActive && rc.BackgroundWaitGen == waitGen
			m.mu.Unlock()
			if !stillActive {
				return
			}
			// If the runtime session is still busy (e.g. an active agy reactive-wakeup
			// turn that FinishBackgroundWakeup has not yet settled), never invoke
			// handleNormalTurnEndedWithoutFinalize: keep waiting while !capReached, or
			// yield on capReached so the active turn's onRuntimeTurnFinished (bounded by
			// the run's execution timeout watchdog) owns the idle transition cleanly.
			rtBusy := false
			if m.rt != nil {
				if bl, ok := m.rt.(interface {
					IsSessionBusy(agentType, sessionID string) bool
				}); ok {
					rtBusy = bl.IsSessionBusy(key.AgentType, key.SessionID)
				}
			}
			// Check TurnFinishedSeq AFTER IsSessionBusy so that if runtime.Manager's
			// handleTurnFinished transitioned IsSessionBusy -> false right before our
			// check, we are guaranteed to observe the incremented turnFinishedSeq and
			// yield to that turn's onRuntimeTurnFinished callback.
			if turnSeqProvider != nil && turnSeqProvider.TurnFinishedSeq(key.AgentType, key.SessionID) > initialTurnSeq {
				return
			}
			if rtBusy {
				if capReached {
					return
				}
				continue
			}
			if !capReached && m.opts.CheckAdapterStillRunning != nil && m.opts.CheckAdapterStillRunning(key.AgentType, key.SessionID) {
				continue
			}

			task, err := m.store.GetTask(m.baseCtx, taskID)
			if err != nil || task == nil || task.Status != TaskStatusRunning {
				return
			}
			m.handleNormalTurnEndedWithoutFinalize(key, rc, task, runID, botID, attempt, cli, sessID, workDir, tokenFile, true, waitGen, false)
			return
		}
	}()
}

func (m *Manager) handleNormalTurnEndedWithoutFinalize(
	key runtime.SessionKey,
	rc *RunTokenContext,
	task *Task,
	runID, botID string,
	attempt int,
	cli, sessID, workDir, tokenFile string,
	fromBgWaiter bool,
	expectedWaitGen uint64,
	isWakeupTurn bool,
) {
	m.mu.Lock()
	if m.shuttingDown || m.runsBySession[key] != rc || rc.State != runStateActive {
		m.mu.Unlock()
		return
	}
	if fromBgWaiter && rc.BackgroundWaitGen != expectedWaitGen {
		// Already disarmed by an intervening onRuntimeTurnFinished (e.g. FinishBackgroundWakeup).
		m.mu.Unlock()
		return
	}
	// Disarm any active background waiter so FinishBackgroundWakeup and OnAdapterBackgroundIdle
	// cannot both invoke handleNormalTurnEndedWithoutFinalize for the same idle transition.
	if rc.BackgroundWaiting {
		rc.BackgroundWaitGen++
		rc.BackgroundWaiting = false
		if ch := m.bgIdleWaiters[key]; ch != nil {
			delete(m.bgIdleWaiters, key)
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
	if rc.ReminderInFlight && isWakeupTurn {
		// A reminder SendPrompt goroutine is already in flight; do not treat an
		// overlapping synthetic reactive-wakeup settlement (FinishBackgroundWakeup)
		// as the Bot ignoring the reminder. Record that the wakeup turn ended during
		// flight so the goroutine can retry immediately if SendPrompt bounces with ErrSessionBusy.
		rc.ReminderRetryPending = true
		m.mu.Unlock()
		return
	}
	if !rc.ReminderSent && m.rt != nil && sessID != "" {
		rc.ReminderSent = true
		rc.ReminderInFlight = true
		rc.ReminderRetryPending = false
		m.wg.Add(1)
		m.mu.Unlock()
		m.persistRunCheckpointForContext(m.baseCtx, rc)
		prefix := m.runCLIPrefix(tokenFile)
		reminder := fmt.Sprintf("Reminder: your turn ended without finalizing the task. Please run `%s task complete --summary \"...\"` or `%s task ask --prompt \"...\"`.", prefix, prefix)
		taskID := task.ID
		go func() {
			defer m.wg.Done()
			clearInFlight := func(revertReminderSent bool) {
				m.mu.Lock()
				if m.runsBySession[key] == rc {
					rc.ReminderInFlight = false
					rc.ReminderRetryPending = false
					if revertReminderSent && !m.shuttingDown && rc.State == runStateActive {
						rc.ReminderSent = false
					}
				}
				m.mu.Unlock()
			}
			for sendAttempt := 0; sendAttempt < 2; sendAttempt++ {
				if m.isReadOnly() || m.isShuttingDown() {
					shuttingDown := m.isShuttingDown()
					clearInFlight(!shuttingDown)
					if !shuttingDown {
						m.persistRunCheckpointForContext(m.baseCtx, rc)
					}
					return
				}
				rpcErr := m.rt.SendPrompt(m.baseCtx, cli, sessID, workDir, runtime.PromptInput{Text: reminder}, runtime.ConfigPatch{UseBotBroker: true})
				if rpcErr == nil {
					clearInFlight(false)
					return
				}
				if rpcErr.Code == protocol.ErrSessionBusy {
					// Another turn (e.g. reactive wakeup) was active when SendPrompt ran.
					// If that turn already finished while SendPrompt was in flight
					// (ReminderRetryPending == true), retry SendPrompt once now; otherwise
					// clear ReminderSent so that turn's onRuntimeTurnFinished delivers it.
					retryNow := false
					m.mu.Lock()
					if m.runsBySession[key] == rc {
						if rc.ReminderRetryPending && sendAttempt == 0 && !m.shuttingDown && rc.State == runStateActive {
							rc.ReminderRetryPending = false
							retryNow = true
						} else {
							rc.ReminderInFlight = false
							rc.ReminderRetryPending = false
							if !m.shuttingDown && rc.State == runStateActive {
								rc.ReminderSent = false
							}
						}
					}
					m.mu.Unlock()
					if retryNow {
						continue
					}
					m.persistRunCheckpointForContext(m.baseCtx, rc)
					return
				}
				clearInFlight(false)
				if m.isShuttingDown() {
					return
				}
				curTask, tErr := m.store.GetTask(m.baseCtx, taskID)
				if tErr != nil || curTask == nil || curTask.Status != TaskStatusRunning {
					return
				}
				_, bot, _, _ := m.resolveBotForTask(m.baseCtx, curTask.ProjectRoot, curTask.Type, botID)
				var bSpec BotSpec
				if bot != nil {
					bSpec = *bot
				}
				errMsg := fmt.Sprintf("failed to send reminder prompt: %s", rpcErr.Message)
				m.failRunAndMaybeRetryWithStatus(m.baseCtx, *curTask, TaskRun{ID: runID, TaskID: curTask.ID, BotID: botID, Attempt: attempt}, bSpec, RunStatusInterrupted, false, errMsg)
				return
			}
		}()
		return
	}
	m.mu.Unlock()

	if m.isShuttingDown() {
		return
	}
	_, bot, _, _ := m.resolveBotForTask(m.baseCtx, task.ProjectRoot, task.Type, botID)
	var bSpec BotSpec
	if bot != nil {
		bSpec = *bot
	}
	_, cliDisplay := m.resolveCLIBinary()
	m.failRunAndMaybeRetry(m.baseCtx, *task, TaskRun{ID: runID, TaskID: task.ID, BotID: botID, Attempt: attempt}, bSpec, fmt.Sprintf("bot exited without calling %s task complete", cliDisplay))
}
