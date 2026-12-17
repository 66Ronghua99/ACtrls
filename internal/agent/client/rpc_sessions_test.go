package client

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/crypto"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func strPtr(s string) *string { return &s }

func TestValidateSessionConfigPatchAndCallers(t *testing.T) {
	dir := t.TempDir()
	ownerPub, ownerPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair owner: %v", err)
	}
	_, agentPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair agent: %v", err)
	}

	cfg := &config.Config{
		MachineID:    "m-cfg-patch",
		MachineName:  "cfg-patch-host",
		HubURL:       "http://127.0.0.1:1",
		OwnerPubKey:  crypto.EncodePublicKey(ownerPub),
		Mode:         config.ModeControl,
		AllowedRoots: []string{dir},
		EnabledCLIs:  []string{"codex", "omp"},
		CLIPolicies: map[string]config.CLIPolicy{
			"codex": {
				DefaultPermission: "workspace-write",
				AllowFullAccess:   false,
				AllowedModels:     []string{"gpt-5.4"},
			},
			"omp": {
				DefaultPermission: "workspace-write",
				AllowFullAccess:   true,
				AllowedModels:     []string{"claude-sonnet-4"},
			},
		},
	}

	g, err := guard.New(cfg, filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatalf("guard.New: %v", err)
	}
	sp := &mockSessionProvider{}
	tc := NewTunnelClient(cfg, agentPriv, g, nil, nil, nil, sp)

	t.Run("helper unit checks", func(t *testing.T) {
		nilGuardTC := &TunnelClient{}
		if rpcErr := nilGuardTC.validateSessionConfigPatch("codex", strPtr("full-access"), nil, nil); rpcErr == nil || rpcErr.Code != protocol.ErrInternal {
			t.Fatalf("expected ERR_INTERNAL when guard is nil, got %+v", rpcErr)
		}

		if rpcErr := tc.validateSessionConfigPatch("codex", strPtr(" FULL-ACCESS "), nil, nil); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
			t.Fatalf("expected ERR_PATH_FORBIDDEN for codex full-access, got %+v", rpcErr)
		}
		if rpcErr := tc.validateSessionConfigPatch("omp", strPtr("full-access"), strPtr("claude-sonnet-4"), nil); rpcErr != nil {
			t.Fatalf("expected omp full-access + allowed model to pass, got %+v", rpcErr)
		}
		if rpcErr := tc.validateSessionConfigPatch("codex", nil, strPtr("disallowed-model"), nil); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
			t.Fatalf("expected ERR_PATH_FORBIDDEN for disallowed model, got %+v", rpcErr)
		}
		if rpcErr := tc.validateSessionConfigPatch("codex", nil, strPtr("bad\nmodel"), nil); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
			t.Fatalf("expected ERR_BAD_REQUEST for control char in model, got %+v", rpcErr)
		}
		if rpcErr := tc.validateSessionConfigPatch("codex", nil, nil, strPtr("bad\nmode")); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
			t.Fatalf("expected ERR_BAD_REQUEST for control char in agent_mode, got %+v", rpcErr)
		}
		if rpcErr := tc.validateSessionConfigPatch("codex", strPtr("default"), strPtr("gpt-5.4"), strPtr("default")); rpcErr != nil {
			t.Fatalf("expected valid codex patch to pass, got %+v", rpcErr)
		}
	})

	callSigned := func(t *testing.T, action, nonce string, payload map[string]any) (any, *protocol.RPCError) {
		t.Helper()
		env := signEnvelope(t, ownerPriv, cfg.MachineID, "req-"+nonce, action, nonce, payload)
		raw, err := json.Marshal(env)
		if err != nil {
			t.Fatalf("marshal envelope: %v", err)
		}
		return tc.dispatch(context.Background(), action, raw)
	}

	callers := []struct {
		name    string
		action  string
		payload func(extra map[string]any) map[string]any
	}{
		{
			name:   "set_session_config",
			action: protocol.ActionSetSessionConfig,
			payload: func(extra map[string]any) map[string]any {
				m := map[string]any{"agent": "codex", "session_id": "s1", "project_path": dir}
				for k, v := range extra {
					m[k] = v
				}
				return m
			},
		},
		{
			name:   "send_prompt",
			action: protocol.ActionSendPrompt,
			payload: func(extra map[string]any) map[string]any {
				m := map[string]any{"agent": "codex", "session_id": "s1", "project_path": dir, "text": "hello"}
				for k, v := range extra {
					m[k] = v
				}
				return m
			},
		},
		{
			name:   "create_session",
			action: protocol.ActionCreateSession,
			payload: func(extra map[string]any) map[string]any {
				m := map[string]any{"agent": "codex", "project_path": dir, "text": "hello"}
				for k, v := range extra {
					m[k] = v
				}
				return m
			},
		},
	}

	for _, c := range callers {
		t.Run(c.name, func(t *testing.T) {
			if _, rpcErr := callSigned(t, c.action, c.name+"-fa", c.payload(map[string]any{"permission_mode": "full-access"})); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
				t.Fatalf("%s: expected ERR_PATH_FORBIDDEN for full-access, got %+v", c.name, rpcErr)
			}
			if _, rpcErr := callSigned(t, c.action, c.name+"-bad-model", c.payload(map[string]any{"model": "not-allowed"})); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
				t.Fatalf("%s: expected ERR_PATH_FORBIDDEN for disallowed model, got %+v", c.name, rpcErr)
			}
			if _, rpcErr := callSigned(t, c.action, c.name+"-bad-agent-mode", c.payload(map[string]any{"agent_mode": "bad\nmode"})); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
				t.Fatalf("%s: expected ERR_BAD_REQUEST for invalid agent_mode, got %+v", c.name, rpcErr)
			}
			if _, rpcErr := callSigned(t, c.action, c.name+"-ok", c.payload(map[string]any{"model": "gpt-5.4", "permission_mode": "default"})); rpcErr != nil {
				t.Fatalf("%s: expected valid config patch to succeed, got %+v", c.name, rpcErr)
			}
		})
	}
}
