package updater

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/cory/actrls/internal/protocol"
	"github.com/cory/actrls/internal/version"
)

const maxFleetUpdateBodyBytes = 1 << 20 // 1 MiB

// AuthMiddleware abstracts auth.Service.RequireAuth so routes stay strictly authenticated.
type AuthMiddleware interface {
	RequireAuth(next http.Handler) http.Handler
}

// HandlerOptions configures the Hub /api/system/* HTTP handler.
type HandlerOptions struct {
	Auth           AuthMiddleware
	Manifests      *ManifestService
	Coordinator    *Coordinator
	HubUpdater     HubApplier
	CurrentVersion func() version.Info
}

// Handler serves authenticated Hub system version, update discovery, and fleet rollout endpoints.
type Handler struct {
	auth           AuthMiddleware
	manifests      *ManifestService
	coordinator    *Coordinator
	hubUpdater     HubApplier
	currentVersion func() version.Info
}

// NewHandler constructs a Hub system update HTTP Handler.
func NewHandler(opts HandlerOptions) *Handler {
	curVerFn := opts.CurrentVersion
	if curVerFn == nil {
		curVerFn = version.Current
	}
	return &Handler{
		auth:           opts.Auth,
		manifests:      opts.Manifests,
		coordinator:    opts.Coordinator,
		hubUpdater:     opts.HubUpdater,
		currentVersion: curVerFn,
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
