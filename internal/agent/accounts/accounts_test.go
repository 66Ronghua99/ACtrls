package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func TestVaultPermissionsAutoImportBackfillAndSwitch(t *testing.T) {
	vaultDir := filepath.Join(t.TempDir(), "accounts")
	codexHome := t.TempDir()

	now := time.Now()
	jwtA1 := makeTestJWT(t, map[string]any{"email": "a@example.com", "exp": now.Add(time.Hour).Unix()})
	jwtA2 := makeTestJWT(t, map[string]any{"email": "a@example.com", "exp": now.Add(3 * time.Hour).Unix()})
	jwtB := makeTestJWT(t, map[string]any{"email": "b@example.com", "exp": now.Add(2 * time.Hour).Unix()})

	authA1, _ := json.Marshal(map[string]any{"tokens": map[string]any{"id_token": jwtA1, "refresh_token": "ref-A1"}})
	authA2, _ := json.Marshal(map[string]any{"tokens": map[string]any{"id_token": jwtA2, "refresh_token": "ref-A2-rotated"}})
	authB, _ := json.Marshal(map[string]any{"tokens": map[string]any{"id_token": jwtB, "refresh_token": "ref-B1"}})

	// Seed active Codex credential A1 before manager discovers it.
	if err := writeFileAtomic(filepath.Join(codexHome, "auth.json"), authA1, 0o600); err != nil {
		t.Fatalf("seed auth.json: %v", err)
	}

	var recycleCalls atomic.Int32
	var deferRecycle atomic.Bool

	drv := NewCodexDriver(CodexDriverOptions{CodexHome: codexHome})
	mgr := NewManager(ManagerOptions{
		MachineID: "mach-1",
		VaultDir:  vaultDir,
		Config: config.EffectiveAccountsConfig{
			Enabled:              true,
			AllowRemoteLogin:     true,
			KeepAliveIntervalSec: 3600,
			DefaultKeepAlive:     true,
		},
		Drivers: map[string]CLIDriver{
			CLICodex: drv,
		},
		RecycleIdle: func(_ context.Context, cli string) (bool, int) {
			recycleCalls.Add(1)
			if deferRecycle.Load() {
				return false, 2
			}
			return true, 0
		},
	})

	ctx := context.Background()
	listResp, err := mgr.List(ctx, CLICodex)
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(listResp.CLIs) != 1 || len(listResp.CLIs[0].Accounts) != 1 {
		t.Fatalf("expected 1 auto-imported account, got %+v", listResp)
	}
	accA := listResp.CLIs[0].Accounts[0]
	if !accA.Active || accA.Email != "a@example.com" {
		t.Fatalf("unexpected auto-imported account: %+v", accA)
	}

	// Verify 0700 dir and 0600 file permissions in vault.
	vInfo, err := os.Stat(vaultDir)
	if err != nil || vInfo.Mode().Perm() != 0o700 {
		t.Fatalf("expected vault dir 0700, got %v err=%v", vInfo.Mode().Perm(), err)
	}
	cInfo, err := os.Stat(filepath.Join(vaultDir, CLICodex, accA.AccountID, "credential.dat"))
	if err != nil || cInfo.Mode().Perm() != 0o600 {
		t.Fatalf("expected credential.dat 0600, got %v err=%v", cInfo.Mode().Perm(), err)
	}

	// Add account B directly into vault.
	accBID := "acc-b"
	if err := mgr.vault.SaveAccount(CLICodex, AccountMetadata{
		AccountID:        accBID,
		CLI:              CLICodex,
		Label:            "Work B",
		Email:            "b@example.com",
		StorageFormat:    StorageFormatFile,
		KeepAliveEnabled: true,
		Status:           StatusValid,
		CreatedAt:        now.Unix(),
		UpdatedAt:        now.Unix(),
	}, &CredentialPayload{Format: StorageFormatFile, Data: authB}); err != nil {
		t.Fatalf("save account B: %v", err)
	}

	// Simulate Codex CLI rotating refresh token in active auth.json (A1 -> A2) before switch!
	if err := writeFileAtomic(filepath.Join(codexHome, "auth.json"), authA2, 0o600); err != nil {
		t.Fatalf("rotate active auth.json: %v", err)
	}

	// Switch to B while active turns are running -> deferred notice!
	deferRecycle.Store(true)
	swResp, err := mgr.Switch(ctx, protocol.SwitchCLIAccountRequest{CLI: CLICodex, AccountID: accBID})
	if err != nil {
		t.Fatalf("Switch to B failed: %v", err)
	}
	if !swResp.OK || swResp.RuntimeRecycled || !swResp.DeferredUntilIdle || swResp.ActiveTurns != 2 || swResp.Notice == "" {
		t.Fatalf("expected deferred switch response, got %+v", swResp)
	}

	// Verify ActiveBackfill preserved rotated A2 in vault before switching to B.
	_, savedA, err := mgr.vault.LoadAccount(CLICodex, accA.AccountID)
	if err != nil || !strings.Contains(string(savedA.Data), "ref-A2-rotated") {
		t.Fatalf("ActiveBackfill did not preserve rotated token A2: err=%v", err)
	}

	// Switch back to A while idle -> RuntimeRecycled=true and active file has A2!
	deferRecycle.Store(false)
	swBack, err := mgr.Switch(ctx, protocol.SwitchCLIAccountRequest{CLI: CLICodex, AccountID: accA.AccountID})
	if err != nil {
		t.Fatalf("Switch back to A failed: %v", err)
	}
	if !swBack.RuntimeRecycled || swBack.DeferredUntilIdle {
		t.Fatalf("expected RuntimeRecycled=true, got %+v", swBack)
	}
	activeBytes, _ := os.ReadFile(filepath.Join(codexHome, "auth.json"))
	if !strings.Contains(string(activeBytes), "ref-A2-rotated") {
		t.Fatalf("expected active auth.json to contain backfilled A2 token")
	}

	// Update label & keepalive_enabled.
	newLabel := "Personal A"
	kaFalse := false
	updResp, err := mgr.Update(ctx, protocol.UpdateCLIAccountRequest{
		CLI:              CLICodex,
		AccountID:        accA.AccountID,
		Label:            &newLabel,
		KeepAliveEnabled: &kaFalse,
	})
	if err != nil || updResp.Account.Label != newLabel || updResp.Account.KeepAliveEnabled {
		t.Fatalf("Update failed: resp=%+v err=%v", updResp, err)
	}

	// Delete active without Force must fail; with Force succeeds and clears active file.
	if _, err := mgr.Delete(ctx, protocol.DeleteCLIAccountRequest{CLI: CLICodex, AccountID: accA.AccountID}); !errors.Is(err, ErrActiveAccountDelete) {
		t.Fatalf("expected ErrActiveAccountDelete, got %v", err)
	}
	if _, err := mgr.Delete(ctx, protocol.DeleteCLIAccountRequest{CLI: CLICodex, AccountID: accA.AccountID, Force: true}); err != nil {
		t.Fatalf("Delete with Force failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(codexHome, "auth.json")); !os.IsNotExist(err) {
		t.Fatalf("expected active auth.json cleared on forced delete")
	}
}

func TestMacOSKeychainActiveTurnDeferralAndSerializedRestore(t *testing.T) {
	vaultDir := filepath.Join(t.TempDir(), "accounts")
	home := t.TempDir()
	binDir := t.TempDir()
	mockAgy := filepath.Join(binDir, "agy")

	script := `#!/bin/sh
if [ "$1" = "login" ] && [ "$2" = "--status" ]; then
  echo "Logged in"
  exit 0
fi
if [ "$1" = "usage" ] && [ "$2" = "--json" ]; then
  echo '{"command":{"data":{"groups":[{"name":"Pro","buckets":[{"id":"5h","name":"5h","window":"5h","remaining_fraction":0.75}]}]}}}'
  exit 0
fi
exit 1
`
	if err := os.WriteFile(mockAgy, []byte(script), 0o755); err != nil {
		t.Fatalf("write mock agy: %v", err)
	}

	kc := newMockKeychainStore()
	backend := NewMacOSKeychainAgyBackend(home, kc)
	drv := NewAgyDriver(AgyDriverOptions{
		Binary:  mockAgy,
		Backend: backend,
	})

	tokA := []byte(`{"id_token_email":"active-mac@example.com","token":{"access_token":"mac-active-secret"}}`)
	tokB := []byte(`{"id_token_email":"standby-mac@example.com","token":{"access_token":"mac-standby-secret"}}`)
	if err := backend.WriteActive(context.Background(), CredentialPayload{Format: StorageFormatUnified, Data: tokA}); err != nil {
		t.Fatalf("seed keychain A: %v", err)
	}

	var activeTurns atomic.Bool
	activeTurns.Store(true)

	mgr := NewManager(ManagerOptions{
		MachineID: "mac-1",
		VaultDir:  vaultDir,
		Config: config.EffectiveAccountsConfig{
			Enabled:              true,
			AllowRemoteLogin:     true,
			KeepAliveIntervalSec: 0,
			DefaultKeepAlive:     true,
		},
		Drivers: map[string]CLIDriver{
			CLIAgy: drv,
		},
		HasActiveTurns: func(cli string) bool {
			return cli == CLIAgy && activeTurns.Load()
		},
	})

	ctx := context.Background()
	listResp, err := mgr.List(ctx, CLIAgy)
	if err != nil || len(listResp.CLIs[0].Accounts) != 1 {
		t.Fatalf("List agy failed: %+v err=%v", listResp, err)
	}

	// Add standby account B.
	if err := mgr.vault.SaveAccount(CLIAgy, AccountMetadata{
		AccountID:        "acc-standby",
		CLI:              CLIAgy,
		Label:            "Standby",
		Email:            "standby-mac@example.com",
		StorageFormat:    StorageFormatUnified,
		KeepAliveEnabled: true,
		Status:           StatusUnknown,
		CreatedAt:        time.Now().Unix(),
		UpdatedAt:        time.Now().Unix(),
	}, &CredentialPayload{Format: StorageFormatUnified, Data: tokB}); err != nil {
		t.Fatalf("save standby account: %v", err)
	}

	// Refresh standby while agy has active turns -> MUST defer and leave active Keychain untouched!
	ref1, err := mgr.Refresh(ctx, protocol.RefreshCLIAccountRequest{CLI: CLIAgy, AccountID: "acc-standby"})
	if err != nil {
		t.Fatalf("Refresh while busy failed: %v", err)
	}
	var standby1 protocol.CLIAccountSummary
	for _, a := range ref1.Accounts {
		if a.AccountID == "acc-standby" {
			standby1 = a
		}
	}
	if !strings.Contains(strings.ToLower(standby1.StatusMessage), "deferred") {
		t.Fatalf("expected deferred status message while busy, got %+v", standby1)
	}
	curKC, ok, _ := kc.Read(ctx, agyKeychainService, agyKeychainUnifiedAccount)
	if !ok || string(curKC) != string(tokA) {
		t.Fatalf("active keychain must remain tokA while busy")
	}

	// Now mark agy idle -> Refresh standby swaps temporarily, fetches quota, and restores tokA!
	activeTurns.Store(false)
	ref2, err := mgr.Refresh(ctx, protocol.RefreshCLIAccountRequest{CLI: CLIAgy, AccountID: "acc-standby"})
	if err != nil {
		t.Fatalf("Refresh while idle failed: %v", err)
	}
	var standby2 protocol.CLIAccountSummary
	for _, a := range ref2.Accounts {
		if a.AccountID == "acc-standby" {
			standby2 = a
		}
	}
	if standby2.Status != StatusValid || standby2.Quota == nil || len(standby2.Quota.Groups) != 1 {
		t.Fatalf("expected valid standby with quota after idle refresh, got %+v", standby2)
	}
	curKC2, ok, _ := kc.Read(ctx, agyKeychainService, agyKeychainUnifiedAccount)
	if !ok || string(curKC2) != string(tokA) {
		t.Fatalf("active keychain must be restored to tokA after probing standby, got %q", string(curKC2))
	}
}

func TestKeepAliveBackgroundSchedulerAndCleanStop(t *testing.T) {
	vaultDir := filepath.Join(t.TempDir(), "accounts")
	codexHome := t.TempDir()
	binDir := t.TempDir()
	mockBin := filepath.Join(binDir, "codex")

	var probeCount atomic.Int32
	markerFile := filepath.Join(t.TempDir(), "probes.log")
	script := `#!/bin/sh
echo "probe" >> "` + markerFile + `"
echo "Logged in"
exit 0
`
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write mock codex: %v", err)
	}

	authA, _ := json.Marshal(map[string]any{"tokens": map[string]any{"access_token": "tok-ka"}})
	_ = writeFileAtomic(filepath.Join(codexHome, "auth.json"), authA, 0o600)

	var evMu sync.Mutex
	var events []string
	mgr := NewManager(ManagerOptions{
		MachineID: "mach-ka",
		VaultDir:  vaultDir,
		Config: config.EffectiveAccountsConfig{
			Enabled:              true,
			AllowRemoteLogin:     true,
			KeepAliveIntervalSec: 1,
			DefaultKeepAlive:     true,
		},
		Drivers: map[string]CLIDriver{
			CLICodex: NewCodexDriver(CodexDriverOptions{Binary: mockBin, CodexHome: codexHome}),
		},
		KeepAliveTick: 40 * time.Millisecond,
		EmitEvent: func(_ context.Context, action string, _ any) error {
			evMu.Lock()
			events = append(events, action)
			evMu.Unlock()
			probeCount.Add(1)
			return nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if probeCount.Load() > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	mgr.Stop()

	if probeCount.Load() == 0 {
		t.Fatalf("expected background keep-alive loop to run at least once")
	}
}
