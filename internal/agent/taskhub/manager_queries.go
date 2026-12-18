package taskhub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/66Ronghua99/Hydra/internal/protocol"
)

// --- Cron Triggers & Worktree Janitor (Phase 2) ---

func (m *Manager) EvaluateCronTriggers(ctx context.Context, now time.Time) int {
	if m.isReadOnly() {
		return 0
	}
	fired := 0
	for _, sc := range m.collectScopes(ctx) {
		reg, err := m.loadRegistryForScope(sc)
		if err != nil {
			continue
		}
		rep := ValidateRegistry(reg, m.cfg)
		for _, bot := range reg.Bots {
			if len(bot.Triggers) == 0 || rep.BotErrs[bot.ID] != "" {
				continue
			}
			trustStatus, enabled := m.trustStateForBot(ctx, bot)
			if trustStatus != TrustStatusTrusted || !enabled {
				continue
			}
			for _, tr := range bot.Triggers {
				sched, err := ParseCron(tr.Schedule)
				if err != nil {
					continue
				}
				var lastFired int64
				if cur, err := m.store.GetCronCursor(ctx, bot.ScopeRoot, bot.ID, tr.ID); err == nil {
					lastFired = cur.LastFiredAt
				}
				due, fireMinute, err := sched.IsDue(lastFired, now, tr.Timezone)
				if err != nil || !due {
					continue
				}
				creator := fmt.Sprintf("cron:%s:%s:%s", bot.ScopeRoot, bot.ID, tr.ID)
				if tr.EffectiveSkipIfRunning() {
					active, _ := m.store.HasActiveTaskByCreator(ctx, bot.ScopeRoot, creator)
					if active {
						_ = m.store.UpsertCronCursor(ctx, CronCursor{
							ScopeRoot:   bot.ScopeRoot,
							BotID:       bot.ID,
							TriggerID:   tr.ID,
							LastFiredAt: fireMinute.Unix(),
						})
						continue
					}
				}
				title := strings.TrimSpace(tr.Title)
				if title == "" {
					title = fmt.Sprintf("[%s] %s", bot.Name, tr.ID)
				}
				task, err := m.CreateTask(ctx, protocol.CreateTaskRequest{
					Type:        tr.TaskType,
					Title:       title,
					ProjectRoot: bot.ScopeRoot,
					TargetBotID: bot.ID,
					Fields:      tr.Fields,
					BodyMD:      tr.BodyMD,
				}, creator)
				if err == nil && task != nil {
					_ = m.store.UpsertCronCursor(ctx, CronCursor{
						ScopeRoot:   bot.ScopeRoot,
						BotID:       bot.ID,
						TriggerID:   tr.ID,
						LastFiredAt: fireMinute.Unix(),
						LastTaskID:  task.ID,
					})
					fired++
				}
			}
		}
	}
	return fired
}

func (m *Manager) RunWorktreeJanitor(ctx context.Context) int {
	if m.isReadOnly() {
		return 0
	}
	recs, err := m.store.ListWorktreeRecords(ctx, "")
	if err != nil {
		return 0
	}
	cleaned := 0
	now := m.nowFunc().Unix()
	for _, rec := range recs {
		if !rec.ExistsOnDisk || !IsTerminalTaskStatus(rec.TaskStatus) {
			continue
		}
		if active, err := m.store.HasWorktreeActiveRefs(ctx, rec.WorktreePath); err != nil || active {
			continue
		}
		if !m.tryReserveWorktree(ctx, rec.WorktreePath, "janitor:"+rec.WorktreePath) {
			continue
		}
		retainHours := 24
		if reg, err := m.loadRegistryForScope(rec.ProjectRoot); err == nil {
			if b, ok := reg.Bots[rec.BotID]; ok && b.Workspace.RetainHours > 0 {
				retainHours = b.Workspace.RetainHours
			}
		}
		lastActive := rec.CreatedAt
		if latest, lErr := m.store.LatestWorktreeActivityUnix(ctx, rec.WorktreePath); lErr == nil && latest > lastActive {
			lastActive = latest
		}
		if now-lastActive >= int64(retainHours)*3600 {
			if err := m.wt.Cleanup(ctx, rec.ProjectRoot, rec.WorktreePath); err == nil {
				cleaned++
			}
		}
		m.releaseWorktree(rec.WorktreePath, "janitor:"+rec.WorktreePath)
	}
	return cleaned
}

// --- Read / Phase 2 & 3 Management APIs ---

func (m *Manager) ListTasks(ctx context.Context, req protocol.ListTasksRequest) (*protocol.ListTasksResponse, error) {
	proj := req.ProjectRoot
	if proj != "" {
		if canon, _, err := CanonicalProjectRoot(proj); err == nil {
			proj = canon
		}
	}
	tasks, err := m.store.ListTasks(ctx, TaskFilter{
		Scope:           req.Scope,
		ProjectRoot:     proj,
		GroupID:         req.GroupID,
		TaskGroupID:     strings.TrimSpace(req.TaskGroupID),
		BotID:           req.BotID,
		Status:          req.Status,
		RootID:          req.RootID,
		IncludeArchived: req.IncludeArchived,
		Limit:           req.Limit,
	})
	if err != nil {
		return nil, err
	}
	openAsks, _ := m.store.ListOpenAsks(ctx, proj)
	asksByTask := make(map[string]int)
	askItems := make([]protocol.TaskAskItem, 0, len(openAsks))
	for _, a := range openAsks {
		asksByTask[a.TaskID]++
		askItems = append(askItems, toProtocolAsk(a))
	}
	wrr := newWaitingReasonResolver(m)
	items := make([]protocol.TaskSummary, 0, len(tasks))
	for _, t := range tasks {
		s := toProtocolTaskSummary(t)
		s.OpenAskCount = asksByTask[t.ID]
		s.WaitingReason = wrr.resolve(ctx, t)
		items = append(items, s)
	}
	return &protocol.ListTasksResponse{
		MachineID: m.cfg.MachineID,
		Tasks:     items,
		OpenAsks:  askItems,
	}, nil
}

func (m *Manager) GetTaskDetail(ctx context.Context, taskID string) (*protocol.TaskDetailResponse, error) {
	task, err := m.store.GetTask(ctx, taskID)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	runs, _ := m.store.ListRuns(ctx, task.ID)
	events, _ := m.store.ListEvents(ctx, task.ID, 300)
	asks, _ := m.store.ListAsksByTask(ctx, task.ID)
	children, _ := m.store.ListChildren(ctx, task.ID)

	runItems := make([]protocol.TaskRunSummary, 0, len(runs))
	for _, r := range runs {
		runItems = append(runItems, protocol.TaskRunSummary{
			ID:           r.ID,
			TaskID:       r.TaskID,
			BotID:        r.BotID,
			Attempt:      r.Attempt,
			AgentType:    r.AgentType,
			SessionID:    r.SessionID,
			WorktreePath: r.WorktreePath,
			BranchName:   r.BranchName,
			Status:       r.Status,
			ErrorMsg:     r.ErrorMsg,
			StartedAt:    r.StartedAt,
			FinishedAt:   r.FinishedAt,
		})
	}
	evItems := make([]protocol.TaskEventItem, 0, len(events))
	for _, e := range events {
		evItems = append(evItems, protocol.TaskEventItem{
			ID:        e.ID,
			TaskID:    e.TaskID,
			RunID:     e.RunID,
			Seq:       e.Seq,
			Kind:      e.Kind,
			Summary:   e.Summary,
			Detail:    e.Detail,
			CreatedAt: e.CreatedAt,
		})
	}
	askItems := make([]protocol.TaskAskItem, 0, len(asks))
	openCount := 0
	for _, a := range asks {
		if a.Status == AskStatusOpen {
			openCount++
		}
		askItems = append(askItems, toProtocolAsk(a))
	}
	wrr := newWaitingReasonResolver(m)
	childItems := make([]protocol.TaskSummary, 0, len(children))
	for _, c := range children {
		cs := toProtocolTaskSummary(c)
		cs.WaitingReason = wrr.resolve(ctx, c)
		childItems = append(childItems, cs)
	}

	ts := toProtocolTaskSummary(*task)
	ts.OpenAskCount = openCount
	ts.WaitingReason = wrr.resolve(ctx, *task)
	return &protocol.TaskDetailResponse{
		MachineID:       m.cfg.MachineID,
		Task:            ts,
		Fields:          task.Fields,
		BodyMD:          task.BodyMD,
		PermissionGrant: task.PermissionGrant,
		Runs:            runItems,
		Events:          evItems,
		Asks:            askItems,
		Children:        childItems,
	}, nil
}

func (m *Manager) ListWorktrees(ctx context.Context, projectRoot string) (*protocol.ListWorktreesResponse, error) {
	if projectRoot != "" {
		if canon, _, err := CanonicalProjectRoot(projectRoot); err == nil {
			projectRoot = canon
		}
	}
	recs, err := m.store.ListWorktreeRecords(ctx, projectRoot)
	if err != nil {
		return nil, err
	}
	return &protocol.ListWorktreesResponse{
		MachineID: m.cfg.MachineID,
		Worktrees: recs,
	}, nil
}

func (m *Manager) CleanupWorktree(ctx context.Context, req protocol.CleanupWorktreeRequest) error {
	if err := m.checkWritable(); err != nil {
		return err
	}
	canonWT := filepath.Clean(strings.TrimSpace(req.WorktreePath))
	if abs, err := filepath.Abs(canonWT); err == nil {
		canonWT = filepath.Clean(abs)
	}
	if eval, err := filepath.EvalSymlinks(canonWT); err == nil {
		canonWT = filepath.Clean(eval)
	}
	if active, err := m.store.HasWorktreeActiveRefs(ctx, canonWT); err != nil || active {
		return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "worktree is currently referenced by an active or queued task"}
	}
	if !m.tryReserveWorktree(ctx, canonWT, "cleanup:"+canonWT) {
		return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "worktree is currently reserved by an active run"}
	}
	defer m.releaseWorktree(canonWT, "cleanup:"+canonWT)
	if req.ProjectRoot != "" && !m.isPathAllowed(req.ProjectRoot) {
		return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project_root outside allowed_roots"}
	}
	return m.wt.Cleanup(ctx, req.ProjectRoot, canonWT)
}

func (m *Manager) GetTaskMetrics(ctx context.Context, req protocol.GetTaskMetricsRequest) (*protocol.TaskMetricsResponse, error) {
	proj := req.ProjectRoot
	if proj != "" {
		if canon, _, err := CanonicalProjectRoot(proj); err == nil {
			proj = canon
		}
	}
	return m.store.GetMetrics(ctx, m.cfg.MachineID, proj, req.WindowHours)
}

func (m *Manager) ArchiveTasks(ctx context.Context, req protocol.ArchiveTasksRequest) (*protocol.ArchiveTasksResponse, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	proj := req.ProjectRoot
	if proj != "" {
		if canon, _, err := CanonicalProjectRoot(proj); err == nil {
			proj = canon
		}
	}

	groupIDs, err := m.store.ListArchivableTaskGroupIDs(ctx, proj, req.OlderThanHours)
	if err != nil {
		return nil, err
	}

	archivedTasks := 0
	archivedGroups := 0
	for _, gid := range groupIDs {
		var (
			updatedTG *TaskGroup
			nTasks    int
			ok        bool
			gErr      error
		)
		func(groupID string) {
			unlockGroup := m.lockTaskGroup(groupID)
			defer unlockGroup()
			updatedTG, nTasks, ok, gErr = m.store.ArchiveDoneTaskGroup(ctx, groupID, req.OlderThanHours)
			if gErr == nil && ok && updatedTG != nil {
				summary := m.buildTaskGroupSummary(ctx, *updatedTG)
				m.emitTaskGroupUpdated(summary)
			}
		}(gid)
		if gErr != nil {
			return nil, gErr
		}
		if ok {
			archivedGroups++
			archivedTasks += nTasks
		}
	}

	standaloneArchived, purged, err := m.store.ArchiveStandaloneTasks(ctx, proj, req.OlderThanHours, req.PurgeArchived)
	if err != nil {
		return nil, err
	}
	return &protocol.ArchiveTasksResponse{
		Archived:       archivedTasks + standaloneArchived,
		ArchivedGroups: archivedGroups,
		Purged:         purged,
	}, nil
}

// --- Helpers ---

func (m *Manager) emitTaskUpdated(t Task) {
	m.emitEvent(protocol.EventTaskUpdated, toProtocolTaskSummary(t))
}

func (m *Manager) emitAskOpened(t Task, a TaskAsk, notify bool) {
	projName := ""
	if t.ProjectRoot != "" {
		projName = filepath.Base(t.ProjectRoot)
	}
	m.emitEvent(protocol.EventTaskAskOpened, protocol.TaskAskOpenedEvent{
		MachineID:   m.cfg.MachineID,
		MachineName: m.cfg.MachineName,
		ProjectName: projName,
		TaskTitle:   t.Title,
		Ask:         toProtocolAsk(a),
		Notify:      notify,
	})
}

func toProtocolTaskSummary(t Task) protocol.TaskSummary {
	projName := "Global"
	if t.ProjectRoot != "" {
		projName = filepath.Base(t.ProjectRoot)
	}
	return protocol.TaskSummary{
		ID:              t.ID,
		RootID:          t.RootID,
		ParentID:        t.ParentID,
		HopCount:        t.HopCount,
		Type:            t.Type,
		Title:           t.Title,
		ProjectRoot:     t.ProjectRoot,
		ProjectName:     projName,
		GroupID:         t.GroupID,
		TaskGroupID:     t.TaskGroupID,
		TargetBotID:     t.TargetBotID,
		AssignedBotID:   t.AssignedBotID,
		AssignedCLI:     t.AssignedCLI,
		Status:          t.Status,
		ActiveRunID:     t.ActiveRunID,
		ActiveSessionID: t.ActiveSessionID,
		BranchName:      t.BranchName,
		ResultSummary:   t.ResultSummary,
		Deliverables:    t.Deliverables,
		DependsOn:       t.DependsOn,
		DependsMode:     t.DependsMode,
		CreatedBy:       t.CreatedBy,
		Archived:        t.Archived,
		CreatedAt:       t.CreatedAt,
		UpdatedAt:       t.UpdatedAt,
		RuntimeOverride: t.RuntimeOverride,
	}
}

func toProtocolAsk(a TaskAsk) protocol.TaskAskItem {
	item := protocol.TaskAskItem{
		ID:         a.ID,
		TaskID:     a.TaskID,
		RunID:      a.RunID,
		Kind:       a.Kind,
		Prompt:     a.Prompt,
		Options:    a.Options,
		Context:    a.Context,
		Status:     a.Status,
		Resolution: a.Resolution,
		ResolvedBy: a.ResolvedBy,
		CreatedAt:  a.CreatedAt,
		ResolvedAt: a.ResolvedAt,
	}
	if a.Context != nil {
		if raw, ok := a.Context["interaction"]; ok && raw != nil {
			switch v := raw.(type) {
			case protocol.PendingInteraction:
				cp := v
				if cp.InteractionID != "" || cp.Kind != "" {
					item.Interaction = &cp
				}
			case *protocol.PendingInteraction:
				if v != nil && (v.InteractionID != "" || v.Kind != "") {
					cp := *v
					item.Interaction = &cp
				}
			default:
				if rawBytes, err := json.Marshal(v); err == nil {
					var pi protocol.PendingInteraction
					if err := json.Unmarshal(rawBytes, &pi); err == nil && (pi.InteractionID != "" || pi.Kind != "") {
						item.Interaction = &pi
					}
				}
			}
		}
	}
	return item
}

func mapStoreErr(err error) error {
	if errors.Is(err, ErrNotFound) {
		return &protocol.RPCError{Code: protocol.ErrNotFound, Message: "resource not found"}
	}
	if errors.Is(err, ErrGroupBusy) {
		return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "cannot archive task group with non-terminal tasks; cancel it first"}
	}
	if errors.Is(err, ErrConflict) {
		return &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
	}
	return err
}

func isNotFoundErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrNotFound) {
		return true
	}
	var rpcErr *protocol.RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrNotFound
}
