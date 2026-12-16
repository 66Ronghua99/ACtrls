package auth

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/crypto"
	"github.com/66Ronghua99/Hydra/internal/hub/store"
	"github.com/golang-jwt/jwt/v5"
)

type testEnv struct {
	store         *store.Store
	svc           *Service
	mux           *http.ServeMux
	password      string
	totpSecret    string
	recoveryCodes []string
	vaultSalt     []byte
	ownerPubKey   string
	jwtSecret     []byte

	alertsMu sync.Mutex
	alerts   []string
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	password := "owner-pass-123"
	pwHash, err := crypto.HashPassword(password)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	totpSecret, err := crypto.GenerateTOTPSecret()
	if err != nil {
		t.Fatalf("GenerateTOTPSecret: %v", err)
	}
	recCodes, err := crypto.GenerateRecoveryCodes(2)
	if err != nil {
		t.Fatalf("GenerateRecoveryCodes: %v", err)
	}
	recHashes := make([]string, len(recCodes))
	for i, c := range recCodes {
		h, err := crypto.HashPassword(c)
		if err != nil {
			t.Fatalf("HashPassword(recovery): %v", err)
		}
		recHashes[i] = h
	}

	vaultSalt := []byte("0123456789abcdef")
	ownerPubKey := "ed25519-owner-pubkey"
	jwtSecret := []byte("0123456789abcdef0123456789abcdef")

	if err := st.InitOwner(store.OwnerAuth{
		PasswordHash:   pwHash,
		TOTPSecret:     totpSecret,
		VaultSalt:      vaultSalt,
		OwnerPubKey:    ownerPubKey,
		RecoveryHashes: recHashes,
		JWTSecret:      jwtSecret,
	}); err != nil {
		t.Fatalf("InitOwner: %v", err)
	}

	env := &testEnv{
		store:         st,
		password:      password,
		totpSecret:    totpSecret,
		recoveryCodes: recCodes,
		vaultSalt:     vaultSalt,
		ownerPubKey:   ownerPubKey,
		jwtSecret:     jwtSecret,
	}
	env.svc = NewService(st, false, func(title, body string) {
		env.alertsMu.Lock()
		defer env.alertsMu.Unlock()
		env.alerts = append(env.alerts, title+": "+body)
	})
	env.mux = http.NewServeMux()
	env.svc.RegisterRoutes(env.mux)
	return env
}

func (e *testEnv) loginTOTP(t *testing.T, ip, label string) (deviceID string, accessCookie, refreshCookie *http.Cookie) {
	t.Helper()
	code, err := crypto.ComputeTOTP(e.totpSecret, e.svc.now())
	if err != nil {
		t.Fatalf("ComputeTOTP: %v", err)
	}
	body, _ := json.Marshal(loginRequest{
		Password:    e.password,
		TOTPCode:    code,
		DeviceLabel: label,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(body))
	req.RemoteAddr = ip
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("loginTOTP expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode login response: %v", err)
	}
	for _, c := range rec.Result().Cookies() {
		switch c.Name {
		case AccessCookieName:
			accessCookie = c
		case RefreshCookieName:
			refreshCookie = c
		}
	}
	if accessCookie == nil || refreshCookie == nil {
		t.Fatalf("expected both access and refresh cookies, got %+v", rec.Result().Cookies())
	}
	return resp["device_id"], accessCookie, refreshCookie
}

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestLoginWithTOTPAndAccessAuth(t *testing.T) {
	env := newTestEnv(t)

	devID, accessC, refreshC := env.loginTOTP(t, "10.0.0.1:1234", "Pixel")
	if !strings.HasPrefix(devID, "dev_") {
		t.Fatalf("unexpected device_id %q", devID)
	}
	if !accessC.HttpOnly || accessC.Path != "/" || accessC.SameSite != http.SameSiteLaxMode {
		t.Fatalf("unexpected access cookie attributes: %+v", accessC)
	}
	if !refreshC.HttpOnly || refreshC.Path != "/api/auth/" || refreshC.SameSite != http.SameSiteLaxMode {
		t.Fatalf("unexpected refresh cookie attributes: %+v", refreshC)
	}

	// 1. Access /api/auth/me using access cookie
	meReq := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	meReq.AddCookie(accessC)
	meRec := httptest.NewRecorder()
	env.mux.ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK {
		t.Fatalf("expected 200 /api/auth/me with cookie, got %d: %s", meRec.Code, meRec.Body.String())
	}
	var meResp map[string]string
	if err := json.Unmarshal(meRec.Body.Bytes(), &meResp); err != nil {
		t.Fatalf("unmarshal /api/auth/me: %v", err)
	}
	if meResp["owner_pubkey"] != env.ownerPubKey {
		t.Fatalf("expected owner_pubkey %q, got %q", env.ownerPubKey, meResp["owner_pubkey"])
	}
	if meResp["vault_salt"] != base64.StdEncoding.EncodeToString(env.vaultSalt) {
		t.Fatalf("unexpected vault_salt %q", meResp["vault_salt"])
	}

	// 2. Access /api/auth/me using Authorization: Bearer token
	bearerReq := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	bearerReq.Header.Set("Authorization", "Bearer "+accessC.Value)
	bearerRec := httptest.NewRecorder()
	env.mux.ServeHTTP(bearerRec, bearerReq)
	if bearerRec.Code != http.StatusOK {
		t.Fatalf("expected 200 /api/auth/me with Bearer token, got %d: %s", bearerRec.Code, bearerRec.Body.String())
	}

	// 3. Unauthenticated request returns 401 JSON
	unauthReq := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	unauthRec := httptest.NewRecorder()
	env.mux.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", unauthRec.Code)
	}
	if ct := unauthRec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("expected application/json Content-Type, got %q", ct)
	}

	// 4. ValidateRequest rejects wrong signing method, wrong sub, missing dev, and expired JWT
	now := env.svc.now()
	badTokens := []struct {
		name string
		tok  *jwt.Token
	}{
		{
			name: "HS384",
			tok: jwt.NewWithClaims(jwt.SigningMethodHS384, jwt.MapClaims{
				"sub": "owner", "dev": devID, "iat": now.Unix(), "exp": now.Add(AccessTTL).Unix(),
			}),
		},
		{
			name: "wrong_sub",
			tok: jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
				"sub": "attacker", "dev": devID, "iat": now.Unix(), "exp": now.Add(AccessTTL).Unix(),
			}),
		},
		{
			name: "missing_dev",
			tok: jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
				"sub": "owner", "iat": now.Unix(), "exp": now.Add(AccessTTL).Unix(),
			}),
		},
		{
			name: "expired",
			tok: jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
				"sub": "owner", "dev": devID, "iat": now.Add(-time.Hour).Unix(), "exp": now.Add(-time.Minute).Unix(),
			}),
		},
		{
			name: "missing_exp",
			tok: jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
				"sub": "owner", "dev": devID, "iat": now.Unix(),
			}),
		},
	}
	for _, tc := range badTokens {
		signed, err := tc.tok.SignedString(env.jwtSecret)
		if err != nil {
			t.Fatalf("%s SignedString: %v", tc.name, err)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
		req.Header.Set("Authorization", "Bearer "+signed)
		if _, ok := env.svc.ValidateRequest(req); ok {
			t.Fatalf("ValidateRequest unexpectedly accepted %s token", tc.name)
		}
	}
}

func TestLoginWithRecoveryCodeSingleUse(t *testing.T) {
	env := newTestEnv(t)

	// 1. First use succeeds
	body, _ := json.Marshal(loginRequest{
		Password:     env.password,
		RecoveryCode: env.recoveryCodes[0],
		DeviceLabel:  "Emergency Laptop",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(body))
	req.RemoteAddr = "10.0.0.2:4444"
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with recovery code, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Second use of the same recovery code fails with generic 401 JSON
	req2 := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(body))
	req2.RemoteAddr = "10.0.0.2:4445"
	rec2 := httptest.NewRecorder()
	env.mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on reused recovery code, got %d: %s", rec2.Code, rec2.Body.String())
	}
	if ct := rec2.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("expected JSON content-type, got %q", ct)
	}
	var errResp map[string]string
	if err := json.Unmarshal(rec2.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("unmarshal error body: %v", err)
	}
	if errResp["error"] != "invalid credentials" {
		t.Fatalf("expected generic error 'invalid credentials', got %q", errResp["error"])
	}
}

func TestLoginErrorUniformityAndResetOnSuccess(t *testing.T) {
	env := newTestEnv(t)
	validCode, _ := crypto.ComputeTOTP(env.totpSecret, env.svc.now())

	cases := []loginRequest{
		{Password: "wrong-pass", TOTPCode: validCode},
		{Password: env.password, TOTPCode: "000000"},
		{Password: env.password},
		{Password: env.password, RecoveryCode: "AAAAA-BBBBB"},
	}
	for i, tc := range cases {
		body, _ := json.Marshal(tc)
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(body))
		req.RemoteAddr = "10.0.0.50:1000"
		rec := httptest.NewRecorder()
		env.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("case %d: expected 401, got %d", i, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Fatalf("case %d: expected application/json, got %q", i, ct)
		}
		var errResp map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
			t.Fatalf("case %d: unmarshal error: %v", i, err)
		}
		if errResp["error"] != "invalid credentials" {
			t.Fatalf("case %d: expected 'invalid credentials', got %q", i, errResp["error"])
		}
	}

	// 4 failures occurred above; a valid owner login should reset both IP and __global__
	env.loginTOTP(t, "10.0.0.51:2000", "Owner Phone")

	// Next single failure from a different IP should NOT immediately lock global
	badBody, _ := json.Marshal(loginRequest{Password: "wrong-pass", TOTPCode: "000000"})
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(badBody))
	req.RemoteAddr = "10.0.0.52:3000"
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
	req2 := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(badBody))
	req2.RemoteAddr = "10.0.0.52:3001"
	rec2 := httptest.NewRecorder()
	env.mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 (not 429) because global limiter was reset on valid login, got %d", rec2.Code)
	}
}

func TestRefreshTokenRotationAndRateLimit(t *testing.T) {
	env := newTestEnv(t)

	devID, _, rt1 := env.loginTOTP(t, "10.0.1.1:1111", "Laptop")

	// 1. Rotate rt1 -> rt2
	refReq := httptest.NewRequest(http.MethodPost, "/api/auth/refresh", nil)
	refReq.RemoteAddr = "10.0.1.1:1112"
	refReq.AddCookie(rt1)
	refRec := httptest.NewRecorder()
	env.mux.ServeHTTP(refRec, refReq)
	if refRec.Code != http.StatusOK {
		t.Fatalf("expected 200 refresh, got %d: %s", refRec.Code, refRec.Body.String())
	}
	rt2 := findCookie(refRec.Result().Cookies(), RefreshCookieName)
	at2 := findCookie(refRec.Result().Cookies(), AccessCookieName)
	if rt2 == nil || at2 == nil {
		t.Fatalf("expected refreshed cookies, got %+v", refRec.Result().Cookies())
	}
	if rt2.Value == rt1.Value {
		t.Fatalf("expected refresh token to rotate")
	}

	// 2. Old refresh token rt1 must be rejected
	oldReq := httptest.NewRequest(http.MethodPost, "/api/auth/refresh", nil)
	oldReq.RemoteAddr = "10.0.1.1:1113"
	oldReq.AddCookie(rt1)
	oldRec := httptest.NewRecorder()
	env.mux.ServeHTTP(oldRec, oldReq)
	if oldRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 reusing old refresh token, got %d", oldRec.Code)
	}

	// 3. New access cookie at2 works
	meReq := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	meReq.AddCookie(at2)
	meRec := httptest.NewRecorder()
	env.mux.ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK {
		t.Fatalf("expected 200 with rotated access cookie, got %d", meRec.Code)
	}

	// 4. Revoke device, then rt2 must be rejected cleanly
	if err := env.store.RevokeDevice(devID); err != nil {
		t.Fatalf("RevokeDevice: %v", err)
	}
	revReq := httptest.NewRequest(http.MethodPost, "/api/auth/refresh", nil)
	revReq.RemoteAddr = "10.0.1.1:1114"
	revReq.AddCookie(rt2)
	revRec := httptest.NewRecorder()
	env.mux.ServeHTTP(revRec, revReq)
	if revRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 refreshing revoked device, got %d", revRec.Code)
	}

	// 5. Brute forcing /api/auth/refresh triggers 429
	for i := 0; i < 15; i++ {
		badReq := httptest.NewRequest(http.MethodPost, "/api/auth/refresh", nil)
		badReq.RemoteAddr = "10.0.9.9:9999"
		badReq.AddCookie(&http.Cookie{Name: RefreshCookieName, Value: "actrl_rt_bogus"})
		badRec := httptest.NewRecorder()
		env.mux.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusUnauthorized {
			t.Fatalf("refresh brute attempt %d: expected 401, got %d", i, badRec.Code)
		}
	}
	lockedReq := httptest.NewRequest(http.MethodPost, "/api/auth/refresh", nil)
	lockedReq.RemoteAddr = "10.0.9.9:9999"
	lockedReq.AddCookie(&http.Cookie{Name: RefreshCookieName, Value: "actrl_rt_bogus"})
	lockedRec := httptest.NewRecorder()
	env.mux.ServeHTTP(lockedRec, lockedReq)
	if lockedRec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on refresh brute force, got %d", lockedRec.Code)
	}
}

func TestDevicesListRevokeRevokeAllAndLogout(t *testing.T) {
	env := newTestEnv(t)

	pixelID, pixelAT, _ := env.loginTOTP(t, "10.0.2.1:1001", "Pixel")
	_, macAT, _ := env.loginTOTP(t, "10.0.2.2:1002", "MacBook")

	// 1. List devices
	listReq := httptest.NewRequest(http.MethodGet, "/api/auth/devices", nil)
	listReq.AddCookie(macAT)
	listRec := httptest.NewRecorder()
	env.mux.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("expected 200 list devices, got %d: %s", listRec.Code, listRec.Body.String())
	}
	if strings.Contains(listRec.Body.String(), "refresh_token") {
		t.Fatalf("device list leaked refresh token hash: %s", listRec.Body.String())
	}
	var listResp struct {
		Devices []store.ClientDevice `json:"devices"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal devices: %v", err)
	}
	if len(listResp.Devices) != 2 {
		t.Fatalf("expected 2 devices, got %d", len(listResp.Devices))
	}

	// 2. Revoking non-existent device returns 404 JSON
	notFoundReq := httptest.NewRequest(http.MethodDelete, "/api/auth/devices/dev_missing", nil)
	notFoundReq.AddCookie(macAT)
	notFoundRec := httptest.NewRecorder()
	env.mux.ServeHTTP(notFoundRec, notFoundReq)
	if notFoundRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 revoking unknown device, got %d: %s", notFoundRec.Code, notFoundRec.Body.String())
	}
	if ct := notFoundRec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("expected JSON content-type on 404, got %q", ct)
	}

	// 3. Revoke Pixel -> Pixel's access JWT immediately becomes invalid, MacBook still works
	revokeReq := httptest.NewRequest(http.MethodDelete, "/api/auth/devices/"+pixelID, nil)
	revokeReq.AddCookie(macAT)
	revokeRec := httptest.NewRecorder()
	env.mux.ServeHTTP(revokeRec, revokeReq)
	if revokeRec.Code != http.StatusOK {
		t.Fatalf("expected 200 revoking Pixel, got %d: %s", revokeRec.Code, revokeRec.Body.String())
	}

	pixelMeReq := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	pixelMeReq.AddCookie(pixelAT)
	pixelMeRec := httptest.NewRecorder()
	env.mux.ServeHTTP(pixelMeRec, pixelMeReq)
	if pixelMeRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for revoked Pixel JWT immediately, got %d", pixelMeRec.Code)
	}

	macMeReq := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	macMeReq.AddCookie(macAT)
	macMeRec := httptest.NewRecorder()
	env.mux.ServeHTTP(macMeRec, macMeReq)
	if macMeRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for active MacBook JWT, got %d", macMeRec.Code)
	}

	// 4. Logout using ONLY access JWT revokes that device and clears cookies with SameSite=Lax
	_, ipadAT, _ := env.loginTOTP(t, "10.0.2.3:1003", "iPad")
	logoutAccessReq := httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	logoutAccessReq.Header.Set("Authorization", "Bearer "+ipadAT.Value)
	logoutAccessRec := httptest.NewRecorder()
	env.mux.ServeHTTP(logoutAccessRec, logoutAccessReq)
	if logoutAccessRec.Code != http.StatusOK {
		t.Fatalf("expected 200 logout with access JWT, got %d", logoutAccessRec.Code)
	}
	for _, name := range []string{AccessCookieName, RefreshCookieName} {
		c := findCookie(logoutAccessRec.Result().Cookies(), name)
		if c == nil || c.MaxAge != -1 || c.SameSite != http.SameSiteLaxMode || !c.HttpOnly {
			t.Fatalf("expected cleared cookie %s with MaxAge=-1, HttpOnly, SameSite=Lax, got %+v", name, c)
		}
	}
	ipadCheck := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	ipadCheck.Header.Set("Authorization", "Bearer "+ipadAT.Value)
	ipadCheckRec := httptest.NewRecorder()
	env.mux.ServeHTTP(ipadCheckRec, ipadCheck)
	if ipadCheckRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after access-token logout, got %d", ipadCheckRec.Code)
	}

	// 5. Logout using refresh cookie revokes that device
	_, linuxAT, linuxRT := env.loginTOTP(t, "10.0.2.4:1004", "Linux")
	logoutRefreshReq := httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	logoutRefreshReq.AddCookie(linuxRT)
	logoutRefreshRec := httptest.NewRecorder()
	env.mux.ServeHTTP(logoutRefreshRec, logoutRefreshReq)
	if logoutRefreshRec.Code != http.StatusOK {
		t.Fatalf("expected 200 logout with refresh cookie, got %d", logoutRefreshRec.Code)
	}
	linuxCheck := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	linuxCheck.AddCookie(linuxAT)
	linuxCheckRec := httptest.NewRecorder()
	env.mux.ServeHTTP(linuxCheckRec, linuxCheck)
	if linuxCheckRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after refresh-cookie logout, got %d", linuxCheckRec.Code)
	}

	// 6. Revoke all devices invalidates remaining active sessions and clears cookies
	_, extraAT, _ := env.loginTOTP(t, "10.0.2.5:1005", "Workstation")
	revokeAllReq := httptest.NewRequest(http.MethodPost, "/api/auth/devices/revoke-all", nil)
	revokeAllReq.AddCookie(macAT)
	revokeAllRec := httptest.NewRecorder()
	env.mux.ServeHTTP(revokeAllRec, revokeAllReq)
	if revokeAllRec.Code != http.StatusOK {
		t.Fatalf("expected 200 revoke-all, got %d: %s", revokeAllRec.Code, revokeAllRec.Body.String())
	}
	for _, name := range []string{AccessCookieName, RefreshCookieName} {
		c := findCookie(revokeAllRec.Result().Cookies(), name)
		if c == nil || c.MaxAge != -1 || c.SameSite != http.SameSiteLaxMode {
			t.Fatalf("expected revoke-all to clear cookie %s with SameSite=Lax, got %+v", name, c)
		}
	}
	for _, tok := range []*http.Cookie{macAT, extraAT} {
		req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
		req.AddCookie(tok)
		rec := httptest.NewRecorder()
		env.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 after revoke-all, got %d", rec.Code)
		}
	}
}

func TestLoginLockoutAlertAndPublicLimiter(t *testing.T) {
	env := newTestEnv(t)

	badBody, _ := json.Marshal(loginRequest{Password: "wrong-pass", TOTPCode: "000000"})
	for i := 0; i < 5; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(badBody))
		req.RemoteAddr = "10.0.0.9:5555"
		// X-Forwarded-For must be ignored by ClientIP
		req.Header.Set("X-Forwarded-For", fmt.Sprintf("203.0.113.%d", i+1))
		rec := httptest.NewRecorder()
		env.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d expected 401, got %d", i, rec.Code)
		}
	}

	lockedReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(badBody))
	lockedReq.RemoteAddr = "10.0.0.9:5556"
	lockedReq.Header.Set("X-Forwarded-For", "198.51.100.77")
	lockedRec := httptest.NewRecorder()
	env.mux.ServeHTTP(lockedRec, lockedReq)
	if lockedRec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after 5 failures, got %d", lockedRec.Code)
	}
	if ct := lockedRec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("expected application/json on 429, got %q", ct)
	}

	env.alertsMu.Lock()
	alertsCopy := append([]string(nil), env.alerts...)
	env.alertsMu.Unlock()
	foundLockoutAlert := false
	for _, a := range alertsCopy {
		if strings.Contains(a, "Hydra Security Alert") && strings.Contains(a, "10.0.0.9") {
			foundLockoutAlert = true
			break
		}
	}
	if !foundLockoutAlert {
		t.Fatalf("expected security lockout alert for 10.0.0.9, got %v", alertsCopy)
	}

	// Verify ClientIP ignores X-Forwarded-For for IPv4 & IPv6
	r4 := httptest.NewRequest(http.MethodGet, "/", nil)
	r4.RemoteAddr = "192.0.2.10:8080"
	r4.Header.Set("X-Forwarded-For", "1.2.3.4")
	if got := ClientIP(r4); got != "192.0.2.10" {
		t.Fatalf("expected 192.0.2.10, got %q", got)
	}
	r6 := httptest.NewRequest(http.MethodGet, "/", nil)
	r6.RemoteAddr = "[2001:db8::1]:443"
	r6.Header.Set("X-Forwarded-For", "1.2.3.4")
	if got := ClientIP(r6); got != "2001:db8::1" {
		t.Fatalf("expected 2001:db8::1, got %q", got)
	}

	// Verify LimitPublicIP / RecordPublicFailure
	for i := 0; i < 15; i++ {
		if !env.svc.LimitPublicIP("198.51.100.2") {
			t.Fatalf("expected public IP allowed before 15 failures (at %d)", i)
		}
		env.svc.RecordPublicFailure("198.51.100.2")
	}
	if env.svc.LimitPublicIP("198.51.100.2") {
		t.Fatalf("expected public IP locked after 15 failures")
	}
}

func TestRateLimiterPruningAndBoundedMemory(t *testing.T) {
	base := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	rl := NewRateLimiter(3, 10*time.Minute, 15*time.Minute)
	rl.maxEntries = 10

	// 1. Sliding window expiry: 2 failures at t=0, 1 failure at t=11m does not lock
	if rl.RecordFailure("ip-window", base) {
		t.Fatalf("unexpected lockout on 1st failure")
	}
	if rl.RecordFailure("ip-window", base.Add(time.Minute)) {
		t.Fatalf("unexpected lockout on 2nd failure")
	}
	if rl.RecordFailure("ip-window", base.Add(11*time.Minute)) {
		t.Fatalf("old failures should have expired from sliding window")
	}
	if !rl.Allow("ip-window", base.Add(11*time.Minute)) {
		t.Fatalf("expected ip-window to remain allowed")
	}

	// 2. Lockout expiry and cleanup on Allow
	if rl.RecordFailure("ip-lock", base) || rl.RecordFailure("ip-lock", base.Add(time.Second)) {
		t.Fatalf("unexpected early lockout")
	}
	if !rl.RecordFailure("ip-lock", base.Add(2*time.Second)) {
		t.Fatalf("expected lockout on 3rd failure")
	}
	if rl.Allow("ip-lock", base.Add(15*time.Minute)) {
		t.Fatalf("expected ip-lock still locked at 15m")
	}
	// Already locked -> additional RecordFailure does not re-trigger alert
	if rl.RecordFailure("ip-lock", base.Add(5*time.Minute)) {
		t.Fatalf("already-locked entry should not report a new lockout")
	}
	// After lockout expires, Allow returns true and removes the stale entry
	if !rl.Allow("ip-lock", base.Add(15*time.Minute+3*time.Second)) {
		t.Fatalf("expected ip-lock allowed after lockout expiry")
	}

	// 3. Periodic prune evicts stale entries
	rl2 := NewRateLimiter(3, 5*time.Minute, 10*time.Minute)
	rl2.RecordFailure("stale-1", base)
	rl2.RecordFailure("stale-2", base)
	if rl2.entryCount() != 2 {
		t.Fatalf("expected 2 entries, got %d", rl2.entryCount())
	}
	// Advance beyond pruneInterval and window; recording a new IP prunes the stale ones
	rl2.RecordFailure("fresh-1", base.Add(6*time.Minute))
	if rl2.entryCount() != 1 {
		t.Fatalf("expected stale entries pruned leaving only fresh-1, got %d", rl2.entryCount())
	}

	// 4. Random-IP spraying is bounded by maxEntries and preserves __global__ and locked entries
	rl3 := NewRateLimiter(2, 10*time.Minute, 15*time.Minute)
	rl3.maxEntries = 8
	rl3.RecordFailure(globalRateLimitKey, base)
	rl3.RecordFailure("locked-attacker", base)
	if !rl3.RecordFailure("locked-attacker", base.Add(time.Second)) {
		t.Fatalf("expected locked-attacker to lock")
	}
	for i := 0; i < 50; i++ {
		rl3.RecordFailure(fmt.Sprintf("spray-%d", i), base.Add(time.Duration(i+2)*time.Second))
	}
	if cnt := rl3.entryCount(); cnt > rl3.maxEntries {
		t.Fatalf("expected entries bounded <= %d, got %d", rl3.maxEntries, cnt)
	}
	if rl3.Allow("locked-attacker", base.Add(2*time.Minute)) {
		t.Fatalf("locked-attacker should not be evicted by unlocked random-IP spray")
	}
	// __global__ should still have its recorded failure, so one more triggers lockout
	if !rl3.RecordFailure(globalRateLimitKey, base.Add(2*time.Minute)) {
		t.Fatalf("__global__ entry should not be evicted by random-IP spray")
	}
}

func TestRefreshExpiredServerSide(t *testing.T) {
	env := newTestEnv(t)

	var clockMu sync.Mutex
	curTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	env.svc.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}

	var revokedMu sync.Mutex
	var revokedIDs []string
	env.svc.SetOnDeviceRevoked(func(deviceID string) {
		revokedMu.Lock()
		revokedIDs = append(revokedIDs, deviceID)
		revokedMu.Unlock()
	})

	devID, _, rt1 := env.loginTOTP(t, "10.0.5.1:1001", "ExpiredDevice")

	// Still valid just before RefreshTTL elapses (29d 23h 59m 59s)
	clockMu.Lock()
	curTime = curTime.Add(RefreshTTL - time.Second)
	clockMu.Unlock()

	okReq := httptest.NewRequest(http.MethodPost, "/api/auth/refresh", nil)
	okReq.RemoteAddr = "10.0.5.1:1002"
	okReq.AddCookie(rt1)
	okRec := httptest.NewRecorder()
	env.mux.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 refresh within RefreshTTL, got %d: %s", okRec.Code, okRec.Body.String())
	}

	// Create a second device whose LastUsedAt is frozen at curTime, then advance > RefreshTTL
	devExpiredID, _, rtExpired := env.loginTOTP(t, "10.0.5.2:1003", "StaleDevice")
	clockMu.Lock()
	curTime = curTime.Add(RefreshTTL + time.Second)
	clockMu.Unlock()

	expReq := httptest.NewRequest(http.MethodPost, "/api/auth/refresh", nil)
	expReq.RemoteAddr = "10.0.5.2:1004"
	expReq.AddCookie(rtExpired)
	expRec := httptest.NewRecorder()
	env.mux.ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for expired refresh token (>30d), got %d: %s", expRec.Code, expRec.Body.String())
	}
	for _, name := range []string{AccessCookieName, RefreshCookieName} {
		c := findCookie(expRec.Result().Cookies(), name)
		if c == nil || c.MaxAge != -1 {
			t.Fatalf("expected expired refresh to clear cookie %s, got %+v", name, c)
		}
	}

	active, err := env.store.IsDeviceActive(devExpiredID)
	if err != nil {
		t.Fatalf("IsDeviceActive: %v", err)
	}
	if active {
		t.Fatalf("expected expired device %s to be revoked in store", devExpiredID)
	}

	revokedMu.Lock()
	gotRevoked := append([]string(nil), revokedIDs...)
	revokedMu.Unlock()
	if len(gotRevoked) != 1 || gotRevoked[0] != devExpiredID {
		t.Fatalf("expected onDeviceRevoked(%q), got %v", devExpiredID, gotRevoked)
	}
	_ = devID
}

func TestConcurrentLoginFloodReturns429(t *testing.T) {
	env := newTestEnv(t)

	const total = 20
	badBody, _ := json.Marshal(loginRequest{Password: "wrong-pass", TOTPCode: "000000"})

	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	var count401, count429, countSem429 int
	var unexpected []int

	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			req := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(badBody))
			req.RemoteAddr = fmt.Sprintf("10.0.7.%d:%d", 10+idx, 4000+idx)
			rec := httptest.NewRecorder()
			env.mux.ServeHTTP(rec, req)

			mu.Lock()
			defer mu.Unlock()
			switch rec.Code {
			case http.StatusUnauthorized:
				count401++
			case http.StatusTooManyRequests:
				count429++
				if strings.Contains(rec.Body.String(), "too many concurrent login attempts") {
					countSem429++
				}
			default:
				unexpected = append(unexpected, rec.Code)
			}
		}(i)
	}

	close(start)
	wg.Wait()

	if len(unexpected) > 0 {
		t.Fatalf("unexpected HTTP statuses during concurrent login flood: %v", unexpected)
	}
	if count429 == 0 || countSem429 == 0 {
		t.Fatalf("expected concurrent login flood to trigger 429 semaphore rejections, got 401=%d 429=%d sem429=%d", count401, count429, countSem429)
	}
	// With maxConcurrentLogins=2 and global lockout at 5 failures, at most 6 requests can ever produce 401.
	if count401 > 6 {
		t.Fatalf("concurrent login flood bypassed limits: got %d 401s (429=%d)", count401, count429)
	}
	if got := len(env.svc.loginSem); got != 0 {
		t.Fatalf("loginSem leaked %d slot(s) after flood", got)
	}
}

func TestOnDeviceRevokedHookOnLogoutRevokeAndRevokeAll(t *testing.T) {
	env := newTestEnv(t)

	var mu sync.Mutex
	var events []string
	env.svc.SetOnDeviceRevoked(func(deviceID string) {
		mu.Lock()
		events = append(events, deviceID)
		mu.Unlock()
	})

	dev1, at1, _ := env.loginTOTP(t, "10.0.6.1:1001", "Dev1")
	dev2, _, rt2 := env.loginTOTP(t, "10.0.6.2:1002", "Dev2")
	_, at3, _ := env.loginTOTP(t, "10.0.6.3:1003", "Dev3")

	// 1. Revoke single device
	req := httptest.NewRequest(http.MethodDelete, "/api/auth/devices/"+dev1, nil)
	req.AddCookie(at3)
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke device: got %d", rec.Code)
	}

	// 2. Logout device via refresh cookie
	logoutReq := httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	logoutReq.AddCookie(rt2)
	logoutRec := httptest.NewRecorder()
	env.mux.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("logout: got %d", logoutRec.Code)
	}

	// 3. Revoke all devices
	allReq := httptest.NewRequest(http.MethodPost, "/api/auth/devices/revoke-all", nil)
	allReq.AddCookie(at3)
	allRec := httptest.NewRecorder()
	env.mux.ServeHTTP(allRec, allReq)
	if allRec.Code != http.StatusOK {
		t.Fatalf("revoke-all: got %d", allRec.Code)
	}

	_ = at1
	mu.Lock()
	got := append([]string(nil), events...)
	mu.Unlock()
	want := []string{dev1, dev2, ""}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("onDeviceRevoked events: got %v, want %v", got, want)
	}
}
