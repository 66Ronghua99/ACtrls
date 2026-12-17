package client

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func (tc *TunnelClient) dispatchTaskHubRead(ctx context.Context, action string, rawPayload json.RawMessage) (any, *protocol.RPCError, bool) {
	switch action {
	case protocol.ActionListBots:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var p struct {
			ProjectRoot string `json:"project_root"`
		}
		_ = json.Unmarshal(rawPayload, &p)
		resp, err := th.ListBots(ctx, p.ProjectRoot)
		if err != nil {
			return nil, toRPCError(err), true
		}
		return resp, nil, true

	case protocol.ActionListTasks:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.ListTasksRequest
		if len(rawPayload) > 0 {
			if err := json.Unmarshal(rawPayload, &req); err != nil {
				return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid list_tasks payload"}, true
			}
		}
		resp, err := th.ListTasks(ctx, req)
		if err != nil {
			return nil, toRPCError(err), true
		}
		return resp, nil, true

	case protocol.ActionGetTaskDetail:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.GetTaskDetailRequest
		if err := json.Unmarshal(rawPayload, &req); err != nil || strings.TrimSpace(req.TaskID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_id is required"}, true
		}
		resp, err := th.GetTaskDetail(ctx, strings.TrimSpace(req.TaskID))
		if err != nil {
			return nil, toRPCError(err), true
		}
		return resp, nil, true

	case protocol.ActionListWorktrees:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.ListWorktreesRequest
		_ = json.Unmarshal(rawPayload, &req)
		resp, err := th.ListWorktrees(ctx, req.ProjectRoot)
		if err != nil {
			return nil, toRPCError(err), true
		}
		return resp, nil, true

	case protocol.ActionGetBotMemory:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.GetBotMemoryRequest
		if err := json.Unmarshal(rawPayload, &req); err != nil || strings.TrimSpace(req.BotID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "bot_id is required"}, true
		}
		resp, err := th.GetBotMemory(ctx, req.ScopeRoot, strings.TrimSpace(req.BotID))
		if err != nil {
			return nil, toRPCError(err), true
		}
		return resp, nil, true

	case protocol.ActionGetTaskMetrics:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.GetTaskMetricsRequest
		_ = json.Unmarshal(rawPayload, &req)
		resp, err := th.GetTaskMetrics(ctx, req)
		if err != nil {
			return nil, toRPCError(err), true
		}
		return resp, nil, true

	case protocol.ActionListTaskGroups:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.ListTaskGroupsRequest
		if len(bytes.TrimSpace(rawPayload)) > 0 {
			if err := json.Unmarshal(rawPayload, &req); err != nil {
				return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid list_task_groups payload"}, true
			}
		}
		resp, err := th.ListTaskGroups(ctx, req)
		if err != nil {
			return nil, toRPCError(err), true
		}
		return resp, nil, true

	case protocol.ActionGetTaskGroupDetail:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.GetTaskGroupDetailRequest
		if err := json.Unmarshal(rawPayload, &req); err != nil || strings.TrimSpace(req.TaskGroupID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_group_id is required"}, true
		}
		resp, err := th.GetTaskGroupDetail(ctx, strings.TrimSpace(req.TaskGroupID))
		if err != nil {
			return nil, toRPCError(err), true
		}
		return resp, nil, true

	case protocol.ActionGetBotSchema:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		return th.GetBotSchema(), nil, true

	default:
		return nil, nil, false
	}
}

func (tc *TunnelClient) dispatchTaskHubWrite(ctx context.Context, env protocol.SignedWriteEnvelope) (any, *protocol.RPCError, bool) {
	switch env.Action {
	case protocol.ActionCreateTask:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.CreateTaskRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid create_task payload"}, true
		}
		t, err := th.CreateTask(ctx, req, "owner")
		if err != nil {
			return nil, toRPCError(err), true
		}
		return t, nil, true

	case protocol.ActionCancelTask:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.CancelTaskRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.TaskID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_id is required"}, true
		}
		t, err := th.CancelTask(ctx, strings.TrimSpace(req.TaskID), req.Reason)
		if err != nil {
			return nil, toRPCError(err), true
		}
		return t, nil, true

	case protocol.ActionRetryTask:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.RetryTaskRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.TaskID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_id is required"}, true
		}
		t, err := th.RetryTask(ctx, strings.TrimSpace(req.TaskID))
		if err != nil {
			return nil, toRPCError(err), true
		}
		return t, nil, true

	case protocol.ActionResumeTask:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.ResumeTaskRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.TaskID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_id is required"}, true
		}
		t, err := th.ResumeTask(ctx, strings.TrimSpace(req.TaskID), req.Note)
		if err != nil {
			return nil, toRPCError(err), true
		}
		return t, nil, true

	case protocol.ActionResolveTaskAsk:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.ResolveTaskAskRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.AskID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "ask_id is required"}, true
		}
		t, err := th.ResolveAsk(ctx, req, "owner")
		if err != nil {
			return nil, toRPCError(err), true
		}
		return t, nil, true

	case protocol.ActionTrustBot:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.TrustBotRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.BotID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "bot_id is required"}, true
		}
		summary, err := th.TrustBot(ctx, req, "owner")
		if err != nil {
			return nil, toRPCError(err), true
		}
		return summary, nil, true

	case protocol.ActionSetBotEnabled:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.SetBotEnabledRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.BotID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "bot_id is required"}, true
		}
		if err := th.SetBotEnabled(ctx, req); err != nil {
			return nil, toRPCError(err), true
		}
		return map[string]any{"ok": true}, nil, true

	case protocol.ActionInitBotPack:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.InitBotPackRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.Pack) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "pack is required"}, true
		}
		resp, err := th.InitPack(ctx, req, "owner")
		if err != nil {
			return nil, toRPCError(err), true
		}
		return resp, nil, true

	case protocol.ActionCleanupWorktree:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.CleanupWorktreeRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.WorktreePath) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "worktree_path is required"}, true
		}
		if err := th.CleanupWorktree(ctx, req); err != nil {
			return nil, toRPCError(err), true
		}
		return map[string]any{"ok": true}, nil, true

	case protocol.ActionSaveBotMemory:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.SaveBotMemoryRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.BotID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "bot_id is required"}, true
		}
		resp, err := th.SaveBotMemory(ctx, req)
		if err != nil {
			return nil, toRPCError(err), true
		}
		return resp, nil, true

	case protocol.ActionArchiveTasks:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.ArchiveTasksRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid archive_tasks payload"}, true
		}
		resp, err := th.ArchiveTasks(ctx, req)
		if err != nil {
			return nil, toRPCError(err), true
		}
		return resp, nil, true

	case protocol.ActionCreateTaskGroup:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.CreateTaskGroupRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid create_task_group payload"}, true
		}
		resp, err := th.CreateTaskGroup(ctx, req, "owner")
		if err != nil {
			return nil, toRPCError(err), true
		}
		return resp, nil, true

	case protocol.ActionApproveTaskGroup:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.ApproveTaskGroupRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.TaskGroupID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_group_id is required"}, true
		}
		resp, err := th.ApproveTaskGroup(ctx, req, "owner")
		if err != nil {
			return nil, toRPCError(err), true
		}
		return resp, nil, true

	case protocol.ActionUpdateTaskGroup:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.UpdateTaskGroupRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.TaskGroupID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_group_id is required"}, true
		}
		resp, err := th.UpdateTaskGroup(ctx, req)
		if err != nil {
			return nil, toRPCError(err), true
		}
		return resp, nil, true

	case protocol.ActionCancelTaskGroup:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.CancelTaskGroupRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.TaskGroupID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_group_id is required"}, true
		}
		resp, err := th.CancelTaskGroup(ctx, req)
		if err != nil {
			return nil, toRPCError(err), true
		}
		return resp, nil, true

	case protocol.ActionArchiveTaskGroup:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}, true
		}
		var req protocol.ArchiveTaskGroupRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.TaskGroupID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_group_id is required"}, true
		}
		resp, err := th.ArchiveTaskGroup(ctx, req)
		if err != nil {
			return nil, toRPCError(err), true
		}
		return resp, nil, true

	default:
		return nil, nil, false
	}
}
