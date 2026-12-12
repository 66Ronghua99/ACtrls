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

	DefaultManagedTmuxSession    = "actrls-managed"
	DefaultTmuxIdleReapSec       = 86400 // 24 hours
	DefaultMaxManagedTmuxWindows = 8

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
	IdleThresholdSec      int      `yaml:"idle_threshold_sec"`
	GraceWindowSec        int      `yaml:"grace_window_sec"`
	SecretDenyGlobs       []string `yaml:"secret_deny_globs"`
	AllowManagedTmux      *bool    `yaml:"allow_managed_tmux,omitempty"`
	ManagedTmuxSession    string   `yaml:"managed_tmux_session,omitempty"`
	TmuxIdleReapSec       int      `yaml:"tmux_idle_reap_sec,omitempty"`
	MaxManagedTmuxWindows int      `yaml:"max_managed_tmux_windows,omitempty"`
}

// IsManagedTmuxAllowed reports whether ACtrls-managed tmux window spawning is enabled.
// Defaults to true when omitted from config.yaml.
func (c *Config) IsManagedTmuxAllowed() bool {
	if c == nil {
		return false
	}
	if c.AllowManagedTmux == nil {
		return true
	}
	return *c.AllowManagedTmux
}

// EffectiveManagedTmuxSession returns the configured dedicated tmux session name or default.
func (c *Config) EffectiveManagedTmuxSession() string {
	if c == nil || strings.TrimSpace(c.ManagedTmuxSession) == "" {
		return DefaultManagedTmuxSession
	}
	return strings.TrimSpace(c.ManagedTmuxSession)
}

// EffectiveTmuxIdleReapSec returns the configured idle TTL in seconds or the 24h default.
func (c *Config) EffectiveTmuxIdleReapSec() int {
	if c == nil || c.TmuxIdleReapSec <= 0 {
		return DefaultTmuxIdleReapSec
	}
	return c.TmuxIdleReapSec
}

// EffectiveMaxManagedTmuxWindows returns the configured managed tmux window cap or default.
func (c *Config) EffectiveMaxManagedTmuxWindows() int {
	if c == nil || c.MaxManagedTmuxWindows <= 0 {
		return DefaultMaxManagedTmuxWindows
	}
	return c.MaxManagedTmuxWindows
}

// ValidateTmuxSessionName ensures a tmux session name is safe (ASCII alnum, '-', '_', no leading '-').
func ValidateTmuxSessionName(name string) error {
	if len(name) == 0 || len(name) > 64 {
		return fmt.Errorf("invalid managed_tmux_session %q: length must be 1..64", name)
	}
	if name[0] == '-' {
		return fmt.Errorf("invalid managed_tmux_session %q: must not start with '-'", name)
	}
	for i := 0; i < len(name); i++ {
		ch := name[i]
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_') {
			return fmt.Errorf("invalid managed_tmux_session %q: forbidden character %q", name, ch)
		}
	}
	return nil
}

func DefaultAllowedRoots() []string {
	return []string{string(filepath.Separator)}
}

var defaultDeniedDirNames = map[string]bool{
	".ssh":       true,
	".gnupg":     true,
	".aws":       true,
	".kube":      true,
	".actrl":     true,
	".docker":    true,
	".azure":     true,
	".claude":    true,
	".codex":     true,
	".gemini":    true,
	".omp":       true,
	".kimi-code": true,
}

var defaultDeniedDirNameList = []string{
	".ssh",
	".gnupg",
	".aws",
	".kube",
	".actrl",
	".docker",
	".azure",
	".claude",
	".codex",
	".gemini",
	".omp",
	".kimi-code",
}

var defaultDeniedPathPrefixes = []string{
	"/etc",
	"/private/etc",
	"/proc",
	"/sys",
	"/dev",
	"/var/db",
	"/private/var/db",
	"/root",
	"/private/var/root",
}

var defaultDeniedSubpaths = []string{
	"/.config/gh",
	"/.config/gcloud",
	"/library/keychains",
}

// DefaultDeniedDirNames returns a defensive copy of built-in sensitive
// directory names that must never be exposed in file viewers, git diffs,
// directory listings, or project sessions.
func DefaultDeniedDirNames() []string {
	out := make([]string, len(defaultDeniedDirNameList))
	copy(out, defaultDeniedDirNameList)
	return out
}

// DefaultDeniedSubpaths returns built-in multi-segment sensitive directory
// subpaths (without leading slash) for pathspec exclusions.
func DefaultDeniedSubpaths() []string {
	return []string{
		".config/gh",
		".config/gcloud",
		"library/keychains",
	}
}

// IsSensitiveDirName reports whether a single directory name is a built-in
// sensitive credential or daemon config directory that must never be exposed.
func IsSensitiveDirName(name string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(name))
	if trimmed == "" || trimmed == "." || trimmed == ".." {
		return false
	}
	return defaultDeniedDirNames[trimmed]
}

// IsSensitivePath reports whether path (checked as both its cleaned/absolute
// form and its symlink-resolved form, including dangling symlinks) traverses
// any built-in sensitive credential directory or system prefix.
func IsSensitivePath(path string) bool {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return false
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return true
	}
	abs = filepath.Clean(abs)
	if isSensitiveCleanPath(abs) {
		return true
	}
	if resolved, ok := resolvePathWithDeepestAncestor(abs, 0); ok && resolved != abs {
		if isSensitiveCleanPath(resolved) {
			return true
		}
	}
	return false
}

func isSensitiveCleanPath(cleanAbs string) bool {
	slash := filepath.ToSlash(cleanAbs)
	lowerSlash := strings.ToLower(slash)
	for _, prefix := range defaultDeniedPathPrefixes {
		if lowerSlash == prefix || strings.HasPrefix(lowerSlash, prefix+"/") {
			return true
		}
	}
	for _, sub := range defaultDeniedSubpaths {
		if strings.HasSuffix(lowerSlash, sub) || strings.Contains(lowerSlash, sub+"/") {
			return true
		}
	}
	for _, seg := range strings.Split(slash, "/") {
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		if IsSensitiveDirName(seg) {
			return true
		}
	}
	return false
}

const maxDanglingSymlinkHops = 16

func resolvePathWithDeepestAncestor(cleanAbs string, depth int) (string, bool) {
	if depth > maxDanglingSymlinkHops {
		return cleanAbs, false
	}
	if eval, err := filepath.EvalSymlinks(cleanAbs); err == nil {
		return filepath.Clean(eval), true
	}
	cur := cleanAbs
	var tail []string
	for {
		if info, err := os.Lstat(cur); err == nil && info.Mode()&os.ModeSymlink != 0 {
			linkTarget, readErr := os.Readlink(cur)
			if readErr == nil && strings.TrimSpace(linkTarget) != "" {
				next := linkTarget
				if !filepath.IsAbs(next) {
					next = filepath.Join(filepath.Dir(cur), next)
				}
				parts := make([]string, 0, len(tail)+1)
				parts = append(parts, filepath.Clean(next))
				for i := len(tail) - 1; i >= 0; i-- {
					parts = append(parts, tail[i])
				}
				rejoined := filepath.Clean(filepath.Join(parts...))
				return resolvePathWithDeepestAncestor(rejoined, depth+1)
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return cleanAbs, true
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if eval, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, eval)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Clean(filepath.Join(parts...)), true
		}
	}
}

func DefaultSecretDenyGlobs() []string {
	return []string{
		".env*", "*.pem", "*.key", "*.p12", "*.pfx",
		"id_rsa*", "id_ed25519*",
		".npmrc", ".netrc", "credentials", "credentials.json",
		"credentials.toml", "*credentials*.json",
		".git-credentials", ".pypirc", ".vault-token", ".claude.json",
		".zsh_history", ".bash_history", ".sh_history",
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
	if cfg.AllowManagedTmux == nil {
		v := true
		cfg.AllowManagedTmux = &v
	}
	if strings.TrimSpace(cfg.ManagedTmuxSession) == "" {
		cfg.ManagedTmuxSession = DefaultManagedTmuxSession
	} else {
		cfg.ManagedTmuxSession = strings.TrimSpace(cfg.ManagedTmuxSession)
	}
	if err := ValidateTmuxSessionName(cfg.ManagedTmuxSession); err != nil {
		return err
	}
	if cfg.TmuxIdleReapSec <= 0 {
		cfg.TmuxIdleReapSec = DefaultTmuxIdleReapSec
	}
	if cfg.MaxManagedTmuxWindows <= 0 {
		cfg.MaxManagedTmuxWindows = DefaultMaxManagedTmuxWindows
	}
	if len(cfg.AllowedRoots) == 0 {
		cfg.AllowedRoots = DefaultAllowedRoots()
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
		roots = DefaultAllowedRoots()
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
