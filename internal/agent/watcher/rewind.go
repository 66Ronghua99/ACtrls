package watcher

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/66Ronghua99/Hydra/internal/agent/adapters"
	"github.com/66Ronghua99/Hydra/internal/agent/checkpoint"
	"github.com/66Ronghua99/Hydra/internal/agent/clidesc"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/agent/store"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	"github.com/google/uuid"
)

const (
	rebindContextStartTag = "<actrls_rebind_context>"
	rebindContextEndTag   = "</actrls_rebind_context>"
	maxRebindContextChars = 60000
)

// SetCheckpoints wires the optional Shadow Git workspace checkpoint manager.
func (m *Manager) SetCheckpoints(cp *checkpoint.Manager) {
	m.mu.Lock()
	m.checkpoints = cp
	m.mu.Unlock()
}

func (m *Manager) checkpointMgr() *checkpoint.Manager {
	m.mu.RLock()
	cp := m.checkpoints
	m.mu.RUnlock()
	return cp
}

func parseHistoryPrefix(raw string) []protocol.ContentMessage {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var msgs []protocol.ContentMessage
	if err := json.Unmarshal([]byte(raw), &msgs); err != nil {
		return nil
	}
	return msgs
}

func marshalHistoryPrefix(msgs []protocol.ContentMessage) string {
	if len(msgs) == 0 {
		return ""
	}
	norm := make([]protocol.ContentMessage, len(msgs))
	for i, msg := range msgs {
		msg.Seq = int64(i + 1)
		msg.HasCheckpoint = false
		norm[i] = msg
	}
	b, err := json.Marshal(norm)
	if err != nil {
		return ""
	}
	return string(b)
}

// buildRebindContextEnvelope serializes prior visible turns into a bounded wrapper
// prepended to the first prompt of a replacement/forked ACP session.
func buildRebindContextEnvelope(prefix []protocol.ContentMessage) string {
	if len(prefix) == 0 {
		return ""
	}
	blocks := make([]string, 0, len(prefix))
	for _, msg := range prefix {
		roleLabel := "Assistant"
		if msg.Role == "user" {
			roleLabel = "User"
		}
		md := strings.TrimSpace(msg.Markdown)
		if md == "" {
			continue
		}
		blocks = append(blocks, fmt.Sprintf("[%s]\n%s", roleLabel, md))
	}
	if len(blocks) == 0 {
		return ""
	}

	// Keep the most recent turns within maxRebindContextChars so context windows never overflow.
	total := 0
	kept := make([]string, 0, len(blocks))
	truncated := false
	for i := len(blocks) - 1; i >= 0; i-- {
		blk := blocks[i]
		if total+len(blk) > maxRebindContextChars && len(kept) > 0 {
			truncated = true
			break
		}
		if len(blk) > maxRebindContextChars {
			blk = blk[len(blk)-maxRebindContextChars:]
			truncated = true
		}
		kept = append(kept, blk)
		total += len(blk)
	}
	for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
		kept[i], kept[j] = kept[j], kept[i]
	}

	var b strings.Builder
	b.WriteString(rebindContextStartTag)
	b.WriteString("\nThe user returned to an earlier point in this conversation. Treat the following messages as the exact prior conversation history before the user's next message:\n\n")
	if truncated {
		b.WriteString("[... earlier turns omitted ...]\n\n")
	}
	b.WriteString(strings.Join(kept, "\n\n"))
	b.WriteString("\n")
	b.WriteString(rebindContextEndTag)
	return b.String()
}

// stripRebindContextEnvelope strips our hidden context wrapper from the first user prompt
// on disk so the user never sees injected prompt boilerplate in the chat timeline.
func stripRebindContextEnvelope(md string) string {
	trimmed := strings.TrimSpace(md)
	if !strings.HasPrefix(trimmed, rebindContextStartTag) {
		return md
	}
	startIdx := 0
	endIdx := strings.LastIndex(trimmed, rebindContextEndTag)
	if endIdx <= startIdx || endIdx < len(rebindContextStartTag) {
		return md
	}
	rest := strings.TrimSpace(trimmed[endIdx+len(rebindContextEndTag):])
	return rest
}

func (m *Manager) lookupSessionForAction(agentType, sessionID string) (cachedSession, *store.SessionState, *protocol.RPCError) {
	if _, ok := m.adapters[agentType]; !ok {
		return cachedSession{}, nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "adapter not enabled"}
	}
	var st *store.SessionState
	if m.state != nil {
		st, _ = m.state.Get(agentType, sessionID)
	}
	key := m.runs.Key(agentType, sessionID)
	m.mu.RLock()
	cs, ok := m.sessions[key]
	m.mu.RUnlock()
	if !ok {
		// Allow newly seeded ACP forks/rebound sessions before their disk transcript is created.
		if st != nil && !st.Hidden && strings.TrimSpace(st.SeededProjectPath) != "" {
			cs = m.syntheticCachedSession(*st)
			ok = true
		} else if workDir, botOK := m.resolveAuthorizedBotSession(agentType, sessionID, ""); botOK {
			mode := "managed"
			status := "idle"
			if rt := m.runtimeMgr(); rt != nil {
				if rt.HasNativeDriver(agentType) {
					mode = "native"
				}
				if ov, hasOv := rt.OverlaySummary(agentType, sessionID); hasOv && ov.Status != "" {
					status = ov.Status
				}
			}
			if status == "idle" && m.isSessionRunning(agentType, sessionID) {
				status = "running"
			}
			cs = cachedSession{
				rec: adapters.SessionRecord{
					AgentType:   agentType,
					SessionID:   sessionID,
					ProjectPath: workDir,
					Status:      status,
					UpdatedAt:   m.now().Unix(),
					IsAutomated: true,
				},
				mode:               mode,
				effectiveAutomated: true,
			}
			ok = true
		}
	}
	if !ok {
		return cachedSession{}, st, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "session not found"}
	}
	if strings.TrimSpace(cs.rec.ProjectPath) == "" || !m.isSessionPathAllowed(agentType, sessionID, cs.rec.ProjectPath) {
		return cachedSession{}, st, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "session project path outside allowed_roots"}
	}
	return cs, st, nil
}

func (m *Manager) syntheticCachedSession(st store.SessionState) cachedSession {
	prefix := parseHistoryPrefix(st.HistoryPrefixJSON)
	var latestAssistant string
	var latestUserSeq, latestAssistantSeq int64
	var updatedAt int64
	for _, msg := range prefix {
		if msg.Timestamp > updatedAt {
			updatedAt = msg.Timestamp
		}
		if msg.Role == "user" {
			latestUserSeq = msg.Seq
		} else if msg.Role == "assistant" {
			latestAssistantSeq = msg.Seq
			latestAssistant = msg.Markdown
		}
	}
	if updatedAt == 0 {
		updatedAt = m.now().Unix()
	}
	title := strings.TrimSpace(st.SeededTitle)
	if title == "" && len(prefix) > 0 {
		title = adapters.TruncatePreview(prefix[0].Markdown, 60)
	}
	mode := "managed"
	if rt := m.runtimeMgr(); rt != nil && rt.HasNativeDriver(st.AgentType) {
		mode = "native"
	}
	return cachedSession{
		rec: adapters.SessionRecord{
			AgentType:               st.AgentType,
			SessionID:               st.SessionID,
			Title:                   title,
			ProjectPath:             st.SeededProjectPath,
			Status:                  "idle",
			UpdatedAt:               updatedAt,
			Messages:                prefix,
			LatestUserSeq:           latestUserSeq,
			LatestAssistantSeq:      latestAssistantSeq,
			LatestAssistantMarkdown: latestAssistant,
		},
		mode:            mode,
		createdRemotely: st.CreatedRemotely,
	}
}

func (m *Manager) checkSessionIdle(agentType, sessionID string, cs cachedSession) *protocol.RPCError {
	rt := m.runtimeMgr()
	hasActiveRuntime := false
	if rt != nil {
		if ov, ok := rt.OverlaySummary(agentType, sessionID); ok {
			hasActiveRuntime = true
			if ov.Status == "waiting_input" || ov.PendingInteractionCount > 0 {
				return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session is waiting for interaction response; answer or abort first"}
			}
			if ov.Status == "running" {
				return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session is currently running"}
			}
			if cs.rec.AppDataDir != "" && cs.rec.Status == "running" && cs.rec.UpdatedAt > ov.LastActivityAt {
				return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session is currently running"}
			}
		} else if rt.IsSessionWaitingInput(agentType, sessionID) {
			return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session is waiting for interaction response; answer or abort first"}
		}
	}
	if (!hasActiveRuntime && cs.rec.Status == "running") || m.isSessionRunning(agentType, sessionID) || m.IsAdapterBackgroundRunning(agentType, sessionID) {
		return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session is currently running"}
	}
	return nil
}

// readFullDisplayMessages loads the merged, envelope-stripped message timeline for (agentType, sessionID)
// optionally applying pending_rewind_before_seq truncation.
func (m *Manager) readFullDisplayMessages(agentType, sessionID string, cs cachedSession, st *store.SessionState, applyPendingRewind bool) ([]protocol.ContentMessage, error) {
	prefix := []protocol.ContentMessage(nil)
	if st != nil && st.HistoryPrefixJSON != "" {
		prefix = parseHistoryPrefix(st.HistoryPrefixJSON)
	}

	var diskMsgs []protocol.ContentMessage
	if strings.TrimSpace(cs.rec.FilePath) != "" {
		adapter, ok := m.adapters[agentType]
		if ok && adapters.IsUnderAnyRoot(cs.rec.FilePath, adapter.WatchRoots()) {
			if fresh, err := adapter.ParseSessionFile(cs.rec.FilePath); err == nil && fresh != nil {
				diskMsgs = fresh.Messages
			}
		}
	}

	out := make([]protocol.ContentMessage, 0, len(prefix)+len(diskMsgs))
	for i, msg := range prefix {
		msg.Seq = int64(i + 1)
		out = append(out, msg)
	}
	offset := int64(len(out))
	strippedFirstUser := false
	for _, msg := range diskMsgs {
		if !strippedFirstUser && msg.Role == "user" {
			msg.Markdown = stripRebindContextEnvelope(msg.Markdown)
			strippedFirstUser = true
		}
		msg.Seq += offset
		out = append(out, msg)
	}

	if applyPendingRewind && st != nil && st.PendingRewindBeforeSeq > 0 {
		trimmed := make([]protocol.ContentMessage, 0, len(out))
		for _, msg := range out {
			if msg.Seq < st.PendingRewindBeforeSeq {
				trimmed = append(trimmed, msg)
			}
		}
		out = trimmed
	}

	if m.state != nil && len(out) > 0 {
		if cps, err := m.state.ListPreTurnCheckpoints(agentType, sessionID); err == nil && len(cps) > 0 {
			for i := range out {
				if matchPreTurnCheckpointForMessage(out[i], cps) != nil {
					out[i].HasCheckpoint = true
				}
			}
		}
	}
	return out, nil
}

// matchPreTurnCheckpointForMessage resolves the newest pre_turn checkpoint matching msg.
// When both message and checkpoint carry non-empty turn_id, matching requires exact turn_id
// equality (preventing misaligned restores after parser-filter seq shifts). It falls back to
// user_msg_seq only when turn_id is absent on either side, and ignores out-of-range seqs.
func matchPreTurnCheckpointForMessage(msg protocol.ContentMessage, cps []store.SessionCheckpoint) *store.SessionCheckpoint {
	if msg.Role != "user" || len(cps) == 0 {
		return nil
	}
	msgTurnID := strings.TrimSpace(msg.TurnID)
	if msgTurnID != "" {
		for i := range cps {
			if strings.TrimSpace(cps[i].TurnID) == msgTurnID {
				return &cps[i]
			}
		}
	}
	if msg.Seq <= 0 {
		return nil
	}
	for i := range cps {
		cpTurnID := strings.TrimSpace(cps[i].TurnID)
		if msgTurnID != "" && cpTurnID != "" {
			continue
		}
		if cps[i].UserMsgSeq > 0 && cps[i].UserMsgSeq == msg.Seq {
			return &cps[i]
		}
	}
	return nil
}

func (m *Manager) findPreTurnCheckpointForMessage(agentType, sessionID string, targetMsg *protocol.ContentMessage, targetSeq int64) (*store.SessionCheckpoint, error) {
	if m.state == nil {
		return nil, nil
	}
	if targetMsg != nil {
		cps, err := m.state.ListPreTurnCheckpoints(agentType, sessionID)
		if err != nil {
			return nil, err
		}
		return matchPreTurnCheckpointForMessage(*targetMsg, cps), nil
	}
	if targetSeq <= 0 {
		return nil, nil
	}
	return m.state.FindPreTurnCheckpoint(agentType, sessionID, targetSeq)
}

// capturePreTurnCheckpoint takes a best-effort Shadow Git workspace snapshot right before sending a prompt.
// Never fails the prompt if checkpoints are disabled or guardrails skip snapshotting.
func (m *Manager) capturePreTurnCheckpoint(ctx context.Context, agentType, sessionID, projectPath string, nextUserSeq int64) string {
	cpMgr := m.checkpointMgr()
	if cpMgr == nil || !cpMgr.Enabled() || m.state == nil || nextUserSeq <= 0 {
		return ""
	}
	cpID := "cp-" + uuid.NewString()
	treeSHA, unavailable, err := cpMgr.Capture(ctx, projectPath, cpID)
	if err != nil || unavailable != "" || treeSHA == "" {
		return ""
	}
	if err := m.state.SaveCheckpoint(store.SessionCheckpoint{
		ID:          cpID,
		AgentType:   agentType,
		SessionID:   sessionID,
		UserMsgSeq:  nextUserSeq,
		ProjectPath: projectPath,
		TreeSHA:     treeSHA,
		Kind:        "pre_turn",
		CreatedAt:   m.now().Unix(),
	}); err != nil {
		cpMgr.DeleteRefs(ctx, projectPath, []string{cpID})
		return ""
	}
	maxKeep := m.cfg.EffectiveCheckpoints().MaxPerSession
	if pruned, err := m.state.PruneOldCheckpoints(agentType, sessionID, maxKeep); err == nil && len(pruned) > 0 {
		cpMgr.DeleteRefs(ctx, projectPath, pruned)
	}
	return cpID
}

// CheckpointDiff previews the file changes that restoring the pre_turn workspace snapshot for targetSeq would make.
func (m *Manager) CheckpointDiff(ctx context.Context, agentType, sessionID string, targetSeq int64) (*protocol.CheckpointDiffResponse, *protocol.RPCError) {
	cs, st, rpcErr := m.lookupSessionForAction(agentType, sessionID)
	if rpcErr != nil {
		return nil, rpcErr
	}
	cpMgr := m.checkpointMgr()
	if cpMgr == nil || !cpMgr.Enabled() {
		return &protocol.CheckpointDiffResponse{
			Available: false,
			Reason:    "Workspace checkpoints are disabled on this machine",
			Files:     []protocol.CheckpointFileChange{},
		}, nil
	}
	if m.state == nil || targetSeq <= 0 {
		return &protocol.CheckpointDiffResponse{
			Available: false,
			Reason:    "No workspace checkpoint recorded for this turn",
			Files:     []protocol.CheckpointFileChange{},
		}, nil
	}
	var targetMsg *protocol.ContentMessage
	if allMsgs, err := m.readFullDisplayMessages(agentType, sessionID, cs, st, false); err == nil && len(allMsgs) > 0 {
		targetMsg, _ = findUserTurnOrdinal(allMsgs, targetSeq)
		if targetMsg == nil || targetMsg.Role != "user" {
			return &protocol.CheckpointDiffResponse{
				Available: false,
				Reason:    "No workspace checkpoint recorded for this turn",
				Files:     []protocol.CheckpointFileChange{},
			}, nil
		}
	}
	cp, err := m.findPreTurnCheckpointForMessage(agentType, sessionID, targetMsg, targetSeq)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	if cp == nil {
		return &protocol.CheckpointDiffResponse{
			Available: false,
			Reason:    "No workspace checkpoint recorded for this turn",
			Files:     []protocol.CheckpointFileChange{},
		}, nil
	}
	diffResp, err := cpMgr.DiffToWorkingTree(ctx, cs.rec.ProjectPath, cp.TreeSHA)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	if diffResp.Files == nil {
		diffResp.Files = []protocol.CheckpointFileChange{}
	}
	return diffResp, nil
}

func findUserTurnOrdinal(msgs []protocol.ContentMessage, targetSeq int64) (targetMsg *protocol.ContentMessage, userTurnIdx int) {
	userIdx := -1
	lastUserTurnID := ""
	for i := range msgs {
		if msgs[i].Role == "user" {
			tid := strings.TrimSpace(msgs[i].TurnID)
			if tid == "" || tid != lastUserTurnID {
				userIdx++
			}
			lastUserTurnID = tid
		}
		if msgs[i].Seq == targetSeq {
			cp := msgs[i]
			return &cp, userIdx
		}
	}
	return nil, -1
}

// RewindSession handles conversation rewind (Codex native `thread/revert` or ACP lazy rebind),
// workspace checkpoint restoration (with automatic pre_restore snapshot), pending-rewind cancellation,
// and one-click undo of a previous workspace restore.
func (m *Manager) pinCopiedCheckpointRefs(ctx context.Context, projectPath string, copied []store.SessionCheckpoint) {
	cpMgr := m.checkpointMgr()
	if cpMgr == nil || len(copied) == 0 {
		return
	}
	refs := make(map[string]string, len(copied))
	for _, cp := range copied {
		refs[cp.ID] = cp.TreeSHA
	}
	cpMgr.PinRefs(ctx, projectPath, refs)
}

func (m *Manager) RewindSession(ctx context.Context, req protocol.RewindSessionPayload) (*protocol.RewindSessionResponse, *protocol.RPCError) {
	agentType := strings.TrimSpace(req.Agent)
	sessionID := strings.TrimSpace(req.SessionID)
	key := m.runs.Key(agentType, sessionID)
	if !m.tryAcquireSessionOp(key) {
		return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "another session mutation is already in progress"}
	}
	defer m.releaseSessionOp(key)

	cs, st, rpcErr := m.lookupSessionForAction(agentType, sessionID)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if busyErr := m.checkSessionIdle(agentType, sessionID, cs); busyErr != nil {
		return nil, busyErr
	}
	if m.isPromptQueueDraining(key) {
		return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session is dispatching a queued prompt"}
	}

	// 1. Cancel pending ACP rewind (zero-cost undo before sending).
	if req.CancelPendingRewind {
		if m.state != nil {
			if err := m.state.SetPendingRewind(agentType, sessionID, 0, ""); err != nil {
				return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
			}
		}
		m.ClearPendingUserMessages(agentType, sessionID)
		m.clearPromptQueue(ctx, agentType, sessionID)
		m.recordAudit("rewind_session_cancel", "ok", fmt.Sprintf("agent=%s session=%s", agentType, sessionID))
		m.NotifySessionStateChanged(ctx, agentType, sessionID)
		summary := m.buildSummary(cs, nil)
		return &protocol.RewindSessionResponse{
			OK:        true,
			SessionID: sessionID,
			Summary:   &summary,
		}, nil
	}

	// 2. Undo a previous workspace restore using its pre_restore checkpoint ID.
	if cpID := strings.TrimSpace(req.RestoreCheckpointID); cpID != "" {
		cpMgr := m.checkpointMgr()
		if cpMgr == nil || !cpMgr.Enabled() || m.state == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "workspace checkpoints are not enabled"}
		}
		cp, err := m.state.GetCheckpointByID(cpID)
		if err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
		}
		if cp == nil || cp.AgentType != agentType || cp.SessionID != sessionID {
			return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "checkpoint not found for session"}
		}
		undoID := "cp-" + uuid.NewString()
		preSHA, _, err := cpMgr.Restore(ctx, cs.rec.ProjectPath, cp.TreeSHA, undoID)
		if err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
		}
		_ = m.state.SaveCheckpoint(store.SessionCheckpoint{
			ID:          undoID,
			AgentType:   agentType,
			SessionID:   sessionID,
			ProjectPath: cs.rec.ProjectPath,
			TreeSHA:     preSHA,
			Kind:        "pre_restore",
			CreatedAt:   m.now().Unix(),
		})
		m.clearPromptQueue(ctx, agentType, sessionID)
		m.recordAudit("rewind_workspace_undo", "ok", fmt.Sprintf("agent=%s session=%s checkpoint=%s", agentType, sessionID, cpID))
		summary := m.buildSummary(cs, nil)
		return &protocol.RewindSessionResponse{
			OK:                     true,
			SessionID:              sessionID,
			WorkspaceRestored:      true,
			PreRestoreCheckpointID: undoID,
			Summary:                &summary,
		}, nil
	}

	if req.TargetSeq <= 0 || (!req.RewindConversation && !req.RestoreWorkspace) {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "target_seq and at least one of rewind_conversation or restore_workspace are required"}
	}

	allMsgs, err := m.readFullDisplayMessages(agentType, sessionID, cs, st, false)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	targetMsg, userTurnIdx := findUserTurnOrdinal(allMsgs, req.TargetSeq)
	if targetMsg == nil || targetMsg.Role != "user" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "target_seq must reference a user message"}
	}

	resp := &protocol.RewindSessionResponse{
		OK:        true,
		SessionID: sessionID,
	}

	// Step A: Optional workspace restore first (capturing preRestoreSHA so we can atomically roll back if Step B fails).
	var preRestoreSHA string
	if req.RestoreWorkspace {
		cpMgr := m.checkpointMgr()
		if cpMgr == nil || !cpMgr.Enabled() || m.state == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "workspace checkpoints are not enabled"}
		}
		cp, err := m.findPreTurnCheckpointForMessage(agentType, sessionID, targetMsg, req.TargetSeq)
		if err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
		}
		if cp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "no workspace checkpoint recorded for target message"}
		}
		preRestoreID := "cp-" + uuid.NewString()
		restoredPreSHA, _, err := cpMgr.Restore(ctx, cs.rec.ProjectPath, cp.TreeSHA, preRestoreID)
		if err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
		}
		preRestoreSHA = restoredPreSHA
		if saveErr := m.state.SaveCheckpoint(store.SessionCheckpoint{
			ID:          preRestoreID,
			AgentType:   agentType,
			SessionID:   sessionID,
			ProjectPath: cs.rec.ProjectPath,
			TreeSHA:     preRestoreSHA,
			Kind:        "pre_restore",
			CreatedAt:   m.now().Unix(),
		}); saveErr == nil {
			resp.PreRestoreCheckpointID = preRestoreID
		}
		resp.WorkspaceRestored = true
	}

	rollbackWorkspaceOnErr := func() {
		if !resp.WorkspaceRestored || preRestoreSHA == "" {
			return
		}
		if cpMgr := m.checkpointMgr(); cpMgr != nil {
			rollbackRef := "cp-rb-" + uuid.NewString()
			_, _, _ = cpMgr.Restore(ctx, cs.rec.ProjectPath, preRestoreSHA, rollbackRef)
			cpMgr.DeleteRefs(ctx, cs.rec.ProjectPath, []string{rollbackRef})
		}
	}

	// Step B: Optional conversation rewind.
	if req.RewindConversation {
		rt := m.runtimeMgr()
		if rt != nil && rt.SupportsNativeRevert(agentType) {
			if rpcErr := rt.RevertSession(ctx, agentType, sessionID, cs.rec.ProjectPath, targetMsg.TurnID, userTurnIdx); rpcErr != nil {
				rollbackWorkspaceOnErr()
				return nil, rpcErr
			}
			// Prune pre_turn checkpoints at/after targetSeq (keeping pre_restore intact for undo).
			if m.state != nil {
				if pruned, err := m.state.PruneCheckpointsFromSeq(agentType, sessionID, req.TargetSeq); err == nil && len(pruned) > 0 {
					if cpMgr := m.checkpointMgr(); cpMgr != nil {
						cpMgr.DeleteRefs(ctx, cs.rec.ProjectPath, pruned)
					}
				}
				var lastContentSeq, lastUserSeq int64
				var lastAssistantMD string
				for _, msg := range allMsgs {
					if msg.Seq >= req.TargetSeq {
						break
					}
					if msg.Role == "user" {
						lastUserSeq = msg.Seq
					} else if msg.Role == "assistant" {
						lastContentSeq = msg.Seq
						lastAssistantMD = msg.Markdown
					}
				}
				_ = m.state.ResetCursorsAfterRewind(agentType, sessionID, lastContentSeq, lastAssistantMD, lastUserSeq)
			}
			m.ClearPendingUserMessages(agentType, sessionID)
			m.scanAll(ctx, false)
			resp.ConversationRewound = true
			resp.PendingRebind = false
			resp.RestoredPromptText = targetMsg.Markdown
		} else {
			if m.state == nil {
				rollbackWorkspaceOnErr()
				return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "state store not configured"}
			}
			if err := m.state.SetPendingRewind(agentType, sessionID, req.TargetSeq, targetMsg.Markdown); err != nil {
				rollbackWorkspaceOnErr()
				return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
			}
			m.ClearPendingUserMessages(agentType, sessionID)
			resp.ConversationRewound = true
			resp.PendingRebind = true
			resp.RestoredPromptText = targetMsg.Markdown
		}
	}

	m.clearPromptQueue(ctx, agentType, sessionID)
	m.recordAudit("rewind_session", "ok", fmt.Sprintf("agent=%s session=%s target_seq=%d conv=%v ws=%v pending_rebind=%v",
		agentType, sessionID, req.TargetSeq, resp.ConversationRewound, resp.WorkspaceRestored, resp.PendingRebind))
	m.NotifySessionStateChanged(ctx, agentType, sessionID)

	m.mu.RLock()
	latestCS, exists := m.sessions[m.runs.Key(agentType, sessionID)]
	m.mu.RUnlock()
	if exists {
		cs = latestCS
	}
	summary := m.buildSummary(cs, nil)
	resp.Summary = &summary
	return resp, nil
}

func mergeInheritedConfigPatch(st *store.SessionState, override runtime.ConfigPatch) runtime.ConfigPatch {
	out := override
	if st == nil {
		return out
	}
	if out.PermissionMode == nil && st.PermissionMode != "" {
		v := st.PermissionMode
		out.PermissionMode = &v
	}
	if out.Model == nil && st.Model != "" {
		v := st.Model
		out.Model = &v
	}
	if out.Effort == nil && st.Effort != "" {
		v := st.Effort
		out.Effort = &v
	}
	if out.AgentMode == nil && st.AgentMode != "" {
		v := st.AgentMode
		out.AgentMode = &v
	}
	return out
}

// executeACPRebindSend transparently spawns a replacement ACP session S2 carrying the truncated
// 1..K-1 history prefix, hides S1, migrates metadata/checkpoints, dispatches the prompt, and emits session.rebound.
func (m *Manager) executeACPRebindSend(
	ctx context.Context,
	agentType, oldSessionID string,
	cs cachedSession,
	st *store.SessionState,
	text string,
	attachments []protocol.PromptAttachment,
	patch runtime.ConfigPatch,
) (*protocol.SendPromptResponse, *protocol.RPCError) {
	rt := m.runtimeMgr()
	if rt == nil || !rt.HasNativeDriver(agentType) {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "ACP rebind requires native interactive runtime"}
	}

	prefixMsgs, err := m.readFullDisplayMessages(agentType, oldSessionID, cs, st, true)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	effectivePatch := mergeInheritedConfigPatch(st, patch)

	// Open fresh replacement ACP session S2 before hiding S1 so failures leave S1 untouched.
	newSessionID, cfgState, rpcErr := rt.OpenNewEmptySession(ctx, agentType, cs.rec.ProjectPath, effectivePatch)
	if rpcErr != nil {
		return nil, rpcErr
	}

	input, rpcErr := m.resolvePromptInput(cs.rec.ProjectPath, text, attachments)
	if rpcErr != nil {
		rt.CloseSession(ctx, agentType, newSessionID)
		return nil, rpcErr
	}
	pendingMarkdown := formatPendingUserMarkdown(text, len(input.Images), input.Files)

	envelope := buildRebindContextEnvelope(prefixMsgs)
	if envelope != "" {
		if strings.TrimSpace(input.Text) != "" {
			input.Text = envelope + "\n\n" + input.Text
		} else {
			input.Text = envelope
		}
	}

	title := strings.TrimSpace(cs.rec.Title)
	if st != nil && strings.TrimSpace(st.SeededTitle) != "" {
		title = strings.TrimSpace(st.SeededTitle)
	}
	if title == "" {
		title = adapters.TruncatePreview(strings.TrimSpace(text), 60)
		if title == "" {
			title = "New Session"
		}
	}

	newState := store.SessionState{
		AgentType:         agentType,
		SessionID:         newSessionID,
		EverRemote:        true,
		CreatedRemotely:   true,
		LastOrigin:        "remote",
		HistoryPrefixJSON: marshalHistoryPrefix(prefixMsgs),
		SeededProjectPath: cs.rec.ProjectPath,
		SeededTitle:       title,
		ParserVersion:     clidesc.ParserVersion(agentType),
	}
	if st != nil {
		newState.Pinned = st.Pinned
		newState.Watched = st.Watched
		newState.PermissionMode = st.PermissionMode
		newState.Model = st.Model
		newState.Effort = st.Effort
		newState.AgentMode = st.AgentMode
		if st.ParserVersion > newState.ParserVersion {
			newState.ParserVersion = st.ParserVersion
		}
	}
	if cfgState != nil {
		if cfgState.PermissionMode != "" {
			newState.PermissionMode = cfgState.PermissionMode
		}
		if cfgState.CurrentModel != "" {
			newState.Model = cfgState.CurrentModel
		}
		if cfgState.CurrentEffort != "" {
			newState.Effort = cfgState.CurrentEffort
		}
		if cfgState.CurrentAgentMode != "" {
			newState.AgentMode = cfgState.CurrentAgentMode
		}
	}

	if m.state != nil {
		if err := m.state.SaveReboundSession(newState); err != nil {
			rt.CloseSession(ctx, agentType, newSessionID)
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
		}
		// Copy checkpoints strictly before the rewind boundary onto S2 and pin matching Shadow Git refs.
		if st != nil && st.PendingRewindBeforeSeq > 1 {
			if copied, err := m.state.CopyCheckpoints(agentType, oldSessionID, newSessionID, "cp-rb-"+uuid.NewString()[:8], st.PendingRewindBeforeSeq-1); err == nil {
				m.pinCopiedCheckpointRefs(ctx, cs.rec.ProjectPath, copied)
			}
		}
	}

	// Capture pre-turn workspace checkpoint for S2's new user turn.
	baseLastSeq := int64(len(prefixMsgs))
	nextUserSeq := baseLastSeq + 1
	_ = m.capturePreTurnCheckpoint(ctx, agentType, newSessionID, cs.rec.ProjectPath, nextUserSeq)

	newKey := m.runs.Key(agentType, newSessionID)
	pendingID := m.enqueuePendingUserMessage(newKey, pendingMarkdown, countUserMessages(prefixMsgs), baseLastSeq, false)

	if rpcErr := rt.SendPrompt(ctx, agentType, newSessionID, cs.rec.ProjectPath, input, effectivePatch); rpcErr != nil {
		m.removePendingUserMessage(newKey, pendingID)
		if m.state != nil {
			if deletedIDs, _ := m.state.DeleteSessionCheckpoints(agentType, newSessionID); len(deletedIDs) > 0 {
				if cpMgr := m.checkpointMgr(); cpMgr != nil {
					cpMgr.DeleteRefs(ctx, cs.rec.ProjectPath, deletedIDs)
				}
			}
			_ = m.state.DeleteSessionState(agentType, newSessionID)
		}
		rt.CloseSession(ctx, agentType, newSessionID)
		return nil, rpcErr
	}

	// Prompt accepted on S2: supersede & hide S1, reclaim S1's old shadow refs, and close S1's live handle.
	if m.state != nil {
		_ = m.state.MarkSuperseded(agentType, oldSessionID, newSessionID)
		if oldCPIDs, err := m.state.DeleteSessionCheckpoints(agentType, oldSessionID); err == nil && len(oldCPIDs) > 0 {
			if cpMgr := m.checkpointMgr(); cpMgr != nil {
				cpMgr.DeleteRefs(ctx, cs.rec.ProjectPath, oldCPIDs)
			}
		}
	}
	m.ClearPendingUserMessages(agentType, oldSessionID)
	m.clearPromptQueue(ctx, agentType, oldSessionID)
	rt.CloseSession(ctx, agentType, oldSessionID)

	newCS := m.syntheticCachedSession(newState)
	newCS.rec.Status = "running"
	newCS.rec.UpdatedAt = m.now().Unix()
	m.mu.Lock()
	m.sessions[newKey] = newCS
	m.mu.Unlock()

	summary := m.buildSummary(newCS, &newState)
	m.recordAudit("rewind_rebind_send", "ok", fmt.Sprintf("agent=%s old=%s new=%s prefix_msgs=%d", agentType, oldSessionID, newSessionID, len(prefixMsgs)))

	if m.emit != nil {
		m.emit(ctx, "session.rebound", protocol.SessionReboundEvent{
			MachineID:    m.cfg.MachineID,
			AgentType:    agentType,
			OldSessionID: oldSessionID,
			NewSessionID: newSessionID,
			Summary:      summary,
		})
	}
	return &protocol.SendPromptResponse{
		OK:               true,
		ReboundSessionID: newSessionID,
		Summary:          &summary,
	}, nil
}

// ForkSession branches a new independent session from either the current end (native thread/fork or ACP session/fork)
// or an earlier historical message (Codex native lastTurnId, or ACP context-seeded new session keeping original intact).
func (m *Manager) ForkSession(ctx context.Context, req protocol.ForkSessionPayload) (*protocol.ForkSessionResponse, *protocol.RPCError) {
	agentType := strings.TrimSpace(req.Agent)
	sessionID := strings.TrimSpace(req.SessionID)
	key := m.runs.Key(agentType, sessionID)
	if !m.tryAcquireSessionOp(key) {
		return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "another session mutation is already in progress"}
	}
	defer m.releaseSessionOp(key)

	cs, st, rpcErr := m.lookupSessionForAction(agentType, sessionID)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if busyErr := m.checkSessionIdle(agentType, sessionID, cs); busyErr != nil {
		return nil, busyErr
	}
	if m.isPromptQueueDraining(key) {
		return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session is dispatching a queued prompt"}
	}
	rt := m.runtimeMgr()
	if rt == nil || !rt.HasNativeDriver(agentType) {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "fork requires native interactive runtime"}
	}

	allMsgs, err := m.readFullDisplayMessages(agentType, sessionID, cs, st, true)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	var latestSeq int64
	if len(allMsgs) > 0 {
		latestSeq = allMsgs[len(allMsgs)-1].Seq
	}
	atSeq := req.AtSeq
	midHistory := atSeq > 0 && latestSeq > 0 && atSeq < latestSeq

	var targetTurnID string
	userTurnIdx := -1
	if midHistory {
		targetMsg, ordinal := findUserTurnOrdinal(allMsgs, atSeq)
		if targetMsg == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "at_seq not found in session"}
		}
		targetTurnID = targetMsg.TurnID
		userTurnIdx = ordinal
	}

	baseTitle := strings.TrimSpace(cs.rec.Title)
	if st != nil && strings.TrimSpace(st.SeededTitle) != "" {
		baseTitle = strings.TrimSpace(st.SeededTitle)
	}
	if baseTitle == "" {
		baseTitle = sessionID
	}
	forkTitle := baseTitle
	if !strings.HasPrefix(forkTitle, "Fork: ") {
		forkTitle = "Fork: " + forkTitle
	}

	// Attempt native driver fork first (Codex tail/mid-history, ACP tail).
	// For external isolated sessions (e.g. Orca agy-sessions), use the context-seeded fork path
	// so explicit forks land cleanly in ACtrls's default CLI data dir without stranding an isolated subprocess.
	var newID string
	var native bool
	if cs.rec.AppDataDir == "" {
		newID, native, rpcErr = rt.ForkSession(ctx, agentType, sessionID, cs.rec.ProjectPath, targetTurnID, userTurnIdx, midHistory)
		if rpcErr != nil {
			return nil, rpcErr
		}
	}

	if native && newID != "" {
		newState := store.SessionState{
			AgentType:         agentType,
			SessionID:         newID,
			EverRemote:        true,
			CreatedRemotely:   true,
			LastOrigin:        "remote",
			SeededProjectPath: cs.rec.ProjectPath,
			SeededTitle:       forkTitle,
			ParserVersion:     clidesc.ParserVersion(agentType),
		}
		if st != nil {
			newState.PermissionMode = st.PermissionMode
			newState.Model = st.Model
			newState.Effort = st.Effort
			newState.AgentMode = st.AgentMode
			if st.HistoryPrefixJSON != "" {
				newState.HistoryPrefixJSON = st.HistoryPrefixJSON
			}
			if st.ParserVersion > newState.ParserVersion {
				newState.ParserVersion = st.ParserVersion
			}
		}
		if m.state != nil {
			_ = m.state.SaveReboundSession(newState)
			maxCPSeq := int64(0)
			if midHistory {
				maxCPSeq = atSeq
			}
			if copied, err := m.state.CopyCheckpoints(agentType, sessionID, newID, "cp-fk-"+uuid.NewString()[:8], maxCPSeq); err == nil {
				m.pinCopiedCheckpointRefs(ctx, cs.rec.ProjectPath, copied)
			}
		}

		// Rescan to pick up native forked transcript file if immediately written.
		m.scanAll(ctx, false)
		newKey := m.runs.Key(agentType, newID)
		m.mu.RLock()
		forkCS, exists := m.sessions[newKey]
		m.mu.RUnlock()
		if !exists {
			forkCS = m.syntheticCachedSession(newState)
			forkCS.rec.UpdatedAt = m.now().Unix()
			m.mu.Lock()
			m.sessions[newKey] = forkCS
			m.mu.Unlock()
		}
		summary := m.buildSummary(forkCS, &newState)
		m.emitSessionUpdated(ctx, forkCS, &newState)
		m.recordAudit("fork_session", "ok", fmt.Sprintf("agent=%s src=%s new=%s native=true at_seq=%d", agentType, sessionID, newID, atSeq))
		return &protocol.ForkSessionResponse{
			OK:      true,
			Native:  true,
			Summary: summary,
		}, nil
	}

	// Fallback for ACP mid-history fork: create a fresh session seeded with 1..at_seq (keeping S1 visible).
	effectivePatch := mergeInheritedConfigPatch(st, runtime.ConfigPatch{})
	newID, cfgState, rpcErr := rt.OpenNewEmptySession(ctx, agentType, cs.rec.ProjectPath, effectivePatch)
	if rpcErr != nil {
		return nil, rpcErr
	}

	cutoff := atSeq
	if cutoff <= 0 {
		cutoff = latestSeq
	}
	prefix := make([]protocol.ContentMessage, 0, len(allMsgs))
	for _, msg := range allMsgs {
		if cutoff == 0 || msg.Seq <= cutoff {
			prefix = append(prefix, msg)
		}
	}

	newState := store.SessionState{
		AgentType:          agentType,
		SessionID:          newID,
		EverRemote:         true,
		CreatedRemotely:    true,
		LastOrigin:         "remote",
		HistoryPrefixJSON:  marshalHistoryPrefix(prefix),
		PendingContextSeed: len(prefix) > 0,
		SeededProjectPath:  cs.rec.ProjectPath,
		SeededTitle:        forkTitle,
		ParserVersion:      clidesc.ParserVersion(agentType),
	}
	if st != nil {
		newState.PermissionMode = st.PermissionMode
		newState.Model = st.Model
		newState.Effort = st.Effort
		newState.AgentMode = st.AgentMode
		if st.ParserVersion > newState.ParserVersion {
			newState.ParserVersion = st.ParserVersion
		}
	}
	if cfgState != nil {
		if cfgState.PermissionMode != "" {
			newState.PermissionMode = cfgState.PermissionMode
		}
		if cfgState.CurrentModel != "" {
			newState.Model = cfgState.CurrentModel
		}
		if cfgState.CurrentEffort != "" {
			newState.Effort = cfgState.CurrentEffort
		}
		if cfgState.CurrentAgentMode != "" {
			newState.AgentMode = cfgState.CurrentAgentMode
		}
	}
	if m.state != nil {
		if err := m.state.SaveReboundSession(newState); err != nil {
			rt.CloseSession(ctx, agentType, newID)
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
		}
		if copied, err := m.state.CopyCheckpoints(agentType, sessionID, newID, "cp-fk-"+uuid.NewString()[:8], cutoff); err == nil {
			m.pinCopiedCheckpointRefs(ctx, cs.rec.ProjectPath, copied)
		}
	}

	forkCS := m.syntheticCachedSession(newState)
	forkCS.rec.UpdatedAt = m.now().Unix()
	m.mu.Lock()
	m.sessions[m.runs.Key(agentType, newID)] = forkCS
	m.mu.Unlock()

	summary := m.buildSummary(forkCS, &newState)
	m.emitSessionUpdated(ctx, forkCS, &newState)
	m.recordAudit("fork_session", "ok", fmt.Sprintf("agent=%s src=%s new=%s native=false at_seq=%d", agentType, sessionID, newID, atSeq))
	return &protocol.ForkSessionResponse{
		OK:      true,
		Native:  false,
		Summary: summary,
	}, nil
}
