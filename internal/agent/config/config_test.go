package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cory/actrls/internal/crypto"
)

func TestEnrollVerifiesPinnedOwnerFingerprintAndPermissions(t *testing.T) {
	ownerPub, _, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	goodFP := crypto.PublicKeyFingerprint(ownerPub)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/machines/enroll" || r.Method != http.MethodPost {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{
			"machine_id":   "m_test123",
			"owner_pubkey": crypto.EncodePublicKey(ownerPub),
		})
	}))
	defer srv.Close()

	// MITM mismatch must fail and must NOT write config.yaml.
	mitmDir := filepath.Join(t.TempDir(), "mitm-cfg")
	_, err = Enroll(context.Background(), EnrollOptions{
		HubURL:                   srv.URL,
		Token:                    "actrl_pair_1",
		ExpectedOwnerFingerprint: "ed25519:deadbeefdeadbeefdeadbeefdeadbeef",
		ConfigDir:                mitmDir,
		HTTPClient:               srv.Client(),
	})
	if err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("expected fingerprint mismatch error, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(mitmDir, "config.yaml")); !os.IsNotExist(statErr) {
		t.Fatalf("expected config.yaml not to exist after MITM mismatch, stat err=%v", statErr)
	}

	// Matching fingerprint succeeds and writes 0700 dir + 0600 key & config.yaml.
	dir := filepath.Join(t.TempDir(), "enrolled-cfg")
	cfg, err := Enroll(context.Background(), EnrollOptions{
		HubURL:                   srv.URL + "/",
		Token:                    "actrl_pair_2",
		ExpectedOwnerFingerprint: goodFP,
		MachineName:              "mac-mini",
		ConfigDir:                dir,
		HTTPClient:               srv.Client(),
	})
	if err != nil {
		t.Fatalf("expected enroll success, got %v", err)
	}
	if cfg.MachineID != "m_test123" || cfg.OwnerPubKey != crypto.EncodePublicKey(ownerPub) {
		t.Fatalf("unexpected enrolled config: %+v", cfg)
	}
	if cfg.HubURL != srv.URL {
		t.Fatalf("expected trailing slash trimmed on HubURL, got %q", cfg.HubURL)
	}

	if runtime.GOOS != "windows" {
		dirInfo, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("stat config dir: %v", err)
		}
		if got := dirInfo.Mode().Perm(); got != 0o700 {
			t.Fatalf("expected config dir perm 0700, got %04o", got)
		}
		for _, fname := range []string{"machine.key", "config.yaml"} {
			info, err := os.Stat(filepath.Join(dir, fname))
			if err != nil {
				t.Fatalf("stat %s: %v", fname, err)
			}
			if got := info.Mode().Perm(); got != 0o600 {
				t.Fatalf("expected %s perm 0600, got %04o", fname, got)
			}
		}
	}

	reloaded, err := Load(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	if reloaded.MachineName != "mac-mini" || reloaded.Mode != ModeControl {
		t.Fatalf("unexpected reloaded config: %+v", reloaded)
	}
	if reloaded.IdleThresholdSec != 120 || reloaded.GraceWindowSec != 25 || len(reloaded.SecretDenyGlobs) == 0 {
		t.Fatalf("expected defaults applied on reload: %+v", reloaded)
	}
}

func TestEnrollRejectsEmptyMachineIDAndBadHubURLScheme(t *testing.T) {
	ownerPub, _, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	goodFP := crypto.PublicKeyFingerprint(ownerPub)

	// Empty machine_id from Hub must fail before saving config.yaml.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"machine_id":   "   ",
			"owner_pubkey": crypto.EncodePublicKey(ownerPub),
		})
	}))
	defer srv.Close()

	dir := filepath.Join(t.TempDir(), "empty-mid")
	_, err = Enroll(context.Background(), EnrollOptions{
		HubURL:                   srv.URL,
		Token:                    "actrl_pair_empty",
		ExpectedOwnerFingerprint: goodFP,
		ConfigDir:                dir,
		HTTPClient:               srv.Client(),
	})
	if err == nil || !strings.Contains(err.Error(), "machine_id") {
		t.Fatalf("expected empty machine_id error, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "config.yaml")); !os.IsNotExist(statErr) {
		t.Fatalf("expected config.yaml not to exist when machine_id is empty")
	}

	// Bad URL schemes must be rejected.
	for _, badURL := range []string{
		"",
		"ftp://hub.example.com",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"ws://hub.example.com",
		"https://",
		"hub.example.com",
	} {
		_, err := Enroll(context.Background(), EnrollOptions{
			HubURL:                   badURL,
			Token:                    "actrl_pair_badurl",
			ExpectedOwnerFingerprint: goodFP,
			ConfigDir:                t.TempDir(),
			HTTPClient:               srv.Client(),
		})
		if err == nil {
			t.Fatalf("expected error for invalid HubURL %q, got nil", badURL)
		}
	}
}

func TestLoadOrCreateMachineKeyRefusesCorruptAndUnexpectedErrors(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keys")
	keyPath := filepath.Join(dir, "machine.key")

	// 1. Creates a new key when absent and reloads identically.
	pub1, priv1, err := LoadOrCreateMachineKey(keyPath)
	if err != nil {
		t.Fatalf("initial LoadOrCreateMachineKey: %v", err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(keyPath)
		if err != nil {
			t.Fatalf("stat machine.key: %v", err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("expected 0600 on machine.key, got %04o", got)
		}
	}
	pub2, priv2, err := LoadOrCreateMachineKey(keyPath)
	if err != nil {
		t.Fatalf("reload LoadOrCreateMachineKey: %v", err)
	}
	if !bytes.Equal(pub1, pub2) || !bytes.Equal(priv1, priv2) {
		t.Fatalf("reloaded keypair differs from created keypair")
	}

	// 2. Corrupt key file must fail and MUST NOT be overwritten.
	corruptPath := filepath.Join(t.TempDir(), "corrupt.key")
	corruptBytes := []byte("not-valid-base64!!!\n")
	if err := os.WriteFile(corruptPath, corruptBytes, 0o600); err != nil {
		t.Fatalf("write corrupt key: %v", err)
	}
	if _, _, err := LoadOrCreateMachineKey(corruptPath); err == nil {
		t.Fatalf("expected error for corrupt key file, got nil")
	}
	after, err := os.ReadFile(corruptPath)
	if err != nil || !bytes.Equal(after, corruptBytes) {
		t.Fatalf("corrupt key file was unexpectedly modified")
	}

	// 3. Unexpected read error (path is a directory, not os.ErrNotExist) must fail rather than overwrite.
	dirAsKey := filepath.Join(t.TempDir(), "dir-as-key")
	if err := os.MkdirAll(dirAsKey, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if _, _, err := LoadOrCreateMachineKey(dirAsKey); err == nil {
		t.Fatalf("expected error when keyPath is a directory, got nil")
	}

	// 4. Permission error on existing key file must fail rather than regenerate (non-root POSIX).
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		noPermPath := filepath.Join(t.TempDir(), "noperm.key")
		if err := os.WriteFile(noPermPath, []byte("secret"), 0o000); err != nil {
			t.Fatalf("write noperm key: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(noPermPath, 0o600) })
		if _, _, err := LoadOrCreateMachineKey(noPermPath); err == nil {
			t.Fatalf("expected permission error to fail LoadOrCreateMachineKey, got nil")
		}
	}
}

func TestSaveAndLoadValidateConfig(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "sub", "config.yaml")
	if err := Save(cfgPath, &Config{
		HubURL: "ftp://bad.example.com",
	}); err == nil {
		t.Fatalf("expected Save to reject invalid hub_url scheme")
	}
	if err := Save(cfgPath, &Config{
		HubURL: "https://hub.example.com",
		Mode:   "superadmin",
	}); err == nil {
		t.Fatalf("expected Save to reject invalid mode")
	}

	if err := Save(cfgPath, &Config{
		HubURL:      "https://hub.example.com/",
		MachineID:   "m_1",
		MachineName: "box",
		Mode:        ModeReadOnly,
	}); err != nil {
		t.Fatalf("expected Save to succeed, got %v", err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(cfgPath)
		if err != nil {
			t.Fatalf("stat config.yaml: %v", err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("expected 0600 on config.yaml, got %04o", got)
		}
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.HubURL != "https://hub.example.com" || loaded.Mode != ModeReadOnly {
		t.Fatalf("unexpected loaded config: %+v", loaded)
	}
}

func TestDefaultSecretDenyGlobs(t *testing.T) {
	globs := DefaultSecretDenyGlobs()
	globSet := make(map[string]bool, len(globs))
	for _, g := range globs {
		globSet[g] = true
	}
	for _, want := range []string{
		".env*", "*.pem", "*.key", "*.p12", "*.pfx",
		"id_rsa*", "id_ed25519*",
		".npmrc", ".netrc", "credentials", "credentials.json",
	} {
		if !globSet[want] {
			t.Fatalf("DefaultSecretDenyGlobs() missing %q (got %v)", want, globs)
		}
	}

	mustMatch := []string{
		".env",
		".env.local",
		".envrc",
		".env_local",
		"id_rsa",
		"id_rsa.pub",
		"id_rsa_work",
		"id_ed25519",
		"id_ed25519_prod",
		"server.pem",
		"private.key",
		"cert.p12",
		"cert.pfx",
		".npmrc",
		".netrc",
		"credentials",
		"credentials.json",
	}
	for _, name := range mustMatch {
		matched := false
		for _, g := range globs {
			ok, err := filepath.Match(g, name)
			if err != nil {
				t.Fatalf("filepath.Match(%q, %q): %v", g, name, err)
			}
			if ok {
				matched = true
				break
			}
		}
		if !matched {
			t.Fatalf("expected secret filename %q to match DefaultSecretDenyGlobs() %v", name, globs)
		}
	}
}

func TestEnrollRefusesRedirects(t *testing.T) {
	ownerPub, _, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	goodFP := crypto.PublicKeyFingerprint(ownerPub)

	var targetHits atomic.Int32
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"machine_id":   "m_redirected",
			"owner_pubkey": crypto.EncodePublicKey(ownerPub),
		})
	}))
	defer targetSrv.Close()

	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/api/machines/enroll", http.StatusTemporaryRedirect)
	}))
	defer redirectSrv.Close()

	dir := filepath.Join(t.TempDir(), "redirect-cfg")
	_, err = Enroll(context.Background(), EnrollOptions{
		HubURL:                   redirectSrv.URL,
		Token:                    "actrl_pair_secret_token",
		ExpectedOwnerFingerprint: goodFP,
		ConfigDir:                dir,
		// Leave HTTPClient nil to exercise default client's CheckRedirect refusal.
	})
	if err == nil || !strings.Contains(err.Error(), "307") {
		t.Fatalf("expected redirect rejection (status 307), got %v", err)
	}
	if hits := targetHits.Load(); hits != 0 {
		t.Fatalf("redirect target must not be contacted (pairing token leak), got %d hits", hits)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "config.yaml")); !os.IsNotExist(statErr) {
		t.Fatalf("expected config.yaml not to be created on redirect rejection")
	}
}

func TestLoadMachineKeyFailsOnMissingAndLoadsExisting(t *testing.T) {
	missingPath := filepath.Join(t.TempDir(), "missing", "machine.key")
	if _, _, err := LoadMachineKey(missingPath); err == nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected os.ErrNotExist for missing machine.key, got %v", err)
	}
	if _, statErr := os.Stat(missingPath); !os.IsNotExist(statErr) {
		t.Fatalf("LoadMachineKey must not create missing key file, stat err=%v", statErr)
	}

	existingPath := filepath.Join(t.TempDir(), "machine.key")
	pub1, priv1, err := LoadOrCreateMachineKey(existingPath)
	if err != nil {
		t.Fatalf("LoadOrCreateMachineKey: %v", err)
	}
	pub2, priv2, err := LoadMachineKey(existingPath)
	if err != nil {
		t.Fatalf("LoadMachineKey(existing): %v", err)
	}
	if !bytes.Equal(pub1, pub2) || !bytes.Equal(priv1, priv2) {
		t.Fatalf("LoadMachineKey returned different keypair than stored")
	}

	corruptPath := filepath.Join(t.TempDir(), "corrupt.key")
	if err := os.WriteFile(corruptPath, []byte("not-base64!!!\n"), 0o600); err != nil {
		t.Fatalf("write corrupt key: %v", err)
	}
	if _, _, err := LoadMachineKey(corruptPath); err == nil {
		t.Fatalf("expected LoadMachineKey to reject corrupt key file")
	}
}

func TestDefaultAllowedRootsAndSensitivePaths(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := Save(cfgPath, &Config{
		HubURL:      "https://hub.example.com",
		MachineID:   "m_roots",
		MachineName: "box",
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	wantDefault := DefaultAllowedRoots()
	if len(loaded.AllowedRoots) != len(wantDefault) || loaded.AllowedRoots[0] != wantDefault[0] {
		t.Fatalf("expected default AllowedRoots %v, got %v", wantDefault, loaded.AllowedRoots)
	}

	// Explicit AllowedRoots must be preserved.
	customRoot := filepath.Join(t.TempDir(), "custom")
	cfgCustomPath := filepath.Join(t.TempDir(), "custom.yaml")
	if err := Save(cfgCustomPath, &Config{
		HubURL:       "https://hub.example.com",
		MachineID:    "m_custom",
		MachineName:  "box",
		AllowedRoots: []string{customRoot},
	}); err != nil {
		t.Fatalf("Save custom: %v", err)
	}
	loadedCustom, err := Load(cfgCustomPath)
	if err != nil {
		t.Fatalf("Load custom: %v", err)
	}
	if len(loadedCustom.AllowedRoots) != 1 || loadedCustom.AllowedRoots[0] != customRoot {
		t.Fatalf("expected explicit AllowedRoots [%s], got %v", customRoot, loadedCustom.AllowedRoots)
	}

	// Sensitive directory names and paths (including case-insensitivity and symlinks).
	base := t.TempDir()
	sshDir := filepath.Join(base, ".ssh")
	normalDir := filepath.Join(base, "my-app")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatalf("mkdir .ssh: %v", err)
	}
	if err := os.MkdirAll(normalDir, 0o755); err != nil {
		t.Fatalf("mkdir my-app: %v", err)
	}
	linkToSSH := filepath.Join(base, "innocent-link")
	if err := os.Symlink(sshDir, linkToSSH); err != nil {
		t.Fatalf("symlink to .ssh: %v", err)
	}

	for _, p := range []string{
		sshDir,
		filepath.Join(sshDir, "keys"),
		filepath.Join(base, ".SSH"),
		filepath.Join(base, ".gnupg"),
		filepath.Join(base, ".aws"),
		filepath.Join(base, ".kube"),
		filepath.Join(base, ".actrl"),
		linkToSSH,
		filepath.Join(linkToSSH, "nonexistent"),
		"/etc",
		"/etc/hosts",
		"/private/etc/hosts",
		"/proc/1",
		"/sys/kernel",
		"/dev/null",
		"/var/db",
		"/private/var/db/dslocal",
	} {
		if !IsSensitivePath(p) {
			t.Fatalf("expected IsSensitivePath(%q) == true", p)
		}
	}

	for _, p := range []string{
		"/",
		base,
		normalDir,
		filepath.Join(base, "etcetera"),
		filepath.Join(base, ".config"),
	} {
		if IsSensitivePath(p) {
			t.Fatalf("expected IsSensitivePath(%q) == false", p)
		}
	}
}

func TestLegacyManagedTmuxYAMLKeysToleratedOnLoad(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	legacyYAML := "hub_url: https://hub.example.com\nmachine_id: m_legacy\nallow_managed_tmux: true\nmanaged_tmux_session: actrls-managed\ntmux_idle_reap_sec: 86400\nmax_managed_tmux_windows: 8\n"
	if err := os.WriteFile(cfgPath, []byte(legacyYAML), 0o600); err != nil {
		t.Fatalf("write legacy yaml: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load legacy yaml: %v", err)
	}
	if loaded.MachineID != "m_legacy" || loaded.EffectiveRuntimeIdleEvictSec() != DefaultRuntimeIdleEvictSec {
		t.Fatalf("unexpected loaded legacy config: %+v", loaded)
	}
}

func TestRuntimeIdleEvictAndModelAllowlistConfig(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := Save(cfgPath, &Config{
		HubURL:    "https://hub.example.com",
		MachineID: "m_rt_cfg",
		CLIPolicies: map[string]CLIPolicy{
			"codex": {
				DefaultPermission: "workspace-write",
				AllowFullAccess:   true,
				AllowedModels:     []string{"gpt-6.2-sol", "gpt-6.2-astra"},
			},
		},
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.EffectiveRuntimeIdleEvictSec() != DefaultRuntimeIdleEvictSec {
		t.Fatalf("EffectiveRuntimeIdleEvictSec() = %d, want %d", loaded.EffectiveRuntimeIdleEvictSec(), DefaultRuntimeIdleEvictSec)
	}
	if len(loaded.CLIPolicies["codex"].AllowedModels) != 2 {
		t.Fatalf("unexpected AllowedModels: %+v", loaded.CLIPolicies["codex"].AllowedModels)
	}
	loaded.RuntimeIdleEvictSec = 600
	if err := Save(cfgPath, loaded); err != nil {
		t.Fatalf("Save custom TTL: %v", err)
	}
	reloaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load custom TTL: %v", err)
	}
	if reloaded.EffectiveRuntimeIdleEvictSec() != 600 {
		t.Fatalf("EffectiveRuntimeIdleEvictSec() = %d, want 600", reloaded.EffectiveRuntimeIdleEvictSec())
	}
}

func TestSelfUpdateConfigDefaultsAndCustomOverrides(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := Save(cfgPath, &Config{
		HubURL:    "https://hub.example.com",
		MachineID: "m_upd_cfg",
	}); err != nil {
		t.Fatalf("Save default update config: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.UpdateRepo != DefaultUpdateRepo || loaded.ServiceLabel != DefaultServiceLabel || loaded.ServiceName != DefaultServiceName {
		t.Fatalf("unexpected update defaults: repo=%q label=%q service=%q", loaded.UpdateRepo, loaded.ServiceLabel, loaded.ServiceName)
	}

	loaded.UpdateRepo = "example/custom-actrls"
	loaded.ServiceLabel = "com.example.actrls.agent"
	loaded.ServiceName = "custom-actrls-agent"
	if err := Save(cfgPath, loaded); err != nil {
		t.Fatalf("Save custom update config: %v", err)
	}
	reloaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if reloaded.UpdateRepo != "example/custom-actrls" || reloaded.ServiceLabel != "com.example.actrls.agent" || reloaded.ServiceName != "custom-actrls-agent" {
		t.Fatalf("unexpected custom update config: repo=%q label=%q service=%q", reloaded.UpdateRepo, reloaded.ServiceLabel, reloaded.ServiceName)
	}
}
