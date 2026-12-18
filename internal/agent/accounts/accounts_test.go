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

type fakeSharedDriver struct {
	cli          string
	shared       bool
	mu           sync.Mutex
	active       *CredentialPayload
	probeFn      func(ctx context.Context, payload CredentialPayload, isActive bool) (*ProbeResult, error)
	startLoginFn func(ctx context.Context, opts LoginStartOptions) (*RunningLogin, error)
	readCalls    atomic.Int32
	writeCalls   atomic.Int32
	clearCalls   atomic.Int32
	probeCalls   atomic.Int32
}

func (f *fakeSharedDriver) CLI() string             { return f.cli }
func (f *fakeSharedDriver) Supported() bool         { return true }
func (f *fakeSharedDriver) StorageBackend() string  { return BackendMacOSKeychain }
func (f *fakeSharedDriver) SharedActiveStore() bool { return f.shared }
func (f *fakeSharedDriver) Warning(context.Context) string {
	return ""
}
func (f *fakeSharedDriver) ReadActive(context.Context) (*CredentialPayload, error) {
	f.readCalls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.active == nil {
		return nil, nil
	}
	cp := CredentialPayload{Format: f.active.Format, Data: append([]byte(nil), f.active.Data...)}
	return &cp, nil
}
func (f *fakeSharedDriver) WriteActive(_ context.Context, payload CredentialPayload) error {
	f.writeCalls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := CredentialPayload{Format: payload.Format, Data: append([]byte(nil), payload.Data...)}
	f.active = &cp
	return nil
}
func (f *fakeSharedDriver) ClearActive(context.Context) error {
	f.clearCalls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.active = nil
	return nil
}
func (f *fakeSharedDriver) ExtractMetadata(payload CredentialPayload) ExtractedMeta {
	var raw map[string]any
	_ = json.Unmarshal(payload.Data, &raw)
	email, _ := raw["email"].(string)
	return ExtractedMeta{Email: email, Status: StatusValid}
}
func (f *fakeSharedDriver) ProbeAndRefresh(ctx context.Context, payload CredentialPayload, isActive bool) (*ProbeResult, error) {
	f.probeCalls.Add(1)
	if f.probeFn != nil {
		return f.probeFn(ctx, payload, isActive)
	}
	return &ProbeResult{Status: StatusValid, CredentialsValid: true}, nil
}
func (f *fakeSharedDriver) StartLogin(ctx context.Context, opts LoginStartOptions) (*RunningLogin, error) {
	if f.startLoginFn != nil {
		return f.startLoginFn(ctx, opts)
	}
	return nil, errors.New("not implemented")
}

func TestMacOSKeychainRefreshPreservesRotatedActiveAndClearsWhenNoneActive(t *testing.T) {
	vaultDir := filepath.Join(t.TempDir(), "accounts")
	home := t.TempDir()
	kc := newMockKeychainStore()
	backend := NewMacOSKeychainAgyBackend(home, kc)

	tokA1 := []byte(`{"id_token_email":"active@example.com","token":{"access_token":"tok-A1-old"}}`)
	tokA2 := []byte(`{"id_token_email":"active@example.com","token":{"access_token":"tok-A2-rotated"}}`)
	tokB := []byte(`{"id_token_email":"standby@example.com","token":{"access_token":"tok-B-standby"}}`)

	// Custom driver wrapping real MacOSKeychainAgyBackend that rotates active token during probe.
	baseDrv := NewAgyDriver(AgyDriverOptions{Backend: backend})
	drv := &fakeSharedDriver{
		cli:    CLIAgy,
		shared: true,
		probeFn: func(ctx context.Context, payload CredentialPayload, isActive bool) (*ProbeResult, error) {
			if isActive && strings.Contains(string(payload.Data), "tok-A1-old") {
				// Simulate agy rotating active token inside macOS Keychain during probe.
				if err := backend.WriteActive(ctx, CredentialPayload{Format: StorageFormatUnified, Data: tokA2}); err != nil {
					return nil, err
				}
				return &ProbeResult{
					Status:           StatusValid,
					CredentialsValid: true,
					UpdatedPayload:   &CredentialPayload{Format: StorageFormatUnified, Data: tokA2},
				}, nil
			}
			return &ProbeResult{Status: StatusValid, CredentialsValid: true}, nil
		},
	}
	// Delegate ReadActive/WriteActive/ClearActive/ExtractMetadata directly to real MacOSKeychainAgyBackend.
	kcDriver := &keychainBackedDriver{
		AgyDriver: baseDrv,
		probeFn:   drv.probeFn,
	}

	ctx := context.Background()
	if err := backend.WriteActive(ctx, CredentialPayload{Format: StorageFormatUnified, Data: tokA1}); err != nil {
		t.Fatalf("seed keychain A1: %v", err)
	}

	mgr := NewManager(ManagerOptions{
		MachineID: "mac-rotate",
		VaultDir:  vaultDir,
		Config: config.EffectiveAccountsConfig{
			Enabled:              true,
			AllowRemoteLogin:     true,
			KeepAliveIntervalSec: 0,
			DefaultKeepAlive:     true,
		},
		Drivers: map[string]CLIDriver{CLIAgy: kcDriver},
	})

	// Discover active account A1 and add standby account B (with an ID sorting after A so A probes first).
	listResp, err := mgr.List(ctx, CLIAgy)
	if err != nil || len(listResp.CLIs[0].Accounts) != 1 {
		t.Fatalf("List failed: %+v err=%v", listResp, err)
	}
	activeID := listResp.CLIs[0].Accounts[0].AccountID

	if err := mgr.vault.SaveAccount(CLIAgy, AccountMetadata{
		AccountID:        "zzz-standby",
		CLI:              CLIAgy,
		Label:            "Standby",
		Email:            "standby@example.com",
		StorageFormat:    StorageFormatUnified,
		KeepAliveEnabled: true,
		Status:           StatusUnknown,
		CreatedAt:        time.Now().Unix(),
		UpdatedAt:        time.Now().Unix(),
	}, &CredentialPayload{Format: StorageFormatUnified, Data: tokB}); err != nil {
		t.Fatalf("save standby: %v", err)
	}

	// Scenario 1: Refresh all accounts — active A rotates A1->A2, then standby B probes.
	// Keychain MUST end up with tokA2 (not stale tokA1).
	if _, err := mgr.Refresh(ctx, protocol.RefreshCLIAccountRequest{CLI: CLIAgy}); err != nil {
		t.Fatalf("Refresh all failed: %v", err)
	}
	gotKC, ok, err := kc.Read(ctx, agyKeychainService, agyKeychainUnifiedAccount)
	if err != nil || !ok || string(gotKC) != string(tokA2) {
		t.Fatalf("expected keychain to preserve rotated tokA2, got ok=%v data=%q err=%v", ok, string(gotKC), err)
	}
	_, savedA, err := mgr.vault.LoadAccount(CLIAgy, activeID)
	if err != nil || string(savedA.Data) != string(tokA2) {
		t.Fatalf("expected vault active account to hold tokA2, got %q err=%v", string(savedA.Data), err)
	}

	// Also verify runKeepAlivePass preserves a further rotation (tokA2 -> tokA3) across standby probe.
	tokA3 := []byte(`{"id_token_email":"active@example.com","token":{"access_token":"tok-A3-keepalive"}}`)
	kcDriver.probeFn = func(ctx context.Context, payload CredentialPayload, isActive bool) (*ProbeResult, error) {
		if isActive && strings.Contains(string(payload.Data), "tok-A2-rotated") {
			if err := backend.WriteActive(ctx, CredentialPayload{Format: StorageFormatUnified, Data: tokA3}); err != nil {
				return nil, err
			}
			return &ProbeResult{
				Status:           StatusValid,
				CredentialsValid: true,
				UpdatedPayload:   &CredentialPayload{Format: StorageFormatUnified, Data: tokA3},
			}, nil
		}
		return &ProbeResult{Status: StatusValid, CredentialsValid: true}, nil
	}
	mgr.runKeepAlivePass(ctx)
	gotKC2, ok, err := kc.Read(ctx, agyKeychainService, agyKeychainUnifiedAccount)
	if err != nil || !ok || string(gotKC2) != string(tokA3) {
		t.Fatalf("expected keep-alive pass to preserve rotated tokA3, got ok=%v data=%q err=%v", ok, string(gotKC2), err)
	}

	// Scenario 2: No active account beforehand (Keychain empty). Probing standby B MUST clear Keychain afterward.
	if _, err := mgr.Delete(ctx, protocol.DeleteCLIAccountRequest{CLI: CLIAgy, AccountID: activeID, Force: true}); err != nil {
		t.Fatalf("delete active account: %v", err)
	}
	if _, ok, _ := kc.Read(ctx, agyKeychainService, agyKeychainUnifiedAccount); ok {
		t.Fatalf("expected empty keychain after forced delete")
	}
	if _, err := mgr.Refresh(ctx, protocol.RefreshCLIAccountRequest{CLI: CLIAgy, AccountID: "zzz-standby"}); err != nil {
		t.Fatalf("refresh standby with no active account failed: %v", err)
	}
	if data, ok, _ := kc.Read(ctx, agyKeychainService, agyKeychainUnifiedAccount); ok {
		t.Fatalf("expected keychain cleared after probing standby with no prior active account, got %q", string(data))
	}
}

type keychainBackedDriver struct {
	*AgyDriver
	probeFn func(ctx context.Context, payload CredentialPayload, isActive bool) (*ProbeResult, error)
}

func (k *keychainBackedDriver) ProbeAndRefresh(ctx context.Context, payload CredentialPayload, isActive bool) (*ProbeResult, error) {
	return k.probeFn(ctx, payload, isActive)
}

func TestSharedKeychainAtomicSerializationDuringLogin(t *testing.T) {
	vaultDir := filepath.Join(t.TempDir(), "accounts")
	tokA := []byte(`{"email":"a@example.com","token":"tok-A"}`)
	tokB := []byte(`{"email":"b@example.com","token":"tok-B"}`)

	loginDone := make(chan LoginResult, 1)
	drv := &fakeSharedDriver{
		cli:    CLIAgy,
		shared: true,
		active: &CredentialPayload{Format: StorageFormatUnified, Data: tokA},
		startLoginFn: func(_ context.Context, _ LoginStartOptions) (*RunningLogin, error) {
			return &RunningLogin{
				Mode:           LoginModeURLCode,
				NeedsCodeInput: true,
				Cancel: func() {
					select {
					case loginDone <- LoginResult{State: LoginStateCancelled, Message: "cancelled"}:
					default:
					}
				},
				Done: loginDone,
			}, nil
		},
	}

	mgr := NewManager(ManagerOptions{
		MachineID: "mac-serial",
		VaultDir:  vaultDir,
		Config: config.EffectiveAccountsConfig{
			Enabled:          true,
			AllowRemoteLogin: true,
			DefaultKeepAlive: true,
		},
		Drivers: map[string]CLIDriver{CLIAgy: drv},
	})
	defer mgr.Stop()

	ctx := context.Background()
	listResp, err := mgr.List(ctx, CLIAgy)
	if err != nil || len(listResp.CLIs[0].Accounts) != 1 {
		t.Fatalf("List failed: %+v err=%v", listResp, err)
	}
	activeID := listResp.CLIs[0].Accounts[0].AccountID

	if err := mgr.vault.SaveAccount(CLIAgy, AccountMetadata{
		AccountID:        "acc-b",
		CLI:              CLIAgy,
		Label:            "B",
		Email:            "b@example.com",
		StorageFormat:    StorageFormatUnified,
		KeepAliveEnabled: true,
		Status:           StatusValid,
		CreatedAt:        time.Now().Unix(),
		UpdatedAt:        time.Now().Unix(),
	}, &CredentialPayload{Format: StorageFormatUnified, Data: tokB}); err != nil {
		t.Fatalf("save B: %v", err)
	}

	startResp, err := mgr.StartLogin(ctx, protocol.StartCLILoginRequest{CLI: CLIAgy, Label: "New"})
	if err != nil {
		t.Fatalf("StartLogin failed: %v", err)
	}

	// While login is active on shared Keychain: Switch, Refresh, Delete(active, Force=true) must all fail with ErrConflict.
	if _, err := mgr.Switch(ctx, protocol.SwitchCLIAccountRequest{CLI: CLIAgy, AccountID: "acc-b"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict from Switch during login, got %v", err)
	}
	if _, err := mgr.Refresh(ctx, protocol.RefreshCLIAccountRequest{CLI: CLIAgy}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict from Refresh during login, got %v", err)
	}
	if _, err := mgr.Delete(ctx, protocol.DeleteCLIAccountRequest{CLI: CLIAgy, AccountID: activeID, Force: true}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict from Delete(active) during login, got %v", err)
	}

	// Keep-alive pass must skip shared Keychain CLI while login is active.
	probesBefore := drv.probeCalls.Load()
	mgr.runKeepAlivePass(ctx)
	if drv.probeCalls.Load() != probesBefore {
		t.Fatalf("expected runKeepAlivePass to skip CLI during active login")
	}

	// Cancel login and wait for cleanup.
	if _, err := mgr.CancelLogin(ctx, protocol.CancelCLILoginRequest{FlowID: startResp.Flow.FlowID}); err != nil {
		t.Fatalf("CancelLogin failed: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !mgr.hasActiveLoginForCLI(CLIAgy) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if mgr.hasActiveLoginForCLI(CLIAgy) {
		t.Fatalf("expected activeFlowByCLI cleared after cancelled login finishes")
	}
	if drv.clearCalls.Load() != 0 {
		t.Fatalf("active keychain should not have been cleared by blocked Delete")
	}
}

func TestCancelLoginAndStopRaceSafety(t *testing.T) {
	t.Run("CancelDuringStartLoginPreventsSubprocessLeakAndRestoresKeychain", func(t *testing.T) {
		vaultDir := filepath.Join(t.TempDir(), "accounts")
		tokA := []byte(`{"email":"a@example.com","token":"tok-A"}`)

		enteredStart := make(chan struct{})
		releaseStart := make(chan struct{})
		var cancelCalled atomic.Int32

		drv := &fakeSharedDriver{
			cli:    CLIAgy,
			shared: true,
			active: &CredentialPayload{Format: StorageFormatUnified, Data: tokA},
			startLoginFn: func(_ context.Context, _ LoginStartOptions) (*RunningLogin, error) {
				close(enteredStart)
				<-releaseStart
				// Simulate subprocess modifying Keychain before being cancelled.
				drvDone := make(chan LoginResult, 1)
				return &RunningLogin{
					Mode:           LoginModeURLCode,
					NeedsCodeInput: true,
					Cancel: func() {
						cancelCalled.Add(1)
						select {
						case drvDone <- LoginResult{State: LoginStateCancelled, Message: "cancelled"}:
						default:
						}
					},
					Done: drvDone,
				}, nil
			},
		}

		mgr := NewManager(ManagerOptions{
			MachineID: "mac-race-1",
			VaultDir:  vaultDir,
			Config: config.EffectiveAccountsConfig{
				Enabled:          true,
				AllowRemoteLogin: true,
			},
			Drivers: map[string]CLIDriver{CLIAgy: drv},
		})
		defer mgr.Stop()

		startErrCh := make(chan error, 1)
		go func() {
			_, err := mgr.StartLogin(context.Background(), protocol.StartCLILoginRequest{CLI: CLIAgy, Label: "Race"})
			startErrCh <- err
		}()

		<-enteredStart

		// Grab the flowID registered before drv.StartLogin returned and cancel it.
		mgr.flowMu.Lock()
		flowID := mgr.activeFlowByCLI[CLIAgy]
		mgr.flowMu.Unlock()
		if flowID == "" {
			t.Fatalf("expected activeFlowByCLI to be registered before drv.StartLogin")
		}

		cancelResp, err := mgr.CancelLogin(context.Background(), protocol.CancelCLILoginRequest{FlowID: flowID})
		if err != nil || cancelResp.Flow.State != LoginStateCancelled {
			t.Fatalf("CancelLogin failed: resp=%+v err=%v", cancelResp, err)
		}

		// Now let drv.StartLogin return; StartLogin must cancel the subprocess, drain Done, restore Keychain, and return ErrConflict.
		close(releaseStart)
		startErr := <-startErrCh
		if !errors.Is(startErr, ErrConflict) {
			t.Fatalf("expected ErrConflict from cancelled StartLogin, got %v", startErr)
		}
		if cancelCalled.Load() != 1 {
			t.Fatalf("expected running.Cancel called once to prevent subprocess leak, got %d", cancelCalled.Load())
		}
		if mgr.hasActiveLoginForCLI(CLIAgy) {
			t.Fatalf("expected activeFlowByCLI cleared after cancelled StartLogin")
		}
		active, _ := drv.ReadActive(context.Background())
		if active == nil || string(active.Data) != string(tokA) {
			t.Fatalf("expected Keychain restored to tokA, got %+v", active)
		}
	})

	t.Run("CancelRacingWithSucceededCompletionNeverActivates", func(t *testing.T) {
		vaultDir := filepath.Join(t.TempDir(), "accounts")
		tokA := []byte(`{"email":"a@example.com","token":"tok-A"}`)
		tokNew := []byte(`{"email":"new@example.com","token":"tok-NEW"}`)

		doneCh := make(chan LoginResult, 1)
		drv := &fakeSharedDriver{
			cli:    CLIAgy,
			shared: true,
			active: &CredentialPayload{Format: StorageFormatUnified, Data: tokA},
			startLoginFn: func(_ context.Context, _ LoginStartOptions) (*RunningLogin, error) {
				return &RunningLogin{
					Mode:           LoginModeURLCode,
					NeedsCodeInput: true,
					Cancel:         func() {},
					Done:           doneCh,
				}, nil
			},
		}

		mgr := NewManager(ManagerOptions{
			MachineID: "mac-race-2",
			VaultDir:  vaultDir,
			Config: config.EffectiveAccountsConfig{
				Enabled:          true,
				AllowRemoteLogin: true,
			},
			Drivers: map[string]CLIDriver{CLIAgy: drv},
		})
		defer mgr.Stop()

		ctx := context.Background()
		listBefore, err := mgr.List(ctx, CLIAgy)
		if err != nil || len(listBefore.CLIs[0].Accounts) != 1 {
			t.Fatalf("initial List failed: %+v err=%v", listBefore, err)
		}
		origActiveID := listBefore.CLIs[0].ActiveAccountID

		startResp, err := mgr.StartLogin(ctx, protocol.StartCLILoginRequest{
			CLI:               CLIAgy,
			Label:             "New",
			ActivateOnSuccess: true,
		})
		if err != nil {
			t.Fatalf("StartLogin failed: %v", err)
		}

		// Cancel first, then emit LoginStateSucceeded on Done (simulating race where process exited right as CancelLogin ran).
		if _, err := mgr.CancelLogin(ctx, protocol.CancelCLILoginRequest{FlowID: startResp.Flow.FlowID}); err != nil {
			t.Fatalf("CancelLogin failed: %v", err)
		}
		_ = drv.WriteActive(ctx, CredentialPayload{Format: StorageFormatUnified, Data: tokNew})
		doneCh <- LoginResult{
			State:   LoginStateSucceeded,
			Payload: &CredentialPayload{Format: StorageFormatUnified, Data: tokNew},
			Message: "succeeded",
		}

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if !mgr.hasActiveLoginForCLI(CLIAgy) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		st, err := mgr.GetLoginStatus(ctx, protocol.GetCLILoginStatusRequest{FlowID: startResp.Flow.FlowID})
		if err != nil || st.Flow.State != LoginStateCancelled {
			t.Fatalf("expected terminal state cancelled (never overwritten to succeeded), got %+v err=%v", st, err)
		}
		state, _ := mgr.vault.LoadState(CLIAgy)
		if state.ActiveAccountID != origActiveID {
			t.Fatalf("cancelled login must not activate new account: active=%q want=%q", state.ActiveAccountID, origActiveID)
		}
		active, _ := drv.ReadActive(ctx)
		if active == nil || string(active.Data) != string(tokA) {
			t.Fatalf("expected Keychain restored to tokA after cancelled login, got %+v", active)
		}
	})

	t.Run("StopDuringStartLoginHasNoWaitGroupPanicOrLeak", func(t *testing.T) {
		vaultDir := filepath.Join(t.TempDir(), "accounts")
		enteredStart := make(chan struct{})
		releaseStart := make(chan struct{})
		var cancelCalled atomic.Int32

		drv := &fakeSharedDriver{
			cli:    CLICodex,
			shared: false,
			startLoginFn: func(_ context.Context, _ LoginStartOptions) (*RunningLogin, error) {
				close(enteredStart)
				<-releaseStart
				doneCh := make(chan LoginResult, 1)
				return &RunningLogin{
					Mode: LoginModeDeviceAuth,
					Cancel: func() {
						cancelCalled.Add(1)
						select {
						case doneCh <- LoginResult{State: LoginStateCancelled}:
						default:
						}
					},
					Done: doneCh,
				}, nil
			},
		}

		mgr := NewManager(ManagerOptions{
			MachineID: "mach-stop-race",
			VaultDir:  vaultDir,
			Config: config.EffectiveAccountsConfig{
				Enabled:          true,
				AllowRemoteLogin: true,
			},
			Drivers: map[string]CLIDriver{CLICodex: drv},
		})

		startErrCh := make(chan error, 1)
		go func() {
			_, err := mgr.StartLogin(context.Background(), protocol.StartCLILoginRequest{CLI: CLICodex})
			startErrCh <- err
		}()

		<-enteredStart
		mgr.Stop()
		close(releaseStart)

		if err := <-startErrCh; !errors.Is(err, ErrDisabled) {
			t.Fatalf("expected ErrDisabled after Stop(), got %v", err)
		}
		if cancelCalled.Load() != 1 {
			t.Fatalf("expected subprocess cancelled after Stop(), got %d", cancelCalled.Load())
		}
		// Subsequent StartLogin after Stop must be rejected immediately.
		if _, err := mgr.StartLogin(context.Background(), protocol.StartCLILoginRequest{CLI: CLICodex}); !errors.Is(err, ErrDisabled) {
			t.Fatalf("expected ErrDisabled for StartLogin after Stop(), got %v", err)
		}
	})
}

func TestManagerAllowlistAndReadOnlyGuards(t *testing.T) {
	vaultDir := filepath.Join(t.TempDir(), "accounts")
	codexDrv := &fakeSharedDriver{
		cli:    CLICodex,
		shared: false,
		active: &CredentialPayload{Format: StorageFormatFile, Data: []byte(`{"email":"codex@example.com"}`)},
	}
	agyDrv := &fakeSharedDriver{
		cli:    CLIAgy,
		shared: true,
		active: &CredentialPayload{Format: StorageFormatUnified, Data: []byte(`{"email":"agy@example.com"}`)},
	}

	var readOnly atomic.Bool
	var evMu sync.Mutex
	var emittedCLIs []string

	mgr := NewManager(ManagerOptions{
		MachineID: "mach-guard",
		VaultDir:  vaultDir,
		Config: config.EffectiveAccountsConfig{
			Enabled:              true,
			AllowRemoteLogin:     true,
			KeepAliveIntervalSec: 3600,
			DefaultKeepAlive:     true,
		},
		Drivers: map[string]CLIDriver{
			CLICodex: codexDrv,
			CLIAgy:   agyDrv,
		},
		IsCLIAllowed: func(cli string) bool {
			return cli == CLICodex
		},
		IsReadOnly: func() bool {
			return readOnly.Load()
		},
		EmitEvent: func(_ context.Context, _ string, payload any) error {
			if ev, ok := payload.(protocol.CLIAccountUpdatedEvent); ok {
				evMu.Lock()
				emittedCLIs = append(emittedCLIs, ev.CLI)
				evMu.Unlock()
			}
			return nil
		},
	})

	ctx := context.Background()

	// List("") must only sync/return codex and NEVER touch disabled agy.
	listResp, err := mgr.List(ctx, "")
	if err != nil {
		t.Fatalf("List('') failed: %v", err)
	}
	if len(listResp.CLIs) != 1 || listResp.CLIs[0].CLI != CLICodex {
		t.Fatalf("expected only allowed CLI codex, got %+v", listResp.CLIs)
	}
	if agyDrv.readCalls.Load() != 0 {
		t.Fatalf("disabled agy driver must never be read, got %d reads", agyDrv.readCalls.Load())
	}
	if _, err := os.Stat(filepath.Join(vaultDir, CLIAgy)); !os.IsNotExist(err) {
		t.Fatalf("disabled agy must not create vault files")
	}

	// Explicit List("agy") must fail with ErrUnsupportedCLI.
	if _, err := mgr.List(ctx, CLIAgy); !errors.Is(err, ErrUnsupportedCLI) {
		t.Fatalf("expected ErrUnsupportedCLI for disabled agy, got %v", err)
	}

	// Keep-alive in normal mode probes only codex, never agy.
	mgr.runKeepAlivePass(ctx)
	if codexDrv.probeCalls.Load() != 1 {
		t.Fatalf("expected 1 codex probe, got %d", codexDrv.probeCalls.Load())
	}
	if agyDrv.probeCalls.Load() != 0 || agyDrv.readCalls.Load() != 0 {
		t.Fatalf("disabled agy must never be touched during keep-alive")
	}
	evMu.Lock()
	if len(emittedCLIs) != 1 || emittedCLIs[0] != CLICodex {
		t.Fatalf("expected only codex event emitted, got %v", emittedCLIs)
	}
	evMu.Unlock()

	// Keep-alive in ModeReadOnly must be a complete no-op.
	readOnly.Store(true)
	codexProbesBefore := codexDrv.probeCalls.Load()
	codexReadsBefore := codexDrv.readCalls.Load()
	mgr.runKeepAlivePass(ctx)
	if codexDrv.probeCalls.Load() != codexProbesBefore || codexDrv.readCalls.Load() != codexReadsBefore {
		t.Fatalf("keep-alive must be a no-op in ModeReadOnly")
	}
	evMu.Lock()
	if len(emittedCLIs) != 1 {
		t.Fatalf("no events should be emitted in ModeReadOnly, got %v", emittedCLIs)
	}
	evMu.Unlock()
}

func TestSyncActiveToVaultPreservesEmailLessAccountOnExternalSwitch(t *testing.T) {
	vaultDir := filepath.Join(t.TempDir(), "accounts")
	vault := NewVault(vaultDir)

	tokA := []byte(`{"api_key":"opaque-no-email-A"}`)
	tokB := []byte(`{"email":"b@example.com","token":"tok-B-v1"}`)
	tokBRotated := []byte(`{"email":"b@example.com","token":"tok-B-v2-rotated"}`)

	drv := &fakeSharedDriver{
		cli:    CLICodex,
		shared: false,
		active: &CredentialPayload{Format: StorageFormatFile, Data: tokA},
	}

	ctx := context.Background()
	now := time.Now()

	// 1. Auto-import email-less active account A.
	st1, err := vault.SyncActiveToVault(ctx, drv, true, now)
	if err != nil || st1.ActiveAccountID == "" {
		t.Fatalf("initial sync A failed: st=%+v err=%v", st1, err)
	}
	accAID := st1.ActiveAccountID

	// 2. Store vault account B (with email).
	accBID := "acc-b"
	if err := vault.SaveAccount(CLICodex, AccountMetadata{
		AccountID:        accBID,
		CLI:              CLICodex,
		Label:            "Account B",
		Email:            "b@example.com",
		StorageFormat:    StorageFormatFile,
		KeepAliveEnabled: true,
		Status:           StatusValid,
		CreatedAt:        now.Unix(),
		UpdatedAt:        now.Unix(),
	}, &CredentialPayload{Format: StorageFormatFile, Data: tokB}); err != nil {
		t.Fatalf("save B: %v", err)
	}

	// 3. Externally switch active credential to B (exact fingerprint match).
	// Must NOT overwrite email-less A; must switch ActiveAccountID to B.
	_ = drv.WriteActive(ctx, CredentialPayload{Format: StorageFormatFile, Data: tokB})
	st2, err := vault.SyncActiveToVault(ctx, drv, true, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("sync external switch to B failed: %v", err)
	}
	if st2.ActiveAccountID != accBID {
		t.Fatalf("expected ActiveAccountID=%q after external switch to B, got %q", accBID, st2.ActiveAccountID)
	}
	_, savedA, err := vault.LoadAccount(CLICodex, accAID)
	if err != nil || string(savedA.Data) != string(tokA) {
		t.Fatalf("email-less account A credential was clobbered: got %q err=%v", string(savedA.Data), err)
	}

	// 4. Switch active state back to email-less A, then externally switch to B with a rotated token (email match, new fingerprint).
	if err := vault.SaveState(CLICodex, CLIState{ActiveAccountID: accAID, UpdatedAt: now.Unix()}); err != nil {
		t.Fatalf("reset active to A: %v", err)
	}
	_ = drv.WriteActive(ctx, CredentialPayload{Format: StorageFormatFile, Data: tokBRotated})
	st3, err := vault.SyncActiveToVault(ctx, drv, true, now.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("sync external switch to rotated B failed: %v", err)
	}
	if st3.ActiveAccountID != accBID {
		t.Fatalf("expected ActiveAccountID=%q after external switch to rotated B, got %q", accBID, st3.ActiveAccountID)
	}
	_, savedA2, err := vault.LoadAccount(CLICodex, accAID)
	if err != nil || string(savedA2.Data) != string(tokA) {
		t.Fatalf("email-less account A credential was clobbered on rotated-B switch: got %q err=%v", string(savedA2.Data), err)
	}
	_, savedB, err := vault.LoadAccount(CLICodex, accBID)
	if err != nil || string(savedB.Data) != string(tokBRotated) {
		t.Fatalf("expected B updated with rotated token, got %q err=%v", string(savedB.Data), err)
	}

	// 5. Verify fallback still works: when A is active and rotates to a new email-less token matching no other account, A is backfilled.
	if err := vault.SaveState(CLICodex, CLIState{ActiveAccountID: accAID, UpdatedAt: now.Unix()}); err != nil {
		t.Fatalf("reset active to A: %v", err)
	}
	tokARotated := []byte(`{"api_key":"opaque-no-email-A-v2"}`)
	_ = drv.WriteActive(ctx, CredentialPayload{Format: StorageFormatFile, Data: tokARotated})
	st4, err := vault.SyncActiveToVault(ctx, drv, true, now.Add(3*time.Minute))
	if err != nil || st4.ActiveAccountID != accAID {
		t.Fatalf("expected fallback backfill to keep active A, got st=%+v err=%v", st4, err)
	}
	_, savedA3, err := vault.LoadAccount(CLICodex, accAID)
	if err != nil || string(savedA3.Data) != string(tokARotated) {
		t.Fatalf("expected email-less A backfilled with tokARotated, got %q err=%v", string(savedA3.Data), err)
	}
}

func TestManagerListDisabledAndReadOnlyAndMidLoginReadOnly(t *testing.T) {
	t.Run("ListWhenDisabledPerformsZeroDriverReadsOrVaultWrites", func(t *testing.T) {
		vaultDir := filepath.Join(t.TempDir(), "accounts-disabled")
		codexDrv := &fakeSharedDriver{
			cli:    CLICodex,
			shared: false,
			active: &CredentialPayload{Format: StorageFormatFile, Data: []byte(`{"email":"codex@example.com"}`)},
		}
		agyDrv := &fakeSharedDriver{
			cli:    CLIAgy,
			shared: true,
			active: &CredentialPayload{Format: StorageFormatUnified, Data: []byte(`{"email":"agy@example.com"}`)},
		}

		mgr := NewManager(ManagerOptions{
			MachineID: "mach-disabled",
			VaultDir:  vaultDir,
			Config: config.EffectiveAccountsConfig{
				Enabled:              false,
				AllowRemoteLogin:     false,
				KeepAliveIntervalSec: 3600,
				DefaultKeepAlive:     true,
			},
			Drivers: map[string]CLIDriver{
				CLICodex: codexDrv,
				CLIAgy:   agyDrv,
			},
			IsCLIAllowed: func(cli string) bool {
				return cli == CLICodex
			},
		})

		ctx := context.Background()

		// List("") returns Enabled=false and empty CLIs without touching drivers or vault.
		resp, err := mgr.List(ctx, "")
		if err != nil {
			t.Fatalf("List('') failed: %v", err)
		}
		if resp.Enabled {
			t.Fatalf("expected Enabled=false")
		}
		if len(resp.CLIs) != 0 {
			t.Fatalf("expected empty CLIs when disabled, got %+v", resp.CLIs)
		}

		// List("codex") succeeds (allowed CLI) and still returns Enabled=false, empty CLIs.
		respCodex, err := mgr.List(ctx, CLICodex)
		if err != nil {
			t.Fatalf("List('codex') failed: %v", err)
		}
		if respCodex.Enabled || len(respCodex.CLIs) != 0 {
			t.Fatalf("expected Enabled=false and empty CLIs for allowed filter, got %+v", respCodex)
		}

		// List("agy") still validates CLI allowlist.
		if _, err := mgr.List(ctx, CLIAgy); !errors.Is(err, ErrUnsupportedCLI) {
			t.Fatalf("expected ErrUnsupportedCLI for disallowed cliFilter when disabled, got %v", err)
		}
		// List("unknown") still validates CLI name.
		if _, err := mgr.List(ctx, "unknown"); !errors.Is(err, ErrUnsupportedCLI) {
			t.Fatalf("expected ErrUnsupportedCLI for unknown cliFilter when disabled, got %v", err)
		}

		if codexDrv.readCalls.Load() != 0 || agyDrv.readCalls.Load() != 0 {
			t.Fatalf("expected zero driver ReadActive calls when disabled, got codex=%d agy=%d",
				codexDrv.readCalls.Load(), agyDrv.readCalls.Load())
		}
		if _, err := os.Stat(vaultDir); !os.IsNotExist(err) {
			t.Fatalf("expected no vault directory created when disabled, stat err=%v", err)
		}
	})

	t.Run("ListWhenReadOnlySkipsSyncAndReturnsExistingVaultReadOnly", func(t *testing.T) {
		vaultDir := filepath.Join(t.TempDir(), "accounts-ro")
		codexDrv := &fakeSharedDriver{
			cli:    CLICodex,
			shared: false,
			active: &CredentialPayload{Format: StorageFormatFile, Data: []byte(`{"email":"external-unimported@example.com"}`)},
		}
		agyDrv := &fakeSharedDriver{
			cli:    CLIAgy,
			shared: true,
			active: &CredentialPayload{Format: StorageFormatUnified, Data: []byte(`{"email":"keychain-secret@example.com"}`)},
		}

		var readOnly atomic.Bool
		readOnly.Store(true)

		mgr := NewManager(ManagerOptions{
			MachineID: "mach-ro",
			VaultDir:  vaultDir,
			Config: config.EffectiveAccountsConfig{
				Enabled:              true,
				AllowRemoteLogin:     true,
				KeepAliveIntervalSec: 3600,
				DefaultKeepAlive:     true,
			},
			Drivers: map[string]CLIDriver{
				CLICodex: codexDrv,
				CLIAgy:   agyDrv,
			},
			IsReadOnly: func() bool {
				return readOnly.Load()
			},
		})

		ctx := context.Background()

		// 1. With empty vault in ModeReadOnly, List must perform zero driver reads and create no vault files.
		respEmpty, err := mgr.List(ctx, "")
		if err != nil {
			t.Fatalf("List('') in ModeReadOnly failed: %v", err)
		}
		if !respEmpty.Enabled || len(respEmpty.CLIs) != 2 {
			t.Fatalf("expected Enabled=true and 2 CLIs, got %+v", respEmpty)
		}
		if codexDrv.readCalls.Load() != 0 || agyDrv.readCalls.Load() != 0 {
			t.Fatalf("expected zero ReadActive calls in ModeReadOnly, got codex=%d agy=%d",
				codexDrv.readCalls.Load(), agyDrv.readCalls.Load())
		}
		if _, err := os.Stat(vaultDir); !os.IsNotExist(err) {
			t.Fatalf("expected no vault directory created in ModeReadOnly, stat err=%v", err)
		}

		// 2. Seed an existing vault account directly, then verify List returns it read-only without syncing/backfilling.
		now := time.Now().Unix()
		if err := mgr.vault.SaveAccount(CLICodex, AccountMetadata{
			AccountID:        "acc-stored",
			CLI:              CLICodex,
			Label:            "Stored Account",
			Email:            "stored@example.com",
			StorageFormat:    StorageFormatFile,
			KeepAliveEnabled: true,
			Status:           StatusValid,
			CreatedAt:        now,
			UpdatedAt:        now,
		}, &CredentialPayload{Format: StorageFormatFile, Data: []byte(`{"email":"stored@example.com","token":"old"}`)}); err != nil {
			t.Fatalf("seed vault account: %v", err)
		}
		if err := mgr.vault.SaveState(CLICodex, CLIState{ActiveAccountID: "acc-stored", UpdatedAt: now}); err != nil {
			t.Fatalf("seed vault state: %v", err)
		}

		respSeeded, err := mgr.List(ctx, CLICodex)
		if err != nil {
			t.Fatalf("List('codex') in ModeReadOnly failed: %v", err)
		}
		if len(respSeeded.CLIs) != 1 || respSeeded.CLIs[0].ActiveAccountID != "acc-stored" || len(respSeeded.CLIs[0].Accounts) != 1 {
			t.Fatalf("expected existing vault summary returned read-only, got %+v", respSeeded.CLIs)
		}
		if respSeeded.CLIs[0].Accounts[0].Email != "stored@example.com" || !respSeeded.CLIs[0].Accounts[0].Active {
			t.Fatalf("unexpected account summary: %+v", respSeeded.CLIs[0].Accounts[0])
		}
		if codexDrv.readCalls.Load() != 0 {
			t.Fatalf("expected zero driver ReadActive calls in ModeReadOnly, got %d", codexDrv.readCalls.Load())
		}
		// Ensure stored credential was NOT overwritten/backfilled with external-unimported@example.com.
		_, credAfter, err := mgr.vault.LoadAccount(CLICodex, "acc-stored")
		if err != nil || !strings.Contains(string(credAfter.Data), "stored@example.com") {
			t.Fatalf("stored vault credential must not be mutated in ModeReadOnly: err=%v data=%q", err, string(credAfter.Data))
		}
	})

	t.Run("AwaitLoginCompletionAbortsWhenReadOnlyEngagedMidLogin", func(t *testing.T) {
		vaultDir := filepath.Join(t.TempDir(), "accounts-login-ro")
		tokA := []byte(`{"email":"a@example.com","token":"tok-A"}`)
		tokNew := []byte(`{"email":"new@example.com","token":"tok-NEW"}`)

		var readOnly atomic.Bool
		var recycleCalls atomic.Int32
		doneCh := make(chan LoginResult, 1)

		drv := &fakeSharedDriver{
			cli:    CLIAgy,
			shared: true,
			active: &CredentialPayload{Format: StorageFormatUnified, Data: tokA},
			startLoginFn: func(_ context.Context, _ LoginStartOptions) (*RunningLogin, error) {
				return &RunningLogin{
					Mode:           LoginModeURLCode,
					NeedsCodeInput: true,
					Cancel:         func() {},
					Done:           doneCh,
				}, nil
			},
		}

		mgr := NewManager(ManagerOptions{
			MachineID: "mac-login-ro",
			VaultDir:  vaultDir,
			Config: config.EffectiveAccountsConfig{
				Enabled:          true,
				AllowRemoteLogin: true,
			},
			Drivers: map[string]CLIDriver{CLIAgy: drv},
			IsReadOnly: func() bool {
				return readOnly.Load()
			},
			RecycleIdle: func(_ context.Context, _ string) (bool, int) {
				recycleCalls.Add(1)
				return true, 0
			},
		})
		defer mgr.Stop()

		ctx := context.Background()
		listBefore, err := mgr.List(ctx, CLIAgy)
		if err != nil || len(listBefore.CLIs[0].Accounts) != 1 {
			t.Fatalf("initial List failed: %+v err=%v", listBefore, err)
		}
		origActiveID := listBefore.CLIs[0].ActiveAccountID

		startResp, err := mgr.StartLogin(ctx, protocol.StartCLILoginRequest{
			CLI:               CLIAgy,
			Label:             "New Account",
			ActivateOnSuccess: true,
		})
		if err != nil {
			t.Fatalf("StartLogin failed: %v", err)
		}

		// Engage ModeReadOnly kill switch while login subprocess is still in flight.
		readOnly.Store(true)

		// Simulate subprocess overwriting shared macOS Keychain and exiting with LoginStateSucceeded.
		_ = drv.WriteActive(ctx, CredentialPayload{Format: StorageFormatUnified, Data: tokNew})
		doneCh <- LoginResult{
			State:   LoginStateSucceeded,
			Payload: &CredentialPayload{Format: StorageFormatUnified, Data: tokNew},
			Message: "succeeded",
		}

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if !mgr.hasActiveLoginForCLI(CLIAgy) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		st, err := mgr.GetLoginStatus(ctx, protocol.GetCLILoginStatusRequest{FlowID: startResp.Flow.FlowID})
		if err != nil {
			t.Fatalf("GetLoginStatus failed: %v", err)
		}
		if st.Flow.State != LoginStateCancelled {
			t.Fatalf("expected flow cancelled when ModeReadOnly engaged mid-login, got %+v", st.Flow)
		}
		if !strings.Contains(strings.ToLower(st.Flow.Message), "read-only") {
			t.Fatalf("expected clear read-only message on cancelled flow, got %q", st.Flow.Message)
		}
		if recycleCalls.Load() != 0 {
			t.Fatalf("expected zero RecycleIdle calls when ModeReadOnly engaged mid-login, got %d", recycleCalls.Load())
		}

		// Verify vault was NOT modified (no new account saved, active account unchanged).
		vaultAccounts, err := mgr.vault.ListAccounts(CLIAgy)
		if err != nil || len(vaultAccounts) != 1 || vaultAccounts[0].AccountID != origActiveID {
			t.Fatalf("expected vault untouched with only original account %q, got %+v err=%v", origActiveID, vaultAccounts, err)
		}
		state, err := mgr.vault.LoadState(CLIAgy)
		if err != nil || state.ActiveAccountID != origActiveID {
			t.Fatalf("expected ActiveAccountID unchanged (%q), got %q err=%v", origActiveID, state.ActiveAccountID, err)
		}

		// Verify shared macOS Keychain was restored to previous active payload tokA.
		active, err := drv.ReadActive(ctx)
		if err != nil || active == nil || string(active.Data) != string(tokA) {
			t.Fatalf("expected shared macOS Keychain restored to tokA, got %+v err=%v", active, err)
		}
	})
}
