package watcher

import (
	"context"

	"github.com/66Ronghua99/Hydra/internal/agent/adapters"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func (m *Manager) suppressStaleRunningLocked(key string, updatedAt int64, status string) {
	if m.staleRunning == nil {
		m.staleRunning = make(map[string]staleRunningSuppression)
	}
	until := m.now().Unix()
	if updatedAt > until {
		until = updatedAt
	}
	if status == "" {
		status = "idle"
	}
	m.staleRunning[key] = staleRunningSuppression{
		untilUnix: until,
		status:    status,
	}
}

func (m *Manager) clearStaleRunning(key string) {
	m.mu.Lock()
	delete(m.staleRunning, key)
	m.mu.Unlock()
}

// ClearNativeTurnError clears any cached in-memory turn error for a session after a clean completion or retry.
func (m *Manager) ClearNativeTurnError(agentType, sessionID string) {
	key := m.runs.Key(agentType, sessionID)
	m.mu.Lock()
	delete(m.nativeErrors, key)
	m.mu.Unlock()
}

func effectiveErrorTimestamp(lastErrorAt, updatedAt int64) int64 {
	if lastErrorAt > 0 {
		return lastErrorAt
	}
	if updatedAt > 0 {
		return updatedAt
	}
	return 0
}

func isErrorDismissed(lastErrorAt, updatedAt, dismissedErrorAt int64) bool {
	if dismissedErrorAt <= 0 {
		return false
	}
	return effectiveErrorTimestamp(lastErrorAt, updatedAt) <= dismissedErrorAt
}

func (m *Manager) hasNativeError(key string) bool {
	m.mu.RLock()
	_, ok := m.nativeErrors[key]
	m.mu.RUnlock()
	return ok
}

// DismissSessionError persists a per-session error dismissal watermark, clears
// runtime and watcher in-memory error state (without interrupting running or
// waiting_input sessions), and immediately emits session.updated.
func (m *Manager) DismissSessionError(ctx context.Context, agentType, sessionID string) error {
	if m.state == nil {
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: "state store not configured"}
	}
	key := m.runs.Key(agentType, sessionID)
	nowUnix := m.now().Unix()

	dismissedAt := nowUnix
	rtBusy := false
	if rt := m.runtimeMgr(); rt != nil {
		if ov, ok := rt.OverlaySummary(agentType, sessionID); ok {
			if ov.Status == "running" || ov.Status == "waiting_input" || ov.PendingInteractionCount > 0 {
				rtBusy = true
			} else if ov.LastErrorAt > dismissedAt {
				dismissedAt = ov.LastErrorAt
			}
		}
	}

	m.mu.RLock()
	cur, hasCur := m.sessions[key]
	ne, hasNE := m.nativeErrors[key]
	m.mu.RUnlock()

	if rtBusy || m.isSessionRunning(agentType, sessionID) ||
		(hasCur && (cur.rec.Status == "running" || cur.rec.Status == "waiting_input")) {
		m.NotifySessionStateChanged(ctx, agentType, sessionID)
		return nil
	}

	if hasCur {
		if cur.rec.Status == "error" {
			if errAt := effectiveErrorTimestamp(cur.rec.LastErrorAt, cur.rec.UpdatedAt); errAt > dismissedAt {
				dismissedAt = errAt
			}
		} else if cur.rec.LastErrorAt > dismissedAt {
			dismissedAt = cur.rec.LastErrorAt
		}
	}
	if hasNE && ne.occurredAt > dismissedAt {
		dismissedAt = ne.occurredAt
	}

	if err := m.state.DismissError(agentType, sessionID, dismissedAt); err != nil {
		return err
	}

	if rt := m.runtimeMgr(); rt != nil {
		if clearedErrAt, _ := rt.ClearSessionError(ctx, agentType, sessionID); clearedErrAt > dismissedAt {
			dismissedAt = clearedErrAt
			if err := m.state.DismissError(agentType, sessionID, dismissedAt); err != nil {
				return err
			}
		}
	}

	m.mu.Lock()
	if curNE, ok := m.nativeErrors[key]; ok && curNE.occurredAt <= dismissedAt {
		delete(m.nativeErrors, key)
	}
	if sup, ok := m.staleRunning[key]; ok && sup.status == "error" {
		sup.status = "idle"
		m.staleRunning[key] = sup
	}
	if latest, ok := m.sessions[key]; ok && latest.rec.Status == "error" {
		if isErrorDismissed(latest.rec.LastErrorAt, latest.rec.UpdatedAt, dismissedAt) {
			latest.rec.Status = "idle"
			latest.rec.LastError = ""
			latest.rec.LastErrorAt = 0
			m.sessions[key] = latest
		}
	}
	m.mu.Unlock()

	m.NotifySessionStateChanged(ctx, agentType, sessionID)
	return nil
}

// MarkNativeTurnFailed resets a cached session's status to "error" and records its sanitized
// ephemeral diagnostic error when a native turn/process fails before disk reflects completion.
func (m *Manager) MarkNativeTurnFailed(ctx context.Context, agentType, sessionID, errMsg string) {
	key := m.runs.Key(agentType, sessionID)
	cleanErr := protocol.SanitizeErrorSummary(errMsg)
	if cleanErr == "" {
		cleanErr = "Agent turn failed"
	}
	nowUnix := m.now().Unix()
	var emitCS cachedSession
	var found bool
	m.mu.Lock()
	var updatedAt, baseSeq, baseUserSeq int64
	if cur, ok := m.sessions[key]; ok {
		updatedAt = cur.rec.UpdatedAt
		baseSeq = cur.rec.LatestAssistantSeq
		baseUserSeq = cur.rec.LatestUserSeq
		cur.rec.Status = "error"
		cur.rec.LastError = cleanErr
		cur.rec.LastErrorAt = nowUnix
		m.sessions[key] = cur
		emitCS = cur
		found = true
	}
	baselineUpdatedAt := nowUnix
	if updatedAt > baselineUpdatedAt {
		baselineUpdatedAt = updatedAt
	}
	if m.nativeErrors == nil {
		m.nativeErrors = make(map[string]nativeSessionError)
	}
	m.nativeErrors[key] = nativeSessionError{
		message:           cleanErr,
		occurredAt:        nowUnix,
		baselineUpdatedAt: baselineUpdatedAt,
		baselineSeq:       baseSeq,
		baselineUserSeq:   baseUserSeq,
	}
	m.suppressStaleRunningLocked(key, updatedAt, "error")
	m.mu.Unlock()
	if found {
		m.emitSessionUpdated(ctx, emitCS, nil)
	}
}

func (m *Manager) applyNativeErrorLocked(key string, rec *adapters.SessionRecord) bool {
	ne, hasErr := m.nativeErrors[key]
	if !hasErr {
		return false
	}
	if rec.Status == "running" {
		delete(m.nativeErrors, key)
		return false
	}
	baselineUpdatedAt := ne.baselineUpdatedAt
	if baselineUpdatedAt == 0 {
		baselineUpdatedAt = ne.occurredAt
	}
	if rec.UpdatedAt <= baselineUpdatedAt {
		if rec.LatestAssistantSeq > ne.baselineSeq {
			ne.baselineSeq = rec.LatestAssistantSeq
		}
		if rec.LatestUserSeq > ne.baselineUserSeq {
			ne.baselineUserSeq = rec.LatestUserSeq
		}
		m.nativeErrors[key] = ne
	} else if rec.LatestAssistantSeq > ne.baselineSeq || rec.LatestUserSeq > ne.baselineUserSeq {
		delete(m.nativeErrors, key)
		return false
	}
	rec.Status = "error"
	if rec.LastError == "" {
		rec.LastError = ne.message
		rec.LastErrorAt = ne.occurredAt
	}
	return true
}
