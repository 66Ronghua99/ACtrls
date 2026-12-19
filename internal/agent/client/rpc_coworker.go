package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/66Ronghua99/Hydra/internal/agent/coworker"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

// CoworkerService abstracts Coworker blueprint & Workroom RPC operations
// (implemented by *coworker.Manager).
type CoworkerService interface {
	// Read RPCs (4)
	ListCoworkers(ctx context.Context, req protocol.ListCoworkersRequest) (*protocol.ListCoworkersResponse, error)
	GetCoworker(ctx context.Context, req protocol.GetCoworkerRequest) (*protocol.GetCoworkerResponse, error)
	ListWorkrooms(ctx context.Context, req protocol.ListWorkroomsRequest) (*protocol.ListWorkroomsResponse, error)
	GetWorkroom(ctx context.Context, req protocol.GetWorkroomRequest) (*protocol.GetWorkroomResponse, error)

	// Signed Write RPCs (16)
	CreateCoworker(ctx context.Context, req protocol.CreateCoworkerRequest) (*protocol.CreateCoworkerResponse, error)
	UpdateCoworker(ctx context.Context, req protocol.UpdateCoworkerRequest) (*protocol.UpdateCoworkerResponse, error)
	DeleteCoworker(ctx context.Context, req protocol.DeleteCoworkerRequest) (*protocol.DeleteCoworkerResponse, error)
	TrustCoworker(ctx context.Context, req protocol.TrustCoworkerRequest) (*protocol.TrustCoworkerResponse, error)
	AIDraftCoworkerRPC(ctx context.Context, req protocol.AIDraftCoworkerRequest) (*protocol.AIDraftCoworkerResponse, error)
	CancelCoworkerDraftRPC(ctx context.Context, req protocol.CancelCoworkerDraftRequest) (*protocol.CancelCoworkerDraftResponse, error)
	DismissCoworkerDraftRPC(ctx context.Context, req protocol.DismissCoworkerDraftRequest) (*protocol.DismissCoworkerDraftResponse, error)
	CreateWorkroom(ctx context.Context, req protocol.CreateWorkroomRequest) (*protocol.CreateWorkroomResponse, error)
	UpdateWorkroom(ctx context.Context, req protocol.UpdateWorkroomRequest) (*protocol.UpdateWorkroomResponse, error)
	PostWorkroomMessage(ctx context.Context, req protocol.PostWorkroomMessageRequest) (*protocol.PostWorkroomMessageResponse, error)
	PauseWorkroom(ctx context.Context, req protocol.PauseWorkroomRequest) (*protocol.PauseWorkroomResponse, error)
	ResumeWorkroom(ctx context.Context, req protocol.ResumeWorkroomRequest) (*protocol.ResumeWorkroomResponse, error)
	AcknowledgeWorkroom(ctx context.Context, req protocol.AcknowledgeWorkroomRequest) (*protocol.AcknowledgeWorkroomResponse, error)
	ArchiveWorkroom(ctx context.Context, req protocol.ArchiveWorkroomRequest) (*protocol.ArchiveWorkroomResponse, error)
	UnarchiveWorkroom(ctx context.Context, req protocol.UnarchiveWorkroomRequest) (*protocol.UnarchiveWorkroomResponse, error)
	InviteWorkroomMember(ctx context.Context, req protocol.InviteWorkroomMemberRequest) (*protocol.InviteWorkroomMemberResponse, error)
	RemoveWorkroomMember(ctx context.Context, req protocol.RemoveWorkroomMemberRequest) (*protocol.RemoveWorkroomMemberResponse, error)
	SetWorkroomLead(ctx context.Context, req protocol.SetWorkroomLeadRequest) (*protocol.SetWorkroomLeadResponse, error)
	RefreshWorkroomMember(ctx context.Context, req protocol.RefreshWorkroomMemberRequest) (*protocol.RefreshWorkroomMemberResponse, error)
	AbortWorkroomMember(ctx context.Context, req protocol.AbortWorkroomMemberRequest) (*protocol.AbortWorkroomMemberResponse, error)
}

// Compile-time check that *coworker.Manager implements CoworkerService.
var _ CoworkerService = (*coworker.Manager)(nil)

var roomTokenRedactRe = regexp.MustCompile(`(?i)(room_token|x-hydra-room-token|HYDRA_ROOM_TOKEN)["']?\s*[:=]\s*["']?[^\s,;'"\}]+`)

// redactCoworkerSecrets scrubs any accidental room_token material from error messages
// before returning them over the Hub relay.
func redactCoworkerSecrets(msg string) string {
	if msg == "" {
		return ""
	}
	return roomTokenRedactRe.ReplaceAllString(msg, "$1=[REDACTED]")
}

func mapCoworkerError(err error) *protocol.RPCError {
	if err == nil {
		return nil
	}
	var rpcErr *protocol.RPCError
	if errors.As(err, &rpcErr) {
		return &protocol.RPCError{
			Code:    rpcErr.Code,
			Message: redactCoworkerSecrets(rpcErr.Message),
		}
	}
	safeMsg := redactCoworkerSecrets(err.Error())
	switch {
	case errors.Is(err, coworker.ErrNotFound):
		return &protocol.RPCError{Code: protocol.ErrNotFound, Message: safeMsg}
	case errors.Is(err, coworker.ErrInvalidInput):
		return &protocol.RPCError{Code: protocol.ErrBadRequest, Message: safeMsg}
	case errors.Is(err, coworker.ErrReadOnly):
		return &protocol.RPCError{Code: protocol.ErrMachineReadOnly, Message: safeMsg}
	case errors.Is(err, coworker.ErrUntrusted):
		return &protocol.RPCError{Code: protocol.ErrUnauthorized, Message: safeMsg}
	case errors.Is(err, coworker.ErrConflict):
		return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: safeMsg}
	default:
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: safeMsg}
	}
}

func (tc *TunnelClient) validateCoworkerScopeAndCLI(cli, scopeRoot string) *protocol.RPCError {
	if tc.guard == nil {
		return nil
	}
	cli = strings.TrimSpace(cli)
	scopeRoot = strings.TrimSpace(scopeRoot)
	if cli == "" && scopeRoot == "" {
		return nil
	}
	return tc.guard.ValidateCLIAndPath(cli, scopeRoot)
}

func (tc *TunnelClient) dispatchCoworkerRead(ctx context.Context, action string, rawPayload json.RawMessage) (any, *protocol.RPCError, bool) {
	switch action {
	case protocol.ActionListCoworkers:
		cw := tc.coworkerService()
		if cw == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.ListCoworkersRequest
		if len(rawPayload) > 0 && string(bytes.TrimSpace(rawPayload)) != "null" {
			if err := json.Unmarshal(rawPayload, &req); err != nil {
				return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid list_coworkers payload"}, true
			}
		}
		req.ScopeRoot = strings.TrimSpace(req.ScopeRoot)
		if req.ScopeRoot != "" {
			if rpcErr := tc.validateCoworkerScopeAndCLI("", req.ScopeRoot); rpcErr != nil {
				return nil, rpcErr, true
			}
		}
		resp, err := cw.ListCoworkers(ctx, req)
		if err != nil {
			return nil, mapCoworkerError(err), true
		}
		return resp, nil, true

	case protocol.ActionGetCoworker:
		cw := tc.coworkerService()
		if cw == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.GetCoworkerRequest
		if err := json.Unmarshal(rawPayload, &req); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid get_coworker payload"}, true
		}
		req.ID = strings.TrimSpace(req.ID)
		req.ScopeRoot = strings.TrimSpace(req.ScopeRoot)
		if req.ID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "id is required"}, true
		}
		if req.ScopeRoot != "" {
			if rpcErr := tc.validateCoworkerScopeAndCLI("", req.ScopeRoot); rpcErr != nil {
				return nil, rpcErr, true
			}
		}
		resp, err := cw.GetCoworker(ctx, req)
		if err != nil {
			return nil, mapCoworkerError(err), true
		}
		return resp, nil, true

	case protocol.ActionListWorkrooms:
		cw := tc.coworkerService()
		if cw == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.ListWorkroomsRequest
		if len(rawPayload) > 0 && string(bytes.TrimSpace(rawPayload)) != "null" {
			if err := json.Unmarshal(rawPayload, &req); err != nil {
				return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid list_workrooms payload"}, true
			}
		}
		resp, err := cw.ListWorkrooms(ctx, req)
		if err != nil {
			return nil, mapCoworkerError(err), true
		}
		return resp, nil, true

	case protocol.ActionGetWorkroom:
		cw := tc.coworkerService()
		if cw == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.GetWorkroomRequest
		if err := json.Unmarshal(rawPayload, &req); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid get_workroom payload"}, true
		}
		req.RoomID = strings.TrimSpace(req.RoomID)
		if req.RoomID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "room_id is required"}, true
		}
		resp, err := cw.GetWorkroom(ctx, req)
		if err != nil {
			return nil, mapCoworkerError(err), true
		}
		return resp, nil, true

	default:
		return nil, nil, false
	}
}

func (tc *TunnelClient) dispatchCoworkerWrite(ctx context.Context, env protocol.SignedWriteEnvelope) (any, *protocol.RPCError, bool) {
	switch env.Action {
	case protocol.ActionCreateCoworker:
		cw := tc.coworkerService()
		if cw == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "coworker_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.CreateCoworkerRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid create_coworker payload"}, true
		}
		req.ID = strings.TrimSpace(req.ID)
		req.ScopeRoot = strings.TrimSpace(req.ScopeRoot)
		req.Runtime.CLI = strings.TrimSpace(req.Runtime.CLI)
		if req.ID == "" || req.Runtime.CLI == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_required_fields")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "id and runtime.cli are required"}, true
		}
		if rpcErr := tc.validateCoworkerScopeAndCLI(req.Runtime.CLI, req.ScopeRoot); rpcErr != nil {
			tc.guard.RecordAudit(env.Action, "rejected", fmt.Sprintf("id=%s cli=%s", req.ID, req.Runtime.CLI))
			return nil, rpcErr, true
		}
		if rpcErr := tc.guard.ValidateModel(req.Runtime.CLI, req.Runtime.Model); rpcErr != nil {
			tc.guard.RecordAudit(env.Action, "rejected", fmt.Sprintf("id=%s model=%s", req.ID, req.Runtime.Model))
			return nil, rpcErr, true
		}
		if rpcErr := tc.guard.ValidateAgentMode(req.Runtime.CLI, req.Runtime.AgentMode); rpcErr != nil {
			tc.guard.RecordAudit(env.Action, "rejected", fmt.Sprintf("id=%s agent_mode=%s", req.ID, req.Runtime.AgentMode))
			return nil, rpcErr, true
		}
		resp, err := cw.CreateCoworker(ctx, req)
		if err != nil {
			rpcErr := mapCoworkerError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("id=%s err=%s", req.ID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", fmt.Sprintf("id=%s scope=%s", resp.Coworker.Summary.ID, resp.Coworker.Summary.ScopeRoot))
		return resp, nil, true

	case protocol.ActionUpdateCoworker:
		cw := tc.coworkerService()
		if cw == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "coworker_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.UpdateCoworkerRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid update_coworker payload"}, true
		}
		req.ID = strings.TrimSpace(req.ID)
		req.ScopeRoot = strings.TrimSpace(req.ScopeRoot)
		if req.ID == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_id")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "id is required"}, true
		}
		cli := ""
		if req.Runtime != nil {
			req.Runtime.CLI = strings.TrimSpace(req.Runtime.CLI)
			cli = req.Runtime.CLI
		}
		if rpcErr := tc.validateCoworkerScopeAndCLI(cli, req.ScopeRoot); rpcErr != nil {
			tc.guard.RecordAudit(env.Action, "rejected", fmt.Sprintf("id=%s cli=%s", req.ID, cli))
			return nil, rpcErr, true
		}
		if req.Runtime != nil && cli != "" {
			if rpcErr := tc.guard.ValidateModel(cli, req.Runtime.Model); rpcErr != nil {
				tc.guard.RecordAudit(env.Action, "rejected", fmt.Sprintf("id=%s model=%s", req.ID, req.Runtime.Model))
				return nil, rpcErr, true
			}
			if rpcErr := tc.guard.ValidateAgentMode(cli, req.Runtime.AgentMode); rpcErr != nil {
				tc.guard.RecordAudit(env.Action, "rejected", fmt.Sprintf("id=%s agent_mode=%s", req.ID, req.Runtime.AgentMode))
				return nil, rpcErr, true
			}
		}
		resp, err := cw.UpdateCoworker(ctx, req)
		if err != nil {
			rpcErr := mapCoworkerError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("id=%s err=%s", req.ID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", fmt.Sprintf("id=%s scope=%s", resp.Coworker.Summary.ID, resp.Coworker.Summary.ScopeRoot))
		return resp, nil, true

	case protocol.ActionDeleteCoworker:
		cw := tc.coworkerService()
		if cw == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "coworker_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.DeleteCoworkerRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid delete_coworker payload"}, true
		}
		req.ID = strings.TrimSpace(req.ID)
		req.ScopeRoot = strings.TrimSpace(req.ScopeRoot)
		if req.ID == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_id")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "id is required"}, true
		}
		if req.ScopeRoot != "" {
			if rpcErr := tc.validateCoworkerScopeAndCLI("", req.ScopeRoot); rpcErr != nil {
				tc.guard.RecordAudit(env.Action, "rejected", "id="+req.ID)
				return nil, rpcErr, true
			}
		}
		resp, err := cw.DeleteCoworker(ctx, req)
		if err != nil {
			rpcErr := mapCoworkerError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("id=%s err=%s", req.ID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", fmt.Sprintf("id=%s scope=%s", req.ID, req.ScopeRoot))
		return resp, nil, true

	case protocol.ActionTrustCoworker:
		cw := tc.coworkerService()
		if cw == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "coworker_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.TrustCoworkerRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid trust_coworker payload"}, true
		}
		req.ID = strings.TrimSpace(req.ID)
		req.ScopeRoot = strings.TrimSpace(req.ScopeRoot)
		req.ConfigHash = strings.TrimSpace(req.ConfigHash)
		if req.ID == "" || req.ScopeRoot == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_required_fields")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "id and scope_root are required"}, true
		}
		if rpcErr := tc.validateCoworkerScopeAndCLI("", req.ScopeRoot); rpcErr != nil {
			tc.guard.RecordAudit(env.Action, "rejected", "id="+req.ID)
			return nil, rpcErr, true
		}
		resp, err := cw.TrustCoworker(ctx, req)
		if err != nil {
			rpcErr := mapCoworkerError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("id=%s err=%s", req.ID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", fmt.Sprintf("id=%s trusted=%v", req.ID, req.Trusted))
		return resp, nil, true

	case protocol.ActionAIDraftCoworker:
		cw := tc.coworkerService()
		if cw == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "coworker_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.AIDraftCoworkerRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid ai_draft_coworker payload"}, true
		}
		req.Prompt = strings.TrimSpace(req.Prompt)
		req.CLI = strings.TrimSpace(req.CLI)
		req.Model = strings.TrimSpace(req.Model)
		req.ScopeRoot = strings.TrimSpace(req.ScopeRoot)
		if req.Prompt == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_prompt")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "prompt is required"}, true
		}
		effectiveCLI := req.CLI
		if effectiveCLI == "" {
			effectiveCLI = "codex"
		}
		if rpcErr := tc.validateCoworkerScopeAndCLI(effectiveCLI, req.ScopeRoot); rpcErr != nil {
			tc.guard.RecordAudit(env.Action, "rejected", "cli="+effectiveCLI)
			return nil, rpcErr, true
		}
		if rpcErr := tc.guard.ValidateModel(effectiveCLI, req.Model); rpcErr != nil {
			tc.guard.RecordAudit(env.Action, "rejected", "model="+req.Model)
			return nil, rpcErr, true
		}
		resp, err := cw.AIDraftCoworkerRPC(ctx, req)
		if err != nil {
			rpcErr := mapCoworkerError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("cli=%s err=%s", effectiveCLI, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", fmt.Sprintf("cli=%s job=%s", effectiveCLI, resp.Job.JobID))
		return resp, nil, true

	case protocol.ActionCancelCoworkerDraft:
		cw := tc.coworkerService()
		if cw == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "coworker_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.CancelCoworkerDraftRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid cancel_coworker_draft payload"}, true
		}
		req.JobID = strings.TrimSpace(req.JobID)
		if req.JobID == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_job_id")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "job_id is required"}, true
		}
		resp, err := cw.CancelCoworkerDraftRPC(ctx, req)
		if err != nil {
			rpcErr := mapCoworkerError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("job=%s err=%s", req.JobID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", "job="+req.JobID)
		return resp, nil, true

	case protocol.ActionDismissCoworkerDraft:
		cw := tc.coworkerService()
		if cw == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "coworker_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.DismissCoworkerDraftRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid dismiss_coworker_draft payload"}, true
		}
		req.JobID = strings.TrimSpace(req.JobID)
		if req.JobID == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_job_id")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "job_id is required"}, true
		}
		resp, err := cw.DismissCoworkerDraftRPC(ctx, req)
		if err != nil {
			rpcErr := mapCoworkerError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("job=%s err=%s", req.JobID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", "job="+req.JobID)
		return resp, nil, true

	case protocol.ActionCreateWorkroom:
		cw := tc.coworkerService()
		if cw == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "coworker_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.CreateWorkroomRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid create_workroom payload"}, true
		}
		req.Title = strings.TrimSpace(req.Title)
		if req.Title == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_title")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "title is required"}, true
		}
		for _, ws := range req.Workspaces {
			if rpcErr := tc.validateCoworkerScopeAndCLI("", ws.Path); rpcErr != nil {
				tc.guard.RecordAudit(env.Action, "rejected", "workspace_outside_allowed_roots")
				return nil, rpcErr, true
			}
		}
		for _, m := range req.Members {
			if strings.TrimSpace(m.ScopeRoot) != "" {
				if rpcErr := tc.validateCoworkerScopeAndCLI("", m.ScopeRoot); rpcErr != nil {
					tc.guard.RecordAudit(env.Action, "rejected", "member_scope_outside_allowed_roots")
					return nil, rpcErr, true
				}
			}
		}
		resp, err := cw.CreateWorkroom(ctx, req)
		if err != nil {
			rpcErr := mapCoworkerError(err)
			tc.guard.RecordAudit(env.Action, "failed", "err="+string(rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", "room_id="+resp.Workroom.ID)
		return resp, nil, true

	case protocol.ActionUpdateWorkroom:
		cw := tc.coworkerService()
		if cw == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "coworker_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.UpdateWorkroomRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid update_workroom payload"}, true
		}
		req.RoomID = strings.TrimSpace(req.RoomID)
		if req.RoomID == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_room_id")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "room_id is required"}, true
		}
		if req.Workspaces != nil {
			for _, ws := range *req.Workspaces {
				if rpcErr := tc.validateCoworkerScopeAndCLI("", ws.Path); rpcErr != nil {
					tc.guard.RecordAudit(env.Action, "rejected", "room_id="+req.RoomID+" workspace_outside_allowed_roots")
					return nil, rpcErr, true
				}
			}
		}
		resp, err := cw.UpdateWorkroom(ctx, req)
		if err != nil {
			rpcErr := mapCoworkerError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("room_id=%s err=%s", req.RoomID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", "room_id="+req.RoomID)
		return resp, nil, true

	case protocol.ActionPostWorkroomMessage:
		cw := tc.coworkerService()
		if cw == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "coworker_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.PostWorkroomMessageRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid post_workroom_message payload"}, true
		}
		req.RoomID = strings.TrimSpace(req.RoomID)
		if req.RoomID == "" || (strings.TrimSpace(req.BodyMD) == "" && len(req.Attachments) == 0) {
			tc.guard.RecordAudit(env.Action, "failed", "missing_required_fields")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "room_id and body_md or attachments are required"}, true
		}
		resp, err := cw.PostWorkroomMessage(ctx, req)
		if err != nil {
			rpcErr := mapCoworkerError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("room_id=%s err=%s", req.RoomID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", fmt.Sprintf("room_id=%s msg_id=%d", req.RoomID, resp.Message.ID))
		return resp, nil, true

	case protocol.ActionPauseWorkroom:
		cw := tc.coworkerService()
		if cw == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "coworker_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.PauseWorkroomRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid pause_workroom payload"}, true
		}
		req.RoomID = strings.TrimSpace(req.RoomID)
		if req.RoomID == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_room_id")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "room_id is required"}, true
		}
		resp, err := cw.PauseWorkroom(ctx, req)
		if err != nil {
			rpcErr := mapCoworkerError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("room_id=%s err=%s", req.RoomID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", "room_id="+req.RoomID)
		return resp, nil, true

	case protocol.ActionResumeWorkroom:
		cw := tc.coworkerService()
		if cw == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "coworker_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.ResumeWorkroomRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid resume_workroom payload"}, true
		}
		req.RoomID = strings.TrimSpace(req.RoomID)
		if req.RoomID == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_room_id")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "room_id is required"}, true
		}
		resp, err := cw.ResumeWorkroom(ctx, req)
		if err != nil {
			rpcErr := mapCoworkerError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("room_id=%s err=%s", req.RoomID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", "room_id="+req.RoomID)
		return resp, nil, true

	case protocol.ActionAcknowledgeWorkroom:
		cw := tc.coworkerService()
		if cw == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "coworker_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.AcknowledgeWorkroomRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid acknowledge_workroom payload"}, true
		}
		req.RoomID = strings.TrimSpace(req.RoomID)
		if req.RoomID == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_room_id")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "room_id is required"}, true
		}
		resp, err := cw.AcknowledgeWorkroom(ctx, req)
		if err != nil {
			rpcErr := mapCoworkerError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("room_id=%s err=%s", req.RoomID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", "room_id="+req.RoomID)
		return resp, nil, true

	case protocol.ActionArchiveWorkroom:
		cw := tc.coworkerService()
		if cw == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "coworker_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.ArchiveWorkroomRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid archive_workroom payload"}, true
		}
		req.RoomID = strings.TrimSpace(req.RoomID)
		if req.RoomID == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_room_id")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "room_id is required"}, true
		}
		resp, err := cw.ArchiveWorkroom(ctx, req)
		if err != nil {
			rpcErr := mapCoworkerError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("room_id=%s err=%s", req.RoomID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", fmt.Sprintf("room_id=%s remove_worktrees=%v", req.RoomID, req.RemoveWorktrees))
		return resp, nil, true

	case protocol.ActionUnarchiveWorkroom:
		cw := tc.coworkerService()
		if cw == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "coworker_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.UnarchiveWorkroomRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid unarchive_workroom payload"}, true
		}
		req.RoomID = strings.TrimSpace(req.RoomID)
		if req.RoomID == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_room_id")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "room_id is required"}, true
		}
		resp, err := cw.UnarchiveWorkroom(ctx, req)
		if err != nil {
			rpcErr := mapCoworkerError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("room_id=%s err=%s", req.RoomID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", "room_id="+req.RoomID)
		return resp, nil, true

	case protocol.ActionInviteWorkroomMember:
		cw := tc.coworkerService()
		if cw == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "coworker_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.InviteWorkroomMemberRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid invite_workroom_member payload"}, true
		}
		req.RoomID = strings.TrimSpace(req.RoomID)
		req.CoworkerID = strings.TrimSpace(req.CoworkerID)
		req.ScopeRoot = strings.TrimSpace(req.ScopeRoot)
		if req.RoomID == "" || req.CoworkerID == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_required_fields")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "room_id and coworker_id are required"}, true
		}
		if req.ScopeRoot != "" {
			if rpcErr := tc.validateCoworkerScopeAndCLI("", req.ScopeRoot); rpcErr != nil {
				tc.guard.RecordAudit(env.Action, "rejected", fmt.Sprintf("room_id=%s coworker=%s", req.RoomID, req.CoworkerID))
				return nil, rpcErr, true
			}
		}
		resp, err := cw.InviteWorkroomMember(ctx, req)
		if err != nil {
			rpcErr := mapCoworkerError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("room_id=%s coworker=%s err=%s", req.RoomID, req.CoworkerID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", fmt.Sprintf("room_id=%s coworker=%s", req.RoomID, req.CoworkerID))
		return resp, nil, true

	case protocol.ActionRemoveWorkroomMember:
		cw := tc.coworkerService()
		if cw == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "coworker_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.RemoveWorkroomMemberRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid remove_workroom_member payload"}, true
		}
		req.RoomID = strings.TrimSpace(req.RoomID)
		req.CoworkerID = strings.TrimSpace(req.CoworkerID)
		if req.RoomID == "" || req.CoworkerID == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_required_fields")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "room_id and coworker_id are required"}, true
		}
		resp, err := cw.RemoveWorkroomMember(ctx, req)
		if err != nil {
			rpcErr := mapCoworkerError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("room_id=%s coworker=%s err=%s", req.RoomID, req.CoworkerID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", fmt.Sprintf("room_id=%s coworker=%s", req.RoomID, req.CoworkerID))
		return resp, nil, true

	case protocol.ActionSetWorkroomLead:
		cw := tc.coworkerService()
		if cw == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "coworker_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.SetWorkroomLeadRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid set_workroom_lead payload"}, true
		}
		req.RoomID = strings.TrimSpace(req.RoomID)
		req.LeadCoworkerID = strings.TrimSpace(req.LeadCoworkerID)
		if req.RoomID == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_room_id")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "room_id is required"}, true
		}
		resp, err := cw.SetWorkroomLead(ctx, req)
		if err != nil {
			rpcErr := mapCoworkerError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("room_id=%s lead=%s err=%s", req.RoomID, req.LeadCoworkerID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", fmt.Sprintf("room_id=%s lead=%s", req.RoomID, req.LeadCoworkerID))
		return resp, nil, true

	case protocol.ActionRefreshWorkroomMember:
		cw := tc.coworkerService()
		if cw == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "coworker_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.RefreshWorkroomMemberRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid refresh_workroom_member payload"}, true
		}
		req.RoomID = strings.TrimSpace(req.RoomID)
		req.CoworkerID = strings.TrimSpace(req.CoworkerID)
		if req.RoomID == "" || req.CoworkerID == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_required_fields")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "room_id and coworker_id are required"}, true
		}
		resp, err := cw.RefreshWorkroomMember(ctx, req)
		if err != nil {
			rpcErr := mapCoworkerError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("room_id=%s coworker=%s err=%s", req.RoomID, req.CoworkerID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", fmt.Sprintf("room_id=%s coworker=%s", req.RoomID, req.CoworkerID))
		return resp, nil, true

	case protocol.ActionAbortWorkroomMember:
		cw := tc.coworkerService()
		if cw == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "coworker_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "coworker manager not configured"}, true
		}
		var req protocol.AbortWorkroomMemberRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid abort_workroom_member payload"}, true
		}
		req.RoomID = strings.TrimSpace(req.RoomID)
		req.CoworkerID = strings.TrimSpace(req.CoworkerID)
		if req.RoomID == "" || req.CoworkerID == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_required_fields")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "room_id and coworker_id are required"}, true
		}
		resp, err := cw.AbortWorkroomMember(ctx, req)
		if err != nil {
			rpcErr := mapCoworkerError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("room_id=%s coworker=%s err=%s", req.RoomID, req.CoworkerID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", fmt.Sprintf("room_id=%s coworker=%s", req.RoomID, req.CoworkerID))
		return resp, nil, true

	default:
		return nil, nil, false
	}
}
