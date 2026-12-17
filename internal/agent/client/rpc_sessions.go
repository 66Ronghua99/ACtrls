package client

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/agent/tmux"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func (tc *TunnelClient) dispatchSessionRead(ctx context.Context, action string, rawPayload json.RawMessage) (any, *protocol.RPCError, bool) {
	switch action {
	case protocol.ActionListSessions:
		mode := config.ModeControl
		if tc.guard != nil {
			mode = tc.guard.Mode()
		}
		tmuxAvailable := tc.tmux != nil && tc.tmux.Available()
		var list []protocol.SessionSummary
		if sp := tc.sessionProvider(); sp != nil {
			var err error
			list, err = sp.ListSessions(ctx)
			if err != nil {
				return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}, true
			}
		}
		if list == nil {
			list = []protocol.SessionSummary{}
		}
		resp := map[string]any{
			"mode":           mode,
			"sessions":       list,
			"tmux_available": tmuxAvailable,
		}
		if th := tc.taskHub(); th != nil {
			if tasksNeedsYou, err := th.CountNeedsYou(ctx); err == nil {
				resp["tasks_needs_you"] = tasksNeedsYou
			}
		}
		return resp, nil, true

	case protocol.ActionGetCLICatalog:
		if tc.guard == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "control guard not configured"}, true
		}
		var p struct {
			Agent       string `json:"agent"`
			ProjectPath string `json:"project_path"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid get_cli_catalog"}, true
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.ProjectPath = strings.TrimSpace(p.ProjectPath)
		if p.Agent == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent is required"}, true
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, p.ProjectPath); rpcErr != nil {
			return nil, rpcErr, true
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}, true
		}
		res, rpcErr := sp.GetCLICatalog(ctx, p.Agent, p.ProjectPath)
		return res, rpcErr, true

	case protocol.ActionGetSessionLiveState:
		if tc.guard == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "control guard not configured"}, true
		}
		var p struct {
			Agent     string `json:"agent"`
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid get_session_live_state"}, true
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		if p.Agent == "" || p.SessionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent and session_id are required"}, true
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, ""); rpcErr != nil {
			return nil, rpcErr, true
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}, true
		}
		res, rpcErr := sp.GetSessionLiveState(ctx, p.Agent, p.SessionID)
		return res, rpcErr, true

	case protocol.ActionReadMessages:
		var p struct {
			Agent     string `json:"agent"`
			SessionID string `json:"session_id"`
			BeforeSeq int64  `json:"before_seq"`
			Limit     int    `json:"limit"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid read_messages request"}, true
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		if p.Agent == "" || p.SessionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent and session_id are required"}, true
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}, true
		}
		msgs, err := sp.ReadMessages(ctx, p.Agent, p.SessionID, p.BeforeSeq, p.Limit)
		if err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}, true
		}
		if msgs == nil {
			msgs = []protocol.ContentMessage{}
		}
		return map[string]any{"messages": msgs}, nil, true

	case protocol.ActionMarkRead:
		var p struct {
			Agent     string `json:"agent"`
			SessionID string `json:"session_id"`
			Seq       int64  `json:"seq"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid mark_read"}, true
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		if p.Agent == "" || p.SessionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent and session_id are required"}, true
		}
		if tc.state == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "state store not configured"}, true
		}
		if err := tc.state.MarkRead(p.Agent, p.SessionID, p.Seq); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}, true
		}
		if notifier, ok := tc.sessionProvider().(stateChangeNotifier); ok {
			notifier.NotifySessionStateChanged(ctx, p.Agent, p.SessionID)
		}
		return map[string]any{"ok": true}, nil, true

	case protocol.ActionSetWatch:
		var p struct {
			Agent     string `json:"agent"`
			SessionID string `json:"session_id"`
			Watched   bool   `json:"watched"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid set_watch"}, true
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		if p.Agent == "" || p.SessionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent and session_id are required"}, true
		}
		if tc.state == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "state store not configured"}, true
		}
		if err := tc.state.SetWatched(p.Agent, p.SessionID, p.Watched); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}, true
		}
		if notifier, ok := tc.sessionProvider().(stateChangeNotifier); ok {
			notifier.NotifySessionStateChanged(ctx, p.Agent, p.SessionID)
		}
		return map[string]any{"ok": true}, nil, true

	case protocol.ActionSetPin:
		var p struct {
			Agent     string `json:"agent"`
			SessionID string `json:"session_id"`
			Pinned    bool   `json:"pinned"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid set_pin"}, true
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		if p.Agent == "" || p.SessionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent and session_id are required"}, true
		}
		if tc.state == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "state store not configured"}, true
		}
		if err := tc.state.SetPinned(p.Agent, p.SessionID, p.Pinned); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}, true
		}
		emitted := false
		if notifier, ok := tc.sessionProvider().(stateChangeNotifier); ok {
			emitted = notifier.NotifySessionStateChanged(ctx, p.Agent, p.SessionID)
		}
		if !emitted {
			_ = tc.EmitEvent(ctx, "session.updated", map[string]any{
				"agent_type": p.Agent,
				"session_id": p.SessionID,
				"pinned":     p.Pinned,
			})
		}
		return map[string]any{"ok": true}, nil, true

	case protocol.ActionDismissError:
		var p struct {
			Agent     string `json:"agent"`
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid dismiss_error"}, true
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		if p.Agent == "" || p.SessionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent and session_id are required"}, true
		}
		if tc.state == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "state store not configured"}, true
		}
		sp := tc.sessionProvider()
		if dismisser, ok := sp.(errorDismisser); ok {
			if err := dismisser.DismissSessionError(ctx, p.Agent, p.SessionID); err != nil {
				return nil, toRPCError(err), true
			}
			return map[string]any{"ok": true}, nil, true
		}
		if err := tc.state.DismissError(p.Agent, p.SessionID, time.Now().Unix()); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}, true
		}
		if notifier, ok := sp.(stateChangeNotifier); ok {
			notifier.NotifySessionStateChanged(ctx, p.Agent, p.SessionID)
		}
		return map[string]any{"ok": true}, nil, true

	case protocol.ActionFileTree:
		var p struct {
			ProjectPath    string `json:"project_path"`
			RelDir         string `json:"rel_dir"`
			IncludeIgnored bool   `json:"include_ignored"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid file_tree"}, true
		}
		p.ProjectPath = strings.TrimSpace(p.ProjectPath)
		if p.ProjectPath == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "project_path is required"}, true
		}
		if tc.files == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "files service not configured"}, true
		}
		entries, rpcErr := tc.files.ListTree(p.ProjectPath, p.RelDir, p.IncludeIgnored)
		if rpcErr != nil {
			return nil, rpcErr, true
		}
		if entries == nil {
			entries = []protocol.FileTreeEntry{}
		}
		return map[string]any{"entries": entries}, nil, true

	case protocol.ActionFileRead:
		var p struct {
			ProjectPath string `json:"project_path"`
			Path        string `json:"path"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid file_read"}, true
		}
		p.ProjectPath = strings.TrimSpace(p.ProjectPath)
		if p.ProjectPath == "" || strings.TrimSpace(p.Path) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "project_path and path are required"}, true
		}
		if tc.files == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "files service not configured"}, true
		}
		res, rpcErr := tc.files.ReadFile(p.ProjectPath, p.Path)
		return res, rpcErr, true

	case protocol.ActionFileSearch:
		var p struct {
			ProjectPath string `json:"project_path"`
			Query       string `json:"query"`
			Limit       int    `json:"limit"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid file_search"}, true
		}
		p.ProjectPath = strings.TrimSpace(p.ProjectPath)
		if p.ProjectPath == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "project_path is required"}, true
		}
		if tc.files == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "files service not configured"}, true
		}
		res, rpcErr := tc.files.SearchFiles(p.ProjectPath, p.Query, p.Limit)
		return res, rpcErr, true

	case protocol.ActionListDirs:
		var p struct {
			Path       string `json:"path"`
			ShowHidden bool   `json:"show_hidden"`
		}
		if len(bytes.TrimSpace(rawPayload)) > 0 {
			if err := json.Unmarshal(rawPayload, &p); err != nil {
				return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid list_dirs"}, true
			}
		}
		if tc.files == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "files service not configured"}, true
		}
		res, rpcErr := tc.files.ListDirs(p.Path, p.ShowHidden)
		return res, rpcErr, true

	case protocol.ActionGitDiff:
		var p struct {
			ProjectPath string `json:"project_path"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid git_diff"}, true
		}
		p.ProjectPath = strings.TrimSpace(p.ProjectPath)
		if p.ProjectPath == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "project_path is required"}, true
		}
		if tc.files == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "files service not configured"}, true
		}
		res, rpcErr := tc.files.GitDiff(ctx, p.ProjectPath)
		return res, rpcErr, true

	case protocol.ActionCheckpointDiff:
		var p struct {
			Agent     string `json:"agent"`
			AgentType string `json:"agent_type"`
			SessionID string `json:"session_id"`
			TargetSeq int64  `json:"target_seq"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid checkpoint_diff"}, true
		}
		agent := strings.TrimSpace(p.AgentType)
		if agent == "" {
			agent = strings.TrimSpace(p.Agent)
		}
		p.SessionID = strings.TrimSpace(p.SessionID)
		if agent == "" || p.SessionID == "" || p.TargetSeq <= 0 {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent_type, session_id, and target_seq are required"}, true
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}, true
		}
		res, rpcErr := sp.CheckpointDiff(ctx, agent, p.SessionID, p.TargetSeq)
		return res, rpcErr, true

	case protocol.ActionTmuxTail:
		var p struct {
			PaneID string `json:"pane_id"`
			Lines  int    `json:"lines"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid tmux_tail"}, true
		}
		p.PaneID = strings.TrimSpace(p.PaneID)
		if err := tmux.ValidatePaneID(p.PaneID); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}, true
		}
		if rpcErr := tc.verifyTmuxPaneAllowed(ctx, p.PaneID); rpcErr != nil {
			return nil, rpcErr, true
		}
		txt, err := tc.tmux.CaptureTail(ctx, p.PaneID, p.Lines)
		if err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}, true
		}
		return map[string]any{"output": txt}, nil, true

	default:
		return nil, nil, false
	}
}

func (tc *TunnelClient) verifyTmuxPaneAllowed(ctx context.Context, paneID string) *protocol.RPCError {
	if tc.tmux == nil {
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: "tmux bridge not configured"}
	}
	if tc.guard == nil {
		return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "control guard not configured"}
	}
	panes, err := tc.tmux.ListPanes(ctx)
	if err != nil {
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	for _, pane := range panes {
		if pane.PaneID == paneID {
			if strings.TrimSpace(pane.CurrentPath) == "" || !tc.guard.IsPathAllowed(pane.CurrentPath) {
				return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "tmux pane working directory outside allowed_roots"}
			}
			return nil
		}
	}
	return &protocol.RPCError{Code: protocol.ErrNotFound, Message: "tmux pane not found"}
}

func (tc *TunnelClient) validateSessionConfigPatch(agent string, permissionMode, model, agentMode *string) *protocol.RPCError {
	if tc.guard == nil {
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: "control guard not configured"}
	}
	if permissionMode != nil && strings.EqualFold(strings.TrimSpace(*permissionMode), "full-access") && !tc.guard.AllowFullAccess(agent) {
		return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "full-access permission mode is disabled by local machine policy"}
	}
	if model != nil {
		if rpcErr := tc.guard.ValidateModel(agent, *model); rpcErr != nil {
			return rpcErr
		}
	}
	if agentMode != nil {
		if rpcErr := tc.guard.ValidateAgentMode(agent, *agentMode); rpcErr != nil {
			return rpcErr
		}
	}
	return nil
}

func (tc *TunnelClient) dispatchSessionWrite(ctx context.Context, env protocol.SignedWriteEnvelope) (any, *protocol.RPCError, bool) {
	switch env.Action {
	case protocol.ActionTmuxSendKeys:
		var p struct {
			PaneID string `json:"pane_id"`
			Key    string `json:"key"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid tmux_send_keys"}, true
		}
		p.PaneID = strings.TrimSpace(p.PaneID)
		p.Key = strings.TrimSpace(p.Key)
		if p.PaneID == "" || p.Key == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "pane_id and key are required"}, true
		}
		if err := tmux.ValidatePaneID(p.PaneID); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}, true
		}
		if rpcErr := tc.verifyTmuxPaneAllowed(ctx, p.PaneID); rpcErr != nil {
			return nil, rpcErr, true
		}
		if err := tc.tmux.SendQuickKey(ctx, p.PaneID, p.Key); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}, true
		}
		return map[string]any{"ok": true}, nil, true

	case protocol.ActionSetSessionConfig:
		var p struct {
			Agent          string  `json:"agent"`
			SessionID      string  `json:"session_id"`
			ProjectPath    string  `json:"project_path"`
			PermissionMode *string `json:"permission_mode,omitempty"`
			Model          *string `json:"model,omitempty"`
			Effort         *string `json:"effort,omitempty"`
			AgentMode      *string `json:"agent_mode,omitempty"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid set_session_config"}, true
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		p.ProjectPath = strings.TrimSpace(p.ProjectPath)
		if p.Agent == "" || p.SessionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent and session_id are required"}, true
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, p.ProjectPath); rpcErr != nil {
			return nil, rpcErr, true
		}
		if rpcErr := tc.validateSessionConfigPatch(p.Agent, p.PermissionMode, p.Model, p.AgentMode); rpcErr != nil {
			return nil, rpcErr, true
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}, true
		}
		res, rpcErr := sp.SetSessionConfig(ctx, p.Agent, p.SessionID, p.ProjectPath, runtime.ConfigPatch{
			PermissionMode: p.PermissionMode,
			Model:          p.Model,
			Effort:         p.Effort,
			AgentMode:      p.AgentMode,
		})
		return res, rpcErr, true

	case protocol.ActionRespondInteraction:
		var p struct {
			Agent         string              `json:"agent"`
			SessionID     string              `json:"session_id"`
			InteractionID string              `json:"interaction_id"`
			Decision      string              `json:"decision,omitempty"`
			Answers       map[string][]string `json:"answers,omitempty"`
			CustomTexts   map[string]string   `json:"custom_texts,omitempty"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid respond_interaction"}, true
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		p.InteractionID = strings.TrimSpace(p.InteractionID)
		if p.Agent == "" || p.SessionID == "" || p.InteractionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent, session_id, and interaction_id are required"}, true
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, ""); rpcErr != nil {
			return nil, rpcErr, true
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}, true
		}
		if rpcErr := sp.RespondInteraction(ctx, p.Agent, p.SessionID, runtime.InteractionResponse{
			InteractionID: p.InteractionID,
			Decision:      p.Decision,
			Answers:       p.Answers,
			CustomTexts:   p.CustomTexts,
		}); rpcErr != nil {
			return nil, rpcErr, true
		}
		return map[string]any{"ok": true}, nil, true

	case protocol.ActionTakeoverNative:
		var p struct {
			Agent       string `json:"agent"`
			SessionID   string `json:"session_id"`
			ProjectPath string `json:"project_path"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid takeover_native"}, true
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		p.ProjectPath = strings.TrimSpace(p.ProjectPath)
		if p.Agent == "" || p.SessionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent and session_id are required"}, true
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, p.ProjectPath); rpcErr != nil {
			return nil, rpcErr, true
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}, true
		}
		res, rpcErr := sp.TakeoverNative(ctx, p.Agent, p.SessionID, p.ProjectPath)
		return res, rpcErr, true

	case protocol.ActionRewindSession:
		var p protocol.RewindSessionPayload
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid rewind_session"}, true
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		p.RestoreCheckpointID = strings.TrimSpace(p.RestoreCheckpointID)
		if p.Agent == "" || p.SessionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent and session_id are required"}, true
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, ""); rpcErr != nil {
			return nil, rpcErr, true
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}, true
		}
		res, rpcErr := sp.RewindSession(ctx, p)
		return res, rpcErr, true

	case protocol.ActionForkSession:
		var p protocol.ForkSessionPayload
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid fork_session"}, true
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		if p.Agent == "" || p.SessionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent and session_id are required"}, true
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, ""); rpcErr != nil {
			return nil, rpcErr, true
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}, true
		}
		res, rpcErr := sp.ForkSession(ctx, p)
		return res, rpcErr, true

	case protocol.ActionSendPrompt:
		var p struct {
			Agent          string                      `json:"agent"`
			SessionID      string                      `json:"session_id"`
			ProjectPath    string                      `json:"project_path"`
			Text           string                      `json:"text"`
			Attachments    []protocol.PromptAttachment `json:"attachments,omitempty"`
			PermissionMode *string                     `json:"permission_mode,omitempty"`
			Model          *string                     `json:"model,omitempty"`
			Effort         *string                     `json:"effort,omitempty"`
			AgentMode      *string                     `json:"agent_mode,omitempty"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid send_prompt"}, true
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		p.ProjectPath = strings.TrimSpace(p.ProjectPath)
		if p.Agent == "" || p.SessionID == "" || (strings.TrimSpace(p.Text) == "" && len(p.Attachments) == 0) {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent, session_id, and text or attachments are required"}, true
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, p.ProjectPath); rpcErr != nil {
			return nil, rpcErr, true
		}
		if rpcErr := tc.validateSessionConfigPatch(p.Agent, p.PermissionMode, p.Model, p.AgentMode); rpcErr != nil {
			return nil, rpcErr, true
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}, true
		}
		resp, rpcErr := sp.SendPrompt(ctx, p.Agent, p.SessionID, p.Text, p.Attachments, runtime.ConfigPatch{
			PermissionMode: p.PermissionMode,
			Model:          p.Model,
			Effort:         p.Effort,
			AgentMode:      p.AgentMode,
		})
		if rpcErr != nil {
			return nil, rpcErr, true
		}
		targetID := p.SessionID
		if resp != nil && strings.TrimSpace(resp.ReboundSessionID) != "" {
			targetID = strings.TrimSpace(resp.ReboundSessionID)
		}
		if tc.state != nil {
			_ = tc.state.MarkRemoteOrigin(p.Agent, targetID, true)
		}
		if resp == nil {
			resp = &protocol.SendPromptResponse{OK: true}
		}
		return resp, nil, true

	case protocol.ActionCreateSession:
		var p struct {
			Agent          string                      `json:"agent"`
			ProjectPath    string                      `json:"project_path"`
			Text           string                      `json:"text"`
			Attachments    []protocol.PromptAttachment `json:"attachments,omitempty"`
			PermissionMode *string                     `json:"permission_mode,omitempty"`
			Model          *string                     `json:"model,omitempty"`
			Effort         *string                     `json:"effort,omitempty"`
			AgentMode      *string                     `json:"agent_mode,omitempty"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid create_session"}, true
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.ProjectPath = strings.TrimSpace(p.ProjectPath)
		if p.Agent == "" || p.ProjectPath == "" || (strings.TrimSpace(p.Text) == "" && len(p.Attachments) == 0) {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent, project_path, and text or attachments are required"}, true
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, p.ProjectPath); rpcErr != nil {
			return nil, rpcErr, true
		}
		if rpcErr := tc.validateSessionConfigPatch(p.Agent, p.PermissionMode, p.Model, p.AgentMode); rpcErr != nil {
			return nil, rpcErr, true
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}, true
		}
		sess, rpcErr := sp.CreateSession(ctx, p.Agent, p.ProjectPath, p.Text, p.Attachments, runtime.ConfigPatch{
			PermissionMode: p.PermissionMode,
			Model:          p.Model,
			Effort:         p.Effort,
			AgentMode:      p.AgentMode,
		})
		if rpcErr != nil {
			return nil, rpcErr, true
		}
		if tc.state != nil && sess != nil && sess.SessionID != "" {
			_ = tc.state.MarkRemoteOrigin(p.Agent, sess.SessionID, true)
		}
		return sess, nil, true

	case protocol.ActionAbortSession:
		var p struct {
			Agent     string `json:"agent"`
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid abort_session"}, true
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		if p.Agent == "" || p.SessionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent and session_id are required"}, true
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, ""); rpcErr != nil {
			return nil, rpcErr, true
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}, true
		}
		if rpcErr := sp.AbortSession(ctx, p.Agent, p.SessionID); rpcErr != nil {
			return nil, rpcErr, true
		}
		return map[string]any{"ok": true}, nil, true

	case protocol.ActionCancelQueuedPrompt:
		var p protocol.QueuedPromptActionRequest
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid cancel_queued_prompt"}, true
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		p.QueueID = strings.TrimSpace(p.QueueID)
		if p.Agent == "" || p.SessionID == "" || p.QueueID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent, session_id, and queue_id are required"}, true
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, ""); rpcErr != nil {
			return nil, rpcErr, true
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}, true
		}
		res, rpcErr := sp.CancelQueuedPrompt(ctx, p.Agent, p.SessionID, p.QueueID)
		return res, rpcErr, true

	case protocol.ActionInsertQueuedPrompt:
		var p protocol.QueuedPromptActionRequest
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid insert_queued_prompt"}, true
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		p.QueueID = strings.TrimSpace(p.QueueID)
		if p.Agent == "" || p.SessionID == "" || p.QueueID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent, session_id, and queue_id are required"}, true
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, ""); rpcErr != nil {
			return nil, rpcErr, true
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}, true
		}
		res, rpcErr := sp.InsertQueuedPrompt(ctx, p.Agent, p.SessionID, p.QueueID)
		return res, rpcErr, true

	default:
		return nil, nil, false
	}
}
