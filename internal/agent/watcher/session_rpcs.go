package watcher

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/adapters"
	"github.com/66Ronghua99/Hydra/internal/agent/files"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/agent/store"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	"github.com/google/uuid"
)

const (
	maxPromptImages         = 4
	maxSingleImageBytes     = 2 << 20
	maxTotalImageBytes      = 6 << 20
	maxPromptFiles          = 10
	maxSingleFileEmbedBytes = files.DefaultContextEmbedBytes
	maxTotalFileEmbedBytes  = 256 << 10
)

func (m *Manager) ListSessions(ctx context.Context) ([]protocol.SessionSummary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !m.isBaselined() {
		if err := m.ensureBaseline(ctx); err != nil {
			return nil, err
		}
	}

	m.mu.RLock()
	snaps := make([]cachedSession, 0, len(m.sessions))
	seen := make(map[string]bool, len(m.sessions))
	for k, cs := range m.sessions {
		snaps = append(snaps, cs)
		seen[k] = true
	}
	m.mu.RUnlock()

	if m.state != nil {
		if seeded, err := m.state.ListSeededSessions(); err == nil {
			for _, st := range seeded {
				k := m.runs.Key(st.AgentType, st.SessionID)
				if seen[k] || strings.TrimSpace(st.SeededProjectPath) == "" {
					continue
				}
				if _, ok := m.adapters[st.AgentType]; !ok {
					continue
				}
				if !adapters.IsProjectPathAllowed(st.SeededProjectPath, m.cfg.AllowedRoots) {
					continue
				}
				snaps = append(snaps, m.syntheticCachedSession(st))
				seen[k] = true
			}
		}
	}

	out := make([]protocol.SessionSummary, 0, len(snaps))
	for _, cs := range snaps {
		var st *store.SessionState
		if m.state != nil {
			st, _ = m.state.Get(cs.rec.AgentType, cs.rec.SessionID)
			if st != nil && st.Hidden {
				continue
			}
		}
		out = append(out, m.buildSummary(cs, st))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastCompletedAt != out[j].LastCompletedAt {
			return out[i].LastCompletedAt > out[j].LastCompletedAt
		}
		if out[i].AgentType != out[j].AgentType {
			return out[i].AgentType < out[j].AgentType
		}
		return out[i].SessionID < out[j].SessionID
	})
	return out, nil
}

func (m *Manager) ReadMessages(ctx context.Context, agentType, sessionID string, beforeSeq int64, limit int) ([]protocol.ContentMessage, error) {
	cs, st, rpcErr := m.lookupSessionForAction(agentType, sessionID)
	if rpcErr != nil {
		if rpcErr.Code == protocol.ErrNotFound {
			return []protocol.ContentMessage{}, nil
		}
		return nil, fmt.Errorf("%s", rpcErr.Message)
	}
	if strings.TrimSpace(cs.rec.FilePath) != "" {
		adapter := m.adapters[agentType]
		if !adapters.IsUnderAnyRoot(cs.rec.FilePath, adapter.WatchRoots()) {
			return nil, fmt.Errorf("session transcript path outside watch roots")
		}
	}
	msgs, err := m.readFullDisplayMessages(agentType, sessionID, cs, st, true)
	if err != nil {
		return nil, err
	}
	// Server-side turn ownership: while a healthy native turn owns live output, suppress
	// uncommitted mid-turn assistant echoes (seq > turnBaseSeq) so clients never render
	// duplicate bubbles alongside live_segments. Always preserve user messages and prior turns.
	if rt := m.runtimeMgr(); rt != nil {
		if active, turnBaseSeq, suppressMidTurnAssistant := rt.ActiveTurnOwnership(agentType, sessionID); active && suppressMidTurnAssistant {
			filtered := make([]protocol.ContentMessage, 0, len(msgs))
			for _, msg := range msgs {
				if msg.Role == "assistant" && msg.Seq > turnBaseSeq {
					continue
				}
				filtered = append(filtered, msg)
			}
			msgs = filtered
		}
	}
	if st == nil || st.PendingRewindBeforeSeq <= 0 {
		msgs = m.overlayPendingUserMessages(m.runs.Key(agentType, sessionID), msgs)
	}
	if beforeSeq > 0 {
		filtered := make([]protocol.ContentMessage, 0, len(msgs))
		for _, msg := range msgs {
			if msg.Seq < beforeSeq {
				filtered = append(filtered, msg)
			}
		}
		msgs = filtered
	}
	if limit > 0 && len(msgs) > limit {
		msgs = msgs[len(msgs)-limit:]
	}
	if len(msgs) == 0 {
		return []protocol.ContentMessage{}, nil
	}
	out := make([]protocol.ContentMessage, len(msgs))
	copy(out, msgs)
	return out, nil
}

func (m *Manager) GetCLICatalog(ctx context.Context, agentType, projectPath string) (*protocol.CLICatalog, *protocol.RPCError) {
	if _, ok := m.adapters[agentType]; !ok {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "adapter not enabled"}
	}
	rt := m.runtimeMgr()
	if rt == nil {
		policy := m.cfg.CLIPolicies[agentType]
		return &protocol.CLICatalog{
			AgentType:         agentType,
			NativeSupported:   false,
			AllowFullAccess:   policy.AllowFullAccess,
			DefaultPermission: "default",
			Models:            []protocol.ModelOption{},
		}, nil
	}
	return rt.ListCatalog(ctx, agentType, projectPath)
}

func (m *Manager) GetSessionLiveState(ctx context.Context, agentType, sessionID string) (*protocol.SessionLiveState, *protocol.RPCError) {
	cs, st, rpcErr := m.lookupSessionForAction(agentType, sessionID)
	if rpcErr != nil {
		return nil, rpcErr
	}
	attachWatcherState := func(live *protocol.SessionLiveState) *protocol.SessionLiveState {
		if live == nil {
			return nil
		}
		if st != nil && st.PendingRewindBeforeSeq > 0 {
			live.PendingRewindBeforeSeq = st.PendingRewindBeforeSeq
			live.PendingRewindPrompt = st.PendingRewindPrompt
		}
		views, queuePaused, queuePauseReason := m.queuedPromptViews(agentType, sessionID)
		if len(views) > 0 {
			live.QueuedPrompts = views
			live.QueuePaused = queuePaused
			live.QueuePauseReason = queuePauseReason
		}
		return live
	}
	rt := m.runtimeMgr()
	key := m.runs.Key(agentType, sessionID)
	diskErrDismissed := st != nil && !m.hasNativeError(key) && isErrorDismissed(cs.rec.LastErrorAt, cs.rec.UpdatedAt, st.DismissedErrorAt)
	if rt == nil {
		policy := m.cfg.CLIPolicies[agentType]
		status := cs.rec.Status
		lastErr := cs.rec.LastError
		lastErrAt := cs.rec.LastErrorAt
		if status == "error" && diskErrDismissed {
			status = "idle"
			lastErr = ""
			lastErrAt = 0
		}
		return attachWatcherState(&protocol.SessionLiveState{
			AgentType: agentType,
			SessionID: sessionID,
			Status:    status,
			Config: protocol.SessionConfigState{
				PermissionMode:  "default",
				AllowFullAccess: policy.AllowFullAccess,
				AvailableModels: []protocol.ModelOption{},
			},
			PendingInteractions: []protocol.PendingInteraction{},
			LastError:           lastErr,
			LastErrorAt:         lastErrAt,
		}), nil
	}
	// Do not eagerly spawn an isolated CLI process (e.g. Orca agy-sessions/<hash>) merely
	// to view or monitor a session; attach lazily only when the user actually sends a write RPC.
	openIfInactive := cs.mode != "local_tmux" && cs.rec.AppDataDir == "" && !m.isBotOrInternalSession(agentType, sessionID, cs.rec.ProjectPath)
	live, rpcErr := rt.GetSessionLiveState(ctx, agentType, sessionID, cs.rec.ProjectPath, openIfInactive)
	if rpcErr == nil && live != nil {
		ov, hasOv := rt.OverlaySummary(agentType, sessionID)
		preserveDiskErr := cs.rec.Status == "error" && !diskErrDismissed && live.Status == "idle" && (!hasOv || !ov.HasExecutedTurn)
		preserveDiskRunning := (cs.rec.Status == "running" && live.Status == "idle" && !live.Config.RuntimeActive && !hasOv) ||
			(live.Status == "idle" && m.IsAdapterBackgroundRunning(agentType, sessionID))
		if preserveDiskErr {
			live.Status = "error"
			if live.LastError == "" {
				live.LastError = cs.rec.LastError
				live.LastErrorAt = cs.rec.LastErrorAt
			}
		} else if preserveDiskRunning {
			live.Status = "running"
		} else {
			if live.Status == "error" && live.LastError == "" && cs.rec.LastError != "" {
				live.LastError = cs.rec.LastError
				live.LastErrorAt = cs.rec.LastErrorAt
			}
			effectiveSummaryStatus := live.Status
			if effectiveSummaryStatus == "background_running" || effectiveSummaryStatus == "cancelling" {
				effectiveSummaryStatus = "running"
			}
			if live.Config.RuntimeActive && effectiveSummaryStatus != "" && effectiveSummaryStatus != cs.rec.Status {
				m.NotifySessionStateChanged(ctx, agentType, sessionID)
			}
		}
	}
	return attachWatcherState(live), rpcErr
}

func (m *Manager) SetSessionConfig(ctx context.Context, agentType, sessionID, projectPath string, patch runtime.ConfigPatch) (*protocol.SessionConfigState, *protocol.RPCError) {
	cs, _, rpcErr := m.lookupSessionForAction(agentType, sessionID)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if cs.mode == "local_tmux" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "session is controlled by local tmux; switch to native takeover first"}
	}
	if cs.rec.AppDataDir != "" {
		if busyErr := m.checkSessionIdle(agentType, sessionID, cs); busyErr != nil {
			return nil, busyErr
		}
	}
	effectivePath := cs.rec.ProjectPath
	if effectivePath == "" {
		effectivePath = projectPath
	}
	if strings.TrimSpace(effectivePath) == "" || !m.isSessionPathAllowed(agentType, sessionID, effectivePath) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "session project path outside allowed_roots"}
	}
	rt := m.runtimeMgr()
	if rt == nil {
		if m.state != nil {
			_ = m.state.SetSessionConfig(agentType, sessionID, patch.PermissionMode, patch.Model, patch.Effort, patch.AgentMode)
		}
		m.NotifySessionStateChanged(ctx, agentType, sessionID)
		live, err := m.GetSessionLiveState(ctx, agentType, sessionID)
		if err != nil {
			return nil, err
		}
		return &live.Config, nil
	}
	return rt.SetSessionConfig(ctx, agentType, sessionID, effectivePath, patch)
}

func (m *Manager) RespondInteraction(ctx context.Context, agentType, sessionID string, resp runtime.InteractionResponse) *protocol.RPCError {
	if _, ok := m.adapters[agentType]; !ok {
		return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "adapter not enabled"}
	}
	rt := m.runtimeMgr()
	if rt == nil {
		return &protocol.RPCError{Code: protocol.ErrNotFound, Message: "native interactive runtime not configured"}
	}
	return rt.RespondInteraction(ctx, agentType, sessionID, resp)
}

func (m *Manager) TakeoverNative(ctx context.Context, agentType, sessionID, projectPath string) (*protocol.SessionSummary, *protocol.RPCError) {
	if _, ok := m.adapters[agentType]; !ok {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "adapter not enabled"}
	}
	rt := m.runtimeMgr()
	if rt == nil || !rt.HasNativeDriver(agentType) {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "native interactive runtime unavailable for " + agentType}
	}
	key := m.runs.Key(agentType, sessionID)
	m.mu.RLock()
	cs, ok := m.sessions[key]
	m.mu.RUnlock()
	if !ok {
		return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "session not found"}
	}
	if cs.rec.AppDataDir != "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "external isolated session already uses native ACP directly"}
	}
	effectivePath := cs.rec.ProjectPath
	if effectivePath == "" {
		effectivePath = projectPath
	}
	if strings.TrimSpace(effectivePath) == "" || !adapters.IsProjectPathAllowed(effectivePath, m.cfg.AllowedRoots) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "session project path outside allowed_roots"}
	}

	paneToOverride := cs.paneID
	// Verify native session open/resume succeeds BEFORE persisting takeover state.
	if _, rpcErr := rt.EnsureSession(ctx, agentType, sessionID, effectivePath); rpcErr != nil {
		return nil, rpcErr
	}
	if m.state != nil {
		if err := m.state.SetNativeTakeover(agentType, sessionID, paneToOverride); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
		}
	}

	var updatedCS cachedSession
	var found bool
	m.mu.Lock()
	if cur, exists := m.sessions[key]; exists {
		cur.mode = "native"
		cur.paneID = ""
		cur.pane = nil
		m.sessions[key] = cur
		updatedCS = cur
		found = true
	}
	m.mu.Unlock()
	if !found {
		return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "session not found"}
	}

	summary := m.buildSummary(updatedCS, nil)
	m.emitSessionUpdated(ctx, updatedCS, nil)
	m.recordAudit("takeover_native", "ok", fmt.Sprintf("agent=%s session=%s prev_pane=%s", agentType, sessionID, paneToOverride))
	return &summary, nil
}

var allowedImageMIMEs = map[string]bool{
	"image/png":  true,
	"image/jpeg": true,
	"image/webp": true,
	"image/gif":  true,
}

func (m *Manager) resolvePromptInput(projectPath, text string, attachments []protocol.PromptAttachment) (runtime.PromptInput, *protocol.RPCError) {
	input := runtime.PromptInput{Text: text}
	if strings.TrimSpace(text) == "" && len(attachments) == 0 {
		return input, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "prompt text or attachments required"}
	}
	if len(attachments) == 0 {
		return input, nil
	}

	resolver := m.fileResolver()
	imgCount := 0
	totalImgBytes := 0
	fileCount := 0
	remainingEmbed := maxTotalFileEmbedBytes

	for _, att := range attachments {
		switch strings.ToLower(strings.TrimSpace(att.Type)) {
		case "image":
			imgCount++
			if imgCount > maxPromptImages {
				return runtime.PromptInput{}, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: fmt.Sprintf("too many image attachments (max %d)", maxPromptImages),
				}
			}
			mime := strings.ToLower(strings.TrimSpace(att.MIMEType))
			if !allowedImageMIMEs[mime] {
				return runtime.PromptInput{}, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: fmt.Sprintf("unsupported image mime_type %q", att.MIMEType),
				}
			}
			b64 := strings.TrimSpace(att.DataBase64)
			if b64 == "" {
				return runtime.PromptInput{}, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: "image attachment data_base64 is required",
				}
			}
			if strings.ContainsAny(b64, "\r\n\t ") {
				return runtime.PromptInput{}, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: "image attachment data_base64 must not contain whitespace or newlines",
				}
			}
			if base64.StdEncoding.DecodedLen(len(b64)) > maxSingleImageBytes+2 {
				return runtime.PromptInput{}, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: fmt.Sprintf("image attachment exceeds %d bytes limit", maxSingleImageBytes),
				}
			}
			decoded, err := base64.StdEncoding.DecodeString(b64)
			if err != nil || len(decoded) == 0 {
				return runtime.PromptInput{}, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: "image attachment contains invalid base64 data",
				}
			}
			if len(decoded) > maxSingleImageBytes {
				return runtime.PromptInput{}, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: fmt.Sprintf("image attachment exceeds %d bytes limit", maxSingleImageBytes),
				}
			}
			totalImgBytes += len(decoded)
			if totalImgBytes > maxTotalImageBytes {
				return runtime.PromptInput{}, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: fmt.Sprintf("total image attachments exceed %d bytes limit", maxTotalImageBytes),
				}
			}
			detected := http.DetectContentType(decoded)
			if detected != mime {
				return runtime.PromptInput{}, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: fmt.Sprintf("image content type mismatch: declared %q, detected %q", mime, detected),
				}
			}
			input.Images = append(input.Images, runtime.ResolvedImage{
				MIMEType:   mime,
				DataBase64: base64.StdEncoding.EncodeToString(decoded),
				Name:       strings.TrimSpace(att.Name),
				SizeBytes:  len(decoded),
			})

		case "project_file":
			fileCount++
			if fileCount > maxPromptFiles {
				return runtime.PromptInput{}, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: fmt.Sprintf("too many project file attachments (max %d)", maxPromptFiles),
				}
			}
			if resolver == nil {
				return runtime.PromptInput{}, &protocol.RPCError{
					Code:    protocol.ErrInternal,
					Message: "file context resolver not configured",
				}
			}
			budget := maxSingleFileEmbedBytes
			if remainingEmbed < budget {
				budget = remainingEmbed
			}
			cf, rpcErr := resolver.ResolveContextFile(projectPath, att.Path, att.StartLine, att.EndLine, budget)
			if rpcErr != nil {
				return runtime.PromptInput{}, rpcErr
			}
			if cf.Mode == "embedded" {
				remainingEmbed -= len(cf.Content)
				if remainingEmbed < 0 {
					remainingEmbed = 0
				}
			}
			input.Files = append(input.Files, runtime.ResolvedFile{
				RelPath:   cf.RelPath,
				AbsPath:   cf.AbsPath,
				URI:       cf.URI,
				MIMEType:  cf.MIMEType,
				StartLine: cf.StartLine,
				EndLine:   cf.EndLine,
				Mode:      cf.Mode,
				Content:   cf.Content,
				SizeBytes: cf.SizeBytes,
			})

		default:
			return runtime.PromptInput{}, &protocol.RPCError{
				Code:    protocol.ErrBadRequest,
				Message: fmt.Sprintf("unsupported attachment type %q", att.Type),
			}
		}
	}
	return input, nil
}

func derivePromptTitle(input runtime.PromptInput) string {
	if strings.TrimSpace(input.Text) != "" {
		return adapters.TruncatePreview(input.Text, 60)
	}
	if len(input.Images) == 1 && len(input.Files) == 0 {
		return "[Image]"
	}
	if len(input.Images) > 1 && len(input.Files) == 0 {
		return fmt.Sprintf("[%d images]", len(input.Images))
	}
	if len(input.Files) > 0 {
		return adapters.TruncatePreview("@"+input.Files[0].RelPath, 60)
	}
	return "New Session"
}

func (m *Manager) computeNextPromptSeq(agentType, sessionID string, cs cachedSession, st *store.SessionState) (nextUserSeq int64, curUserCount int, curLastSeq int64) {
	nextUserSeq = 1
	if curMsgs, err := m.readFullDisplayMessages(agentType, sessionID, cs, st, true); err == nil {
		curUserCount = countUserMessages(curMsgs)
		if len(curMsgs) > 0 {
			curLastSeq = curMsgs[len(curMsgs)-1].Seq
			nextUserSeq = curLastSeq + 1
		}
	}
	if curLastSeq == 0 {
		if st != nil {
			var prefixLen int64
			if st.HistoryPrefixJSON != "" {
				prefixLen = int64(len(parseHistoryPrefix(st.HistoryPrefixJSON)))
			}
			curLastSeq = prefixLen + max(st.LastUserSeq, st.LastContentSeq)
		} else {
			curLastSeq = max(cs.rec.LatestUserSeq, cs.rec.LatestAssistantSeq)
		}
	}
	return nextUserSeq, curUserCount, curLastSeq
}

func (m *Manager) executeNativeSend(
	ctx context.Context,
	agentType, sessionID string,
	cs cachedSession,
	st *store.SessionState,
	rawText string,
	input runtime.PromptInput,
	patch runtime.ConfigPatch,
	markRemoteOrigin bool,
) *protocol.RPCError {
	rt := m.runtimeMgr()
	if rt == nil || !rt.HasNativeDriver(agentType) {
		return &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "native interactive runtime unavailable for " + agentType}
	}
	key := m.runs.Key(agentType, sessionID)
	nextUserSeq, curUserCount, curLastSeq := m.computeNextPromptSeq(agentType, sessionID, cs, st)
	pendingMarkdown := formatPendingUserMarkdown(rawText, len(input.Images), input.Files)

	// If this is the first prompt on a mid-history ACP fork, inject its seeded context once.
	clearSeed := false
	if st != nil && st.PendingContextSeed {
		if envelope := buildRebindContextEnvelope(parseHistoryPrefix(st.HistoryPrefixJSON)); envelope != "" {
			if strings.TrimSpace(input.Text) != "" {
				input.Text = envelope + "\n\n" + input.Text
			} else {
				input.Text = envelope
			}
			clearSeed = true
		}
	}
	cpID := m.capturePreTurnCheckpoint(ctx, agentType, sessionID, cs.rec.ProjectPath, nextUserSeq)
	m.cancelGraceTimer(key)
	pendingID := m.enqueuePendingUserMessage(key, pendingMarkdown, curUserCount, curLastSeq, false)
	if rpcErr := rt.SendPrompt(ctx, agentType, sessionID, cs.rec.ProjectPath, input, patch); rpcErr != nil {
		m.removePendingUserMessage(key, pendingID)
		if rpcErr.Code != protocol.ErrBadRequest {
			m.NotifySessionStateChanged(ctx, agentType, sessionID)
		}
		if cpID != "" && m.state != nil {
			if pruned, _ := m.state.PruneCheckpointsFromSeq(agentType, sessionID, nextUserSeq); len(pruned) > 0 {
				if cpMgr := m.checkpointMgr(); cpMgr != nil {
					cpMgr.DeleteRefs(ctx, cs.rec.ProjectPath, pruned)
				}
			}
		}
		return rpcErr
	}
	if clearSeed && m.state != nil {
		_ = m.state.ClearPendingContextSeed(agentType, sessionID)
	}
	if markRemoteOrigin && m.state != nil {
		_ = m.state.MarkRemoteOrigin(agentType, sessionID, true)
	}
	if len(input.Images) > 0 || len(input.Files) > 0 {
		m.recordAudit("send_prompt_attachments", "ok", fmt.Sprintf("agent=%s session=%s images=%d files=%d", agentType, sessionID, len(input.Images), len(input.Files)))
	}
	m.clearStaleRunning(key)
	m.ClearNativeTurnError(agentType, sessionID)
	return nil
}

func (m *Manager) SendPrompt(ctx context.Context, agentType, sessionID, text string, attachments []protocol.PromptAttachment, patch runtime.ConfigPatch) (*protocol.SendPromptResponse, *protocol.RPCError) {
	key := m.runs.Key(agentType, sessionID)
	if !m.tryAcquireSessionOp(key) {
		return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "another session mutation is already in progress"}
	}
	defer m.releaseSessionOp(key)

	cs, st, rpcErr := m.lookupSessionForAction(agentType, sessionID)
	if rpcErr != nil {
		return nil, rpcErr
	}
	adapter := m.adapters[agentType]
	busyErr := m.checkSessionIdle(agentType, sessionID, cs)
	queueEligible := m.isPromptQueueEligible(agentType, cs, st)
	if busyErr != nil {
		rt := m.runtimeMgr()
		rtBusy := rt != nil && rt.IsSessionBusy(agentType, sessionID)
		bgRunning := m.IsAdapterBackgroundRunning(agentType, sessionID)
		if !queueEligible || (!rtBusy && !bgRunning) {
			return nil, busyErr
		}
		return m.enqueueQueuedPrompt(ctx, agentType, sessionID, cs, text, attachments, patch)
	}
	if queueEligible && m.hasQueuedOrDraining(key) {
		return m.enqueueQueuedPrompt(ctx, agentType, sessionID, cs, text, attachments, patch)
	}

	// ACP lazy in-place rebind: user clicked Back earlier and is now sending the revised message.
	if st != nil && st.PendingRewindBeforeSeq > 0 {
		return m.executeACPRebindSend(ctx, agentType, sessionID, cs, st, text, attachments, patch)
	}

	if cs.mode == "local_tmux" && cs.paneID != "" && m.tmux != nil {
		if !m.tryAcquireTmuxOp(key) {
			return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session tmux operation already in progress"}
		}
		defer m.releaseTmuxOp(key)

		m.mu.RLock()
		if latest, okLatest := m.sessions[key]; okLatest {
			cs = latest
		}
		m.mu.RUnlock()

		if cs.mode == "local_tmux" && cs.paneID != "" {
			matched, forbidden := m.verifyLiveTmuxPane(ctx, adapter, cs)
			if forbidden {
				m.clearStaleTmuxPane(key, cs.paneID)
				return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "tmux pane working directory outside allowed_roots"}
			}
			if matched {
				if len(attachments) > 0 {
					return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "attachments require native interactive runtime; switch to Native Takeover first"}
				}
				nextUserSeq, curUserCount, curLastSeq := m.computeNextPromptSeq(agentType, sessionID, cs, st)
				m.capturePreTurnCheckpoint(ctx, agentType, sessionID, cs.rec.ProjectPath, nextUserSeq)
				m.cancelGraceTimer(key)
				pendingID := m.enqueuePendingUserMessage(key, formatPendingUserMarkdown(text, 0, nil), curUserCount, curLastSeq, true)
				if err := m.tmux.SendPrompt(ctx, cs.paneID, text); err != nil {
					m.removePendingUserMessage(key, pendingID)
					return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
				}
				m.clearStaleRunning(key)
				m.ClearNativeTurnError(agentType, sessionID)
				m.emitSessionUpdated(ctx, cs, nil)
				return &protocol.SendPromptResponse{OK: true}, nil
			}
			m.clearStaleTmuxPane(key, cs.paneID)
		}
	}

	// Primary path: persistent native interactive runtime (ACP / Codex app-server).
	if rt := m.runtimeMgr(); rt != nil && rt.HasNativeDriver(agentType) {
		input, rpcErr := m.resolvePromptInput(cs.rec.ProjectPath, text, attachments)
		if rpcErr != nil {
			return nil, rpcErr
		}
		if rpcErr := m.executeNativeSend(ctx, agentType, sessionID, cs, st, text, input, patch, false); rpcErr != nil {
			return nil, rpcErr
		}
		return &protocol.SendPromptResponse{OK: true}, nil
	}

	if len(attachments) > 0 {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "attachments require native interactive runtime"}
	}

	// Fallback path: legacy one-shot CLI execution when native runtime is unavailable/disabled.
	runCtx, ok := m.managedRunContext()
	if !ok {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session watcher is shutting down"}
	}
	permMode := ""
	if patch.PermissionMode != nil {
		permMode = strings.TrimSpace(*patch.PermissionMode)
	}
	cmd, err := adapter.RunFollowUp(runCtx, cs.rec, text, adapters.PromptOptions{
		PermissionMode: permMode,
		Policy:         m.cfg.CLIPolicies[agentType],
	})
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	nextUserSeq, curUserCount, curLastSeq := m.computeNextPromptSeq(agentType, sessionID, cs, st)
	m.capturePreTurnCheckpoint(ctx, agentType, sessionID, cs.rec.ProjectPath, nextUserSeq)
	m.cancelGraceTimer(key)
	pendingID := m.enqueuePendingUserMessage(key, formatPendingUserMarkdown(text, 0, nil), curUserCount, curLastSeq, true)
	if rpcErr := m.startManagedRun(key, cmd, func(_ error) {
		if m.isStopping() || runCtx.Err() != nil {
			return
		}
		m.scanAll(runCtx, false)
		if !m.isSessionRunning(agentType, sessionID) && m.ClearPendingUserMessages(agentType, sessionID) {
			m.NotifySessionStateChanged(runCtx, agentType, sessionID)
		}
	}); rpcErr != nil {
		m.removePendingUserMessage(key, pendingID)
		return nil, rpcErr
	}

	m.clearStaleRunning(key)
	m.ClearNativeTurnError(agentType, sessionID)
	m.markSessionRunning(runCtx, key)
	return &protocol.SendPromptResponse{OK: true}, nil
}

func (m *Manager) markSessionRunning(ctx context.Context, key string) {
	var cs cachedSession
	var updated bool
	m.mu.Lock()
	if cur, ok := m.sessions[key]; ok && m.isSessionRunning(cur.rec.AgentType, cur.rec.SessionID) {
		cur.rec.Status = "running"
		cur.rec.LastError = ""
		cur.rec.LastErrorAt = 0
		m.sessions[key] = cur
		cs = cur
		updated = true
	}
	m.mu.Unlock()
	if updated {
		m.emitSessionUpdated(ctx, cs, nil)
	}
}

func (m *Manager) CreateSession(ctx context.Context, agentType, projectPath, text string, attachments []protocol.PromptAttachment, patch runtime.ConfigPatch) (*protocol.SessionSummary, *protocol.RPCError) {
	adapter, ok := m.adapters[agentType]
	if !ok {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "adapter not enabled"}
	}
	projectPath = strings.TrimSpace(projectPath)
	if projectPath == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "project_path is required"}
	}
	if !filepath.IsAbs(projectPath) {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "project_path must be absolute"}
	}
	if !adapters.IsProjectPathAllowed(projectPath, m.cfg.AllowedRoots) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project path outside allowed_roots"}
	}
	canonicalPath, evalErr := filepath.EvalSymlinks(filepath.Clean(projectPath))
	if evalErr != nil {
		if errors.Is(evalErr, os.ErrNotExist) {
			return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "project directory not found"}
		}
		if errors.Is(evalErr, os.ErrPermission) {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project directory permission denied"}
		}
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: evalErr.Error()}
	}
	canonicalPath = filepath.Clean(canonicalPath)
	if !adapters.IsProjectPathAllowed(canonicalPath, m.cfg.AllowedRoots) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project path outside allowed_roots"}
	}
	info, statErr := os.Stat(canonicalPath)
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "project directory not found"}
		}
		if errors.Is(statErr, os.ErrPermission) {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project directory permission denied"}
		}
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: statErr.Error()}
	}
	if !info.IsDir() {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "project_path must be a directory"}
	}

	// Primary path: native interactive runtime creates the session directly with real sessionID.
	if rt := m.runtimeMgr(); rt != nil && rt.HasNativeDriver(agentType) {
		input, rpcErr := m.resolvePromptInput(canonicalPath, text, attachments)
		if rpcErr != nil {
			return nil, rpcErr
		}
		pendingMarkdown := formatPendingUserMarkdown(text, len(input.Images), input.Files)
		sessionID, cfgState, rpcErr := rt.CreateSession(ctx, agentType, canonicalPath, input, patch)
		if rpcErr != nil {
			return nil, rpcErr
		}
		if len(input.Images) > 0 || len(input.Files) > 0 {
			m.recordAudit("create_session_attachments", "ok", fmt.Sprintf("agent=%s session=%s images=%d files=%d", agentType, sessionID, len(input.Images), len(input.Files)))
		}
		if m.state != nil {
			_ = m.state.MarkCreatedRemotely(agentType, sessionID)
		}
		now := m.now()
		nowUnix := now.Unix()
		rec := adapters.SessionRecord{
			AgentType:   agentType,
			SessionID:   sessionID,
			Title:       derivePromptTitle(input),
			ProjectPath: canonicalPath,
			Status:      "running",
			UpdatedAt:   nowUnix,
		}
		cs := cachedSession{
			rec:             rec,
			mode:            "native",
			createdRemotely: true,
		}
		key := m.runs.Key(agentType, sessionID)
		var pendingID string
		if strings.TrimSpace(pendingMarkdown) != "" {
			pendingID = "pum-" + uuid.NewString()
		}
		m.mu.Lock()
		m.sessions[key] = cs
		if pendingID != "" {
			m.pendingUserMsgs[key] = append(m.pendingUserMsgs[key], pendingUserMessage{
				id:            pendingID,
				markdown:      pendingMarkdown,
				timestamp:     nowUnix,
				createdAt:     now,
				baseUserCount: 0,
				expectedSeq:   1,
				nonNative:     false,
			})
		}
		m.mu.Unlock()
		// Re-check runtime status after registration so a turn that terminated or
		// crashed concurrently with registration cannot leave an orphaned native pending entry.
		if pendingID != "" && !rt.IsSessionBusy(agentType, sessionID) {
			m.removePendingUserMessage(key, pendingID)
		}

		summary := m.buildSummary(cs, nil)
		if cfgState != nil {
			summary.PermissionMode = cfgState.PermissionMode
			summary.Model = cfgState.CurrentModel
			summary.Effort = cfgState.CurrentEffort
			summary.AgentMode = cfgState.CurrentAgentMode
		}
		m.emitSessionUpdated(ctx, cs, nil)
		return &summary, nil
	}

	if len(attachments) > 0 {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "attachments require native interactive runtime"}
	}

	// Fallback path: legacy one-shot CLI execution.
	runCtx, ok := m.managedRunContext()
	if !ok {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session watcher is shutting down"}
	}
	permMode := ""
	if patch.PermissionMode != nil {
		permMode = strings.TrimSpace(*patch.PermissionMode)
	}
	cmd, err := adapter.RunNewSession(runCtx, canonicalPath, text, adapters.PromptOptions{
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
	runKey := m.runs.Key(agentType, pendingID)
	now := time.Now()
	pc := &pendingCreate{
		agentType:   agentType,
		projectPath: canonicalPath,
		pendingID:   pendingID,
		runKey:      runKey,
		createdAt:   now,
		knownIDs:    knownIDs,
	}
	m.registerPendingCreate(pc)

	if rpcErr := m.startManagedRun(runKey, cmd, func(_ error) {
		m.markPendingCreateExited(pc)
		if m.isStopping() || runCtx.Err() != nil {
			return
		}
		m.scanAll(runCtx, false)
	}); rpcErr != nil {
		m.removePendingCreate(pc)
		return nil, rpcErr
	}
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
		ControlMode:  "managed",
		RunningSince: now.Unix(),
	}, nil
}

func (m *Manager) AbortSession(ctx context.Context, agentType, sessionID string) *protocol.RPCError {
	m.ClearNativeTurnError(agentType, sessionID)
	hadPending := m.ClearPendingUserMessages(agentType, sessionID)
	// Plain user Stop pauses any pending prompt queue and clears any Insert target
	// BEFORE cancelling the runtime turn so OnTurnFinished never auto-dispatches.
	m.pauseSessionPromptQueue(ctx, agentType, sessionID, "Session was stopped")
	if rt := m.runtimeMgr(); rt != nil && rt.IsSessionBusy(agentType, sessionID) {
		return rt.CancelTurn(ctx, agentType, sessionID)
	}
	key := m.runs.Key(agentType, sessionID)
	if m.runs.IsRunning(key) {
		return m.runs.Abort(key)
	}
	if pendingKey := m.pendingRunKeyForSession(agentType, sessionID); pendingKey != "" && m.runs.IsRunning(pendingKey) {
		return m.runs.Abort(pendingKey)
	}
	m.mu.RLock()
	cs, ok := m.sessions[key]
	m.mu.RUnlock()
	if ok && cs.mode == "local_tmux" && cs.paneID != "" && m.tmux != nil {
		adapter := m.adapters[agentType]
		matched, _ := m.verifyLiveTmuxPane(ctx, adapter, cs)
		if matched {
			if err := m.tmux.SendQuickKey(ctx, cs.paneID, "C-c"); err != nil {
				return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
			}
			if hadPending {
				m.NotifySessionStateChanged(ctx, agentType, sessionID)
			}
			return nil
		}
		m.clearStaleTmuxPane(key, cs.paneID)
	}
	if ok && cs.rec.Status == "running" {
		if cs.rec.AppDataDir != "" {
			return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session is currently running externally (Orca); stop it in Orca first"}
		}
		var emitCS cachedSession
		var cleared bool
		m.mu.Lock()
		if cur, exists := m.sessions[key]; exists && cur.rec.AppDataDir == "" && cur.rec.Status == "running" {
			m.suppressStaleRunningLocked(key, cur.rec.UpdatedAt, "idle")
			cur.rec.Status = "idle"
			m.sessions[key] = cur
			emitCS = cur
			cleared = true
		}
		m.mu.Unlock()
		if cleared {
			m.emitSessionUpdated(ctx, emitCS, nil)
			m.recordAudit("abort_stale_running", "ok", fmt.Sprintf("agent=%s session=%s", agentType, sessionID))
			return nil
		}
	}
	return &protocol.RPCError{Code: protocol.ErrNotFound, Message: "no running task to abort"}
}
