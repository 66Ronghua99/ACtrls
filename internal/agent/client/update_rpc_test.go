package client

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/files"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	"github.com/66Ronghua99/Hydra/internal/updater"
)

type stubSelfUpdater struct {
	eligible   bool
	reason     string
	applyFn    func(ctx context.Context, params updater.ApplyParams) (*updater.Result, error)
	applyCalls int
	lastParams updater.ApplyParams
}

func (s *stubSelfUpdater) Eligible() (bool, string) {
	return s.eligible, s.reason
}

func (s *stubSelfUpdater) Apply(ctx context.Context, params updater.ApplyParams) (*updater.Result, error) {
	s.applyCalls++
	s.lastParams = params
	if s.applyFn != nil {
		return s.applyFn(ctx, params)
	}
	return &updater.Result{
		Status:          "restarting",
		PreviousVersion: "v0.1.0",
		TargetVersion:   params.Version,
		BackupPath:      "/tmp/agent-server.bak",
	}, nil
}

func signUpdateEnvelope(t *testing.T, priv ed25519.PrivateKey, machineID, action, nonce string, payload any) json.RawMessage {
	t.Helper()
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	env := protocol.SignedWriteEnvelope{
		ReqID:     "req-" + nonce,
		MachineID: machineID,
		Action:    action,
		IssuedAt:  time.Now().Unix(),
		Nonce:     nonce,
		Payload:   rawPayload,
	}
	canon, err := protocol.CanonicalWriteBytes(env)
	if err != nil {
		t.Fatalf("CanonicalWriteBytes: %v", err)
	}
	env.OwnerSig = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, canon))
	out, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	return out
}

func TestSelfUpdateRPCSecurityAndErrorMapping(t *testing.T) {
	ctx := context.Background()
	ownerPub, ownerPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, otherPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, machinePriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}

	home := t.TempDir()
	auditPath := filepath.Join(home, "audit.jsonl")
	cfg := &config.Config{
		MachineID:    "m-update",
		MachineName:  "update-box",
		OwnerPubKey:  base64.StdEncoding.EncodeToString(ownerPub),
		Mode:         config.ModeControl,
		AllowedRoots: []string{home},
		EnabledCLIs:  []string{"codex"},
	}
	g, err := guard.New(cfg, auditPath)
	if err != nil {
		t.Fatal(err)
	}

	tc := NewTunnelClient(cfg, machinePriv, g, nil, nil, files.NewService(g, nil), nil)
	stub := &stubSelfUpdater{eligible: true}
	tc.SetUpdater(stub)

	validReq := protocol.SelfUpdateRequest{
		Channel:  "release",
		Version:  "v0.2.0",
		Commit:   "abcdef1234567890",
		AssetURL: "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-agent-darwin-arm64.tar.gz",
		SHA256:   strings.Repeat("a", 64),
	}

	// 1. Missing / unsigned envelope must fail.
	rawUnsigned, _ := json.Marshal(validReq)
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionSelfUpdate, rawUnsigned); rpcErr == nil || rpcErr.Code != protocol.ErrInvalidSignature {
		// Note: without signed envelope fields (machine_id mismatch or canonical error), rejected before Apply.
		if rpcErr == nil {
			t.Fatalf("expected unsigned self_update to be rejected")
		}
	}
	if stub.applyCalls != 0 {
		t.Fatalf("updater must not be called for unsigned request")
	}

	// 2. Wrong Owner key signature -> ERR_INVALID_SIGNATURE.
	badSigEnv := signUpdateEnvelope(t, otherPriv, cfg.MachineID, protocol.ActionSelfUpdate, "n-bad-sig", validReq)
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionSelfUpdate, badSigEnv); rpcErr == nil || rpcErr.Code != protocol.ErrInvalidSignature {
		t.Fatalf("expected ERR_INVALID_SIGNATURE, got %+v", rpcErr)
	}
	if stub.applyCalls != 0 {
		t.Fatalf("updater must not be called for invalid signature")
	}

	// 3. Valid Owner Ed25519-signed self_update succeeds and invokes updater.
	goodEnv := signUpdateEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionSelfUpdate, "n-good-1", validReq)
	respAny, rpcErr := tc.dispatch(ctx, protocol.ActionSelfUpdate, goodEnv)
	if rpcErr != nil {
		t.Fatalf("expected signed self_update to succeed, got %+v", rpcErr)
	}
	resp, ok := respAny.(*protocol.SelfUpdateResponse)
	if !ok {
		t.Fatalf("expected *protocol.SelfUpdateResponse, got %T", respAny)
	}
	if resp.Status != "restarting" || resp.PreviousVersion != "v0.1.0" || resp.TargetVersion != "v0.2.0" {
		t.Fatalf("unexpected SelfUpdateResponse: %+v", resp)
	}
	if stub.applyCalls != 1 || stub.lastParams.AssetURL != validReq.AssetURL || stub.lastParams.SHA256 != validReq.SHA256 {
		t.Fatalf("updater invoked with unexpected params: calls=%d params=%+v", stub.applyCalls, stub.lastParams)
	}

	// 4. Replaying the same signed envelope -> ERR_REPLAY_NONCE.
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionSelfUpdate, goodEnv); rpcErr == nil || rpcErr.Code != protocol.ErrReplayNonce {
		t.Fatalf("expected ERR_REPLAY_NONCE on replay, got %+v", rpcErr)
	}
	if stub.applyCalls != 1 {
		t.Fatalf("updater must not be called on replayed nonce")
	}

	// 5. Readonly kill-switch blocks self_update even with valid Owner signature.
	if err := g.SetMode(config.ModeReadOnly); err != nil {
		t.Fatal(err)
	}
	roEnv := signUpdateEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionSelfUpdate, "n-readonly", validReq)
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionSelfUpdate, roEnv); rpcErr == nil || rpcErr.Code != protocol.ErrMachineReadOnly {
		t.Fatalf("expected ERR_MACHINE_READONLY in readonly mode, got %+v", rpcErr)
	}
	if stub.applyCalls != 1 {
		t.Fatalf("updater must not be called in readonly mode")
	}

	// Restore control mode for error mapping and validation checks.
	if err := g.SetMode(config.ModeControl); err != nil {
		t.Fatal(err)
	}

	// 6. Missing required fields & invalid channel -> ERR_BAD_REQUEST.
	missingEnv := signUpdateEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionSelfUpdate, "n-missing", protocol.SelfUpdateRequest{
		Channel: "release",
		Version: "v0.2.0",
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionSelfUpdate, missingEnv); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for missing fields, got %+v", rpcErr)
	}

	badChanReq := validReq
	badChanReq.Channel = "nightly"
	badChanEnv := signUpdateEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionSelfUpdate, "n-badchan", badChanReq)
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionSelfUpdate, badChanEnv); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for invalid channel, got %+v", rpcErr)
	}

	// 7. Map ErrInProgress -> ERR_UPDATE_IN_PROGRESS.
	stub.applyFn = func(ctx context.Context, params updater.ApplyParams) (*updater.Result, error) {
		return nil, updater.ErrInProgress
	}
	inProgEnv := signUpdateEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionSelfUpdate, "n-inprog", validReq)
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionSelfUpdate, inProgEnv); rpcErr == nil || rpcErr.Code != protocol.ErrUpdateInProgress {
		t.Fatalf("expected ERR_UPDATE_IN_PROGRESS, got %+v", rpcErr)
	}

	// 8. Map ErrNotSupported -> ERR_UPDATE_NOT_SUPPORTED.
	stub.applyFn = func(ctx context.Context, params updater.ApplyParams) (*updater.Result, error) {
		return nil, fmt.Errorf("%w: LaunchAgent plist not found", updater.ErrNotSupported)
	}
	notSupEnv := signUpdateEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionSelfUpdate, "n-notsup", validReq)
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionSelfUpdate, notSupEnv); rpcErr == nil || rpcErr.Code != protocol.ErrUpdateNotSupported {
		t.Fatalf("expected ERR_UPDATE_NOT_SUPPORTED, got %+v", rpcErr)
	}

	// 9. Map generic updater failure -> ERR_INTERNAL.
	stub.applyFn = func(ctx context.Context, params updater.ApplyParams) (*updater.Result, error) {
		return nil, errors.New("sha256 mismatch")
	}
	failEnv := signUpdateEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionSelfUpdate, "n-fail", validReq)
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionSelfUpdate, failEnv); rpcErr == nil || rpcErr.Code != protocol.ErrInternal {
		t.Fatalf("expected ERR_INTERNAL, got %+v", rpcErr)
	}

	// 10. Nil updater -> ERR_UPDATE_NOT_SUPPORTED.
	tc.SetUpdater(nil)
	nilUpdEnv := signUpdateEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionSelfUpdate, "n-nilupd", validReq)
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionSelfUpdate, nilUpdEnv); rpcErr == nil || rpcErr.Code != protocol.ErrUpdateNotSupported {
		t.Fatalf("expected ERR_UPDATE_NOT_SUPPORTED when updater is nil, got %+v", rpcErr)
	}

	// 11. Verify audit.jsonl recorded self_update attempts and outcomes cleanly.
	f, err := os.Open(auditPath)
	if err != nil {
		t.Fatalf("open audit.jsonl: %v", err)
	}
	defer f.Close()
	var sawAccepted, sawOK, sawReadOnly, sawReplay bool
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var rec map[string]any
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatalf("corrupt audit JSONL: %v", err)
		}
		if rec["action"] != protocol.ActionSelfUpdate {
			continue
		}
		status, _ := rec["status"].(string)
		detail, _ := rec["detail"].(string)
		switch status {
		case "accepted":
			if strings.Contains(detail, "version=v0.2.0") && strings.Contains(detail, "sha256=") {
				sawAccepted = true
			}
		case "ok":
			if strings.Contains(detail, "target=v0.2.0") {
				sawOK = true
			}
		case "rejected":
			if detail == "machine_readonly" {
				sawReadOnly = true
			}
			if detail == "replay_nonce" {
				sawReplay = true
			}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan audit.jsonl: %v", err)
	}
	if !sawAccepted || !sawOK || !sawReadOnly || !sawReplay {
		t.Fatalf("missing expected self_update audit records: accepted=%v ok=%v readonly=%v replay=%v",
			sawAccepted, sawOK, sawReadOnly, sawReplay)
	}
}
