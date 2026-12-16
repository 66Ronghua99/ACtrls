package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/66Ronghua99/Hydra/internal/crypto"
	"github.com/66Ronghua99/Hydra/internal/hub/store"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

const (
	AccessCookieName  = "actrl_access"
	RefreshCookieName = "actrl_refresh"
	AccessTTL         = 15 * time.Minute
	RefreshTTL        = 30 * 24 * time.Hour

	globalRateLimitKey  = "__global__"
	maxConcurrentLogins = 2
	maxRequestBodySize  = 8192
	maxDeviceLabelLen   = 128
	maxUserAgentLen     = 512
)

type deviceIDContextKey struct{}

// DeviceIDFromContext returns the authenticated device ID set by RequireAuth, if any.
func DeviceIDFromContext(ctx context.Context) string {
	v, _ := ctx.Value(deviceIDContextKey{}).(string)
	return v
}

type AlertFunc func(title, body string)

type Service struct {
	store           *store.Store
	secureCookies   bool
	alert           AlertFunc
	loginLimiter    *RateLimiter
	refreshLimiter  *RateLimiter
	publicLimiter   *RateLimiter
	loginSem        chan struct{}
	refreshMu       sync.Mutex
	hookMu          sync.RWMutex
	onDeviceRevoked func(deviceID string)
	now             func() time.Time
}

func NewService(st *store.Store, secureCookies bool, alert AlertFunc) *Service {
	return &Service{
		store:          st,
		secureCookies:  secureCookies,
		alert:          alert,
		loginLimiter:   NewRateLimiter(5, 10*time.Minute, 15*time.Minute),
		refreshLimiter: NewRateLimiter(15, 10*time.Minute, 15*time.Minute),
		publicLimiter:  NewRateLimiter(15, 10*time.Minute, 15*time.Minute),
		loginSem:       make(chan struct{}, maxConcurrentLogins),
		now:            time.Now,
	}
}

func (s *Service) SetOnDeviceRevoked(fn func(deviceID string)) {
	s.hookMu.Lock()
	s.onDeviceRevoked = fn
	s.hookMu.Unlock()
}

func (s *Service) notifyDeviceRevoked(deviceID string) {
	s.hookMu.RLock()
	fn := s.onDeviceRevoked
	s.hookMu.RUnlock()
	if fn != nil {
		fn(deviceID)
	}
}

func (s *Service) LimitPublicIP(ip string) bool {
	return s.publicLimiter.Allow(ip, s.now())
}

func (s *Service) RecordPublicFailure(ip string) {
	s.publicLimiter.RecordFailure(ip, s.now())
}

func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/auth/refresh", s.handleRefresh)
	mux.HandleFunc("POST /api/auth/logout", s.handleLogout)
	mux.Handle("GET /api/auth/me", s.RequireAuth(http.HandlerFunc(s.handleMe)))
	mux.Handle("GET /api/auth/devices", s.RequireAuth(http.HandlerFunc(s.handleListDevices)))
	mux.Handle("DELETE /api/auth/devices/{id}", s.RequireAuth(http.HandlerFunc(s.handleRevokeDevice)))
	mux.Handle("POST /api/auth/devices/revoke-all", s.RequireAuth(http.HandlerFunc(s.handleRevokeAllDevices)))
}

type loginRequest struct {
	Password     string `json:"password"`
	TOTPCode     string `json:"totp_code"`
	RecoveryCode string `json:"recovery_code"`
	DeviceLabel  string `json:"device_label"`
}

func (s *Service) handleLogin(w http.ResponseWriter, r *http.Request) {
	select {
	case s.loginSem <- struct{}{}:
		defer func() { <-s.loginSem }()
	default:
		writeError(w, http.StatusTooManyRequests, "too many concurrent login attempts")
		return
	}

	now := s.now()
	ip := ClientIP(r)
	if !s.loginLimiter.Allow(ip, now) || !s.loginLimiter.Allow(globalRateLimitKey, now) {
		writeError(w, http.StatusTooManyRequests, "too many failed attempts, temporarily locked")
		return
	}

	var req loginRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBodySize)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	owner, err := s.store.GetOwner()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if owner == nil {
		writeError(w, http.StatusServiceUnavailable, "hub not initialized")
		return
	}

	pwOK, _ := crypto.VerifyPassword(req.Password, owner.PasswordHash)
	secondFactorOK := false
	if pwOK {
		if strings.TrimSpace(req.TOTPCode) != "" {
			secondFactorOK = crypto.VerifyTOTP(owner.TOTPSecret, req.TOTPCode, now)
		} else if strings.TrimSpace(req.RecoveryCode) != "" {
			ok, consumeErr := s.store.ConsumeRecoveryCode(req.RecoveryCode)
			if consumeErr != nil {
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
			secondFactorOK = ok
		}
	}

	if !pwOK || !secondFactorOK {
		_ = s.store.AppendAudit("unknown", "login_failed", "invalid credentials", ip)
		lockedIP := s.loginLimiter.RecordFailure(ip, now)
		lockedGlobal := s.loginLimiter.RecordFailure(globalRateLimitKey, now)
		if (lockedIP || lockedGlobal) && s.alert != nil {
			s.alert("Hydra Security Alert", "Repeated failed login attempts triggered lockout from IP "+ip)
		}
		writeError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}

	s.loginLimiter.Reset(ip)
	s.loginLimiter.Reset(globalRateLimitKey)

	label := truncateString(strings.TrimSpace(req.DeviceLabel), maxDeviceLabelLen)
	if label == "" {
		label = "Web Browser"
	}
	ua := truncateString(r.UserAgent(), maxUserAgentLen)

	deviceID := "dev_" + uuid.NewString()
	refreshRaw, err := crypto.RandomToken("actrl_rt_", 32)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if err := s.store.CreateDevice(store.ClientDevice{
		ID:               deviceID,
		Label:            label,
		RefreshTokenHash: crypto.HashToken(refreshRaw),
		LastIP:           ip,
		LastUA:           ua,
		CreatedAt:        now.Unix(),
		LastUsedAt:       now.Unix(),
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	accessJWT, err := s.issueAccessJWT(owner.JWTSecret, deviceID, now)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	s.setSessionCookies(w, accessJWT, refreshRaw)
	_ = s.store.AppendAudit("owner", "login_success", "device="+label, ip)
	if s.alert != nil {
		s.alert("Hydra New Login", "Device '"+label+"' logged in from "+ip)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"device_id":    deviceID,
		"vault_salt":   base64.StdEncoding.EncodeToString(owner.VaultSalt),
		"owner_pubkey": owner.OwnerPubKey,
	})
}

func (s *Service) handleRefresh(w http.ResponseWriter, r *http.Request) {
	now := s.now()
	ip := ClientIP(r)
	if !s.refreshLimiter.Allow(ip, now) {
		writeError(w, http.StatusTooManyRequests, "too many failed attempts, temporarily locked")
		return
	}

	cookie, err := r.Cookie(RefreshCookieName)
	if err != nil || cookie.Value == "" {
		s.refreshLimiter.RecordFailure(ip, now)
		writeError(w, http.StatusUnauthorized, "missing refresh token")
		return
	}

	owner, err := s.store.GetOwner()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if owner == nil {
		writeError(w, http.StatusServiceUnavailable, "hub not initialized")
		return
	}

	newRefresh, err := crypto.RandomToken("actrl_rt_", 32)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	ua := truncateString(r.UserAgent(), maxUserAgentLen)

	s.refreshMu.Lock()
	dev, err := s.store.GetDeviceByRefreshHash(crypto.HashToken(cookie.Value))
	if err != nil {
		s.refreshMu.Unlock()
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if dev == nil || dev.Revoked {
		s.refreshMu.Unlock()
		s.refreshLimiter.RecordFailure(ip, now)
		s.clearSessionCookies(w)
		writeError(w, http.StatusUnauthorized, "invalid or revoked session")
		return
	}
	if dev.LastUsedAt <= 0 || now.Sub(time.Unix(dev.LastUsedAt, 0)) > RefreshTTL {
		_ = s.store.RevokeDevice(dev.ID)
		s.refreshMu.Unlock()
		s.notifyDeviceRevoked(dev.ID)
		s.refreshLimiter.RecordFailure(ip, now)
		s.clearSessionCookies(w)
		writeError(w, http.StatusUnauthorized, "refresh session expired")
		return
	}
	rotateErr := s.store.RotateDeviceRefresh(dev.ID, crypto.HashToken(newRefresh), ip, ua)
	s.refreshMu.Unlock()

	if rotateErr != nil {
		if errors.Is(rotateErr, store.ErrNotFound) {
			s.refreshLimiter.RecordFailure(ip, now)
			s.clearSessionCookies(w)
			writeError(w, http.StatusUnauthorized, "session rotation failed")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	accessJWT, err := s.issueAccessJWT(owner.JWTSecret, dev.ID, now)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	s.refreshLimiter.Reset(ip)
	s.setSessionCookies(w, accessJWT, newRefresh)
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "device_id": dev.ID})
}

func (s *Service) handleLogout(w http.ResponseWriter, r *http.Request) {
	var revokedID string
	if c, err := r.Cookie(RefreshCookieName); err == nil && c.Value != "" {
		if dev, err := s.store.GetDeviceByRefreshHash(crypto.HashToken(c.Value)); err == nil && dev != nil && !dev.Revoked {
			if err := s.store.RevokeDevice(dev.ID); err == nil {
				revokedID = dev.ID
			}
		}
	}
	if revokedID == "" {
		if devID, ok := s.ValidateRequest(r); ok {
			if err := s.store.RevokeDevice(devID); err == nil {
				revokedID = devID
			}
		}
	}
	if revokedID != "" {
		s.notifyDeviceRevoked(revokedID)
		_ = s.store.AppendAudit("owner", "logout", "device_id="+revokedID, ClientIP(r))
	}
	s.clearSessionCookies(w)
	writeJSON(w, http.StatusOK, map[string]any{"status": "logged_out"})
}

func (s *Service) handleMe(w http.ResponseWriter, r *http.Request) {
	owner, err := s.store.GetOwner()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if owner == nil {
		writeError(w, http.StatusServiceUnavailable, "hub not initialized")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"vault_salt":   base64.StdEncoding.EncodeToString(owner.VaultSalt),
		"owner_pubkey": owner.OwnerPubKey,
	})
}

func (s *Service) handleListDevices(w http.ResponseWriter, r *http.Request) {
	devs, err := s.store.ListDevices()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list devices")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": devs})
}

func (s *Service) handleRevokeDevice(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "missing device id")
		return
	}
	if err := s.store.RevokeDevice(id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "device not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to revoke device")
		return
	}
	s.notifyDeviceRevoked(id)
	_ = s.store.AppendAudit("owner", "device_revoked", "device_id="+id, ClientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{"revoked": id})
}

func (s *Service) handleRevokeAllDevices(w http.ResponseWriter, r *http.Request) {
	if err := s.store.RevokeAllDevices(); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to revoke devices")
		return
	}
	s.notifyDeviceRevoked("")
	s.clearSessionCookies(w)
	_ = s.store.AppendAudit("owner", "all_devices_revoked", "all sessions invalidated", ClientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{"status": "all_revoked"})
}

func (s *Service) ValidateRequest(r *http.Request) (string, bool) {
	owner, err := s.store.GetOwner()
	if err != nil || owner == nil || len(owner.JWTSecret) == 0 {
		return "", false
	}

	var tokenStr string
	if c, err := r.Cookie(AccessCookieName); err == nil && c.Value != "" {
		tokenStr = c.Value
	} else if authz := r.Header.Get("Authorization"); strings.HasPrefix(authz, "Bearer ") {
		tokenStr = strings.TrimSpace(strings.TrimPrefix(authz, "Bearer "))
	}
	if tokenStr == "" {
		return "", false
	}

	tok, err := jwt.Parse(
		tokenStr,
		func(t *jwt.Token) (any, error) {
			if t.Method.Alg() != jwt.SigningMethodHS256.Alg() {
				return nil, jwt.ErrSignatureInvalid
			}
			return owner.JWTSecret, nil
		},
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired(),
		jwt.WithSubject("owner"),
		jwt.WithTimeFunc(s.now),
	)
	if err != nil || !tok.Valid {
		return "", false
	}
	claims, ok := tok.Claims.(jwt.MapClaims)
	if !ok {
		return "", false
	}
	sub, err := claims.GetSubject()
	if err != nil || sub != "owner" {
		return "", false
	}
	devID, _ := claims["dev"].(string)
	if devID == "" {
		return "", false
	}
	active, err := s.store.IsDeviceActive(devID)
	if err != nil || !active {
		return "", false
	}
	return devID, true
}

func (s *Service) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		devID, ok := s.ValidateRequest(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		ctx := context.WithValue(r.Context(), deviceIDContextKey{}, devID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Service) issueAccessJWT(secret []byte, deviceID string, now time.Time) (string, error) {
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub": "owner",
		"dev": deviceID,
		"iat": now.Unix(),
		"exp": now.Add(AccessTTL).Unix(),
	})
	return tok.SignedString(secret)
}

func (s *Service) setSessionCookies(w http.ResponseWriter, accessJWT, refreshToken string) {
	http.SetCookie(w, &http.Cookie{
		Name:     AccessCookieName,
		Value:    accessJWT,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.secureCookies,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(AccessTTL.Seconds()),
	})
	http.SetCookie(w, &http.Cookie{
		Name:     RefreshCookieName,
		Value:    refreshToken,
		Path:     "/api/auth/",
		HttpOnly: true,
		Secure:   s.secureCookies,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(RefreshTTL.Seconds()),
	})
}

func (s *Service) clearSessionCookies(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     AccessCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.secureCookies,
		SameSite: http.SameSiteLaxMode,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     RefreshCookieName,
		Value:    "",
		Path:     "/api/auth/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.secureCookies,
		SameSite: http.SameSiteLaxMode,
	})
}

func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return strings.TrimSpace(r.RemoteAddr)
	}
	return host
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func truncateString(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	cut := 0
	for i := range s {
		if i > maxLen {
			break
		}
		cut = i
	}
	return s[:cut]
}
