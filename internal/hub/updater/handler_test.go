package updater

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/66Ronghua99/Hydra/internal/crypto"
	"github.com/66Ronghua99/Hydra/internal/hub/store"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	selfupdater "github.com/66Ronghua99/Hydra/internal/updater"
)

type configurableMockHubApplier struct {
	mockHubApplier
	netMu  sync.Mutex
	netCfg selfupdater.NetworkConfig
	setErr error
}

func (m *configurableMockHubApplier) SetNetworkConfig(cfg selfupdater.NetworkConfig) error {
	m.netMu.Lock()
	defer m.netMu.Unlock()
	if m.setErr != nil {
		return m.setErr
	}
	m.netCfg = selfupdater.NormalizeNetworkConfig(cfg)
	return nil
}

func (m *configurableMockHubApplier) NetworkConfig() selfupdater.NetworkConfig {
	m.netMu.Lock()
	defer m.netMu.Unlock()
	return selfupdater.NormalizeNetworkConfig(m.netCfg)
}

type auditEntry struct {
	actor  string
	event  string
	detail string
	ip     string
}

type spyNetworkStore struct {
	*store.Store
	mu          sync.Mutex
	audits      []auditEntry
	setErr      error
}

func (s *spyNetworkStore) SetHubSetting(key, valueJSON string, updatedAt int64) error {
	s.mu.Lock()
	err := s.setErr
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.Store.SetHubSetting(key, valueJSON, updatedAt)
}

func (s *spyNetworkStore) AppendAudit(actor, event, detail, ip string) error {
	s.mu.Lock()
	s.audits = append(s.audits, auditEntry{
		actor:  actor,
		event:  event,
		detail: detail,
		ip:     ip,
	})
	s.mu.Unlock()
	return s.Store.AppendAudit(actor, event, detail, ip)
}

func (s *spyNetworkStore) Audits() []auditEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]auditEntry, len(s.audits))
	copy(out, s.audits)
	return out
}

func doAuthedJSON(t *testing.T, method, url string, cookies []*http.Cookie, body []byte) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	return resp
}

func TestHandlerGetNetworkConfigRedactionAndAuth(t *testing.T) {
	env := newTestEnv(t)
	spyStore := &spyNetworkStore{Store: env.st}
	hubUpd := &configurableMockHubApplier{
		mockHubApplier: mockHubApplier{eligible: true},
		netCfg: selfupdater.NetworkConfig{
			Mode:     selfupdater.NetworkModeProxy,
			ProxyURL: "http://alice:top-secret-pw@127.0.0.1:17890",
		},
	}
	manifestSvc := NewManifestService(ManifestOptions{
		Store:          env.st,
		Router:         env.router,
		HubUpdater:     hubUpd,
		CurrentVersion: env.versionInfo,
		Now:            env.now,
		NetworkConfig: selfupdater.NetworkConfig{
			Mode:     selfupdater.NetworkModeProxy,
			ProxyURL: "http://alice:top-secret-pw@127.0.0.1:17890",
		},
	})
	coord := NewCoordinator(CoordinatorOptions{
		Store:          env.st,
		Router:         env.router,
		HubUpdater:     hubUpd,
		CurrentVersion: env.versionInfo,
		Now:            env.now,
	})
	h := NewHandler(HandlerOptions{
		Auth:                   env.authSvc,
		Store:                  spyStore,
		Manifests:              manifestSvc,
		Coordinator:            coord,
		HubUpdater:             hubUpd,
		InitialNetworkConfig:   selfupdater.NetworkConfig{Mode: selfupdater.NetworkModeProxy, ProxyURL: "http://alice:top-secret-pw@127.0.0.1:17890"},
		NetworkConfigSource:    "env",
		NetworkConfigUpdatedAt: 1700000001,
		CurrentVersion:         env.versionInfo,
		Now:                    env.now,
	})

	mux := http.NewServeMux()
	env.authSvc.RegisterRoutes(mux)
	h.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Unauthenticated GET must return 401.
	respUnauth, err := http.Get(srv.URL + "/api/system/network-config")
	if err != nil {
		t.Fatalf("unauth GET: %v", err)
	}
	respUnauth.Body.Close()
	if respUnauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated GET, got %d", respUnauth.StatusCode)
	}

	cookies := env.loginOwner(t, srv.URL)
	resp := doAuthedJSON(t, http.MethodGet, srv.URL+"/api/system/network-config", cookies, nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", resp.StatusCode)
	}

	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	rawBody := buf.String()
	if strings.Contains(rawBody, "top-secret-pw") {
		t.Fatalf("GET response leaked plaintext proxy password: %s", rawBody)
	}

	var view protocol.NetworkAccelConfigView
	if err := json.Unmarshal(buf.Bytes(), &view); err != nil {
		t.Fatalf("decode view: %v", err)
	}
	if view.Mode != "proxy" || view.ProxyURL != "http://alice:***@127.0.0.1:17890" || !view.HasProxyCredentials || view.EffectiveSource != "env" || view.UpdatedAt != 1700000001 {
		t.Fatalf("unexpected redacted view: %+v", view)
	}
}

func TestHandlerPutNetworkConfigSecurityPersistHotReloadPreserveAndAudit(t *testing.T) {
	env := newTestEnv(t)
	spyStore := &spyNetworkStore{Store: env.st}
	hubUpd := &configurableMockHubApplier{
		mockHubApplier: mockHubApplier{eligible: true},
	}
	manifestSvc := NewManifestService(ManifestOptions{
		Store:          env.st,
		Router:         env.router,
		HubUpdater:     hubUpd,
		CurrentVersion: env.versionInfo,
		Now:            env.now,
	})
	coord := NewCoordinator(CoordinatorOptions{
		Store:          env.st,
		Router:         env.router,
		HubUpdater:     hubUpd,
		CurrentVersion: env.versionInfo,
		Now:            env.now,
	})
	h := NewHandler(HandlerOptions{
		Auth:           env.authSvc,
		Store:          spyStore,
		Manifests:      manifestSvc,
		Coordinator:    coord,
		HubUpdater:     hubUpd,
		CurrentVersion: env.versionInfo,
		Now:            env.now,
	})

	mux := http.NewServeMux()
	env.authSvc.RegisterRoutes(mux)
	h.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	nowUnix := env.now().Unix()
	cookies := env.loginOwner(t, srv.URL)

	// 1. Missing auth -> 401.
	validPayload := protocol.SetHubNetworkConfigPayload{
		Mode:     "proxy",
		ProxyURL: "http://alice:p@ssword123@127.0.0.1:17890",
	}
	validEnv := signEnvelope(t, env.ownerPriv, "hub", protocol.ActionSetHubNetworkConfig, "nonce-unauth", nowUnix, validPayload)
	validBytes, _ := json.Marshal(validEnv)

	respUnauth := doAuthedJSON(t, http.MethodPut, srv.URL+"/api/system/network-config", nil, validBytes)
	respUnauth.Body.Close()
	if respUnauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth cookie, got %d", respUnauth.StatusCode)
	}

	// 2. Unsigned / forged Ed25519 signature -> 403.
	_, roguePriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	forgedEnv := signEnvelope(t, roguePriv, "hub", protocol.ActionSetHubNetworkConfig, "nonce-forged", nowUnix, validPayload)
	forgedBytes, _ := json.Marshal(forgedEnv)
	respForged := doAuthedJSON(t, http.MethodPut, srv.URL+"/api/system/network-config", cookies, forgedBytes)
	respForged.Body.Close()
	if respForged.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for forged signature, got %d", respForged.StatusCode)
	}

	unsignedEnv := validEnv
	unsignedEnv.OwnerSig = ""
	unsignedBytes, _ := json.Marshal(unsignedEnv)
	respUnsigned := doAuthedJSON(t, http.MethodPut, srv.URL+"/api/system/network-config", cookies, unsignedBytes)
	respUnsigned.Body.Close()
	if respUnsigned.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for missing signature, got %d", respUnsigned.StatusCode)
	}

	// 3. Invalid mirror URL (non-HTTPS and private IP) -> 400.
	for i, badMirror := range []string{"http://mirror.example.com", "https://127.0.0.1:8443", "https://10.0.0.1"} {
		badEnv := signEnvelope(t, env.ownerPriv, "hub", protocol.ActionSetHubNetworkConfig, "nonce-bad-mirror-"+string(rune('a'+i)), nowUnix, protocol.SetHubNetworkConfigPayload{
			Mode:      "mirror",
			MirrorURL: badMirror,
		})
		b, _ := json.Marshal(badEnv)
		resp := doAuthedJSON(t, http.MethodPut, srv.URL+"/api/system/network-config", cookies, b)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for invalid mirror %q, got %d", badMirror, resp.StatusCode)
		}
	}

	// 4. PreserveProxyCredentials=true with no stored proxy -> 400.
	noStoredEnv := signEnvelope(t, env.ownerPriv, "hub", protocol.ActionSetHubNetworkConfig, "nonce-no-stored", nowUnix, protocol.SetHubNetworkConfigPayload{
		Mode:                     "proxy",
		PreserveProxyCredentials: true,
	})
	noStoredBytes, _ := json.Marshal(noStoredEnv)
	respNoStored := doAuthedJSON(t, http.MethodPut, srv.URL+"/api/system/network-config", cookies, noStoredBytes)
	respNoStored.Body.Close()
	if respNoStored.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when preserving credentials with no stored proxy, got %d", respNoStored.StatusCode)
	}

	// 5. Trailing JSON data rejected with 400.
	respTrailing := doAuthedJSON(t, http.MethodPut, srv.URL+"/api/system/network-config", cookies, append(append([]byte(nil), validBytes...), []byte(` {"extra":1}`)...))
	respTrailing.Body.Close()
	if respTrailing.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for trailing JSON data, got %d", respTrailing.StatusCode)
	}

	// 6. Valid signed PUT sets proxy with credentials, persists to hub_settings, hot-updates ManifestService & HubUpdater, and writes redacted audit log.
	proxyRaw := "http://alice:s3cr3tPass@127.0.0.1:17890"
	proxyEnv := signEnvelope(t, env.ownerPriv, "hub", protocol.ActionSetHubNetworkConfig, "nonce-proxy-1", nowUnix, protocol.SetHubNetworkConfigPayload{
		Mode:     "proxy",
		ProxyURL: proxyRaw,
	})
	proxyBytes, _ := json.Marshal(proxyEnv)
	respOK := doAuthedJSON(t, http.MethodPut, srv.URL+"/api/system/network-config", cookies, proxyBytes)
	var respBuf bytes.Buffer
	_, _ = respBuf.ReadFrom(respOK.Body)
	respOK.Body.Close()
	if respOK.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK for valid signed PUT, got %d: %s", respOK.StatusCode, respBuf.String())
	}
	if strings.Contains(respBuf.String(), "s3cr3tPass") {
		t.Fatalf("PUT response leaked plaintext proxy password: %s", respBuf.String())
	}

	var view protocol.NetworkAccelConfigView
	if err := json.Unmarshal(respBuf.Bytes(), &view); err != nil {
		t.Fatalf("decode PUT view: %v", err)
	}
	if view.Mode != "proxy" || view.ProxyURL != "http://alice:***@127.0.0.1:17890" || !view.HasProxyCredentials || view.EffectiveSource != "store" || view.UpdatedAt != nowUnix {
		t.Fatalf("unexpected PUT view: %+v", view)
	}

	// Verify hub_settings persistence.
	storedJSON, storedTS, found, err := env.st.GetHubSetting(HubSettingNetworkAccel)
	if err != nil || !found || storedTS != nowUnix {
		t.Fatalf("expected hub_settings persisted, got (%q, %d, %v, %v)", storedJSON, storedTS, found, err)
	}
	var storedCfg selfupdater.NetworkConfig
	if err := json.Unmarshal([]byte(storedJSON), &storedCfg); err != nil {
		t.Fatalf("unmarshal stored config: %v", err)
	}
	if storedCfg.Mode != selfupdater.NetworkModeProxy || storedCfg.ProxyURL != proxyRaw {
		t.Fatalf("unexpected stored config: %+v", storedCfg)
	}

	// Verify hot-update on ManifestService and HubUpdater.
	if got := manifestSvc.NetworkConfig(); got.Mode != selfupdater.NetworkModeProxy || got.ProxyURL != proxyRaw {
		t.Fatalf("ManifestService not hot-updated: %+v", got)
	}
	if got := hubUpd.NetworkConfig(); got.Mode != selfupdater.NetworkModeProxy || got.ProxyURL != proxyRaw {
		t.Fatalf("HubUpdater not hot-updated: %+v", got)
	}

	// Verify redacted audit log without plaintext password.
	audits := spyStore.Audits()
	var foundAudit *auditEntry
	for i := range audits {
		if audits[i].event == protocol.ActionSetHubNetworkConfig {
			foundAudit = &audits[i]
		}
	}
	if foundAudit == nil {
		t.Fatalf("expected audit entry for %s", protocol.ActionSetHubNetworkConfig)
	}
	if foundAudit.actor != "owner" {
		t.Fatalf("expected audit actor=owner, got %q", foundAudit.actor)
	}
	if strings.Contains(foundAudit.detail, "s3cr3tPass") {
		t.Fatalf("audit detail leaked plaintext proxy password: %q", foundAudit.detail)
	}
	if !strings.Contains(foundAudit.detail, "http://alice:***@127.0.0.1:17890") {
		t.Fatalf("expected masked proxy_url in audit detail, got %q", foundAudit.detail)
	}

	// 7. Replayed nonce MUST be rejected with 403.
	respReplay := doAuthedJSON(t, http.MethodPut, srv.URL+"/api/system/network-config", cookies, proxyBytes)
	respReplay.Body.Close()
	if respReplay.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for replayed nonce, got %d", respReplay.StatusCode)
	}

	// 8. PreserveProxyCredentials=true with redacted ProxyURL preserves real stored password.
	preserveEnv1 := signEnvelope(t, env.ownerPriv, "hub", protocol.ActionSetHubNetworkConfig, "nonce-preserve-redacted", nowUnix, protocol.SetHubNetworkConfigPayload{
		Mode:                     "proxy",
		ProxyURL:                 "http://alice:***@127.0.0.1:17890",
		PreserveProxyCredentials: true,
	})
	p1Bytes, _ := json.Marshal(preserveEnv1)
	respP1 := doAuthedJSON(t, http.MethodPut, srv.URL+"/api/system/network-config", cookies, p1Bytes)
	respP1.Body.Close()
	if respP1.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for preserve with redacted URL, got %d", respP1.StatusCode)
	}
	if got := manifestSvc.NetworkConfig(); got.ProxyURL != proxyRaw {
		t.Fatalf("expected stored proxy credentials preserved on redacted submit, got %q", got.ProxyURL)
	}

	// 9. PreserveProxyCredentials=true with empty ProxyURL also preserves real stored password.
	preserveEnv2 := signEnvelope(t, env.ownerPriv, "hub", protocol.ActionSetHubNetworkConfig, "nonce-preserve-empty", nowUnix, protocol.SetHubNetworkConfigPayload{
		Mode:                     "proxy",
		ProxyURL:                 "",
		PreserveProxyCredentials: true,
	})
	p2Bytes, _ := json.Marshal(preserveEnv2)
	respP2 := doAuthedJSON(t, http.MethodPut, srv.URL+"/api/system/network-config", cookies, p2Bytes)
	respP2.Body.Close()
	if respP2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for preserve with empty URL, got %d", respP2.StatusCode)
	}
	if got := hubUpd.NetworkConfig(); got.ProxyURL != proxyRaw {
		t.Fatalf("expected stored proxy credentials preserved on empty submit, got %q", got.ProxyURL)
	}

	// 10. DB persistence error fails closed without mutating ManifestService or HubUpdater.
	spyStore.mu.Lock()
	spyStore.setErr = errors.New("simulated sqlite failure")
	spyStore.mu.Unlock()

	mirrorEnv := signEnvelope(t, env.ownerPriv, "hub", protocol.ActionSetHubNetworkConfig, "nonce-db-fail", nowUnix, protocol.SetHubNetworkConfigPayload{
		Mode:      "mirror",
		MirrorURL: "https://ghproxy.example.com/",
	})
	mirrorBytes, _ := json.Marshal(mirrorEnv)
	respDBFail := doAuthedJSON(t, http.MethodPut, srv.URL+"/api/system/network-config", cookies, mirrorBytes)
	respDBFail.Body.Close()
	if respDBFail.StatusCode != http.StatusInternalServerError {
		t.Fatalf("expected 500 when DB persistence fails, got %d", respDBFail.StatusCode)
	}
	if got := manifestSvc.NetworkConfig(); got.Mode != selfupdater.NetworkModeProxy || got.ProxyURL != proxyRaw {
		t.Fatalf("ManifestService must remain unchanged when DB persist fails, got %+v", got)
	}
	if got := hubUpd.NetworkConfig(); got.Mode != selfupdater.NetworkModeProxy || got.ProxyURL != proxyRaw {
		t.Fatalf("HubUpdater must remain unchanged when DB persist fails, got %+v", got)
	}

	// Clear simulated DB error and verify switch to mirror succeeds.
	spyStore.mu.Lock()
	spyStore.setErr = nil
	spyStore.mu.Unlock()

	mirrorEnv2 := signEnvelope(t, env.ownerPriv, "hub", protocol.ActionSetHubNetworkConfig, "nonce-mirror-ok", nowUnix, protocol.SetHubNetworkConfigPayload{
		Mode:      "mirror",
		MirrorURL: "https://ghproxy.example.com/",
	})
	mirrorBytes2, _ := json.Marshal(mirrorEnv2)
	respMirrorOK := doAuthedJSON(t, http.MethodPut, srv.URL+"/api/system/network-config", cookies, mirrorBytes2)
	var mirrorView protocol.NetworkAccelConfigView
	_ = json.NewDecoder(respMirrorOK.Body).Decode(&mirrorView)
	respMirrorOK.Body.Close()
	if respMirrorOK.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for mirror switch, got %d", respMirrorOK.StatusCode)
	}
	if mirrorView.Mode != "mirror" || mirrorView.MirrorURL != "https://ghproxy.example.com" || mirrorView.HasProxyCredentials {
		t.Fatalf("unexpected mirror view: %+v", mirrorView)
	}
	if got := manifestSvc.NetworkConfig(); got.Mode != selfupdater.NetworkModeMirror || got.MirrorURL != "https://ghproxy.example.com" {
		t.Fatalf("ManifestService mirror config mismatch: %+v", got)
	}
	if got := hubUpd.NetworkConfig(); got.Mode != selfupdater.NetworkModeMirror || got.MirrorURL != "https://ghproxy.example.com" {
		t.Fatalf("HubUpdater mirror config mismatch: %+v", got)
	}
}
