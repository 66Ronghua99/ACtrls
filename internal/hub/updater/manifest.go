package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/66Ronghua99/Hydra/internal/hub/relay"
	"github.com/66Ronghua99/Hydra/internal/hub/store"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	selfupdater "github.com/66Ronghua99/Hydra/internal/updater"
	"github.com/66Ronghua99/Hydra/internal/version"
)

const (
	DefaultReleaseCacheTTL = 10 * time.Minute
	ManifestFetchTimeout   = 15 * time.Second
	MaxManifestBytes       = 2 << 20 // 2 MiB
	MaxManifestRedirects   = 5

	DefaultAPIBaseURL      = "https://api.github.com"
	DefaultDownloadBaseURL = "https://github.com"
)

var (
	errHTTPNotFound = errors.New("not found")

	repoSlugPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

	defaultManifestHosts = []string{
		"api.github.com",
		"github.com",
		"objects.githubusercontent.com",
		"release-assets.githubusercontent.com",
	}
)

// Store defines the strictly read-only Hub store methods used by internal/hub/updater.
// Pure Relay Hub invariant: manifest caches, versions, and rollouts are never persisted to disk.
type Store interface {
	GetOwner() (*store.OwnerAuth, error)
	ListMachines() ([]store.MachineRecord, error)
}

// MachineRouter defines the Hub relay operations needed for update checks and fleet rollouts.
type MachineRouter interface {
	ListMachineRuntimeMeta() map[string]relay.MachineRuntimeMeta
	CallMachineRPC(ctx context.Context, machineID, action string, payload json.RawMessage) (protocol.WireFrame, error)
	BroadcastEvent(action string, payload any) int
}

// HubApplier abstracts the local Hub self-updater (*internal/updater.Updater).
type HubApplier interface {
	Eligible() (bool, string)
	Apply(ctx context.Context, params selfupdater.ApplyParams) (*selfupdater.Result, error)
}

// RolloutSnapshotProvider returns the currently active in-memory rollout snapshot, if any.
type RolloutSnapshotProvider interface {
	ActiveSnapshot() *protocol.FleetUpdateSnapshot
}

// ManifestOptions configures a ManifestService instance.
type ManifestOptions struct {
	Repo            string
	Store           Store
	Router          MachineRouter
	HubUpdater      HubApplier
	Rollouts        RolloutSnapshotProvider
	ReleaseCacheTTL time.Duration
	HTTPClient      *http.Client
	NetworkConfig   selfupdater.NetworkConfig
	APIBaseURL      string
	DownloadBaseURL string
	AllowedHosts    []string
	CurrentVersion  func() version.Info
	Now             func() time.Time
}

// ManifestService fetches and caches release/dev manifests strictly in Hub RAM
// and computes update eligibility for Hub and registered machines.
type ManifestService struct {
	repo                  string
	store                 Store
	router                MachineRouter
	hubUpdater            HubApplier
	rollouts              RolloutSnapshotProvider
	releaseCacheTTL       time.Duration
	customHTTPClient      *http.Client
	apiBaseURL            string
	downloadBaseURL       string
	allowedHosts          map[string]struct{}
	allowInsecureTestHTTP bool
	currentVersion        func() version.Info
	now                   func() time.Time

	mu              sync.Mutex
	netCfg          selfupdater.NetworkConfig
	netTransport    *http.Transport
	netConfigGen    uint64
	releaseCache    *protocol.UpdateManifest
	releaseCachedAt time.Time
}

// NewManifestService constructs an in-memory ManifestService with SSRF and size protections.
func NewManifestService(opts ManifestOptions) *ManifestService {
	repo := strings.TrimSpace(opts.Repo)
	if repo == "" {
		repo = selfupdater.DefaultRepo
	}

	ttl := opts.ReleaseCacheTTL
	if ttl <= 0 {
		ttl = DefaultReleaseCacheTTL
	}

	apiBase := strings.TrimRight(strings.TrimSpace(opts.APIBaseURL), "/")
	if apiBase == "" {
		apiBase = DefaultAPIBaseURL
	}
	dlBase := strings.TrimRight(strings.TrimSpace(opts.DownloadBaseURL), "/")
	if dlBase == "" {
		dlBase = DefaultDownloadBaseURL
	}

	allowInsecureHTTP := false
	hosts := make(map[string]struct{})
	if len(opts.AllowedHosts) > 0 {
		for _, h := range opts.AllowedHosts {
			if norm := normalizeHost(h); norm != "" {
				hosts[norm] = struct{}{}
			}
		}
	} else {
		for _, h := range defaultManifestHosts {
			hosts[normalizeHost(h)] = struct{}{}
		}
	}

	// If explicit test base URLs are supplied, include their hosts (and http scheme when used).
	if strings.TrimSpace(opts.APIBaseURL) != "" {
		if u, err := url.Parse(apiBase); err == nil && u.Hostname() != "" {
			hosts[normalizeHost(u.Hostname())] = struct{}{}
			if strings.EqualFold(u.Scheme, "http") {
				allowInsecureHTTP = true
			}
		}
	}
	if strings.TrimSpace(opts.DownloadBaseURL) != "" {
		if u, err := url.Parse(dlBase); err == nil && u.Hostname() != "" {
			hosts[normalizeHost(u.Hostname())] = struct{}{}
			if strings.EqualFold(u.Scheme, "http") {
				allowInsecureHTTP = true
			}
		}
	}

	curVerFn := opts.CurrentVersion
	if curVerFn == nil {
		curVerFn = version.Current
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	initialNetCfg := opts.NetworkConfig
	var initialTransport *http.Transport
	if selfupdater.ValidateNetworkConfig(initialNetCfg, allowInsecureHTTP) == nil {
		initialNetCfg = selfupdater.NormalizeNetworkConfig(initialNetCfg)
		if opts.HTTPClient == nil {
			if tr, err := selfupdater.NewHTTPTransport(initialNetCfg, allowInsecureHTTP, 10*time.Second, ManifestFetchTimeout); err == nil {
				initialTransport = tr
			}
		}
	}

	svc := &ManifestService{
		repo:                  repo,
		store:                 opts.Store,
		router:                opts.Router,
		hubUpdater:            opts.HubUpdater,
		rollouts:              opts.Rollouts,
		releaseCacheTTL:       ttl,
		apiBaseURL:            apiBase,
		downloadBaseURL:       dlBase,
		allowedHosts:          hosts,
		allowInsecureTestHTTP: allowInsecureHTTP,
		currentVersion:        curVerFn,
		now:                   nowFn,
		netCfg:                initialNetCfg,
		netTransport:          initialTransport,
	}

	if opts.HTTPClient != nil {
		client := *opts.HTTPClient
		if client.Timeout <= 0 || client.Timeout > ManifestFetchTimeout {
			client.Timeout = ManifestFetchTimeout
		}
		svc.customHTTPClient = &client
	}
	return svc
}

// SetNetworkConfig validates and applies a new network acceleration configuration,
// rotates the cached HTTP transport, and invalidates the in-memory release cache.
func (s *ManifestService) SetNetworkConfig(cfg selfupdater.NetworkConfig) error {
	if err := selfupdater.ValidateNetworkConfig(cfg, s.allowInsecureTestHTTP); err != nil {
		return sanitizeProxyError(err, cfg.ProxyURL)
	}
	norm := selfupdater.NormalizeNetworkConfig(cfg)

	var newTr *http.Transport
	if s.customHTTPClient == nil {
		tr, err := selfupdater.NewHTTPTransport(norm, s.allowInsecureTestHTTP, 10*time.Second, ManifestFetchTimeout)
		if err != nil {
			return sanitizeProxyError(err, norm.ProxyURL)
		}
		newTr = tr
	}

	s.mu.Lock()
	oldTr := s.netTransport
	s.netCfg = norm
	s.netTransport = newTr
	s.netConfigGen++
	s.releaseCache = nil
	s.releaseCachedAt = time.Time{}
	s.mu.Unlock()

	if oldTr != nil {
		oldTr.CloseIdleConnections()
	}
	return nil
}

// NetworkConfig returns a normalized copy of the currently active network configuration.
func (s *ManifestService) NetworkConfig() selfupdater.NetworkConfig {
	s.mu.Lock()
	cfg := s.netCfg
	s.mu.Unlock()
	return selfupdater.NormalizeNetworkConfig(cfg)
}

// CheckUpdates fetches the manifest for channel ("release" or "dev") and computes
// full fleet update eligibility for Hub and all non-revoked machines.
func (s *ManifestService) CheckUpdates(ctx context.Context, channel string, refresh bool) (*protocol.SystemUpdatesResponse, error) {
	ch := strings.TrimSpace(channel)
	if ch == "" {
		ch = "release"
	}
	if ch != "release" && ch != "dev" {
		return nil, fmt.Errorf("invalid channel %q (expected release or dev)", channel)
	}

	manifest, available, err := s.FetchManifest(ctx, ch, refresh)
	if err != nil {
		return nil, err
	}

	cur := s.currentVersion()
	hubStatus := s.buildHubNodeStatus(cur, ch, manifest)

	machines, err := s.buildMachineNodeStatuses(ch, manifest)
	if err != nil {
		return nil, err
	}

	resp := &protocol.SystemUpdatesResponse{
		Channel:   ch,
		Available: available,
		CheckedAt: s.now().Unix(),
		Manifest:  manifest,
		Hub:       hubStatus,
		Machines:  machines,
	}
	if ch == "dev" && available && manifest != nil {
		resp.CommitsSinceCurrent = computeCommitsSinceCurrent(cur, manifest)
	}
	if s.rollouts != nil {
		resp.ActiveRollout = s.rollouts.ActiveSnapshot()
	}
	return resp, nil
}

// FetchManifest retrieves the UpdateManifest for "release" (10m in-memory TTL cache unless refresh=true)
// or "dev" (always fetched fresh on demand). Returns (nil, false, nil) if the upstream release or
// manifest.json returns HTTP 404.
func (s *ManifestService) FetchManifest(ctx context.Context, channel string, refresh bool) (*protocol.UpdateManifest, bool, error) {
	if !isValidRepoSlug(s.repo) {
		return nil, false, fmt.Errorf("invalid update repository slug %q", s.repo)
	}

	switch channel {
	case "release":
		s.mu.Lock()
		if !refresh && s.releaseCache != nil && s.now().Sub(s.releaseCachedAt) < s.releaseCacheTTL {
			cached := cloneManifest(s.releaseCache)
			s.mu.Unlock()
			return cached, true, nil
		}
		gen := s.netConfigGen
		s.mu.Unlock()

		manifest, available, err := s.fetchReleaseManifest(ctx)
		if err != nil || !available {
			return nil, available, err
		}

		s.mu.Lock()
		if s.netConfigGen == gen {
			s.releaseCache = cloneManifest(manifest)
			s.releaseCachedAt = s.now()
		}
		s.mu.Unlock()
		return manifest, true, nil

	case "dev":
		return s.fetchDevManifest(ctx)

	default:
		return nil, false, fmt.Errorf("unsupported channel %q", channel)
	}
}

type githubReleaseResponse struct {
	TagName string `json:"tag_name"`
	HTMLURL string `json:"html_url"`
	Body    string `json:"body"`
	Assets  []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

func (s *ManifestService) fetchReleaseManifest(ctx context.Context) (*protocol.UpdateManifest, bool, error) {
	latestURL := fmt.Sprintf("%s/repos/%s/releases/latest", s.apiBaseURL, s.repo)
	rawRelease, err := s.fetchBytes(ctx, latestURL, "application/vnd.github+json")
	if err != nil {
		if errors.Is(err, errHTTPNotFound) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("fetch latest release metadata: %w", err)
	}

	var rel githubReleaseResponse
	if err := json.Unmarshal(rawRelease, &rel); err != nil {
		return nil, false, fmt.Errorf("decode latest release metadata: %w", err)
	}

	var manifestURL string
	for _, asset := range rel.Assets {
		if asset.Name == "manifest.json" && strings.TrimSpace(asset.BrowserDownloadURL) != "" {
			manifestURL = strings.TrimSpace(asset.BrowserDownloadURL)
			break
		}
	}
	if manifestURL == "" {
		tag := strings.TrimSpace(rel.TagName)
		if tag == "" || !isSafeTagSegment(tag) {
			return nil, false, nil
		}
		manifestURL = fmt.Sprintf("%s/%s/releases/download/%s/manifest.json", s.downloadBaseURL, s.repo, url.PathEscape(tag))
	}

	manifest, available, err := s.fetchAndParseManifest(ctx, manifestURL, "release")
	if err != nil || !available {
		return nil, available, err
	}
	if strings.TrimSpace(manifest.ReleaseURL) == "" && strings.TrimSpace(rel.HTMLURL) != "" {
		manifest.ReleaseURL = strings.TrimSpace(rel.HTMLURL)
	}
	if strings.TrimSpace(manifest.Notes) == "" && strings.TrimSpace(rel.Body) != "" {
		manifest.Notes = strings.TrimSpace(rel.Body)
	}
	if strings.TrimSpace(manifest.Tag) == "" && strings.TrimSpace(rel.TagName) != "" {
		manifest.Tag = strings.TrimSpace(rel.TagName)
	}
	return manifest, true, nil
}

func (s *ManifestService) fetchDevManifest(ctx context.Context) (*protocol.UpdateManifest, bool, error) {
	manifestURL := fmt.Sprintf("%s/%s/releases/download/dev-latest/manifest.json", s.downloadBaseURL, s.repo)
	return s.fetchAndParseManifest(ctx, manifestURL, "dev")
}

func (s *ManifestService) fetchAndParseManifest(ctx context.Context, manifestURL, expectedChannel string) (*protocol.UpdateManifest, bool, error) {
	raw, err := s.fetchBytes(ctx, manifestURL, "application/json")
	if err != nil {
		if errors.Is(err, errHTTPNotFound) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("fetch %s manifest: %w", expectedChannel, err)
	}

	var manifest protocol.UpdateManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil, false, fmt.Errorf("decode %s manifest: %w", expectedChannel, err)
	}
	if strings.TrimSpace(manifest.Version) == "" {
		return nil, false, fmt.Errorf("invalid %s manifest: missing version", expectedChannel)
	}
	if ch := strings.TrimSpace(manifest.Channel); ch != "" && ch != expectedChannel {
		return nil, false, fmt.Errorf("manifest channel mismatch: got %q, want %q", ch, expectedChannel)
	}
	manifest.Channel = expectedChannel
	if manifest.Artifacts == nil {
		manifest.Artifacts = map[string]protocol.ReleaseArtifact{}
	}
	return &manifest, true, nil
}

func (s *ManifestService) buildHubNodeStatus(cur version.Info, channel string, manifest *protocol.UpdateManifest) protocol.UpdateNodeStatus {
	status := protocol.UpdateNodeStatus{
		Role:    "hub",
		Name:    "Hub",
		Online:  true,
		Version: cur.Version,
		Channel: cur.Channel,
		Commit:  cur.Commit,
		OS:      cur.OS,
		Arch:    cur.Arch,
	}

	var hubEligible bool
	var hubReason string
	if s.hubUpdater != nil {
		hubEligible, hubReason = s.hubUpdater.Eligible()
	} else {
		hubEligible = false
		hubReason = "hub self-updater is not configured"
	}

	if manifest == nil {
		status.Eligible = hubEligible
		if !hubEligible {
			status.IneligibleReason = hubReason
		}
		return status
	}

	art, hasArt := lookupArtifact(manifest.Artifacts, "hub", cur.OS, cur.Arch)
	if hasArt {
		artCopy := art
		status.Artifact = &artCopy
	}
	status.UpdateAvailable = version.NeedsUpdate(cur, channel, manifest.Version, manifest.Commit)

	switch {
	case !hubEligible:
		status.Eligible = false
		status.IneligibleReason = hubReason
	case !hasArt:
		status.Eligible = false
		status.IneligibleReason = fmt.Sprintf("unsupported platform %s/%s", cur.OS, cur.Arch)
	default:
		status.Eligible = true
	}
	return status
}

func (s *ManifestService) buildMachineNodeStatuses(channel string, manifest *protocol.UpdateManifest) ([]protocol.UpdateNodeStatus, error) {
	var records []store.MachineRecord
	if s.store != nil {
		var err error
		records, err = s.store.ListMachines()
		if err != nil {
			return nil, fmt.Errorf("list registered machines: %w", err)
		}
	}
	var runtimeMeta map[string]relay.MachineRuntimeMeta
	if s.router != nil {
		runtimeMeta = s.router.ListMachineRuntimeMeta()
	}

	out := make([]protocol.UpdateNodeStatus, 0, len(records))
	for _, rec := range records {
		meta, online := runtimeMeta[rec.ID]
		st := protocol.UpdateNodeStatus{
			Role:      "agent",
			MachineID: rec.ID,
			Name:      rec.Name,
			Online:    online,
			OS:        rec.OS,
		}
		if online {
			if strings.TrimSpace(meta.OS) != "" {
				st.OS = strings.TrimSpace(meta.OS)
			}
			st.Arch = strings.TrimSpace(meta.Arch)
			st.Mode = strings.TrimSpace(meta.Mode)
			st.Version = strings.TrimSpace(meta.Version)
			st.Channel = strings.TrimSpace(meta.Channel)
			st.Commit = strings.TrimSpace(meta.Commit)
		}

		if manifest != nil && st.OS != "" && st.Arch != "" {
			if art, ok := lookupArtifact(manifest.Artifacts, "agent", st.OS, st.Arch); ok {
				artCopy := art
				st.Artifact = &artCopy
			}
		}

		if manifest != nil && online {
			nodeInfo := version.Info{
				Version: st.Version,
				Channel: st.Channel,
				Commit:  st.Commit,
				OS:      st.OS,
				Arch:    st.Arch,
			}
			st.UpdateAvailable = version.NeedsUpdate(nodeInfo, channel, manifest.Version, manifest.Commit)
		}

		switch {
		case !online:
			st.Eligible = false
			st.IneligibleReason = "machine is offline"
		case st.Mode == "readonly":
			st.Eligible = false
			st.IneligibleReason = "machine is in read-only mode"
		case st.Mode != "control":
			st.Eligible = false
			st.IneligibleReason = "machine is not in control mode"
		case st.OS == "" || st.Arch == "":
			st.Eligible = false
			st.IneligibleReason = "machine platform metadata unavailable"
		case manifest != nil && st.Artifact == nil:
			st.Eligible = false
			st.IneligibleReason = fmt.Sprintf("unsupported platform %s/%s", st.OS, st.Arch)
		default:
			st.Eligible = true
		}

		out = append(out, st)
	}
	return out, nil
}

func lookupArtifact(artifacts map[string]protocol.ReleaseArtifact, role, osName, arch string) (protocol.ReleaseArtifact, bool) {
	if len(artifacts) == 0 {
		return protocol.ReleaseArtifact{}, false
	}
	candidates := []string{
		fmt.Sprintf("%s-%s-%s", role, osName, arch),
		fmt.Sprintf("hydra-%s-%s-%s", role, osName, arch),
		fmt.Sprintf("actrls-%s-%s-%s", role, osName, arch),
	}
	for _, key := range candidates {
		art, ok := artifacts[key]
		if !ok {
			continue
		}
		if strings.TrimSpace(art.URL) == "" || strings.TrimSpace(art.SHA256) == "" {
			continue
		}
		return art, true
	}
	return protocol.ReleaseArtifact{}, false
}

// computeCommitsSinceCurrent slices manifest.Commits (newest-first) up to the first commit
// matching Hub's running commit SHA (full or 7+ prefix match). If Hub is not on the dev
// channel or no match is found, all manifest commits are returned.
func computeCommitsSinceCurrent(cur version.Info, manifest *protocol.UpdateManifest) []protocol.ReleaseCommit {
	if manifest == nil || len(manifest.Commits) == 0 {
		return nil
	}
	all := make([]protocol.ReleaseCommit, len(manifest.Commits))
	copy(all, manifest.Commits)

	if strings.TrimSpace(cur.Channel) != "dev" {
		return all
	}
	curCommit := strings.ToLower(strings.TrimSpace(cur.Commit))
	if len(curCommit) < 7 {
		return all
	}
	if commitsMatch(curCommit, manifest.Commit) {
		return []protocol.ReleaseCommit{}
	}
	for i, c := range all {
		if commitsMatch(curCommit, c.SHA) {
			return all[:i]
		}
	}
	return all
}

func commitsMatch(a, b string) bool {
	na := strings.ToLower(strings.TrimSpace(a))
	nb := strings.ToLower(strings.TrimSpace(b))
	if len(na) < 7 || len(nb) < 7 {
		return false
	}
	return na == nb || strings.HasPrefix(na, nb) || strings.HasPrefix(nb, na)
}

func cloneManifest(m *protocol.UpdateManifest) *protocol.UpdateManifest {
	if m == nil {
		return nil
	}
	cp := *m
	if m.Commits != nil {
		cp.Commits = make([]protocol.ReleaseCommit, len(m.Commits))
		copy(cp.Commits, m.Commits)
	}
	if m.Artifacts != nil {
		cp.Artifacts = make(map[string]protocol.ReleaseArtifact, len(m.Artifacts))
		for k, v := range m.Artifacts {
			cp.Artifacts[k] = v
		}
	}
	return &cp
}

func (s *ManifestService) fetchBytes(ctx context.Context, rawURL, accept string) ([]byte, error) {
	if err := s.validateURL(rawURL); err != nil {
		return nil, err
	}

	s.mu.Lock()
	rawNetCfg := s.netCfg
	tr := s.netTransport
	s.mu.Unlock()

	if err := selfupdater.ValidateNetworkConfig(rawNetCfg, s.allowInsecureTestHTTP); err != nil {
		return nil, fmt.Errorf("invalid network config: %w", sanitizeProxyError(err, rawNetCfg.ProxyURL))
	}
	netCfg := selfupdater.NormalizeNetworkConfig(rawNetCfg)

	requestURL := rawURL
	extraAllowedHost := ""
	if netCfg.Mode == selfupdater.NetworkModeMirror {
		rewritten, err := selfupdater.RewriteMirrorURL(netCfg.MirrorURL, rawURL)
		if err != nil {
			return nil, fmt.Errorf("rewrite mirror url: %w", err)
		}
		requestURL = rewritten
		extraAllowedHost = selfupdater.MirrorHost(netCfg.MirrorURL)
	}

	var client http.Client
	if s.customHTTPClient != nil {
		client = *s.customHTTPClient
	} else {
		if tr == nil {
			builtTr, err := selfupdater.NewHTTPTransport(netCfg, s.allowInsecureTestHTTP, 10*time.Second, ManifestFetchTimeout)
			if err != nil {
				return nil, fmt.Errorf("build manifest transport: %w", sanitizeProxyError(err, netCfg.ProxyURL))
			}
			s.mu.Lock()
			if s.netTransport == nil && s.netCfg == netCfg {
				s.netTransport = builtTr
				tr = builtTr
				s.mu.Unlock()
			} else {
				existing := s.netTransport
				s.mu.Unlock()
				if existing != nil {
					builtTr.CloseIdleConnections()
					tr = existing
				} else {
					defer builtTr.CloseIdleConnections()
					tr = builtTr
				}
			}
		}
		client = http.Client{
			Timeout:   ManifestFetchTimeout,
			Transport: tr,
		}
	}
	client.CheckRedirect = s.makeCheckRedirect(extraAllowedHost)

	reqCtx, cancel := context.WithTimeout(ctx, ManifestFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, requestURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", sanitizeProxyError(err, netCfg.ProxyURL))
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	req.Header.Set("User-Agent", "hydra-hub/"+s.currentVersion().Version)

	resp, err := client.Do(req)
	if err != nil {
		return nil, sanitizeProxyError(err, netCfg.ProxyURL)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, errHTTPNotFound
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("unexpected HTTP status %d", resp.StatusCode)
	}
	if resp.ContentLength > MaxManifestBytes {
		return nil, fmt.Errorf("response size %d exceeds maximum allowed %d bytes", resp.ContentLength, MaxManifestBytes)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxManifestBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read response body: %w", sanitizeProxyError(err, netCfg.ProxyURL))
	}
	if int64(len(body)) > MaxManifestBytes {
		return nil, fmt.Errorf("response exceeds maximum allowed size (%d bytes)", MaxManifestBytes)
	}
	return body, nil
}

func (s *ManifestService) validateURL(raw string) error {
	return s.validateURLWithExtraHost(raw, "")
}

func (s *ManifestService) validateURLWithExtraHost(raw, extraAllowedHost string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("url is empty")
	}
	if strings.ContainsAny(trimmed, "\r\n\x00") {
		return fmt.Errorf("url contains control characters")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("parse url: %w", err)
	}
	if parsed.Host == "" || parsed.User != nil {
		return fmt.Errorf("url must have a valid host without userinfo")
	}
	if parsed.Fragment != "" {
		return fmt.Errorf("url must not contain fragment")
	}
	if hasPathTraversalSegment(parsed.Path) || hasPathTraversalSegment(parsed.RawPath) {
		return fmt.Errorf("url contains path traversal")
	}
	if !s.allowInsecureTestHTTP {
		if !strings.EqualFold(parsed.Scheme, "https") {
			return fmt.Errorf("url scheme %q must be https", parsed.Scheme)
		}
	} else if !strings.EqualFold(parsed.Scheme, "https") && !strings.EqualFold(parsed.Scheme, "http") {
		return fmt.Errorf("url scheme %q not allowed", parsed.Scheme)
	}
	host := normalizeHost(parsed.Hostname())
	extra := normalizeHost(extraAllowedHost)
	_, allowed := s.allowedHosts[host]
	if !allowed && (extra == "" || host != extra) {
		return fmt.Errorf("host %q is not in allowlist", host)
	}
	return nil
}

func (s *ManifestService) makeCheckRedirect(extraAllowedHost string) func(req *http.Request, via []*http.Request) error {
	extra := normalizeHost(extraAllowedHost)
	return func(req *http.Request, via []*http.Request) error {
		if len(via) > MaxManifestRedirects {
			return fmt.Errorf("exceeded maximum redirect hops (%d)", MaxManifestRedirects)
		}
		if req.URL == nil {
			return fmt.Errorf("redirect target has empty URL")
		}
		if err := s.validateURLWithExtraHost(req.URL.String(), extra); err != nil {
			return fmt.Errorf("redirect blocked: %w", err)
		}
		req.Header.Del("Authorization")
		req.Header.Del("Cookie")
		return nil
	}
}

func isValidRepoSlug(repo string) bool {
	if !repoSlugPattern.MatchString(repo) {
		return false
	}
	return !strings.Contains(repo, "..")
}

func isSafeTagSegment(tag string) bool {
	if tag == "" || strings.ContainsAny(tag, "/\\\r\n\x00") || strings.Contains(tag, "..") {
		return false
	}
	return true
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

// sanitizeProxyError redacts any proxy credentials that might appear in an error string.
func sanitizeProxyError(err error, proxyRaw string) error {
	if err == nil {
		return nil
	}
	proxyTrimmed := strings.TrimSpace(proxyRaw)
	if proxyTrimmed == "" {
		return err
	}
	masked, hasCreds := selfupdater.RedactProxyURL(proxyTrimmed)
	if !hasCreds {
		return err
	}

	msg := err.Error()
	replaced := strings.ReplaceAll(msg, proxyTrimmed, masked)
	if u, parseErr := url.Parse(proxyTrimmed); parseErr == nil && u.User != nil {
		maskedUser := "***"
		if username := u.User.Username(); username != "" {
			if _, hasPass := u.User.Password(); hasPass {
				maskedUser = url.User(username).String() + ":***"
			}
		} else if _, hasPass := u.User.Password(); hasPass {
			maskedUser = ":***"
		}
		replaced = strings.ReplaceAll(replaced, u.String(), masked)
		replaced = strings.ReplaceAll(replaced, u.Redacted(), masked)
		if rawUser := u.User.String(); rawUser != "" {
			replaced = strings.ReplaceAll(replaced, rawUser+"@", maskedUser+"@")
		}
		if username := u.User.Username(); username != "" {
			if pass, hasPass := u.User.Password(); hasPass {
				replaced = strings.ReplaceAll(replaced, username+":"+pass+"@", maskedUser+"@")
			} else {
				replaced = strings.ReplaceAll(replaced, username+"@", maskedUser+"@")
			}
		} else if pass, hasPass := u.User.Password(); hasPass {
			replaced = strings.ReplaceAll(replaced, ":"+pass+"@", maskedUser+"@")
		}
	}
	if replaced == msg {
		return err
	}
	return errors.New(replaced)
}
