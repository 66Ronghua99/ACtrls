package watcher

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/cory/actrls/internal/agent/adapters"
	"github.com/cory/actrls/internal/agent/store"
	"github.com/cory/actrls/internal/agent/tmux"
	"github.com/cory/actrls/internal/protocol"
	"github.com/google/uuid"
)

func (m *Manager) tryAcquireTmuxOp(key string) bool {
	m.tmuxOpsMu.Lock()
	defer m.tmuxOpsMu.Unlock()
	if m.tmuxBusy == nil {
		m.tmuxBusy = make(map[string]bool)
	}
	if m.tmuxBusy[key] {
		return false
	}
	m.tmuxBusy[key] = true
	return true
}

func (m *Manager) releaseTmuxOp(key string) {
	m.tmuxOpsMu.Lock()
	delete(m.tmuxBusy, key)
	m.tmuxOpsMu.Unlock()
}

func (m *Manager) isTmuxOpBusy(key string) bool {
	m.tmuxOpsMu.Lock()
	busy := m.tmuxBusy[key]
	m.tmuxOpsMu.Unlock()
	return busy
}

func (m *Manager) triggerAsyncReap(runCtx context.Context) {
	m.tmuxOpsMu.Lock()
	if m.reaperRunning {
		m.tmuxOpsMu.Unlock()
		return
	}
	m.reaperRunning = true
	m.tmuxOpsMu.Unlock()

	m.lifeMu.Lock()
	if m.stopping || runCtx.Err() != nil {
		m.lifeMu.Unlock()
		m.tmuxOpsMu.Lock()
		m.reaperRunning = false
		m.tmuxOpsMu.Unlock()
		return
	}
	m.bgWG.Add(1)
	m.lifeMu.Unlock()

	go func() {
		defer m.bgWG.Done()
		defer func() {
			m.tmuxOpsMu.Lock()
			m.reaperRunning = false
			m.tmuxOpsMu.Unlock()
		}()
		m.ReapIdleManagedPanes(runCtx)
	}()
}

func (m *Manager) ensureManagedTmuxReady(adapter adapters.AgentAdapter) (adapters.InteractiveAdapter, *protocol.RPCError) {
	if !m.cfg.IsManagedTmuxAllowed() {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "managed tmux launch is disabled by local machine policy"}
	}
	if m.tmux == nil || !m.tmux.Available() {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "tmux is not installed on this machine"}
	}
	ia, ok := adapter.(adapters.InteractiveAdapter)
	if !ok {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "adapter does not support interactive tmux mode"}
	}
	return ia, nil
}

func formatManagedWindowName(agentType, projectPath, id string) string {
	shortID := strings.TrimSpace(id)
	if len(shortID) > 6 {
		shortID = shortID[:6]
	}
	proj := projectName(projectPath)
	if len(proj) > 16 {
		proj = proj[:16]
	}
	return tmux.SanitizeWindowName(fmt.Sprintf("%s-%s-%s", agentType, proj, shortID))
}

func (m *Manager) isPendingManagedPane(paneID string) bool {
	if strings.TrimSpace(paneID) == "" {
		return false
	}
	m.pendingMu.Lock()
	defer m.pendingMu.Unlock()
	for _, pc := range m.pendingCreates {
		if pc.isTmux && pc.managedPaneID == paneID && pc.claimedSessionID == "" {
			return true
		}
	}
	return false
}

func (m *Manager) pendingManagedPaneForSession(agentType, sessionID string) string {
	m.pendingMu.Lock()
	defer m.pendingMu.Unlock()
	for _, pc := range m.pendingCreates {
		if pc.isTmux && pc.agentType == agentType && pc.managedPaneID != "" &&
			(pc.pendingID == sessionID || pc.claimedSessionID == sessionID) {
			return pc.managedPaneID
		}
	}
	return ""
}

func (m *Manager) findPendingManagedCreateForClose(agentType, sessionID, paneID string) *pendingCreate {
	m.pendingMu.Lock()
	defer m.pendingMu.Unlock()
	for _, pc := range m.pendingCreates {
		if pc.isTmux && pc.agentType == agentType && pc.pendingID == sessionID && pc.managedPaneID == paneID {
			return pc
		}
	}
	return nil
}

func (m *Manager) setPendingManagedPaneID(pc *pendingCreate, paneID string) string {
	m.pendingMu.Lock()
	pc.managedPaneID = paneID
	claimedID := pc.claimedSessionID
	m.pendingMu.Unlock()
	return claimedID
}

// managedPaneMatchesRow validates that a live tmux pane genuinely matches the
// persisted managed_pane_id row (session name, CLI binary, bound session ID,
// and project path when cached) so pane ID reuse after a tmux server restart
// can never kill another active session's pane.
func (m *Manager) managedPaneMatchesRow(managedSession string, row store.SessionState, p tmux.PaneInfo, cs cachedSession, hasCS bool) bool {
	if p.SessionName != managedSession {
		return false
	}
	if adapter, ok := m.adapters[row.AgentType]; ok && adapter != nil {
		if p.CurrentCommand != adapter.BinaryName() {
			return false
		}
	}
	if p.BoundSessionID != "" && p.BoundSessionID != row.SessionID {
		return false
	}
	if hasCS && cs.rec.ProjectPath != "" && !samePath(p.CurrentPath, cs.rec.ProjectPath) {
		return false
	}
	return true
}

// ensureManagedWindowCapacity enforces max_managed_tmux_windows under m.spawnMu.
// If at capacity, it tries to evict the oldest idle + unattached ACtrls-owned pane.
func (m *Manager) ensureManagedWindowCapacity(ctx context.Context) *protocol.RPCError {
	maxWins := m.cfg.EffectiveMaxManagedTmuxWindows()
	managedSession := m.cfg.EffectiveManagedTmuxSession()

	panes, err := m.tmux.ListPanes(ctx)
	if err != nil {
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	liveManaged := make(map[string]tmux.PaneInfo)
	for _, p := range panes {
		if p.SessionName == managedSession {
			liveManaged[p.PaneID] = p
		}
	}
	if len(liveManaged) < maxWins {
		return nil
	}

	if m.state == nil {
		return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "managed tmux window limit reached; close an idle pane or run headless"}
	}
	rows, err := m.state.ListManagedPanes()
	if err != nil {
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}

	type candidate struct {
		row        store.SessionState
		lastActive int64
	}
	nowUnix := m.now().Unix()
	reapSec := int64(m.cfg.EffectiveTmuxIdleReapSec())
	var candidates []candidate
	for _, row := range rows {
		key := m.runs.Key(row.AgentType, row.SessionID)
		p, alive := liveManaged[row.ManagedPaneID]
		cs, hasCS := m.getCachedSession(key)
		if !alive || !m.managedPaneMatchesRow(managedSession, row, p, cs, hasCS) {
			if !m.isPendingManagedPane(row.ManagedPaneID) && !m.isTmuxOpBusy(key) {
				_ = m.state.ClearManagedPaneIfMatch(row.AgentType, row.SessionID, row.ManagedPaneID)
			}
			continue
		}
		if m.isPendingManagedPane(row.ManagedPaneID) || m.isTmuxOpBusy(key) {
			continue
		}
		if p.Attached && p.ClientIdleSec < reapSec {
			continue
		}
		if hasCS && (cs.rec.Status == "running" || cs.rec.Status == "waiting_input") {
			continue
		}
		if m.isSessionRunning(row.AgentType, row.SessionID) {
			continue
		}
		lastActive := computeManagedLastActive(row, cs, hasCS, p, nowUnix)
		candidates = append(candidates, candidate{row: row, lastActive: lastActive})
	}
	if len(candidates) == 0 {
		return &protocol.RPCError{
			Code:    protocol.ErrSessionBusy,
			Message: "managed tmux window limit reached; close an idle pane or run headless",
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].lastActive != candidates[j].lastActive {
			return candidates[i].lastActive < candidates[j].lastActive
		}
		return candidates[i].row.ManagedPaneID < candidates[j].row.ManagedPaneID
	})

	for _, cand := range candidates {
		victim := cand.row
		vKey := m.runs.Key(victim.AgentType, victim.SessionID)
		if !m.tryAcquireTmuxOp(vKey) {
			continue
		}
		err := m.gracefulCloseManagedPane(ctx, managedSession, victim.AgentType, victim.SessionID, victim.ManagedPaneID, "tmux_reap_lru")
		m.releaseTmuxOp(vKey)
		if err != nil {
			return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
		}
		return nil
	}
	return &protocol.RPCError{
		Code:    protocol.ErrSessionBusy,
		Message: "managed tmux window limit reached; close an idle pane or run headless",
	}
}

func (m *Manager) waitAndInjectInitialPrompt(ctx context.Context, adapter adapters.AgentAdapter, paneID, text string) error {
	timeout := m.promptReadyTimeout
	if timeout <= 0 {
		timeout = defaultPromptReadyTimeout
	}
	poll := m.promptReadyPoll
	if poll <= 0 {
		poll = defaultPromptReadyPoll
	}

	deadline := time.Now().Add(timeout)
	for {
		panes, err := m.tmux.ListPanes(ctx)
		if err != nil {
			return err
		}
		var found *tmux.PaneInfo
		for i := range panes {
			if panes[i].PaneID == paneID {
				found = &panes[i]
				break
			}
		}
		if found == nil {
			return fmt.Errorf("managed tmux pane %s exited before accepting prompt", paneID)
		}
		if found.CurrentCommand == adapter.BinaryName() {
			tail, tailErr := m.tmux.CaptureTail(ctx, paneID, 20)
			if tailErr == nil && strings.TrimSpace(tail) != "" {
				return m.tmux.SendPrompt(ctx, paneID, text)
			}
		}
		if time.Now().After(deadline) {
			if found.CurrentCommand != adapter.BinaryName() {
				return fmt.Errorf("managed tmux pane %s is not running %s", paneID, adapter.BinaryName())
			}
			return m.tmux.SendPrompt(ctx, paneID, text)
		}
		timer := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (m *Manager) cleanupSpawnedPane(managedSession, paneID string) {
	cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = m.tmux.KillWindow(cleanCtx, managedSession, paneID)
}

func (m *Manager) promoteSessionToManagedTmux(
	ctx context.Context,
	adapter adapters.AgentAdapter,
	cs cachedSession,
	text, permMode string,
) *protocol.RPCError {
	ia, rpcErr := m.ensureManagedTmuxReady(adapter)
	if rpcErr != nil {
		return rpcErr
	}

	key := m.runs.Key(cs.rec.AgentType, cs.rec.SessionID)
	if !m.tryAcquireTmuxOp(key) {
		return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session tmux operation already in progress"}
	}
	defer m.releaseTmuxOp(key)

	// Re-check latest session state under per-session op guard to prevent duplicate window spawns.
	m.mu.RLock()
	latest, ok := m.sessions[key]
	m.mu.RUnlock()
	if !ok {
		return &protocol.RPCError{Code: protocol.ErrNotFound, Message: "session not found"}
	}
	if latest.rec.Status == "running" || m.isSessionRunning(latest.rec.AgentType, latest.rec.SessionID) {
		return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session is currently running"}
	}
	if (latest.mode == "local_tmux" || latest.mode == "managed_tmux") && latest.paneID != "" {
		matched, forbidden := m.verifyLiveTmuxPane(ctx, adapter, latest)
		if forbidden {
			m.clearStaleTmuxPane(key, latest.paneID)
			return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "tmux pane working directory outside allowed_roots"}
		}
		if matched {
			m.cancelGraceTimer(key)
			if err := m.tmux.SendPrompt(ctx, latest.paneID, text); err != nil {
				return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
			}
			if latest.mode == "managed_tmux" && m.state != nil {
				_ = m.state.TouchManagedPaneActivity(latest.rec.AgentType, latest.rec.SessionID, m.now().Unix())
			}
			return nil
		}
		m.clearStaleTmuxPane(key, latest.paneID)
		if latest.mode == "managed_tmux" && m.state != nil {
			_ = m.state.ClearManagedPaneIfMatch(latest.rec.AgentType, latest.rec.SessionID, latest.paneID)
		}
	}

	spec, err := ia.InteractiveResumeSpec(latest.rec, text, adapters.PromptOptions{
		PermissionMode: permMode,
		Policy:         m.cfg.CLIPolicies[latest.rec.AgentType],
	})
	if err != nil {
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}

	managedSession := m.cfg.EffectiveManagedTmuxSession()
	winName := formatManagedWindowName(latest.rec.AgentType, latest.rec.ProjectPath, latest.rec.SessionID)

	m.spawnMu.Lock()
	if capErr := m.ensureManagedWindowCapacity(ctx); capErr != nil {
		m.spawnMu.Unlock()
		return capErr
	}
	paneID, err := m.tmux.SpawnWindow(ctx, managedSession, winName, latest.rec.ProjectPath, spec.Binary, spec.Args)
	m.spawnMu.Unlock()
	if err != nil {
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}

	if spec.NeedsPromptInjection {
		if injErr := m.waitAndInjectInitialPrompt(ctx, adapter, paneID, text); injErr != nil {
			m.cleanupSpawnedPane(managedSession, paneID)
			return &protocol.RPCError{Code: protocol.ErrInternal, Message: injErr.Error()}
		}
	}

	nowUnix := m.now().Unix()
	if m.state != nil {
		_ = m.state.SetManagedPane(latest.rec.AgentType, latest.rec.SessionID, paneID, nowUnix)
	}
	m.cancelGraceTimer(key)

	var updatedCS cachedSession
	var found bool
	m.mu.Lock()
	if cur, ok := m.sessions[key]; ok {
		cur.mode = "managed_tmux"
		cur.paneID = paneID
		cur.rec.Status = "running"
		m.sessions[key] = cur
		updatedCS = cur
		found = true
	}
	m.mu.Unlock()
	if found {
		m.emitSessionUpdated(ctx, updatedCS, nil)
	}
	m.recordAudit("tmux_spawn", "ok", fmt.Sprintf("agent=%s session=%s pane=%s", latest.rec.AgentType, latest.rec.SessionID, paneID))
	return nil
}

func (m *Manager) createManagedTmuxSession(
	ctx context.Context,
	adapter adapters.AgentAdapter,
	canonicalPath, text, permMode string,
) (*protocol.SessionSummary, *protocol.RPCError) {
	ia, rpcErr := m.ensureManagedTmuxReady(adapter)
	if rpcErr != nil {
		return nil, rpcErr
	}
	agentType := adapter.Name()
	spec, err := ia.InteractiveNewSessionSpec(canonicalPath, text, adapters.PromptOptions{
		PermissionMode: permMode,
		Policy:         m.cfg.CLIPolicies[agentType],
	})
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}

	knownIDs := make(map[string]struct{})
	m.mu.RLock()
	for _, cs := range m.sessions {
		if cs.rec.AgentType == agentType {
			knownIDs[cs.rec.SessionID] = struct{}{}
		}
	}
	m.mu.RUnlock()

	pendingID := "pending-" + uuid.NewString()
	managedSession := m.cfg.EffectiveManagedTmuxSession()
	winName := formatManagedWindowName(agentType, canonicalPath, strings.TrimPrefix(pendingID, "pending-"))

	now := m.now()
	pc := &pendingCreate{
		agentType:   agentType,
		projectPath: canonicalPath,
		pendingID:   pendingID,
		runKey:      m.runs.Key(agentType, pendingID),
		isTmux:      true,
		createdAt:   now,
		knownIDs:    knownIDs,
	}
	// Register pendingCreate BEFORE SpawnWindow so fast transcript discovery cannot miss correlation.
	m.registerPendingCreate(pc)

	m.spawnMu.Lock()
	if capErr := m.ensureManagedWindowCapacity(ctx); capErr != nil {
		m.spawnMu.Unlock()
		m.removePendingCreate(pc)
		return nil, capErr
	}
	paneID, err := m.tmux.SpawnWindow(ctx, managedSession, winName, canonicalPath, spec.Binary, spec.Args)
	m.spawnMu.Unlock()
	if err != nil {
		m.removePendingCreate(pc)
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}

	if claimedID := m.setPendingManagedPaneID(pc, paneID); claimedID != "" && m.state != nil {
		_ = m.state.SetManagedPane(agentType, claimedID, paneID, m.now().Unix())
	}

	if spec.NeedsPromptInjection {
		if injErr := m.waitAndInjectInitialPrompt(ctx, adapter, paneID, text); injErr != nil {
			m.cleanupSpawnedPane(managedSession, paneID)
			m.removePendingCreate(pc)
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: injErr.Error()}
		}
	}

	m.recordAudit("tmux_spawn", "ok", fmt.Sprintf("agent=%s pending=%s pane=%s", agentType, pendingID, paneID))

	return &protocol.SessionSummary{
		MachineID:    m.cfg.MachineID,
		AgentType:    agentType,
		ProjectID:    projectID(canonicalPath),
		ProjectName:  projectName(canonicalPath),
		ProjectPath:  canonicalPath,
		IsGitRepo:    isGitRepo(canonicalPath),
		SessionID:    pendingID,
		Title:        adapters.TruncatePreview(text, 60),
		Status:       "running",
		ControlMode:  "managed_tmux",
		PaneID:       paneID,
		RunningSince: now.Unix(),
	}, nil
}

// CloseManagedTmuxPane closes an ACtrls-owned managed_tmux pane on demand,
// strictly refusing to touch any user-owned tmux pane outside ManagedTmuxSession.
func (m *Manager) CloseManagedTmuxPane(ctx context.Context, agentType, sessionID, paneID string) *protocol.RPCError {
	if err := tmux.ValidatePaneID(paneID); err != nil {
		return &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
	}
	if m.tmux == nil {
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: "tmux bridge not configured"}
	}
	managedSession := m.cfg.EffectiveManagedTmuxSession()

	// Support closing a newly spawned pending-<uuid> managed tmux pane before transcript discovery.
	if pc := m.findPendingManagedCreateForClose(agentType, sessionID, paneID); pc != nil {
		if err := m.gracefulCloseManagedPane(ctx, managedSession, agentType, sessionID, paneID, "tmux_close_pane"); err != nil {
			return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
		}
		m.removePendingCreate(pc)
		return nil
	}

	if m.state == nil {
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: "state store not configured"}
	}

	key := m.runs.Key(agentType, sessionID)
	if !m.tryAcquireTmuxOp(key) {
		return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session tmux operation already in progress"}
	}
	defer m.releaseTmuxOp(key)

	st, err := m.state.Get(agentType, sessionID)
	if err != nil {
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	if st == nil || st.ManagedPaneID != paneID {
		return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "pane is not an ACtrls-managed tmux pane for this session"}
	}

	panes, err := m.tmux.ListPanes(ctx)
	if err != nil {
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	cs, hasCS := m.getCachedSession(key)
	for _, p := range panes {
		if p.PaneID != paneID {
			continue
		}
		if !m.managedPaneMatchesRow(managedSession, *st, p, cs, hasCS) {
			_ = m.state.ClearManagedPaneIfMatch(agentType, sessionID, paneID)
			m.downgradeCachedManagedPane(ctx, agentType, sessionID, paneID)
			return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "pane no longer matches this managed session"}
		}
	}

	if err := m.gracefulCloseManagedPane(ctx, managedSession, agentType, sessionID, paneID, "tmux_close_pane"); err != nil {
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	return nil
}

// ReapIdleManagedPanes inspects ACtrls-owned managed_tmux panes persisted in state.db
// and closes any unattached, idle pane whose last activity exceeds TmuxIdleReapSec (default 24h).
// User-owned tmux panes (local_tmux) are NEVER touched.
func (m *Manager) ReapIdleManagedPanes(ctx context.Context) {
	if m.tmux == nil || m.state == nil || ctx.Err() != nil {
		return
	}
	rows, err := m.state.ListManagedPanes()
	if err != nil || len(rows) == 0 {
		return
	}
	panes, err := m.tmux.ListPanes(ctx)
	if err != nil {
		return
	}
	paneByID := make(map[string]tmux.PaneInfo, len(panes))
	for _, p := range panes {
		paneByID[p.PaneID] = p
	}

	managedSession := m.cfg.EffectiveManagedTmuxSession()
	reapSec := int64(m.cfg.EffectiveTmuxIdleReapSec())
	nowUnix := m.now().Unix()

	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		key := m.runs.Key(row.AgentType, row.SessionID)
		if !m.tryAcquireTmuxOp(key) {
			continue
		}
		p, alive := paneByID[row.ManagedPaneID]
		cs, hasCS := m.getCachedSession(key)
		if !alive || !m.managedPaneMatchesRow(managedSession, row, p, cs, hasCS) {
			// Pane already exited or pane ID was reused for another command/session: clear DB pointer without killing anything.
			if !m.isPendingManagedPane(row.ManagedPaneID) {
				_ = m.state.ClearManagedPaneIfMatch(row.AgentType, row.SessionID, row.ManagedPaneID)
				m.downgradeCachedManagedPane(ctx, row.AgentType, row.SessionID, row.ManagedPaneID)
			}
			m.releaseTmuxOp(key)
			continue
		}
		if m.isPendingManagedPane(row.ManagedPaneID) {
			m.releaseTmuxOp(key)
			continue
		}
		if hasCS && (cs.rec.Status == "running" || cs.rec.Status == "waiting_input") {
			m.releaseTmuxOp(key)
			continue
		}
		if m.isSessionRunning(row.AgentType, row.SessionID) {
			m.releaseTmuxOp(key)
			continue
		}
		if p.Attached && p.ClientIdleSec < reapSec {
			m.releaseTmuxOp(key)
			continue
		}

		lastActive := computeManagedLastActive(row, cs, hasCS, p, nowUnix)
		if nowUnix-lastActive < reapSec {
			m.releaseTmuxOp(key)
			continue
		}

		_ = m.gracefulCloseManagedPane(ctx, managedSession, row.AgentType, row.SessionID, row.ManagedPaneID, "tmux_reap")
		m.releaseTmuxOp(key)
	}
}

func computeManagedLastActive(row store.SessionState, cs cachedSession, hasCS bool, p tmux.PaneInfo, nowUnix int64) int64 {
	lastActive := row.ManagedPaneLastActiveAt
	if row.ManagedPaneCreatedAt > lastActive {
		lastActive = row.ManagedPaneCreatedAt
	}
	if hasCS && cs.rec.UpdatedAt > lastActive {
		lastActive = cs.rec.UpdatedAt
	}
	if p.Attached && p.ClientIdleSec >= 0 {
		clientActiveAt := nowUnix - p.ClientIdleSec
		if clientActiveAt > lastActive {
			lastActive = clientActiveAt
		}
	}
	return lastActive
}

func (m *Manager) gracefulCloseManagedPane(ctx context.Context, managedSession, agentType, sessionID, paneID, auditAction string) error {
	// Re-verify pane still lives in managedSession immediately before sending C-c
	// to eliminate TOCTOU across multi-pane reap loops or tmux restarts.
	panes, err := m.tmux.ListPanes(ctx)
	if err != nil {
		return err
	}
	foundInManaged := false
	for _, p := range panes {
		if p.PaneID == paneID {
			if p.SessionName != managedSession {
				if m.state != nil {
					_ = m.state.ClearManagedPaneIfMatch(agentType, sessionID, paneID)
				}
				m.downgradeCachedManagedPane(ctx, agentType, sessionID, paneID)
				return fmt.Errorf("refusing to close pane %s in session %q (expected %q)", paneID, p.SessionName, managedSession)
			}
			foundInManaged = true
			break
		}
	}
	if foundInManaged {
		_ = m.tmux.SendQuickKey(ctx, paneID, "C-c")

		grace := m.reapKillGrace
		if grace <= 0 {
			grace = defaultTmuxReapKillGrace
		}
		if grace > 0 {
			timer := time.NewTimer(grace)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}

		if err := m.tmux.KillWindow(ctx, managedSession, paneID); err != nil {
			m.recordAudit(auditAction, "failed", fmt.Sprintf("agent=%s session=%s pane=%s err=%v", agentType, sessionID, paneID, err))
			return err
		}
	}
	if m.state != nil {
		_ = m.state.ClearManagedPaneIfMatch(agentType, sessionID, paneID)
	}
	m.downgradeCachedManagedPane(ctx, agentType, sessionID, paneID)
	m.recordAudit(auditAction, "ok", fmt.Sprintf("agent=%s session=%s pane=%s", agentType, sessionID, paneID))
	return nil
}

func (m *Manager) downgradeCachedManagedPane(ctx context.Context, agentType, sessionID, paneID string) {
	key := m.runs.Key(agentType, sessionID)
	var emitCS cachedSession
	var updated bool
	m.mu.Lock()
	if cur, ok := m.sessions[key]; ok && cur.paneID == paneID && cur.mode == "managed_tmux" {
		cur.paneID = ""
		cur.pane = nil
		cur.mode = "managed"
		m.sessions[key] = cur
		emitCS = cur
		updated = true
	}
	m.mu.Unlock()
	if updated {
		m.emitSessionUpdated(ctx, emitCS, nil)
	}
}
