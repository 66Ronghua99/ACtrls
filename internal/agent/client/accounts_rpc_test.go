package client

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/accounts"
	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/crypto"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

type stubAccountsService struct {
	listResp   *protocol.ListCLIAccountsResponse
	submitErr  error
	lastSubmit protocol.SubmitCLILoginCodeRequest
}

func (s *stubAccountsService) List(_ context.Context, _ string) (*protocol.ListCLIAccountsResponse, error) {
	if s.listResp != nil {
		cp := *s.listResp
		cp.CLIs = append([]protocol.CLIAccountCLIStatus(nil), s.listResp.CLIs...)
		return &cp, nil
	}
	return &protocol.ListCLIAccountsResponse{
		MachineID: "m1",
		Enabled:   true,
		CLIs: []protocol.CLIAccountCLIStatus{
			{CLI: "codex", Supported: true, StorageBackend: "file"},
			{CLI: "agy", Supported: true, StorageBackend: "linux_file"},
		},
	}, nil
}

func (s *stubAccountsService) StartLogin(_ context.Context, req protocol.StartCLILoginRequest) (*protocol.StartCLILoginResponse, error) {
	return &protocol.StartCLILoginResponse{
		Flow: protocol.CLILoginFlowView{
			FlowID: "flow-123",
			CLI:    req.CLI,
			State:  "awaiting_user",
		},
	}, nil
}

func (s *stubAccountsService) SubmitLoginCode(_ context.Context, req protocol.SubmitCLILoginCodeRequest) (*protocol.SubmitCLILoginCodeResponse, error) {
	s.lastSubmit = req
	if s.submitErr != nil {
		return nil, s.submitErr
	}
	return &protocol.SubmitCLILoginCodeResponse{
		Flow: protocol.CLILoginFlowView{
			FlowID: req.FlowID,
			CLI:    "agy",
			State:  "verifying",
		},
	}, nil
}

func (s *stubAccountsService) CancelLogin(_ context.Context, req protocol.CancelCLILoginRequest) (*protocol.CancelCLILoginResponse, error) {
	return &protocol.CancelCLILoginResponse{
		Flow: protocol.CLILoginFlowView{FlowID: req.FlowID, State: "cancelled"},
	}, nil
}

func (s *stubAccountsService) GetLoginStatus(_ context.Context, req protocol.GetCLILoginStatusRequest) (*protocol.GetCLILoginStatusResponse, error) {
	return &protocol.GetCLILoginStatusResponse{
		Flow: protocol.CLILoginFlowView{FlowID: req.FlowID, State: "awaiting_user"},
	}, nil
}

func (s *stubAccountsService) Switch(_ context.Context, req protocol.SwitchCLIAccountRequest) (*protocol.SwitchCLIAccountResponse, error) {
	return &protocol.SwitchCLIAccountResponse{
		OK:              true,
		Account:         protocol.CLIAccountSummary{AccountID: req.AccountID, CLI: req.CLI, Active: true},
		RuntimeRecycled: true,
	}, nil
}

func (s *stubAccountsService) Refresh(_ context.Context, req protocol.RefreshCLIAccountRequest) (*protocol.RefreshCLIAccountResponse, error) {
	return &protocol.RefreshCLIAccountResponse{
		OK:       true,
		Accounts: []protocol.CLIAccountSummary{{AccountID: "acc-1", CLI: req.CLI, Status: "valid"}},
	}, nil
}

func (s *stubAccountsService) Update(_ context.Context, req protocol.UpdateCLIAccountRequest) (*protocol.UpdateCLIAccountResponse, error) {
	return &protocol.UpdateCLIAccountResponse{
		OK:      true,
		Account: protocol.CLIAccountSummary{AccountID: req.AccountID, CLI: req.CLI},
	}, nil
}

func (s *stubAccountsService) Delete(_ context.Context, _ protocol.DeleteCLIAccountRequest) (*protocol.DeleteCLIAccountResponse, error) {
	return &protocol.DeleteCLIAccountResponse{OK: true}, nil
}

func signAccountWrite(t *testing.T, priv []byte, machineID, action string, payload any) json.RawMessage {
	t.Helper()
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	env := protocol.SignedWriteEnvelope{
		ReqID:     "req-" + action,
		MachineID: machineID,
		Action:    action,
		Payload:   rawPayload,
		IssuedAt:  time.Now().Unix(),
		Nonce:     "nonce-" + action + "-" + time.Now().Format("150405.000000000"),
	}
	canon, err := protocol.CanonicalWriteBytes(env)
	if err != nil {
		t.Fatalf("canonical write bytes: %v", err)
	}
	env.OwnerSig = crypto.SignBytes(priv, canon)
	out, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	return out
}

func TestAccountsRPCAllowlistAndSecretRedaction(t *testing.T) {
	ownerPub, ownerPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("generate owner keypair: %v", err)
	}
	_, machinePriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("generate machine keypair: %v", err)
	}

	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	cfg := &config.Config{
		HubURL:      "https://hub.example.com",
		MachineID:   "m1",
		OwnerPubKey: crypto.EncodePublicKey(ownerPub),
		Mode:        config.ModeControl,
		EnabledCLIs: []string{"codex"}, // agy intentionally NOT enabled
	}
	g, err := guard.New(cfg, auditPath)
	if err != nil {
		t.Fatalf("guard.New: %v", err)
	}

	tc := NewTunnelClient(cfg, machinePriv, g, nil, nil, nil, nil)
	stub := &stubAccountsService{}
	tc.SetAccountsManager(stub)

	ctx := context.Background()

	// 1. list_cli_accounts with empty CLI filters out non-enabled agy.
	res, rpcErr := tc.dispatch(ctx, protocol.ActionListCLIAccounts, json.RawMessage(`{}`))
	if rpcErr != nil {
		t.Fatalf("list_cli_accounts failed: %v", rpcErr)
	}
	listResp := res.(*protocol.ListCLIAccountsResponse)
	if len(listResp.CLIs) != 1 || listResp.CLIs[0].CLI != "codex" {
		t.Fatalf("expected only enabled cli codex, got %+v", listResp.CLIs)
	}

	// 2. list_cli_accounts explicitly requesting disabled CLI is rejected.
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionListCLIAccounts, json.RawMessage(`{"cli":"agy"}`)); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for disabled cli agy, got %v", rpcErr)
	}

	// 3. Signed switch_cli_account for disabled CLI is rejected.
	rawSwitchAgy := signAccountWrite(t, ownerPriv, "m1", protocol.ActionSwitchCLIAccount, protocol.SwitchCLIAccountRequest{
		CLI: "agy", AccountID: "acc-1",
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionSwitchCLIAccount, rawSwitchAgy); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for switch agy, got %v", rpcErr)
	}

	// 4. Signed switch_cli_account for enabled codex succeeds.
	rawSwitchCodex := signAccountWrite(t, ownerPriv, "m1", protocol.ActionSwitchCLIAccount, protocol.SwitchCLIAccountRequest{
		CLI: "codex", AccountID: "acc-1",
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionSwitchCLIAccount, rawSwitchCodex); rpcErr != nil {
		t.Fatalf("switch codex failed: %v", rpcErr)
	}

	// 5. submit_cli_login_code NEVER leaks OAuth code in RPC error or audit.jsonl!
	secretCode := "4/0A_SUPER_SECRET_OAUTH_AUTH_CODE_98765"
	stub.submitErr = errors.Join(accounts.ErrInvalidInput, errors.New("rejected code: "+secretCode))
	rawSubmit := signAccountWrite(t, ownerPriv, "m1", protocol.ActionSubmitCLILoginCode, protocol.SubmitCLILoginCodeRequest{
		FlowID: "flow-123",
		Code:   secretCode,
	})
	_, rpcErr = tc.dispatch(ctx, protocol.ActionSubmitCLILoginCode, rawSubmit)
	if rpcErr == nil {
		t.Fatalf("expected error from submit_cli_login_code")
	}
	if strings.Contains(rpcErr.Message, secretCode) {
		t.Fatalf("secret OAuth code leaked into RPC error: %q", rpcErr.Message)
	}

	auditBytes, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit.jsonl: %v", err)
	}
	if strings.Contains(string(auditBytes), secretCode) {
		t.Fatalf("secret OAuth code leaked into audit.jsonl: %s", string(auditBytes))
	}

	// 6. get_cli_login_status, cancel_cli_login, refresh_cli_account, update_cli_account, delete_cli_account
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionGetCLILoginStatus, json.RawMessage(`{"flow_id":"flow-123"}`)); rpcErr != nil {
		t.Fatalf("get_cli_login_status failed: %v", rpcErr)
	}
	rawStart := signAccountWrite(t, ownerPriv, "m1", protocol.ActionStartCLILogin, protocol.StartCLILoginRequest{CLI: "codex"})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionStartCLILogin, rawStart); rpcErr != nil {
		t.Fatalf("start_cli_login failed: %v", rpcErr)
	}
	rawCancel := signAccountWrite(t, ownerPriv, "m1", protocol.ActionCancelCLILogin, protocol.CancelCLILoginRequest{FlowID: "flow-123"})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionCancelCLILogin, rawCancel); rpcErr != nil {
		t.Fatalf("cancel_cli_login failed: %v", rpcErr)
	}
	rawRefresh := signAccountWrite(t, ownerPriv, "m1", protocol.ActionRefreshCLIAccount, protocol.RefreshCLIAccountRequest{CLI: "codex"})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionRefreshCLIAccount, rawRefresh); rpcErr != nil {
		t.Fatalf("refresh_cli_account failed: %v", rpcErr)
	}
	label := "Main"
	rawUpdate := signAccountWrite(t, ownerPriv, "m1", protocol.ActionUpdateCLIAccount, protocol.UpdateCLIAccountRequest{CLI: "codex", AccountID: "acc-1", Label: &label})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionUpdateCLIAccount, rawUpdate); rpcErr != nil {
		t.Fatalf("update_cli_account failed: %v", rpcErr)
	}
	rawDelete := signAccountWrite(t, ownerPriv, "m1", protocol.ActionDeleteCLIAccount, protocol.DeleteCLIAccountRequest{CLI: "codex", AccountID: "acc-1"})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionDeleteCLIAccount, rawDelete); rpcErr != nil {
		t.Fatalf("delete_cli_account failed: %v", rpcErr)
	}
}
