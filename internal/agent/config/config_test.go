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

	"github.com/66Ronghua99/Hydra/internal/crypto"
	"github.com/66Ronghua99/Hydra/internal/updater"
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
	if reloaded.HasUnrestrictedRoot() {
		t.Fatalf("expected Enroll without AllowedRoots not to default to '/', got %v", reloaded.AllowedRoots)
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
	// 1. Omitted allowed_roots stays empty (fail-closed) rather than defaulting to "/".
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
	if len(loaded.AllowedRoots) != 0 {
		t.Fatalf("expected omitted AllowedRoots to stay empty (fail-closed), got %v", loaded.AllowedRoots)
	}
	if loaded.HasUnrestrictedRoot() {
		t.Fatalf("expected HasUnrestrictedRoot() == false for empty AllowedRoots")
	}

	// 2. Legacy explicit "/" config still boots with HasUnrestrictedRoot() == true.
	legacyRootPath := filepath.Join(t.TempDir(), "legacy-root.yaml")
	if err := os.WriteFile(legacyRootPath, []byte("hub_url: https://hub.example.com\nmachine_id: m_legacy_root\nallowed_roots:\n  - /\n"), 0o600); err != nil {
		t.Fatalf("write legacy root yaml: %v", err)
	}
	legacyLoaded, err := Load(legacyRootPath)
	if err != nil {
		t.Fatalf("Load legacy root yaml: %v", err)
	}
	if !legacyLoaded.HasUnrestrictedRoot() {
		t.Fatalf("expected HasUnrestrictedRoot() == true for explicit '/' config, got roots=%v", legacyLoaded.AllowedRoots)
	}

	// 3. Explicit AllowedRoots must be preserved.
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
	if loadedCustom.HasUnrestrictedRoot() {
		t.Fatalf("expected HasUnrestrictedRoot() == false for custom root")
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
		filepath.Join(base, ".hydra"),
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

	// Legacy persisted 66Ronghua99/ACtrls migrates cleanly to DefaultUpdateRepo (66Ronghua99/Hydra).
	legacyPath := filepath.Join(t.TempDir(), "legacy-repo.yaml")
	if err := os.WriteFile(legacyPath, []byte("hub_url: https://hub.example.com\nmachine_id: m_legacy\nupdate_repo: 66Ronghua99/ACtrls\n"), 0o600); err != nil {
		t.Fatalf("write legacy yaml: %v", err)
	}
	migrated, err := Load(legacyPath)
	if err != nil {
		t.Fatalf("Load legacy yaml: %v", err)
	}
	if migrated.UpdateRepo != DefaultUpdateRepo {
		t.Fatalf("legacy update_repo = %q, want migrated %q", migrated.UpdateRepo, DefaultUpdateRepo)
	}

	loaded.UpdateRepo = "example/custom-hydra"
	loaded.ServiceLabel = "com.example.hydra.agent"
	loaded.ServiceName = "custom-hydra-agent"
	if err := Save(cfgPath, loaded); err != nil {
		t.Fatalf("Save custom update config: %v", err)
	}
	reloaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if reloaded.UpdateRepo != "example/custom-hydra" || reloaded.ServiceLabel != "com.example.hydra.agent" || reloaded.ServiceName != "custom-hydra-agent" {
		t.Fatalf("unexpected custom update config: repo=%q label=%q service=%q", reloaded.UpdateRepo, reloaded.ServiceLabel, reloaded.ServiceName)
	}
}

func TestDefaultConfigDirFallback(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	wantHydra := filepath.Join(home, ".hydra")
	if got := DefaultConfigDir(); got != wantHydra {
		t.Fatalf("fresh home DefaultConfigDir() = %q, want %q", got, wantHydra)
	}

	// Legacy ~/.actrl/config.yaml triggers fallback when ~/.hydra/config.yaml is absent.
	legacyDir := filepath.Join(home, ".actrl")
	if err := os.MkdirAll(legacyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "config.yaml"), []byte("hub_url: https://hub.example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := DefaultConfigDir(); got != legacyDir {
		t.Fatalf("legacy fallback DefaultConfigDir() = %q, want %q", got, legacyDir)
	}

	// Primary ~/.hydra/config.yaml takes precedence over legacy ~/.actrl/config.yaml.
	if err := os.MkdirAll(wantHydra, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wantHydra, "config.yaml"), []byte("hub_url: https://hub.example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := DefaultConfigDir(); got != wantHydra {
		t.Fatalf("migrated DefaultConfigDir() = %q, want %q", got, wantHydra)
	}
}

func TestNetworkConfigYAMLRoundTripAndValidation(t *testing.T) {
	// 1. Omitted Network preserves empty Mode on Save/Load so fallback still works.
	cfgPath := filepath.Join(t.TempDir(), "unset.yaml")
	if err := Save(cfgPath, &Config{
		HubURL:    "https://hub.example.com",
		MachineID: "m_net_unset",
	}); err != nil {
		t.Fatalf("Save unset network config: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load unset network config: %v", err)
	}
	if loaded.Network.Mode != "" {
		t.Fatalf("expected omitted Network.Mode to stay empty, got %q", loaded.Network.Mode)
	}

	// 2. Explicit proxy config round-trips cleanly.
	proxyCfg := updater.NetworkConfig{
		Mode:            updater.NetworkModeProxy,
		ProxyURL:        "http://alice:s3cr3t@127.0.0.1:7890",
		NoProxy:         "corp.local, .internal",
		ApplyToRuntimes: true,
	}
	loaded.Network = proxyCfg
	if err := Save(cfgPath, loaded); err != nil {
		t.Fatalf("Save proxy network config: %v", err)
	}
	reloaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load proxy network config: %v", err)
	}
	if reloaded.Network != proxyCfg {
		t.Fatalf("proxy NetworkConfig round-trip mismatch: got %+v, want %+v", reloaded.Network, proxyCfg)
	}

	// 3. Explicit mirror config trims trailing slash and round-trips.
	reloaded.Network = updater.NetworkConfig{
		Mode:      updater.NetworkModeMirror,
		MirrorURL: "https://mirror.example.com/gh/",
	}
	if err := Save(cfgPath, reloaded); err != nil {
		t.Fatalf("Save mirror network config: %v", err)
	}
	mirrorLoaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load mirror network config: %v", err)
	}
	if mirrorLoaded.Network.Mode != updater.NetworkModeMirror || mirrorLoaded.Network.MirrorURL != "https://mirror.example.com/gh" {
		t.Fatalf("unexpected mirror NetworkConfig: %+v", mirrorLoaded.Network)
	}

	// 4. Explicit direct mode persists as "direct".
	mirrorLoaded.Network = updater.NetworkConfig{Mode: updater.NetworkModeDirect}
	if err := Save(cfgPath, mirrorLoaded); err != nil {
		t.Fatalf("Save explicit direct network config: %v", err)
	}
	directLoaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load explicit direct network config: %v", err)
	}
	if directLoaded.Network.Mode != updater.NetworkModeDirect {
		t.Fatalf("expected explicit direct mode to persist, got %q", directLoaded.Network.Mode)
	}

	// 5. Invalid NetworkConfig values must be rejected by Save and Load.
	badConfigs := []updater.NetworkConfig{
		{Mode: "bogus"},
		{Mode: updater.NetworkModeProxy, ProxyURL: ""},
		{Mode: updater.NetworkModeProxy, ProxyURL: "ftp://127.0.0.1:7890"},
		{Mode: updater.NetworkModeProxy, ProxyURL: "http://127.0.0.1:7890?bad=1"},
		{Mode: updater.NetworkModeMirror, MirrorURL: ""},
		{Mode: updater.NetworkModeMirror, MirrorURL: "http://mirror.example.com"},
		{Mode: updater.NetworkModeMirror, MirrorURL: "https://127.0.0.1/mirror"},
		{Mode: updater.NetworkModeDirect, NoProxy: "foo\nbar"},
	}
	for i, bad := range badConfigs {
		err := Save(filepath.Join(t.TempDir(), "bad.yaml"), &Config{
			HubURL:    "https://hub.example.com",
			MachineID: "m_bad",
			Network:   bad,
		})
		if err == nil {
			t.Fatalf("case %d: expected Save to reject invalid network config %+v", i, bad)
		}
	}

	badYAMLPath := filepath.Join(t.TempDir(), "bad_load.yaml")
	if err := os.WriteFile(badYAMLPath, []byte("hub_url: https://hub.example.com\nmachine_id: m_bad\nnetwork:\n  mode: mirror\n  mirror_url: http://insecure.example.com\n"), 0o600); err != nil {
		t.Fatalf("write bad yaml: %v", err)
	}
	if _, err := Load(badYAMLPath); err == nil {
		t.Fatalf("expected Load to reject invalid network config in YAML")
	}
}

func TestEffectiveNetworkConfigPrecedence(t *testing.T) {
	t.Setenv("HYDRA_UPDATE_MODE", "")
	t.Setenv("HYDRA_UPDATE_PROXY", "")
	t.Setenv("HYDRA_UPDATE_MIRROR", "")
	t.Setenv("HYDRA_NO_PROXY", "")
	t.Setenv("ACTRLS_UPDATE_MODE", "")
	t.Setenv("ACTRLS_UPDATE_PROXY", "")
	t.Setenv("ACTRLS_UPDATE_MIRROR", "")
	t.Setenv("ACTRLS_NO_PROXY", "")

	// 1. Default when nothing is set.
	cfg := &Config{HubURL: "https://hub.example.com"}
	got, src := cfg.EffectiveNetworkConfig(nil)
	if src != "default" || got.Mode != updater.NetworkModeDirect {
		t.Fatalf("expected default direct, got (%+v, %q)", got, src)
	}

	// 2a. Legacy ACTRLS_* env fallback works when HYDRA_* is unset.
	t.Setenv("ACTRLS_UPDATE_MODE", "mirror")
	t.Setenv("ACTRLS_UPDATE_MIRROR", "https://legacy-mirror.example.com/")
	t.Setenv("ACTRLS_NO_PROXY", "legacy.local")
	got, src = cfg.EffectiveNetworkConfig(nil)
	if src != "env" || got.Mode != updater.NetworkModeMirror || got.MirrorURL != "https://legacy-mirror.example.com" || got.NoProxy != "legacy.local" {
		t.Fatalf("expected legacy env mirror config, got (%+v, %q)", got, src)
	}

	// 2b. Primary HYDRA_* env overrides legacy ACTRLS_* env.
	t.Setenv("HYDRA_UPDATE_MODE", "mirror")
	t.Setenv("HYDRA_UPDATE_MIRROR", "https://env-mirror.example.com/")
	t.Setenv("HYDRA_NO_PROXY", "env.local")
	got, src = cfg.EffectiveNetworkConfig(nil)
	if src != "env" || got.Mode != updater.NetworkModeMirror || got.MirrorURL != "https://env-mirror.example.com" || got.NoProxy != "env.local" {
		t.Fatalf("expected env mirror config, got (%+v, %q)", got, src)
	}

	// 3. Flag overrides env.
	cliFlag := &updater.NetworkConfig{
		Mode:     updater.NetworkModeProxy,
		ProxyURL: "socks5://127.0.0.1:1080",
		NoProxy:  "flag.local",
	}
	got, src = cfg.EffectiveNetworkConfig(cliFlag)
	if src != "flag" || got.Mode != updater.NetworkModeProxy || got.ProxyURL != "socks5://127.0.0.1:1080" || got.NoProxy != "flag.local" {
		t.Fatalf("expected flag proxy config, got (%+v, %q)", got, src)
	}

	// 4. Persisted config (including explicit mode: direct) overrides flag and env.
	cfg.Network = updater.NetworkConfig{Mode: updater.NetworkModeDirect}
	got, src = cfg.EffectiveNetworkConfig(cliFlag)
	if src != "config" || got.Mode != updater.NetworkModeDirect {
		t.Fatalf("expected explicit config direct to beat flag/env, got (%+v, %q)", got, src)
	}

	// 5. Env proxy without explicit mode infers proxy mode.
	t.Setenv("HYDRA_UPDATE_MODE", "")
	t.Setenv("HYDRA_UPDATE_MIRROR", "")
	t.Setenv("ACTRLS_UPDATE_MODE", "")
	t.Setenv("ACTRLS_UPDATE_MIRROR", "")
	t.Setenv("HYDRA_UPDATE_PROXY", "http://127.0.0.1:7890")
	unsetCfg := &Config{HubURL: "https://hub.example.com"}
	got, src = unsetCfg.EffectiveNetworkConfig(nil)
	if src != "env" || got.Mode != updater.NetworkModeProxy || got.ProxyURL != "http://127.0.0.1:7890" {
		t.Fatalf("expected env inferred proxy mode, got (%+v, %q)", got, src)
	}
}

func TestBuildRuntimeProxyEnv(t *testing.T) {
	// Disabled when ApplyToRuntimes is false.
	if env := BuildRuntimeProxyEnv(updater.NetworkConfig{
		Mode:            updater.NetworkModeProxy,
		ProxyURL:        "http://127.0.0.1:7890",
		ApplyToRuntimes: false,
	}, "https://hub.example.com:8443"); env != nil {
		t.Fatalf("expected nil when apply_to_runtimes=false, got %v", env)
	}

	// Disabled when mode != proxy.
	for _, mode := range []updater.NetworkMode{"", updater.NetworkModeDirect, updater.NetworkModeMirror} {
		if env := BuildRuntimeProxyEnv(updater.NetworkConfig{
			Mode:            mode,
			ProxyURL:        "http://127.0.0.1:7890",
			MirrorURL:       "https://mirror.example.com",
			ApplyToRuntimes: true,
		}, "https://hub.example.com"); env != nil {
			t.Fatalf("expected nil for mode=%q, got %v", mode, env)
		}
	}

	// Disabled when ProxyURL is empty.
	if env := BuildRuntimeProxyEnv(updater.NetworkConfig{
		Mode:            updater.NetworkModeProxy,
		ApplyToRuntimes: true,
	}, "https://hub.example.com"); env != nil {
		t.Fatalf("expected nil when proxy_url is empty, got %v", env)
	}

	// Enabled: includes loopback, hub host, deduplicated trimmed NoProxy, both cases.
	env := BuildRuntimeProxyEnv(updater.NetworkConfig{
		Mode:            updater.NetworkModeProxy,
		ProxyURL:        "http://127.0.0.1:7890",
		NoProxy:         " LOCALHOST , .corp.local , HUB.EXAMPLE.COM , 10.0.0.0/8 , ",
		ApplyToRuntimes: true,
	}, "https://HUB.example.com:8443/path")
	if len(env) != 8 {
		t.Fatalf("expected 8 proxy env vars, got %d: %v", len(env), env)
	}
	kv := make(map[string]string, len(env))
	for _, entry := range env {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			t.Fatalf("malformed env entry %q", entry)
		}
		kv[k] = v
	}
	for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"} {
		if kv[k] != "http://127.0.0.1:7890" {
			t.Fatalf("%s = %q, want http://127.0.0.1:7890", k, kv[k])
		}
	}
	wantNoProxy := "127.0.0.1,localhost,::1,hub.example.com,.corp.local,10.0.0.0/8"
	if kv["NO_PROXY"] != wantNoProxy || kv["no_proxy"] != wantNoProxy {
		t.Fatalf("NO_PROXY=%q no_proxy=%q, want %q", kv["NO_PROXY"], kv["no_proxy"], wantNoProxy)
	}
}

func TestSecretDenyGlobsLoadWarnDropAndSaveEnrollReject(t *testing.T) {
	// 1. Load with malformed glob warns and drops only the bad glob while merging defaults + valid user globs.
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	rawYAML := "hub_url: https://hub.example.com\nmachine_id: m_globs\nsecret_deny_globs:\n  - '*.custom'\n  - '[unclosed'\n"
	if err := os.WriteFile(cfgPath, []byte(rawYAML), 0o600); err != nil {
		t.Fatalf("write yaml: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load must not brick startup on malformed secret_deny_globs, got %v", err)
	}
	globSet := make(map[string]bool, len(loaded.SecretDenyGlobs))
	for _, g := range loaded.SecretDenyGlobs {
		globSet[g] = true
	}
	if !globSet["*.custom"] || !globSet[".env*"] || !globSet[".git/config"] {
		t.Fatalf("expected additive merge of defaults + valid user globs, got %v", loaded.SecretDenyGlobs)
	}
	if globSet["[unclosed"] {
		t.Fatalf("expected malformed glob '[unclosed' to be dropped on Load")
	}

	// 2. Save strictly rejects malformed secret_deny_globs.
	if err := Save(filepath.Join(t.TempDir(), "bad.yaml"), &Config{
		HubURL:          "https://hub.example.com",
		MachineID:       "m_bad_glob",
		SecretDenyGlobs: []string{"*.custom", "[unclosed"},
	}); err == nil {
		t.Fatalf("expected Save to reject malformed secret_deny_globs")
	}

	// 3. Enroll strictly rejects malformed secret_deny_globs before contacting hub.
	if _, err := Enroll(context.Background(), EnrollOptions{
		HubURL:                   "https://hub.example.com",
		Token:                    "tok",
		ExpectedOwnerFingerprint: "ed25519:00000000000000000000000000000000",
		SecretDenyGlobs:          []string{"[unclosed"},
		ConfigDir:                t.TempDir(),
	}); err == nil {
		t.Fatalf("expected Enroll to reject malformed secret_deny_globs")
	}
}

func TestEffectiveAccountsDefaultsAndYAMLOverrides(t *testing.T) {
	// 1. Nil and zero configs return safe defaults.
	var nilCfg *Config
	def := nilCfg.EffectiveAccounts()
	if !def.Enabled || !def.AllowRemoteLogin || def.KeepAliveIntervalSec != DefaultAccountsKeepAliveIntervalSec || !def.DefaultKeepAlive {
		t.Fatalf("unexpected nil EffectiveAccounts defaults: %+v", def)
	}
	zeroDef := (&Config{}).EffectiveAccounts()
	if zeroDef != def {
		t.Fatalf("expected zero Config EffectiveAccounts %+v to match nil defaults %+v", zeroDef, def)
	}

	// 2. Non-positive keepalive_interval_sec falls back to default 14400s.
	negCfg := &Config{Accounts: AccountsConfig{KeepAliveIntervalSec: -60}}
	if got := negCfg.EffectiveAccounts().KeepAliveIntervalSec; got != DefaultAccountsKeepAliveIntervalSec {
		t.Fatalf("expected fallback to %d, got %d", DefaultAccountsKeepAliveIntervalSec, got)
	}

	// 3. Explicit YAML overrides round-trip cleanly.
	cfgPath := filepath.Join(t.TempDir(), "accounts-config.yaml")
	rawYAML := `hub_url: https://hub.example.com
machine_id: m_acc
accounts:
  enabled: false
  allow_remote_login: false
  keepalive_interval_sec: 3600
  default_keepalive: false
`
	if err := os.WriteFile(cfgPath, []byte(rawYAML), 0o600); err != nil {
		t.Fatalf("write yaml: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	eff := loaded.EffectiveAccounts()
	if eff.Enabled || eff.AllowRemoteLogin || eff.KeepAliveIntervalSec != 3600 || eff.DefaultKeepAlive {
		t.Fatalf("unexpected overridden EffectiveAccounts: %+v", eff)
	}
}
