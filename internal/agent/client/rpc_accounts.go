package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/66Ronghua99/Hydra/internal/agent/accounts"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

// AccountsService abstracts local CLI multi-account management (implemented by *accounts.Manager).
type AccountsService interface {
	List(ctx context.Context, cli string) (*protocol.ListCLIAccountsResponse, error)
	StartLogin(ctx context.Context, req protocol.StartCLILoginRequest) (*protocol.StartCLILoginResponse, error)
	SubmitLoginCode(ctx context.Context, req protocol.SubmitCLILoginCodeRequest) (*protocol.SubmitCLILoginCodeResponse, error)
	CancelLogin(ctx context.Context, req protocol.CancelCLILoginRequest) (*protocol.CancelCLILoginResponse, error)
	GetLoginStatus(ctx context.Context, req protocol.GetCLILoginStatusRequest) (*protocol.GetCLILoginStatusResponse, error)
	Switch(ctx context.Context, req protocol.SwitchCLIAccountRequest) (*protocol.SwitchCLIAccountResponse, error)
	Refresh(ctx context.Context, req protocol.RefreshCLIAccountRequest) (*protocol.RefreshCLIAccountResponse, error)
	Update(ctx context.Context, req protocol.UpdateCLIAccountRequest) (*protocol.UpdateCLIAccountResponse, error)
	Delete(ctx context.Context, req protocol.DeleteCLIAccountRequest) (*protocol.DeleteCLIAccountResponse, error)
}

func mapAccountError(err error, extraSecrets ...string) *protocol.RPCError {
	if err == nil {
		return nil
	}
	var rpcErr *protocol.RPCError
	if errors.As(err, &rpcErr) {
		return &protocol.RPCError{
			Code:    rpcErr.Code,
			Message: accounts.RedactSecrets(rpcErr.Message, extraSecrets...),
		}
	}
	safeMsg := accounts.RedactSecrets(err.Error(), extraSecrets...)
	switch {
	case errors.Is(err, accounts.ErrNotFound):
		return &protocol.RPCError{Code: protocol.ErrNotFound, Message: safeMsg}
	case errors.Is(err, accounts.ErrDisabled),
		errors.Is(err, accounts.ErrRemoteLoginDisabled),
		errors.Is(err, accounts.ErrUnsupportedCLI),
		errors.Is(err, accounts.ErrInvalidInput),
		errors.Is(err, accounts.ErrConflict),
		errors.Is(err, accounts.ErrActiveAccountDelete):
		return &protocol.RPCError{Code: protocol.ErrBadRequest, Message: safeMsg}
	default:
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: safeMsg}
	}
}

func (tc *TunnelClient) dispatchAccountsRead(ctx context.Context, action string, rawPayload json.RawMessage) (any, *protocol.RPCError, bool) {
	switch action {
	case protocol.ActionListCLIAccounts:
		am := tc.accountsManager()
		if am == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "cli account manager not configured"}, true
		}
		var req protocol.ListCLIAccountsRequest
		if len(rawPayload) > 0 && string(bytes.TrimSpace(rawPayload)) != "null" {
			if err := json.Unmarshal(rawPayload, &req); err != nil {
				return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid list_cli_accounts payload"}, true
			}
		}
		req.CLI = strings.TrimSpace(req.CLI)
		if req.CLI != "" && tc.guard != nil {
			if rpcErr := tc.guard.ValidateCLIAndPath(req.CLI, ""); rpcErr != nil {
				return nil, rpcErr, true
			}
		}
		resp, err := am.List(ctx, req.CLI)
		if err != nil {
			return nil, mapAccountError(err), true
		}
		if tc.guard != nil && resp != nil && req.CLI == "" {
			filtered := make([]protocol.CLIAccountCLIStatus, 0, len(resp.CLIs))
			for _, item := range resp.CLIs {
				if tc.guard.ValidateCLIAndPath(item.CLI, "") == nil {
					filtered = append(filtered, item)
				}
			}
			resp.CLIs = filtered
		}
		return resp, nil, true

	case protocol.ActionGetCLILoginStatus:
		am := tc.accountsManager()
		if am == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "cli account manager not configured"}, true
		}
		var req protocol.GetCLILoginStatusRequest
		if err := json.Unmarshal(rawPayload, &req); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid get_cli_login_status payload"}, true
		}
		req.FlowID = strings.TrimSpace(req.FlowID)
		if req.FlowID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "flow_id is required"}, true
		}
		resp, err := am.GetLoginStatus(ctx, req)
		if err != nil {
			return nil, mapAccountError(err), true
		}
		return resp, nil, true

	default:
		return nil, nil, false
	}
}

func (tc *TunnelClient) dispatchAccountsWrite(ctx context.Context, env protocol.SignedWriteEnvelope) (any, *protocol.RPCError, bool) {
	switch env.Action {
	case protocol.ActionStartCLILogin:
		am := tc.accountsManager()
		if am == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "accounts_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "cli account manager not configured"}, true
		}
		var req protocol.StartCLILoginRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid start_cli_login payload"}, true
		}
		req.CLI = strings.TrimSpace(req.CLI)
		req.Label = strings.TrimSpace(req.Label)
		req.AccountID = strings.TrimSpace(req.AccountID)
		if req.CLI == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_cli")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "cli is required"}, true
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(req.CLI, ""); rpcErr != nil {
			tc.guard.RecordAudit(env.Action, "rejected", "cli="+req.CLI)
			return nil, rpcErr, true
		}
		resp, err := am.StartLogin(ctx, req)
		if err != nil {
			rpcErr := mapAccountError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("cli=%s err=%s", req.CLI, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", fmt.Sprintf("cli=%s flow_id=%s", req.CLI, resp.Flow.FlowID))
		return resp, nil, true

	case protocol.ActionSubmitCLILoginCode:
		am := tc.accountsManager()
		if am == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "accounts_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "cli account manager not configured"}, true
		}
		var req protocol.SubmitCLILoginCodeRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid submit_cli_login_code payload"}, true
		}
		req.FlowID = strings.TrimSpace(req.FlowID)
		if req.FlowID == "" || strings.TrimSpace(req.Code) == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_required_fields")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "flow_id and code are required"}, true
		}
		resp, err := am.SubmitLoginCode(ctx, req)
		if err != nil {
			// Strictly scrub req.Code from any error message and never log it in audit!
			rpcErr := mapAccountError(err, req.Code)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("flow_id=%s err=%s", req.FlowID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", "flow_id="+req.FlowID)
		return resp, nil, true

	case protocol.ActionCancelCLILogin:
		am := tc.accountsManager()
		if am == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "accounts_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "cli account manager not configured"}, true
		}
		var req protocol.CancelCLILoginRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid cancel_cli_login payload"}, true
		}
		req.FlowID = strings.TrimSpace(req.FlowID)
		if req.FlowID == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_flow_id")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "flow_id is required"}, true
		}
		resp, err := am.CancelLogin(ctx, req)
		if err != nil {
			rpcErr := mapAccountError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("flow_id=%s err=%s", req.FlowID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", "flow_id="+req.FlowID)
		return resp, nil, true

	case protocol.ActionSwitchCLIAccount:
		am := tc.accountsManager()
		if am == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "accounts_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "cli account manager not configured"}, true
		}
		var req protocol.SwitchCLIAccountRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid switch_cli_account payload"}, true
		}
		req.CLI = strings.TrimSpace(req.CLI)
		req.AccountID = strings.TrimSpace(req.AccountID)
		if req.CLI == "" || req.AccountID == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_required_fields")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "cli and account_id are required"}, true
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(req.CLI, ""); rpcErr != nil {
			tc.guard.RecordAudit(env.Action, "rejected", "cli="+req.CLI)
			return nil, rpcErr, true
		}
		resp, err := am.Switch(ctx, req)
		if err != nil {
			rpcErr := mapAccountError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("cli=%s account_id=%s err=%s", req.CLI, req.AccountID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", fmt.Sprintf("cli=%s account_id=%s recycled=%v", req.CLI, req.AccountID, resp.RuntimeRecycled))
		return resp, nil, true

	case protocol.ActionRefreshCLIAccount:
		am := tc.accountsManager()
		if am == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "accounts_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "cli account manager not configured"}, true
		}
		var req protocol.RefreshCLIAccountRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid refresh_cli_account payload"}, true
		}
		req.CLI = strings.TrimSpace(req.CLI)
		req.AccountID = strings.TrimSpace(req.AccountID)
		if req.CLI == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_cli")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "cli is required"}, true
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(req.CLI, ""); rpcErr != nil {
			tc.guard.RecordAudit(env.Action, "rejected", "cli="+req.CLI)
			return nil, rpcErr, true
		}
		resp, err := am.Refresh(ctx, req)
		if err != nil {
			rpcErr := mapAccountError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("cli=%s account_id=%s err=%s", req.CLI, req.AccountID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", fmt.Sprintf("cli=%s account_id=%s", req.CLI, req.AccountID))
		return resp, nil, true

	case protocol.ActionUpdateCLIAccount:
		am := tc.accountsManager()
		if am == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "accounts_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "cli account manager not configured"}, true
		}
		var req protocol.UpdateCLIAccountRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid update_cli_account payload"}, true
		}
		req.CLI = strings.TrimSpace(req.CLI)
		req.AccountID = strings.TrimSpace(req.AccountID)
		if req.CLI == "" || req.AccountID == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_required_fields")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "cli and account_id are required"}, true
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(req.CLI, ""); rpcErr != nil {
			tc.guard.RecordAudit(env.Action, "rejected", "cli="+req.CLI)
			return nil, rpcErr, true
		}
		resp, err := am.Update(ctx, req)
		if err != nil {
			rpcErr := mapAccountError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("cli=%s account_id=%s err=%s", req.CLI, req.AccountID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", fmt.Sprintf("cli=%s account_id=%s", req.CLI, req.AccountID))
		return resp, nil, true

	case protocol.ActionDeleteCLIAccount:
		am := tc.accountsManager()
		if am == nil {
			tc.guard.RecordAudit(env.Action, "rejected", "accounts_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "cli account manager not configured"}, true
		}
		var req protocol.DeleteCLIAccountRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(env.Action, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid delete_cli_account payload"}, true
		}
		req.CLI = strings.TrimSpace(req.CLI)
		req.AccountID = strings.TrimSpace(req.AccountID)
		if req.CLI == "" || req.AccountID == "" {
			tc.guard.RecordAudit(env.Action, "failed", "missing_required_fields")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "cli and account_id are required"}, true
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(req.CLI, ""); rpcErr != nil {
			tc.guard.RecordAudit(env.Action, "rejected", "cli="+req.CLI)
			return nil, rpcErr, true
		}
		resp, err := am.Delete(ctx, req)
		if err != nil {
			rpcErr := mapAccountError(err)
			tc.guard.RecordAudit(env.Action, "failed", fmt.Sprintf("cli=%s account_id=%s err=%s", req.CLI, req.AccountID, rpcErr.Code))
			return nil, rpcErr, true
		}
		tc.guard.RecordAudit(env.Action, "ok", fmt.Sprintf("cli=%s account_id=%s force=%v", req.CLI, req.AccountID, req.Force))
		return resp, nil, true

	default:
		return nil, nil, false
	}
}
