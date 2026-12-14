package updater

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cory/actrls/internal/version"
)

// Role identifies whether the updater manages a Hub or Agent Server binary.
type Role string

const (
	RoleHub   Role = "hub"
	RoleAgent Role = "agent"
)

const (
	DefaultRepo         = "66Ronghua99/ACtrls"
	DefaultHubLabel     = "com.actrls.hub"
	DefaultAgentLabel   = "com.actrls.agent"
	DefaultHubService   = "actrls-hub"
	DefaultAgentService = "actrls-agent"
	DefaultRestartDelay = 3 * time.Second

	MaxDownloadBytes = 128 << 20 // 128 MiB
	MaxEntryBytes    = 128 << 20 // 128 MiB
	MaxRedirectHops  = 5
	SmokeTestTimeout = 5 * time.Second
	DownloadTimeout  = 100 * time.Second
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

	cgnatPrefix      = netip.MustParsePrefix("100.64.0.0/10")
	ietfProtoPrefix  = netip.MustParsePrefix("192.0.0.0/24")
	benchmarkPrefix  = netip.MustParsePrefix("198.18.0.0/15")
	reservedV4Prefix = netip.MustParsePrefix("240.0.0.0/4")
)

// RestartPlan captures all paths and OS service parameters needed to execute a
// detached restart with health verification and automatic .bak rollback.
type RestartPlan struct {
	Role                Role
	BinaryPath          string
	BackupPath          string
	CompanionPath       string
	CompanionBackupPath string
	ServiceLabel        string
	ServiceName         string
	SystemdSystem       bool
	HealthURL           string
	Delay               time.Duration
	LogPath             string
}

// Options configures a shared Updater instance.
type Options struct {
	Role                 Role
	Repo                 string
	BinaryPath           string
	CompanionActrlPath   string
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
	companionActrlPath    string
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

	companionPath := strings.TrimSpace(opts.CompanionActrlPath)
	if opts.Role == RoleAgent && companionPath == "" && binPath != "" {
		companionPath = filepath.Join(filepath.Dir(binPath), "actrl")
	} else if companionPath != "" {
		companionPath = filepath.Clean(companionPath)
	}

	logPath := strings.TrimSpace(opts.LogPath)
	if logPath == "" {
		if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
			logPath = filepath.Join(home, ".actrl", "logs", "self-update.log")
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

	return &Updater{
		opts:                  opts,
		repo:                  repo,
		binaryPath:            binPath,
		companionActrlPath:    companionPath,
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
	}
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
	if u.opts.Role == RoleAgent && u.companionActrlPath != "" {
		compDir := filepath.Dir(u.companionActrlPath)
		if compDir != binDir {
			if err := checkDirWritable(compDir); err != nil {
				return false, fmt.Sprintf("companion actrl directory %s is not writable: %v", compDir, err)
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

	stagedMain, stagedActrl, err := u.extractAllowlisted(tmpTarPath)
	if err != nil {
		return nil, err
	}
	keepMain := false
	keepActrl := false
	defer func() {
		if !keepMain && stagedMain != "" {
			_ = os.Remove(stagedMain)
		}
		if !keepActrl && stagedActrl != "" {
			_ = os.Remove(stagedActrl)
		}
	}()

	if err := u.runSmokeTest(ctx, stagedMain, "serve", "-h"); err != nil {
		return nil, fmt.Errorf("smoke test failed for %s: %w", filepath.Base(u.binaryPath), err)
	}
	if stagedActrl != "" {
		if err := u.runSmokeTest(ctx, stagedActrl, "--help"); err != nil {
			return nil, fmt.Errorf("smoke test failed for actrl: %w", err)
		}
	}

	backupPath := u.binaryPath + ".bak"
	if err := copyFileAtomic(u.binaryPath, backupPath, 0o755); err != nil {
		return nil, fmt.Errorf("backup current binary: %w", err)
	}

	var companionBackupPath string
	companionSwapped := false
	if stagedActrl != "" {
		if info, statErr := os.Stat(u.companionActrlPath); statErr == nil && info.Mode().IsRegular() {
			companionBackupPath = u.companionActrlPath + ".bak"
			if err := copyFileAtomic(u.companionActrlPath, companionBackupPath, 0o755); err != nil {
				return nil, fmt.Errorf("backup companion actrl binary: %w", err)
			}
		}
		if err := os.Rename(stagedActrl, u.companionActrlPath); err != nil {
			return nil, fmt.Errorf("swap companion actrl binary: %w", err)
		}
		keepActrl = true
		companionSwapped = true
	}

	if err := os.Rename(stagedMain, u.binaryPath); err != nil {
		if companionSwapped {
			if companionBackupPath != "" {
				_ = copyFileAtomic(companionBackupPath, u.companionActrlPath, 0o755)
			} else {
				_ = os.Remove(u.companionActrlPath)
			}
		}
		return nil, fmt.Errorf("swap target binary: %w", err)
	}
	keepMain = true

	plan := RestartPlan{
		Role:                u.opts.Role,
		BinaryPath:          u.binaryPath,
		BackupPath:          backupPath,
		CompanionPath:       "",
		CompanionBackupPath: companionBackupPath,
		ServiceLabel:        u.serviceLabel,
		ServiceName:         u.serviceName,
		SystemdSystem:       u.opts.SystemdSystem,
		HealthURL:           strings.TrimSpace(u.opts.HealthURL),
		Delay:               u.restartDelay,
		LogPath:             u.logPath,
	}
	if companionSwapped {
		plan.CompanionPath = u.companionActrlPath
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
				_ = copyFileAtomic(companionBackupPath, u.companionActrlPath, 0o755)
			} else {
				_ = os.Remove(u.companionActrlPath)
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
	f, err := os.CreateTemp(dir, ".actrl-write-check-*")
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

func (u *Updater) httpClient() *http.Client {
	var base http.Client
	if u.opts.HTTPClient != nil {
		base = *u.opts.HTTPClient
		if base.Timeout <= 0 {
			base.Timeout = DownloadTimeout
		}
	} else {
		base = http.Client{
			Timeout: DownloadTimeout,
			Transport: &http.Transport{
				Proxy:                 nil,
				DialContext:           safePublicDialContext,
				ForceAttemptHTTP2:     true,
				MaxIdleConns:          4,
				IdleConnTimeout:       30 * time.Second,
				TLSHandshakeTimeout:   15 * time.Second,
				ResponseHeaderTimeout: 30 * time.Second,
				TLSClientConfig: &tls.Config{
					MinVersion: tls.VersionTLS12,
				},
			},
		}
	}
	base.CheckRedirect = u.checkRedirect
	return &base
}

func (u *Updater) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > MaxRedirectHops {
		return fmt.Errorf("exceeded maximum redirect hops (%d)", MaxRedirectHops)
	}
	if req.URL == nil || req.URL.Host == "" || req.URL.User != nil {
		return fmt.Errorf("redirect target has invalid URL")
	}
	if !u.allowInsecureTestHTTP && !strings.EqualFold(req.URL.Scheme, "https") {
		return fmt.Errorf("redirect to non-HTTPS scheme %q blocked", req.URL.Scheme)
	}
	if u.allowInsecureTestHTTP && !strings.EqualFold(req.URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "http") {
		return fmt.Errorf("redirect to unsupported scheme %q blocked", req.URL.Scheme)
	}
	host := normalizeHost(req.URL.Hostname())
	if _, ok := u.allowedRedirectHosts[host]; !ok {
		return fmt.Errorf("redirect host %q is not in allowlist", host)
	}
	// Strip sensitive headers on redirect.
	req.Header.Del("Authorization")
	req.Header.Del("Cookie")
	return nil
}

func isBlockedIP(ip net.IP) bool {
	if len(ip) == 0 {
		return true
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	if !addr.IsValid() {
		return true
	}
	if addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() {
		return true
	}
	if addr.Is4() {
		if cgnatPrefix.Contains(addr) ||
			ietfProtoPrefix.Contains(addr) ||
			benchmarkPrefix.Contains(addr) ||
			reservedV4Prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func safePublicDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("invalid dial address %q: %w", address, err)
	}

	var ips []net.IP
	if parsed := net.ParseIP(host); parsed != nil {
		ips = []net.IP{parsed}
	} else {
		resolved, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, fmt.Errorf("resolve host %q: %w", host, err)
		}
		if len(resolved) == 0 {
			return nil, fmt.Errorf("no IP addresses resolved for %q", host)
		}
		ips = make([]net.IP, 0, len(resolved))
		for _, r := range resolved {
			ips = append(ips, r.IP)
		}
	}

	// Reject the entire connection if any resolved IP is non-public (SSRF / DNS rebinding defense).
	for _, ip := range ips {
		if isBlockedIP(ip) {
			return nil, fmt.Errorf("refusing connection to non-public IP %s for host %q", ip.String(), host)
		}
	}

	dialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	var lastErr error
	for _, ip := range ips {
		conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	return nil, lastErr
}

func (u *Updater) downloadAndVerify(ctx context.Context, assetURL string, expectedSHA256 []byte, tempDir string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, assetURL, nil)
	if err != nil {
		return "", fmt.Errorf("build download request: %w", err)
	}
	req.Header.Set("Accept", "application/octet-stream")
	req.Header.Set("User-Agent", "actrls-updater/"+version.Current().Version)

	client := u.httpClient()
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("download release asset: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download release asset: unexpected HTTP status %d", resp.StatusCode)
	}
	if resp.ContentLength > u.maxDownloadBytes {
		return "", fmt.Errorf("release asset size %d exceeds maximum allowed %d bytes", resp.ContentLength, u.maxDownloadBytes)
	}

	tmpFile, err := os.CreateTemp(tempDir, ".actrl-update-*.tar.gz")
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

	hasher := sha256.New()
	limited := io.LimitReader(resp.Body, u.maxDownloadBytes+1)
	written, err := io.Copy(io.MultiWriter(tmpFile, hasher), limited)
	if err != nil {
		return "", fmt.Errorf("stream release asset: %w", err)
	}
	if written == 0 {
		return "", fmt.Errorf("release asset is empty")
	}
	if written > u.maxDownloadBytes {
		return "", fmt.Errorf("release asset exceeds maximum allowed size (%d bytes)", u.maxDownloadBytes)
	}
	if err := tmpFile.Close(); err != nil {
		return "", fmt.Errorf("close temp archive: %w", err)
	}

	actualSum := hasher.Sum(nil)
	if subtle.ConstantTimeCompare(actualSum, expectedSHA256) != 1 {
		return "", fmt.Errorf("sha256 mismatch: got %x, expected %x", actualSum, expectedSHA256)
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
		return map[string]string{
			"agent-server": u.binaryPath,
			"actrl":        u.companionActrlPath,
		}, "agent-server"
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

func (u *Updater) extractAllowlisted(archivePath string) (stagedMain string, stagedActrl string, err error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return "", "", fmt.Errorf("open verified archive: %w", err)
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", "", fmt.Errorf("open gzip stream: %w", err)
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
		if stagedActrl != "" {
			_ = os.Remove(stagedActrl)
			stagedActrl = ""
		}
	}

	for {
		hdr, nextErr := tr.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			cleanup()
			return "", "", fmt.Errorf("read tar header: %w", nextErr)
		}

		if hdr.Typeflag != tar.TypeReg {
			cleanup()
			return "", "", fmt.Errorf("unsupported tar entry type %q for %q (only regular files allowed)", string(hdr.Typeflag), hdr.Name)
		}

		cleanName, nameErr := validateTarEntryName(hdr.Name)
		if nameErr != nil {
			cleanup()
			return "", "", nameErr
		}

		targetPath, ok := allowed[cleanName]
		if !ok || targetPath == "" {
			cleanup()
			return "", "", fmt.Errorf("unexpected tar entry %q not in allowlist", hdr.Name)
		}
		if seen[cleanName] {
			cleanup()
			return "", "", fmt.Errorf("duplicate tar entry %q", cleanName)
		}
		seen[cleanName] = true

		if hdr.Size < 0 || hdr.Size > u.maxEntryBytes {
			cleanup()
			return "", "", fmt.Errorf("tar entry %q size %d exceeds limit %d", cleanName, hdr.Size, u.maxEntryBytes)
		}

		stagedPath := fmt.Sprintf("%s.new.%d", targetPath, pid)
		if err := extractSingleEntry(tr, stagedPath, u.maxEntryBytes); err != nil {
			cleanup()
			return "", "", fmt.Errorf("extract %q: %w", cleanName, err)
		}

		if cleanName == required {
			stagedMain = stagedPath
		} else if cleanName == "actrl" {
			stagedActrl = stagedPath
		}
	}

	if err := gz.Close(); err != nil {
		cleanup()
		return "", "", fmt.Errorf("verify gzip footer: %w", err)
	}

	if stagedMain == "" {
		cleanup()
		return "", "", fmt.Errorf("archive missing required binary %q", required)
	}

	return stagedMain, stagedActrl, nil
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
	tmp, err := os.CreateTemp(dir, ".actrl-bak-tmp-*")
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
