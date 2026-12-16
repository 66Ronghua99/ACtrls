package updater

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/66Ronghua99/Hydra/internal/version"
)

// Role identifies whether the updater manages a Hub or Agent Server binary.
type Role string

const (
	RoleHub   Role = "hub"
	RoleAgent Role = "agent"
)

const (
	DefaultRepo         = "66Ronghua99/Hydra"
	DefaultHubLabel     = "com.hydra.hub"
	DefaultAgentLabel   = "com.hydra.agent"
	DefaultHubService   = "hydra-hub"
	DefaultAgentService = "hydra-agent"
	DefaultRestartDelay = 3 * time.Second

	MaxDownloadBytes    = 128 << 20 // 128 MiB
	MaxEntryBytes       = 128 << 20 // 128 MiB
	MaxRedirectHops     = 5
	SmokeTestTimeout    = 5 * time.Second
	DownloadTimeout     = 5 * time.Minute
	ReadStallTimeout    = 30 * time.Second
	MaxDownloadAttempts = 5
	InitialRetryBackoff = 1 * time.Second
	MaxRetryBackoff     = 10 * time.Second
)

var (
	// ErrInProgress is returned when another self-update is already executing or awaiting restart.
	ErrInProgress = errors.New("self-update already in progress")
	// ErrNotSupported is returned when the host environment cannot perform managed self-updates.
	ErrNotSupported = errors.New("self-update is not supported in this environment")
)

var (
	repoPattern         = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	serviceLabelPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	serviceNamePattern  = regexp.MustCompile(`^[A-Za-z0-9@._-]+$`)

	defaultRedirectHosts = []string{
		"github.com",
		"objects.githubusercontent.com",
		"release-assets.githubusercontent.com",
	}

	errDownloadExceedsLimit = errors.New("download exceeds maximum allowed size")
)

// RestartPlan captures all paths and OS service parameters needed to execute a
// detached restart with health verification and automatic .bak rollback.
type RestartPlan struct {
	Role                     Role
	BinaryPath               string
	BackupPath               string
	CompanionPath            string
	CompanionBackupPath      string
	ServiceLabel             string
	ServiceName              string
	SystemdSystem            bool
	PreserveDetachedChildren bool
	HealthURL                string
	Delay                    time.Duration
	LogPath                  string
}

// Options configures a shared Updater instance.
type Options struct {
	Role                 Role
	Repo                 string
	BinaryPath           string
	CompanionCLIPath     string
	ServiceLabel         string
	ServiceName          string
	SystemdSystem        bool
	HealthURL            string
	RestartDelay         time.Duration
	LogPath              string
	HTTPClient           *http.Client
	AllowedURLPrefixes   []string
	AllowedRedirectHosts []string
	SkipServiceCheck     bool
	RestartFn            func(ctx context.Context, plan RestartPlan) error
	NetworkConfig        NetworkConfig
	ReadStallTimeout     time.Duration
	RetryBackoff         time.Duration
}

// ApplyParams specifies a verified release artifact to download and apply.
type ApplyParams struct {
	Channel  string
	Version  string
	Commit   string
	AssetURL string
	SHA256   string
}

// Result summarizes an applied update awaiting detached service restart.
type Result struct {
	Status          string
	PreviousVersion string
	TargetVersion   string
	BackupPath      string
}

// Updater executes supply-chain-verified, atomic self-updates for Hub and Agent Server.
type Updater struct {
	opts                  Options
	repo                  string
	binaryPath            string
	companionCLIPath      string
	legacyCompanionPath   string
	serviceLabel          string
	serviceName           string
	restartDelay          time.Duration
	logPath               string
	allowedURLPrefixes    []string
	allowedRedirectHosts  map[string]struct{}
	allowInsecureTestHTTP bool

	maxDownloadBytes int64
	maxEntryBytes    int64
	smokeTestTimeout time.Duration
	readStallTimeout time.Duration
	retryBackoff     time.Duration

	netMu  sync.RWMutex
	netCfg NetworkConfig

	inFlight            atomic.Bool
	restartPendingUntil atomic.Int64
}

// New constructs an Updater with safe security defaults applied.
func New(opts Options) *Updater {
	repo := strings.TrimSpace(opts.Repo)
	if repo == "" {
		repo = DefaultRepo
	}

	label := strings.TrimSpace(opts.ServiceLabel)
	if label == "" {
		if opts.Role == RoleHub {
			label = DefaultHubLabel
		} else {
			label = DefaultAgentLabel
		}
	}

	serviceName := strings.TrimSpace(opts.ServiceName)
	if serviceName == "" {
		if opts.Role == RoleHub {
			serviceName = DefaultHubService
		} else {
			serviceName = DefaultAgentService
		}
	}

	delay := opts.RestartDelay
	if delay <= 0 {
		delay = DefaultRestartDelay
	}

	binPath := strings.TrimSpace(opts.BinaryPath)
	if binPath == "" {
		if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
			if resolved, evalErr := filepath.EvalSymlinks(exe); evalErr == nil && strings.TrimSpace(resolved) != "" {
				binPath = filepath.Clean(resolved)
			} else {
				binPath = filepath.Clean(exe)
			}
		}
	} else {
		binPath = filepath.Clean(binPath)
	}

	companionPath := strings.TrimSpace(opts.CompanionCLIPath)
	legacyCompanionPath := ""
	if opts.Role == RoleAgent {
		if companionPath == "" && binPath != "" {
			companionPath = filepath.Join(filepath.Dir(binPath), "hydra")
		} else if companionPath != "" {
			companionPath = filepath.Clean(companionPath)
		}
		if companionPath != "" {
			legacyCompanionPath = filepath.Join(filepath.Dir(companionPath), "actrl")
		}
	} else if companionPath != "" {
		companionPath = filepath.Clean(companionPath)
	}

	logPath := strings.TrimSpace(opts.LogPath)
	if logPath == "" {
		if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
			dataDir := filepath.Join(home, ".hydra")
			if _, err := os.Stat(filepath.Join(dataDir, "config.yaml")); err != nil {
				legacyDir := filepath.Join(home, ".actrl")
				if _, legErr := os.Stat(filepath.Join(legacyDir, "config.yaml")); legErr == nil {
					dataDir = legacyDir
				}
			}
			logPath = filepath.Join(dataDir, "logs", "self-update.log")
		} else if binPath != "" {
			logPath = filepath.Join(filepath.Dir(binPath), "self-update.log")
		}
	}

	var prefixes []string
	allowInsecureHTTP := false
	if len(opts.AllowedURLPrefixes) > 0 {
		for _, p := range opts.AllowedURLPrefixes {
			trimmed := strings.TrimSpace(p)
			if trimmed == "" {
				continue
			}
			prefixes = append(prefixes, trimmed)
			if strings.HasPrefix(strings.ToLower(trimmed), "http://") {
				allowInsecureHTTP = true
			}
		}
	} else if isValidRepo(repo) {
		prefixes = []string{fmt.Sprintf("https://github.com/%s/releases/download/", repo)}
	}

	redirectHosts := make(map[string]struct{})
	hostSource := opts.AllowedRedirectHosts
	if len(hostSource) == 0 {
		hostSource = defaultRedirectHosts
	}
	for _, h := range hostSource {
		norm := normalizeHost(h)
		if norm != "" {
			redirectHosts[norm] = struct{}{}
		}
	}

	stallTimeout := opts.ReadStallTimeout
	if stallTimeout <= 0 {
		stallTimeout = ReadStallTimeout
	}
	retryBackoff := opts.RetryBackoff
	if retryBackoff <= 0 {
		retryBackoff = InitialRetryBackoff
	}

	initialNetCfg := opts.NetworkConfig
	if ValidateNetworkConfig(initialNetCfg, allowInsecureHTTP) == nil {
		initialNetCfg = NormalizeNetworkConfig(initialNetCfg)
	}

	return &Updater{
		opts:                  opts,
		repo:                  repo,
		binaryPath:            binPath,
		companionCLIPath:      companionPath,
		legacyCompanionPath:   legacyCompanionPath,
		serviceLabel:          label,
		serviceName:           serviceName,
		restartDelay:          delay,
		logPath:               logPath,
		allowedURLPrefixes:    prefixes,
		allowedRedirectHosts:  redirectHosts,
		allowInsecureTestHTTP: allowInsecureHTTP,
		maxDownloadBytes:      MaxDownloadBytes,
		maxEntryBytes:         MaxEntryBytes,
		smokeTestTimeout:      SmokeTestTimeout,
		readStallTimeout:      stallTimeout,
		retryBackoff:          retryBackoff,
		netCfg:                initialNetCfg,
	}
}

// SetNetworkConfig validates and updates the updater's network acceleration configuration.
func (u *Updater) SetNetworkConfig(cfg NetworkConfig) error {
	if err := ValidateNetworkConfig(cfg, u.allowInsecureTestHTTP); err != nil {
		return err
	}
	norm := NormalizeNetworkConfig(cfg)
	u.netMu.Lock()
	u.netCfg = norm
	u.netMu.Unlock()
	return nil
}

// NetworkConfig returns a normalized copy of the updater's current network configuration.
func (u *Updater) NetworkConfig() NetworkConfig {
	u.netMu.RLock()
	cfg := u.netCfg
	u.netMu.RUnlock()
	return NormalizeNetworkConfig(cfg)
}

// Eligible checks whether this process can safely perform a managed self-update.
func (u *Updater) Eligible() (bool, string) {
	if u.opts.Role != RoleHub && u.opts.Role != RoleAgent {
		return false, fmt.Sprintf("unsupported updater role %q", u.opts.Role)
	}
	if u.binaryPath == "" {
		return false, "could not resolve executable binary path"
	}
	if isGoRunTempBinary(u.binaryPath) {
		return false, fmt.Sprintf("running from temporary go-build binary (%s); install a persistent service with %s", u.binaryPath, u.installScriptHint())
	}
	if err := validateServiceIdentifiers(u.serviceLabel, u.serviceName); err != nil {
		return false, err.Error()
	}
	if u.opts.HealthURL != "" {
		if err := validateHealthURL(u.opts.HealthURL); err != nil {
			return false, err.Error()
		}
	}
	if !u.opts.SkipServiceCheck {
		if ok, reason := u.checkServiceInstalled(); !ok {
			return false, reason
		}
	}
	info, err := os.Stat(u.binaryPath)
	if err != nil {
		return false, fmt.Sprintf("target binary %s not accessible: %v", u.binaryPath, err)
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Sprintf("target binary %s is not a regular file", u.binaryPath)
	}
	binDir := filepath.Dir(u.binaryPath)
	if err := checkDirWritable(binDir); err != nil {
		return false, fmt.Sprintf("binary directory %s is not writable: %v", binDir, err)
	}
	if u.opts.Role == RoleAgent && u.companionCLIPath != "" {
		compDir := filepath.Dir(u.companionCLIPath)
		if compDir != binDir {
			if err := checkDirWritable(compDir); err != nil {
				return false, fmt.Sprintf("companion CLI directory %s is not writable: %v", compDir, err)
			}
		}
	}
	return true, ""
}

// Apply downloads, verifies, smoke-tests, atomically swaps, and schedules a detached
// OS-service restart with health-check rollback.
func (u *Updater) Apply(ctx context.Context, params ApplyParams) (*Result, error) {
	if until := u.restartPendingUntil.Load(); until > 0 && time.Now().UnixNano() < until {
		return nil, ErrInProgress
	}
	if !u.inFlight.CompareAndSwap(false, true) {
		return nil, ErrInProgress
	}
	defer u.inFlight.Store(false)

	if ok, reason := u.Eligible(); !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotSupported, reason)
	}

	assetURL := strings.TrimSpace(params.AssetURL)
	if err := u.validateAssetURL(assetURL); err != nil {
		return nil, fmt.Errorf("invalid asset_url: %w", err)
	}
	expectedHash, err := parseSHA256Hex(params.SHA256)
	if err != nil {
		return nil, fmt.Errorf("invalid sha256: %w", err)
	}

	binDir := filepath.Dir(u.binaryPath)
	tmpTarPath, err := u.downloadAndVerify(ctx, assetURL, expectedHash, binDir)
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmpTarPath)

	stagedMain, stagedCompName, stagedComp, compTargetPath, err := u.extractAllowlisted(tmpTarPath)
	if err != nil {
		return nil, err
	}
	keepMain := false
	keepComp := false
	defer func() {
		if !keepMain && stagedMain != "" {
			_ = os.Remove(stagedMain)
		}
		if !keepComp && stagedComp != "" {
			_ = os.Remove(stagedComp)
		}
	}()

	if err := u.runSmokeTest(ctx, stagedMain, "serve", "-h"); err != nil {
		return nil, fmt.Errorf("smoke test failed for %s: %w", filepath.Base(u.binaryPath), err)
	}
	if stagedComp != "" {
		if err := u.runSmokeTest(ctx, stagedComp, "--help"); err != nil {
			return nil, fmt.Errorf("smoke test failed for %s: %w", stagedCompName, err)
		}
	}

	backupPath := u.binaryPath + ".bak"
	if err := copyFileAtomic(u.binaryPath, backupPath, 0o755); err != nil {
		return nil, fmt.Errorf("backup current binary: %w", err)
	}

	var companionBackupPath string
	companionSwapped := false
	if stagedComp != "" {
		if info, statErr := os.Stat(compTargetPath); statErr == nil && info.Mode().IsRegular() {
			companionBackupPath = compTargetPath + ".bak"
			if err := copyFileAtomic(compTargetPath, companionBackupPath, 0o755); err != nil {
				return nil, fmt.Errorf("backup companion %s binary: %w", stagedCompName, err)
			}
		}
		if err := os.Rename(stagedComp, compTargetPath); err != nil {
			return nil, fmt.Errorf("swap companion %s binary: %w", stagedCompName, err)
		}
		keepComp = true
		companionSwapped = true
	}

	if err := os.Rename(stagedMain, u.binaryPath); err != nil {
		if companionSwapped {
			if companionBackupPath != "" {
				_ = copyFileAtomic(companionBackupPath, compTargetPath, 0o755)
			} else {
				_ = os.Remove(compTargetPath)
			}
		}
		return nil, fmt.Errorf("swap target binary: %w", err)
	}
	keepMain = true

	effLabel := u.serviceLabel
	effService := u.serviceName
	if !u.opts.SkipServiceCheck {
		effLabel, effService, _, _ = u.resolveInstalledService()
	}

	plan := RestartPlan{
		Role:                     u.opts.Role,
		BinaryPath:               u.binaryPath,
		BackupPath:               backupPath,
		CompanionPath:            "",
		CompanionBackupPath:      companionBackupPath,
		ServiceLabel:             effLabel,
		ServiceName:              effService,
		SystemdSystem:            u.opts.SystemdSystem,
		PreserveDetachedChildren: u.opts.Role == RoleAgent,
		HealthURL:                strings.TrimSpace(u.opts.HealthURL),
		Delay:                    u.restartDelay,
		LogPath:                  u.logPath,
	}
	if companionSwapped {
		plan.CompanionPath = compTargetPath
	}

	restartFn := u.opts.RestartFn
	if restartFn == nil {
		restartFn = scheduleDetachedRestart
	}
	if err := restartFn(ctx, plan); err != nil {
		// Best-effort immediate rollback so on-disk binaries match the running process.
		_ = copyFileAtomic(backupPath, u.binaryPath, 0o755)
		if companionSwapped {
			if companionBackupPath != "" {
				_ = copyFileAtomic(companionBackupPath, compTargetPath, 0o755)
			} else {
				_ = os.Remove(compTargetPath)
			}
		}
		return nil, fmt.Errorf("schedule detached restart: %w", err)
	}

	if u.opts.RestartFn == nil {
		u.restartPendingUntil.Store(time.Now().Add(u.restartDelay + 30*time.Second).UnixNano())
	}

	return &Result{
		Status:          "restarting",
		PreviousVersion: version.Current().Version,
		TargetVersion:   strings.TrimSpace(params.Version),
		BackupPath:      backupPath,
	}, nil
}

func (u *Updater) installScriptHint() string {
	if u.opts.Role == RoleHub {
		return "scripts/install-hub-service.sh"
	}
	return "scripts/install-agent-service.sh"
}

func isValidRepo(repo string) bool {
	if !repoPattern.MatchString(repo) {
		return false
	}
	if strings.Contains(repo, "..") {
		return false
	}
	return true
}

func validateServiceIdentifiers(label, serviceName string) error {
	if !serviceLabelPattern.MatchString(label) {
		return fmt.Errorf("invalid service_label %q", label)
	}
	if !serviceNamePattern.MatchString(serviceName) {
		return fmt.Errorf("invalid service_name %q", serviceName)
	}
	return nil
}

func validateHealthURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if strings.ContainsAny(trimmed, "\r\n\x00") {
		return fmt.Errorf("invalid health_url: contains control characters")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("invalid health_url: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("invalid health_url scheme %q", parsed.Scheme)
	}
	host := normalizeHost(parsed.Hostname())
	if host == "" {
		return fmt.Errorf("invalid health_url: missing host")
	}
	if host != "localhost" {
		addr, err := netip.ParseAddr(host)
		if err != nil || !addr.Unmap().IsLoopback() {
			return fmt.Errorf("health_url host %q must be loopback", host)
		}
	}
	return nil
}

func isGoRunTempBinary(binPath string) bool {
	clean := filepath.ToSlash(filepath.Clean(binPath))
	for _, seg := range strings.Split(clean, "/") {
		if strings.HasPrefix(seg, "go-build") {
			return true
		}
	}
	return false
}

func checkDirWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".hydra-write-check-*")
	if err != nil {
		return err
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return nil
}

func parseSHA256Hex(raw string) ([]byte, error) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) != 64 {
		return nil, fmt.Errorf("expected 64 hex characters, got %d", len(trimmed))
	}
	decoded, err := hex.DecodeString(trimmed)
	if err != nil || len(decoded) != sha256.Size {
		return nil, fmt.Errorf("sha256 must be valid hex")
	}
	return decoded, nil
}

func normalizeHost(h string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
}

func hasPathTraversalSegment(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func (u *Updater) validateAssetURL(raw string) error {
	if raw == "" {
		return fmt.Errorf("asset_url is required")
	}
	if strings.ContainsAny(raw, "\r\n\x00") {
		return fmt.Errorf("asset_url contains control characters")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("parse url: %w", err)
	}
	if parsed.Host == "" || parsed.User != nil {
		return fmt.Errorf("asset_url must have a valid host without userinfo")
	}
	if parsed.Fragment != "" {
		return fmt.Errorf("asset_url must not contain a fragment")
	}
	if hasPathTraversalSegment(parsed.Path) || hasPathTraversalSegment(parsed.RawPath) {
		return fmt.Errorf("asset_url contains path traversal")
	}
	if !u.allowInsecureTestHTTP && !strings.EqualFold(parsed.Scheme, "https") {
		return fmt.Errorf("asset_url scheme %q must be https", parsed.Scheme)
	}
	if len(u.allowedURLPrefixes) == 0 {
		return fmt.Errorf("no trusted asset_url prefixes configured")
	}

	for _, pref := range u.allowedURLPrefixes {
		prefURL, err := url.Parse(pref)
		if err != nil || prefURL.Host == "" {
			continue
		}
		if !strings.EqualFold(parsed.Scheme, prefURL.Scheme) {
			continue
		}
		if !strings.EqualFold(parsed.Host, prefURL.Host) {
			continue
		}
		prefPath := prefURL.EscapedPath()
		targetPath := parsed.EscapedPath()
		cleanPref := strings.TrimSuffix(path.Clean(prefURL.Path), "/") + "/"
		cleanTarget := path.Clean(parsed.Path)
		if strings.HasPrefix(targetPath, prefPath) && len(targetPath) > len(prefPath) &&
			strings.HasPrefix(cleanTarget, cleanPref) && len(cleanTarget) > len(cleanPref) {
			return nil
		}
	}
	return fmt.Errorf("asset_url does not match any allowed prefix")
}

func (u *Updater) makeCheckRedirect(extraAllowedHost string) func(req *http.Request, via []*http.Request) error {
	extra := normalizeHost(extraAllowedHost)
	return func(req *http.Request, via []*http.Request) error {
		if len(via) > MaxRedirectHops {
			return &permanentDownloadError{err: fmt.Errorf("exceeded maximum redirect hops (%d)", MaxRedirectHops)}
		}
		if req.URL == nil || req.URL.Host == "" || req.URL.User != nil {
			return &permanentDownloadError{err: fmt.Errorf("redirect target has invalid URL")}
		}
		if !u.allowInsecureTestHTTP && !strings.EqualFold(req.URL.Scheme, "https") {
			return &permanentDownloadError{err: fmt.Errorf("redirect to non-HTTPS scheme %q blocked", req.URL.Scheme)}
		}
		if u.allowInsecureTestHTTP && !strings.EqualFold(req.URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "http") {
			return &permanentDownloadError{err: fmt.Errorf("redirect to unsupported scheme %q blocked", req.URL.Scheme)}
		}
		host := normalizeHost(req.URL.Hostname())
		_, allowed := u.allowedRedirectHosts[host]
		if !allowed && (extra == "" || host != extra) {
			return &permanentDownloadError{err: fmt.Errorf("redirect host %q is not in allowlist", host)}
		}
		// Strip sensitive headers on redirect.
		req.Header.Del("Authorization")
		req.Header.Del("Cookie")
		return nil
	}
}

func parseStrictNonNegInt64(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v < 0 {
		return 0, false
	}
	return v, true
}

// parseContentRange strictly parses "bytes <start>-<end>/<total>".
func parseContentRange(header string) (start, end, total int64, ok bool) {
	trimmed := strings.TrimSpace(header)
	if !strings.HasPrefix(trimmed, "bytes ") {
		return 0, 0, 0, false
	}
	spec := strings.TrimPrefix(trimmed, "bytes ")
	rangePart, totalPart, hasSlash := strings.Cut(spec, "/")
	if !hasSlash || strings.Contains(totalPart, "/") {
		return 0, 0, 0, false
	}
	startPart, endPart, hasDash := strings.Cut(rangePart, "-")
	if !hasDash || strings.Contains(endPart, "-") {
		return 0, 0, 0, false
	}
	s, ok1 := parseStrictNonNegInt64(startPart)
	e, ok2 := parseStrictNonNegInt64(endPart)
	t, ok3 := parseStrictNonNegInt64(totalPart)
	if !ok1 || !ok2 || !ok3 {
		return 0, 0, 0, false
	}
	if e < s || t <= 0 || e >= t {
		return 0, 0, 0, false
	}
	return s, e, t, true
}

func copyWithStallTimeout(
	dst io.Writer,
	src io.Reader,
	remainingAllowed int64,
	stallTimeout time.Duration,
	cancelAttempt context.CancelFunc,
) (written int64, stalled bool, writeErr error, readErr error) {
	var stallFired atomic.Bool
	timer := time.AfterFunc(stallTimeout, func() {
		stallFired.Store(true)
		cancelAttempt()
	})
	defer timer.Stop()

	buf := make([]byte, 32*1024)
	for {
		n, rErr := src.Read(buf)
		if n > 0 {
			timer.Reset(stallTimeout)
			if written+int64(n) > remainingAllowed {
				return written, false, nil, errDownloadExceedsLimit
			}
			wn, wErr := dst.Write(buf[:n])
			written += int64(wn)
			if wErr != nil {
				return written, false, wErr, nil
			}
			if wn != n {
				return written, false, io.ErrShortWrite, nil
			}
		}
		if rErr != nil {
			if errors.Is(rErr, io.EOF) {
				return written, false, nil, nil
			}
			return written, stallFired.Load(), nil, rErr
		}
	}
}

func (u *Updater) retryDelay(attempt int) time.Duration {
	base := u.retryBackoff
	if base <= 0 {
		base = InitialRetryBackoff
	}
	delay := base
	for i := 1; i < attempt; i++ {
		if delay >= MaxRetryBackoff/2 {
			delay = MaxRetryBackoff
			break
		}
		delay *= 2
	}
	if delay > MaxRetryBackoff {
		delay = MaxRetryBackoff
	}
	return delay
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (u *Updater) downloadAndVerify(ctx context.Context, assetURL string, expectedSHA256 []byte, tempDir string) (string, error) {
	assetURL = strings.TrimSpace(assetURL)
	if err := u.validateAssetURL(assetURL); err != nil {
		return "", fmt.Errorf("invalid asset_url: %w", err)
	}

	dlCtx, cancelDL := context.WithTimeout(ctx, DownloadTimeout)
	defer cancelDL()

	u.netMu.RLock()
	rawNetCfg := u.netCfg
	u.netMu.RUnlock()
	if err := ValidateNetworkConfig(rawNetCfg, u.allowInsecureTestHTTP); err != nil {
		return "", fmt.Errorf("invalid network config: %w", err)
	}
	netCfg := NormalizeNetworkConfig(rawNetCfg)

	requestURL := assetURL
	extraAllowedHost := ""
	if netCfg.Mode == NetworkModeMirror {
		rewritten, err := RewriteMirrorURL(netCfg.MirrorURL, assetURL)
		if err != nil {
			return "", fmt.Errorf("rewrite mirror url: %w", err)
		}
		requestURL = rewritten
		extraAllowedHost = MirrorHost(netCfg.MirrorURL)
	}

	var client http.Client
	if u.opts.HTTPClient != nil {
		client = *u.opts.HTTPClient
		client.Timeout = 0
	} else {
		tr, err := NewHTTPTransport(netCfg, u.allowInsecureTestHTTP, 15*time.Second, 30*time.Second)
		if err != nil {
			return "", fmt.Errorf("build download transport: %w", sanitizeProxyError(err, netCfg.ProxyURL))
		}
		defer tr.CloseIdleConnections()
		client = http.Client{
			Transport: tr,
			Timeout:   0,
		}
	}
	client.CheckRedirect = u.makeCheckRedirect(extraAllowedHost)

	stallTimeout := u.readStallTimeout
	if stallTimeout <= 0 {
		stallTimeout = ReadStallTimeout
	}

	tmpFile, err := os.CreateTemp(tempDir, ".hydra-update-*.tar.gz")
	if err != nil {
		return "", fmt.Errorf("create temp archive file: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmpFile.Chmod(0o600); err != nil {
		return "", fmt.Errorf("chmod temp archive: %w", err)
	}

	var (
		offset        int64
		etag          string
		lastModified  string
		expectedTotal int64 = -1
		completed     bool
		lastErr       error
	)

	resetFile := func() error {
		if err := tmpFile.Truncate(0); err != nil {
			return fmt.Errorf("truncate temp archive: %w", err)
		}
		if _, err := tmpFile.Seek(0, io.SeekStart); err != nil {
			return fmt.Errorf("seek temp archive: %w", err)
		}
		offset = 0
		etag = ""
		lastModified = ""
		expectedTotal = -1
		return nil
	}

	doAttempt := func() (done bool, fatalErr error, retryErr error) {
		attemptCtx, cancelAttempt := context.WithCancel(dlCtx)
		defer cancelAttempt()

		req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, requestURL, nil)
		if err != nil {
			return false, fmt.Errorf("build download request: %w", err), nil
		}
		req.Header.Set("Accept", "application/octet-stream")
		req.Header.Set("User-Agent", "hydra-updater/"+version.Current().Version)
		if offset > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
			if etag != "" {
				req.Header.Set("If-Range", etag)
			} else if lastModified != "" {
				req.Header.Set("If-Range", lastModified)
			}
		}

		resp, err := client.Do(req)
		if err != nil {
			var permErr *permanentDownloadError
			if errors.As(err, &permErr) {
				return false, fmt.Errorf("download release asset: %w", err), nil
			}
			return false, nil, fmt.Errorf("download release asset: %w", err)
		}
		defer resp.Body.Close()

		switch resp.StatusCode {
		case http.StatusPartialContent:
			if offset <= 0 {
				if rErr := resetFile(); rErr != nil {
					return false, rErr, nil
				}
				return false, nil, fmt.Errorf("unexpected HTTP 206 partial content without Range offset")
			}
			start, _, total, ok := parseContentRange(resp.Header.Get("Content-Range"))
			if !ok {
				if rErr := resetFile(); rErr != nil {
					return false, rErr, nil
				}
				return false, nil, fmt.Errorf("invalid Content-Range header %q on HTTP 206 response", resp.Header.Get("Content-Range"))
			}
			if total > u.maxDownloadBytes {
				return false, fmt.Errorf("release asset size %d exceeds maximum allowed %d bytes", total, u.maxDownloadBytes), nil
			}
			if start != offset || (expectedTotal >= 0 && total != expectedTotal) {
				if rErr := resetFile(); rErr != nil {
					return false, rErr, nil
				}
				return false, nil, fmt.Errorf("non-contiguous Content-Range start=%d total=%d (expected offset=%d total=%d)", start, total, offset, expectedTotal)
			}
			expectedTotal = total
			if v := strings.TrimSpace(resp.Header.Get("ETag")); v != "" {
				etag = v
			}
			if v := strings.TrimSpace(resp.Header.Get("Last-Modified")); v != "" {
				lastModified = v
			}
			if _, err := tmpFile.Seek(offset, io.SeekStart); err != nil {
				return false, fmt.Errorf("seek temp archive to %d: %w", offset, err), nil
			}

		case http.StatusOK:
			if resp.ContentLength > u.maxDownloadBytes {
				return false, fmt.Errorf("release asset size %d exceeds maximum allowed %d bytes", resp.ContentLength, u.maxDownloadBytes), nil
			}
			if rErr := resetFile(); rErr != nil {
				return false, rErr, nil
			}
			etag = strings.TrimSpace(resp.Header.Get("ETag"))
			lastModified = strings.TrimSpace(resp.Header.Get("Last-Modified"))
			expectedTotal = resp.ContentLength

		case http.StatusRequestedRangeNotSatisfiable:
			if rErr := resetFile(); rErr != nil {
				return false, rErr, nil
			}
			return false, nil, fmt.Errorf("download release asset: HTTP 416 range not satisfiable")

		case http.StatusRequestTimeout, http.StatusTooManyRequests:
			return false, nil, fmt.Errorf("download release asset: unexpected HTTP status %d", resp.StatusCode)

		default:
			if resp.StatusCode >= 500 && resp.StatusCode <= 599 {
				return false, nil, fmt.Errorf("download release asset: unexpected HTTP status %d", resp.StatusCode)
			}
			// Permanent 4xx (other than 408, 416, 429) or other non-retryable status.
			return false, fmt.Errorf("download release asset: unexpected HTTP status %d", resp.StatusCode), nil
		}

		remainingAllowed := u.maxDownloadBytes - offset
		written, stalled, wErr, rErr := copyWithStallTimeout(tmpFile, resp.Body, remainingAllowed, stallTimeout, cancelAttempt)
		offset += written

		if wErr != nil {
			return false, fmt.Errorf("write temp archive: %w", wErr), nil
		}
		if errors.Is(rErr, errDownloadExceedsLimit) {
			return false, fmt.Errorf("release asset exceeds maximum allowed size (%d bytes)", u.maxDownloadBytes), nil
		}
		if rErr != nil {
			if stalled {
				return false, nil, fmt.Errorf("download stalled after %s without data", stallTimeout)
			}
			return false, nil, fmt.Errorf("stream release asset: %w", rErr)
		}

		if expectedTotal >= 0 {
			if offset < expectedTotal {
				return false, nil, fmt.Errorf("unexpected EOF after %d of %d bytes", offset, expectedTotal)
			}
			if offset > expectedTotal {
				if resetErr := resetFile(); resetErr != nil {
					return false, resetErr, nil
				}
				return false, nil, fmt.Errorf("received %d bytes exceeding expected %d bytes", offset, expectedTotal)
			}
		}

		if offset == 0 {
			return false, fmt.Errorf("release asset is empty"), nil
		}
		return true, nil, nil
	}

	for attempt := 1; attempt <= MaxDownloadAttempts; attempt++ {
		if dlCtx.Err() != nil {
			lastErr = fmt.Errorf("download release asset: %w", dlCtx.Err())
			break
		}
		done, fatalErr, retryErr := doAttempt()
		if fatalErr != nil {
			return "", sanitizeProxyError(fatalErr, netCfg.ProxyURL)
		}
		if done {
			completed = true
			break
		}
		lastErr = retryErr
		if dlCtx.Err() != nil {
			break
		}
		if attempt < MaxDownloadAttempts {
			if err := sleepWithContext(dlCtx, u.retryDelay(attempt)); err != nil {
				lastErr = fmt.Errorf("download release asset: %w", err)
				break
			}
		}
	}

	if !completed {
		if lastErr == nil {
			lastErr = fmt.Errorf("download release asset failed after %d attempts", MaxDownloadAttempts)
		}
		return "", sanitizeProxyError(lastErr, netCfg.ProxyURL)
	}
	if offset <= 0 {
		return "", fmt.Errorf("release asset is empty")
	}
	if offset > u.maxDownloadBytes {
		return "", fmt.Errorf("release asset exceeds maximum allowed size (%d bytes)", u.maxDownloadBytes)
	}

	if _, err := tmpFile.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("rewind temp archive: %w", err)
	}
	hasher := sha256.New()
	hashedBytes, err := io.Copy(hasher, io.LimitReader(tmpFile, u.maxDownloadBytes+1))
	if err != nil {
		return "", fmt.Errorf("hash temp archive: %w", err)
	}
	if hashedBytes == 0 {
		return "", fmt.Errorf("release asset is empty")
	}
	if hashedBytes > u.maxDownloadBytes {
		return "", fmt.Errorf("release asset exceeds maximum allowed size (%d bytes)", u.maxDownloadBytes)
	}

	actualSum := hasher.Sum(nil)
	if subtle.ConstantTimeCompare(actualSum, expectedSHA256) != 1 {
		return "", fmt.Errorf("sha256 mismatch: got %x, expected %x", actualSum, expectedSHA256)
	}

	if err := tmpFile.Close(); err != nil {
		return "", fmt.Errorf("close temp archive: %w", err)
	}

	cleanup = false
	return tmpPath, nil
}

func (u *Updater) allowlistedTarEntries() (allowed map[string]string, required string) {
	switch u.opts.Role {
	case RoleHub:
		return map[string]string{
			"hub": u.binaryPath,
		}, "hub"
	case RoleAgent:
		entries := map[string]string{
			"agent-server": u.binaryPath,
		}
		if u.companionCLIPath != "" {
			entries["hydra"] = u.companionCLIPath
		}
		if u.legacyCompanionPath != "" {
			entries["actrl"] = u.legacyCompanionPath
		}
		return entries, "agent-server"
	default:
		return nil, ""
	}
}

func validateTarEntryName(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("empty tar entry name")
	}
	if strings.ContainsRune(raw, '\x00') || strings.Contains(raw, "\\") {
		return "", fmt.Errorf("invalid characters in tar entry %q", raw)
	}
	if strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("absolute path in tar entry %q not allowed", raw)
	}
	if hasPathTraversalSegment(raw) {
		return "", fmt.Errorf("path traversal in tar entry %q not allowed", raw)
	}
	cleaned := path.Clean(raw)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "/") || strings.Contains(cleaned, "/") {
		return "", fmt.Errorf("nested or invalid tar entry %q not allowed", raw)
	}
	return cleaned, nil
}

func (u *Updater) extractAllowlisted(archivePath string) (stagedMain, stagedCompName, stagedComp, compTargetPath string, err error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return "", "", "", "", fmt.Errorf("open verified archive: %w", err)
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", "", "", "", fmt.Errorf("open gzip stream: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	allowed, required := u.allowlistedTarEntries()
	seen := make(map[string]bool)
	pid := os.Getpid()

	cleanup := func() {
		if stagedMain != "" {
			_ = os.Remove(stagedMain)
			stagedMain = ""
		}
		if stagedComp != "" {
			_ = os.Remove(stagedComp)
			stagedComp = ""
			stagedCompName = ""
			compTargetPath = ""
		}
	}

	for {
		hdr, nextErr := tr.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			cleanup()
			return "", "", "", "", fmt.Errorf("read tar header: %w", nextErr)
		}

		if hdr.Typeflag != tar.TypeReg {
			cleanup()
			return "", "", "", "", fmt.Errorf("unsupported tar entry type %q for %q (only regular files allowed)", string(hdr.Typeflag), hdr.Name)
		}

		cleanName, nameErr := validateTarEntryName(hdr.Name)
		if nameErr != nil {
			cleanup()
			return "", "", "", "", nameErr
		}

		targetPath, ok := allowed[cleanName]
		if !ok || targetPath == "" {
			cleanup()
			return "", "", "", "", fmt.Errorf("unexpected tar entry %q not in allowlist", hdr.Name)
		}
		if seen[cleanName] {
			cleanup()
			return "", "", "", "", fmt.Errorf("duplicate tar entry %q", cleanName)
		}
		if cleanName != required && stagedComp != "" {
			cleanup()
			return "", "", "", "", fmt.Errorf("archive contains multiple companion binaries (%q and %q)", stagedCompName, cleanName)
		}
		seen[cleanName] = true

		if hdr.Size < 0 || hdr.Size > u.maxEntryBytes {
			cleanup()
			return "", "", "", "", fmt.Errorf("tar entry %q size %d exceeds limit %d", cleanName, hdr.Size, u.maxEntryBytes)
		}

		stagedPath := fmt.Sprintf("%s.new.%d", targetPath, pid)
		if err := extractSingleEntry(tr, stagedPath, u.maxEntryBytes); err != nil {
			cleanup()
			return "", "", "", "", fmt.Errorf("extract %q: %w", cleanName, err)
		}

		if cleanName == required {
			stagedMain = stagedPath
		} else if cleanName == "hydra" || cleanName == "actrl" {
			stagedCompName = cleanName
			stagedComp = stagedPath
			compTargetPath = targetPath
		}
	}

	if err := gz.Close(); err != nil {
		cleanup()
		return "", "", "", "", fmt.Errorf("verify gzip footer: %w", err)
	}

	if stagedMain == "" {
		cleanup()
		return "", "", "", "", fmt.Errorf("archive missing required binary %q", required)
	}

	return stagedMain, stagedCompName, stagedComp, compTargetPath, nil
}

func extractSingleEntry(r io.Reader, dstPath string, maxBytes int64) error {
	// Ensure no stale file or symlink occupies dstPath before O_EXCL creation.
	_ = os.Remove(dstPath)

	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = out.Close()
			_ = os.Remove(dstPath)
		}
	}()

	written, err := io.Copy(out, io.LimitReader(r, maxBytes+1))
	if err != nil {
		return err
	}
	if written == 0 {
		return fmt.Errorf("extracted binary is empty")
	}
	if written > maxBytes {
		return fmt.Errorf("extracted binary exceeds maximum size (%d bytes)", maxBytes)
	}
	if err := out.Chmod(0o755); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (u *Updater) runSmokeTest(ctx context.Context, binPath string, args ...string) error {
	timeout := u.smokeTestTimeout
	if timeout <= 0 {
		timeout = SmokeTestTimeout
	}
	smokeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(smokeCtx, binPath, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 512 {
			msg = msg[:512] + "..."
		}
		if msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	return nil
}

func copyFileAtomic(srcPath, dstPath string, perm os.FileMode) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()

	dir := filepath.Dir(dstPath)
	tmp, err := os.CreateTemp(dir, ".hydra-bak-tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(tmp, src); err != nil {
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// targetOS returns runtime.GOOS (exists as a small helper for readability in service checks).
func targetOS() string {
	return runtime.GOOS
}
