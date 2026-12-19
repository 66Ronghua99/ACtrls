package watcher

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/adapters"
	"github.com/66Ronghua99/Hydra/internal/agent/clidesc"
	"github.com/66Ronghua99/Hydra/internal/agent/presence"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/agent/store"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func (m *Manager) handleTurnCompleted(ctx context.Context, cs cachedSession, st store.SessionState) {
	if st.Hidden {
		return
	}
	rec := cs.rec
	key := m.runs.Key(rec.AgentType, rec.SessionID)
	snap := m.samplePresence(ctx, cs.paneID)
	decision := presence.EvaluateTurnCompletion(st.LastOrigin, st.Watched, snap, int64(m.cfg.IdleThresholdSec))
	if decision == presence.DecisionNotifyNow {
		m.cancelGraceTimer(key)
		m.emitTurnCompleted(ctx, rec, true)
		_ = m.state.MarkRemoteOrigin(rec.AgentType, rec.SessionID, false)
		return
	}
	if decision == presence.DecisionWaitGrace {
		targetSeq := st.LastContentSeq
		if targetSeq <= 0 {
			return
		}
		grace := time.Duration(m.cfg.GraceWindowSec) * time.Second
		if grace <= 0 {
			grace = 25 * time.Second
		}
		parentCtx := m.graceParentCtx(ctx)
		if parentCtx.Err() != nil {
			return
		}
		m.startGraceTimer(parentCtx, key, cs, targetSeq, st.LastContentHash, snap, grace)
	}
}

func (m *Manager) startGraceTimer(
	parentCtx context.Context,
	key string,
	cs cachedSession,
	targetSeq int64,
	targetHash string,
	beforeSnap presence.ActivitySnapshot,
	grace time.Duration,
) {
	rec := cs.rec

	m.graceMu.Lock()
	if m.graceStopping {
		m.graceMu.Unlock()
		return
	}
	if existing, ok := m.graces[key]; ok {
		if existing.seq > targetSeq || (existing.seq == targetSeq && existing.hash == targetHash) {
			m.graceMu.Unlock()
			return
		}
		existing.cancel()
	}
	graceCtx, cancel := context.WithCancel(parentCtx)
	entry := &activeGrace{
		seq:    targetSeq,
		hash:   targetHash,
		cancel: cancel,
	}
	m.graces[key] = entry
	m.graceWG.Add(1)
	m.graceMu.Unlock()

	go func() {
		defer m.graceWG.Done()
		defer cancel()
		defer func() {
			m.graceMu.Lock()
			if m.graces[key] == entry {
				delete(m.graces, key)
			}
			m.graceMu.Unlock()
		}()

		timer := time.NewTimer(grace)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-graceCtx.Done():
			return
		}

		// Re-check current session cache and persisted cursors before sampling presence.
		curCS, ok := m.getCachedSession(key)
		if !ok || curCS.rec.Status == "running" || m.isSessionRunning(rec.AgentType, rec.SessionID) {
			return
		}
		curSt, err := m.state.Get(rec.AgentType, rec.SessionID)
		if err != nil || curSt == nil || curSt.LastReadSeq >= targetSeq || curSt.LastContentSeq > targetSeq || (curSt.LastContentSeq == targetSeq && curSt.LastContentHash != targetHash) {
			return
		}

		afterSnap := m.samplePresence(graceCtx, curCS.paneID)
		if graceCtx.Err() != nil {
			return
		}
		if presence.EvaluateAfterGrace(beforeSnap, afterSnap) == presence.DecisionAutoRead {
			_ = m.state.MarkRead(rec.AgentType, rec.SessionID, targetSeq)
			if updatedSt, getErr := m.state.Get(rec.AgentType, rec.SessionID); getErr == nil && updatedSt != nil {
				var emitCS cachedSession
				var found bool
				m.mu.Lock()
				if cur, ok := m.sessions[key]; ok {
					cur.hasUnread = updatedSt.HasUnread() && !cur.effectiveAutomated && cur.rec.Status != "running" && cur.rec.Status != "waiting_input"
					m.sessions[key] = cur
					emitCS = cur
					found = true
				}
				m.mu.Unlock()
				if found {
					m.emitSessionUpdated(graceCtx, emitCS, updatedSt)
				}
			}
			return
		}

		// Re-verify fresh session cache and state right before emitting notification.
		curCS, ok = m.getCachedSession(key)
		if !ok || curCS.rec.Status == "running" || m.isSessionRunning(rec.AgentType, rec.SessionID) {
			return
		}
		curSt, err = m.state.Get(rec.AgentType, rec.SessionID)
		if err != nil || curSt == nil || curSt.LastReadSeq >= targetSeq || curSt.LastContentSeq > targetSeq || (curSt.LastContentSeq == targetSeq && curSt.LastContentHash != targetHash) {
			return
		}
		if graceCtx.Err() != nil {
			return
		}
		m.emitSessionUpdated(graceCtx, curCS, curSt)
		m.emitTurnCompleted(graceCtx, curCS.rec, true)
	}()
}

func (m *Manager) cancelGraceTimer(key string) {
	m.graceMu.Lock()
	entry, ok := m.graces[key]
	if ok {
		delete(m.graces, key)
	}
	m.graceMu.Unlock()
	if ok && entry != nil {
		entry.cancel()
	}
}

func (m *Manager) stopAllGraceTimers() {
	m.graceMu.Lock()
	m.graceStopping = true
	entries := make([]*activeGrace, 0, len(m.graces))
	for k, e := range m.graces {
		entries = append(entries, e)
		delete(m.graces, k)
	}
	m.graceMu.Unlock()
	for _, e := range entries {
		e.cancel()
	}
}

func (m *Manager) graceParentCtx(fallback context.Context) context.Context {
	m.lifeMu.Lock()
	defer m.lifeMu.Unlock()
	if m.startCtx != nil {
		return m.startCtx
	}
	if fallback != nil {
		return fallback
	}
	return m.baseCtx
}

// samplePresence queries live tmux pane state for paneID (when present) so
// EvaluateAfterGrace compares fresh post-grace activity against pre-grace activity.
func (m *Manager) samplePresence(ctx context.Context, paneID string) presence.ActivitySnapshot {
	snap := presence.ActivitySnapshot{}
	if paneID != "" && m.tmux != nil {
		if panes, err := m.tmux.ListPanes(ctx); err == nil {
			for _, p := range panes {
				if p.PaneID == paneID {
					snap.HasTmux = true
					snap.TmuxAttached = p.Attached
					snap.TmuxIdleSec = p.ClientIdleSec
					return snap
				}
			}
		}
	}
	if m.sampleDesktopIdle != nil {
		if idle, ok := m.sampleDesktopIdle(ctx); ok {
			snap.HasDesktopHID = true
			snap.DesktopIdleSec = idle
		}
	}
	return snap
}

func (m *Manager) buildSummary(cs cachedSession, st *store.SessionState) protocol.SessionSummary {
	if st == nil && m.state != nil {
		st, _ = m.state.Get(cs.rec.AgentType, cs.rec.SessionID)
	}
	var lastRead, lastContent, lastUser int64
	var contentHash string
	var hasUnread, watched, pinned, everRemote bool
	var permMode, model, effort, agentMode string
	if st != nil {
		lastRead = st.LastReadSeq
		lastContent = st.LastContentSeq
		lastUser = st.LastUserSeq
		if len(st.LastContentHash) > 16 {
			contentHash = st.LastContentHash[:16]
		} else {
			contentHash = st.LastContentHash
		}
		hasUnread = st.HasUnread()
		watched = st.Watched
		pinned = st.Pinned
		everRemote = st.EverRemote
		permMode = st.PermissionMode
		model = st.Model
		effort = st.Effort
		agentMode = st.AgentMode
	}
	key := m.runs.Key(cs.rec.AgentType, cs.rec.SessionID)
	if st == nil || st.PendingRewindBeforeSeq <= 0 {
		if pendingSeq := m.effectivePendingUserSeq(key); pendingSeq > lastUser {
			lastUser = pendingSeq
		}
	}
	isBot := m.isBotOrInternalSession(cs.rec.AgentType, cs.rec.SessionID, cs.rec.ProjectPath)
	effectiveAutomated := (cs.rec.IsAutomated || m.isChildAutomated(key)) && !everRemote
	status := cs.rec.Status
	lastError := cs.rec.LastError
	lastErrorAt := cs.rec.LastErrorAt
	if status == "error" && st != nil && !m.hasNativeError(key) && isErrorDismissed(lastErrorAt, cs.rec.UpdatedAt, st.DismissedErrorAt) {
		status = "idle"
		lastError = ""
		lastErrorAt = 0
	}
	lastActivityAt := cs.rec.UpdatedAt
	controlMode := cs.mode
	var pendingInteractionCount int
	if rt := m.runtimeMgr(); rt != nil {
		if ov, ok := rt.OverlaySummary(cs.rec.AgentType, cs.rec.SessionID); ok {
			if ov.LastActivityAt > 0 {
				lastActivityAt = ov.LastActivityAt
			}
			switch ov.Status {
			case "running", "waiting_input":
				status = ov.Status
				lastError = ""
				lastErrorAt = 0
				effectiveAutomated = false
			case "error":
				status = "error"
				if ov.LastError != "" {
					lastError = ov.LastError
					lastErrorAt = ov.LastErrorAt
				}
			case "idle":
				if cs.rec.AppDataDir != "" && status == "running" && cs.rec.UpdatedAt > ov.LastActivityAt {
					// External host (e.g. Orca) started a newer turn on disk; do not mask with stale idle overlay.
				} else if clidesc.HasBackgroundRunState(cs.rec.AgentType) &&
					cs.rawAdapterStatus == "running" &&
					m.isBackgroundRunningFresh(key, cs.rawAdapterUpdatedAt, ov.LastTurnStartedAt) {
					status = "running"
					lastError = ""
					lastErrorAt = 0
				} else if ov.HasExecutedTurn {
					status = "idle"
					lastError = ""
					lastErrorAt = 0
				} else if status != "error" {
					status = "idle"
				}
			default:
				if ov.Status != "" {
					status = ov.Status
				}
			}
			if ov.PermissionMode != "" {
				permMode = ov.PermissionMode
			}
			if ov.Model != "" {
				model = ov.Model
			}
			if ov.Effort != "" {
				effort = ov.Effort
			}
			if ov.AgentMode != "" {
				agentMode = ov.AgentMode
			}
			pendingInteractionCount = ov.PendingInteractionCount
			if controlMode != "local_tmux" {
				controlMode = "native"
			}
		} else if controlMode == "managed" && rt.HasNativeDriver(cs.rec.AgentType) {
			controlMode = "native"
		}
	}
	if status != "waiting_input" && m.isSessionRunning(cs.rec.AgentType, cs.rec.SessionID) {
		status = "running"
		lastError = ""
		lastErrorAt = 0
		effectiveAutomated = false
	}
	if status != "error" {
		lastError = ""
		lastErrorAt = 0
	}
	if isBot {
		effectiveAutomated = true
	}
	if effectiveAutomated || status == "running" || status == "waiting_input" {
		hasUnread = false
	}
	var runningSince int64
	if status == "running" || status == "waiting_input" {
		runningSince = cs.rec.UpdatedAt
	}
	title := cs.rec.Title
	if st != nil && strings.TrimSpace(st.SeededTitle) != "" {
		if strings.TrimSpace(title) == "" || strings.HasPrefix(strings.TrimSpace(title), rebindContextStartTag) || strings.HasPrefix(strings.TrimSpace(st.SeededTitle), "Fork: ") {
			title = strings.TrimSpace(st.SeededTitle)
		}
	} else if strings.HasPrefix(strings.TrimSpace(title), rebindContextStartTag) {
		title = adapters.TruncatePreview(stripRebindContextEnvelope(title), 60)
	}
	return protocol.SessionSummary{
		MachineID:               m.cfg.MachineID,
		AgentType:               cs.rec.AgentType,
		ProjectID:               projectID(cs.rec.ProjectPath),
		ProjectName:             projectName(cs.rec.ProjectPath),
		ProjectPath:             cs.rec.ProjectPath,
		IsGitRepo:               isGitRepo(cs.rec.ProjectPath),
		SessionID:               cs.rec.SessionID,
		Title:                   title,
		Status:                  status,
		ControlMode:             controlMode,
		ExternalSource:          cs.rec.ExternalSource,
		PaneID:                  cs.paneID,
		PermissionMode:          permMode,
		Model:                   model,
		Effort:                  effort,
		AgentMode:               agentMode,
		PendingInteractionCount: pendingInteractionCount,
		QueuedPromptCount:       m.queuedPromptCount(key),
		LastContentSeq:          lastContent,
		LastReadSeq:             lastRead,
		LastUserSeq:             lastUser,
		ContentHash:             contentHash,
		HasUnread:               hasUnread,
		Watched:                 watched,
		Pinned:                  pinned,
		IsAutomated:             effectiveAutomated,
		IsBot:                   isBot,
		LastCompletedAt:         cs.rec.UpdatedAt,
		RunningSince:            runningSince,
		LastActivityAt:          lastActivityAt,
		LastError:               lastError,
		LastErrorAt:             lastErrorAt,
		Preview:                 adapters.TruncatePreview(cs.rec.LatestAssistantMarkdown, 160),
	}
}

// NotifySessionStateChanged synchronizes the in-memory session cache after an RPC
// or runtime state mutation (mark_read, set_watch, set_pin, set_session_config,
// waiting_input), cancels any obsolete grace timer, and emits a full session.updated summary.
func (m *Manager) NotifySessionStateChanged(ctx context.Context, agentType, sessionID string) bool {
	var st *store.SessionState
	if m.state != nil {
		st, _ = m.state.Get(agentType, sessionID)
	}
	key := m.runs.Key(agentType, sessionID)
	if st != nil && !st.HasUnread() {
		m.cancelGraceTimer(key)
	}
	var overlay runtime.SessionOverlay
	var hasOverlay bool
	if rt := m.runtimeMgr(); rt != nil {
		overlay, hasOverlay = rt.OverlaySummary(agentType, sessionID)
	}
	var emitCS cachedSession
	var found bool
	var curProjectPath string
	m.mu.RLock()
	if cur, ok := m.sessions[key]; ok {
		curProjectPath = cur.rec.ProjectPath
	}
	m.mu.RUnlock()
	isBot := m.isBotOrInternalSession(agentType, sessionID, curProjectPath)
	m.mu.Lock()
	if cur, ok := m.sessions[key]; ok {
		prevStatus := cur.rec.Status
		cur.isBot = isBot
		if isBot {
			cur.effectiveAutomated = true
		}
		if hasOverlay && overlay.Status != "" {
			switch overlay.Status {
			case "running", "waiting_input":
				cur.rec.Status = overlay.Status
				cur.rec.LastError = ""
				cur.rec.LastErrorAt = 0
				delete(m.nativeErrors, key)
				if cur.rec.ProjectPath != "" {
					m.recentRuntimePaths[filepath.Clean(cur.rec.ProjectPath)] = m.now()
				}
			case "error":
				cur.rec.Status = "error"
				if overlay.LastError != "" {
					cur.rec.LastError = overlay.LastError
					cur.rec.LastErrorAt = overlay.LastErrorAt
				}
			case "idle":
				bgFresh := clidesc.HasBackgroundRunState(agentType) &&
					cur.rawAdapterStatus == "running" &&
					m.isBackgroundRunningFreshLocked(key, cur.rawAdapterUpdatedAt, overlay.LastTurnStartedAt)
				if bgFresh {
					cur.rec.Status = "running"
					cur.rec.LastError = ""
					cur.rec.LastErrorAt = 0
					delete(m.nativeErrors, key)
				} else if overlay.HasExecutedTurn {
					cur.rec.Status = "idle"
					cur.rec.LastError = ""
					cur.rec.LastErrorAt = 0
					delete(m.nativeErrors, key)
				} else if cur.rec.Status != "error" {
					cur.rec.Status = "idle"
				}
			default:
				cur.rec.Status = overlay.Status
			}
		}
		if cur.rec.Status == "error" && !(hasOverlay && overlay.Status == "error") {
			if _, hasNE := m.nativeErrors[key]; !hasNE && st != nil && isErrorDismissed(cur.rec.LastErrorAt, cur.rec.UpdatedAt, st.DismissedErrorAt) {
				cur.rec.Status = "idle"
				cur.rec.LastError = ""
				cur.rec.LastErrorAt = 0
			}
		}
		if (prevStatus == "running" || prevStatus == "waiting_input") && cur.rec.Status == "idle" {
			cur.pendingTurnEval = true
		} else if cur.rec.Status == "running" || cur.rec.Status == "waiting_input" || cur.rec.Status == "error" {
			cur.pendingTurnEval = false
		}
		if st != nil {
			cur.hasUnread = st.HasUnread() && !cur.effectiveAutomated && cur.rec.Status != "running" && cur.rec.Status != "waiting_input"
		}
		m.sessions[key] = cur
		emitCS = cur
		found = true
	}
	m.mu.Unlock()
	if found {
		m.emitSessionUpdated(ctx, emitCS, st)
	}
	return found
}

func (m *Manager) emitSessionUpdated(ctx context.Context, cs cachedSession, st *store.SessionState) {
	if m.emit == nil {
		return
	}
	if st == nil && m.state != nil {
		st, _ = m.state.Get(cs.rec.AgentType, cs.rec.SessionID)
	}
	if st != nil && st.Hidden {
		return
	}
	summary := m.buildSummary(cs, st)
	_ = m.emit(ctx, "session.updated", summary)
}

func (m *Manager) emitTurnCompleted(ctx context.Context, rec adapters.SessionRecord, notify bool) {
	if m.emit == nil {
		return
	}
	_ = m.emit(ctx, "session.turn_completed", protocol.TurnCompletedEvent{
		MachineID:   m.cfg.MachineID,
		MachineName: m.cfg.MachineName,
		AgentType:   rec.AgentType,
		ProjectName: projectName(rec.ProjectPath),
		SessionID:   rec.SessionID,
		Title:       rec.Title,
		Status:      rec.Status,
		Preview:     adapters.TruncatePreview(rec.LatestAssistantMarkdown, 160),
		CompletedAt: time.Now().Unix(),
		Notify:      notify,
	})
}
