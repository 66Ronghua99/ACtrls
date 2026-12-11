package config

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/cory/actrls/internal/crypto"
	"gopkg.in/yaml.v3"
)

const (
	ModeControl  = "control"
	ModeReadOnly = "readonly"

	maxEnrollResponseBytes = 1 << 20 // 1 MiB
)

type CLIPolicy struct {
	DefaultPermission string `yaml:"default_permission"` // "default" | "workspace-write" | "full-access"
	AllowFullAccess   bool   `yaml:"allow_full_access"`
	BinaryPath        string `yaml:"binary_path,omitempty"`
}

type Config struct {
	HubURL           string               `yaml:"hub_url"`
	MachineID        string               `yaml:"machine_id"`
	MachineName      string               `yaml:"machine_name"`
	OwnerPubKey      string               `yaml:"owner_pubkey"`
	Mode             string               `yaml:"mode"`
	AllowedRoots     []string             `yaml:"allowed_roots"`
	EnabledCLIs      []string             `yaml:"enabled_clis"`
	CLIPolicies      map[string]CLIPolicy `yaml:"cli_policies"`
	IdleThresholdSec int                  `yaml:"idle_threshold_sec"`
	GraceWindowSec   int                  `yaml:"grace_window_sec"`
	SecretDenyGlobs  []string             `yaml:"secret_deny_globs"`
}

func DefaultSecretDenyGlobs() []string {
	return []string{
		".env*", "*.pem", "*.key", "*.p12", "*.pfx",
		"id_rsa*", "id_ed25519*",
		".npmrc", ".netrc", "credentials", "credentials.json",
	}
}

func DefaultConfigDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".actrl"
	}
	return filepath.Join(home, ".actrl")
}

func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return nil, err
	}
	if err := validateAndApplyDefaults(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func Save(path string, cfg *Config) error {
	if cfg == nil {
		return fmt.Errorf("config must not be nil")
	}
	if err := validateAndApplyDefaults(cfg); err != nil {
		return err
	}
	out, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	return writeFileAtomic(path, out, 0o600)
}

func validateAndApplyDefaults(cfg *Config) error {
	if cfg.HubURL != "" {
		normalized, err := validateHubURL(cfg.HubURL)
		if err != nil {
			return err
		}
		cfg.HubURL = normalized
	}
	if cfg.Mode == "" {
		cfg.Mode = ModeControl
	} else if cfg.Mode != ModeControl && cfg.Mode != ModeReadOnly {
		return fmt.Errorf("invalid mode %q", cfg.Mode)
	}
	if cfg.IdleThresholdSec <= 0 {
		cfg.IdleThresholdSec = 120
	}
	if cfg.GraceWindowSec <= 0 {
		cfg.GraceWindowSec = 25
	}
	if len(cfg.SecretDenyGlobs) == 0 {
		cfg.SecretDenyGlobs = DefaultSecretDenyGlobs()
	}
	if cfg.CLIPolicies == nil {
		cfg.CLIPolicies = map[string]CLIPolicy{
			"codex":     {DefaultPermission: "workspace-write", AllowFullAccess: true},
			"omp":       {DefaultPermission: "workspace-write", AllowFullAccess: true},
			"kimi-code": {DefaultPermission: "workspace-write", AllowFullAccess: true},
			"agy":       {DefaultPermission: "default", AllowFullAccess: true},
		}
	}
	return nil
}

func validateHubURL(rawURL string) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", fmt.Errorf("hub_url is required")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid hub_url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("invalid hub_url scheme %q: must be http or https", u.Scheme)
	}
	if u.Host == "" {
		return "", fmt.Errorf("invalid hub_url: missing host")
	}
	return strings.TrimRight(trimmed, "/"), nil
}

func ensureSecureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	cleanDir := filepath.Clean(dir)
	if cleanDir != "/" && cleanDir != "." && cleanDir != filepath.Clean(os.TempDir()) {
		if err := os.Chmod(cleanDir, 0o700); err != nil {
			return err
		}
	}
	return nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := ensureSecureDir(dir); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// LoadMachineKey loads an existing Ed25519 machine keypair from keyPath.
// It returns an error if the file is missing rather than generating a new key.
func LoadMachineKey(keyPath string) (ed25519.PublicKey, ed25519.PrivateKey, error) {
	raw, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, nil, fmt.Errorf("read machine key %s: %w", keyPath, err)
	}
	seed, decErr := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(string(raw)))
	if decErr != nil || len(seed) != ed25519.SeedSize {
		return nil, nil, fmt.Errorf("invalid machine key file %s", keyPath)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	clear(seed)
	return priv.Public().(ed25519.PublicKey), priv, nil
}

func LoadOrCreateMachineKey(keyPath string) (ed25519.PublicKey, ed25519.PrivateKey, error) {
	pub, priv, err := LoadMachineKey(keyPath)
	if err == nil {
		return pub, priv, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}

	pub, priv, err = crypto.GenerateEd25519Keypair()
	if err != nil {
		return nil, nil, err
	}
	seed := priv.Seed()
	encoded := base64.StdEncoding.EncodeToString(seed)
	clear(seed)
	if err := writeFileAtomic(keyPath, []byte(encoded+"\n"), 0o600); err != nil {
		return nil, nil, err
	}
	return pub, priv, nil
}

type EnrollOptions struct {
	HubURL                   string
	Token                    string
	ExpectedOwnerFingerprint string
	MachineName              string
	AllowedRoots             []string
	EnabledCLIs              []string
	ConfigDir                string
	HTTPClient               *http.Client
}

func Enroll(ctx context.Context, opts EnrollOptions) (*Config, error) {
	hubURL, err := validateHubURL(opts.HubURL)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.Token) == "" || strings.TrimSpace(opts.ExpectedOwnerFingerprint) == "" {
		return nil, fmt.Errorf("hub_url, token, and expected_owner_fingerprint are required")
	}
	if opts.ConfigDir == "" {
		opts.ConfigDir = DefaultConfigDir()
	}
	if err := ensureSecureDir(opts.ConfigDir); err != nil {
		return nil, err
	}
	if opts.MachineName == "" {
		host, _ := os.Hostname()
		if host == "" {
			host = "dev-machine"
		}
		opts.MachineName = host
	}

	keyPath := filepath.Join(opts.ConfigDir, "machine.key")
	mPub, _, err := LoadOrCreateMachineKey(keyPath)
	if err != nil {
		return nil, err
	}

	body, err := json.Marshal(map[string]string{
		"token":          opts.Token,
		"name":           opts.MachineName,
		"os":             runtime.GOOS,
		"machine_pubkey": crypto.EncodePublicKey(mPub),
	})
	if err != nil {
		return nil, err
	}

	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{
			Timeout: 15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	enrollURL := hubURL + "/api/machines/enroll"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, enrollURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("enroll rejected by hub: status %d", resp.StatusCode)
	}

	var out struct {
		MachineID   string `json:"machine_id"`
		OwnerPubKey string `json:"owner_pubkey"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxEnrollResponseBytes)).Decode(&out); err != nil {
		return nil, err
	}
	out.MachineID = strings.TrimSpace(out.MachineID)
	if out.MachineID == "" {
		return nil, fmt.Errorf("empty machine_id from hub")
	}

	ownerPub, err := crypto.DecodePublicKey(out.OwnerPubKey)
	if err != nil {
		return nil, fmt.Errorf("invalid owner_pubkey from hub: %w", err)
	}
	actualFP := crypto.PublicKeyFingerprint(ownerPub)
	if actualFP != strings.TrimSpace(opts.ExpectedOwnerFingerprint) {
		return nil, fmt.Errorf("owner public key fingerprint mismatch: got %s want %s (possible MITM)", actualFP, opts.ExpectedOwnerFingerprint)
	}

	roots := opts.AllowedRoots
	if len(roots) == 0 {
		home, _ := os.UserHomeDir()
		roots = []string{filepath.Join(home, "codes")}
	}
	clis := opts.EnabledCLIs
	if len(clis) == 0 {
		clis = []string{"codex", "omp", "kimi-code", "agy"}
	}

	cfg := &Config{
		HubURL:       hubURL,
		MachineID:    out.MachineID,
		MachineName:  opts.MachineName,
		OwnerPubKey:  out.OwnerPubKey,
		Mode:         ModeControl,
		AllowedRoots: roots,
		EnabledCLIs:  clis,
	}
	if err := Save(filepath.Join(opts.ConfigDir, "config.yaml"), cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}
