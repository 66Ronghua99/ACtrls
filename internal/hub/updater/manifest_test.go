package updater

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/protocol"
	selfupdater "github.com/66Ronghua99/Hydra/internal/updater"
)

func TestManifestServiceProxyModeSucceedsWhileDirectBlocksLoopback(t *testing.T) {
	env := newTestEnv(t)

	manifest := protocol.UpdateManifest{
		SchemaVersion: 1,
		Channel:       "dev",
		Version:       "dev-abc1234",
		Tag:           "dev-latest",
		Commit:        "abc1234567890",
		Artifacts: map[string]protocol.ReleaseArtifact{
			"hub-linux-amd64": {
				Filename: "hydra-hub-linux-amd64.tar.gz",
				URL:      "https://github.com/66Ronghua99/Hydra/releases/download/dev-latest/hydra-hub-linux-amd64.tar.gz",
				SHA256:   testSHA256,
				Size:     1024,
			},
		},
	}

	originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/66Ronghua99/Hydra/releases/download/dev-latest/manifest.json" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(manifest)
	}))
	defer originSrv.Close()

	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		outReq, err := http.NewRequestWithContext(r.Context(), r.Method, r.RequestURI, nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		resp, err := originSrv.Client().Do(outReq)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, vals := range resp.Header {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	defer proxySrv.Close()

	// HTTPClient is nil so ManifestService builds real transports via selfupdater.NewHTTPTransport.
	svc := NewManifestService(ManifestOptions{
		Store:           env.st,
		Router:          env.router,
		HubUpdater:      env.hubApplier,
		APIBaseURL:      originSrv.URL,
		DownloadBaseURL: originSrv.URL,
		CurrentVersion:  env.versionInfo,
		Now:             env.now,
		NetworkConfig: selfupdater.NetworkConfig{
			Mode:     selfupdater.NetworkModeProxy,
			ProxyURL: proxySrv.URL,
		},
	})

	got, ok, err := svc.FetchManifest(context.Background(), "dev", false)
	if err != nil || !ok || got == nil {
		t.Fatalf("FetchManifest via proxy failed: manifest=%v ok=%v err=%v", got, ok, err)
	}
	if got.Version != "dev-abc1234" {
		t.Fatalf("got version %q, want dev-abc1234", got.Version)
	}
	if proxyHits.Load() != 1 {
		t.Fatalf("expected 1 proxy hit, got %d", proxyHits.Load())
	}

	// Switching to direct mode MUST still block loopback via SafePublicDialContext.
	if err := svc.SetNetworkConfig(selfupdater.NetworkConfig{Mode: selfupdater.NetworkModeDirect}); err != nil {
		t.Fatalf("SetNetworkConfig direct: %v", err)
	}
	if _, _, err := svc.FetchManifest(context.Background(), "dev", false); err == nil || !strings.Contains(err.Error(), "non-public") {
		t.Fatalf("expected direct mode to block loopback IP, got %v", err)
	}

	// Failing proxy connection with credentials must never leak raw credentials in error output.
	closedListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	closedAddr := closedListener.Addr().String()
	_ = closedListener.Close()

	if err := svc.SetNetworkConfig(selfupdater.NetworkConfig{
		Mode:     selfupdater.NetworkModeProxy,
		ProxyURL: "http://alice:super-secret-pwd@" + closedAddr,
	}); err != nil {
		t.Fatalf("SetNetworkConfig proxy with creds: %v", err)
	}
	_, _, err = svc.FetchManifest(context.Background(), "dev", false)
	if err == nil {
		t.Fatalf("expected connection error to closed proxy")
	}
	if strings.Contains(err.Error(), "super-secret-pwd") {
		t.Fatalf("error leaked raw proxy password: %v", err)
	}
}

func TestManifestServiceMirrorModeRewritesRejectsBadMirrorsAndInvalidatesCache(t *testing.T) {
	env := newTestEnv(t)

	officialAPIURL := "https://api.github.com/repos/66Ronghua99/Hydra/releases/latest"
	officialReleaseManifestURL := "https://github.com/66Ronghua99/Hydra/releases/download/v0.5.0/manifest.json"
	officialDevManifestURL := "https://github.com/66Ronghua99/Hydra/releases/download/dev-latest/manifest.json"

	var (
		mu             sync.Mutex
		seenPaths      []string
		releaseVersion = "v0.5.0"
		releaseHits    int
	)

	mirrorSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenPaths = append(seenPaths, r.URL.Path)
		ver := releaseVersion
		mu.Unlock()

		switch r.URL.Path {
		case "/" + officialAPIURL:
			mu.Lock()
			releaseHits++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": ver,
				"html_url": "https://github.com/66Ronghua99/Hydra/releases/tag/" + ver,
				"assets": []map[string]any{
					{
						"name":                 "manifest.json",
						"browser_download_url": officialReleaseManifestURL,
					},
				},
			})
		case "/" + officialReleaseManifestURL:
			// Redirect once within the mirror host to verify MirrorHost is allowed in checkRedirect.
			http.Redirect(w, r, "https://example.com/mirrored-release-manifest", http.StatusFound)
		case "/mirrored-release-manifest":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.UpdateManifest{
				SchemaVersion: 1,
				Channel:       "release",
				Version:       ver,
				Tag:           ver,
				Artifacts: map[string]protocol.ReleaseArtifact{
					"hub-linux-amd64": {
						Filename: "hydra-hub-linux-amd64.tar.gz",
						URL:      "https://github.com/66Ronghua99/Hydra/releases/download/" + ver + "/hydra-hub-linux-amd64.tar.gz",
						SHA256:   testSHA256,
						Size:     2048,
					},
				},
			})
		case "/" + officialDevManifestURL:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.UpdateManifest{
				SchemaVersion: 1,
				Channel:       "dev",
				Version:       "dev-9999999",
				Tag:           "dev-latest",
				Commit:        "9999999abcdef",
				Artifacts:     map[string]protocol.ReleaseArtifact{},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mirrorSrv.Close()

	// Route example.com:443 to mirrorSrv while keeping allowInsecureTestHTTP == false.
	mirrorClient := mirrorSrv.Client()
	baseTransport := mirrorClient.Transport.(*http.Transport).Clone()
	baseTransport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, mirrorSrv.Listener.Addr().String())
	}
	mirrorClient.Transport = baseTransport

	svc := NewManifestService(ManifestOptions{
		Store:           env.st,
		Router:          env.router,
		HubUpdater:      env.hubApplier,
		HTTPClient:      mirrorClient,
		ReleaseCacheTTL: 10 * time.Minute,
		CurrentVersion:  env.versionInfo,
		Now:             env.now,
		NetworkConfig: selfupdater.NetworkConfig{
			Mode:      selfupdater.NetworkModeMirror,
			MirrorURL: "https://example.com/",
		},
	})

	// 1. Release manifest fetches api.github.com and github.com via mirror URL rewriting.
	rel1, ok, err := svc.FetchManifest(context.Background(), "release", false)
	if err != nil || !ok || rel1 == nil || rel1.Version != "v0.5.0" {
		t.Fatalf("release FetchManifest #1 failed: rel=%v ok=%v err=%v", rel1, ok, err)
	}

	// Second call within TTL hits in-memory cache.
	relCached, ok, err := svc.FetchManifest(context.Background(), "release", false)
	if err != nil || !ok || relCached == nil || relCached.Version != "v0.5.0" {
		t.Fatalf("release FetchManifest cached failed: rel=%v ok=%v err=%v", relCached, ok, err)
	}
	mu.Lock()
	if releaseHits != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 upstream release hit due to cache, got %d", releaseHits)
	}
	releaseVersion = "v0.6.0"
	mu.Unlock()

	// 2. Updating NetworkConfig invalidates releaseCache immediately.
	if err := svc.SetNetworkConfig(selfupdater.NetworkConfig{
		Mode:      selfupdater.NetworkModeMirror,
		MirrorURL: "https://example.com",
	}); err != nil {
		t.Fatalf("SetNetworkConfig mirror: %v", err)
	}
	rel2, ok, err := svc.FetchManifest(context.Background(), "release", false)
	if err != nil || !ok || rel2 == nil || rel2.Version != "v0.6.0" {
		t.Fatalf("expected invalidated cache to fetch v0.6.0, got rel=%v ok=%v err=%v", rel2, ok, err)
	}
	mu.Lock()
	if releaseHits != 2 {
		mu.Unlock()
		t.Fatalf("expected 2 upstream release hits after cache invalidation, got %d", releaseHits)
	}
	mu.Unlock()

	// 3. Dev manifest also rewrites github.com URL through mirror.
	devManifest, ok, err := svc.FetchManifest(context.Background(), "dev", false)
	if err != nil || !ok || devManifest == nil || devManifest.Version != "dev-9999999" {
		t.Fatalf("dev FetchManifest via mirror failed: manifest=%v ok=%v err=%v", devManifest, ok, err)
	}

	mu.Lock()
	gotPaths := append([]string(nil), seenPaths...)
	mu.Unlock()
	var sawAPI, sawRel, sawDev bool
	for _, p := range gotPaths {
		if p == "/"+officialAPIURL {
			sawAPI = true
		}
		if p == "/"+officialReleaseManifestURL {
			sawRel = true
		}
		if p == "/"+officialDevManifestURL {
			sawDev = true
		}
	}
	if !sawAPI || !sawRel || !sawDev {
		t.Fatalf("expected mirror to receive rewritten api/release/dev paths, saw=%v", gotPaths)
	}

	// 4. Invalid / private-IP mirrors are rejected in production mode (allowInsecureTestHTTP == false).
	badMirrors := []string{
		"http://example.com",
		"https://user:pass@example.com",
		"https://example.com/a/../b",
		"https://127.0.0.1:8443",
		"https://10.0.0.1",
		"https://169.254.169.254",
		"https://[::1]",
	}
	for _, bad := range badMirrors {
		if err := svc.SetNetworkConfig(selfupdater.NetworkConfig{
			Mode:      selfupdater.NetworkModeMirror,
			MirrorURL: bad,
		}); err == nil {
			t.Fatalf("expected SetNetworkConfig to reject bad mirror %q", bad)
		}
	}

	// 5. Existing active config remains unchanged after rejected SetNetworkConfig.
	if cfg := svc.NetworkConfig(); cfg.Mode != selfupdater.NetworkModeMirror || cfg.MirrorURL != "https://example.com" {
		t.Fatalf("unexpected active network config after rejected updates: %+v", cfg)
	}
}

func TestLookupArtifactSupportsCanonicalHydraAndLegacyActrlsKeys(t *testing.T) {
	canonical := protocol.ReleaseArtifact{
		Filename: "hydra-hub-linux-amd64.tar.gz",
		URL:      "https://github.com/66Ronghua99/Hydra/releases/download/v1.0.0/hydra-hub-linux-amd64.tar.gz",
		SHA256:   testSHA256,
	}
	hydraPrefixed := protocol.ReleaseArtifact{
		Filename: "hydra-agent-darwin-arm64.tar.gz",
		URL:      "https://github.com/66Ronghua99/Hydra/releases/download/v1.0.0/hydra-agent-darwin-arm64.tar.gz",
		SHA256:   testSHA256,
	}
	legacyPrefixed := protocol.ReleaseArtifact{
		Filename: "actrls-agent-linux-arm64.tar.gz",
		URL:      "https://github.com/66Ronghua99/Hydra/releases/download/v0.9.0/actrls-agent-linux-arm64.tar.gz",
		SHA256:   testSHA256,
	}

	artifacts := map[string]protocol.ReleaseArtifact{
		"hub-linux-amd64":          canonical,
		"hydra-agent-darwin-arm64": hydraPrefixed,
		"actrls-agent-linux-arm64": legacyPrefixed,
	}

	if got, ok := lookupArtifact(artifacts, "hub", "linux", "amd64"); !ok || got.Filename != canonical.Filename {
		t.Fatalf("canonical key lookup failed: got=%+v ok=%v", got, ok)
	}
	if got, ok := lookupArtifact(artifacts, "agent", "darwin", "arm64"); !ok || got.Filename != hydraPrefixed.Filename {
		t.Fatalf("hydra-* prefixed key lookup failed: got=%+v ok=%v", got, ok)
	}
	if got, ok := lookupArtifact(artifacts, "agent", "linux", "arm64"); !ok || got.Filename != legacyPrefixed.Filename {
		t.Fatalf("legacy actrls-* fallback key lookup failed: got=%+v ok=%v", got, ok)
	}
}
