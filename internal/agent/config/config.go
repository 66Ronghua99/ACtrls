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
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/fspolicy"
	"github.com/66Ronghua99/Hydra/internal/crypto"
	"github.com/66Ronghua99/Hydra/internal/updater"
	"gopkg.in/yaml.v3"
)

const (
	ModeControl  = "control"
	ModeReadOnly = "readonly"

	DefaultRuntimeIdleEvictSec = 1800 // 30 minutes

	DefaultCheckpointMaxFiles      = 20000
	DefaultCheckpointMaxMB         = 200
	DefaultCheckpointTimeoutSec    = 10
	DefaultCheckpointMaxPerSession = 50

	DefaultAccountsKeepAliveIntervalSec = 14400 // 4 hours

	DefaultUpdateRepo   = "66Ronghua99/Hydra"
	legacyUpdateRepo    = "66Ronghua99/ACtrls"
	DefaultServiceLabel = "com.hydra.agent"
	DefaultServiceName  = "hydra-agent"

	maxEnrollResponseBytes = 1 << 20 // 1 MiB
)

type CheckpointConfig struct {
	Enabled       *bool `yaml:"enabled,omitempty"`
	MaxFiles      int   `yaml:"max_files,omitempty"`
	MaxMB         int   `yaml:"max_mb,omitempty"`
	TimeoutSec    int   `yaml:"timeout_sec,omitempty"`
	MaxPerSession int   `yaml:"max_per_session,omitempty"`
}

type EffectiveCheckpointConfig struct {
	Enabled       bool
	MaxFiles      int
	MaxMB         int
	TimeoutSec    int
	MaxPerSession int
}

type AccountsConfig struct {
	Enabled              *bool `yaml:"enabled,omitempty"`
	AllowRemoteLogin     *bool `yaml:"allow_remote_login,omitempty"`
	KeepAliveIntervalSec int   `yaml:"keepalive_interval_sec,omitempty"`
	DefaultKeepAlive     *bool `yaml:"default_keepalive,omitempty"`
}

type EffectiveAccountsConfig struct {
	Enabled              bool
	AllowRemoteLogin     bool
	KeepAliveIntervalSec int
	DefaultKeepAlive     bool
}

type CLIPolicy struct {
	DefaultPermission    string   `yaml:"default_permission"` // "default" | "workspace-write" | "full-access"
	AllowFullAccess      bool     `yaml:"allow_full_access"`
	BinaryPath           string   `yaml:"binary_path,omitempty"`
	AllowedModels        []string `yaml:"allowed_models,omitempty"`
	DisableNativeRuntime bool     `yaml:"disable_native_runtime,omitempty"`
}

type Config struct {
	HubURL              string               `yaml:"hub_url"`
	MachineID           string               `yaml:"machine_id"`
	MachineName         string               `yaml:"machine_name"`
	OwnerPubKey         string               `yaml:"owner_pubkey"`
	Mode                string               `yaml:"mode"`
	AllowedRoots        []string             `yaml:"allowed_roots"`
	EnabledCLIs         []string             `yaml:"enabled_clis"`
	CLIPolicies         map[string]CLIPolicy `yaml:"cli_policies"`
	IdleThresholdSec    int                  `yaml:"idle_threshold_sec"`
	GraceWindowSec      int                  `yaml:"grace_window_sec"`
	SecretDenyGlobs     []string             `yaml:"secret_deny_globs"`
	RuntimeIdleEvictSec int                  `yaml:"runtime_idle_evict_sec,omitempty"`
	Checkpoints         CheckpointConfig     `yaml:"checkpoints,omitempty"`
	Accounts            AccountsConfig       `yaml:"accounts,omitempty"`
	UpdateRepo          string                `yaml:"update_repo,omitempty"`
	ServiceLabel        string                `yaml:"service_label,omitempty"`
	ServiceName         string                `yaml:"service_name,omitempty"`
	Network             updater.NetworkConfig `yaml:"network,omitempty"`
}

// EffectiveCheckpoints returns checkpoint settings with safe defaults applied.
func (c *Config) EffectiveCheckpoints() EffectiveCheckpointConfig {
	eff := EffectiveCheckpointConfig{
		Enabled:       true,
		MaxFiles:      DefaultCheckpointMaxFiles,
		MaxMB:         DefaultCheckpointMaxMB,
		TimeoutSec:    DefaultCheckpointTimeoutSec,
		MaxPerSession: DefaultCheckpointMaxPerSession,
	}
	if c == nil {
		return eff
	}
	if c.Checkpoints.Enabled != nil {
		eff.Enabled = *c.Checkpoints.Enabled
	}
	if c.Checkpoints.MaxFiles > 0 {
		eff.MaxFiles = c.Checkpoints.MaxFiles
	}
	if c.Checkpoints.MaxMB > 0 {
		eff.MaxMB = c.Checkpoints.MaxMB
	}
	if c.Checkpoints.TimeoutSec > 0 {
		eff.TimeoutSec = c.Checkpoints.TimeoutSec
	}
	if c.Checkpoints.MaxPerSession > 0 {
		eff.MaxPerSession = c.Checkpoints.MaxPerSession
	}
	return eff
}

// EffectiveAccounts returns CLI account management settings with safe defaults applied.
func (c *Config) EffectiveAccounts() EffectiveAccountsConfig {
	eff := EffectiveAccountsConfig{
		Enabled:              true,
		AllowRemoteLogin:     true,
		KeepAliveIntervalSec: DefaultAccountsKeepAliveIntervalSec,
		DefaultKeepAlive:     true,
	}
	if c == nil {
		return eff
	}
	if c.Accounts.Enabled != nil {
		eff.Enabled = *c.Accounts.Enabled
	}
	if c.Accounts.AllowRemoteLogin != nil {
		eff.AllowRemoteLogin = *c.Accounts.AllowRemoteLogin
	}
	if c.Accounts.KeepAliveIntervalSec > 0 {
		eff.KeepAliveIntervalSec = c.Accounts.KeepAliveIntervalSec
	}
	if c.Accounts.DefaultKeepAlive != nil {
		eff.DefaultKeepAlive = *c.Accounts.DefaultKeepAlive
	}
	return eff
}

// EffectiveRuntimeIdleEvictSec returns the configured native runtime idle eviction TTL or the 30-minute default.
func (c *Config) EffectiveRuntimeIdleEvictSec() int {
	if c == nil || c.RuntimeIdleEvictSec <= 0 {
		return DefaultRuntimeIdleEvictSec
	}
	return c.RuntimeIdleEvictSec
}

// EffectiveNetworkConfig resolves the effective machine network acceleration config
// and its source using precedence: config > flag > env > default.
func (c *Config) EffectiveNetworkConfig(cliOverride *updater.NetworkConfig) (updater.NetworkConfig, string) {
	if c != nil && strings.TrimSpace(string(c.Network.Mode)) != "" {
		return normalizeIfValidNetworkConfig(c.Network), "config"
	}
	if cliOverride != nil && hasNetworkConfigOverride(*cliOverride) {
		return normalizeIfValidNetworkConfig(*cliOverride), "flag"
	}
	envCfg := updater.NetworkConfig{
		Mode:      updater.NetworkMode(getenvFallback("HYDRA_UPDATE_MODE", "ACTRLS_UPDATE_MODE")),
		ProxyURL:  getenvFallback("HYDRA_UPDATE_PROXY", "ACTRLS_UPDATE_PROXY"),
		MirrorURL: getenvFallback("HYDRA_UPDATE_MIRROR", "ACTRLS_UPDATE_MIRROR"),
		NoProxy:   getenvFallback("HYDRA_NO_PROXY", "ACTRLS_NO_PROXY"),
	}
	if hasNetworkConfigOverride(envCfg) {
		return normalizeIfValidNetworkConfig(envCfg), "env"
	}
	return updater.NetworkConfig{Mode: updater.NetworkModeDirect}, "default"
}

func hasNetworkConfigOverride(cfg updater.NetworkConfig) bool {
	return strings.TrimSpace(string(cfg.Mode)) != "" ||
		strings.TrimSpace(cfg.ProxyURL) != "" ||
		strings.TrimSpace(cfg.MirrorURL) != "" ||
		strings.TrimSpace(cfg.NoProxy) != "" ||
		cfg.ApplyToRuntimes
}

func normalizeIfValidNetworkConfig(raw updater.NetworkConfig) updater.NetworkConfig {
	if strings.TrimSpace(string(raw.Mode)) == "" {
		proxyTrim := strings.TrimSpace(raw.ProxyURL)
		mirrorTrim := strings.TrimSpace(raw.MirrorURL)
		switch {
		case proxyTrim != "" && mirrorTrim == "":
			raw.Mode = updater.NetworkModeProxy
		case mirrorTrim != "" && proxyTrim == "":
			raw.Mode = updater.NetworkModeMirror
		}
	}
	if updater.ValidateNetworkConfig(raw, false) == nil {
		return updater.NormalizeNetworkConfig(raw)
	}
	return raw
}

// BuildRuntimeProxyEnv returns uppercase and lowercase proxy environment variables
// for spawned CLI runtime child processes when proxy mode is active and enabled for
// runtimes. Loopback addresses and the Hub hostname are always added to NO_PROXY.
func BuildRuntimeProxyEnv(netCfg updater.NetworkConfig, hubURL string) []string {
	if updater.NetworkMode(strings.TrimSpace(string(netCfg.Mode))) != updater.NetworkModeProxy {
		return nil
	}
	if !netCfg.ApplyToRuntimes {
		return nil
	}
	if strings.TrimSpace(netCfg.ProxyURL) == "" {
		return nil
	}
	if err := updater.ValidateNetworkConfig(netCfg, false); err != nil {
		return nil
	}
	norm := updater.NormalizeNetworkConfig(netCfg)

	var noProxyEntries []string
	seen := make(map[string]struct{})
	addNoProxy := func(entry string) {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			return
		}
		key := strings.ToLower(trimmed)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		noProxyEntries = append(noProxyEntries, trimmed)
	}

	addNoProxy("127.0.0.1")
	addNoProxy("localhost")
	addNoProxy("::1")

	if rawHub := strings.TrimSpace(hubURL); rawHub != "" {
		if u, err := url.Parse(rawHub); err == nil && u.Host != "" {
			if host := strings.TrimSpace(u.Hostname()); host != "" {
				addNoProxy(strings.ToLower(host))
			}
		}
	}

	if norm.NoProxy != "" {
		for _, item := range strings.Split(norm.NoProxy, ",") {
			addNoProxy(item)
		}
	}

	noProxy := strings.Join(noProxyEntries, ",")
	proxyURL := norm.ProxyURL
	return []string{
		"HTTP_PROXY=" + proxyURL,
		"http_proxy=" + proxyURL,
		"HTTPS_PROXY=" + proxyURL,
		"https_proxy=" + proxyURL,
		"ALL_PROXY=" + proxyURL,
		"all_proxy=" + proxyURL,
		"NO_PROXY=" + noProxy,
		"no_proxy=" + noProxy,
	}
}

func DefaultAllowedRoots() []string {
	return []string{string(filepath.Separator)}
}

var defaultDeniedDirNames = map[string]bool{
	".ssh":       true,
	".gnupg":     true,
	".aws":       true,
	".kube":      true,
	".hydra":     true,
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
	".hydra",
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
	return fspolicy.DefaultSecretDenyGlobs()
}

// HasUnrestrictedRoot reports whether any configured allowed_roots entry resolves
// to the OS filesystem root ("/" or drive root).
func (c *Config) HasUnrestrictedRoot() bool {
	if c == nil {
		return false
	}
	for _, r := range c.AllowedRoots {
		if fspolicy.IsFilesystemRoot(r) {
			return true
		}
	}
	return false
}

func getenvFallback(primary, legacy string) string {
	if v := strings.TrimSpace(os.Getenv(primary)); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv(legacy))
}

// DefaultConfigDir returns the Hydra agent data directory (~/.hydra).
// For backward compatibility during migration from ACtrls, if ~/.hydra/config.yaml
// does not exist while legacy ~/.actrl/config.yaml does exist, it returns ~/.actrl
// so existing enrolled hosts continue operating seamlessly on upgrade.
func DefaultConfigDir() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ".hydra"
	}
	hydraDir := filepath.Join(home, ".hydra")
	if _, err := os.Stat(filepath.Join(hydraDir, "config.yaml")); err == nil {
		return hydraDir
	}
	legacyDir := filepath.Join(home, ".actrl")
	if _, err := os.Stat(filepath.Join(legacyDir, "config.yaml")); err == nil {
		return legacyDir
	}
	return hydraDir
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
	if err := validateAndApplyDefaults(&cfg, false, path); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func Save(path string, cfg *Config) error {
	if cfg == nil {
		return fmt.Errorf("config must not be nil")
	}
	if err := validateAndApplyDefaults(cfg, true, path); err != nil {
		return err
	}
	out, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	return writeFileAtomic(path, out, 0o600)
}

func validateAndApplyDefaults(cfg *Config, strictGlobs bool, sourcePath string) error {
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
	if cfg.RuntimeIdleEvictSec <= 0 {
		cfg.RuntimeIdleEvictSec = DefaultRuntimeIdleEvictSec
	}
	if strictGlobs {
		if err := fspolicy.ValidateSecretDenyGlobs(cfg.SecretDenyGlobs); err != nil {
			return err
		}
	}
	mergedGlobs, droppedGlobs := fspolicy.MergeSecretDenyGlobs(cfg.SecretDenyGlobs)
	if len(droppedGlobs) > 0 {
		log.Printf("WARNING: dropping malformed secret_deny_globs %v from %s", droppedGlobs, sourcePath)
	}
	cfg.SecretDenyGlobs = mergedGlobs
	if cfg.CLIPolicies == nil {
		cfg.CLIPolicies = map[string]CLIPolicy{
			"codex":     {DefaultPermission: "workspace-write", AllowFullAccess: true},
			"omp":       {DefaultPermission: "workspace-write", AllowFullAccess: true},
			"kimi-code": {DefaultPermission: "workspace-write", AllowFullAccess: true},
			"agy":       {DefaultPermission: "default", AllowFullAccess: true},
		}
	}
	cfg.UpdateRepo = strings.TrimSpace(cfg.UpdateRepo)
	if cfg.UpdateRepo == "" || strings.EqualFold(cfg.UpdateRepo, legacyUpdateRepo) {
		cfg.UpdateRepo = DefaultUpdateRepo
	}
	cfg.ServiceLabel = strings.TrimSpace(cfg.ServiceLabel)
	if cfg.ServiceLabel == "" {
		cfg.ServiceLabel = DefaultServiceLabel
	}
	cfg.ServiceName = strings.TrimSpace(cfg.ServiceName)
	if cfg.ServiceName == "" {
		cfg.ServiceName = DefaultServiceName
	}
	if err := updater.ValidateNetworkConfig(cfg.Network, false); err != nil {
		return err
	}
	// Preserve empty Network.Mode so omitted YAML falls back to CLI/env defaults,
	// while explicit mode: direct takes precedence over env/CLI defaults.
	cfg.Network.Mode = updater.NetworkMode(strings.TrimSpace(string(cfg.Network.Mode)))
	cfg.Network.ProxyURL = strings.TrimSpace(cfg.Network.ProxyURL)
	cfg.Network.MirrorURL = strings.TrimRight(strings.TrimSpace(cfg.Network.MirrorURL), "/")
	cfg.Network.NoProxy = strings.TrimSpace(cfg.Network.NoProxy)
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
	SecretDenyGlobs          []string
	EnabledCLIs              []string
	ConfigDir                string
	HTTPClient               *http.Client
}

// defaultEnrollAllowedRoots selects a safe explicit workspace root when --allowed-roots
// is omitted during enrollment, never silently populating filesystem root "/".
func defaultEnrollAllowedRoots() []string {
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		codesDir := filepath.Join(home, "codes")
		if info, statErr := os.Stat(codesDir); statErr == nil && info.IsDir() && !fspolicy.IsFilesystemRoot(codesDir) {
			return []string{filepath.Clean(codesDir)}
		}
	}
	if cwd, err := os.Getwd(); err == nil && strings.TrimSpace(cwd) != "" && !fspolicy.IsFilesystemRoot(cwd) {
		return []string{filepath.Clean(cwd)}
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" && !fspolicy.IsFilesystemRoot(home) {
		return []string{filepath.Clean(home)}
	}
	return nil
}

func Enroll(ctx context.Context, opts EnrollOptions) (*Config, error) {
	hubURL, err := validateHubURL(opts.HubURL)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.Token) == "" || strings.TrimSpace(opts.ExpectedOwnerFingerprint) == "" {
		return nil, fmt.Errorf("hub_url, token, and expected_owner_fingerprint are required")
	}
	if err := fspolicy.ValidateSecretDenyGlobs(opts.SecretDenyGlobs); err != nil {
		return nil, err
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

	var roots []string
	for _, r := range opts.AllowedRoots {
		if trimmed := strings.TrimSpace(r); trimmed != "" {
			roots = append(roots, trimmed)
		}
	}
	if len(roots) == 0 {
		roots = defaultEnrollAllowedRoots()
	}
	clis := opts.EnabledCLIs
	if len(clis) == 0 {
		clis = []string{"codex", "omp", "kimi-code", "agy"}
	}

	cfg := &Config{
		HubURL:          hubURL,
		MachineID:       out.MachineID,
		MachineName:     opts.MachineName,
		OwnerPubKey:     out.OwnerPubKey,
		Mode:            ModeControl,
		AllowedRoots:    roots,
		SecretDenyGlobs: opts.SecretDenyGlobs,
		EnabledCLIs:     clis,
	}
	if err := Save(filepath.Join(opts.ConfigDir, "config.yaml"), cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}
