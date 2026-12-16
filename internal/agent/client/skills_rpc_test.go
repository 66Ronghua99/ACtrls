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
	"github.com/66Ronghua99/Hydra/internal/agent/skillsmgr"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func TestTunnelDispatchMachineSkillsSignedAndReadRPCs(t *testing.T) {
	ctx := context.Background()
	ownerPub, ownerPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, machinePriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}

	home := t.TempDir()
	cfg := &config.Config{
		MachineID:    "m-skills",
		MachineName:  "skills-box",
		OwnerPubKey:  base64.StdEncoding.EncodeToString(ownerPub),
		Mode:         config.ModeControl,
		AllowedRoots: []string{home},
		EnabledCLIs:  []string{"agy", "codex"},
	}
	g, err := guard.New(cfg, filepath.Join(home, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	sm := skillsmgr.NewManager(cfg, skillsmgr.Options{
		HomeDir:    home,
		ManagedDir: filepath.Join(home, ".actrl", "skills"),
		LookPath:   func(string) (string, error) { return "/usr/local/bin/actrl", nil },
	})
	tc := NewTunnelClient(cfg, machinePriv, g, nil, nil, files.NewService(g, nil), nil)
	tc.SetSkillsManager(sm)

	// 1. Unsigned sync_machine_skills must be rejected by ControlGuard.
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionSyncMachineSkills, json.RawMessage(`{"agents":["agy"]}`)); rpcErr == nil {
		t.Fatalf("expected unsigned sync_machine_skills to be rejected")
	}

	// 2. Read get_machine_skills_status succeeds unsigned and reports needs_update=true.
	stAny, rpcErr := tc.dispatch(ctx, protocol.ActionGetMachineSkillsStatus, json.RawMessage(`{}`))
	if rpcErr != nil {
		t.Fatalf("get_machine_skills_status failed: %v", rpcErr)
	}
	st0 := stAny.(*protocol.MachineSkillsStatusResponse)
	if !st0.NeedsUpdate || len(st0.Skills) != 3 {
		t.Fatalf("unexpected initial skills status: needs_update=%v skills=%d", st0.NeedsUpdate, len(st0.Skills))
	}

	// 3. Signed sync_machine_skills succeeds for agy + codex.
	syncEnv := signTestEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionSyncMachineSkills, protocol.SyncMachineSkillsRequest{
		Agents: []string{"agy", "codex"},
	})
	syncAny, rpcErr := tc.dispatch(ctx, protocol.ActionSyncMachineSkills, syncEnv)
	if rpcErr != nil {
		t.Fatalf("signed sync_machine_skills failed: %v", rpcErr)
	}
	st1 := syncAny.(*protocol.MachineSkillsStatusResponse)
	if st1.NeedsUpdate {
		t.Fatalf("expected needs_update=false after syncing enabled agents")
	}

	// 4. Signed sync with invalid agent name returns ERR_BAD_REQUEST.
	badRaw, _ := json.Marshal(protocol.SyncMachineSkillsRequest{Agents: []string{"../../evil"}})
	badParsed := protocol.SignedWriteEnvelope{
		ReqID:     "req-sync-bad",
		MachineID: cfg.MachineID,
		Action:    protocol.ActionSyncMachineSkills,
		IssuedAt:  1000,
		Nonce:     "nonce-sync-bad",
		Payload:   badRaw,
	}
	// Copy valid timestamp from helper envelope.
	var refEnv protocol.SignedWriteEnvelope
	_ = json.Unmarshal(syncEnv, &refEnv)
	badParsed.IssuedAt = refEnv.IssuedAt
	badCanon, err := protocol.CanonicalWriteBytes(badParsed)
	if err != nil {
		t.Fatal(err)
	}
	badParsed.OwnerSig = base64.StdEncoding.EncodeToString(ed25519.Sign(ownerPriv, badCanon))
	badEnv, _ := json.Marshal(badParsed)
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionSyncMachineSkills, badEnv); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for invalid agent, got %+v", rpcErr)
	}

	// 5. Readonly mode blocks uninstall_machine_skills even with valid signature.
	if err := g.SetMode(config.ModeReadOnly); err != nil {
		t.Fatal(err)
	}
	uninstEnv := signTestEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionUninstallMachineSkills, protocol.UninstallMachineSkillsRequest{
		Agents: []string{"agy", "codex"},
	})
	if _, rpcErr := tc.dispatch(ctx, protocol.ActionUninstallMachineSkills, uninstEnv); rpcErr == nil || rpcErr.Code != protocol.ErrMachineReadOnly {
		t.Fatalf("expected ERR_MACHINE_READONLY in readonly mode, got %+v", rpcErr)
	}

	// 6. Restore control mode and uninstall cleanly with a fresh nonce.
	if err := g.SetMode(config.ModeControl); err != nil {
		t.Fatal(err)
	}
	uninstEnv2 := signTestEnvelope(t, ownerPriv, cfg.MachineID, protocol.ActionUninstallMachineSkills, map[string]any{
		"agents": []string{"agy", "codex"},
	})
	// Note: signTestEnvelope uses deterministic nonce per action; bump nonce by signing custom envelope.
	var parsed protocol.SignedWriteEnvelope
	_ = json.Unmarshal(uninstEnv2, &parsed)
	parsed.Nonce = "nonce-uninstall-2"
	parsed.ReqID = "req-uninstall-2"
	canon, err := protocol.CanonicalWriteBytes(parsed)
	if err != nil {
		t.Fatal(err)
	}
	parsed.OwnerSig = base64.StdEncoding.EncodeToString(ed25519.Sign(ownerPriv, canon))
	raw2, _ := json.Marshal(parsed)

	uninstAny, rpcErr := tc.dispatch(ctx, protocol.ActionUninstallMachineSkills, raw2)
	if rpcErr != nil {
		t.Fatalf("signed uninstall_machine_skills failed: %v", rpcErr)
	}
	st2 := uninstAny.(*protocol.MachineSkillsStatusResponse)
	if !st2.NeedsUpdate {
		t.Fatalf("expected needs_update=true after uninstalling enabled agents")
	}
}
