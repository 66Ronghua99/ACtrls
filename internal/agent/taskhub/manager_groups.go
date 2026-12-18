package taskhub

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/66Ronghua99/Hydra/internal/protocol"
)

// --- Task Group Lifecycle & Diagnostics ---

func deriveTaskGroupStatus(status string, counts protocol.TaskGroupCounts) string {
	if status != TaskGroupStatusActive {
		return status
	}
	if counts.Total == 0 {
		return TaskGroupStatusActive
	}
	if counts.NeedsYou > 0 || counts.PendingApproval > 0 {
		return TaskStatusNeedsYou
	}
	if counts.Running > 0 || counts.GateChecking > 0 {
		return TaskStatusRunning
	}
	if counts.Ready > 0 || counts.Staged > 0 {
		return TaskStatusReady
	}
	if counts.Failed > 0 {
		return TaskStatusFailed
	}
	if counts.Completed > 0 {
		return TaskStatusCompleted
	}
	return TaskStatusCancelled
}

func computeTaskGroupCounts(tasks []Task) protocol.TaskGroupCounts {
	var c protocol.TaskGroupCounts
	for _, t := range tasks {
		c.Total++
		switch t.Status {
		case TaskStatusStaged:
			c.Staged++
		case TaskStatusPendingApproval:
			c.PendingApproval++
		case TaskStatusReady:
			c.Ready++
		case TaskStatusRunning:
			c.Running++
		case TaskStatusGateChecking:
			c.GateChecking++
		case TaskStatusNeedsYou:
			c.NeedsYou++
		case TaskStatusCompleted:
			c.Completed++
		case TaskStatusFailed:
			c.Failed++
		case TaskStatusCancelled:
			c.Cancelled++
		}
	}
	return c
}

func toProtocolTaskGroupSummary(tg TaskGroup, tasks []Task) protocol.TaskGroupSummary {
	projName := "Global"
	if tg.ProjectRoot != "" {
		projName = filepath.Base(tg.ProjectRoot)
	}
	counts := computeTaskGroupCounts(tasks)
	return protocol.TaskGroupSummary{
		ID:            tg.ID,
		ProjectRoot:   tg.ProjectRoot,
		ProjectName:   projName,
		Title:         tg.Title,
		Description:   tg.Description,
		Status:        tg.Status,
		DerivedStatus: deriveTaskGroupStatus(tg.Status, counts),
		Context:       tg.Context,
		BotLimits:     tg.BotLimits,
		Counts:        counts,
		CreatedBy:     tg.CreatedBy,
		CreatedAt:     tg.CreatedAt,
		UpdatedAt:     tg.UpdatedAt,
	}
}

func (m *Manager) buildTaskGroupSummary(ctx context.Context, tg TaskGroup) protocol.TaskGroupSummary {
	tasks, _ := m.store.ListTasksByGroup(ctx, tg.ID, true)
	return toProtocolTaskGroupSummary(tg, tasks)
}

func (m *Manager) emitTaskGroupUpdated(summary protocol.TaskGroupSummary) {
	m.emitEvent(protocol.EventTaskGroupUpdated, summary)
}

func (m *Manager) CreateTaskGroup(ctx context.Context, req protocol.CreateTaskGroupRequest, createdBy string) (*protocol.TaskGroupSummary, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "title is required"}
	}
	canonProj, _, err := CanonicalProjectRoot(req.ProjectRoot)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
	}
	if canonProj != "" {
		if !m.isPathAllowed(canonProj) {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project_root outside allowed_roots"}
		}
		m.RegisterProject(canonProj)
	}
	if err := validateBotLimits(req.BotLimits); err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
	}

	status := TaskGroupStatusActive
	if createdBy == "local-cli" || req.Draft {
		status = TaskGroupStatusDraft
	}
	if strings.TrimSpace(createdBy) == "" {
		createdBy = "owner"
	}

	tg, err := m.store.CreateTaskGroup(ctx, TaskGroup{
		ProjectRoot: canonProj,
		Title:       title,
		Description: strings.TrimSpace(req.Description),
		Status:      status,
		Context:     req.Context,
		BotLimits:   req.BotLimits,
		CreatedBy:   createdBy,
	})
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
	}
	summary := toProtocolTaskGroupSummary(*tg, nil)
	m.emitTaskGroupUpdated(summary)
	return &summary, nil
}

func (m *Manager) SubmitTaskGroup(ctx context.Context, groupID string) (*protocol.TaskGroupSummary, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_group_id is required"}
	}
	unlockGroup := m.lockTaskGroup(groupID)
	defer unlockGroup()

	tg, err := m.store.GetTaskGroup(ctx, groupID)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	if tg.Status != TaskGroupStatusDraft {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("task group %q is in status %q, expected draft", tg.ID, tg.Status)}
	}

	rootStaged, err := m.store.ListRootStagedGroupTasks(ctx, tg.ID)
	if err != nil {
		return nil, err
	}
	if len(rootStaged) == 0 {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("task group %q has no staged tasks to submit", tg.ID)}
	}

	expectedIDs := make([]string, 0, len(rootStaged))
	allReadOnly := true
	for _, t := range rootStaged {
		expectedIDs = append(expectedIDs, t.ID)
		if !allReadOnly {
			continue
		}
		_, bot, _, bErr := m.resolveBotForTask(ctx, t.ProjectRoot, t.Type, t.TargetBotID)
		if bErr != nil || bot == nil {
			allReadOnly = false
			continue
		}
		trustStatus, enabled := m.trustStateForBot(ctx, *bot)
		if trustStatus != TrustStatusTrusted || !enabled {
			allReadOnly = false
			continue
		}
		eff, pErr := ResolveEffectivePolicy(m.cfg, *bot, t.PermissionGrant, t.RuntimeOverride)
		if pErr != nil {
			allReadOnly = false
			continue
		}
		strictlyReadOnly := (eff.WorkspaceMode == WorkspaceNone || eff.WorkspaceMode == WorkspaceReadOnly) &&
			eff.CLIPermission == CLIPermDefault &&
			!eff.ApprovalOnStart
		if !strictlyReadOnly {
			allReadOnly = false
		}
	}

	if allReadOnly {
		updatedTG, promoted, aErr := m.store.ActivateTaskGroupAndPromote(
			ctx,
			tg.ID,
			[]string{TaskGroupStatusDraft},
			nil,
			expectedIDs,
			true,
		)
		if aErr != nil {
			return nil, mapStoreErr(aErr)
		}
		for _, pt := range promoted {
			_, _ = m.store.AppendEvent(ctx, TaskEvent{
				TaskID:  pt.ID,
				Kind:    "lifecycle",
				Summary: fmt.Sprintf("Promoted to ready via read-only task group %s submission", tg.ID),
			})
			m.emitTaskUpdated(pt)
		}
		summary := m.buildTaskGroupSummary(ctx, *updatedTG)
		m.emitTaskGroupUpdated(summary)
		m.triggerSchedule()
		return &summary, nil
	}

	updatedTG, uErr := m.store.TransitionTaskGroupStatus(
		ctx,
		tg.ID,
		[]string{TaskGroupStatusDraft},
		TaskGroupUpdate{Status: TaskGroupStatusPendingApproval},
	)
	if uErr != nil {
		return nil, mapStoreErr(uErr)
	}
	summary := m.buildTaskGroupSummary(ctx, *updatedTG)
	eventSummary := summary
	eventSummary.MachineID = m.cfg.MachineID
	eventSummary.MachineName = m.cfg.MachineName
	eventSummary.Notify = true
	m.emitTaskGroupUpdated(eventSummary)
	return &summary, nil
}

func (m *Manager) ApproveTaskGroup(ctx context.Context, req protocol.ApproveTaskGroupRequest, actor string) (*protocol.TaskGroupSummary, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	groupID := strings.TrimSpace(req.TaskGroupID)
	decision := strings.ToLower(strings.TrimSpace(req.Decision))
	if groupID == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_group_id is required"}
	}
	if decision != "approve" && decision != "cancel" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "decision must be approve or cancel"}
	}
	if req.BotLimits != nil {
		if err := validateBotLimits(req.BotLimits); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
		}
	}
	unlockGroup := m.lockTaskGroup(groupID)
	defer unlockGroup()

	tg, err := m.store.GetTaskGroup(ctx, groupID)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	if tg.Status != TaskGroupStatusPendingApproval && tg.Status != TaskGroupStatusDraft {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("task group %q is in status %q and cannot be approved/cancelled via approve_task_group", tg.ID, tg.Status)}
	}
	if strings.TrimSpace(actor) == "" {
		actor = "owner"
	}

	if decision == "approve" {
		updatedTG, promoted, aErr := m.store.ActivateTaskGroupAndPromote(
			ctx,
			tg.ID,
			[]string{TaskGroupStatusDraft, TaskGroupStatusPendingApproval},
			req.BotLimits,
			nil,
			false,
		)
		if aErr != nil {
			return nil, mapStoreErr(aErr)
		}
		for _, pt := range promoted {
			var detail map[string]any
			if note := strings.TrimSpace(req.Note); note != "" {
				detail = map[string]any{"note": truncateUTF8(note, 600)}
			}
			_, _ = m.store.AppendEvent(ctx, TaskEvent{
				TaskID:  pt.ID,
				Kind:    "lifecycle",
				Summary: fmt.Sprintf("Approved and promoted to ready via task group %s by %s", tg.ID, actor),
				Detail:  detail,
			})
			m.emitTaskUpdated(pt)
		}
		summary := m.buildTaskGroupSummary(ctx, *updatedTG)
		m.emitTaskGroupUpdated(summary)
		m.triggerSchedule()
		return &summary, nil
	}

	// decision == "cancel"
	reason := "task group approval cancelled by " + actor
	if note := strings.TrimSpace(req.Note); note != "" {
		reason += ": " + note
	}
	tasks, err := m.store.ListTasksByGroup(ctx, tg.ID, false)
	if err != nil {
		return nil, err
	}
	for _, t := range tasks {
		if !IsTerminalTaskStatus(t.Status) {
			if _, cErr := m.CancelTask(ctx, t.ID, reason); cErr != nil && !isNotFoundErr(cErr) {
				return nil, cErr
			}
		}
	}
	updatedTG, uErr := m.store.ArchiveTaskGroup(
		ctx,
		tg.ID,
		[]string{TaskGroupStatusDraft, TaskGroupStatusPendingApproval},
	)
	if uErr != nil {
		return nil, mapStoreErr(uErr)
	}
	summary := m.buildTaskGroupSummary(ctx, *updatedTG)
	m.emitTaskGroupUpdated(summary)
	return &summary, nil
}

func (m *Manager) UpdateTaskGroup(ctx context.Context, req protocol.UpdateTaskGroupRequest) (*protocol.TaskGroupSummary, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	groupID := strings.TrimSpace(req.TaskGroupID)
	if groupID == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_group_id is required"}
	}
	unlockGroup := m.lockTaskGroup(groupID)
	defer unlockGroup()

	tg, err := m.store.GetTaskGroup(ctx, groupID)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	if tg.Status == TaskGroupStatusArchived {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("task group %q is archived", tg.ID)}
	}
	nextStatus := strings.TrimSpace(req.Status)
	allowedFrom := []string{TaskGroupStatusDraft, TaskGroupStatusPendingApproval, TaskGroupStatusActive, TaskGroupStatusPaused}
	if nextStatus != "" {
		if nextStatus != TaskGroupStatusActive && nextStatus != TaskGroupStatusPaused {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("invalid status %q for update_task_group (expected active | paused)", nextStatus)}
		}
		if tg.Status == TaskGroupStatusDraft || tg.Status == TaskGroupStatusPendingApproval {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("task group %q is %s; use approve_task_group to activate", tg.ID, tg.Status)}
		}
		allowedFrom = []string{TaskGroupStatusActive, TaskGroupStatusPaused}
	}
	if req.BotLimits != nil {
		if err := validateBotLimits(req.BotLimits); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
		}
	}

	updatedTG, err := m.store.TransitionTaskGroupStatus(ctx, tg.ID, allowedFrom, TaskGroupUpdate{
		Title:       strings.TrimSpace(req.Title),
		Description: req.Description,
		Status:      nextStatus,
		BotLimits:   req.BotLimits,
	})
	if err != nil {
		return nil, mapStoreErr(err)
	}
	summary := m.buildTaskGroupSummary(ctx, *updatedTG)
	m.emitTaskGroupUpdated(summary)
	if updatedTG.Status == TaskGroupStatusActive && (nextStatus == TaskGroupStatusActive || req.BotLimits != nil) {
		m.triggerSchedule()
	}
	return &summary, nil
}

func (m *Manager) CancelTaskGroup(ctx context.Context, req protocol.CancelTaskGroupRequest) (*protocol.TaskGroupSummary, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	groupID := strings.TrimSpace(req.TaskGroupID)
	if groupID == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_group_id is required"}
	}
	unlockGroup := m.lockTaskGroup(groupID)
	defer unlockGroup()

	tg, err := m.store.GetTaskGroup(ctx, groupID)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	origStatus := tg.Status
	pausedTemporarily := false
	// Temporarily pause active groups so the scheduler cannot claim ready member tasks mid-cancellation.
	if origStatus == TaskGroupStatusActive {
		if _, err := m.store.TransitionTaskGroupStatus(
			ctx,
			tg.ID,
			[]string{TaskGroupStatusActive},
			TaskGroupUpdate{Status: TaskGroupStatusPaused},
		); err != nil {
			return nil, mapStoreErr(err)
		}
		pausedTemporarily = true
	}

	restorePausedOnErr := func() {
		if !pausedTemporarily {
			return
		}
		rCtx := context.WithoutCancel(ctx)
		if restored, rErr := m.store.TransitionTaskGroupStatus(
			rCtx,
			tg.ID,
			[]string{TaskGroupStatusPaused},
			TaskGroupUpdate{Status: TaskGroupStatusActive},
		); rErr == nil && restored != nil {
			m.emitTaskGroupUpdated(m.buildTaskGroupSummary(rCtx, *restored))
			m.triggerSchedule()
			return
		}
		if cur, gErr := m.store.GetTaskGroup(rCtx, tg.ID); gErr == nil && cur != nil {
			m.emitTaskGroupUpdated(m.buildTaskGroupSummary(rCtx, *cur))
		}
	}

	reason := "task group cancelled"
	if r := strings.TrimSpace(req.Reason); r != "" {
		reason += ": " + r
	}

	var firstErr error
	for pass := 0; pass < 5; pass++ {
		tasks, listErr := m.store.ListTasksByGroup(ctx, tg.ID, false)
		if listErr != nil {
			restorePausedOnErr()
			return nil, mapStoreErr(listErr)
		}
		// Cancel queued/staged tasks first, then abort running/gate_checking tasks.
		var nonRunning []Task
		var runningTasks []Task
		for _, t := range tasks {
			if IsTerminalTaskStatus(t.Status) {
				continue
			}
			if t.Status == TaskStatusRunning || t.Status == TaskStatusGateChecking {
				runningTasks = append(runningTasks, t)
			} else {
				nonRunning = append(nonRunning, t)
			}
		}
		if len(nonRunning) == 0 && len(runningTasks) == 0 {
			break
		}
		for _, t := range nonRunning {
			if _, cErr := m.CancelTask(ctx, t.ID, reason); cErr != nil && !isNotFoundErr(cErr) && firstErr == nil {
				firstErr = cErr
			}
		}
		for _, t := range runningTasks {
			if _, cErr := m.CancelTask(ctx, t.ID, reason); cErr != nil && !isNotFoundErr(cErr) && firstErr == nil {
				firstErr = cErr
			}
		}
		if firstErr != nil {
			restorePausedOnErr()
			return nil, firstErr
		}
	}

	var (
		updatedTG *TaskGroup
		uErr      error
	)
	switch origStatus {
	case TaskGroupStatusDraft, TaskGroupStatusPendingApproval:
		updatedTG, uErr = m.store.ArchiveTaskGroup(ctx, tg.ID, []string{origStatus})
	case TaskGroupStatusActive:
		updatedTG, uErr = m.store.TransitionTaskGroupStatus(
			ctx,
			tg.ID,
			[]string{TaskGroupStatusPaused},
			TaskGroupUpdate{Status: TaskGroupStatusActive},
		)
	default:
		updatedTG, uErr = m.store.TransitionTaskGroupStatus(
			ctx,
			tg.ID,
			[]string{origStatus},
			TaskGroupUpdate{Status: origStatus},
		)
	}
	if uErr != nil {
		restorePausedOnErr()
		return nil, mapStoreErr(uErr)
	}
	summary := m.buildTaskGroupSummary(ctx, *updatedTG)
	m.emitTaskGroupUpdated(summary)
	m.triggerSchedule()
	return &summary, nil
}

func (m *Manager) ArchiveTaskGroup(ctx context.Context, req protocol.ArchiveTaskGroupRequest) (*protocol.TaskGroupSummary, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	groupID := strings.TrimSpace(req.TaskGroupID)
	if groupID == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_group_id is required"}
	}
	unlockGroup := m.lockTaskGroup(groupID)
	defer unlockGroup()

	updatedTG, err := m.store.ArchiveTaskGroup(ctx, groupID, nil)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	summary := m.buildTaskGroupSummary(ctx, *updatedTG)
	m.emitTaskGroupUpdated(summary)
	return &summary, nil
}

func (m *Manager) ListTaskGroups(ctx context.Context, req protocol.ListTaskGroupsRequest) (*protocol.ListTaskGroupsResponse, error) {
	proj := req.ProjectRoot
	if proj != "" {
		if canon, _, err := CanonicalProjectRoot(proj); err == nil {
			proj = canon
		}
	}
	groups, err := m.store.ListTaskGroups(ctx, TaskGroupFilter{
		Scope:           req.Scope,
		ProjectRoot:     proj,
		Status:          req.Status,
		IncludeArchived: req.IncludeArchived,
	})
	if err != nil {
		return nil, err
	}
	items := make([]protocol.TaskGroupSummary, 0, len(groups))
	for _, tg := range groups {
		items = append(items, m.buildTaskGroupSummary(ctx, tg))
	}
	return &protocol.ListTaskGroupsResponse{
		MachineID: m.cfg.MachineID,
		Groups:    items,
	}, nil
}

func (m *Manager) GetTaskGroupDetail(ctx context.Context, groupID string) (*protocol.TaskGroupDetailResponse, error) {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_group_id is required"}
	}
	tg, err := m.store.GetTaskGroup(ctx, groupID)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	tasks, err := m.store.ListTasksByGroup(ctx, tg.ID, true)
	if err != nil {
		return nil, err
	}
	openAsks, _ := m.store.ListOpenAsks(ctx, tg.ProjectRoot)
	asksByTask := make(map[string]int)
	for _, a := range openAsks {
		asksByTask[a.TaskID]++
	}
	wrr := newWaitingReasonResolver(m)
	wrr.groups[tg.ID] = tg
	wrr.groupsLoaded[tg.ID] = true

	taskItems := make([]protocol.TaskSummary, 0, len(tasks))
	for _, t := range tasks {
		s := toProtocolTaskSummary(t)
		s.OpenAskCount = asksByTask[t.ID]
		s.WaitingReason = wrr.resolve(ctx, t)
		taskItems = append(taskItems, s)
	}
	return &protocol.TaskGroupDetailResponse{
		MachineID: m.cfg.MachineID,
		Group:     toProtocolTaskGroupSummary(*tg, tasks),
		Tasks:     taskItems,
	}, nil
}

type waitingReasonResolver struct {
	mgr          *Manager
	groups       map[string]*TaskGroup
	groupsLoaded map[string]bool
	activeLocks  map[string]map[string]int
	regs         map[string]*ScopeRegistry
	regsLoaded   map[string]bool
	globalReg    *ScopeRegistry
	globalLoaded bool
	groupBotRuns map[string]int
}

func newWaitingReasonResolver(m *Manager) *waitingReasonResolver {
	return &waitingReasonResolver{
		mgr:          m,
		groups:       make(map[string]*TaskGroup),
		groupsLoaded: make(map[string]bool),
		activeLocks:  make(map[string]map[string]int),
		regs:         make(map[string]*ScopeRegistry),
		regsLoaded:   make(map[string]bool),
		groupBotRuns: make(map[string]int),
	}
}

func (r *waitingReasonResolver) getGroup(ctx context.Context, groupID string) *TaskGroup {
	if groupID == "" {
		return nil
	}
	if !r.groupsLoaded[groupID] {
		if tg, err := r.mgr.store.GetTaskGroup(ctx, groupID); err == nil {
			r.groups[groupID] = tg
		}
		r.groupsLoaded[groupID] = true
	}
	return r.groups[groupID]
}

func (r *waitingReasonResolver) getActiveLocks(ctx context.Context, scopeRoot string) map[string]int {
	if locks, ok := r.activeLocks[scopeRoot]; ok {
		return locks
	}
	locks, err := r.mgr.store.ActiveLockCounts(ctx, scopeRoot)
	if err != nil || locks == nil {
		locks = map[string]int{}
	}
	r.activeLocks[scopeRoot] = locks
	return locks
}

func (r *waitingReasonResolver) resolveBot(projectRoot, taskType, targetBotID string) *BotSpec {
	if projectRoot != "" {
		if !r.regsLoaded[projectRoot] {
			if reg, err := r.mgr.loadRegistryForScope(projectRoot); err == nil {
				r.regs[projectRoot] = reg
			}
			r.regsLoaded[projectRoot] = true
		}
		if bot := matchBotInRegistry(r.regs[projectRoot], taskType, targetBotID); bot != nil {
			return bot
		}
	}
	if !r.globalLoaded {
		if gReg, err := r.mgr.loadRegistryForScope(""); err == nil {
			r.globalReg = gReg
		}
		r.globalLoaded = true
	}
	return matchBotInRegistry(r.globalReg, taskType, targetBotID)
}

func (r *waitingReasonResolver) getGroupBotRunning(ctx context.Context, groupID, botID string) int {
	key := groupID + "|" + botID
	if cnt, ok := r.groupBotRuns[key]; ok {
		return cnt
	}
	cnt, _ := r.mgr.store.CountActiveRunsForBotInGroup(ctx, botID, groupID)
	r.groupBotRuns[key] = cnt
	return cnt
}

func (r *waitingReasonResolver) resolve(ctx context.Context, t Task) string {
	if t.Status == TaskStatusStaged {
		if t.ParentID == "" && t.TaskGroupID != "" {
			if tg := r.getGroup(ctx, t.TaskGroupID); tg != nil {
				if tg.Status == TaskGroupStatusDraft || tg.Status == TaskGroupStatusPendingApproval {
					return "waiting_group_approval"
				}
			}
		}
		return ""
	}
	if t.Status != TaskStatusReady {
		return ""
	}
	var tg *TaskGroup
	if t.TaskGroupID != "" {
		tg = r.getGroup(ctx, t.TaskGroupID)
		if tg != nil {
			switch tg.Status {
			case TaskGroupStatusDraft, TaskGroupStatusPendingApproval:
				return "waiting_group_approval"
			case TaskGroupStatusPaused:
				return "waiting_group_paused"
			}
		}
	}
	if len(t.DependsOn) > 0 {
		if ok, err := r.mgr.store.AreDependenciesCompleted(ctx, t.DependsOn, t.DependsMode); err == nil && !ok {
			return "waiting_dependencies"
		}
	}
	bot := r.resolveBot(t.ProjectRoot, t.Type, t.TargetBotID)
	if bot == nil {
		return ""
	}
	var groupCtx map[string]any
	if tg != nil {
		groupCtx = tg.Context
	}
	if locks, err := ResolveTaskLocks(*bot, t, groupCtx); err == nil && len(locks) > 0 {
		active := r.getActiveLocks(ctx, t.ProjectRoot)
		for _, lk := range locks {
			if active[lk.Key] >= lk.Limit {
				return "waiting_lock:" + lk.Key
			}
		}
	}
	if tg != nil {
		if limit, hasLimit := tg.BotLimits[bot.ID]; hasLimit {
			effLimit := limit
			if effLimit < 0 {
				effLimit = 0
			}
			if maxConc := bot.Budget.EffectiveConcurrency(); effLimit > maxConc {
				effLimit = maxConc
			}
			if r.getGroupBotRunning(ctx, tg.ID, bot.ID) >= effLimit {
				return "waiting_group_limit"
			}
		}
	}
	return ""
}
