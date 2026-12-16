package client

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/files"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func TestTunnelDispatchQueuedPromptActionsAndReadOnlyPause(t *testing.T) {
	ctx := context.Background()
	ownerPub, ownerPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, machinePriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	cfg := &config.Config{
		MachineID:    "m-q-rpc",
		MachineName:  "q-rpc-box",
		OwnerPubKey:  base64.StdEncoding.EncodeToString(ownerPub),
		Mode:         config.ModeControl,
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"codex"},
	}
	g, err := guard.New(cfg, filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	mockSP := &mockSessionProvider{}
	tc := NewTunnelClient(cfg, machinePriv, g, nil, nil, files.NewService(g, nil), mockSP)

	marshalEnv := func(env protocol.SignedWriteEnvelope) json.RawMessage {
		b, err := json.Marshal(env)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	// 1. Unsigned cancel_queued_prompt and insert_queued_prompt are rejected by ControlGuard.
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionCancelQueuedPrompt, json.RawMessage(`{"agent":"codex","session_id":"s1","queue_id":"qp-1"}`)); rpcErr == nil {
		t.Fatalf("expected unsigned cancel_queued_prompt to be rejected")
	}
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionInsertQueuedPrompt, json.RawMessage(`{"agent":"codex","session_id":"s1","queue_id":"qp-1"}`)); rpcErr == nil {
		t.Fatalf("expected unsigned insert_queued_prompt to be rejected")
	}

	// 2. Valid signed cancel_queued_prompt reaches SessionProvider.
	cancelEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "req-cq-1", protocol.ActionCancelQueuedPrompt, "nonce-cq-1", protocol.QueuedPromptActionRequest{
		Agent:     " codex ",
		SessionID: " s1 ",
		QueueID:   " qp-1 ",
	})
	respAny, rpcErr := tc.dispatch(ctx, protocol.ActionCancelQueuedPrompt, marshalEnv(cancelEnv))
	if rpcErr != nil {
		t.Fatalf("signed cancel_queued_prompt failed: %+v", rpcErr)
	}
	resp, ok := respAny.(*protocol.QueuedPromptActionResponse)
	if !ok || !resp.OK {
		t.Fatalf("unexpected cancel response: %#v", respAny)
	}
	mockSP.mu.Lock()
	if len(mockSP.cancels) != 1 || mockSP.cancels[0].AgentType != "codex" || mockSP.cancels[0].SessionID != "s1" || mockSP.cancels[0].QueueID != "qp-1" {
		t.Fatalf("unexpected cancel calls: %+v", mockSP.cancels)
	}
	mockSP.mu.Unlock()

	// 3. Valid signed insert_queued_prompt reaches SessionProvider.
	insertEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "req-iq-1", protocol.ActionInsertQueuedPrompt, "nonce-iq-1", protocol.QueuedPromptActionRequest{
		Agent:     "codex",
		SessionID: "s1",
		QueueID:   "qp-2",
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionInsertQueuedPrompt, marshalEnv(insertEnv)); rpcErr != nil {
		t.Fatalf("signed insert_queued_prompt failed: %+v", rpcErr)
	}
	mockSP.mu.Lock()
	if len(mockSP.inserts) != 1 || mockSP.inserts[0].QueueID != "qp-2" {
		t.Fatalf("unexpected insert calls: %+v", mockSP.inserts)
	}
	mockSP.mu.Unlock()

	// 4. Missing queue_id fails with ERR_BAD_REQUEST; disallowed CLI fails with ERR_PATH_FORBIDDEN.
	badReqEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "req-iq-bad", protocol.ActionInsertQueuedPrompt, "nonce-iq-bad", protocol.QueuedPromptActionRequest{
		Agent:     "codex",
		SessionID: "s1",
		QueueID:   "",
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionInsertQueuedPrompt, marshalEnv(badReqEnv)); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for empty queue_id, got %+v", rpcErr)
	}

	badCLIEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "req-cq-cli", protocol.ActionCancelQueuedPrompt, "nonce-cq-cli", protocol.QueuedPromptActionRequest{
		Agent:     "agy",
		SessionID: "s1",
		QueueID:   "qp-1",
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionCancelQueuedPrompt, marshalEnv(badCLIEnv)); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for disallowed CLI, got %+v", rpcErr)
	}

	// 5. Signed set_machine_mode(readonly) triggers PauseAllPromptQueues and blocks subsequent queue writes.
	roEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "req-ro-1", protocol.ActionSetMachineMode, "nonce-ro-1", map[string]string{
		"mode": config.ModeReadOnly,
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionSetMachineMode, marshalEnv(roEnv)); rpcErr != nil {
		t.Fatalf("set_machine_mode(readonly) failed: %+v", rpcErr)
	}
	mockSP.mu.Lock()
	pauseReasons := append([]string(nil), mockSP.pauseReasons...)
	mockSP.mu.Unlock()
	if len(pauseReasons) != 1 || pauseReasons[0] != "Machine switched to read-only mode" {
		t.Fatalf("expected PauseAllPromptQueues called on readonly switch, got %+v", pauseReasons)
	}

	roInsertEnv := signEnvelope(t, ownerPriv, cfg.MachineID, "req-iq-ro", protocol.ActionInsertQueuedPrompt, "nonce-iq-ro", protocol.QueuedPromptActionRequest{
		Agent:     "codex",
		SessionID: "s1",
		QueueID:   "qp-2",
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionInsertQueuedPrompt, marshalEnv(roInsertEnv)); rpcErr == nil || rpcErr.Code != protocol.ErrMachineReadOnly {
		t.Fatalf("expected ERR_MACHINE_READONLY in readonly mode, got %+v", rpcErr)
	}
}
