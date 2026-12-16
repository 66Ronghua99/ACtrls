package updater

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/66Ronghua99/Hydra/internal/hub/auth"
	"github.com/66Ronghua99/Hydra/internal/hub/store"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	selfupdater "github.com/66Ronghua99/Hydra/internal/updater"
	"github.com/66Ronghua99/Hydra/internal/version"
)

const (
	maxFleetUpdateBodyBytes   = 1 << 20 // 1 MiB
	maxNetworkConfigBodyBytes = 64 << 10 // 64 KiB

	// HubSettingNetworkAccel is the hub_settings key storing Hub's operational
	// network acceleration configuration (direct / proxy / mirror).
	HubSettingNetworkAccel = "network_accel"
)

// AuthMiddleware abstracts auth.Service.RequireAuth so routes stay strictly authenticated.
type AuthMiddleware interface {
	RequireAuth(next http.Handler) http.Handler
}

// NetworkConfigurable is implemented by components supporting live network acceleration
// configuration updates (e.g. *ManifestService and *internal/updater.Updater).
type NetworkConfigurable interface {
	SetNetworkConfig(cfg selfupdater.NetworkConfig) error
	NetworkConfig() selfupdater.NetworkConfig
}

// NetworkConfigStore defines the minimal Hub store operations needed for reading/writing
// Hub operational network acceleration settings and writing redacted audit logs.
type NetworkConfigStore interface {
	GetOwner() (*store.OwnerAuth, error)
	GetHubSetting(key string) (string, int64, bool, error)
	SetHubSetting(key, valueJSON string, updatedAt int64) error
	AppendAudit(actor, event, detail, ip string) error
}

// HandlerOptions configures the Hub /api/system/* HTTP handler.
type HandlerOptions struct {
	Auth                   AuthMiddleware
	Store                  NetworkConfigStore
	Manifests              *ManifestService
	Coordinator            *Coordinator
	Verifier               *OwnerWriteVerifier
	HubUpdater             HubApplier
	InitialNetworkConfig   selfupdater.NetworkConfig
	NetworkConfigSource    string
	NetworkConfigUpdatedAt int64
	AllowInsecureTestHTTP  bool
	CurrentVersion         func() version.Info
	Now                    func() time.Time
}

// Handler serves authenticated Hub system version, update discovery, fleet rollout,
// and Hub network acceleration configuration endpoints.
type Handler struct {
	auth                  AuthMiddleware
	store                 NetworkConfigStore
	manifests             *ManifestService
	coordinator           *Coordinator
	verifier              *OwnerWriteVerifier
	hubUpdater            HubApplier
	allowInsecureTestHTTP bool
	currentVersion        func() version.Info
	now                   func() time.Time

	netMu        sync.Mutex
	netCfg       selfupdater.NetworkConfig
	netSource    string
	netUpdatedAt int64
}

// NewHandler constructs a Hub system update HTTP Handler.
func NewHandler(opts HandlerOptions) *Handler {
	curVerFn := opts.CurrentVersion
	if curVerFn == nil {
		curVerFn = version.Current
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	verifier := opts.Verifier
	if verifier == nil && opts.Coordinator != nil {
		verifier = opts.Coordinator.Verifier()
	}
	if verifier == nil && opts.Store != nil {
		verifier = NewOwnerWriteVerifier(opts.Store)
	}

	allowInsecure := opts.AllowInsecureTestHTTP || (opts.Manifests != nil && opts.Manifests.allowInsecureTestHTTP)

	netCfg := selfupdater.NetworkConfig{Mode: selfupdater.NetworkModeDirect}
	netSource := strings.TrimSpace(opts.NetworkConfigSource)
	netUpdatedAt := opts.NetworkConfigUpdatedAt

	if netSource != "" {
		netCfg = selfupdater.NormalizeNetworkConfig(opts.InitialNetworkConfig)
	} else {
		loadedFromStore := false
		if opts.Store != nil {
			if raw, ts, found, err := opts.Store.GetHubSetting(HubSettingNetworkAccel); err == nil && found {
				var storedCfg selfupdater.NetworkConfig
				if jsonErr := json.Unmarshal([]byte(raw), &storedCfg); jsonErr == nil {
					netCfg = selfupdater.NormalizeNetworkConfig(storedCfg)
					netSource = "store"
					netUpdatedAt = ts
					loadedFromStore = true
				}
			}
		}
		if !loadedFromStore {
			netSource = "default"
			switch {
			case opts.InitialNetworkConfig != (selfupdater.NetworkConfig{}):
				netCfg = selfupdater.NormalizeNetworkConfig(opts.InitialNetworkConfig)
			case opts.Manifests != nil:
				netCfg = opts.Manifests.NetworkConfig()
			default:
				if nc, ok := opts.HubUpdater.(NetworkConfigurable); ok {
					netCfg = nc.NetworkConfig()
				}
			}
		}
	}

	return &Handler{
		auth:                  opts.Auth,
		store:                 opts.Store,
		manifests:             opts.Manifests,
		coordinator:           opts.Coordinator,
		verifier:              verifier,
		hubUpdater:            opts.HubUpdater,
		allowInsecureTestHTTP: allowInsecure,
		currentVersion:        curVerFn,
		now:                   nowFn,
		netCfg:                netCfg,
		netSource:             netSource,
		netUpdatedAt:          netUpdatedAt,
	}
}

// RegisterRoutes wires all /api/system/* routes onto mux behind RequireAuth.
// Fails closed with 401 Unauthorized if no AuthMiddleware is configured.
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	wrap := func(fn http.HandlerFunc) http.Handler {
		if h.auth == nil {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				writeRPCError(w, http.StatusUnauthorized, protocol.ErrUnauthorized, "authentication middleware not configured")
			})
		}
		return h.auth.RequireAuth(fn)
	}
	mux.Handle("GET /api/system/version", wrap(h.handleVersion))
	mux.Handle("GET /api/system/updates", wrap(h.handleUpdates))
	mux.Handle("POST /api/system/fleet-update", wrap(h.handleStartFleetUpdate))
	mux.Handle("GET /api/system/fleet-update/status", wrap(h.handleFleetUpdateStatus))
	mux.Handle("GET /api/system/network-config", wrap(h.handleGetNetworkConfig))
	mux.Handle("PUT /api/system/network-config", wrap(h.handleSetNetworkConfig))
}

func (h *Handler) handleVersion(w http.ResponseWriter, r *http.Request) {
	cur := h.currentVersion()
	eligible := false
	reason := "hub self-updater is not configured"
	if h.hubUpdater != nil {
		eligible, reason = h.hubUpdater.Eligible()
	}
	writeJSON(w, http.StatusOK, protocol.SystemVersionResponse{
		Version:          cur.Version,
		Channel:          cur.Channel,
		Commit:           cur.Commit,
		ShortCommit:      cur.ShortCommit,
		BuildTime:        cur.BuildTime,
		OS:               cur.OS,
		Arch:             cur.Arch,
		Eligible:         eligible,
		IneligibleReason: reason,
	})
}

func (h *Handler) handleUpdates(w http.ResponseWriter, r *http.Request) {
	if h.manifests == nil {
		writeRPCError(w, http.StatusInternalServerError, protocol.ErrInternal, "manifest service not configured")
		return
	}

	channel := strings.TrimSpace(r.URL.Query().Get("channel"))
	if channel == "" {
		channel = "release"
	}
	if channel != "release" && channel != "dev" {
		writeRPCError(w, http.StatusBadRequest, protocol.ErrBadRequest, "channel must be release or dev")
		return
	}

	refreshParam := strings.TrimSpace(r.URL.Query().Get("refresh"))
	refresh := false
	switch strings.ToLower(refreshParam) {
	case "", "0", "false":
		refresh = false
	case "1", "true":
		refresh = true
	default:
		writeRPCError(w, http.StatusBadRequest, protocol.ErrBadRequest, "refresh must be 0 or 1")
		return
	}

	resp, err := h.manifests.CheckUpdates(r.Context(), channel, refresh)
	if err != nil {
		writeRPCError(w, http.StatusBadGateway, protocol.ErrInternal, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) handleStartFleetUpdate(w http.ResponseWriter, r *http.Request) {
	if h.coordinator == nil {
		writeRPCError(w, http.StatusInternalServerError, protocol.ErrInternal, "fleet rollout coordinator not configured")
		return
	}

	var req protocol.FleetUpdateRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxFleetUpdateBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeRPCError(w, http.StatusBadRequest, protocol.ErrBadRequest, "invalid fleet update request body")
		return
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		writeRPCError(w, http.StatusBadRequest, protocol.ErrBadRequest, "unexpected trailing data in request body")
		return
	}

	snap, rpcErr := h.coordinator.StartRollout(req)
	if rpcErr != nil {
		writeRPCError(w, statusForRPCError(rpcErr.Code), rpcErr.Code, rpcErr.Message)
		return
	}
	writeJSON(w, http.StatusAccepted, snap)
}

func (h *Handler) handleFleetUpdateStatus(w http.ResponseWriter, r *http.Request) {
	if h.coordinator == nil {
		writeRPCError(w, http.StatusInternalServerError, protocol.ErrInternal, "fleet rollout coordinator not configured")
		return
	}
	writeJSON(w, http.StatusOK, h.coordinator.Snapshot())
}

func (h *Handler) handleGetNetworkConfig(w http.ResponseWriter, _ *http.Request) {
	h.netMu.Lock()
	cfg := h.netCfg
	source := h.netSource
	updatedAt := h.netUpdatedAt
	h.netMu.Unlock()

	writeJSON(w, http.StatusOK, buildNetworkConfigView(cfg, source, updatedAt))
}

func (h *Handler) handleSetNetworkConfig(w http.ResponseWriter, r *http.Request) {
	if h.store == nil || h.verifier == nil {
		writeRPCError(w, http.StatusInternalServerError, protocol.ErrInternal, "hub network config store or verifier not configured")
		return
	}

	var env protocol.SignedWriteEnvelope
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxNetworkConfigBodyBytes))
	if err := dec.Decode(&env); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeRPCError(w, http.StatusRequestEntityTooLarge, protocol.ErrBadRequest, "network config request body too large")
			return
		}
		writeRPCError(w, http.StatusBadRequest, protocol.ErrBadRequest, "invalid signed network config request body")
		return
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		writeRPCError(w, http.StatusBadRequest, protocol.ErrBadRequest, "unexpected trailing data in request body")
		return
	}

	now := h.now()
	if rpcErr := h.verifier.Verify(env, "hub", protocol.ActionSetHubNetworkConfig, now); rpcErr != nil {
		writeRPCError(w, statusForRPCError(rpcErr.Code), rpcErr.Code, rpcErr.Message)
		return
	}

	rawPayload := bytes.TrimSpace(env.Payload)
	if len(rawPayload) == 0 || rawPayload[0] != '{' {
		writeRPCError(w, http.StatusBadRequest, protocol.ErrBadRequest, "network config payload must be a JSON object")
		return
	}
	var payload protocol.SetHubNetworkConfigPayload
	if err := json.Unmarshal(rawPayload, &payload); err != nil {
		writeRPCError(w, http.StatusBadRequest, protocol.ErrBadRequest, "invalid network config payload")
		return
	}

	h.netMu.Lock()
	defer h.netMu.Unlock()

	mode := strings.TrimSpace(payload.Mode)
	if mode == "" {
		mode = string(selfupdater.NetworkModeDirect)
	}
	submittedProxy := strings.TrimSpace(payload.ProxyURL)
	submittedMirror := strings.TrimSpace(payload.MirrorURL)

	currentProxy := strings.TrimSpace(h.netCfg.ProxyURL)
	redactedCurrent, _ := selfupdater.RedactProxyURL(currentProxy)

	effectiveProxy := submittedProxy
	if payload.PreserveProxyCredentials {
		if mode == string(selfupdater.NetworkModeProxy) {
			if submittedProxy == "" || (currentProxy != "" && submittedProxy == redactedCurrent) {
				if currentProxy == "" {
					writeRPCError(w, http.StatusBadRequest, protocol.ErrBadRequest, "no stored proxy_url available to preserve credentials")
					return
				}
				effectiveProxy = currentProxy
			}
		} else if currentProxy != "" && submittedProxy != "" && submittedProxy == redactedCurrent {
			effectiveProxy = currentProxy
		}
	}

	nextCfg := selfupdater.NetworkConfig{
		Mode:      selfupdater.NetworkMode(mode),
		ProxyURL:  effectiveProxy,
		MirrorURL: submittedMirror,
	}
	if err := selfupdater.ValidateNetworkConfig(nextCfg, h.allowInsecureTestHTTP); err != nil {
		writeRPCError(w, http.StatusBadRequest, protocol.ErrBadRequest, sanitizeProxyError(err, effectiveProxy).Error())
		return
	}
	nextCfg = selfupdater.NormalizeNetworkConfig(nextCfg)

	cfgBytes, err := marshalNoEscape(nextCfg)
	if err != nil {
		writeRPCError(w, http.StatusInternalServerError, protocol.ErrInternal, "encode hub network config failed")
		return
	}

	nowUnix := now.Unix()
	if err := h.store.SetHubSetting(HubSettingNetworkAccel, string(cfgBytes), nowUnix); err != nil {
		writeRPCError(w, http.StatusInternalServerError, protocol.ErrInternal, "persist hub network config failed")
		return
	}

	prevCfg := h.netCfg
	manifestsUpdated := false
	if h.manifests != nil {
		if err := h.manifests.SetNetworkConfig(nextCfg); err != nil {
			writeRPCError(w, http.StatusInternalServerError, protocol.ErrInternal, "apply network config to manifest service failed: "+sanitizeProxyError(err, nextCfg.ProxyURL).Error())
			return
		}
		manifestsUpdated = true
	}
	if nc, ok := h.hubUpdater.(NetworkConfigurable); ok {
		if err := nc.SetNetworkConfig(nextCfg); err != nil {
			if manifestsUpdated && h.manifests != nil {
				_ = h.manifests.SetNetworkConfig(prevCfg)
			}
			writeRPCError(w, http.StatusInternalServerError, protocol.ErrInternal, "apply network config to hub updater failed: "+sanitizeProxyError(err, nextCfg.ProxyURL).Error())
			return
		}
	}

	h.netCfg = nextCfg
	h.netSource = "store"
	h.netUpdatedAt = nowUnix

	_ = h.store.AppendAudit("owner", protocol.ActionSetHubNetworkConfig, formatNetworkAuditDetail(nextCfg), auth.ClientIP(r))

	writeJSON(w, http.StatusOK, buildNetworkConfigView(nextCfg, "store", nowUnix))
}

func buildNetworkConfigView(cfg selfupdater.NetworkConfig, source string, updatedAt int64) protocol.NetworkAccelConfigView {
	norm := selfupdater.NormalizeNetworkConfig(cfg)
	maskedProxy, hasCreds := selfupdater.RedactProxyURL(norm.ProxyURL)
	return protocol.NetworkAccelConfigView{
		Mode:                string(norm.Mode),
		ProxyURL:            maskedProxy,
		HasProxyCredentials: hasCreds,
		MirrorURL:           norm.MirrorURL,
		EffectiveSource:     source,
		UpdatedAt:           updatedAt,
	}
}

func formatNetworkAuditDetail(cfg selfupdater.NetworkConfig) string {
	norm := selfupdater.NormalizeNetworkConfig(cfg)
	parts := []string{fmt.Sprintf("mode=%s", norm.Mode)}
	if norm.ProxyURL != "" {
		maskedProxy, hasCreds := selfupdater.RedactProxyURL(norm.ProxyURL)
		parts = append(parts, fmt.Sprintf("proxy_url=%s", maskedProxy))
		parts = append(parts, fmt.Sprintf("has_proxy_credentials=%t", hasCreds))
	}
	if norm.MirrorURL != "" {
		parts = append(parts, fmt.Sprintf("mirror_url=%s", norm.MirrorURL))
	}
	return strings.Join(parts, " ")
}

func statusForRPCError(code protocol.ErrorCode) int {
	switch code {
	case protocol.ErrInvalidSignature, protocol.ErrClockSkew, protocol.ErrReplayNonce, protocol.ErrUnauthorized:
		return http.StatusForbidden
	case protocol.ErrUpdateInProgress:
		return http.StatusConflict
	case protocol.ErrBadRequest, protocol.ErrUpdateNotSupported:
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

func writeRPCError(w http.ResponseWriter, status int, code protocol.ErrorCode, msg string) {
	writeJSON(w, status, map[string]any{
		"code":  code,
		"error": msg,
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}
