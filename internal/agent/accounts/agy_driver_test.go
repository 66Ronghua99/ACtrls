package accounts

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockKeychainStore struct {
	mu    sync.Mutex
	items map[string][]byte
}

func newMockKeychainStore() *mockKeychainStore {
	return &mockKeychainStore{items: make(map[string][]byte)}
}

func (m *mockKeychainStore) key(service, account string) string {
	return service + ":" + account
}

func (m *mockKeychainStore) Read(_ context.Context, service, account string) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.items[m.key(service, account)]
	if !ok {
		return nil, false, nil
	}
	return append([]byte(nil), v...), true, nil
}

func (m *mockKeychainStore) Write(_ context.Context, service, account string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items[m.key(service, account)] = append([]byte(nil), data...)
	return nil
}

func (m *mockKeychainStore) Delete(_ context.Context, service, account string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items, m.key(service, account))
	return nil
}

func TestLinuxFileAgyBackendUnifiedAndLegacy(t *testing.T) {
	home := t.TempDir()
	b := NewLinuxFileAgyBackend(home)
	ctx := context.Background()

	unifiedData := []byte(`{"id_token_email":"u@example.com","token":{"access_token":"secret-u"}}`)
	legacyData := []byte(`{"id_token_email":"l@example.com","token":{"access_token":"secret-l"}}`)

	// Write legacy first.
	if err := b.WriteActive(ctx, CredentialPayload{Format: StorageFormatLegacy, Data: legacyData}); err != nil {
		t.Fatalf("write legacy: %v", err)
	}
	got, err := b.ReadActive(ctx)
	if err != nil || got == nil || got.Format != StorageFormatLegacy {
		t.Fatalf("expected legacy payload, got %+v err=%v", got, err)
	}
	info, err := os.Stat(b.legacyPath())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected legacy file 0600, got mode=%v err=%v", info.Mode().Perm(), err)
	}

	// Switch to unified -> creates unified + 0-byte sentinel and removes legacy.
	if err := b.WriteActive(ctx, CredentialPayload{Format: StorageFormatUnified, Data: unifiedData}); err != nil {
		t.Fatalf("write unified: %v", err)
	}
	if _, err := os.Stat(b.legacyPath()); !os.IsNotExist(err) {
		t.Fatalf("expected legacy file removed when activating unified")
	}
	sInfo, err := os.Stat(b.unifiedSessionPath())
	if err != nil || sInfo.Size() != 0 || sInfo.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0-byte 0600 unified sentinel, got size=%d mode=%v err=%v", sInfo.Size(), sInfo.Mode().Perm(), err)
	}
	got, err = b.ReadActive(ctx)
	if err != nil || got == nil || got.Format != StorageFormatUnified {
		t.Fatalf("expected unified payload, got %+v err=%v", got, err)
	}

	// Switch back to legacy -> removes unified + sentinel.
	if err := b.WriteActive(ctx, CredentialPayload{Format: StorageFormatLegacy, Data: legacyData}); err != nil {
		t.Fatalf("write legacy again: %v", err)
	}
	if _, err := os.Stat(b.unifiedPath()); !os.IsNotExist(err) {
		t.Fatalf("expected unified token removed when activating legacy")
	}
	if _, err := os.Stat(b.unifiedSessionPath()); !os.IsNotExist(err) {
		t.Fatalf("expected unified sentinel removed when activating legacy")
	}
}

func TestMacOSKeychainAgyBackendUnifiedAndLegacy(t *testing.T) {
	home := t.TempDir()
	kc := newMockKeychainStore()
	b := NewMacOSKeychainAgyBackend(home, kc)
	ctx := context.Background()

	unifiedData := []byte(`{"id_token_email":"mac-u@example.com"}`)
	legacyData := []byte(`{"id_token_email":"mac-l@example.com"}`)

	// Seed legacy file fallback when Keychain is empty.
	if err := writeFileAtomic(b.legacyFilePath(), legacyData, 0o600); err != nil {
		t.Fatalf("seed legacy file: %v", err)
	}
	got, err := b.ReadActive(ctx)
	if err != nil || got == nil || got.Format != StorageFormatLegacy {
		t.Fatalf("expected legacy file fallback, got %+v err=%v", got, err)
	}

	// Activate unified -> writes gemini:antigravity-unified + sentinel, deletes legacy item & file.
	if err := b.WriteActive(ctx, CredentialPayload{Format: StorageFormatUnified, Data: unifiedData}); err != nil {
		t.Fatalf("write unified keychain: %v", err)
	}
	if _, ok, _ := kc.Read(ctx, agyKeychainService, agyKeychainUnifiedAccount); !ok {
		t.Fatalf("expected gemini:antigravity-unified in keychain")
	}
	if sInfo, err := os.Stat(b.unifiedSessionPath()); err != nil || sInfo.Size() != 0 {
		t.Fatalf("expected 0-byte macOS unified sentinel, err=%v", err)
	}
	if _, err := os.Stat(b.legacyFilePath()); !os.IsNotExist(err) {
		t.Fatalf("expected legacy file removed")
	}

	// Activate legacy -> writes gemini:antigravity, deletes unified item & sentinel.
	if err := b.WriteActive(ctx, CredentialPayload{Format: StorageFormatLegacy, Data: legacyData}); err != nil {
		t.Fatalf("write legacy keychain: %v", err)
	}
	if _, ok, _ := kc.Read(ctx, agyKeychainService, agyKeychainLegacyAccount); !ok {
		t.Fatalf("expected gemini:antigravity in keychain")
	}
	if _, ok, _ := kc.Read(ctx, agyKeychainService, agyKeychainUnifiedAccount); ok {
		t.Fatalf("expected gemini:antigravity-unified deleted")
	}
	if _, err := os.Stat(b.unifiedSessionPath()); !os.IsNotExist(err) {
		t.Fatalf("expected macOS unified sentinel deleted")
	}
}

func TestSecurityKeychainStoreStdinOnlyZeroArgvExposure(t *testing.T) {
	dir := t.TempDir()
	argvLog := filepath.Join(dir, "argv.log")
	stdinLog := filepath.Join(dir, "stdin.log")
	mockSecurity := filepath.Join(dir, "security")

	secretPayload := `{"access_token":"TOP_SECRET_OAUTH_TOKEN_XYZ"}`
	hexEncoded := hex.EncodeToString([]byte(secretPayload))

	script := `#!/bin/sh
echo "$@" >> "` + argvLog + `"
if [ "$1" = "-i" ]; then
  cat > "` + stdinLog + `"
  exit 0
fi
if [ "$1" = "find-generic-password" ]; then
  if [ "$5" = "missing" ]; then
    exit 44
  fi
  echo "` + hexEncoded + `"
  exit 0
fi
if [ "$1" = "delete-generic-password" ]; then
  exit 44
fi
exit 1
`
	if err := os.WriteFile(mockSecurity, []byte(script), 0o755); err != nil {
		t.Fatalf("write mock security: %v", err)
	}

	store := &SecurityKeychainStore{Binary: mockSecurity}
	ctx := context.Background()

	if err := store.Write(ctx, "gemini", "antigravity-unified", []byte(secretPayload)); err != nil {
		t.Fatalf("Write failed: %v", err)
	}
	argvBytes, _ := os.ReadFile(argvLog)
	if strings.Contains(string(argvBytes), "TOP_SECRET_OAUTH_TOKEN_XYZ") || strings.Contains(string(argvBytes), hexEncoded) {
		t.Fatalf("secret leaked into security argv: %s", string(argvBytes))
	}
	stdinBytes, _ := os.ReadFile(stdinLog)
	if !strings.Contains(string(stdinBytes), "add-generic-password -U -s gemini -a antigravity-unified -X "+hexEncoded) {
		t.Fatalf("unexpected security -i stdin command: %s", string(stdinBytes))
	}

	// Read decodes hex-encoded JSON cleanly.
	got, ok, err := store.Read(ctx, "gemini", "antigravity-unified")
	if err != nil || !ok || string(got) != secretPayload {
		t.Fatalf("Read failed: ok=%v err=%v got=%q", ok, err, string(got))
	}
	// Missing item (exit 44) returns (nil, false, nil).
	_, ok, err = store.Read(ctx, "gemini", "missing")
	if err != nil || ok {
		t.Fatalf("expected missing item (nil, false, nil), got ok=%v err=%v", ok, err)
	}
	// Delete missing item (exit 44) succeeds.
	if err := store.Delete(ctx, "gemini", "missing"); err != nil {
		t.Fatalf("Delete missing should succeed, got %v", err)
	}
}

func TestParseAgyMetadataAndDefensiveUsageJSON(t *testing.T) {
	now := time.Unix(1700000000, 0)
	tokJSON := []byte(`{
		"id_token_email": "dev@example.com",
		"tier_display_name": "Google AI Ultra",
		"auth_method": "oauth_unified",
		"token": {
			"access_token": "secret-access",
			"expiry": "` + now.Add(2*time.Hour).UTC().Format(time.RFC3339) + `"
		}
	}`)
	meta := ParseAgyTokenMetadata(tokJSON, now)
	if meta.Email != "dev@example.com" || meta.Tier != "Google AI Ultra" || meta.AuthMethod != "oauth_unified" || meta.Status != StatusValid {
		t.Fatalf("unexpected agy metadata: %+v", meta)
	}

	// Defensive JSON extraction with leading OSC/ANSI sequences and warning text.
	noisyOutput := "\x1b]0;agy usage\x07\x1b[33mWarning: checking quota...\x1b[0m\n" +
		`{"command":{"data":{"groups":[{"name":"Gemini Pro","buckets":[{"id":"b1","name":"5h Window","window":"5h","remaining_fraction":0.82,"reset_time":"2026-12-18T12:00:00Z"}]}]}}}` +
		"\ntrailing text"
	quota, err := ParseAgyUsageJSON([]byte(noisyOutput), now)
	if err != nil {
		t.Fatalf("ParseAgyUsageJSON failed: %v", err)
	}
	if len(quota.Groups) != 1 || quota.Groups[0].Name != "Gemini Pro" || len(quota.Groups[0].Buckets) != 1 {
		t.Fatalf("unexpected parsed quota: %+v", quota)
	}
	if quota.Groups[0].Buckets[0].RemainingFraction != 0.82 {
		t.Fatalf("unexpected remaining_fraction: %v", quota.Groups[0].Buckets[0].RemainingFraction)
	}
}

func TestAgyDriverLinuxProbeAndHeadlessLogin(t *testing.T) {
	home := t.TempDir()
	binDir := t.TempDir()
	mockBin := filepath.Join(binDir, "agy")

	tokPayload, _ := json.Marshal(map[string]any{
		"id_token_email":    "agy-linux@example.com",
		"tier_display_name": "Pro",
		"auth_method":       "oauth",
		"token":             map[string]any{"access_token": "agy-secret-1"},
	})
	refreshedPayload, _ := json.Marshal(map[string]any{
		"id_token_email":    "agy-linux@example.com",
		"tier_display_name": "Ultra",
		"auth_method":       "oauth",
		"token":             map[string]any{"access_token": "agy-secret-2"},
	})

	script := `#!/bin/sh
if [ "$SSH_CONNECTION" != "127.0.0.1 0 127.0.0.1 22" ]; then
  echo "missing SSH_CONNECTION" >&2
  exit 1
fi
if [ "$HOME" = "` + home + `" ]; then
  echo "not isolated HOME" >&2
  exit 1
fi
if [ "$1" = "login" ] && [ "$2" = "--status" ]; then
  mkdir -p "$HOME/.gemini/antigravity-cli"
  cat > "$HOME/.gemini/antigravity-cli/antigravity-oauth-token-unified" <<'EOF'
` + string(refreshedPayload) + `
EOF
  : > "$HOME/.gemini/antigravity-cli/antigravity-oauth-token-unified-session"
  echo "Logged in as agy-linux@example.com"
  exit 0
fi
if [ "$1" = "usage" ] && [ "$2" = "--json" ]; then
  printf '\033[32mOK\033[0m\n{"command":{"data":{"groups":[{"name":"Default","buckets":[{"id":"5h","name":"5h","window":"5h","remaining_fraction":0.95}]}]}}}\n'
  exit 0
fi
if [ "$1" = "login" ] && [ "$2" = "--no-browser" ]; then
  echo "Visit https://accounts.google.com/o/oauth2/auth?client_id=test"
  read code
  if [ "$code" != "SECRET_AUTH_CODE_999" ]; then
    echo "invalid code: $code" >&2
    exit 1
  fi
  mkdir -p "$HOME/.gemini/antigravity-cli"
  cat > "$HOME/.gemini/antigravity-cli/antigravity-oauth-token-unified" <<'EOF'
` + string(refreshedPayload) + `
EOF
  : > "$HOME/.gemini/antigravity-cli/antigravity-oauth-token-unified-session"
  exit 0
fi
exit 1
`
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write mock agy: %v", err)
	}

	drv := NewAgyDriver(AgyDriverOptions{
		Binary:  mockBin,
		Backend: NewLinuxFileAgyBackend(home),
	})

	probeRes, err := drv.ProbeAndRefresh(context.Background(), CredentialPayload{
		Format: StorageFormatUnified,
		Data:   tokPayload,
	}, false)
	if err != nil {
		t.Fatalf("ProbeAndRefresh failed: %v", err)
	}
	if probeRes.Status != StatusValid || probeRes.UpdatedPayload == nil || probeRes.Quota == nil {
		t.Fatalf("unexpected probe result: %+v", probeRes)
	}
	if probeRes.Metadata.Tier != "Ultra" {
		t.Fatalf("expected refreshed tier Ultra, got %q", probeRes.Metadata.Tier)
	}

	// Test headless --no-browser login with URL parsing + stdin code submit.
	urlCh := make(chan string, 1)
	running, err := drv.StartLogin(context.Background(), LoginStartOptions{
		Timeout: 10 * time.Second,
		OnUpdate: func(u LoginUpdate) {
			if u.AuthURL != "" {
				select {
				case urlCh <- u.AuthURL:
				default:
				}
			}
		},
	})
	if err != nil {
		t.Fatalf("StartLogin failed: %v", err)
	}
	select {
	case u := <-urlCh:
		if !strings.HasPrefix(u, "https://accounts.google.com/") {
			t.Fatalf("unexpected auth url: %q", u)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for auth URL")
	}
	if err := running.SubmitCode("SECRET_AUTH_CODE_999"); err != nil {
		t.Fatalf("SubmitCode failed: %v", err)
	}
	res := <-running.Done
	if res.State != LoginStateSucceeded || res.Payload == nil || res.Payload.Format != StorageFormatUnified {
		t.Fatalf("expected unified login success, got state=%q err=%v msg=%q", res.State, res.Err, res.Message)
	}
}
