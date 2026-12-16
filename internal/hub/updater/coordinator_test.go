package updater

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/crypto"
	"github.com/66Ronghua99/Hydra/internal/hub/auth"
	"github.com/66Ronghua99/Hydra/internal/hub/relay"
	"github.com/66Ronghua99/Hydra/internal/hub/store"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	selfupdater "github.com/66Ronghua99/Hydra/internal/updater"
	"github.com/66Ronghua99/Hydra/internal/version"
)

const testSHA256 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

type mockHubApplier struct {
	mu       sync.Mutex
	eligible bool
	reason   string
	applyFn  func(ctx context.Context, params selfupdater.ApplyParams) (*selfupdater.Result, error)
	calls    int
	params   []selfupdater.ApplyParams
}

func (m *mockHubApplier) Eligible() (bool, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.eligible, m.reason
}

func (m *mockHubApplier) Apply(ctx context.Context, params selfupdater.ApplyParams) (*selfupdater.Result, error) {
	m.mu.Lock()
	m.calls++
	m.params = append(m.params, params)
	fn := m.applyFn
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, params)
	}
	return &selfupdater.Result{
		Status:          "restarting",
		PreviousVersion: "v0.1.0",
		TargetVersion:   params.Version,
		BackupPath:      "/tmp/hub.bak",
	}, nil
}

func (m *mockHubApplier) CallCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

type broadcastRecord struct {
	action   string
	snapshot protocol.FleetUpdateSnapshot
}

type mockRouter struct {
	mu         sync.Mutex
	meta       map[string]relay.MachineRuntimeMeta
	rpcFn      func(ctx context.Context, machineID, action string, payload json.RawMessage) (protocol.WireFrame, error)
	rpcCalls   int
	rpcTargets []string
	broadcasts []broadcastRecord
}

func newMockRouter() *mockRouter {
	return &mockRouter{
		meta: make(map[string]relay.MachineRuntimeMeta),
	}
}

func (r *mockRouter) ListMachineRuntimeMeta() map[string]relay.MachineRuntimeMeta {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]relay.MachineRuntimeMeta, len(r.meta))
	for k, v := range r.meta {
		out[k] = v
	}
	return out
}

func (r *mockRouter) CallMachineRPC(ctx context.Context, machineID, action string, payload json.RawMessage) (protocol.WireFrame, error) {
	r.mu.Lock()
	r.rpcCalls++
	r.rpcTargets = append(r.rpcTargets, machineID)
	fn := r.rpcFn
	r.mu.Unlock()
	if fn != nil {
		return fn(ctx, machineID, action, payload)
	}
	respPayload, _ := json.Marshal(protocol.SelfUpdateResponse{
		Status:          "restarting",
		PreviousVersion: "v0.1.0",
		TargetVersion:   "v0.2.0",
	})
	return protocol.WireFrame{
		Type:      protocol.FrameTypeRPCResponse,
		Action:    action,
		MachineID: machineID,
		Payload:   respPayload,
	}, nil
}

func (r *mockRouter) BroadcastEvent(action string, payload any) int {
	b, err := json.Marshal(payload)
	if err != nil {
		return 0
	}
	var snap protocol.FleetUpdateSnapshot
	_ = json.Unmarshal(b, &snap)
	r.mu.Lock()
	r.broadcasts = append(r.broadcasts, broadcastRecord{action: action, snapshot: snap})
	r.mu.Unlock()
	return 1
}

func (r *mockRouter) RPCCalls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rpcCalls
}

func (r *mockRouter) Broadcasts() []broadcastRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]broadcastRecord, len(r.broadcasts))
	copy(out, r.broadcasts)
	return out
}

type testEnv struct {
	st         *store.Store
	authSvc    *auth.Service
	ownerPub   ed25519.PublicKey
	ownerPriv  ed25519.PrivateKey
	totpSecret string
	router     *mockRouter
	hubApplier *mockHubApplier
	nowMu      sync.Mutex
	nowTime    time.Time
	verMu      sync.Mutex
	curVer     version.Info
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	pwHash, err := crypto.HashPassword("owner-pass-123")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	totpSecret, err := crypto.GenerateTOTPSecret()
	if err != nil {
		t.Fatalf("GenerateTOTPSecret: %v", err)
	}
	ownerPub, ownerPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	if err := st.InitOwner(store.OwnerAuth{
		PasswordHash:   pwHash,
		TOTPSecret:     totpSecret,
		VaultSalt:      []byte("0123456789abcdef"),
		OwnerPubKey:    crypto.EncodePublicKey(ownerPub),
		RecoveryHashes: []string{},
		JWTSecret:      []byte("0123456789abcdef0123456789abcdef"),
	}); err != nil {
		t.Fatalf("InitOwner: %v", err)
	}

	return &testEnv{
		st:         st,
		authSvc:    auth.NewService(st, false, nil),
		ownerPub:   ownerPub,
		ownerPriv:  ownerPriv,
		totpSecret: totpSecret,
		router:     newMockRouter(),
		hubApplier: &mockHubApplier{eligible: true},
		nowTime:    time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC),
		curVer: version.Info{
			Version:     "v0.1.0",
			Channel:     "release",
			Commit:      "1111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			ShortCommit: "1111111",
			BuildTime:   "2026-12-10T00:00:00Z",
			OS:          "linux",
			Arch:        "amd64",
		},
	}
}

func (e *testEnv) now() time.Time {
	e.nowMu.Lock()
	defer e.nowMu.Unlock()
	return e.nowTime
}

func (e *testEnv) advance(d time.Duration) {
	e.nowMu.Lock()
	e.nowTime = e.nowTime.Add(d)
	e.nowMu.Unlock()
}

func (e *testEnv) versionInfo() version.Info {
	e.verMu.Lock()
	defer e.verMu.Unlock()
	return e.curVer
}

func (e *testEnv) setVersionInfo(v version.Info) {
	e.verMu.Lock()
	e.curVer = v
	e.verMu.Unlock()
}

func (e *testEnv) registerMachine(t *testing.T, id, name, osName string) {
	t.Helper()
	pub, _, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	if err := e.st.RegisterMachine(store.MachineRecord{
		ID:         id,
		Name:       name,
		OS:         osName,
		PubKey:     crypto.EncodePublicKey(pub),
		LastSeenAt: e.now().Unix(),
	}); err != nil {
		t.Fatalf("RegisterMachine(%s): %v", id, err)
	}
}

func (e *testEnv) loginOwner(t *testing.T, baseURL string) []*http.Cookie {
	t.Helper()
	code, err := crypto.ComputeTOTP(e.totpSecret, time.Now())
	if err != nil {
		t.Fatalf("ComputeTOTP: %v", err)
	}
	body, _ := json.Marshal(map[string]string{
		"password":     "owner-pass-123",
		"totp_code":    code,
		"device_label": "TestClient",
	})
	resp, err := http.Post(baseURL+"/api/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login status=%d, want 200", resp.StatusCode)
	}
	return resp.Cookies()
}

func signEnvelope(t *testing.T, priv ed25519.PrivateKey, machineID, action, nonce string, issuedAt int64, payload any) protocol.SignedWriteEnvelope {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	env := protocol.SignedWriteEnvelope{
		ReqID:     "req-" + nonce,
		MachineID: machineID,
		Action:    action,
		IssuedAt:  issuedAt,
		Nonce:     nonce,
		Payload:   raw,
	}
	canon, err := protocol.CanonicalWriteBytes(env)
	if err != nil {
		t.Fatalf("CanonicalWriteBytes: %v", err)
	}
	env.OwnerSig = crypto.SignBytes(priv, canon)
	return env
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestSystemVersionEndpoint(t *testing.T) {
	env := newTestEnv(t)
	env.hubApplier.eligible = false
	env.hubApplier.reason = "systemd unit not found"

	h := NewHandler(HandlerOptions{
		Auth:           env.authSvc,
		HubUpdater:     env.hubApplier,
		CurrentVersion: env.versionInfo,
	})
	mux := http.NewServeMux()
	env.authSvc.RegisterRoutes(mux)
	h.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Nil auth middleware must fail closed with 401.
	noAuthMux := http.NewServeMux()
	NewHandler(HandlerOptions{HubUpdater: env.hubApplier, CurrentVersion: env.versionInfo}).RegisterRoutes(noAuthMux)
	noAuthRec := httptest.NewRecorder()
	noAuthMux.ServeHTTP(noAuthRec, httptest.NewRequest(http.MethodGet, "/api/system/version", nil))
	if noAuthRec.Code != http.StatusUnauthorized {
		t.Fatalf("nil auth status=%d, want 401", noAuthRec.Code)
	}

	// Unauthenticated request rejected with 401.
	resp, err := http.Get(srv.URL + "/api/system/version")
	if err != nil {
		t.Fatalf("GET /api/system/version: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status=%d, want 401", resp.StatusCode)
	}

	cookies := env.loginOwner(t, srv.URL)
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/system/version", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/system/version auth: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d, want 200", resp.StatusCode)
	}
	var body protocol.SystemVersionResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Version != "v0.1.0" || body.Channel != "release" || body.OS != "linux" || body.Arch != "amd64" {
		t.Fatalf("unexpected version response: %+v", body)
	}
	if body.Eligible || body.IneligibleReason != "systemd unit not found" {
		t.Fatalf("expected ineligible response, got %+v", body)
	}
}

func TestManifestCachingDevFreshCommitsAndEligibilityMatrix(t *testing.T) {
	env := newTestEnv(t)

	// Register 5 machines covering the entire eligibility matrix.
	env.registerMachine(t, "m-online", "Online Box", "linux")
	env.registerMachine(t, "m-offline", "Offline Box", "linux")
	env.registerMachine(t, "m-readonly", "Readonly Box", "darwin")
	env.registerMachine(t, "m-unsup", "Unsupported Box", "windows")
	env.registerMachine(t, "m-uptodate", "UpToDate Box", "darwin")

	env.router.meta = map[string]relay.MachineRuntimeMeta{
		"m-online": {
			MachineID: "m-online", Name: "Online Box", Online: true,
			Mode: "control", Version: "v0.1.0", Channel: "release", Commit: "1111111", OS: "linux", Arch: "amd64",
		},
		"m-readonly": {
			MachineID: "m-readonly", Name: "Readonly Box", Online: true,
			Mode: "readonly", Version: "v0.1.0", Channel: "release", Commit: "1111111", OS: "darwin", Arch: "arm64",
		},
		"m-unsup": {
			MachineID: "m-unsup", Name: "Unsupported Box", Online: true,
			Mode: "control", Version: "v0.1.0", Channel: "release", Commit: "1111111", OS: "windows", Arch: "amd64",
		},
		"m-uptodate": {
			MachineID: "m-uptodate", Name: "UpToDate Box", Online: true,
			Mode: "control", Version: "v0.2.0", Channel: "release", Commit: "2222222", OS: "darwin", Arch: "arm64",
		},
	}

	var releaseHits atomic.Int32
	var devHits atomic.Int32
	var ghSrv *httptest.Server
	ghSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/66Ronghua99/Hydra/releases/latest":
			releaseHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v0.2.0",
				"html_url": "https://github.com/66Ronghua99/Hydra/releases/tag/v0.2.0",
				"body":     "Release body fallback",
				"assets": []map[string]string{
					{
						"name":                 "manifest.json",
						"browser_download_url": ghSrv.URL + "/66Ronghua99/Hydra/releases/download/v0.2.0/manifest.json",
					},
				},
			})
		case "/66Ronghua99/Hydra/releases/download/v0.2.0/manifest.json":
			_ = json.NewEncoder(w).Encode(protocol.UpdateManifest{
				SchemaVersion: 1,
				Channel:       "release",
				Version:       "v0.2.0",
				Tag:           "v0.2.0",
				Commit:        "2222222bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
				ShortCommit:   "2222222",
				BuiltAt:       "2026-12-14T10:00:00Z",
				Notes:         "## v0.2.0",
				Artifacts: map[string]protocol.ReleaseArtifact{
					"hub-linux-amd64":   {Filename: "hydra-hub-linux-amd64.tar.gz", URL: "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-hub-linux-amd64.tar.gz", SHA256: testSHA256, Size: 1000},
					"agent-linux-amd64": {Filename: "hydra-agent-linux-amd64.tar.gz", URL: "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-agent-linux-amd64.tar.gz", SHA256: testSHA256, Size: 2000},
					"agent-darwin-arm64": {Filename: "hydra-agent-darwin-arm64.tar.gz", URL: "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-agent-darwin-arm64.tar.gz", SHA256: testSHA256, Size: 2100},
				},
			})
		case "/66Ronghua99/Hydra/releases/download/dev-latest/manifest.json":
			devHits.Add(1)
			_ = json.NewEncoder(w).Encode(protocol.UpdateManifest{
				SchemaVersion: 1,
				Channel:       "dev",
				Version:       "dev-20261214-cccc333",
				Tag:           "dev-latest",
				Commit:        "cccc333ccccccccccccccccccccccccccccccccc",
				ShortCommit:   "cccc333",
				BuiltAt:       "2026-12-14T11:00:00Z",
				Commits: []protocol.ReleaseCommit{
					{SHA: "cccc333", Type: "feat", Subject: "feat: newest feature", Date: "2026-12-14T11:00:00Z"},
					{SHA: "bbbb222", Type: "fix", Subject: "fix: second newest", Date: "2026-12-14T10:30:00Z"},
					{SHA: "aaaa111", Type: "feat", Subject: "feat: already running", Date: "2026-12-14T09:00:00Z"},
					{SHA: "9999000", Type: "chore", Subject: "chore: older", Date: "2026-12-14T08:00:00Z"},
				},
				Artifacts: map[string]protocol.ReleaseArtifact{
					"hub-linux-amd64": {Filename: "hydra-hub-linux-amd64.tar.gz", URL: "https://github.com/66Ronghua99/Hydra/releases/download/dev-latest/hydra-hub-linux-amd64.tar.gz", SHA256: testSHA256, Size: 1000},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghSrv.Close()

	coord := NewCoordinator(CoordinatorOptions{
		Store:          env.st,
		Router:         env.router,
		HubUpdater:     env.hubApplier,
		CurrentVersion: env.versionInfo,
		Now:            env.now,
	})
	manifestSvc := NewManifestService(ManifestOptions{
		Store:           env.st,
		Router:          env.router,
		HubUpdater:      env.hubApplier,
		Rollouts:        coord,
		HTTPClient:      ghSrv.Client(),
		APIBaseURL:      ghSrv.URL,
		DownloadBaseURL: ghSrv.URL,
		CurrentVersion:  env.versionInfo,
		Now:             env.now,
	})
	h := NewHandler(HandlerOptions{
		Auth:           env.authSvc,
		Manifests:      manifestSvc,
		Coordinator:    coord,
		HubUpdater:     env.hubApplier,
		CurrentVersion: env.versionInfo,
	})
	mux := http.NewServeMux()
	env.authSvc.RegisterRoutes(mux)
	h.RegisterRoutes(mux)
	hubSrv := httptest.NewServer(mux)
	defer hubSrv.Close()

	cookies := env.loginOwner(t, hubSrv.URL)
	getUpdates := func(query string) protocol.SystemUpdatesResponse {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, hubSrv.URL+"/api/system/updates"+query, nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET /api/system/updates%s: %v", query, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/system/updates%s status=%d, want 200", query, resp.StatusCode)
		}
		var out protocol.SystemUpdatesResponse
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return out
	}

	// 1. First release fetch hits upstream and populates 10-min cache.
	rel1 := getUpdates("?channel=release")
	if !rel1.Available || rel1.Manifest == nil || rel1.Manifest.Version != "v0.2.0" {
		t.Fatalf("unexpected release manifest: %+v", rel1)
	}
	if releaseHits.Load() != 1 {
		t.Fatalf("expected 1 release hit, got %d", releaseHits.Load())
	}
	if !rel1.Hub.Eligible || !rel1.Hub.UpdateAvailable || rel1.Hub.Artifact == nil {
		t.Fatalf("expected hub eligible & update_available, got %+v", rel1.Hub)
	}

	// Verify machine eligibility matrix.
	byID := map[string]protocol.UpdateNodeStatus{}
	for _, m := range rel1.Machines {
		byID[m.MachineID] = m
	}
	if !byID["m-online"].Eligible || !byID["m-online"].UpdateAvailable || byID["m-online"].Artifact == nil {
		t.Fatalf("m-online expected eligible + update_available, got %+v", byID["m-online"])
	}
	if byID["m-offline"].Eligible || byID["m-offline"].Online || !strings.Contains(byID["m-offline"].IneligibleReason, "offline") {
		t.Fatalf("m-offline expected ineligible offline, got %+v", byID["m-offline"])
	}
	if byID["m-readonly"].Eligible || !strings.Contains(byID["m-readonly"].IneligibleReason, "read-only") {
		t.Fatalf("m-readonly expected ineligible readonly, got %+v", byID["m-readonly"])
	}
	if byID["m-unsup"].Eligible || !strings.Contains(byID["m-unsup"].IneligibleReason, "unsupported platform") {
		t.Fatalf("m-unsup expected ineligible unsupported platform, got %+v", byID["m-unsup"])
	}
	if !byID["m-uptodate"].Eligible || byID["m-uptodate"].UpdateAvailable {
		t.Fatalf("m-uptodate expected eligible & !update_available, got %+v", byID["m-uptodate"])
	}

	// 2. Second release fetch within 10m uses cache.
	env.advance(5 * time.Minute)
	_ = getUpdates("?channel=release")
	if releaseHits.Load() != 1 {
		t.Fatalf("expected release cache hit (1), got %d", releaseHits.Load())
	}

	// 3. refresh=1 bypasses cache immediately.
	_ = getUpdates("?channel=release&refresh=1")
	if releaseHits.Load() != 2 {
		t.Fatalf("expected refresh=1 to bypass cache (2), got %d", releaseHits.Load())
	}

	// 4. Advancing past 10m expires cache.
	env.advance(11 * time.Minute)
	_ = getUpdates("?channel=release")
	if releaseHits.Load() != 3 {
		t.Fatalf("expected expired cache to refetch (3), got %d", releaseHits.Load())
	}

	// 5. Dev channel always fetches fresh; while Hub is on release channel, returns all commits.
	dev1 := getUpdates("?channel=dev")
	if !dev1.Available || len(dev1.CommitsSinceCurrent) != 4 {
		t.Fatalf("expected all 4 dev commits when Hub is on release, got %d", len(dev1.CommitsSinceCurrent))
	}
	if devHits.Load() != 1 {
		t.Fatalf("expected 1 dev hit, got %d", devHits.Load())
	}

	// 6. When Hub is on dev at commit aaaa111..., commits_since_current slices strictly before aaaa111.
	env.setVersionInfo(version.Info{
		Version:     "dev-20261214-aaaa111",
		Channel:     "dev",
		Commit:      "aaaa111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		ShortCommit: "aaaa111",
		OS:          "linux",
		Arch:        "amd64",
	})
	dev2 := getUpdates("?channel=dev")
	if devHits.Load() != 2 {
		t.Fatalf("expected dev channel to always fetch fresh (2), got %d", devHits.Load())
	}
	if len(dev2.CommitsSinceCurrent) != 2 || dev2.CommitsSinceCurrent[0].SHA != "cccc333" || dev2.CommitsSinceCurrent[1].SHA != "bbbb222" {
		t.Fatalf("unexpected commits_since_current slice: %+v", dev2.CommitsSinceCurrent)
	}

	// 7. When Hub is already at HEAD dev commit cccc333..., commits_since_current is empty.
	env.setVersionInfo(version.Info{
		Version:     "dev-20261214-cccc333",
		Channel:     "dev",
		Commit:      "cccc333ccccccccccccccccccccccccccccccccc",
		ShortCommit: "cccc333",
		OS:          "linux",
		Arch:        "amd64",
	})
	dev3 := getUpdates("?channel=dev")
	if devHits.Load() != 3 {
		t.Fatalf("expected dev channel hit 3, got %d", devHits.Load())
	}
	if len(dev3.CommitsSinceCurrent) != 0 {
		t.Fatalf("expected 0 commits_since_current at HEAD, got %+v", dev3.CommitsSinceCurrent)
	}
}

func TestManifestServiceSSRFAndNotFound(t *testing.T) {
	env := newTestEnv(t)

	// 1. 404 returns available=false cleanly.
	notFoundSrv := httptest.NewServer(http.NotFoundHandler())
	defer notFoundSrv.Close()
	svc404 := NewManifestService(ManifestOptions{
		Store:           env.st,
		Router:          env.router,
		HubUpdater:      env.hubApplier,
		HTTPClient:      notFoundSrv.Client(),
		APIBaseURL:      notFoundSrv.URL,
		DownloadBaseURL: notFoundSrv.URL,
		CurrentVersion:  env.versionInfo,
		Now:             env.now,
	})
	resp, err := svc404.CheckUpdates(context.Background(), "release", false)
	if err != nil {
		t.Fatalf("expected 404 to return nil error, got %v", err)
	}
	if resp.Available || resp.Manifest != nil {
		t.Fatalf("expected available=false on 404, got %+v", resp)
	}

	// 2. Untrusted manifest asset host in releases/latest is blocked.
	evilSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name": "v0.2.0",
			"assets": []map[string]string{
				{"name": "manifest.json", "browser_download_url": "https://evil.example.com/manifest.json"},
			},
		})
	}))
	defer evilSrv.Close()
	svcEvil := NewManifestService(ManifestOptions{
		Store:           env.st,
		Router:          env.router,
		HubUpdater:      env.hubApplier,
		HTTPClient:      evilSrv.Client(),
		APIBaseURL:      evilSrv.URL,
		DownloadBaseURL: evilSrv.URL,
		CurrentVersion:  env.versionInfo,
		Now:             env.now,
	})
	if _, _, err := svcEvil.FetchManifest(context.Background(), "release", true); err == nil || !strings.Contains(err.Error(), "not in allowlist") {
		t.Fatalf("expected untrusted asset host to be rejected, got %v", err)
	}

	// 3. Default production ManifestService rejects non-HTTPS and non-allowlisted hosts.
	prodSvc := NewManifestService(ManifestOptions{
		Store:          env.st,
		Router:         env.router,
		HubUpdater:     env.hubApplier,
		CurrentVersion: env.versionInfo,
	})
	if err := prodSvc.validateURL("http://github.com/66Ronghua99/Hydra/releases/download/dev-latest/manifest.json"); err == nil {
		t.Fatalf("expected HTTP URL to be rejected in production mode")
	}
	if err := prodSvc.validateURL("https://127.0.0.1/manifest.json"); err == nil {
		t.Fatalf("expected loopback host to be rejected in production mode")
	}
	for _, blockedAddr := range []string{"0.0.0.1:443", "127.0.0.1:443", "10.0.0.1:443", "169.254.169.254:443"} {
		if _, err := selfupdater.SafePublicDialContext(context.Background(), "tcp", blockedAddr); err == nil {
			t.Fatalf("expected SafePublicDialContext to block %s", blockedAddr)
		}
	}

	// 4. Redirect to untrusted host is blocked.
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example.com/manifest.json", http.StatusFound)
	}))
	defer redirSrv.Close()
	svcRedir := NewManifestService(ManifestOptions{
		Store:           env.st,
		Router:          env.router,
		HubUpdater:      env.hubApplier,
		HTTPClient:      redirSrv.Client(),
		APIBaseURL:      redirSrv.URL,
		DownloadBaseURL: redirSrv.URL,
		CurrentVersion:  env.versionInfo,
		Now:             env.now,
	})
	if _, _, err := svcRedir.FetchManifest(context.Background(), "dev", false); err == nil || !strings.Contains(err.Error(), "redirect blocked") {
		t.Fatalf("expected redirect to untrusted host to be blocked, got %v", err)
	}

	// 5. Oversized manifest (> 2 MiB) is rejected.
	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(bytes.Repeat([]byte("a"), MaxManifestBytes+10))
	}))
	defer bigSrv.Close()
	svcBig := NewManifestService(ManifestOptions{
		Store:           env.st,
		Router:          env.router,
		HubUpdater:      env.hubApplier,
		HTTPClient:      bigSrv.Client(),
		APIBaseURL:      bigSrv.URL,
		DownloadBaseURL: bigSrv.URL,
		CurrentVersion:  env.versionInfo,
		Now:             env.now,
	})
	if _, _, err := svcBig.FetchManifest(context.Background(), "dev", false); err == nil || !strings.Contains(err.Error(), "exceeds maximum allowed") {
		t.Fatalf("expected oversized manifest to be rejected, got %v", err)
	}

	// 6. Release fallback URL works when releases/latest omits manifest.json asset.
	fallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/66Ronghua99/Hydra/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v0.3.0",
				"html_url": "https://github.com/66Ronghua99/Hydra/releases/tag/v0.3.0",
				"body":     "Fallback notes",
				"assets":   []any{},
			})
		case "/66Ronghua99/Hydra/releases/download/v0.3.0/manifest.json":
			_ = json.NewEncoder(w).Encode(protocol.UpdateManifest{
				SchemaVersion: 1,
				Channel:       "release",
				Version:       "v0.3.0",
				Artifacts:     map[string]protocol.ReleaseArtifact{},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer fallbackSrv.Close()
	svcFallback := NewManifestService(ManifestOptions{
		Store:           env.st,
		Router:          env.router,
		HubUpdater:      env.hubApplier,
		HTTPClient:      fallbackSrv.Client(),
		APIBaseURL:      fallbackSrv.URL,
		DownloadBaseURL: fallbackSrv.URL,
		CurrentVersion:  env.versionInfo,
		Now:             env.now,
	})
	m, avail, err := svcFallback.FetchManifest(context.Background(), "release", true)
	if err != nil || !avail || m == nil || m.Version != "v0.3.0" || m.Notes != "Fallback notes" || m.Tag != "v0.3.0" {
		t.Fatalf("expected fallback release manifest v0.3.0, got m=%+v avail=%v err=%v", m, avail, err)
	}
}

func TestFleetUpdateSignatureAndValidationGuards(t *testing.T) {
	env := newTestEnv(t)
	_, otherPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatal(err)
	}

	coord := NewCoordinator(CoordinatorOptions{
		Store:          env.st,
		Router:         env.router,
		HubUpdater:     env.hubApplier,
		HubRestartHold: -1,
		CurrentVersion: env.versionInfo,
		Now:            env.now,
	})
	h := NewHandler(HandlerOptions{
		Auth:           env.authSvc,
		Coordinator:    coord,
		HubUpdater:     env.hubApplier,
		CurrentVersion: env.versionInfo,
	})
	mux := http.NewServeMux()
	env.authSvc.RegisterRoutes(mux)
	h.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	cookies := env.loginOwner(t, srv.URL)
	postFleet := func(reqBody protocol.FleetUpdateRequest) (int, map[string]any) {
		t.Helper()
		b, _ := json.Marshal(reqBody)
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/system/fleet-update", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST /api/system/fleet-update: %v", err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	hubPayload := protocol.SelfUpdateRequest{
		Channel:  "release",
		Version:  "v0.2.0",
		Commit:   "2222222",
		AssetURL: "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-hub-linux-amd64.tar.gz",
		SHA256:   testSHA256,
	}
	agentPayload := protocol.SelfUpdateRequest{
		Channel:  "release",
		Version:  "v0.2.0",
		Commit:   "2222222",
		AssetURL: "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-agent-linux-amd64.tar.gz",
		SHA256:   testSHA256,
	}
	nowUnix := env.now().Unix()
	validAgentCmd := protocol.FleetMachineCommand{
		MachineID: "m1",
		Command:   signEnvelope(t, env.ownerPriv, "m1", protocol.ActionSelfUpdate, "n-agent-valid", nowUnix, agentPayload),
	}

	cases := []struct {
		name       string
		req        protocol.FleetUpdateRequest
		wantStatus int
		wantCode   string
	}{
		{
			name: "invalid owner key signature",
			req: protocol.FleetUpdateRequest{
				Channel:         "release",
				Version:         "v0.2.0",
				Commit:          "2222222",
				HubCommand:      ptrEnv(signEnvelope(t, otherPriv, "hub", protocol.ActionHubSelfUpdate, "n-bad-key", nowUnix, hubPayload)),
				MachineCommands: []protocol.FleetMachineCommand{validAgentCmd},
			},
			wantStatus: http.StatusForbidden,
			wantCode:   string(protocol.ErrInvalidSignature),
		},
		{
			name: "missing signature",
			req: func() protocol.FleetUpdateRequest {
				ev := signEnvelope(t, env.ownerPriv, "hub", protocol.ActionHubSelfUpdate, "n-no-sig", nowUnix, hubPayload)
				ev.OwnerSig = ""
				return protocol.FleetUpdateRequest{
					Channel:         "release",
					Version:         "v0.2.0",
					Commit:          "2222222",
					HubCommand:      &ev,
					MachineCommands: []protocol.FleetMachineCommand{validAgentCmd},
				}
			}(),
			wantStatus: http.StatusForbidden,
			wantCode:   string(protocol.ErrInvalidSignature),
		},
		{
			name: "wrong action on hub_command",
			req: protocol.FleetUpdateRequest{
				Channel:         "release",
				Version:         "v0.2.0",
				Commit:          "2222222",
				HubCommand:      ptrEnv(signEnvelope(t, env.ownerPriv, "hub", protocol.ActionSelfUpdate, "n-wrong-act", nowUnix, hubPayload)),
				MachineCommands: []protocol.FleetMachineCommand{validAgentCmd},
			},
			wantStatus: http.StatusForbidden,
			wantCode:   string(protocol.ErrInvalidSignature),
		},
		{
			name: "wrong machine_id on hub_command",
			req: protocol.FleetUpdateRequest{
				Channel:         "release",
				Version:         "v0.2.0",
				Commit:          "2222222",
				HubCommand:      ptrEnv(signEnvelope(t, env.ownerPriv, "m1", protocol.ActionHubSelfUpdate, "n-wrong-mid", nowUnix, hubPayload)),
				MachineCommands: []protocol.FleetMachineCommand{validAgentCmd},
			},
			wantStatus: http.StatusForbidden,
			wantCode:   string(protocol.ErrInvalidSignature),
		},
		{
			name: "expired clock skew (> 60s)",
			req: protocol.FleetUpdateRequest{
				Channel:         "release",
				Version:         "v0.2.0",
				Commit:          "2222222",
				HubCommand:      ptrEnv(signEnvelope(t, env.ownerPriv, "hub", protocol.ActionHubSelfUpdate, "n-expired", nowUnix-90, hubPayload)),
				MachineCommands: []protocol.FleetMachineCommand{validAgentCmd},
			},
			wantStatus: http.StatusForbidden,
			wantCode:   string(protocol.ErrClockSkew),
		},
		{
			name: "untrusted asset_url in hub_command payload",
			req: func() protocol.FleetUpdateRequest {
				badPayload := hubPayload
				badPayload.AssetURL = "https://evil.example.com/hub.tar.gz"
				return protocol.FleetUpdateRequest{
					Channel:         "release",
					Version:         "v0.2.0",
					Commit:          "2222222",
					HubCommand:      ptrEnv(signEnvelope(t, env.ownerPriv, "hub", protocol.ActionHubSelfUpdate, "n-bad-url", nowUnix, badPayload)),
					MachineCommands: []protocol.FleetMachineCommand{validAgentCmd},
				}
			}(),
			wantStatus: http.StatusBadRequest,
			wantCode:   string(protocol.ErrBadRequest),
		},
		{
			name: "duplicate machine_id in machine_commands",
			req: protocol.FleetUpdateRequest{
				Channel: "release",
				Version: "v0.2.0",
				Commit:  "2222222",
				MachineCommands: []protocol.FleetMachineCommand{
					validAgentCmd,
					{
						MachineID: "m1",
						Command:   signEnvelope(t, env.ownerPriv, "m1", protocol.ActionSelfUpdate, "n-agent-dup", nowUnix, agentPayload),
					},
				},
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   string(protocol.ErrBadRequest),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, out := postFleet(tc.req)
			if status != tc.wantStatus {
				t.Fatalf("status=%d, want %d (body=%v)", status, tc.wantStatus, out)
			}
			if gotCode, _ := out["code"].(string); gotCode != tc.wantCode {
				t.Fatalf("code=%q, want %q", gotCode, tc.wantCode)
			}
			if env.router.RPCCalls() != 0 {
				t.Fatalf("expected ZERO agent RPC calls on rejected request, got %d", env.router.RPCCalls())
			}
			if env.hubApplier.CallCount() != 0 {
				t.Fatalf("expected ZERO Hub Apply calls on rejected request, got %d", env.hubApplier.CallCount())
			}
		})
	}

	// Replay test: first valid Hub-only rollout succeeds (202), replaying exact same hub_command gets 403 ERR_REPLAY_NONCE.
	goodHubEnv := signEnvelope(t, env.ownerPriv, "hub", protocol.ActionHubSelfUpdate, "n-replay-hub", nowUnix, hubPayload)
	status, _ := postFleet(protocol.FleetUpdateRequest{
		Channel:    "release",
		Version:    "v0.2.0",
		Commit:     "2222222",
		HubCommand: &goodHubEnv,
	})
	if status != http.StatusAccepted {
		t.Fatalf("expected 202 for valid hub rollout, got %d", status)
	}
	waitForCondition(t, 2*time.Second, "hub rollout completion", func() bool {
		snap := coord.Snapshot()
		return snap != nil && snap.Status == "restarting_hub"
	})

	// Replay the same hub_command alongside an agent command -> 403 and zero agent RPCs!
	status, out := postFleet(protocol.FleetUpdateRequest{
		Channel:         "release",
		Version:         "v0.2.0",
		Commit:          "2222222",
		HubCommand:      &goodHubEnv,
		MachineCommands: []protocol.FleetMachineCommand{validAgentCmd},
	})
	if status != http.StatusForbidden || out["code"] != string(protocol.ErrReplayNonce) {
		t.Fatalf("expected 403 ERR_REPLAY_NONCE on replay, got status=%d body=%v", status, out)
	}
	if env.router.RPCCalls() != 0 {
		t.Fatalf("expected ZERO agent RPC calls on replayed hub_command, got %d", env.router.RPCCalls())
	}
}

func TestFleetRolloutHappyPathAgentsFirstThenHubLast(t *testing.T) {
	env := newTestEnv(t)
	env.registerMachine(t, "m1", "Alpha", "linux")
	env.registerMachine(t, "m2", "Beta", "darwin")
	env.router.meta = map[string]relay.MachineRuntimeMeta{
		"m1": {MachineID: "m1", Name: "Alpha", Online: true, Mode: "control", Version: "v0.1.0"},
		"m2": {MachineID: "m2", Name: "Beta", Online: true, Mode: "control", Version: "v0.1.0"},
	}

	// Prove both agent RPCs execute concurrently AND complete before Hub Apply starts.
	var agentsInFlight atomic.Int32
	var agentsCompleted atomic.Int32
	bothStarted := make(chan struct{})
	var hubSawCompleted int32

	env.router.rpcFn = func(ctx context.Context, machineID, action string, payload json.RawMessage) (protocol.WireFrame, error) {
		if action != protocol.ActionSelfUpdate {
			return protocol.WireFrame{}, fmt.Errorf("unexpected action %s", action)
		}
		if agentsInFlight.Add(1) == 2 {
			close(bothStarted)
		}
		select {
		case <-bothStarted:
		case <-time.After(2 * time.Second):
			return protocol.WireFrame{}, errors.New("agents did not execute concurrently")
		}
		agentsCompleted.Add(1)
		respBytes, _ := json.Marshal(protocol.SelfUpdateResponse{
			Status:          "restarting",
			PreviousVersion: "v0.1.0",
			TargetVersion:   "v0.2.0",
		})
		return protocol.WireFrame{
			Type:      protocol.FrameTypeRPCResponse,
			Action:    action,
			MachineID: machineID,
			Payload:   respBytes,
		}, nil
	}

	env.hubApplier.applyFn = func(ctx context.Context, params selfupdater.ApplyParams) (*selfupdater.Result, error) {
		hubSawCompleted = agentsCompleted.Load()
		return &selfupdater.Result{
			Status:          "restarting",
			PreviousVersion: "v0.1.0",
			TargetVersion:   params.Version,
		}, nil
	}

	coord := NewCoordinator(CoordinatorOptions{
		Store:          env.st,
		Router:         env.router,
		HubUpdater:     env.hubApplier,
		CurrentVersion: env.versionInfo,
		Now:            env.now,
	})
	h := NewHandler(HandlerOptions{
		Auth:           env.authSvc,
		Coordinator:    coord,
		HubUpdater:     env.hubApplier,
		CurrentVersion: env.versionInfo,
	})
	mux := http.NewServeMux()
	env.authSvc.RegisterRoutes(mux)
	h.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	cookies := env.loginOwner(t, srv.URL)

	// GET /api/system/fleet-update/status before any rollout returns JSON null.
	statusReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/system/fleet-update/status", nil)
	for _, c := range cookies {
		statusReq.AddCookie(c)
	}
	statusResp, err := http.DefaultClient.Do(statusReq)
	if err != nil {
		t.Fatalf("GET status: %v", err)
	}
	var beforeSnap *protocol.FleetUpdateSnapshot
	_ = json.NewDecoder(statusResp.Body).Decode(&beforeSnap)
	statusResp.Body.Close()
	if statusResp.StatusCode != http.StatusOK || beforeSnap != nil {
		t.Fatalf("expected 200 null before rollout, got status=%d snap=%+v", statusResp.StatusCode, beforeSnap)
	}

	nowUnix := env.now().Unix()
	hubPayload := protocol.SelfUpdateRequest{
		Channel:  "release",
		Version:  "v0.2.0",
		Commit:   "2222222",
		AssetURL: "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-hub-linux-amd64.tar.gz",
		SHA256:   testSHA256,
	}
	agentPayload := protocol.SelfUpdateRequest{
		Channel:  "release",
		Version:  "v0.2.0",
		Commit:   "2222222",
		AssetURL: "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-agent-linux-amd64.tar.gz",
		SHA256:   testSHA256,
	}

	body, _ := json.Marshal(protocol.FleetUpdateRequest{
		Channel:              "release",
		Version:              "v0.2.0",
		Commit:               "2222222",
		ContinueOnAgentError: false,
		HubCommand:           ptrEnv(signEnvelope(t, env.ownerPriv, "hub", protocol.ActionHubSelfUpdate, "n-hub-1", nowUnix, hubPayload)),
		MachineCommands: []protocol.FleetMachineCommand{
			{MachineID: "m1", Command: signEnvelope(t, env.ownerPriv, "m1", protocol.ActionSelfUpdate, "n-m1-1", nowUnix, agentPayload)},
			{MachineID: "m2", Command: signEnvelope(t, env.ownerPriv, "m2", protocol.ActionSelfUpdate, "n-m2-1", nowUnix, agentPayload)},
		},
	})
	postReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/system/fleet-update", bytes.NewReader(body))
	postReq.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		postReq.AddCookie(c)
	}
	postResp, err := http.DefaultClient.Do(postReq)
	if err != nil {
		t.Fatalf("POST /api/system/fleet-update: %v", err)
	}
	var initialSnap protocol.FleetUpdateSnapshot
	_ = json.NewDecoder(postResp.Body).Decode(&initialSnap)
	postResp.Body.Close()
	if postResp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted, got %d", postResp.StatusCode)
	}
	if initialSnap.Status != "running" || len(initialSnap.Machines) != 2 || initialSnap.Hub == nil {
		t.Fatalf("unexpected initial snapshot: %+v", initialSnap)
	}

	waitForCondition(t, 3*time.Second, "happy path rollout completion and final broadcast", func() bool {
		snap := coord.Snapshot()
		if snap == nil || snap.Status != "restarting_hub" {
			return false
		}
		bcasts := env.router.Broadcasts()
		return len(bcasts) > 0 && bcasts[len(bcasts)-1].snapshot.Status == "restarting_hub"
	})

	if hubSawCompleted != 2 {
		t.Fatalf("Hub Apply must run strictly after both agents finish; saw %d completed agents", hubSawCompleted)
	}
	if env.hubApplier.CallCount() != 1 {
		t.Fatalf("expected Hub Apply to be called once, got %d", env.hubApplier.CallCount())
	}

	// Verify WS broadcasts fired with action system.fleet_update and ended with restarting_hub.
	bcasts := env.router.Broadcasts()
	if len(bcasts) < 4 {
		t.Fatalf("expected multiple system.fleet_update broadcasts, got %d", len(bcasts))
	}
	for _, bc := range bcasts {
		if bc.action != protocol.EventFleetUpdateProgress {
			t.Fatalf("unexpected broadcast action %q, want %q", bc.action, protocol.EventFleetUpdateProgress)
		}
	}
	last := bcasts[len(bcasts)-1].snapshot
	if last.Status != "restarting_hub" || last.Hub == nil || last.Hub.Status != "restarting" {
		t.Fatalf("unexpected final broadcast snapshot: %+v", last)
	}
	for _, m := range last.Machines {
		if m.Status != "restarting" {
			t.Fatalf("expected machine %s status=restarting, got %s", m.MachineID, m.Status)
		}
	}

	// GET /api/system/fleet-update/status returns the latest snapshot.
	statusReq2, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/system/fleet-update/status", nil)
	for _, c := range cookies {
		statusReq2.AddCookie(c)
	}
	statusResp2, err := http.DefaultClient.Do(statusReq2)
	if err != nil {
		t.Fatalf("GET status after rollout: %v", err)
	}
	var afterSnap protocol.FleetUpdateSnapshot
	_ = json.NewDecoder(statusResp2.Body).Decode(&afterSnap)
	statusResp2.Body.Close()
	if statusResp2.StatusCode != http.StatusOK || afterSnap.Status != "restarting_hub" {
		t.Fatalf("unexpected status response: code=%d snap=%+v", statusResp2.StatusCode, afterSnap)
	}
}

func TestFleetRolloutPartialFailureAbortAndContinue(t *testing.T) {
	t.Run("continue_on_agent_error=false aborts and skips Hub", func(t *testing.T) {
		env := newTestEnv(t)
		env.router.rpcFn = func(ctx context.Context, machineID, action string, payload json.RawMessage) (protocol.WireFrame, error) {
			if machineID == "m2" {
				return protocol.WireFrame{
					Type:  protocol.FrameTypeRPCResponse,
					Error: &protocol.RPCError{Code: protocol.ErrMachineReadOnly, Message: "machine is readonly"},
				}, nil
			}
			return protocol.WireFrame{Type: protocol.FrameTypeRPCResponse, Payload: json.RawMessage(`{"status":"restarting"}`)}, nil
		}

		coord := NewCoordinator(CoordinatorOptions{
			Store:          env.st,
			Router:         env.router,
			HubUpdater:     env.hubApplier,
			CurrentVersion: env.versionInfo,
			Now:            env.now,
		})

		nowUnix := env.now().Unix()
		hubPayload := protocol.SelfUpdateRequest{
			Channel: "release", Version: "v0.2.0", AssetURL: "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-hub-linux-amd64.tar.gz", SHA256: testSHA256,
		}
		agentPayload := protocol.SelfUpdateRequest{
			Channel: "release", Version: "v0.2.0", AssetURL: "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-agent-linux-amd64.tar.gz", SHA256: testSHA256,
		}

		_, rpcErr := coord.StartRollout(protocol.FleetUpdateRequest{
			Channel:              "release",
			Version:              "v0.2.0",
			ContinueOnAgentError: false,
			HubCommand:           ptrEnv(signEnvelope(t, env.ownerPriv, "hub", protocol.ActionHubSelfUpdate, "n-abort-hub", nowUnix, hubPayload)),
			MachineCommands: []protocol.FleetMachineCommand{
				{MachineID: "m1", Command: signEnvelope(t, env.ownerPriv, "m1", protocol.ActionSelfUpdate, "n-abort-m1", nowUnix, agentPayload)},
				{MachineID: "m2", Command: signEnvelope(t, env.ownerPriv, "m2", protocol.ActionSelfUpdate, "n-abort-m2", nowUnix, agentPayload)},
			},
		})
		if rpcErr != nil {
			t.Fatalf("StartRollout: %+v", rpcErr)
		}

		waitForCondition(t, 2*time.Second, "aborted rollout", func() bool {
			snap := coord.Snapshot()
			return snap != nil && snap.Status == "aborted"
		})
		snap := coord.Snapshot()
		if snap.Hub == nil || snap.Hub.Status != "skipped" {
			t.Fatalf("expected Hub status=skipped, got %+v", snap.Hub)
		}
		if env.hubApplier.CallCount() != 0 {
			t.Fatalf("expected Hub Apply NOT to be called, got %d", env.hubApplier.CallCount())
		}
		if coord.ActiveSnapshot() != nil {
			t.Fatalf("expected ActiveSnapshot to be nil after abort")
		}
	})

	t.Run("continue_on_agent_error=true records failed agent and proceeds to Hub", func(t *testing.T) {
		env := newTestEnv(t)
		env.router.rpcFn = func(ctx context.Context, machineID, action string, payload json.RawMessage) (protocol.WireFrame, error) {
			if machineID == "m2" {
				return protocol.WireFrame{}, relay.ErrMachineOffline
			}
			return protocol.WireFrame{Type: protocol.FrameTypeRPCResponse, Payload: json.RawMessage(`{"status":"restarting"}`)}, nil
		}

		coord := NewCoordinator(CoordinatorOptions{
			Store:          env.st,
			Router:         env.router,
			HubUpdater:     env.hubApplier,
			CurrentVersion: env.versionInfo,
			Now:            env.now,
		})

		nowUnix := env.now().Unix()
		hubPayload := protocol.SelfUpdateRequest{
			Channel: "release", Version: "v0.2.0", AssetURL: "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-hub-linux-amd64.tar.gz", SHA256: testSHA256,
		}
		agentPayload := protocol.SelfUpdateRequest{
			Channel: "release", Version: "v0.2.0", AssetURL: "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-agent-linux-amd64.tar.gz", SHA256: testSHA256,
		}

		_, rpcErr := coord.StartRollout(protocol.FleetUpdateRequest{
			Channel:              "release",
			Version:              "v0.2.0",
			ContinueOnAgentError: true,
			HubCommand:           ptrEnv(signEnvelope(t, env.ownerPriv, "hub", protocol.ActionHubSelfUpdate, "n-cont-hub", nowUnix, hubPayload)),
			MachineCommands: []protocol.FleetMachineCommand{
				{MachineID: "m1", Command: signEnvelope(t, env.ownerPriv, "m1", protocol.ActionSelfUpdate, "n-cont-m1", nowUnix, agentPayload)},
				{MachineID: "m2", Command: signEnvelope(t, env.ownerPriv, "m2", protocol.ActionSelfUpdate, "n-cont-m2", nowUnix, agentPayload)},
			},
		})
		if rpcErr != nil {
			t.Fatalf("StartRollout: %+v", rpcErr)
		}

		waitForCondition(t, 2*time.Second, "restarting_hub rollout", func() bool {
			snap := coord.Snapshot()
			return snap != nil && snap.Status == "restarting_hub"
		})
		snap := coord.Snapshot()
		if snap.Machines[0].Status != "restarting" || snap.Machines[1].Status != "failed" {
			t.Fatalf("unexpected machine statuses: %+v", snap.Machines)
		}
		if snap.Hub == nil || snap.Hub.Status != "restarting" {
			t.Fatalf("expected Hub status=restarting, got %+v", snap.Hub)
		}
		if env.hubApplier.CallCount() != 1 {
			t.Fatalf("expected Hub Apply to be called once, got %d", env.hubApplier.CallCount())
		}
	})
}

func TestFleetRolloutConcurrentConflictAndDetachedContext(t *testing.T) {
	env := newTestEnv(t)

	rpcStarted := make(chan struct{})
	releaseRPC := make(chan struct{})
	env.router.rpcFn = func(ctx context.Context, machineID, action string, payload json.RawMessage) (protocol.WireFrame, error) {
		select {
		case <-rpcStarted:
		default:
			close(rpcStarted)
		}
		select {
		case <-releaseRPC:
			return protocol.WireFrame{Type: protocol.FrameTypeRPCResponse, Payload: json.RawMessage(`{"status":"restarting"}`)}, nil
		case <-ctx.Done():
			return protocol.WireFrame{}, ctx.Err()
		}
	}

	coord := NewCoordinator(CoordinatorOptions{
		Store:          env.st,
		Router:         env.router,
		HubUpdater:     env.hubApplier,
		CurrentVersion: env.versionInfo,
		Now:            env.now,
	})
	h := NewHandler(HandlerOptions{
		Auth:           env.authSvc,
		Coordinator:    coord,
		HubUpdater:     env.hubApplier,
		CurrentVersion: env.versionInfo,
	})
	mux := http.NewServeMux()
	env.authSvc.RegisterRoutes(mux)
	h.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	cookies := env.loginOwner(t, srv.URL)
	nowUnix := env.now().Unix()
	hubPayload := protocol.SelfUpdateRequest{
		Channel: "release", Version: "v0.2.0", AssetURL: "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-hub-linux-amd64.tar.gz", SHA256: testSHA256,
	}
	agentPayload := protocol.SelfUpdateRequest{
		Channel: "release", Version: "v0.2.0", AssetURL: "https://github.com/66Ronghua99/Hydra/releases/download/v0.2.0/hydra-agent-linux-amd64.tar.gz", SHA256: testSHA256,
	}

	// Launch rollout #1 with a cancellable HTTP request context.
	reqCtx, cancelReq := context.WithCancel(context.Background())
	body1, _ := json.Marshal(protocol.FleetUpdateRequest{
		Channel:    "release",
		Version:    "v0.2.0",
		HubCommand: ptrEnv(signEnvelope(t, env.ownerPriv, "hub", protocol.ActionHubSelfUpdate, "n-conc-hub-1", nowUnix, hubPayload)),
		MachineCommands: []protocol.FleetMachineCommand{
			{MachineID: "m1", Command: signEnvelope(t, env.ownerPriv, "m1", protocol.ActionSelfUpdate, "n-conc-m1-1", nowUnix, agentPayload)},
		},
	})
	req1, _ := http.NewRequestWithContext(reqCtx, http.MethodPost, srv.URL+"/api/system/fleet-update", bytes.NewReader(body1))
	req1.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req1.AddCookie(c)
	}
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatalf("POST rollout #1: %v", err)
	}
	resp1.Body.Close()
	if resp1.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 for rollout #1, got %d", resp1.StatusCode)
	}

	// Immediately cancel HTTP request context to prove rollout survives client disconnect.
	cancelReq()

	select {
	case <-rpcStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for rollout #1 RPC to start")
	}

	// Concurrent rollout #2 with fresh nonces MUST return 409 ERR_UPDATE_IN_PROGRESS.
	body2, _ := json.Marshal(protocol.FleetUpdateRequest{
		Channel:    "release",
		Version:    "v0.2.0",
		HubCommand: ptrEnv(signEnvelope(t, env.ownerPriv, "hub", protocol.ActionHubSelfUpdate, "n-conc-hub-2", nowUnix, hubPayload)),
		MachineCommands: []protocol.FleetMachineCommand{
			{MachineID: "m1", Command: signEnvelope(t, env.ownerPriv, "m1", protocol.ActionSelfUpdate, "n-conc-m1-2", nowUnix, agentPayload)},
		},
	})
	req2, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/system/fleet-update", bytes.NewReader(body2))
	req2.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req2.AddCookie(c)
	}
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("POST rollout #2: %v", err)
	}
	var conflictBody map[string]any
	_ = json.NewDecoder(resp2.Body).Decode(&conflictBody)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusConflict || conflictBody["code"] != string(protocol.ErrUpdateInProgress) {
		t.Fatalf("expected 409 ERR_UPDATE_IN_PROGRESS, got status=%d body=%v", resp2.StatusCode, conflictBody)
	}

	// Release blocked RPC and verify rollout #1 finishes both agent and Hub cleanly despite cancelled HTTP context.
	close(releaseRPC)
	waitForCondition(t, 2*time.Second, "detached rollout completion", func() bool {
		snap := coord.Snapshot()
		return snap != nil && snap.Status == "restarting_hub"
	})
	if env.hubApplier.CallCount() != 1 {
		t.Fatalf("expected Hub Apply called once after detached rollout, got %d", env.hubApplier.CallCount())
	}
}

func ptrEnv(e protocol.SignedWriteEnvelope) *protocol.SignedWriteEnvelope {
	return &e
}

func TestCoordinatorRolloutTimeoutsAndVerifier(t *testing.T) {
	if PerMachineTimeout != 6*time.Minute {
		t.Fatalf("PerMachineTimeout = %v, want 6m", PerMachineTimeout)
	}
	if HubApplyTimeout != 6*time.Minute {
		t.Fatalf("HubApplyTimeout = %v, want 6m", HubApplyTimeout)
	}

	env := newTestEnv(t)
	coord := NewCoordinator(CoordinatorOptions{
		Store:          env.st,
		Router:         env.router,
		HubUpdater:     env.hubApplier,
		CurrentVersion: env.versionInfo,
		Now:            env.now,
	})
	if coord.perMachineTimeout != 6*time.Minute {
		t.Fatalf("default Coordinator.perMachineTimeout = %v, want 6m", coord.perMachineTimeout)
	}
	if coord.Verifier() == nil {
		t.Fatalf("expected Coordinator.Verifier() to return non-nil OwnerWriteVerifier")
	}
	var nilCoord *Coordinator
	if nilCoord.Verifier() != nil {
		t.Fatalf("expected nil Coordinator.Verifier() to return nil")
	}
}

func TestCoordinatorReconcilesRestartingAgentOnReconnect(t *testing.T) {
	env := newTestEnv(t)
	env.registerMachine(t, "m-mac", "Corys-Mac.local", "darwin")
	env.router.mu.Lock()
	env.router.meta["m-mac"] = relay.MachineRuntimeMeta{
		MachineID: "m-mac",
		Name:      "Corys-Mac.local",
		Online:    true,
		Mode:      "control",
		Version:   "dev-20261215-6cfb5e1",
		Channel:   "dev",
		Commit:    "6cfb5e1000000000000000000000000000000000",
		OS:        "darwin",
		Arch:      "arm64",
	}
	env.router.mu.Unlock()

	env.router.mu.Lock()
	env.router.rpcFn = func(_ context.Context, machineID, action string, _ json.RawMessage) (protocol.WireFrame, error) {
		payload, _ := json.Marshal(protocol.SelfUpdateResponse{
			Status:          "restarting",
			PreviousVersion: "dev-20261215-6cfb5e1",
			TargetVersion:   "dev-20261215-03bf647",
		})
		return protocol.WireFrame{
			Type:      protocol.FrameTypeRPCResponse,
			MachineID: machineID,
			Action:    action,
			Payload:   payload,
		}, nil
	}
	env.router.mu.Unlock()

	coord := NewCoordinator(CoordinatorOptions{
		Store:          env.st,
		Router:         env.router,
		HubUpdater:     env.hubApplier,
		CurrentVersion: env.versionInfo,
		Now:            env.now,
	})

	targetCommit := "03bf6470857caf4aa7553e3cf25b77d69fb53c14"
	machineCmd := signEnvelope(t, env.ownerPriv, "m-mac", protocol.ActionSelfUpdate, "nonce-reconcile-1", env.now().Unix(), protocol.SelfUpdateRequest{
		Channel:  "dev",
		Version:  "dev-20261215-03bf647",
		Commit:   targetCommit,
		AssetURL: "https://github.com/66Ronghua99/Hydra/releases/download/dev-latest/hydra-agent-darwin-arm64.tar.gz",
		SHA256:   testSHA256,
	})

	if _, rpcErr := coord.StartRollout(protocol.FleetUpdateRequest{
		Channel: "dev",
		Version: "dev-20261215-03bf647",
		Commit:  targetCommit,
		MachineCommands: []protocol.FleetMachineCommand{
			{MachineID: "m-mac", Command: machineCmd},
		},
	}); rpcErr != nil {
		t.Fatalf("StartRollout: %v", rpcErr)
	}

	waitForCondition(t, 3*time.Second, "rollout completion", func() bool {
		snap := coord.Snapshot()
		return snap != nil && snap.Status == "completed" && len(snap.Machines) == 1
	})

	// Before reconnect on new version, machine stays restarting (still reports old commit).
	if snap := coord.Snapshot(); snap.Machines[0].Status != "restarting" {
		t.Fatalf("expected machine status restarting before reconnect, got %q", snap.Machines[0].Status)
	}

	// Reconnect still on old commit must NOT mark completed.
	coord.OnMachineConnected(relay.MachineRuntimeMeta{
		MachineID: "m-mac",
		Online:    true,
		Version:   "dev-20261215-6cfb5e1",
		Channel:   "dev",
		Commit:    "6cfb5e1000000000000000000000000000000000",
	})
	if snap := coord.Snapshot(); snap.Machines[0].Status != "restarting" {
		t.Fatalf("expected machine to stay restarting on old commit, got %q", snap.Machines[0].Status)
	}

	env.router.mu.Lock()
	broadcastsBefore := len(env.router.broadcasts)
	env.router.mu.Unlock()

	// Reconnect on target commit transitions machine to completed and broadcasts WS event.
	coord.OnMachineConnected(relay.MachineRuntimeMeta{
		MachineID: "m-mac",
		Online:    true,
		Version:   "dev-20261215-03bf647",
		Channel:   "dev",
		Commit:    targetCommit,
	})

	snap := coord.Snapshot()
	if snap.Machines[0].Status != "completed" {
		t.Fatalf("expected machine status completed after reconnect, got %q", snap.Machines[0].Status)
	}
	env.router.mu.Lock()
	broadcastsAfter := len(env.router.broadcasts)
	env.router.mu.Unlock()
	if broadcastsAfter <= broadcastsBefore {
		t.Fatalf("expected EventFleetUpdateProgress broadcast on machine reconnect completion")
	}
}

func TestCoordinatorSnapshotReconcilesFromRouterMetaAndSkipsSameVersionReinstall(t *testing.T) {
	env := newTestEnv(t)
	coord := NewCoordinator(CoordinatorOptions{
		Store:          env.st,
		Router:         env.router,
		HubUpdater:     env.hubApplier,
		CurrentVersion: env.versionInfo,
		Now:            env.now,
	})

	// Case 1: Normal upgrade (v0.1.0 -> v0.2.0) reconciles via Snapshot() when router already has v0.2.0.
	env.router.mu.Lock()
	env.router.meta["m-up"] = relay.MachineRuntimeMeta{
		MachineID: "m-up",
		Online:    true,
		Version:   "v0.2.0",
		Channel:   "release",
	}
	env.router.meta["m-same"] = relay.MachineRuntimeMeta{
		MachineID: "m-same",
		Online:    true,
		Version:   "v0.2.0",
		Channel:   "release",
	}
	env.router.mu.Unlock()

	coord.mu.Lock()
	coord.current = &protocol.FleetUpdateSnapshot{
		RolloutID: "rollout_reconcile",
		Channel:   "release",
		Version:   "v0.2.0",
		Status:    "completed",
		Machines: []protocol.FleetNodeProgress{
			{Role: "agent", MachineID: "m-up", Name: "Upgraded", Status: "restarting", PreviousVersion: "v0.1.0", TargetVersion: "v0.2.0"},
			{Role: "agent", MachineID: "m-same", Name: "Reinstalled", Status: "restarting", PreviousVersion: "v0.2.0", TargetVersion: "v0.2.0"},
		},
	}
	coord.mu.Unlock()

	snap := coord.Snapshot()
	if snap.Machines[0].Status != "completed" {
		t.Fatalf("expected upgraded machine m-up to reconcile to completed, got %q", snap.Machines[0].Status)
	}
	if snap.Machines[1].Status != "restarting" {
		t.Fatalf("expected same-version reinstall m-same to remain restarting until OnMachineConnected, got %q", snap.Machines[1].Status)
	}

	// Genuine reconnect event promotes same-version reinstall as well.
	coord.OnMachineConnected(relay.MachineRuntimeMeta{
		MachineID: "m-same",
		Online:    true,
		Version:   "v0.2.0",
		Channel:   "release",
	})
	if snap2 := coord.Snapshot(); snap2.Machines[1].Status != "completed" {
		t.Fatalf("expected m-same to complete after OnMachineConnected, got %q", snap2.Machines[1].Status)
	}
}
