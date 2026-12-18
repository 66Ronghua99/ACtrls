package watcher

import (
	"context"
	"fmt"
	"strings"

	"github.com/66Ronghua99/Hydra/internal/agent/adapters"
	"github.com/66Ronghua99/Hydra/internal/agent/clidesc"
	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/agent/store"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	"github.com/google/uuid"
)

const (
	maxQueuedPromptsPerSession = 20
	maxTotalQueuedImageBytes   = 24 << 20 // 24 MiB across all sessions on the daemon
	maxQueuePreviewRunes       = 120
	maxQueuePauseReasonRunes   = 180
)

// PromptPolicyChecker re-verifies local ControlGuard security policies
// immediately before auto-dispatching or inserting a queued prompt.
type PromptPolicyChecker interface {
	Mode() string
	ValidateCLIAndPath(agentType, projectPath string) *protocol.RPCError
	AllowFullAccess(agentType string) bool
	ValidateModel(agentType, model string) *protocol.RPCError
	ValidateAgentMode(agentType, mode string) *protocol.RPCError
}

type queuedPrompt struct {
	QueueID          string
	AgentType        string
	SessionID        string
	ProjectPath      string
	Text             string
	Preview          string
	Images           []runtime.ResolvedImage
	ImageBytes       int64
	FileRefs         []protocol.PromptAttachment
	FilePaths        []string
	Patch            runtime.ConfigPatch
	CreatedAt        int64
	State            string // "queued" | "dispatching" | "paused"
	MarkRemoteOrigin bool
}

type sessionPromptQueue struct {
	agentType                 string
	sessionID                 string
	items                     []*queuedPrompt
	paused                    bool
	pauseReason               string
	draining                  bool
	interruptTargetID         string
	generation                uint64
	turnFinishedWhileDraining bool
	turnErrWhileDraining      error
	waitingBackgroundIdle     bool
}

// SetPolicyChecker attaches a ControlGuard-backed policy validator that is
// re-checked before auto-dispatching or inserting queued prompts.
func (m *Manager) SetPolicyChecker(p PromptPolicyChecker) {
	m.lifeMu.Lock()
	m.policy = p
	m.lifeMu.Unlock()
}

func (m *Manager) policyChecker() PromptPolicyChecker {
	m.lifeMu.Lock()
	p := m.policy
	m.lifeMu.Unlock()
	return p
}

func (m *Manager) validateQueuedPromptPolicy(agentType, projectPath string, patch runtime.ConfigPatch) *protocol.RPCError {
	checker := m.policyChecker()
	if checker != nil {
		if checker.Mode() == config.ModeReadOnly {
			return &protocol.RPCError{Code: protocol.ErrMachineReadOnly, Message: "machine is in read-only kill-switch mode"}
		}
		if rpcErr := checker.ValidateCLIAndPath(agentType, projectPath); rpcErr != nil {
			return rpcErr
		}
		if patch.PermissionMode != nil && strings.EqualFold(strings.TrimSpace(*patch.PermissionMode), "full-access") && !checker.AllowFullAccess(agentType) {
			return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "full-access permission mode is disabled by local machine policy"}
		}
		if patch.Model != nil {
			if rpcErr := checker.ValidateModel(agentType, *patch.Model); rpcErr != nil {
				return rpcErr
			}
		}
		if patch.AgentMode != nil {
			if rpcErr := checker.ValidateAgentMode(agentType, *patch.AgentMode); rpcErr != nil {
				return rpcErr
			}
		}
		return nil
	}
	var policy config.CLIPolicy
	if m.cfg != nil {
		if m.cfg.Mode == config.ModeReadOnly {
			return &protocol.RPCError{Code: protocol.ErrMachineReadOnly, Message: "machine is in read-only kill-switch mode"}
		}
		if agentType != "" {
			enabled := false
			for _, c := range m.cfg.EnabledCLIs {
				if strings.TrimSpace(c) == agentType {
					enabled = true
					break
				}
			}
			if !enabled {
				return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "cli not in allowlist: " + agentType}
			}
		}
		policy = m.cfg.CLIPolicies[agentType]
	}
	if patch.PermissionMode != nil && strings.EqualFold(strings.TrimSpace(*patch.PermissionMode), "full-access") && !policy.AllowFullAccess {
		return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "full-access permission mode is disabled by local machine policy"}
	}
	if patch.Model != nil {
		want := strings.TrimSpace(*patch.Model)
		if want != "" {
			if strings.ContainsAny(want, "\x00\r\n") || len(want) > 256 {
				return &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid model identifier"}
			}
			if len(policy.AllowedModels) > 0 {
				allowed := false
				for _, mID := range policy.AllowedModels {
					if strings.TrimSpace(mID) == want {
						allowed = true
						break
					}
				}
				if !allowed {
					return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "model not in local allowed_models policy: " + want}
				}
			}
		}
	}
	if patch.AgentMode != nil {
		mode := strings.TrimSpace(*patch.AgentMode)
		if mode != "" {
			if strings.ContainsAny(mode, "\x00\r\n") || len(mode) > 128 {
				return &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid agent_mode identifier"}
			}
			if clidesc.IsPrivilegedAgentMode(agentType, mode) && !policy.AllowFullAccess {
				return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "auto-approval agent_mode is disabled by local machine policy"}
			}
		}
	}
	return nil
}

func cloneStringPtr(s *string) *string {
	if s == nil {
		return nil
	}
	v := *s
	return &v
}

func cloneConfigPatch(p runtime.ConfigPatch) runtime.ConfigPatch {
	return runtime.ConfigPatch{
		PermissionMode:   cloneStringPtr(p.PermissionMode),
		Model:            cloneStringPtr(p.Model),
		Effort:           cloneStringPtr(p.Effort),
		AgentMode:        cloneStringPtr(p.AgentMode),
		AutoApproveTools: p.AutoApproveTools,
		ToolApprovalMode: p.ToolApprovalMode,
	}
}

func cloneResolvedImages(imgs []runtime.ResolvedImage) []runtime.ResolvedImage {
	if len(imgs) == 0 {
		return nil
	}
	out := make([]runtime.ResolvedImage, len(imgs))
	copy(out, imgs)
	return out
}

func extractProjectFileRefs(attachments []protocol.PromptAttachment) []protocol.PromptAttachment {
	var refs []protocol.PromptAttachment
	for _, att := range attachments {
		if strings.ToLower(strings.TrimSpace(att.Type)) != "project_file" {
			continue
		}
		refs = append(refs, protocol.PromptAttachment{
			Type:      "project_file",
			Name:      strings.TrimSpace(att.Name),
			Path:      strings.TrimSpace(att.Path),
			StartLine: att.StartLine,
			EndLine:   att.EndLine,
		})
	}
	return refs
}

func sanitizeQueuePauseReason(raw, fallback string) string {
	clean := protocol.SanitizeErrorSummaryMax(raw, maxQueuePauseReasonRunes)
	if clean == "" {
		clean = protocol.SanitizeErrorSummaryMax(fallback, maxQueuePauseReasonRunes)
	}
	if clean == "" {
		return "Auto-send paused"
	}
	return clean
}

func buildQueuedPromptPreview(text string, input runtime.PromptInput) string {
	if strings.TrimSpace(text) != "" {
		return adapters.TruncatePreview(text, maxQueuePreviewRunes)
	}
	fallback := formatPendingUserMarkdown(text, len(input.Images), input.Files)
	if strings.TrimSpace(fallback) != "" {
		return adapters.TruncatePreview(fallback, maxQueuePreviewRunes)
	}
	return adapters.TruncatePreview(derivePromptTitle(input), maxQueuePreviewRunes)
}

func (qp *queuedPrompt) toView() protocol.QueuedPromptView {
	var filePaths []string
	if len(qp.FilePaths) > 0 {
		filePaths = make([]string, len(qp.FilePaths))
		copy(filePaths, qp.FilePaths)
	}
	return protocol.QueuedPromptView{
		QueueID:         qp.QueueID,
		Text:            qp.Text,
		Preview:         qp.Preview,
		AttachmentCount: len(qp.Images) + len(qp.FileRefs),
		ImageCount:      len(qp.Images),
		FilePaths:       filePaths,
		CreatedAt:       qp.CreatedAt,
		State:           qp.State,
	}
}

func (q *sessionPromptQueue) viewsLocked() []protocol.QueuedPromptView {
	if q == nil || len(q.items) == 0 {
		return []protocol.QueuedPromptView{}
	}
	out := make([]protocol.QueuedPromptView, 0, len(q.items))
	for _, item := range q.items {
		out = append(out, item.toView())
	}
	return out
}

func (m *Manager) isPromptQueueEligible(agentType string, cs cachedSession, st *store.SessionState) bool {
	rt := m.runtimeMgr()
	if rt == nil || !rt.HasNativeDriver(agentType) {
		return false
	}
	if cs.mode == "local_tmux" {
		return false
	}
	if strings.TrimSpace(cs.rec.AppDataDir) != "" {
		return false
	}
	if st != nil && st.PendingRewindBeforeSeq > 0 {
		return false
	}
	return true
}

func (m *Manager) hasQueuedOrDraining(key string) bool {
	m.queueMu.Lock()
	q := m.promptQueues[key]
	has := q != nil && (len(q.items) > 0 || q.draining)
	m.queueMu.Unlock()
	return has
}

func (m *Manager) isPromptQueueDraining(key string) bool {
	m.queueMu.Lock()
	q := m.promptQueues[key]
	draining := q != nil && q.draining
	m.queueMu.Unlock()
	return draining
}

func (m *Manager) queuedPromptCount(key string) int {
	m.queueMu.Lock()
	q := m.promptQueues[key]
	n := 0
	if q != nil {
		n = len(q.items)
	}
	m.queueMu.Unlock()
	return n
}

func (m *Manager) queuedPromptViews(agentType, sessionID string) ([]protocol.QueuedPromptView, bool, string) {
	key := m.runs.Key(agentType, sessionID)
	m.queueMu.Lock()
	q := m.promptQueues[key]
	if q == nil || len(q.items) == 0 {
		m.queueMu.Unlock()
		return []protocol.QueuedPromptView{}, false, ""
	}
	views := q.viewsLocked()
	paused := q.paused
	reason := q.pauseReason
	m.queueMu.Unlock()
	return views, paused, reason
}

func (m *Manager) emitQueueUpdated(ctx context.Context, agentType, sessionID string) {
	if m.emit == nil {
		return
	}
	if m.state != nil {
		if st, err := m.state.Get(agentType, sessionID); err == nil && st != nil && st.Hidden {
			return
		}
	}
	if ctx == nil {
		ctx = m.baseCtx
		if ctx == nil {
			ctx = context.Background()
		}
	}
	views, paused, reason := m.queuedPromptViews(agentType, sessionID)
	_ = m.emit(ctx, protocol.EventSessionQueueUpdated, protocol.SessionQueueUpdatedEvent{
		MachineID:     m.cfg.MachineID,
		AgentType:     agentType,
		SessionID:     sessionID,
		QueuedPrompts: views,
		QueuePaused:   paused,
		PauseReason:   reason,
	})
}

func (m *Manager) enqueueQueuedPrompt(
	ctx context.Context,
	agentType, sessionID string,
	cs cachedSession,
	text string,
	attachments []protocol.PromptAttachment,
	patch runtime.ConfigPatch,
) (*protocol.SendPromptResponse, *protocol.RPCError) {
	if m.isStopping() {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session watcher is shutting down"}
	}
	// Validate text, images (base64/MIME/size), and @file references (symlink/secret/size) fast on RPC.
	input, rpcErr := m.resolvePromptInput(cs.rec.ProjectPath, text, attachments)
	if rpcErr != nil {
		return nil, rpcErr
	}

	var imgBytes int64
	for _, img := range input.Images {
		imgBytes += int64(img.SizeBytes)
	}
	fileRefs := extractProjectFileRefs(attachments)
	var filePaths []string
	if len(input.Files) > 0 {
		filePaths = make([]string, 0, len(input.Files))
		for _, f := range input.Files {
			if rel := strings.TrimSpace(f.RelPath); rel != "" {
				filePaths = append(filePaths, rel)
			}
		}
	}

	queueID := "qp-" + uuid.NewString()
	item := &queuedPrompt{
		QueueID:          queueID,
		AgentType:        agentType,
		SessionID:        sessionID,
		ProjectPath:      cs.rec.ProjectPath,
		Text:             text,
		Preview:          buildQueuedPromptPreview(text, input),
		Images:           cloneResolvedImages(input.Images),
		ImageBytes:       imgBytes,
		FileRefs:         fileRefs,
		FilePaths:        filePaths,
		Patch:            cloneConfigPatch(patch),
		CreatedAt:        m.now().Unix(),
		State:            "queued",
		MarkRemoteOrigin: true,
	}

	key := m.runs.Key(agentType, sessionID)
	bgRunning := m.IsAdapterBackgroundRunning(agentType, sessionID)
	m.queueMu.Lock()
	if m.promptQueues == nil {
		m.promptQueues = make(map[string]*sessionPromptQueue)
	}
	q := m.promptQueues[key]
	if q != nil && len(q.items) >= maxQueuedPromptsPerSession {
		m.queueMu.Unlock()
		return nil, &protocol.RPCError{
			Code:    protocol.ErrBadRequest,
			Message: fmt.Sprintf("pending prompt queue full (max %d per session)", maxQueuedPromptsPerSession),
		}
	}
	if m.totalQueuedImageBytes+imgBytes > maxTotalQueuedImageBytes {
		m.queueMu.Unlock()
		return nil, &protocol.RPCError{
			Code:    protocol.ErrBadRequest,
			Message: "pending prompt queue image memory limit exceeded (max 24 MiB)",
		}
	}
	if q == nil {
		q = &sessionPromptQueue{
			agentType: agentType,
			sessionID: sessionID,
		}
		m.promptQueues[key] = q
	}
	if bgRunning {
		q.waitingBackgroundIdle = true
	}
	if q.paused {
		item.State = "paused"
	}
	q.items = append(q.items, item)
	m.totalQueuedImageBytes += imgBytes

	view := item.toView()
	views := q.viewsLocked()
	paused := q.paused
	reason := q.pauseReason
	wasDraining := q.draining
	m.queueMu.Unlock()

	m.recordAudit("enqueue_prompt", "ok", fmt.Sprintf("agent=%s session=%s queue_id=%s images=%d files=%d queue_len=%d",
		agentType, sessionID, queueID, len(item.Images), len(item.FileRefs), len(views)))
	m.emitQueueUpdated(ctx, agentType, sessionID)
	m.NotifySessionStateChanged(ctx, agentType, sessionID)

	// Guard against the race where the active turn or background work completed while resolvePromptInput was running.
	if !paused && !wasDraining && !m.isStopping() {
		latestCS := cs
		if cur, ok := m.getCachedSession(key); ok {
			latestCS = cur
		}
		if m.checkSessionIdle(agentType, sessionID, latestCS) == nil {
			m.queueMu.Lock()
			if qCur := m.promptQueues[key]; qCur != nil && qCur.waitingBackgroundIdle {
				qCur.waitingBackgroundIdle = false
			}
			m.queueMu.Unlock()
			m.tryStartFIFOOrTargetDispatch(agentType, sessionID, "")
		}
	}

	return &protocol.SendPromptResponse{
		OK:            true,
		Queued:        true,
		QueuedPrompt:  &view,
		QueuedPrompts: views,
		QueuePaused:   paused,
		PauseReason:   reason,
	}, nil
}

// CancelQueuedPrompt removes a pending queued prompt by queueID for a session.
func (m *Manager) CancelQueuedPrompt(ctx context.Context, agentType, sessionID, queueID string) (*protocol.QueuedPromptActionResponse, *protocol.RPCError) {
	agentType = strings.TrimSpace(agentType)
	sessionID = strings.TrimSpace(sessionID)
	queueID = strings.TrimSpace(queueID)
	if agentType == "" || sessionID == "" || queueID == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent, session_id, and queue_id are required"}
	}
	if _, _, rpcErr := m.lookupSessionForAction(agentType, sessionID); rpcErr != nil {
		return nil, rpcErr
	}

	key := m.runs.Key(agentType, sessionID)
	m.queueMu.Lock()
	q := m.promptQueues[key]
	if q == nil {
		m.queueMu.Unlock()
		return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "queued prompt not found"}
	}
	idx := -1
	for i, item := range q.items {
		if item.QueueID == queueID {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.queueMu.Unlock()
		return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "queued prompt not found"}
	}
	removed := q.items[idx]
	q.items = append(q.items[:idx], q.items[idx+1:]...)
	m.subtractQueuedImageBytesLocked(removed.ImageBytes)
	if q.interruptTargetID == queueID {
		q.interruptTargetID = ""
	}
	if len(q.items) == 0 && !q.draining {
		q.paused = false
		q.pauseReason = ""
		q.interruptTargetID = ""
		delete(m.promptQueues, key)
	}
	views := q.viewsLocked()
	paused := q.paused
	reason := q.pauseReason
	if len(views) == 0 {
		paused = false
		reason = ""
	}
	m.queueMu.Unlock()

	m.recordAudit("cancel_queued_prompt", "ok", fmt.Sprintf("agent=%s session=%s queue_id=%s remaining=%d",
		agentType, sessionID, queueID, len(views)))
	m.emitQueueUpdated(ctx, agentType, sessionID)
	m.NotifySessionStateChanged(ctx, agentType, sessionID)

	return &protocol.QueuedPromptActionResponse{
		OK:            true,
		QueuedPrompts: views,
		QueuePaused:   paused,
		PauseReason:   reason,
	}, nil
}

// InsertQueuedPrompt (Stop & Send) prioritizes queueID to the front of the queue,
// cancels any active native turn, and dispatches queueID once the session settles to idle.
func (m *Manager) InsertQueuedPrompt(ctx context.Context, agentType, sessionID, queueID string) (*protocol.QueuedPromptActionResponse, *protocol.RPCError) {
	agentType = strings.TrimSpace(agentType)
	sessionID = strings.TrimSpace(sessionID)
	queueID = strings.TrimSpace(queueID)
	if agentType == "" || sessionID == "" || queueID == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent, session_id, and queue_id are required"}
	}
	if m.isStopping() {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session watcher is shutting down"}
	}

	key := m.runs.Key(agentType, sessionID)
	if !m.tryAcquireSessionOp(key) {
		return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "another session mutation is already in progress"}
	}
	defer m.releaseSessionOp(key)

	cs, st, rpcErr := m.lookupSessionForAction(agentType, sessionID)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if st != nil && st.PendingRewindBeforeSeq > 0 {
		return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session has a pending rewind; send or cancel rewind first"}
	}
	if !m.isPromptQueueEligible(agentType, cs, st) {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "prompt queueing requires native interactive runtime"}
	}

	// Pre-check item existence and re-verify ControlGuard policy BEFORE cancelling any running turn.
	m.queueMu.Lock()
	q := m.promptQueues[key]
	if q == nil {
		m.queueMu.Unlock()
		return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "queued prompt not found"}
	}
	if q.draining {
		m.queueMu.Unlock()
		return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "a queued prompt is currently being dispatched"}
	}
	var preTarget *queuedPrompt
	for _, item := range q.items {
		if item.QueueID == queueID {
			preTarget = item
			break
		}
	}
	if preTarget == nil {
		m.queueMu.Unlock()
		return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "queued prompt not found"}
	}
	targetPatch := cloneConfigPatch(preTarget.Patch)
	m.queueMu.Unlock()

	if policyErr := m.validateQueuedPromptPolicy(agentType, cs.rec.ProjectPath, targetPatch); policyErr != nil {
		return nil, policyErr
	}

	rt := m.runtimeMgr()
	rtBusy := rt != nil && rt.IsSessionBusy(agentType, sessionID)
	idleErr := m.checkSessionIdle(agentType, sessionID, cs)
	if !rtBusy && idleErr != nil {
		return nil, idleErr
	}

	var immediateItem *queuedPrompt
	var immediateGen uint64

	m.queueMu.Lock()
	q = m.promptQueues[key]
	if q == nil {
		m.queueMu.Unlock()
		return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "queued prompt not found"}
	}
	if q.draining {
		m.queueMu.Unlock()
		return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "a queued prompt is currently being dispatched"}
	}
	idx := -1
	for i, item := range q.items {
		if item.QueueID == queueID {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.queueMu.Unlock()
		return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "queued prompt not found"}
	}

	target := q.items[idx]
	if idx > 0 {
		copy(q.items[1:idx+1], q.items[0:idx])
		q.items[0] = target
	}
	q.paused = false
	q.pauseReason = ""
	for i := 1; i < len(q.items); i++ {
		q.items[i].State = "queued"
	}

	if rtBusy {
		target.State = "dispatching"
		q.interruptTargetID = queueID
	} else {
		target.State = "dispatching"
		q.items = q.items[1:]
		q.interruptTargetID = ""
		q.waitingBackgroundIdle = false
		q.draining = true
		q.turnFinishedWhileDraining = false
		q.turnErrWhileDraining = nil
		immediateItem = target
		immediateGen = q.generation
	}
	m.queueMu.Unlock()

	if immediateItem != nil {
		m.recordAudit("insert_queued_prompt", "ok", fmt.Sprintf("agent=%s session=%s queue_id=%s mode=immediate",
			agentType, sessionID, queueID))
		m.emitQueueUpdated(ctx, agentType, sessionID)
		m.NotifySessionStateChanged(ctx, agentType, sessionID)
		m.launchQueuedDispatch(immediateItem, immediateGen)

		views, paused, reason := m.queuedPromptViews(agentType, sessionID)
		return &protocol.QueuedPromptActionResponse{
			OK:            true,
			QueuedPrompts: views,
			QueuePaused:   paused,
			PauseReason:   reason,
		}, nil
	}

	// Active native turn in progress: cancel it now and wait for either sync idle
	// transition (e.g. waiting_input -> idle) or async OnTurnFinished settlement.
	cancelErr := rt.CancelTurn(ctx, agentType, sessionID)
	if cancelErr != nil && cancelErr.Code != protocol.ErrNotFound {
		m.queueMu.Lock()
		if curQ := m.promptQueues[key]; curQ != nil && curQ.interruptTargetID == queueID {
			curQ.interruptTargetID = ""
			curQ.paused = true
			curQ.pauseReason = sanitizeQueuePauseReason(cancelErr.Message, "Failed to interrupt active turn")
			for _, it := range curQ.items {
				it.State = "paused"
			}
		}
		m.queueMu.Unlock()
		m.emitQueueUpdated(ctx, agentType, sessionID)
		m.NotifySessionStateChanged(ctx, agentType, sessionID)
		return nil, cancelErr
	}

	// If CancelTurn transitioned waiting_input -> idle synchronously (without firing OnTurnFinished)
	// or the turn already settled before CancelTurn returned, claim interruptTargetID atomically.
	// If OnNativeTurnFinished already claimed interruptTargetID concurrently, this is a safe no-op.
	if !rt.IsSessionBusy(agentType, sessionID) {
		m.tryStartFIFOOrTargetDispatch(agentType, sessionID, queueID)
	}

	m.recordAudit("insert_queued_prompt", "ok", fmt.Sprintf("agent=%s session=%s queue_id=%s mode=interrupt",
		agentType, sessionID, queueID))
	m.emitQueueUpdated(ctx, agentType, sessionID)
	m.NotifySessionStateChanged(ctx, agentType, sessionID)

	views, paused, reason := m.queuedPromptViews(agentType, sessionID)
	return &protocol.QueuedPromptActionResponse{
		OK:            true,
		QueuedPrompts: views,
		QueuePaused:   paused,
		PauseReason:   reason,
	}, nil
}

// PauseAllPromptQueues pauses every non-empty or in-flight prompt queue on the daemon
// (invoked when the machine switches into read-only kill-switch mode).
func (m *Manager) PauseAllPromptQueues(ctx context.Context, reason string) {
	cleanReason := sanitizeQueuePauseReason(reason, "Machine switched to read-only mode")
	type affectedSession struct {
		agentType string
		sessionID string
	}
	var affected []affectedSession

	m.queueMu.Lock()
	for _, q := range m.promptQueues {
		if q == nil || (len(q.items) == 0 && !q.draining && q.interruptTargetID == "") {
			continue
		}
		q.paused = true
		q.pauseReason = cleanReason
		q.interruptTargetID = ""
		for _, item := range q.items {
			item.State = "paused"
		}
		affected = append(affected, affectedSession{agentType: q.agentType, sessionID: q.sessionID})
	}
	m.queueMu.Unlock()

	if len(affected) == 0 {
		return
	}
	m.recordAudit("prompt_queues_paused_all", "ok", fmt.Sprintf("count=%d reason=%s", len(affected), cleanReason))
	for _, s := range affected {
		m.emitQueueUpdated(ctx, s.agentType, s.sessionID)
		m.NotifySessionStateChanged(ctx, s.agentType, s.sessionID)
	}
}

func (m *Manager) pauseSessionPromptQueue(ctx context.Context, agentType, sessionID, reason string) bool {
	key := m.runs.Key(agentType, sessionID)
	cleanReason := sanitizeQueuePauseReason(reason, "Session was stopped")
	changed := false

	m.queueMu.Lock()
	if q := m.promptQueues[key]; q != nil && (len(q.items) > 0 || q.draining || q.interruptTargetID != "") {
		q.paused = true
		q.pauseReason = cleanReason
		q.interruptTargetID = ""
		for _, item := range q.items {
			item.State = "paused"
		}
		changed = true
	}
	m.queueMu.Unlock()

	if changed {
		m.emitQueueUpdated(ctx, agentType, sessionID)
		m.NotifySessionStateChanged(ctx, agentType, sessionID)
	}
	return changed
}

func (m *Manager) clearPromptQueue(ctx context.Context, agentType, sessionID string) bool {
	key := m.runs.Key(agentType, sessionID)
	return m.clearPromptQueueByKey(ctx, key, agentType, sessionID)
}

func (m *Manager) clearPromptQueueByKey(ctx context.Context, key, agentType, sessionID string) bool {
	var hadItems bool
	m.queueMu.Lock()
	if q := m.promptQueues[key]; q != nil {
		if agentType == "" {
			agentType = q.agentType
		}
		if sessionID == "" {
			sessionID = q.sessionID
		}
		if len(q.items) > 0 || q.paused || q.interruptTargetID != "" {
			hadItems = true
		}
		for _, item := range q.items {
			m.subtractQueuedImageBytesLocked(item.ImageBytes)
		}
		q.items = nil
		q.paused = false
		q.pauseReason = ""
		q.interruptTargetID = ""
		q.waitingBackgroundIdle = false
		q.turnFinishedWhileDraining = false
		q.turnErrWhileDraining = nil
		q.generation++
		if !q.draining {
			delete(m.promptQueues, key)
		}
	}
	m.queueMu.Unlock()

	if hadItems && agentType != "" && sessionID != "" {
		m.emitQueueUpdated(ctx, agentType, sessionID)
	}
	return hadItems
}

func (m *Manager) clearAllPromptQueues() {
	m.queueMu.Lock()
	for key, q := range m.promptQueues {
		if q != nil {
			q.generation++
			q.items = nil
			q.paused = false
			q.pauseReason = ""
			q.interruptTargetID = ""
			q.turnFinishedWhileDraining = false
			q.turnErrWhileDraining = nil
		}
		delete(m.promptQueues, key)
	}
	m.totalQueuedImageBytes = 0
	m.queueMu.Unlock()
}

func (m *Manager) subtractQueuedImageBytesLocked(n int64) {
	if n <= 0 {
		return
	}
	m.totalQueuedImageBytes -= n
	if m.totalQueuedImageBytes < 0 {
		m.totalQueuedImageBytes = 0
	}
}

// OnNativeTurnFinished handles post-turn auto-dispatch, Insert (Stop & Send) settlement,
// and error-pause transitions for native runtime sessions.
func (m *Manager) OnNativeTurnFinished(ctx context.Context, agentType, sessionID string, turnErr error) {
	if m.isStopping() {
		return
	}
	key := m.runs.Key(agentType, sessionID)

	m.mu.Lock()
	if m.lastNativeTurnEndedAt == nil {
		m.lastNativeTurnEndedAt = make(map[string]int64)
	}
	m.lastNativeTurnEndedAt[key] = m.now().Unix()
	m.mu.Unlock()

	bgRunning := m.IsAdapterBackgroundRunning(agentType, sessionID)

	var nextItem *queuedPrompt
	var gen uint64
	var pausedNow bool
	var pauseReason string

	m.queueMu.Lock()
	q := m.promptQueues[key]
	if q == nil {
		m.queueMu.Unlock()
		return
	}
	if q.draining {
		q.turnFinishedWhileDraining = true
		q.turnErrWhileDraining = turnErr
		m.queueMu.Unlock()
		return
	}
	if len(q.items) == 0 {
		q.paused = false
		q.pauseReason = ""
		q.interruptTargetID = ""
		delete(m.promptQueues, key)
		m.queueMu.Unlock()
		return
	}

	if q.interruptTargetID != "" {
		targetID := q.interruptTargetID
		q.interruptTargetID = ""
		idx := -1
		for i, item := range q.items {
			if item.QueueID == targetID {
				idx = i
				break
			}
		}
		if idx >= 0 {
			nextItem = q.items[idx]
			q.items = append(q.items[:idx], q.items[idx+1:]...)
			q.paused = false
			q.pauseReason = ""
			q.waitingBackgroundIdle = false
			for _, item := range q.items {
				item.State = "queued"
			}
			q.draining = true
			q.turnFinishedWhileDraining = false
			q.turnErrWhileDraining = nil
			gen = q.generation
			m.queueMu.Unlock()

			m.emitQueueUpdated(ctx, agentType, sessionID)
			m.NotifySessionStateChanged(ctx, agentType, sessionID)
			m.launchQueuedDispatch(nextItem, gen)
			return
		}
	}

	if q.paused {
		m.queueMu.Unlock()
		return
	}

	if turnErr != nil {
		pauseReason = sanitizeQueuePauseReason(turnErr.Error(), "Previous turn failed")
		q.paused = true
		q.pauseReason = pauseReason
		q.waitingBackgroundIdle = false
		for _, item := range q.items {
			item.State = "paused"
		}
		pausedNow = true
		m.queueMu.Unlock()
	} else if bgRunning {
		q.waitingBackgroundIdle = true
		m.queueMu.Unlock()
		// Re-check after unlocking to close the TOCTOU window where onAdapterBackgroundIdle
		// settled between IsAdapterBackgroundRunning() and m.queueMu.Lock().
		if !m.IsAdapterBackgroundRunning(agentType, sessionID) && !m.isStopping() {
			shouldDispatch := false
			m.queueMu.Lock()
			if qCur := m.promptQueues[key]; qCur != nil && qCur.waitingBackgroundIdle {
				qCur.waitingBackgroundIdle = false
				if !qCur.paused && !qCur.draining && len(qCur.items) > 0 {
					shouldDispatch = true
				}
			}
			m.queueMu.Unlock()
			if shouldDispatch {
				if rt := m.runtimeMgr(); rt == nil || !rt.IsSessionBusy(agentType, sessionID) {
					m.tryStartFIFOOrTargetDispatch(agentType, sessionID, "")
				}
			}
		}
		return
	} else {
		q.waitingBackgroundIdle = false
		nextItem = q.items[0]
		q.items = q.items[1:]
		q.draining = true
		q.turnFinishedWhileDraining = false
		q.turnErrWhileDraining = nil
		gen = q.generation
		m.queueMu.Unlock()
	}

	if pausedNow {
		m.recordAudit("prompt_queue_paused", "ok", fmt.Sprintf("agent=%s session=%s reason=%s", agentType, sessionID, pauseReason))
		m.emitQueueUpdated(ctx, agentType, sessionID)
		m.NotifySessionStateChanged(ctx, agentType, sessionID)
		return
	}
	if nextItem != nil {
		m.emitQueueUpdated(ctx, agentType, sessionID)
		m.NotifySessionStateChanged(ctx, agentType, sessionID)
		m.launchQueuedDispatch(nextItem, gen)
	}
}

// tryStartFIFOOrTargetDispatch atomically claims either the specified interruptTargetID
// (when requiredTargetID != "") or the FIFO head (when requiredTargetID == "") and
// launches async dispatch if the queue is not draining and not paused.
func (m *Manager) tryStartFIFOOrTargetDispatch(agentType, sessionID, requiredTargetID string) bool {
	if m.isStopping() {
		return false
	}
	key := m.runs.Key(agentType, sessionID)

	var nextItem *queuedPrompt
	var gen uint64

	if requiredTargetID == "" {
		for attempt := 0; attempt < 2; attempt++ {
			if !m.IsAdapterBackgroundRunning(agentType, sessionID) {
				break
			}
			m.queueMu.Lock()
			setWaiting := false
			if q := m.promptQueues[key]; q != nil && !q.paused && !q.draining && len(q.items) > 0 {
				q.waitingBackgroundIdle = true
				setWaiting = true
			}
			m.queueMu.Unlock()
			if !setWaiting {
				return false
			}
			// Re-check after unlocking to close the TOCTOU window where onAdapterBackgroundIdle
			// settled between IsAdapterBackgroundRunning() and m.queueMu.Lock().
			if m.IsAdapterBackgroundRunning(agentType, sessionID) || m.isStopping() {
				return false
			}
			m.queueMu.Lock()
			cleared := false
			if q := m.promptQueues[key]; q != nil && q.waitingBackgroundIdle {
				q.waitingBackgroundIdle = false
				cleared = true
			}
			m.queueMu.Unlock()
			if !cleared {
				return false
			}
			if rt := m.runtimeMgr(); rt != nil && rt.IsSessionBusy(agentType, sessionID) {
				return false
			}
		}
	}

	m.queueMu.Lock()
	q := m.promptQueues[key]
	if q == nil || q.draining || len(q.items) == 0 {
		m.queueMu.Unlock()
		return false
	}
	if requiredTargetID != "" {
		if q.interruptTargetID != requiredTargetID {
			m.queueMu.Unlock()
			return false
		}
		idx := -1
		for i, item := range q.items {
			if item.QueueID == requiredTargetID {
				idx = i
				break
			}
		}
		if idx < 0 {
			q.interruptTargetID = ""
			m.queueMu.Unlock()
			return false
		}
		nextItem = q.items[idx]
		q.items = append(q.items[:idx], q.items[idx+1:]...)
		q.interruptTargetID = ""
		q.waitingBackgroundIdle = false
		q.paused = false
		q.pauseReason = ""
		for _, item := range q.items {
			item.State = "queued"
		}
	} else {
		if q.paused || q.interruptTargetID != "" || q.waitingBackgroundIdle {
			m.queueMu.Unlock()
			return false
		}
		nextItem = q.items[0]
		q.items = q.items[1:]
	}
	q.draining = true
	q.turnFinishedWhileDraining = false
	q.turnErrWhileDraining = nil
	gen = q.generation
	m.queueMu.Unlock()

	m.emitQueueUpdated(m.baseCtx, agentType, sessionID)
	m.NotifySessionStateChanged(m.baseCtx, agentType, sessionID)
	m.launchQueuedDispatch(nextItem, gen)
	return true
}

func (m *Manager) launchQueuedDispatch(item *queuedPrompt, gen uint64) {
	m.lifeMu.Lock()
	if m.stopping || m.baseCtx == nil || m.baseCtx.Err() != nil {
		m.lifeMu.Unlock()
		m.finishQueuedDispatchDropped(item, gen)
		return
	}
	dispatchCtx := m.baseCtx
	m.bgWG.Add(1)
	m.lifeMu.Unlock()

	go func() {
		defer m.bgWG.Done()
		m.runQueuedPromptDispatch(dispatchCtx, item, gen)
	}()
}

func (m *Manager) finishQueuedDispatchDropped(item *queuedPrompt, gen uint64) {
	key := m.runs.Key(item.AgentType, item.SessionID)
	m.queueMu.Lock()
	m.subtractQueuedImageBytesLocked(item.ImageBytes)
	if q := m.promptQueues[key]; q != nil {
		q.draining = false
		q.turnFinishedWhileDraining = false
		q.turnErrWhileDraining = nil
		if len(q.items) == 0 {
			q.paused = false
			q.pauseReason = ""
			q.interruptTargetID = ""
			delete(m.promptQueues, key)
		}
	}
	m.queueMu.Unlock()
}

func (m *Manager) runQueuedPromptDispatch(ctx context.Context, item *queuedPrompt, gen uint64) {
	if m.isStopping() || ctx.Err() != nil {
		m.finishQueuedDispatchDropped(item, gen)
		return
	}
	key := m.runs.Key(item.AgentType, item.SessionID)

	restoreAsPaused := func(reason string, auditCode protocol.ErrorCode) {
		cleanReason := sanitizeQueuePauseReason(reason, "Auto-send paused")
		if auditCode != "" {
			m.recordAudit("auto_dispatch_prompt", "failed", fmt.Sprintf("agent=%s session=%s queue_id=%s code=%s err=%s",
				item.AgentType, item.SessionID, item.QueueID, auditCode, cleanReason))
		}
		stopping := m.isStopping()
		restored := false
		m.queueMu.Lock()
		q := m.promptQueues[key]
		if stopping || ctx.Err() != nil || q == nil || q.generation != gen {
			m.subtractQueuedImageBytesLocked(item.ImageBytes)
			if q != nil {
				q.draining = false
				q.turnFinishedWhileDraining = false
				q.turnErrWhileDraining = nil
				if len(q.items) == 0 {
					q.paused = false
					q.pauseReason = ""
					q.interruptTargetID = ""
					delete(m.promptQueues, key)
				}
			}
			m.queueMu.Unlock()
			return
		}
		item.State = "paused"
		if !q.paused || q.pauseReason == "" {
			q.pauseReason = cleanReason
		}
		q.paused = true
		q.interruptTargetID = ""
		q.draining = false
		q.turnFinishedWhileDraining = false
		q.turnErrWhileDraining = nil
		for _, existing := range q.items {
			existing.State = "paused"
		}
		q.items = append([]*queuedPrompt{item}, q.items...)
		restored = true
		m.queueMu.Unlock()

		if restored {
			m.emitQueueUpdated(ctx, item.AgentType, item.SessionID)
			m.NotifySessionStateChanged(ctx, item.AgentType, item.SessionID)
		}
	}

	// 1. Re-verify session presence, eligibility, and rewind state.
	cs, st, rpcErr := m.lookupSessionForAction(item.AgentType, item.SessionID)
	if rpcErr != nil {
		restoreAsPaused(rpcErr.Message, rpcErr.Code)
		return
	}
	if st != nil && st.PendingRewindBeforeSeq > 0 {
		restoreAsPaused("session has a pending rewind", protocol.ErrSessionBusy)
		return
	}
	if !m.isPromptQueueEligible(item.AgentType, cs, st) {
		restoreAsPaused("session is no longer eligible for native auto-dispatch", protocol.ErrBadRequest)
		return
	}

	// 2. Re-verify local ControlGuard security policy (readonly, CLI/path, model, full-access, agent_mode).
	if policyErr := m.validateQueuedPromptPolicy(item.AgentType, cs.rec.ProjectPath, item.Patch); policyErr != nil {
		restoreAsPaused(policyErr.Message, policyErr.Code)
		return
	}

	// 3. Re-check session idle.
	if busyErr := m.checkSessionIdle(item.AgentType, item.SessionID, cs); busyErr != nil {
		restoreAsPaused(busyErr.Message, busyErr.Code)
		return
	}

	// 4. Re-resolve @file attachments fresh from disk (re-running full symlink + secret + size checks)
	// and combine with the stored validated image payloads.
	input := runtime.PromptInput{
		Text:   item.Text,
		Images: cloneResolvedImages(item.Images),
	}
	if len(item.FileRefs) > 0 {
		fileInput, fileErr := m.resolvePromptInput(cs.rec.ProjectPath, "", item.FileRefs)
		if fileErr != nil {
			restoreAsPaused(fileErr.Message, fileErr.Code)
			return
		}
		input.Files = fileInput.Files
	}
	if !input.HasContent() {
		restoreAsPaused("prompt text or attachments required", protocol.ErrBadRequest)
		return
	}

	// 5. Final pre-send check: abort dispatch cleanly if stopping, cleared (rewind/prune),
	// paused concurrently (e.g. plain Stop or machine readonly switch), or read-only mode is active.
	if m.isStopping() || ctx.Err() != nil {
		m.finishQueuedDispatchDropped(item, gen)
		return
	}
	m.queueMu.Lock()
	q := m.promptQueues[key]
	if q == nil || q.generation != gen {
		m.queueMu.Unlock()
		m.finishQueuedDispatchDropped(item, gen)
		return
	}
	if q.paused {
		existingReason := q.pauseReason
		m.queueMu.Unlock()
		restoreAsPaused(existingReason, "")
		return
	}
	// Discard any stale OnNativeTurnFinished from a prior turn before starting the new turn.
	q.turnFinishedWhileDraining = false
	q.turnErrWhileDraining = nil
	m.queueMu.Unlock()

	if checker := m.policyChecker(); (checker != nil && checker.Mode() == config.ModeReadOnly) || (checker == nil && m.cfg != nil && m.cfg.Mode == config.ModeReadOnly) {
		restoreAsPaused("machine is in read-only kill-switch mode", protocol.ErrMachineReadOnly)
		return
	}

	// 6. Execute the native send path.
	if sendErr := m.executeNativeSend(ctx, item.AgentType, item.SessionID, cs, st, item.Text, input, cloneConfigPatch(item.Patch), item.MarkRemoteOrigin); sendErr != nil {
		restoreAsPaused(sendErr.Message, sendErr.Code)
		return
	}

	// 7. Dispatch succeeded: release image byte accounting, clear draining, and handle any fast turn completion.
	m.recordAudit("auto_dispatch_prompt", "ok", fmt.Sprintf("agent=%s session=%s queue_id=%s images=%d files=%d",
		item.AgentType, item.SessionID, item.QueueID, len(input.Images), len(input.Files)))

	var pendingFinish bool
	var pendingErr error
	m.queueMu.Lock()
	m.subtractQueuedImageBytesLocked(item.ImageBytes)
	if curQ := m.promptQueues[key]; curQ != nil {
		curQ.draining = false
		pendingFinish = curQ.turnFinishedWhileDraining
		pendingErr = curQ.turnErrWhileDraining
		curQ.turnFinishedWhileDraining = false
		curQ.turnErrWhileDraining = nil
		if len(curQ.items) == 0 {
			curQ.paused = false
			curQ.pauseReason = ""
			curQ.interruptTargetID = ""
			delete(m.promptQueues, key)
		}
	}
	m.queueMu.Unlock()

	m.emitQueueUpdated(ctx, item.AgentType, item.SessionID)
	m.NotifySessionStateChanged(ctx, item.AgentType, item.SessionID)

	if pendingFinish && !m.isStopping() {
		rt := m.runtimeMgr()
		if rt == nil || !rt.IsSessionBusy(item.AgentType, item.SessionID) {
			m.OnNativeTurnFinished(ctx, item.AgentType, item.SessionID, pendingErr)
		}
	}
}
