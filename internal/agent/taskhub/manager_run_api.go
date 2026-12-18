package taskhub

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/66Ronghua99/Hydra/internal/protocol"
)

// --- Bot Run Token APIs (invoked by restricted Run UDS server) ---

func (m *Manager) LookupRunToken(token string) (*RunTokenContext, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.shuttingDown {
		return nil, false
	}
	rc, ok := m.tokens[token]
	if !ok || rc.State == runStateClosed {
		return nil, false
	}
	return rc, true
}

func (m *Manager) RecordProgress(ctx context.Context, rc *RunTokenContext, message string) error {
	if err := m.checkWritable(); err != nil {
		return err
	}
	m.mu.Lock()
	active := rc.State == runStateActive
	m.mu.Unlock()
	if !active {
		return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "run is no longer active"}
	}
	ev, err := m.store.AppendEvent(ctx, TaskEvent{
		TaskID:  rc.TaskID,
		RunID:   rc.RunID,
		Kind:    "lifecycle",
		Summary: strings.TrimSpace(message),
	})
	if err != nil {
		return err
	}
	m.emitEvent(protocol.EventTaskEventAppended, ev)
	return nil
}

func (m *Manager) StageEmit(ctx context.Context, rc *RunTokenContext, req protocol.CreateTaskRequest) (*Task, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	state := rc.State
	maxHops := rc.MaxHops
	m.mu.Unlock()
	if state != runStateActive {
		return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "cannot emit after task completion started"}
	}
	if !rc.CanEmit {
		return nil, &protocol.RPCError{Code: protocol.ErrUnauthorized, Message: "this bot run is not permitted to emit downstream tasks"}
	}
	targetType := strings.TrimSpace(req.Type)
	if !rc.AllowedEmits[targetType] {
		return nil, &protocol.RPCError{Code: protocol.ErrUnauthorized, Message: fmt.Sprintf("bot %q is not allowed to emit task type %q", rc.BotID, targetType)}
	}
	nextHop := rc.HopCount + 1
	if maxHops > 0 && nextHop > maxHops {
		alreadyOpen := false
		if existingAsks, listErr := m.store.ListAsksByTask(ctx, rc.TaskID); listErr == nil {
			for _, a := range existingAsks {
				if a.Status == AskStatusOpen && a.Kind == AskKindBotQuestion {
					if _, isHop := a.Context["hop_limit"]; isHop {
						alreadyOpen = true
						break
					}
				}
			}
		}
		if alreadyOpen {
			_ = m.store.UpdateTaskStatus(ctx, rc.TaskID, TaskStatusNeedsYou)
			if task, err := m.store.GetTask(ctx, rc.TaskID); err == nil {
				m.emitTaskUpdated(*task)
			}
			return nil, &protocol.RPCError{
				Code:    protocol.ErrBadRequest,
				Message: fmt.Sprintf("max_hops (%d) exceeded; Owner approval is already pending in Needs You — wait for Owner response and do NOT call task complete", maxHops),
			}
		}
		ask, _ := m.store.CreateAsk(ctx, TaskAsk{
			TaskID:  rc.TaskID,
			RunID:   rc.RunID,
			Kind:    AskKindBotQuestion,
			Prompt:  fmt.Sprintf("Max hop limit (%d) reached while emitting %q (%s). Approve continuing?", maxHops, req.Title, targetType),
			Options: []string{"Approve", "Cancel"},
			Context: map[string]any{"hop_limit": maxHops, "target_type": targetType},
		})
		_ = m.store.UpdateTaskStatus(ctx, rc.TaskID, TaskStatusNeedsYou)
		if task, err := m.store.GetTask(ctx, rc.TaskID); err == nil {
			m.emitTaskUpdated(*task)
			if ask != nil {
				m.emitAskOpened(*task, *ask, rc.CanNotify)
			}
		}
		return nil, &protocol.RPCError{
			Code:    protocol.ErrBadRequest,
			Message: fmt.Sprintf("max_hops (%d) exceeded; awaiting Owner approval in Needs You — wait for Owner response and do NOT call task complete", maxHops),
		}
	}

	stagedByParent, err := m.store.CountStagedChildrenByParent(ctx, rc.TaskID)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: fmt.Sprintf("count staged children: %v", err)}
	}
	if stagedByParent >= maxStageEmitPerRun {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("per-run emit fan-out limit (%d) exceeded", maxStageEmitPerRun)}
	}

	// Confine emitted child tasks strictly to the parent's project scope (prevent cross-project escape).
	projRoot := rc.ProjectRoot
	if strings.TrimSpace(req.ProjectRoot) != "" {
		canon, _, err := CanonicalProjectRoot(req.ProjectRoot)
		if err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
		}
		if rc.ProjectRoot != "" && canon != rc.ProjectRoot {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "bot cannot emit tasks into a different project_root"}
		}
		if canon != "" && !m.isPathAllowed(canon) {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project_root outside allowed_roots"}
		}
		projRoot = canon
	}

	reg, childBot, _, err := m.resolveBotForTask(ctx, projRoot, targetType, req.TargetBotID)
	if err != nil {
		return nil, err
	}
	typeSpec, ok := reg.TaskTypes[targetType]
	if !ok {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("unknown task type %q", targetType)}
	}
	var parentTask *Task
	if pt, pErr := m.store.GetTask(ctx, rc.TaskID); pErr == nil && pt != nil {
		parentTask = pt
	}
	taskGroupID := ""
	var groupCtx map[string]any
	if parentTask != nil && parentTask.TaskGroupID != "" {
		if tg, gErr := m.store.GetTaskGroup(ctx, parentTask.TaskGroupID); gErr == nil && tg != nil && tg.ProjectRoot == projRoot {
			taskGroupID = parentTask.TaskGroupID
			groupCtx = tg.Context
		}
	}
	mergedFields := inheritGroupContextFields(typeSpec, req.Fields, groupCtx)
	fields, err := ValidateTaskFields(typeSpec, mergedFields)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
	}
	groupID := ""
	targetBotID := strings.TrimSpace(req.TargetBotID)
	if targetType == DefaultTaskTypeFinish {
		targetBotID = HumanConsumerID
		if parentTask != nil {
			groupID = parentTask.GroupID
		}
	} else if childBot != nil {
		if _, err := ResolveEffectivePolicy(m.cfg, *childBot, req.PermissionGrant, req.RuntimeOverride); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
		}
		if childBot.Budget.MaxQueued > 0 {
			queued, qErr := m.store.CountQueuedAndStagedForType(ctx, projRoot, targetType)
			if qErr != nil {
				return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: fmt.Sprintf("count queued tasks: %v", qErr)}
			}
			if queued >= childBot.Budget.MaxQueued {
				return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("queue limit (%d) reached for bot %q", childBot.Budget.MaxQueued, childBot.ID)}
			}
		}
		groupID = reg.BotGroup[childBot.ID]
	}

	dependsMode, err := normalizeDependsMode(req.DependsMode)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
	}

	childExtraHops := 0
	if parentTask != nil && parentTask.ExtraHops > 0 {
		childExtraHops = parentTask.ExtraHops
	}

	child, err := m.store.CreateTask(ctx, Task{
		RootID:          rc.RootID,
		ParentID:        rc.TaskID,
		HopCount:        nextHop,
		ExtraHops:       childExtraHops,
		Type:            targetType,
		Title:           strings.TrimSpace(req.Title),
		ProjectRoot:     projRoot,
		GroupID:         groupID,
		TaskGroupID:     taskGroupID,
		TargetBotID:     targetBotID,
		Status:          TaskStatusStaged,
		Fields:          fields,
		BodyMD:          req.BodyMD,
		DependsOn:       req.DependsOn,
		DependsMode:     dependsMode,
		PermissionGrant: req.PermissionGrant,
		RuntimeOverride: req.RuntimeOverride,
		CreatedBy:       "bot:" + rc.BotID,
	})
	if err != nil {
		return nil, err
	}
	ev, _ := m.store.AppendEvent(ctx, TaskEvent{
		TaskID:  rc.TaskID,
		RunID:   rc.RunID,
		Kind:    "emit",
		Summary: fmt.Sprintf("Staged downstream task %s (%s): %s", child.ID, child.Type, child.Title),
		Detail:  map[string]any{"child_task_id": child.ID, "child_type": child.Type},
	})
	if ev != nil {
		m.emitEvent(protocol.EventTaskEventAppended, ev)
	}
	m.emitTaskUpdated(*child)
	return child, nil
}

func (m *Manager) RaiseAsk(ctx context.Context, rc *RunTokenContext, prompt string, options []string) (*TaskAsk, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	active := rc.State == runStateActive
	m.mu.Unlock()
	if !active {
		return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "run is no longer active"}
	}
	if len(options) == 0 {
		options = []string{"Approve", "Reject"}
	}
	ask, err := m.store.CreateAsk(ctx, TaskAsk{
		TaskID:  rc.TaskID,
		RunID:   rc.RunID,
		Kind:    AskKindBotQuestion,
		Prompt:  strings.TrimSpace(prompt),
		Options: options,
		Context: map[string]any{"bot_id": rc.BotID, "branch": rc.BranchName},
	})
	if err != nil {
		return nil, err
	}
	_ = m.store.UpdateTaskStatus(ctx, rc.TaskID, TaskStatusNeedsYou)
	_, _ = m.store.AppendEvent(ctx, TaskEvent{
		TaskID:  rc.TaskID,
		RunID:   rc.RunID,
		Kind:    "ask",
		Summary: fmt.Sprintf("Needs You: %s", truncateUTF8(prompt, 160)),
		Detail:  map[string]any{"ask_id": ask.ID},
	})
	if task, err := m.store.GetTask(ctx, rc.TaskID); err == nil {
		m.emitTaskUpdated(*task)
		m.emitAskOpened(*task, *ask, rc.CanNotify)
	}
	return ask, nil
}

// CompleteRun runs deterministic command gates under a manager-owned context (cancelled only by run abort/timeout),
// rejects duplicate completion calls, and atomically transitions the task only if still in gate_checking.
func (m *Manager) CompleteRun(ctx context.Context, rc *RunTokenContext, summary string, deliverables map[string]string) (*Task, []GateResult, error) {
	if err := m.checkWritable(); err != nil {
		return nil, nil, err
	}

	// Atomically claim the single completing slot on this run and register in m.wg
	// under m.mu so DetachShutdown/Shutdown waits for any in-flight completion.
	gateCtx, gateCancel := context.WithCancel(m.baseCtx)
	m.mu.Lock()
	if m.shuttingDown {
		m.mu.Unlock()
		gateCancel()
		return nil, nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "agent-server is restarting; retry task complete"}
	}
	if m.runsByID[rc.RunID] != rc || rc.State != runStateActive {
		m.mu.Unlock()
		gateCancel()
		return nil, nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "task completion already in progress or closed"}
	}
	rc.State = runStateCompleting
	rc.CompleteSeq++
	completeSeq := rc.CompleteSeq
	rc.GateCancel = gateCancel
	workDir := rc.WorkDir
	wsMode := rc.WorkspaceMode
	verifyClean := rc.VerifyCleanTree
	baseHEAD := rc.BaselineGitHEAD
	baseStatus := rc.BaselineGitStatus
	gates := append([]CommandGateSpec(nil), rc.GateCommands...)
	hook := m.testCompleteRunHook
	m.wg.Add(1)
	m.mu.Unlock()
	defer m.wg.Done()
	defer gateCancel()

	if hook != nil {
		hook("after_claim", rc.RunID, completeSeq)
	}

	task, err := m.store.GetTask(m.baseCtx, rc.TaskID)
	if err != nil {
		if m.isShuttingDown() {
			return nil, nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "agent-server is restarting; retry task complete"}
		}
		m.revokeRun(rc.RunID, true)
		return nil, nil, mapStoreErr(err)
	}
	if m.isShuttingDown() {
		return nil, nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "agent-server is restarting; retry task complete"}
	}
	if task.Status == TaskStatusCancelled {
		m.revokeRun(rc.RunID, true)
		return task, nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "task was cancelled"}
	}

	restoreActive := func() {
		if hook != nil {
			hook("before_restore", rc.RunID, completeSeq)
		}
		m.mu.Lock()
		if m.runsByID[rc.RunID] == rc && rc.State == runStateCompleting && rc.CompleteSeq == completeSeq {
			rc.State = runStateActive
			rc.GateCancel = nil
		}
		m.mu.Unlock()
	}

	openAsks, askErr := m.store.CountOpenAsksForTask(m.baseCtx, task.ID)
	if askErr != nil {
		if m.isShuttingDown() {
			return nil, nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "agent-server is restarting; retry task complete"}
		}
		restoreActive()
		return task, nil, mapStoreErr(askErr)
	}
	if task.Status == TaskStatusNeedsYou || openAsks > 0 {
		restoreActive()
		return task, nil, &protocol.RPCError{
			Code:    protocol.ErrSessionBusy,
			Message: "cannot complete task while awaiting Owner resolution (needs_you / open ask); stop and wait for Owner response instead of calling task complete",
		}
	}

	if rc.CanEmit && len(rc.AllowedEmits) > 0 && !rc.AllowedEmits[DefaultTaskTypeFinish] {
		stagedChildren, countErr := m.store.CountStagedChildrenByParent(m.baseCtx, task.ID)
		if countErr != nil {
			if m.isShuttingDown() {
				return nil, nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "agent-server is restarting; retry task complete"}
			}
			restoreActive()
			return task, nil, mapStoreErr(countErr)
		}
		if stagedChildren == 0 {
			sortedEmits := make([]string, 0, len(rc.AllowedEmits))
			for k := range rc.AllowedEmits {
				sortedEmits = append(sortedEmits, k)
			}
			sort.Strings(sortedEmits)
			restoreActive()
			return task, nil, &protocol.RPCError{
				Code:    protocol.ErrBadRequest,
				Message: fmt.Sprintf("bot %q must emit a downstream task (%s) before completing, or escalate to Owner via task ask", rc.BotID, strings.Join(sortedEmits, ", ")),
			}
		}
	}

	m.mu.Lock()
	shuttingDownPreGate := m.shuttingDown
	stillCompletingPreGate := !shuttingDownPreGate && m.runsByID[rc.RunID] == rc && rc.State == runStateCompleting && rc.CompleteSeq == completeSeq
	m.mu.Unlock()
	if shuttingDownPreGate {
		return nil, nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "agent-server is restarting; retry task complete"}
	}
	if !stillCompletingPreGate {
		return task, nil, &protocol.RPCError{
			Code:    protocol.ErrSessionBusy,
			Message: "cannot complete task while awaiting Owner resolution (needs_you / open ask); stop and wait for Owner response instead of calling task complete",
		}
	}

	_ = m.store.UpdateTaskStatus(m.baseCtx, task.ID, TaskStatusGateChecking)
	if cur, err := m.store.GetTask(m.baseCtx, task.ID); err == nil {
		m.emitTaskUpdated(*cur)
	}

	var gateResults []GateResult
	allPassed := true
	if verifyClean {
		startClean := time.Now()
		okSnap, curHEAD, curStatus := captureReadOnlyBaseline(gateCtx, WorkspaceReadOnly, workDir)
		if !okSnap || curHEAD != baseHEAD || curStatus != baseStatus {
			allPassed = false
			diffSummary := fmt.Sprintf("HEAD baseline=%s current=%s\nstatus:\n%s", baseHEAD, curHEAD, truncateUTF8(strings.TrimSpace(curStatus), 600))
			gateResults = append(gateResults, GateResult{
				Name:       "readonly-clean-tree",
				Cmd:        "git status --porcelain=v1",
				ExitCode:   1,
				DurationMs: time.Since(startClean).Milliseconds(),
				Passed:     false,
				OutputTail: "read-only workspace was modified during run: " + diffSummary,
			})
		}
	} else if wsMode == WorkspaceReadOnly || wsMode == WorkspaceInheritWorktree {
		gateResults = append(gateResults, GateResult{
			Name:    "readonly-clean-tree",
			Passed:  true,
			Skipped: true,
		})
	}
	if allPassed {
		cmdResults, cmdPassed := RunCommandGates(gateCtx, workDir, gates)
		gateResults = append(gateResults, cmdResults...)
		allPassed = cmdPassed
	}
	if !m.isShuttingDown() {
		for _, gr := range gateResults {
			var summary string
			detail := map[string]any{
				"passed":      gr.Passed,
				"cmd":         gr.Cmd,
				"exit_code":   gr.ExitCode,
				"duration_ms": gr.DurationMs,
				"timed_out":   gr.TimedOut,
				"output_tail": gr.OutputTail,
			}
			if gr.Skipped {
				summary = fmt.Sprintf("Gate %q skipped (non-git)", gr.Name)
				detail["skipped"] = true
			} else {
				state := "passed"
				if !gr.Passed {
					state = "failed"
				}
				summary = fmt.Sprintf("Gate %q %s (exit=%d, %dms)", gr.Name, state, gr.ExitCode, gr.DurationMs)
			}
			ev, _ := m.store.AppendEvent(m.baseCtx, TaskEvent{
				TaskID:  task.ID,
				RunID:   rc.RunID,
				Kind:    "gate",
				Summary: summary,
				Detail:  detail,
			})
			if ev != nil {
				m.emitEvent(protocol.EventTaskEventAppended, ev)
			}
		}
	}

	// Re-check run state after gates finish: if cancelled/aborted/detaching mid-gate, do NOT overwrite status or revoke surviving run!
	m.mu.Lock()
	shuttingDown := m.shuttingDown
	stillCompleting := !shuttingDown && m.runsByID[rc.RunID] == rc && rc.State == runStateCompleting && rc.CompleteSeq == completeSeq
	m.mu.Unlock()
	if shuttingDown {
		return nil, nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "agent-server is restarting; retry task complete"}
	}
	// Once past the post-gate shuttingDown check, commit finalization using a non-cancelled
	// context so a concurrent DetachShutdown (waiting in m.wg.Wait) never leaves partial DB state.
	commitCtx := context.WithoutCancel(m.baseCtx)
	if !stillCompleting || m.isReadOnly() {
		updated, _ := m.store.GetTask(commitCtx, task.ID)
		return updated, gateResults, nil
	}

	if !allPassed {
		lastGate := gateResults[len(gateResults)-1]
		reason := fmt.Sprintf("command gate %q failed (exit=%d): %s", lastGate.Name, lastGate.ExitCode, truncateUTF8(lastGate.OutputTail, 300))
		m.revokeRun(rc.RunID, true)
		m.releaseBranchWorktreeIfClean(commitCtx, task.ID, rc.RunID)
		_ = m.store.FinishRun(commitCtx, rc.RunID, RunStatusFailed, reason)
		_ = m.store.CancelStagedChildren(commitCtx, task.ID)

		if rc.Attempt <= rc.MaxRetries {
			ok, _ := m.store.QueueTaskForRetry(commitCtx, task.ID, TaskStatusGateChecking, "")
			if ok {
				_, _ = m.store.AppendEvent(commitCtx, TaskEvent{
					TaskID:  task.ID,
					RunID:   rc.RunID,
					Kind:    "lifecycle",
					Summary: fmt.Sprintf("Auto-retrying task (attempt %d/%d) after gate failure", rc.Attempt+1, rc.MaxRetries+1),
				})
				updated, _ := m.store.GetTask(commitCtx, task.ID)
				if updated != nil {
					m.emitTaskUpdated(*updated)
				}
				m.triggerSchedule()
				return updated, gateResults, nil
			}
			updated, _ := m.store.GetTask(commitCtx, task.ID)
			return updated, gateResults, nil
		}

		ok, _ := m.store.UpdateTaskResultIfStatus(commitCtx, task.ID, TaskStatusGateChecking, TaskStatusNeedsYou, "", nil)
		if ok {
			ask, _ := m.store.CreateAsk(commitCtx, TaskAsk{
				TaskID:  task.ID,
				RunID:   rc.RunID,
				Kind:    AskKindGateExhausted,
				Prompt:  fmt.Sprintf("Task %q failed verification gate %q after %d attempts.", task.Title, lastGate.Name, rc.Attempt),
				Options: []string{"Retry", "Cancel"},
				Context: map[string]any{"gate": lastGate.Name, "output_tail": truncateUTF8(lastGate.OutputTail, 800)},
			})
			updated, _ := m.store.GetTask(commitCtx, task.ID)
			if updated != nil {
				m.emitTaskUpdated(*updated)
				if ask != nil {
					m.emitAskOpened(*updated, *ask, rc.CanNotify)
				}
			}
			m.triggerSchedule()
			return updated, gateResults, nil
		}
		m.triggerSchedule()
		updated, _ := m.store.GetTask(commitCtx, task.ID)
		return updated, gateResults, nil
	}

	if rc.ApprovalOnComplete {
		m.revokeRunGraceful(rc.RunID)
		// Release clean branch_worktree BEFORE FinishRun frees the git-branch lock so queued
		// follow-ups or Reject/Cancel resolutions never hit ErrBranchCheckedOut.
		m.releaseBranchWorktreeIfClean(commitCtx, task.ID, rc.RunID)
		_ = m.store.FinishRun(commitCtx, rc.RunID, RunStatusCompleted, "")
		ok, _ := m.store.UpdateTaskResultIfStatus(commitCtx, task.ID, TaskStatusGateChecking, TaskStatusNeedsYou, summary, deliverables)
		if ok {
			ask, _ := m.store.CreateAsk(commitCtx, TaskAsk{
				TaskID:  task.ID,
				RunID:   rc.RunID,
				Kind:    AskKindApprovalComplete,
				Prompt:  fmt.Sprintf("Approve completion of %q?\n%s", task.Title, truncateUTF8(summary, 280)),
				Options: []string{"Approve", "Reject", "Cancel"},
				Context: map[string]any{
					"summary":      summary,
					"deliverables": deliverables,
					"branch":       rc.BranchName,
					"gates":        gateResults,
				},
			})
			updated, _ := m.store.GetTask(commitCtx, task.ID)
			if updated != nil {
				m.emitTaskUpdated(*updated)
				if ask != nil {
					m.emitAskOpened(*updated, *ask, rc.CanNotify)
				}
			}
			m.triggerSchedule()
			return updated, gateResults, nil
		}
		m.triggerSchedule()
		updated, _ := m.store.GetTask(commitCtx, task.ID)
		return updated, gateResults, nil
	}

	m.finalizeTaskCompleted(commitCtx, task.ID, rc.RunID, TaskStatusGateChecking, summary, deliverables)
	updated, _ := m.store.GetTask(commitCtx, task.ID)
	return updated, gateResults, nil
}
