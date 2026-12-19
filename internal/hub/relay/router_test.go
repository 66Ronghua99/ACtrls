package relay

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/66Ronghua99/Hydra/internal/crypto"
	"github.com/66Ronghua99/Hydra/internal/hub/auth"
	"github.com/66Ronghua99/Hydra/internal/hub/notify"
	"github.com/66Ronghua99/Hydra/internal/hub/store"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

type testHubEnv struct {
	dbPath     string
	st         *store.Store
	authSvc    *auth.Service
	rt         *Router
	srv        *httptest.Server
	totpSecret string
	ownerPub   ed25519.PublicKey
	ownerPriv  ed25519.PrivateKey
	pushSrv    *httptest.Server
	pushHits   atomic.Int32
	pushMu     sync.Mutex
	pushBodies []map[string]string
}

func newTestHubEnv(t *testing.T) *testHubEnv {
	t.Helper()

	dbPath := filepath.Join(t.TempDir(), "hub.db")
	st, err := store.Open(dbPath)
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
	ownerPub, ownerPriv, err := crypto.DeriveOwnerKeyFromPassphrase("vault-pass-123", []byte("0123456789abcdef"))
	if err != nil {
		t.Fatalf("DeriveOwnerKeyFromPassphrase: %v", err)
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

	env := &testHubEnv{
		dbPath:     dbPath,
		st:         st,
		totpSecret: totpSecret,
		ownerPub:   ownerPub,
		ownerPriv:  ownerPriv,
	}

	env.pushSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		env.pushMu.Lock()
		env.pushBodies = append(env.pushBodies, body)
		env.pushMu.Unlock()
		env.pushHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(env.pushSrv.Close)

	cfg, _ := json.Marshal(map[string]string{"url": env.pushSrv.URL})
	if err := st.SaveNotifier(store.NotifierRecord{
		ID:         "w1",
		Kind:       "webhook",
		Name:       "TestWebhook",
		ConfigJSON: string(cfg),
		Enabled:    true,
	}); err != nil {
		t.Fatalf("SaveNotifier: %v", err)
	}

	disp := notify.NewDispatcher(st, env.pushSrv.Client())
	env.authSvc = auth.NewService(st, false, nil)
	mux := http.NewServeMux()
	env.authSvc.RegisterRoutes(mux)

	env.srv = httptest.NewServer(mux)
	t.Cleanup(env.srv.Close)

	env.rt = NewRouter(st, env.authSvc, disp, env.srv.URL)
	env.rt.RegisterRoutes(mux)

	return env
}

func (e *testHubEnv) loginOwner(t *testing.T) []*http.Cookie {
	t.Helper()
	_, cookies := e.loginOwnerDevice(t, "TestWeb")
	return cookies
}

func (e *testHubEnv) loginOwnerDevice(t *testing.T, label string) (string, []*http.Cookie) {
	t.Helper()
	code, err := crypto.ComputeTOTP(e.totpSecret, time.Now())
	if err != nil {
		t.Fatalf("ComputeTOTP: %v", err)
	}
	loginBody, _ := json.Marshal(map[string]string{
		"password":     "owner-pass-123",
		"totp_code":    code,
		"device_label": label,
	})
	resp, err := http.Post(e.srv.URL+"/api/auth/login", "application/json", bytes.NewReader(loginBody))
	if err != nil {
		t.Fatalf("login request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login status: got %d, want 200", resp.StatusCode)
	}
	var body struct {
		DeviceID string `json:"device_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode login body: %v", err)
	}
	return body.DeviceID, resp.Cookies()
}

func (e *testHubEnv) enrollMachine(t *testing.T, cookies []*http.Cookie, name string) (string, ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pairReq, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/api/machines/pairing-token", nil)
	for _, c := range cookies {
		pairReq.AddCookie(c)
	}
	pairResp, err := http.DefaultClient.Do(pairReq)
	if err != nil {
		t.Fatalf("pairing token request: %v", err)
	}
	defer pairResp.Body.Close()
	if pairResp.StatusCode != http.StatusOK {
		t.Fatalf("pairing token status: got %d, want 200", pairResp.StatusCode)
	}
	if cc := pairResp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("pairing token Cache-Control: got %q, want no-store", cc)
	}
	var pairData struct {
		Token            string `json:"token"`
		OwnerFingerprint string `json:"owner_fingerprint"`
		EnrollCommand    string `json:"enroll_command"`
	}
	if err := json.NewDecoder(pairResp.Body).Decode(&pairData); err != nil {
		t.Fatalf("decode pairing token: %v", err)
	}
	if pairData.Token == "" || !strings.Contains(pairData.EnrollCommand, "--owner-pubkey "+pairData.OwnerFingerprint) {
		t.Fatalf("unexpected pairing response: %+v", pairData)
	}

	mPub, mPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	enrollBody, _ := json.Marshal(enrollRequest{
		Token:         pairData.Token,
		Name:          name,
		OS:            "linux",
		MachinePubKey: crypto.EncodePublicKey(mPub),
	})
	enrollResp, err := http.Post(e.srv.URL+"/api/machines/enroll", "application/json", bytes.NewReader(enrollBody))
	if err != nil {
		t.Fatalf("enroll request: %v", err)
	}
	defer enrollResp.Body.Close()
	if enrollResp.StatusCode != http.StatusOK {
		t.Fatalf("enroll status: got %d, want 200", enrollResp.StatusCode)
	}
	var enrollData struct {
		MachineID   string `json:"machine_id"`
		OwnerPubKey string `json:"owner_pubkey"`
	}
	if err := json.NewDecoder(enrollResp.Body).Decode(&enrollData); err != nil {
		t.Fatalf("decode enroll response: %v", err)
	}
	if enrollData.MachineID == "" || enrollData.OwnerPubKey != crypto.EncodePublicKey(e.ownerPub) {
		t.Fatalf("unexpected enroll response: %+v", enrollData)
	}

	// Reusing the one-time pairing token must fail.
	reuseResp, err := http.Post(e.srv.URL+"/api/machines/enroll", "application/json", bytes.NewReader(enrollBody))
	if err != nil {
		t.Fatalf("reuse enroll request: %v", err)
	}
	_ = reuseResp.Body.Close()
	if reuseResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("reused pairing token status: got %d, want 401", reuseResp.StatusCode)
	}

	return enrollData.MachineID, mPub, mPriv
}

func dialAndAuthAgent(t *testing.T, ctx context.Context, srvURL, machineID string, priv ed25519.PrivateKey) (*websocket.Conn, error) {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(srvURL, "http") + "/ws/agent"
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		return nil, err
	}

	_, rawChal, err := conn.Read(ctx)
	if err != nil {
		_ = conn.CloseNow()
		return nil, err
	}
	var chalFrame protocol.WireFrame
	if err := json.Unmarshal(rawChal, &chalFrame); err != nil {
		_ = conn.CloseNow()
		return nil, err
	}
	var chal protocol.AuthChallenge
	if err := json.Unmarshal(chalFrame.Payload, &chal); err != nil {
		_ = conn.CloseNow()
		return nil, err
	}

	sig := crypto.SignBytes(priv, crypto.ChallengeMessage(machineID, chal.Nonce, chal.Timestamp))
	arPayload, _ := json.Marshal(protocol.AuthResponse{
		MachineID: machineID,
		Nonce:     chal.Nonce,
		Timestamp: chal.Timestamp,
		Signature: sig,
	})
	arBytes, _ := json.Marshal(protocol.WireFrame{Type: protocol.FrameTypeAuthResponse, Payload: arPayload})
	if err := conn.Write(ctx, websocket.MessageText, arBytes); err != nil {
		_ = conn.CloseNow()
		return nil, err
	}

	_, rawOK, err := conn.Read(ctx)
	if err != nil {
		_ = conn.CloseNow()
		return nil, err
	}
	var okFrame protocol.WireFrame
	if err := json.Unmarshal(rawOK, &okFrame); err != nil {
		_ = conn.CloseNow()
		return nil, err
	}
	if okFrame.Type != protocol.FrameTypeAuthOK || okFrame.MachineID != machineID {
		_ = conn.CloseNow()
		return nil, context.Canceled
	}
	return conn, nil
}

func TestHubEnrollHandshakeRelayAndOfflineNotify(t *testing.T) {
	env := newTestHubEnv(t)

	// 1. Owner login
	cookies := env.loginOwner(t)

	// 2 & 3. Mint pairing token and enroll machine
	machineID, _, mPriv := env.enrollMachine(t, cookies, "linux-box")

	// 4. Machine connects over /ws/agent and completes Ed25519 challenge-response
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	agentConn, err := dialAndAuthAgent(t, ctx, env.srv.URL, machineID, mPriv)
	if err != nil {
		t.Fatalf("dialAndAuthAgent: %v", err)
	}
	defer agentConn.CloseNow()

	// Mock agent RPC responder loop
	var receivedWritePayload atomic.Value
	agentDisconnected := make(chan struct{})
	go func() {
		defer close(agentDisconnected)
		for {
			_, raw, err := agentConn.Read(ctx)
			if err != nil {
				return
			}
			var req protocol.WireFrame
			if err := json.Unmarshal(raw, &req); err != nil || req.Type != protocol.FrameTypeRPCRequest {
				continue
			}
			var respPayload json.RawMessage
			switch req.Action {
			case protocol.ActionListSessions:
				respPayload = json.RawMessage(`[{"session_id":"s1","title":"Refactor router","status":"idle"}]`)
			case protocol.ActionReadMessages:
				respPayload = json.RawMessage(`[{"seq":1,"role":"assistant","markdown":"hello"}]`)
			case protocol.ActionSendPrompt:
				receivedWritePayload.Store(string(req.Payload))
				var signedEnv protocol.SignedWriteEnvelope
				if err := json.Unmarshal(req.Payload, &signedEnv); err != nil {
					respPayload = json.RawMessage(`{"ok":false}`)
				} else {
					canon, err := protocol.CanonicalWriteBytes(signedEnv)
					if err == nil && crypto.VerifyBytes(env.ownerPub, canon, signedEnv.OwnerSig) {
						respPayload = json.RawMessage(`{"accepted":true}`)
					} else {
						respPayload = json.RawMessage(`{"accepted":false}`)
					}
				}
			default:
				respPayload = json.RawMessage(`{}`)
			}
			respBytes, _ := json.Marshal(protocol.WireFrame{
				Type:      protocol.FrameTypeRPCResponse,
				ID:        req.ID,
				Action:    req.Action,
				MachineID: machineID,
				Payload:   respPayload,
			})
			if err := agentConn.Write(ctx, websocket.MessageText, respBytes); err != nil {
				return
			}
		}
	}()

	// 5. List machines -> online == true
	listReq, _ := http.NewRequest(http.MethodGet, env.srv.URL+"/api/machines", nil)
	for _, c := range cookies {
		listReq.AddCookie(c)
	}
	listResp, err := http.DefaultClient.Do(listReq)
	if err != nil {
		t.Fatalf("list machines: %v", err)
	}
	if listResp.StatusCode != http.StatusOK || listResp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("list machines headers/status invalid: %d %q", listResp.StatusCode, listResp.Header.Get("Cache-Control"))
	}
	var listData struct {
		Machines []protocol.MachineInfo `json:"machines"`
	}
	if err := json.NewDecoder(listResp.Body).Decode(&listData); err != nil {
		t.Fatalf("decode machines: %v", err)
	}
	_ = listResp.Body.Close()
	if len(listData.Machines) != 1 || listData.Machines[0].ID != machineID || !listData.Machines[0].Online {
		t.Fatalf("expected enrolled machine online=true, got %+v", listData.Machines)
	}

	// 6. Streaming fan-out (GET /api/machines/sessions/stream)
	streamReq, _ := http.NewRequest(http.MethodGet, env.srv.URL+"/api/machines/sessions/stream", nil)
	for _, c := range cookies {
		streamReq.AddCookie(c)
	}
	streamResp, err := http.DefaultClient.Do(streamReq)
	if err != nil {
		t.Fatalf("stream sessions: %v", err)
	}
	if streamResp.StatusCode != http.StatusOK || !strings.HasPrefix(streamResp.Header.Get("Content-Type"), "application/x-ndjson") {
		t.Fatalf("unexpected stream response: status=%d ct=%q", streamResp.StatusCode, streamResp.Header.Get("Content-Type"))
	}
	scanner := bufio.NewScanner(streamResp.Body)
	var lines []map[string]json.RawMessage
	for scanner.Scan() {
		var line map[string]json.RawMessage
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			t.Fatalf("invalid NDJSON line %q: %v", scanner.Text(), err)
		}
		lines = append(lines, line)
	}
	_ = streamResp.Body.Close()
	if len(lines) != 1 || string(lines[0]["machine_id"]) != `"`+machineID+`"` || !strings.Contains(string(lines[0]["data"]), "Refactor router") {
		t.Fatalf("unexpected stream NDJSON lines: %+v", lines)
	}

	// 7. Read RPC proxy
	doRPC := func(body []byte) (*http.Response, protocol.WireFrame) {
		req, _ := http.NewRequest(http.MethodPost, env.srv.URL+"/api/machines/"+machineID+"/rpc", bytes.NewReader(body))
		for _, c := range cookies {
			req.AddCookie(c)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("rpc request: %v", err)
		}
		defer resp.Body.Close()
		var wf protocol.WireFrame
		_ = json.NewDecoder(resp.Body).Decode(&wf)
		return resp, wf
	}

	readBody, _ := json.Marshal(rpcHTTPRequest{
		Action:  protocol.ActionReadMessages,
		Payload: json.RawMessage(`{"session_id":"s1"}`),
	})
	readResp, readFrame := doRPC(readBody)
	if readResp.StatusCode != http.StatusOK || readFrame.Error != nil || !strings.Contains(string(readFrame.Payload), "hello") {
		t.Fatalf("read RPC failed: status=%d frame=%+v", readResp.StatusCode, readFrame)
	}

	// 8. Unknown action is rejected (400)
	unknownBody, _ := json.Marshal(rpcHTTPRequest{Action: "exec_shell", Payload: json.RawMessage(`{}`)})
	unknownResp, unknownFrame := doRPC(unknownBody)
	if unknownResp.StatusCode != http.StatusBadRequest || unknownFrame.Error == nil || unknownFrame.Error.Code != protocol.ErrBadRequest {
		t.Fatalf("expected 400 ERR_BAD_REQUEST for unknown action, got status=%d frame=%+v", unknownResp.StatusCode, unknownFrame)
	}

	// 9. Unsigned / malformed control write RPC is rejected immediately (400)
	badWriteBody, _ := json.Marshal(rpcHTTPRequest{
		Action:  protocol.ActionSendPrompt,
		Payload: json.RawMessage(`{"text":"unsigned"}`),
	})
	badResp, badFrame := doRPC(badWriteBody)
	if badResp.StatusCode != http.StatusBadRequest || badFrame.Error == nil || badFrame.Error.Code != protocol.ErrInvalidSignature {
		t.Fatalf("expected 400 ERR_INVALID_SIGNATURE for unsigned write RPC, got status=%d frame=%+v", badResp.StatusCode, badFrame)
	}

	// Missing nonce / issued_at must also be rejected
	incompleteEnvBody, _ := json.Marshal(rpcHTTPRequest{
		Action:  protocol.ActionSendPrompt,
		Payload: json.RawMessage(`{"req_id":"r1","machine_id":"` + machineID + `","action":"send_prompt","owner_sig":"sig","payload":{}}`),
	})
	incResp, _ := doRPC(incompleteEnvBody)
	if incResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for incomplete signed write envelope, got %d", incResp.StatusCode)
	}

	// 10. Signed control write RPC is relayed verbatim without re-marshaling
	signedEnv := protocol.SignedWriteEnvelope{
		ReqID:     "req-1",
		MachineID: machineID,
		Action:    protocol.ActionSendPrompt,
		IssuedAt:  time.Now().Unix(),
		Nonce:     "nonce-123",
		Payload:   json.RawMessage(`{"z_key":1,"a_key":"hello <world>"}`),
	}
	canon, err := protocol.CanonicalWriteBytes(signedEnv)
	if err != nil {
		t.Fatalf("CanonicalWriteBytes: %v", err)
	}
	signedEnv.OwnerSig = crypto.SignBytes(env.ownerPriv, canon)

	// Build raw payload with deliberate custom field order to prove Hub does NOT re-marshal via SignedWriteEnvelope.
	rawVerbatimPayload := `{"owner_sig":"` + signedEnv.OwnerSig + `","nonce":"` + signedEnv.Nonce + `","issued_at":` +
		jsonNumber(signedEnv.IssuedAt) + `,"action":"send_prompt","machine_id":"` + machineID +
		`","req_id":"req-1","payload":{"z_key":1,"a_key":"hello <world>"}}`
	signedHTTPBody := []byte(`{"action":"send_prompt","payload":` + rawVerbatimPayload + `}`)

	signedResp, signedFrame := doRPC(signedHTTPBody)
	if signedResp.StatusCode != http.StatusOK || signedFrame.Error != nil || string(signedFrame.Payload) != `{"accepted":true}` {
		t.Fatalf("signed write RPC failed: status=%d frame=%+v", signedResp.StatusCode, signedFrame)
	}
	gotVerbatim, _ := receivedWritePayload.Load().(string)
	if gotVerbatim != rawVerbatimPayload {
		t.Fatalf("signed write payload was mutated during relay:\ngot:  %s\nwant: %s", gotVerbatim, rawVerbatimPayload)
	}

	// 11. Emit session.turn_completed with 0 clients -> triggers offline webhook push (with spoofed machine_id overridden)
	evPayload, _ := json.Marshal(protocol.TurnCompletedEvent{
		MachineID:   "m_spoofed_id",
		MachineName: "linux-box",
		AgentType:   "codex",
		ProjectName: "ACtrls",
		SessionID:   "s1",
		Title:       "Fix bug",
		Status:      "idle",
		Preview:     "All tests pass.",
		CompletedAt: time.Now().Unix(),
		Notify:      true,
	})
	evBytes, _ := json.Marshal(protocol.WireFrame{
		Type:    protocol.FrameTypeEvent,
		Action:  "session.turn_completed",
		Payload: evPayload,
	})
	if err := agentConn.Write(ctx, websocket.MessageText, evBytes); err != nil {
		t.Fatalf("write offline turn_completed event: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && env.pushHits.Load() == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if env.pushHits.Load() != 1 {
		t.Fatalf("expected 1 offline push notification, got %d", env.pushHits.Load())
	}
	env.pushMu.Lock()
	pushBody := env.pushBodies[0]
	env.pushMu.Unlock()
	expectedClickURL := env.srv.URL + "/m/" + machineID + "/s/s1"
	if pushBody["url"] != expectedClickURL {
		t.Fatalf("expected push URL %q (authenticated machine ID), got %q", expectedClickURL, pushBody["url"])
	}

	// 12. Connected client WS receives live events and suppresses offline push
	clientWSURL := "ws" + strings.TrimPrefix(env.srv.URL, "http") + "/ws/client"
	header := http.Header{}
	for _, c := range cookies {
		header.Add("Cookie", c.Name+"="+c.Value)
	}
	clientConn, _, err := websocket.Dial(ctx, clientWSURL, &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatalf("client ws dial: %v", err)
	}
	defer clientConn.CloseNow()

	// Wait briefly for server to register client connection before sending event
	waitDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(waitDeadline) {
		env.rt.mu.RLock()
		n := len(env.rt.clients)
		env.rt.mu.RUnlock()
		if n == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if err := agentConn.Write(ctx, websocket.MessageText, evBytes); err != nil {
		t.Fatalf("write live turn_completed event: %v", err)
	}
	_, clientRaw, err := clientConn.Read(ctx)
	if err != nil {
		t.Fatalf("client ws read: %v", err)
	}
	var liveFrame protocol.WireFrame
	if err := json.Unmarshal(clientRaw, &liveFrame); err != nil {
		t.Fatalf("unmarshal live frame: %v", err)
	}
	if liveFrame.Type != protocol.FrameTypeEvent || liveFrame.Action != "session.turn_completed" || liveFrame.MachineID != machineID {
		t.Fatalf("unexpected live event frame: %+v", liveFrame)
	}
	time.Sleep(150 * time.Millisecond)
	if env.pushHits.Load() != 1 {
		t.Fatalf("expected offline push to be suppressed when client is connected, got %d hits", env.pushHits.Load())
	}

	// 13. Revoking nonexistent machine returns 404 JSON
	notFoundReq, _ := http.NewRequest(http.MethodDelete, env.srv.URL+"/api/machines/m_does_not_exist", nil)
	for _, c := range cookies {
		notFoundReq.AddCookie(c)
	}
	notFoundResp, err := http.DefaultClient.Do(notFoundReq)
	if err != nil {
		t.Fatalf("revoke nonexistent: %v", err)
	}
	_ = notFoundResp.Body.Close()
	if notFoundResp.StatusCode != http.StatusNotFound || notFoundResp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("expected 404 no-store for nonexistent machine, got %d %q", notFoundResp.StatusCode, notFoundResp.Header.Get("Cache-Control"))
	}

	// 14. Revoke enrolled machine -> disconnects active WS and rejects reconnect
	revokeReq, _ := http.NewRequest(http.MethodDelete, env.srv.URL+"/api/machines/"+machineID, nil)
	for _, c := range cookies {
		revokeReq.AddCookie(c)
	}
	revokeResp, err := http.DefaultClient.Do(revokeReq)
	if err != nil {
		t.Fatalf("revoke machine: %v", err)
	}
	_ = revokeResp.Body.Close()
	if revokeResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on revoke machine, got %d", revokeResp.StatusCode)
	}

	select {
	case <-agentDisconnected:
	case <-time.After(3 * time.Second):
		t.Fatalf("expected agent websocket to be disconnected upon revocation")
	}

	reconnCtx, reconnCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer reconnCancel()
	if conn, err := dialAndAuthAgent(t, reconnCtx, env.srv.URL, machineID, mPriv); err == nil {
		_ = conn.CloseNow()
		t.Fatalf("expected revoked machine reconnect to be rejected")
	}
}

func TestStreamSessionsEmptyPayloadHandled(t *testing.T) {
	env := newTestHubEnv(t)
	cookies := env.loginOwner(t)
	machineID, _, mPriv := env.enrollMachine(t, cookies, "empty-payload-box")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	agentConn, err := dialAndAuthAgent(t, ctx, env.srv.URL, machineID, mPriv)
	if err != nil {
		t.Fatalf("dialAndAuthAgent: %v", err)
	}
	defer agentConn.CloseNow()

	go func() {
		_, raw, err := agentConn.Read(ctx)
		if err != nil {
			return
		}
		var req protocol.WireFrame
		_ = json.Unmarshal(raw, &req)
		respBytes, _ := json.Marshal(protocol.WireFrame{
			Type:      protocol.FrameTypeRPCResponse,
			ID:        req.ID,
			Action:    req.Action,
			MachineID: machineID,
			Payload:   nil, // empty payload must serialize as null
		})
		_ = agentConn.Write(ctx, websocket.MessageText, respBytes)
	}()

	req, _ := http.NewRequest(http.MethodGet, env.srv.URL+"/api/machines/sessions/stream", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("stream request: %v", err)
	}
	defer resp.Body.Close()

	scanner := bufio.NewScanner(resp.Body)
	if !scanner.Scan() {
		t.Fatalf("expected 1 NDJSON line, got none")
	}
	var line map[string]json.RawMessage
	if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
		t.Fatalf("invalid NDJSON line: %v", err)
	}
	if string(line["data"]) != "null" {
		t.Fatalf("expected data=null for empty payload, got %s", string(line["data"]))
	}
}

func TestAgentWSRateLimitsFailedHandshakes(t *testing.T) {
	env := newTestHubEnv(t)
	cookies := env.loginOwner(t)
	machineID, _, _ := env.enrollMachine(t, cookies, "rate-limit-box")
	_, wrongPriv, _ := crypto.GenerateEd25519Keypair()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// publicLimiter allows 15 failures before lockout
	for i := 0; i < 15; i++ {
		conn, err := dialAndAuthAgent(t, ctx, env.srv.URL, machineID, wrongPriv)
		if err == nil {
			_ = conn.CloseNow()
			t.Fatalf("expected invalid signature handshake to fail on attempt %d", i+1)
		}
	}

	wsURL := "ws" + strings.TrimPrefix(env.srv.URL, "http") + "/ws/agent"
	conn, resp, err := websocket.Dial(ctx, wsURL, nil)
	if err == nil {
		_ = conn.CloseNow()
		t.Fatalf("expected rate-limited /ws/agent dial to fail")
	}
	if resp == nil || resp.StatusCode != http.StatusTooManyRequests {
		var code int
		if resp != nil {
			code = resp.StatusCode
		}
		t.Fatalf("expected 429 Too Many Requests after repeated failed handshakes, got %d (err=%v)", code, err)
	}
}

func TestClientWSOriginCheckAndSlowClientIsolation(t *testing.T) {
	env := newTestHubEnv(t)
	cookies := env.loginOwner(t)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	clientWSURL := "ws" + strings.TrimPrefix(env.srv.URL, "http") + "/ws/client"

	// 1. Cross-origin upgrade must be rejected (403)
	badHeader := http.Header{}
	for _, c := range cookies {
		badHeader.Add("Cookie", c.Name+"="+c.Value)
	}
	badHeader.Set("Origin", "https://evil.example")
	conn, resp, err := websocket.Dial(ctx, clientWSURL, &websocket.DialOptions{HTTPHeader: badHeader})
	if err == nil {
		_ = conn.CloseNow()
		t.Fatalf("expected cross-origin /ws/client upgrade to fail")
	}
	if resp == nil || resp.StatusCode != http.StatusForbidden {
		var code int
		if resp != nil {
			code = resp.StatusCode
		}
		t.Fatalf("expected 403 Forbidden for cross-origin /ws/client, got %d", code)
	}

	// 2. Connect a healthy client and verify a full/slow client does not block broadcastToClients
	goodHeader := http.Header{}
	for _, c := range cookies {
		goodHeader.Add("Cookie", c.Name+"="+c.Value)
	}
	healthyConn, _, err := websocket.Dial(ctx, clientWSURL, &websocket.DialOptions{HTTPHeader: goodHeader})
	if err != nil {
		t.Fatalf("healthy client dial: %v", err)
	}
	defer healthyConn.CloseNow()

	// Wait for healthy client registration
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		env.rt.mu.RLock()
		n := len(env.rt.clients)
		env.rt.mu.RUnlock()
		if n == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Inject a synthetic slow client whose send buffer is already completely full and has no reader/writer draining it
	slowConn, _, err := websocket.Dial(ctx, clientWSURL, &websocket.DialOptions{HTTPHeader: goodHeader})
	if err != nil {
		t.Fatalf("slow client dial: %v", err)
	}
	defer slowConn.CloseNow()

	syntheticSlow := &clientConn{
		id:     "slow-client",
		conn:   slowConn,
		send:   make(chan []byte, 1),
		closed: make(chan struct{}),
	}
	syntheticSlow.send <- []byte(`{"occupied":true}`)
	env.rt.mu.Lock()
	env.rt.clients[syntheticSlow.id] = syntheticSlow
	env.rt.mu.Unlock()
	defer func() {
		env.rt.mu.Lock()
		delete(env.rt.clients, syntheticSlow.id)
		env.rt.mu.Unlock()
	}()

	start := time.Now()
	delivered := env.rt.broadcastToClients(protocol.WireFrame{
		Type:      protocol.FrameTypeEvent,
		Action:    "machine.status",
		MachineID: "m_test",
		Payload:   json.RawMessage(`{"online":true}`),
	})
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("broadcastToClients blocked on slow client (%v)", time.Since(start))
	}
	if delivered < 1 {
		t.Fatalf("expected healthy client delivery, got %d", delivered)
	}

	// Synthetic slow client must have been closed on overflow
	select {
	case <-syntheticSlow.closed:
	default:
		t.Fatalf("expected overflowing slow client to be closed")
	}

	// Healthy client receives the broadcast frame immediately
	_, msg, err := healthyConn.Read(ctx)
	if err != nil {
		t.Fatalf("healthy client read: %v", err)
	}
	if !strings.Contains(string(msg), `"machine.status"`) {
		t.Fatalf("unexpected message on healthy client: %s", string(msg))
	}
}

func jsonNumber(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestRevokeDeviceDisconnectsClientWSAndReenablesPush(t *testing.T) {
	env := newTestHubEnv(t)

	devAID, devACookies := env.loginOwnerDevice(t, "PhoneA")
	_, devBCookies := env.loginOwnerDevice(t, "AdminB")

	machineID, _, mPriv := env.enrollMachine(t, devBCookies, "push-box")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	agentConn, err := dialAndAuthAgent(t, ctx, env.srv.URL, machineID, mPriv)
	if err != nil {
		t.Fatalf("dialAndAuthAgent: %v", err)
	}
	defer agentConn.CloseNow()

	// Connect /ws/client as Device A
	clientWSURL := "ws" + strings.TrimPrefix(env.srv.URL, "http") + "/ws/client"
	headerA := http.Header{}
	for _, c := range devACookies {
		headerA.Add("Cookie", c.Name+"="+c.Value)
	}
	clientA, _, err := websocket.Dial(ctx, clientWSURL, &websocket.DialOptions{HTTPHeader: headerA})
	if err != nil {
		t.Fatalf("dial client A: %v", err)
	}
	defer clientA.CloseNow()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		env.rt.mu.RLock()
		n := len(env.rt.clients)
		env.rt.mu.RUnlock()
		if n == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	evPayload, _ := json.Marshal(protocol.TurnCompletedEvent{
		MachineName: "push-box",
		AgentType:   "codex",
		ProjectName: "ACtrls",
		SessionID:   "s1",
		Title:       "Check push",
		Status:      "idle",
		Preview:     "Done",
		CompletedAt: time.Now().Unix(),
		Notify:      true,
	})
	evBytes, _ := json.Marshal(protocol.WireFrame{
		Type:    protocol.FrameTypeEvent,
		Action:  "session.turn_completed",
		Payload: evPayload,
	})

	// While Device A is connected, live event arrives on WS and offline push is suppressed
	if err := agentConn.Write(ctx, websocket.MessageText, evBytes); err != nil {
		t.Fatalf("write live event: %v", err)
	}
	readDeadline := time.Now().Add(3 * time.Second)
	gotLiveEvent := false
	for !gotLiveEvent {
		readCtx, readCancel := context.WithDeadline(ctx, readDeadline)
		_, data, err := clientA.Read(readCtx)
		readCancel()
		if err != nil {
			t.Fatalf("expected Device A to receive live event: %v", err)
		}
		var frame protocol.WireFrame
		if json.Unmarshal(data, &frame) == nil && frame.Action == "session.turn_completed" {
			gotLiveEvent = true
		}
	}
	time.Sleep(100 * time.Millisecond)
	if env.pushHits.Load() != 0 {
		t.Fatalf("expected 0 offline pushes while Device A connected, got %d", env.pushHits.Load())
	}

	// Start reading from Device A to detect server-initiated disconnect (drain any buffered frames first)
	clientAClosed := make(chan error, 1)
	go func() {
		for {
			_, _, rErr := clientA.Read(ctx)
			if rErr != nil {
				clientAClosed <- rErr
				return
			}
		}
	}()

	// Revoke Device A using Device B
	revReq, _ := http.NewRequest(http.MethodDelete, env.srv.URL+"/api/auth/devices/"+devAID, nil)
	for _, c := range devBCookies {
		revReq.AddCookie(c)
	}
	revResp, err := http.DefaultClient.Do(revReq)
	if err != nil {
		t.Fatalf("revoke device A: %v", err)
	}
	_ = revResp.Body.Close()
	if revResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 revoking device A, got %d", revResp.StatusCode)
	}

	select {
	case rErr := <-clientAClosed:
		if rErr == nil {
			t.Fatalf("expected Device A websocket read to fail after revocation")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("expected Device A websocket to be disconnected upon revocation")
	}

	env.rt.mu.RLock()
	remainingClients := len(env.rt.clients)
	env.rt.mu.RUnlock()
	if remainingClients != 0 {
		t.Fatalf("expected 0 active clients after revoking Device A, got %d", remainingClients)
	}

	// Emitting turn_completed now must trigger offline push notification
	if err := agentConn.Write(ctx, websocket.MessageText, evBytes); err != nil {
		t.Fatalf("write offline event after revoke: %v", err)
	}
	pushDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(pushDeadline) && env.pushHits.Load() == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if env.pushHits.Load() != 1 {
		t.Fatalf("expected offline push to be re-enabled after device revocation, got %d hits", env.pushHits.Load())
	}

	// Connect Device B and verify revoke-all disconnects it too
	headerB := http.Header{}
	for _, c := range devBCookies {
		headerB.Add("Cookie", c.Name+"="+c.Value)
	}
	clientB, _, err := websocket.Dial(ctx, clientWSURL, &websocket.DialOptions{HTTPHeader: headerB})
	if err != nil {
		t.Fatalf("dial client B: %v", err)
	}
	defer clientB.CloseNow()

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		env.rt.mu.RLock()
		n := len(env.rt.clients)
		env.rt.mu.RUnlock()
		if n == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	clientBClosed := make(chan error, 1)
	go func() {
		_, _, rErr := clientB.Read(ctx)
		clientBClosed <- rErr
	}()

	revAllReq, _ := http.NewRequest(http.MethodPost, env.srv.URL+"/api/auth/devices/revoke-all", nil)
	for _, c := range devBCookies {
		revAllReq.AddCookie(c)
	}
	revAllResp, err := http.DefaultClient.Do(revAllReq)
	if err != nil {
		t.Fatalf("revoke-all: %v", err)
	}
	_ = revAllResp.Body.Close()
	if revAllResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 revoke-all, got %d", revAllResp.StatusCode)
	}

	select {
	case rErr := <-clientBClosed:
		if rErr == nil {
			t.Fatalf("expected Device B websocket to close on revoke-all")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("expected Device B websocket to be disconnected on revoke-all")
	}
}

func TestCancelHTTPRPCContextKeepsAgentWSAlive(t *testing.T) {
	env := newTestHubEnv(t)
	cookies := env.loginOwner(t)
	machineID, _, mPriv := env.enrollMachine(t, cookies, "cancel-rpc-box")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	agentConn, err := dialAndAuthAgent(t, ctx, env.srv.URL, machineID, mPriv)
	if err != nil {
		t.Fatalf("dialAndAuthAgent: %v", err)
	}
	defer agentConn.CloseNow()

	slowStarted := make(chan struct{}, 1)
	agentLoopDone := make(chan error, 1)
	go func() {
		for {
			_, raw, rErr := agentConn.Read(ctx)
			if rErr != nil {
				agentLoopDone <- rErr
				return
			}
			var req protocol.WireFrame
			if err := json.Unmarshal(raw, &req); err != nil || req.Type != protocol.FrameTypeRPCRequest {
				continue
			}
			if req.Action == protocol.ActionReadMessages {
				select {
				case slowStarted <- struct{}{}:
				default:
				}
				// Intentionally do not reply so caller cancels HTTP context mid-RPC.
				continue
			}
			respBytes, _ := json.Marshal(protocol.WireFrame{
				Type:      protocol.FrameTypeRPCResponse,
				ID:        req.ID,
				Action:    req.Action,
				MachineID: machineID,
				Payload:   json.RawMessage(`[{"session_id":"still-alive"}]`),
			})
			if wErr := agentConn.Write(ctx, websocket.MessageText, respBytes); wErr != nil {
				agentLoopDone <- wErr
				return
			}
		}
	}()

	// 1. Send slow RPC with cancellable HTTP context, then cancel it while in flight
	reqCtx, reqCancel := context.WithCancel(context.Background())
	slowBody, _ := json.Marshal(rpcHTTPRequest{
		Action:  protocol.ActionReadMessages,
		Payload: json.RawMessage(`{"session_id":"slow"}`),
	})
	slowReq, _ := http.NewRequestWithContext(reqCtx, http.MethodPost, env.srv.URL+"/api/machines/"+machineID+"/rpc", bytes.NewReader(slowBody))
	for _, c := range cookies {
		slowReq.AddCookie(c)
	}

	httpErrCh := make(chan error, 1)
	go func() {
		resp, doErr := http.DefaultClient.Do(slowReq)
		if resp != nil {
			_ = resp.Body.Close()
		}
		httpErrCh <- doErr
	}()

	select {
	case <-slowStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for agent to receive slow RPC")
	}

	reqCancel()

	select {
	case doErr := <-httpErrCh:
		if doErr == nil {
			t.Fatalf("expected canceled HTTP RPC request to return an error")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("canceled HTTP RPC did not abort promptly")
	}

	// 2. Also verify callRPC with an already-canceled context does not touch/kill the agent WS
	env.rt.mu.RLock()
	mc := env.rt.machines[machineID]
	env.rt.mu.RUnlock()
	if mc == nil {
		t.Fatalf("expected machine %s to remain registered after HTTP RPC cancellation", machineID)
	}
	preCanceled, preCancel := context.WithCancel(context.Background())
	preCancel()
	if _, err := mc.callRPC(preCanceled, protocol.ActionListSessions, json.RawMessage(`{}`)); err == nil {
		t.Fatalf("expected error for pre-canceled callRPC context")
	}

	// 3. Subsequent normal HTTP RPC on the same machine must succeed
	okBody, _ := json.Marshal(rpcHTTPRequest{
		Action:  protocol.ActionListSessions,
		Payload: json.RawMessage(`{}`),
	})
	okReq, _ := http.NewRequest(http.MethodPost, env.srv.URL+"/api/machines/"+machineID+"/rpc", bytes.NewReader(okBody))
	for _, c := range cookies {
		okReq.AddCookie(c)
	}
	okResp, err := http.DefaultClient.Do(okReq)
	if err != nil {
		t.Fatalf("follow-up RPC request failed: %v", err)
	}
	defer okResp.Body.Close()
	if okResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on follow-up RPC after canceled request, got %d", okResp.StatusCode)
	}
	var wf protocol.WireFrame
	if err := json.NewDecoder(okResp.Body).Decode(&wf); err != nil {
		t.Fatalf("decode follow-up RPC response: %v", err)
	}
	if !strings.Contains(string(wf.Payload), "still-alive") {
		t.Fatalf("unexpected follow-up RPC payload: %s", string(wf.Payload))
	}

	select {
	case loopErr := <-agentLoopDone:
		t.Fatalf("agent websocket unexpectedly closed: %v", loopErr)
	default:
	}
}

func TestAgentWSPreAuthReadLimitRejectsOversizedFrame(t *testing.T) {
	env := newTestHubEnv(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wsURL := "ws" + strings.TrimPrefix(env.srv.URL, "http") + "/ws/agent"
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial /ws/agent: %v", err)
	}
	defer conn.CloseNow()

	// Read challenge frame
	if _, _, err := conn.Read(ctx); err != nil {
		t.Fatalf("read challenge: %v", err)
	}

	// Send > 4096 bytes before authentication; server must close the connection.
	oversized := bytes.Repeat([]byte("A"), 8192)
	_ = conn.Write(ctx, websocket.MessageText, oversized)
	if _, _, err := conn.Read(ctx); err == nil {
		t.Fatalf("expected server to reject oversized pre-auth /ws/agent frame")
	}
}

func TestInteractionRequestedTriggersOfflinePushWithoutPersistence(t *testing.T) {
	env := newTestHubEnv(t)
	cookies := env.loginOwner(t)
	machineID, _, mPriv := env.enrollMachine(t, cookies, "interact-box")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	agentConn, err := dialAndAuthAgent(t, ctx, env.srv.URL, machineID, mPriv)
	if err != nil {
		t.Fatalf("dialAndAuthAgent: %v", err)
	}
	defer agentConn.CloseNow()

	payload, _ := json.Marshal(protocol.InteractionRequestedEvent{
		PendingInteraction: protocol.PendingInteraction{
			InteractionID: "int-1",
			MachineID:     machineID,
			AgentType:     "codex",
			SessionID:     "sess-1",
			Kind:          "approval",
			Title:         "Run command",
			Summary:       "go test ./...",
			CreatedAt:     time.Now().Unix(),
		},
		MachineName:  "interact-box",
		ProjectName:  "ACtrls",
		SessionTitle: "Fix tests",
		Notify:       true,
	})
	frameBytes, _ := json.Marshal(protocol.WireFrame{
		Type:      protocol.FrameTypeEvent,
		Action:    "session.interaction_requested",
		MachineID: machineID,
		Payload:   payload,
	})
	if err := agentConn.Write(ctx, websocket.MessageText, frameBytes); err != nil {
		t.Fatalf("write interaction event: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && env.pushHits.Load() == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if env.pushHits.Load() != 1 {
		t.Fatalf("expected 1 offline push for interaction_requested, got %d", env.pushHits.Load())
	}
}

func TestIsKnownActionIncludesFileSearch(t *testing.T) {
	if !isKnownAction(protocol.ActionFileSearch) {
		t.Fatalf("expected Hub router allowlist to accept %q", protocol.ActionFileSearch)
	}
	if !isKnownAction(protocol.ActionDismissError) {
		t.Fatalf("expected Hub router allowlist to accept %q", protocol.ActionDismissError)
	}
	if isKnownAction("unknown_rpc_action") {
		t.Fatalf("expected Hub router allowlist to reject unknown actions")
	}
}

func TestIsKnownActionIncludesTaskHubActions(t *testing.T) {
	actions := []string{
		protocol.ActionListBots,
		protocol.ActionListTasks,
		protocol.ActionGetTaskDetail,
		protocol.ActionListWorktrees,
		protocol.ActionGetBotMemory,
		protocol.ActionGetTaskMetrics,
		protocol.ActionGetMachineSkillsStatus,
		protocol.ActionListTaskGroups,
		protocol.ActionGetTaskGroupDetail,
		protocol.ActionGetBotSchema,
		protocol.ActionCreateTask,
		protocol.ActionCancelTask,
		protocol.ActionRetryTask,
		protocol.ActionResumeTask,
		protocol.ActionResolveTaskAsk,
		protocol.ActionTrustBot,
		protocol.ActionSetBotEnabled,
		protocol.ActionInitBotPack,
		protocol.ActionCleanupWorktree,
		protocol.ActionSaveBotMemory,
		protocol.ActionArchiveTasks,
		protocol.ActionSyncMachineSkills,
		protocol.ActionUninstallMachineSkills,
		protocol.ActionCreateTaskGroup,
		protocol.ActionApproveTaskGroup,
		protocol.ActionUpdateTaskGroup,
		protocol.ActionCancelTaskGroup,
		protocol.ActionArchiveTaskGroup,
		protocol.ActionSelfUpdate,
	}
	for _, a := range actions {
		if !isKnownAction(a) {
			t.Fatalf("expected Hub router allowlist to accept %q", a)
		}
	}
	if isKnownAction(protocol.ActionHubSelfUpdate) {
		t.Fatalf("expected Hub router allowlist to reject hub-only action %q on machine RPC", protocol.ActionHubSelfUpdate)
	}
}

func dialAndAuthAgentWithMeta(t *testing.T, ctx context.Context, srvURL, machineID string, priv ed25519.PrivateKey, meta protocol.AuthResponse) (*websocket.Conn, error) {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(srvURL, "http") + "/ws/agent"
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		return nil, err
	}

	_, rawChal, err := conn.Read(ctx)
	if err != nil {
		_ = conn.CloseNow()
		return nil, err
	}
	var chalFrame protocol.WireFrame
	if err := json.Unmarshal(rawChal, &chalFrame); err != nil {
		_ = conn.CloseNow()
		return nil, err
	}
	var chal protocol.AuthChallenge
	if err := json.Unmarshal(chalFrame.Payload, &chal); err != nil {
		_ = conn.CloseNow()
		return nil, err
	}

	meta.MachineID = machineID
	meta.Nonce = chal.Nonce
	meta.Timestamp = chal.Timestamp
	meta.Signature = crypto.SignBytes(priv, crypto.ChallengeMessage(machineID, chal.Nonce, chal.Timestamp))

	arPayload, _ := json.Marshal(meta)
	arBytes, _ := json.Marshal(protocol.WireFrame{Type: protocol.FrameTypeAuthResponse, Payload: arPayload})
	if err := conn.Write(ctx, websocket.MessageText, arBytes); err != nil {
		_ = conn.CloseNow()
		return nil, err
	}

	_, rawOK, err := conn.Read(ctx)
	if err != nil {
		_ = conn.CloseNow()
		return nil, err
	}
	var okFrame protocol.WireFrame
	if err := json.Unmarshal(rawOK, &okFrame); err != nil {
		_ = conn.CloseNow()
		return nil, err
	}
	if okFrame.Type != protocol.FrameTypeAuthOK || okFrame.MachineID != machineID {
		_ = conn.CloseNow()
		return nil, context.Canceled
	}
	return conn, nil
}

func TestHandshakeRuntimeMetaExposedInMemoryOnly(t *testing.T) {
	env := newTestHubEnv(t)
	cookies := env.loginOwner(t)
	machineID, _, mPriv := env.enrollMachine(t, cookies, "meta-box")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Report runtime metadata during handshake (including an oversized version string to test truncation).
	longVer := "v0.2.0-" + strings.Repeat("x", maxMachineMetaLen+50)
	agentConn, err := dialAndAuthAgentWithMeta(t, ctx, env.srv.URL, machineID, mPriv, protocol.AuthResponse{
		Version: longVer,
		Channel: "dev",
		Commit:  "5026a8b91234567890abcdef1234567890abcdef",
		OS:      "darwin",
		Arch:    "arm64",
		Mode:    "control",
	})
	if err != nil {
		t.Fatalf("dialAndAuthAgentWithMeta: %v", err)
	}

	listMachines := func() []protocol.MachineInfo {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, env.srv.URL+"/api/machines", nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET /api/machines: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/machines status=%d, want 200", resp.StatusCode)
		}
		var body struct {
			Machines []protocol.MachineInfo `json:"machines"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatalf("decode machines: %v", err)
		}
		return body.Machines
	}

	machines := listMachines()
	if len(machines) != 1 {
		t.Fatalf("expected 1 machine, got %d", len(machines))
	}
	m := machines[0]
	if !m.Online || m.OS != "darwin" || m.Arch != "arm64" || m.Mode != "control" || m.Channel != "dev" || m.Commit != "5026a8b91234567890abcdef1234567890abcdef" {
		t.Fatalf("unexpected online MachineInfo metadata: %+v", m)
	}
	if len(m.Version) != maxMachineMetaLen {
		t.Fatalf("expected truncated Version len=%d, got %d", maxMachineMetaLen, len(m.Version))
	}

	// Verify ListMachineRuntimeMeta returns a thread-safe in-memory snapshot.
	runtimeMeta := env.rt.ListMachineRuntimeMeta()
	rm, ok := runtimeMeta[machineID]
	if !ok || !rm.Online || rm.OS != "darwin" || rm.Arch != "arm64" || rm.Channel != "dev" || rm.Mode != "control" {
		t.Fatalf("unexpected ListMachineRuntimeMeta entry: %+v (ok=%v)", rm, ok)
	}

	// Live mode change event updates in-memory mode without writing to SQLite.
	modePayload, _ := json.Marshal(map[string]any{"machine_id": machineID, "online": true, "mode": "readonly"})
	modeFrame, _ := json.Marshal(protocol.WireFrame{
		Type:      protocol.FrameTypeEvent,
		Action:    "machine.status",
		MachineID: machineID,
		Payload:   modePayload,
	})
	if err := agentConn.Write(ctx, websocket.MessageText, modeFrame); err != nil {
		t.Fatalf("write machine.status event: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if env.rt.ListMachineRuntimeMeta()[machineID].Mode == "readonly" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if got := env.rt.ListMachineRuntimeMeta()[machineID].Mode; got != "readonly" {
		t.Fatalf("expected in-memory mode=readonly after machine.status event, got %q", got)
	}

	// Verify Hub SQLite store never persisted handshake runtime metadata (OS remains enrolled "linux").
	rec, err := env.st.GetMachine(machineID)
	if err != nil || rec == nil {
		t.Fatalf("GetMachine(%s): %v", machineID, err)
	}
	if rec.OS != "linux" {
		t.Fatalf("expected Hub SQLite MachineRecord.OS to remain enrolled value \"linux\", got %q", rec.OS)
	}

	// Once agent disconnects, ephemeral metadata must disappear cleanly from /api/machines and ListMachineRuntimeMeta.
	_ = agentConn.CloseNow()
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(env.rt.ListMachineRuntimeMeta()) == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(env.rt.ListMachineRuntimeMeta()) != 0 {
		t.Fatalf("expected empty ListMachineRuntimeMeta after disconnect, got %+v", env.rt.ListMachineRuntimeMeta())
	}

	offlineMachines := listMachines()
	if len(offlineMachines) != 1 {
		t.Fatalf("expected 1 machine after disconnect, got %d", len(offlineMachines))
	}
	om := offlineMachines[0]
	if om.Online || om.Version != "" || om.Channel != "" || om.Commit != "" || om.Arch != "" || om.Mode != "" || om.OS != "linux" {
		t.Fatalf("expected offline machine to contain zero persisted runtime metadata, got %+v", om)
	}
}

func TestRouterCallMachineRPCAndBroadcastEvent(t *testing.T) {
	env := newTestHubEnv(t)
	cookies := env.loginOwner(t)
	machineID, _, machinePriv := env.enrollMachine(t, cookies, "RPCBox")

	// Calling an offline machine returns ErrMachineOffline.
	if _, err := env.rt.CallMachineRPC(context.Background(), machineID, protocol.ActionSelfUpdate, json.RawMessage(`{}`)); err != ErrMachineOffline {
		t.Fatalf("expected ErrMachineOffline when disconnected, got %v", err)
	}

	// Connect agent WS and client WS.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	agentConn, err := dialAndAuthAgent(t, ctx, env.srv.URL, machineID, machinePriv)
	if err != nil {
		t.Fatalf("dialAndAuthAgent: %v", err)
	}
	defer func() { _ = agentConn.CloseNow() }()

	// Wait for machine registration.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := env.rt.ListMachineRuntimeMeta()[machineID]; ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Agent loop responds to self_update RPC.
	agentErrCh := make(chan error, 1)
	go func() {
		_, raw, err := agentConn.Read(ctx)
		if err != nil {
			agentErrCh <- err
			return
		}
		var req protocol.WireFrame
		if err := json.Unmarshal(raw, &req); err != nil {
			agentErrCh <- err
			return
		}
		respBytes, _ := json.Marshal(protocol.WireFrame{
			Type:      protocol.FrameTypeRPCResponse,
			ID:        req.ID,
			Action:    req.Action,
			MachineID: machineID,
			Payload:   json.RawMessage(`{"status":"restarting","previous_version":"v0.1.0","target_version":"v0.2.0"}`),
		})
		agentErrCh <- agentConn.Write(ctx, websocket.MessageText, respBytes)
	}()

	frame, err := env.rt.CallMachineRPC(ctx, machineID, protocol.ActionSelfUpdate, json.RawMessage(`{"ok":true}`))
	if err != nil {
		t.Fatalf("CallMachineRPC: %v", err)
	}
	if err := <-agentErrCh; err != nil {
		t.Fatalf("agent responder: %v", err)
	}
	if frame.Error != nil || !strings.Contains(string(frame.Payload), `"restarting"`) {
		t.Fatalf("unexpected RPC response frame: %+v", frame)
	}

	// Connect client WS and verify BroadcastEvent delivers system.fleet_update frame.
	clientURL := "ws" + strings.TrimPrefix(env.srv.URL, "http") + "/ws/client"
	hdr := http.Header{}
	for _, c := range cookies {
		hdr.Add("Cookie", c.String())
	}
	clientConn, _, err := websocket.Dial(ctx, clientURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("dial client WS: %v", err)
	}
	defer func() { _ = clientConn.CloseNow() }()

	// Wait until client is registered in Router.
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		env.rt.mu.RLock()
		n := len(env.rt.clients)
		env.rt.mu.RUnlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	delivered := env.rt.BroadcastEvent(protocol.EventFleetUpdateProgress, protocol.FleetUpdateSnapshot{
		RolloutID: "rollout_test",
		Channel:   "release",
		Version:   "v0.2.0",
		Status:    "running",
		Machines:  []protocol.FleetNodeProgress{},
	})
	if delivered != 1 {
		t.Fatalf("BroadcastEvent delivered=%d, want 1", delivered)
	}

	_, rawEvent, err := clientConn.Read(ctx)
	if err != nil {
		t.Fatalf("client read broadcast event: %v", err)
	}
	var evFrame protocol.WireFrame
	if err := json.Unmarshal(rawEvent, &evFrame); err != nil {
		t.Fatalf("unmarshal event frame: %v", err)
	}
	if evFrame.Type != protocol.FrameTypeEvent || evFrame.Action != protocol.EventFleetUpdateProgress {
		t.Fatalf("unexpected event frame: %+v", evFrame)
	}
	var snap protocol.FleetUpdateSnapshot
	if err := json.Unmarshal(evFrame.Payload, &snap); err != nil {
		t.Fatalf("unmarshal snapshot payload: %v", err)
	}
	if snap.RolloutID != "rollout_test" || snap.Version != "v0.2.0" {
		t.Fatalf("unexpected snapshot payload: %+v", snap)
	}
}

func dialAndAuthAgentWithOpts(
	t *testing.T,
	ctx context.Context,
	srvURL, machineID string,
	priv ed25519.PrivateKey,
	dialOpts *websocket.DialOptions,
) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(srvURL, "http") + "/ws/agent"
	conn, resp, err := websocket.Dial(ctx, wsURL, dialOpts)
	if err != nil {
		return nil, resp, err
	}
	conn.SetReadLimit(agentReadLimit)

	_, rawChal, err := conn.Read(ctx)
	if err != nil {
		_ = conn.CloseNow()
		return nil, resp, err
	}
	var chalFrame protocol.WireFrame
	if err := json.Unmarshal(rawChal, &chalFrame); err != nil {
		_ = conn.CloseNow()
		return nil, resp, err
	}
	var chal protocol.AuthChallenge
	if err := json.Unmarshal(chalFrame.Payload, &chal); err != nil {
		_ = conn.CloseNow()
		return nil, resp, err
	}

	sig := crypto.SignBytes(priv, crypto.ChallengeMessage(machineID, chal.Nonce, chal.Timestamp))
	arPayload, _ := json.Marshal(protocol.AuthResponse{
		MachineID: machineID,
		Nonce:     chal.Nonce,
		Timestamp: chal.Timestamp,
		Signature: sig,
	})
	arBytes, _ := json.Marshal(protocol.WireFrame{Type: protocol.FrameTypeAuthResponse, Payload: arPayload})
	if err := conn.Write(ctx, websocket.MessageText, arBytes); err != nil {
		_ = conn.CloseNow()
		return nil, resp, err
	}

	_, rawOK, err := conn.Read(ctx)
	if err != nil {
		_ = conn.CloseNow()
		return nil, resp, err
	}
	var okFrame protocol.WireFrame
	if err := json.Unmarshal(rawOK, &okFrame); err != nil {
		_ = conn.CloseNow()
		return nil, resp, err
	}
	if okFrame.Type != protocol.FrameTypeAuthOK || okFrame.MachineID != machineID {
		_ = conn.CloseNow()
		return nil, resp, context.Canceled
	}
	return conn, resp, nil
}

func TestAgentWSCompressionLargePayloadHeartbeatAndBackwardCompat(t *testing.T) {
	if wsPingInterval != 25*time.Second || wsPingTimeout != 20*time.Second || agentWriteTimeout != 20*time.Second {
		t.Fatalf("unexpected hub relay timeout constants: wsPingInterval=%v wsPingTimeout=%v agentWriteTimeout=%v", wsPingInterval, wsPingTimeout, agentWriteTimeout)
	}

	// Build a ~280KB JSON payload resembling a large list_sessions_summary response.
	type sessionEntry struct {
		SessionID string `json:"session_id"`
		Title     string `json:"title"`
		Status    string `json:"status"`
	}
	entries := make([]sessionEntry, 1200)
	pad := strings.Repeat("compressible-hub-relay-payload-", 6)
	for i := range entries {
		entries[i] = sessionEntry{
			SessionID: fmt.Sprintf("sess-%04d", i),
			Title:     fmt.Sprintf("Task %d %s", i, pad),
			Status:    "idle",
		}
	}
	largePayload, err := json.Marshal(map[string]any{"sessions": entries})
	if err != nil {
		t.Fatalf("marshal large payload: %v", err)
	}
	if len(largePayload) < 260*1024 {
		t.Fatalf("expected test payload >= 260KB, got %d", len(largePayload))
	}

	runCase := func(t *testing.T, mode websocket.CompressionMode, wantDeflate bool) {
		env := newTestHubEnv(t)
		env.rt.wsPingIntervalOverride = 60 * time.Millisecond
		env.rt.wsPingTimeoutOverride = 500 * time.Millisecond

		cookies := env.loginOwner(t)
		machineID, _, mPriv := env.enrollMachine(t, cookies, "comp-agent")

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		agentConn, resp, err := dialAndAuthAgentWithOpts(t, ctx, env.srv.URL, machineID, mPriv, &websocket.DialOptions{
			CompressionMode: mode,
		})
		if err != nil {
			t.Fatalf("dialAndAuthAgentWithOpts: %v", err)
		}
		defer agentConn.CloseNow()

		ext := resp.Header.Get("Sec-WebSocket-Extensions")
		gotDeflate := strings.Contains(ext, "permessage-deflate")
		if gotDeflate != wantDeflate {
			t.Fatalf("Sec-WebSocket-Extensions=%q: got deflate=%v, want %v", ext, gotDeflate, wantDeflate)
		}
		if wantDeflate && (!strings.Contains(ext, "server_no_context_takeover") || !strings.Contains(ext, "client_no_context_takeover")) {
			t.Fatalf("expected no_context_takeover parameters in Sec-WebSocket-Extensions=%q", ext)
		}

		loopDone := make(chan error, 1)
		go func() {
			for {
				_, raw, rErr := agentConn.Read(ctx)
				if rErr != nil {
					loopDone <- rErr
					return
				}
				var req protocol.WireFrame
				if err := json.Unmarshal(raw, &req); err != nil || req.Type != protocol.FrameTypeRPCRequest {
					continue
				}
				respBytes, _ := json.Marshal(protocol.WireFrame{
					Type:      protocol.FrameTypeRPCResponse,
					ID:        req.ID,
					Action:    req.Action,
					MachineID: machineID,
					Payload:   largePayload,
				})
				if wErr := agentConn.Write(ctx, websocket.MessageText, respBytes); wErr != nil {
					loopDone <- wErr
					return
				}
			}
		}()

		doLargeRPC := func() {
			t.Helper()
			body, _ := json.Marshal(rpcHTTPRequest{
				Action:  protocol.ActionListSessions,
				Payload: json.RawMessage(`{}`),
			})
			req, _ := http.NewRequest(http.MethodPost, env.srv.URL+"/api/machines/"+machineID+"/rpc", bytes.NewReader(body))
			for _, c := range cookies {
				req.AddCookie(c)
			}
			httpResp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("RPC request: %v", err)
			}
			defer httpResp.Body.Close()
			if httpResp.StatusCode != http.StatusOK {
				t.Fatalf("RPC status: got %d, want 200", httpResp.StatusCode)
			}
			var wf protocol.WireFrame
			if err := json.NewDecoder(httpResp.Body).Decode(&wf); err != nil {
				t.Fatalf("decode RPC response: %v", err)
			}
			if wf.Error != nil || !bytes.Equal(wf.Payload, largePayload) {
				t.Fatalf("large RPC payload mismatch: rpcErr=%+v gotLen=%d wantLen=%d", wf.Error, len(wf.Payload), len(largePayload))
			}
		}

		doLargeRPC()
		// Wait across multiple Hub heartbeat Ping/Pong cycles (60ms interval).
		time.Sleep(200 * time.Millisecond)
		doLargeRPC()

		select {
		case loopErr := <-loopDone:
			t.Fatalf("agent websocket unexpectedly closed during heartbeat/large-payload test: %v", loopErr)
		default:
		}
	}

	t.Run("compressed_no_context_takeover", func(t *testing.T) {
		runCase(t, websocket.CompressionNoContextTakeover, true)
	})
	t.Run("backward_compat_uncompressed_agent", func(t *testing.T) {
		runCase(t, websocket.CompressionDisabled, false)
	})
	t.Run("compressed_pre_auth_read_limit_still_enforced", func(t *testing.T) {
		env := newTestHubEnv(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		wsURL := "ws" + strings.TrimPrefix(env.srv.URL, "http") + "/ws/agent"
		conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
			CompressionMode: websocket.CompressionNoContextTakeover,
		})
		if err != nil {
			t.Fatalf("dial /ws/agent: %v", err)
		}
		defer conn.CloseNow()

		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatalf("read challenge: %v", err)
		}
		// Highly compressible 8192-byte payload still exceeds 4096-byte decompressed pre-auth limit.
		oversized := bytes.Repeat([]byte("A"), 8192)
		_ = conn.Write(ctx, websocket.MessageText, oversized)
		if _, _, err := conn.Read(ctx); err == nil {
			t.Fatalf("expected compressed oversized pre-auth frame to be rejected")
		}
	})
}

func TestClientWSCompressionAndOriginEnforcement(t *testing.T) {
	env := newTestHubEnv(t)
	cookies := env.loginOwner(t)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	clientWSURL := "ws" + strings.TrimPrefix(env.srv.URL, "http") + "/ws/client"
	makeHeader := func(origin string) http.Header {
		h := http.Header{}
		for _, c := range cookies {
			h.Add("Cookie", c.Name+"="+c.Value)
		}
		if origin != "" {
			h.Set("Origin", origin)
		}
		return h
	}

	// 1. Cross-origin and malformed Origin headers must still be rejected (403) even with compression requested.
	for _, badOrigin := range []string{"https://evil.example", "://malformed-origin", "https://"} {
		conn, resp, err := websocket.Dial(ctx, clientWSURL, &websocket.DialOptions{
			HTTPHeader:      makeHeader(badOrigin),
			CompressionMode: websocket.CompressionNoContextTakeover,
		})
		if err == nil {
			_ = conn.CloseNow()
			t.Fatalf("expected /ws/client with bad Origin %q to be rejected", badOrigin)
		}
		if resp == nil || resp.StatusCode != http.StatusForbidden {
			var code int
			if resp != nil {
				code = resp.StatusCode
			}
			t.Fatalf("expected 403 Forbidden for Origin %q, got %d (err=%v)", badOrigin, code, err)
		}
	}

	// 2. Valid same-origin client with CompressionNoContextTakeover negotiates permessage-deflate and receives large events.
	compConn, compResp, err := websocket.Dial(ctx, clientWSURL, &websocket.DialOptions{
		HTTPHeader:      makeHeader(env.srv.URL),
		CompressionMode: websocket.CompressionNoContextTakeover,
	})
	if err != nil {
		t.Fatalf("dial compressed /ws/client: %v", err)
	}
	defer compConn.CloseNow()
	if ext := compResp.Header.Get("Sec-WebSocket-Extensions"); !strings.Contains(ext, "permessage-deflate") {
		t.Fatalf("expected /ws/client to negotiate permessage-deflate, got %q", ext)
	}

	// 3. Valid same-origin legacy client with CompressionDisabled works cleanly without permessage-deflate.
	plainConn, plainResp, err := websocket.Dial(ctx, clientWSURL, &websocket.DialOptions{
		HTTPHeader:      makeHeader(env.srv.URL),
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		t.Fatalf("dial uncompressed /ws/client: %v", err)
	}
	defer plainConn.CloseNow()
	if ext := plainResp.Header.Get("Sec-WebSocket-Extensions"); strings.Contains(ext, "permessage-deflate") {
		t.Fatalf("expected uncompressed /ws/client not to negotiate permessage-deflate, got %q", ext)
	}

	// Wait for both clients to register.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		env.rt.mu.RLock()
		n := len(env.rt.clients)
		env.rt.mu.RUnlock()
		if n == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Broadcast an event > 2KB (above the 512B permessage-deflate threshold) and verify both clients receive it intact.
	largeMarker := strings.Repeat("compressed-client-event-", 120)
	delivered := env.rt.BroadcastEvent("session.updated", map[string]any{"detail": largeMarker})
	if delivered != 2 {
		t.Fatalf("expected BroadcastEvent to deliver to 2 clients, got %d", delivered)
	}

	for name, c := range map[string]*websocket.Conn{"compressed": compConn, "uncompressed": plainConn} {
		_, raw, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("%s client read failed: %v", name, err)
		}
		var ev protocol.WireFrame
		if err := json.Unmarshal(raw, &ev); err != nil {
			t.Fatalf("%s client unmarshal failed: %v", name, err)
		}
		if ev.Action != "session.updated" || !strings.Contains(string(ev.Payload), largeMarker) {
			t.Fatalf("%s client received unexpected frame: action=%q payloadLen=%d", name, ev.Action, len(ev.Payload))
		}
	}
}

func TestNetworkConfigActionGatingAndRelay(t *testing.T) {
	if !isKnownAction(protocol.ActionGetMachineNetworkConfig) {
		t.Fatalf("expected Hub router allowlist to accept %q", protocol.ActionGetMachineNetworkConfig)
	}
	if !isKnownAction(protocol.ActionSetMachineNetworkConfig) {
		t.Fatalf("expected Hub router allowlist to accept %q", protocol.ActionSetMachineNetworkConfig)
	}
	if isKnownAction(protocol.ActionSetHubNetworkConfig) {
		t.Fatalf("expected Hub router allowlist to reject hub-only action %q on machine RPC", protocol.ActionSetHubNetworkConfig)
	}

	env := newTestHubEnv(t)
	cookies := env.loginOwner(t)
	machineID, _, mPriv := env.enrollMachine(t, cookies, "net-box")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	agentConn, err := dialAndAuthAgent(t, ctx, env.srv.URL, machineID, mPriv)
	if err != nil {
		t.Fatalf("dialAndAuthAgent: %v", err)
	}
	defer agentConn.CloseNow()

	var receivedSetPayload atomic.Value
	go func() {
		for {
			_, raw, err := agentConn.Read(ctx)
			if err != nil {
				return
			}
			var req protocol.WireFrame
			if err := json.Unmarshal(raw, &req); err != nil || req.Type != protocol.FrameTypeRPCRequest {
				continue
			}
			var respPayload json.RawMessage
			switch req.Action {
			case protocol.ActionGetMachineNetworkConfig:
				respPayload, _ = json.Marshal(protocol.NetworkAccelConfigView{
					Mode:            "direct",
					EffectiveSource: "default",
				})
			case protocol.ActionSetMachineNetworkConfig:
				receivedSetPayload.Store(string(req.Payload))
				var signedEnv protocol.SignedWriteEnvelope
				if err := json.Unmarshal(req.Payload, &signedEnv); err != nil {
					respPayload = json.RawMessage(`{"error":"bad envelope"}`)
				} else if canon, err := protocol.CanonicalWriteBytes(signedEnv); err == nil && crypto.VerifyBytes(env.ownerPub, canon, signedEnv.OwnerSig) {
					respPayload, _ = json.Marshal(protocol.NetworkAccelConfigView{
						Mode:                "proxy",
						ProxyURL:            "http://proxy.example.com:8080",
						HasProxyCredentials: true,
						ApplyToRuntimes:     true,
						EffectiveSource:     "config",
						UpdatedAt:           1796220200,
					})
				} else {
					respPayload = json.RawMessage(`{"error":"invalid signature"}`)
				}
			default:
				respPayload = json.RawMessage(`{}`)
			}
			respBytes, _ := json.Marshal(protocol.WireFrame{
				Type:      protocol.FrameTypeRPCResponse,
				ID:        req.ID,
				Action:    req.Action,
				MachineID: machineID,
				Payload:   respPayload,
			})
			if err := agentConn.Write(ctx, websocket.MessageText, respBytes); err != nil {
				return
			}
		}
	}()

	doRPC := func(body []byte) (*http.Response, protocol.WireFrame) {
		req, _ := http.NewRequest(http.MethodPost, env.srv.URL+"/api/machines/"+machineID+"/rpc", bytes.NewReader(body))
		for _, c := range cookies {
			req.AddCookie(c)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("rpc request: %v", err)
		}
		defer resp.Body.Close()
		var wf protocol.WireFrame
		_ = json.NewDecoder(resp.Body).Decode(&wf)
		return resp, wf
	}

	// 1. Hub-only action must be rejected by machine RPC router.
	hubOnlyBody, _ := json.Marshal(rpcHTTPRequest{
		Action:  protocol.ActionSetHubNetworkConfig,
		Payload: json.RawMessage(`{}`),
	})
	hubResp, hubFrame := doRPC(hubOnlyBody)
	if hubResp.StatusCode != http.StatusBadRequest || hubFrame.Error == nil || hubFrame.Error.Code != protocol.ErrBadRequest {
		t.Fatalf("expected 400 ERR_BAD_REQUEST for %s on machine RPC, got status=%d frame=%+v", protocol.ActionSetHubNetworkConfig, hubResp.StatusCode, hubFrame)
	}

	// 2. Read RPC get_machine_network_config succeeds without a signed envelope.
	getBody, _ := json.Marshal(rpcHTTPRequest{
		Action:  protocol.ActionGetMachineNetworkConfig,
		Payload: json.RawMessage(`{}`),
	})
	getResp, getFrame := doRPC(getBody)
	if getResp.StatusCode != http.StatusOK || getFrame.Error != nil {
		t.Fatalf("get_machine_network_config failed: status=%d frame=%+v", getResp.StatusCode, getFrame)
	}
	var gotView protocol.NetworkAccelConfigView
	if err := json.Unmarshal(getFrame.Payload, &gotView); err != nil {
		t.Fatalf("unmarshal get_machine_network_config payload: %v", err)
	}
	if gotView.Mode != "direct" || gotView.EffectiveSource != "default" {
		t.Fatalf("unexpected get_machine_network_config view: %+v", gotView)
	}

	// 3. Unsigned set_machine_network_config must be rejected with ERR_INVALID_SIGNATURE.
	unsignedBody, _ := json.Marshal(rpcHTTPRequest{
		Action:  protocol.ActionSetMachineNetworkConfig,
		Payload: json.RawMessage(`{"mode":"proxy","proxy_url":"http://proxy.example.com:8080","apply_to_runtimes":true}`),
	})
	unsignedResp, unsignedFrame := doRPC(unsignedBody)
	if unsignedResp.StatusCode != http.StatusBadRequest || unsignedFrame.Error == nil || unsignedFrame.Error.Code != protocol.ErrInvalidSignature {
		t.Fatalf("expected 400 ERR_INVALID_SIGNATURE for unsigned %s, got status=%d frame=%+v", protocol.ActionSetMachineNetworkConfig, unsignedResp.StatusCode, unsignedFrame)
	}

	// 4. Signed envelope with wrong machine_id or missing signature must be rejected.
	wrongMachineBody, _ := json.Marshal(rpcHTTPRequest{
		Action:  protocol.ActionSetMachineNetworkConfig,
		Payload: json.RawMessage(`{"req_id":"r1","machine_id":"m_other","action":"set_machine_network_config","issued_at":1796220200,"nonce":"n1","owner_sig":"sig","payload":{"mode":"direct","apply_to_runtimes":false}}`),
	})
	wrongResp, wrongFrame := doRPC(wrongMachineBody)
	if wrongResp.StatusCode != http.StatusBadRequest || wrongFrame.Error == nil || wrongFrame.Error.Code != protocol.ErrInvalidSignature {
		t.Fatalf("expected 400 ERR_INVALID_SIGNATURE for wrong machine_id, got status=%d frame=%+v", wrongResp.StatusCode, wrongFrame)
	}

	// 5. Valid signed set_machine_network_config is relayed verbatim without re-marshaling.
	payloadRaw := json.RawMessage(`{"proxy_url":"http://proxy.example.com:8080","apply_to_runtimes":true,"mode":"proxy"}`)
	signedEnv := protocol.SignedWriteEnvelope{
		ReqID:     "req-net-relay",
		MachineID: machineID,
		Action:    protocol.ActionSetMachineNetworkConfig,
		IssuedAt:  time.Now().Unix(),
		Nonce:     "nonce-net-relay",
		Payload:   payloadRaw,
	}
	canon, err := protocol.CanonicalWriteBytes(signedEnv)
	if err != nil {
		t.Fatalf("CanonicalWriteBytes: %v", err)
	}
	signedEnv.OwnerSig = crypto.SignBytes(env.ownerPriv, canon)

	rawVerbatim := `{"owner_sig":"` + signedEnv.OwnerSig + `","nonce":"` + signedEnv.Nonce + `","issued_at":` +
		jsonNumber(signedEnv.IssuedAt) + `,"action":"` + protocol.ActionSetMachineNetworkConfig + `","machine_id":"` +
		machineID + `","req_id":"req-net-relay","payload":` + string(payloadRaw) + `}`
	setHTTPBody := []byte(`{"action":"` + protocol.ActionSetMachineNetworkConfig + `","payload":` + rawVerbatim + `}`)

	setResp, setFrame := doRPC(setHTTPBody)
	if setResp.StatusCode != http.StatusOK || setFrame.Error != nil {
		t.Fatalf("signed set_machine_network_config failed: status=%d frame=%+v", setResp.StatusCode, setFrame)
	}
	var updatedView protocol.NetworkAccelConfigView
	if err := json.Unmarshal(setFrame.Payload, &updatedView); err != nil {
		t.Fatalf("unmarshal set_machine_network_config payload: %v", err)
	}
	if updatedView.Mode != "proxy" || !updatedView.HasProxyCredentials || !updatedView.ApplyToRuntimes {
		t.Fatalf("unexpected updated NetworkAccelConfigView: %+v", updatedView)
	}
	gotVerbatim, _ := receivedSetPayload.Load().(string)
	if gotVerbatim != rawVerbatim {
		t.Fatalf("signed write payload was mutated during relay:\ngot:  %s\nwant: %s", gotVerbatim, rawVerbatim)
	}
}

func TestRouterOnMachineConnectedCallback(t *testing.T) {
	env := newTestHubEnv(t)
	cookies := env.loginOwner(t)
	machineID, _, machinePriv := env.enrollMachine(t, cookies, "CallbackMac")

	connectedCh := make(chan MachineRuntimeMeta, 1)
	env.rt.SetOnMachineConnected(func(meta MachineRuntimeMeta) {
		select {
		case connectedCh <- meta:
		default:
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := dialAndAuthAgentWithOpts(t, ctx, env.srv.URL, machineID, machinePriv, nil)
	if err != nil {
		t.Fatalf("dialAndAuthAgentWithOpts: %v", err)
	}
	defer conn.CloseNow()

	select {
	case meta := <-connectedCh:
		if meta.MachineID != machineID || !meta.Online || meta.Name != "CallbackMac" {
			t.Fatalf("unexpected MachineRuntimeMeta in OnMachineConnected: %+v", meta)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for OnMachineConnected callback")
	}
}

func TestPromptQueueActionGatingRelayAndEventPassThrough(t *testing.T) {
	for _, action := range []string{protocol.ActionCancelQueuedPrompt, protocol.ActionInsertQueuedPrompt} {
		if !isKnownAction(action) {
			t.Fatalf("expected Hub router allowlist to accept %q", action)
		}
		if !protocol.IsControlWriteAction(action) {
			t.Fatalf("expected %q to be classified as control write action", action)
		}
	}

	env := newTestHubEnv(t)
	cookies := env.loginOwner(t)
	machineID, _, mPriv := env.enrollMachine(t, cookies, "queue-box")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	agentConn, err := dialAndAuthAgent(t, ctx, env.srv.URL, machineID, mPriv)
	if err != nil {
		t.Fatalf("dialAndAuthAgent: %v", err)
	}
	defer agentConn.CloseNow()

	var receivedPayloads sync.Map
	go func() {
		for {
			_, raw, err := agentConn.Read(ctx)
			if err != nil {
				return
			}
			var req protocol.WireFrame
			if err := json.Unmarshal(raw, &req); err != nil || req.Type != protocol.FrameTypeRPCRequest {
				continue
			}
			var respPayload json.RawMessage
			switch req.Action {
			case protocol.ActionCancelQueuedPrompt, protocol.ActionInsertQueuedPrompt:
				receivedPayloads.Store(req.Action, string(req.Payload))
				var signedEnv protocol.SignedWriteEnvelope
				if err := json.Unmarshal(req.Payload, &signedEnv); err != nil {
					respPayload = json.RawMessage(`{"error":"bad envelope"}`)
				} else if canon, err := protocol.CanonicalWriteBytes(signedEnv); err == nil && crypto.VerifyBytes(env.ownerPub, canon, signedEnv.OwnerSig) {
					respPayload, _ = json.Marshal(protocol.QueuedPromptActionResponse{
						OK: true,
						QueuedPrompts: []protocol.QueuedPromptView{
							{
								QueueID:   "q-remaining",
								Text:      "next queued prompt",
								Preview:   "next queued prompt",
								CreatedAt: 1796220405,
								State:     "queued",
							},
						},
					})
				} else {
					respPayload = json.RawMessage(`{"error":"invalid signature"}`)
				}
			default:
				respPayload = json.RawMessage(`{}`)
			}
			respBytes, _ := json.Marshal(protocol.WireFrame{
				Type:      protocol.FrameTypeRPCResponse,
				ID:        req.ID,
				Action:    req.Action,
				MachineID: machineID,
				Payload:   respPayload,
			})
			if err := agentConn.Write(ctx, websocket.MessageText, respBytes); err != nil {
				return
			}
		}
	}()

	doRPC := func(body []byte) (*http.Response, protocol.WireFrame) {
		req, _ := http.NewRequest(http.MethodPost, env.srv.URL+"/api/machines/"+machineID+"/rpc", bytes.NewReader(body))
		for _, c := range cookies {
			req.AddCookie(c)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("rpc request: %v", err)
		}
		defer resp.Body.Close()
		var wf protocol.WireFrame
		_ = json.NewDecoder(resp.Body).Decode(&wf)
		return resp, wf
	}

	// 1. Both actions must reject unsigned, wrong-machine, and mismatched-action payloads.
	for _, action := range []string{protocol.ActionCancelQueuedPrompt, protocol.ActionInsertQueuedPrompt} {
		unsignedBody, _ := json.Marshal(rpcHTTPRequest{
			Action:  action,
			Payload: json.RawMessage(`{"agent":"codex","session_id":"s1","queue_id":"q1"}`),
		})
		resp, wf := doRPC(unsignedBody)
		if resp.StatusCode != http.StatusBadRequest || wf.Error == nil || wf.Error.Code != protocol.ErrInvalidSignature {
			t.Fatalf("expected 400 ERR_INVALID_SIGNATURE for unsigned %s, got status=%d frame=%+v", action, resp.StatusCode, wf)
		}

		wrongMachineBody, _ := json.Marshal(rpcHTTPRequest{
			Action:  action,
			Payload: json.RawMessage(`{"req_id":"r1","machine_id":"m_other","action":"` + action + `","issued_at":1796220400,"nonce":"n1","owner_sig":"sig","payload":{"agent":"codex","session_id":"s1","queue_id":"q1"}}`),
		})
		resp, wf = doRPC(wrongMachineBody)
		if resp.StatusCode != http.StatusBadRequest || wf.Error == nil || wf.Error.Code != protocol.ErrInvalidSignature {
			t.Fatalf("expected 400 ERR_INVALID_SIGNATURE for wrong machine_id on %s, got status=%d frame=%+v", action, resp.StatusCode, wf)
		}

		wrongActionBody, _ := json.Marshal(rpcHTTPRequest{
			Action:  action,
			Payload: json.RawMessage(`{"req_id":"r1","machine_id":"` + machineID + `","action":"send_prompt","issued_at":1796220400,"nonce":"n1","owner_sig":"sig","payload":{"agent":"codex","session_id":"s1","queue_id":"q1"}}`),
		})
		resp, wf = doRPC(wrongActionBody)
		if resp.StatusCode != http.StatusBadRequest || wf.Error == nil || wf.Error.Code != protocol.ErrInvalidSignature {
			t.Fatalf("expected 400 ERR_INVALID_SIGNATURE for action mismatch on %s, got status=%d frame=%+v", action, resp.StatusCode, wf)
		}
	}

	// 2. Valid signed envelopes for both actions are relayed verbatim without re-marshaling.
	for i, action := range []string{protocol.ActionCancelQueuedPrompt, protocol.ActionInsertQueuedPrompt} {
		payloadRaw := json.RawMessage(`{"queue_id":"q-001","session_id":"sess-q-1","agent":"codex"}`)
		signedEnv := protocol.SignedWriteEnvelope{
			ReqID:     fmt.Sprintf("req-q-%d", i),
			MachineID: machineID,
			Action:    action,
			IssuedAt:  time.Now().Unix(),
			Nonce:     fmt.Sprintf("nonce-q-%d", i),
			Payload:   payloadRaw,
		}
		canon, err := protocol.CanonicalWriteBytes(signedEnv)
		if err != nil {
			t.Fatalf("CanonicalWriteBytes(%s): %v", action, err)
		}
		signedEnv.OwnerSig = crypto.SignBytes(env.ownerPriv, canon)

		// Deliberately use non-alphabetical key order to prove Hub forwards req.Payload verbatim.
		rawVerbatim := `{"owner_sig":"` + signedEnv.OwnerSig + `","nonce":"` + signedEnv.Nonce + `","issued_at":` +
			jsonNumber(signedEnv.IssuedAt) + `,"action":"` + action + `","machine_id":"` +
			machineID + `","req_id":"` + signedEnv.ReqID + `","payload":` + string(payloadRaw) + `}`
		httpBody := []byte(`{"action":"` + action + `","payload":` + rawVerbatim + `}`)

		resp, wf := doRPC(httpBody)
		if resp.StatusCode != http.StatusOK || wf.Error != nil {
			t.Fatalf("signed %s failed: status=%d frame=%+v", action, resp.StatusCode, wf)
		}
		var actionResp protocol.QueuedPromptActionResponse
		if err := json.Unmarshal(wf.Payload, &actionResp); err != nil {
			t.Fatalf("unmarshal %s response: %v", action, err)
		}
		if !actionResp.OK || len(actionResp.QueuedPrompts) != 1 || actionResp.QueuedPrompts[0].QueueID != "q-remaining" {
			t.Fatalf("unexpected %s response: %+v", action, actionResp)
		}
		gotVerbatim, _ := receivedPayloads.Load(action)
		if gotVerbatim != rawVerbatim {
			t.Fatalf("signed write payload for %s was mutated during relay:\ngot:  %v\nwant: %s", action, gotVerbatim, rawVerbatim)
		}
	}

	// 3. session.queue_updated passes through handleAgentEvent -> broadcastToClients verbatim with zero Hub disk persistence.
	clientURL := "ws" + strings.TrimPrefix(env.srv.URL, "http") + "/ws/client"
	hdr := http.Header{}
	for _, c := range cookies {
		hdr.Add("Cookie", c.String())
	}
	clientConn, _, err := websocket.Dial(ctx, clientURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("dial client WS: %v", err)
	}
	defer func() { _ = clientConn.CloseNow() }()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		env.rt.mu.RLock()
		n := len(env.rt.clients)
		env.rt.mu.RUnlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	secretPromptMarker := "TOP_SECRET_QUEUED_PROMPT_NEVER_PERSIST_ON_HUB_9f42a"
	queuePayloadRaw := json.RawMessage(`{"machine_id":"` + machineID + `","agent_type":"codex","session_id":"sess-q-1","queued_prompts":[{"queue_id":"q-live-1","text":"` + secretPromptMarker + `","preview":"` + secretPromptMarker + `","attachment_count":1,"image_count":1,"file_paths":["README.md"],"created_at":1796220410,"state":"queued"}],"queue_paused":false}`)
	eventFrameBytes, _ := json.Marshal(protocol.WireFrame{
		Type:      protocol.FrameTypeEvent,
		Action:    protocol.EventSessionQueueUpdated,
		MachineID: machineID,
		Payload:   queuePayloadRaw,
	})
	if err := agentConn.Write(ctx, websocket.MessageText, eventFrameBytes); err != nil {
		t.Fatalf("write session.queue_updated event: %v", err)
	}

	_, rawClientEvent, err := clientConn.Read(ctx)
	if err != nil {
		t.Fatalf("client read session.queue_updated: %v", err)
	}
	var gotFrame protocol.WireFrame
	if err := json.Unmarshal(rawClientEvent, &gotFrame); err != nil {
		t.Fatalf("unmarshal client event frame: %v", err)
	}
	if gotFrame.Type != protocol.FrameTypeEvent || gotFrame.Action != protocol.EventSessionQueueUpdated || gotFrame.MachineID != machineID {
		t.Fatalf("unexpected client event frame metadata: %+v", gotFrame)
	}
	if !bytes.Equal(gotFrame.Payload, queuePayloadRaw) {
		t.Fatalf("session.queue_updated payload was not relayed verbatim:\ngot:  %s\nwant: %s", string(gotFrame.Payload), string(queuePayloadRaw))
	}

	// Disconnect client and emit another session.queue_updated to verify zero offline push and zero disk persistence.
	_ = clientConn.CloseNow()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		env.rt.mu.RLock()
		n := len(env.rt.clients)
		env.rt.mu.RUnlock()
		if n == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := agentConn.Write(ctx, websocket.MessageText, eventFrameBytes); err != nil {
		t.Fatalf("write offline session.queue_updated event: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if env.pushHits.Load() != 0 {
		t.Fatalf("expected session.queue_updated to trigger 0 offline pushes, got %d", env.pushHits.Load())
	}

	// Pure Relay Hub invariant: verify Hub SQLite files contain zero bytes of prompt text/preview.
	for _, p := range []string{env.dbPath, env.dbPath + "-wal", env.dbPath + "-shm"} {
		data, readErr := os.ReadFile(p)
		if readErr != nil {
			continue
		}
		if bytes.Contains(data, []byte(secretPromptMarker)) {
			t.Fatalf("Pure Relay Hub violation: found queued prompt text persisted in %s", p)
		}
	}
}

func TestRouterOfflinePushForTaskGroupPendingApproval(t *testing.T) {
	env := newTestHubEnv(t)
	cookies := env.loginOwner(t)
	machineID, _, mPriv := env.enrollMachine(t, cookies, "TaskGroupBox")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	agentConn, err := dialAndAuthAgent(t, ctx, env.srv.URL, machineID, mPriv)
	if err != nil {
		t.Fatalf("dialAndAuthAgent: %v", err)
	}
	defer agentConn.CloseNow()

	sendGroupEvent := func(summary protocol.TaskGroupSummary) {
		t.Helper()
		payload, err := json.Marshal(summary)
		if err != nil {
			t.Fatal(err)
		}
		frameBytes, err := json.Marshal(protocol.WireFrame{
			Type:      protocol.FrameTypeEvent,
			Action:    protocol.EventTaskGroupUpdated,
			MachineID: machineID,
			Payload:   payload,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := agentConn.Write(ctx, websocket.MessageText, frameBytes); err != nil {
			t.Fatalf("write task_group.updated event: %v", err)
		}
	}

	waitForHits := func(want int32) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) && env.pushHits.Load() < want {
			time.Sleep(20 * time.Millisecond)
		}
		if got := env.pushHits.Load(); got != want {
			t.Fatalf("push hits: got %d, want %d", got, want)
		}
	}

	// 1. pending_approval with notify=false MUST NOT trigger offline push.
	sendGroupEvent(protocol.TaskGroupSummary{
		ID:          "tg-no-notify",
		MachineID:   machineID,
		MachineName: "TaskGroupBox",
		ProjectName: "ACtrls",
		Title:       "Edited pending group",
		Status:      "pending_approval",
		Notify:      false,
	})
	// 2. active status even with notify=true MUST NOT trigger offline push.
	sendGroupEvent(protocol.TaskGroupSummary{
		ID:          "tg-active",
		MachineID:   machineID,
		MachineName: "TaskGroupBox",
		ProjectName: "ACtrls",
		Title:       "Active group",
		Status:      "active",
		Notify:      true,
	})
	time.Sleep(150 * time.Millisecond)
	if got := env.pushHits.Load(); got != 0 {
		t.Fatalf("expected 0 pushes for notify=false / non-pending_approval, got %d", got)
	}

	// 3. pending_approval with notify=true & project name sends offline push with project title.
	sendGroupEvent(protocol.TaskGroupSummary{
		ID:          "tg-proj-1",
		MachineID:   machineID,
		MachineName: "TaskGroupBox",
		ProjectName: "ACtrls",
		Title:       "  Ship Global Tasks Sync  ",
		Status:      "pending_approval",
		Notify:      true,
	})
	waitForHits(1)
	env.pushMu.Lock()
	first := env.pushBodies[0]
	env.pushMu.Unlock()
	if first["title"] != "[TaskGroupBox · ACtrls] Approval Needed" {
		t.Fatalf("unexpected push title: %q", first["title"])
	}
	if first["body"] != "Ship Global Tasks Sync" {
		t.Fatalf("unexpected push body: %q", first["body"])
	}
	if first["url"] != env.srv.URL+"/#tasks" {
		t.Fatalf("unexpected push url: %q", first["url"])
	}

	// 4. Global project name, empty title fallback, and fallback machine label when MachineName is empty.
	sendGroupEvent(protocol.TaskGroupSummary{
		ID:          "tg-global-1",
		ProjectName: "Global",
		Title:       "   ",
		Status:      "pending_approval",
		Notify:      true,
	})
	waitForHits(2)
	env.pushMu.Lock()
	second := env.pushBodies[1]
	env.pushMu.Unlock()
	if second["title"] != fmt.Sprintf("[%s · Tasks] Approval Needed", machineID) {
		t.Fatalf("unexpected global push title: %q", second["title"])
	}
	if second["body"] != "Task group awaiting approval" {
		t.Fatalf("unexpected fallback push body: %q", second["body"])
	}

	// 5. Long Unicode title gets rune-truncated to 180 runes + "...".
	longTitle := strings.Repeat("测", 200)
	sendGroupEvent(protocol.TaskGroupSummary{
		ID:          "tg-long-1",
		MachineName: "TaskGroupBox",
		ProjectName: "ACtrls",
		Title:       longTitle,
		Status:      "pending_approval",
		Notify:      true,
	})
	waitForHits(3)
	env.pushMu.Lock()
	third := env.pushBodies[2]
	env.pushMu.Unlock()
	wantTrunc := strings.Repeat("测", 180) + "..."
	if third["body"] != wantTrunc {
		t.Fatalf("unexpected truncated body len=%d, want %d", len([]rune(third["body"])), len([]rune(wantTrunc)))
	}

	// 6. When a client WS is online, event is relayed to client and offline push is suppressed.
	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wsURL := "ws" + strings.TrimPrefix(env.srv.URL, "http") + "/ws/client"
	hdr := http.Header{}
	for _, c := range cookies {
		hdr.Add("Cookie", c.String())
	}
	clientConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("dial /ws/client: %v", err)
	}
	defer clientConn.CloseNow()

	registered := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		env.rt.mu.RLock()
		n := len(env.rt.clients)
		env.rt.mu.RUnlock()
		if n == 1 {
			registered = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !registered {
		t.Fatalf("timed out waiting for online client registration in router")
	}

	sendGroupEvent(protocol.TaskGroupSummary{
		ID:          "tg-online-1",
		MachineID:   machineID,
		MachineName: "TaskGroupBox",
		ProjectName: "ACtrls",
		Title:       "While client online",
		Status:      "pending_approval",
		Notify:      true,
	})
	_, rawClientFrame, err := clientConn.Read(ctx)
	if err != nil {
		t.Fatalf("read client frame: %v", err)
	}
	var gotFrame protocol.WireFrame
	if err := json.Unmarshal(rawClientFrame, &gotFrame); err != nil {
		t.Fatalf("unmarshal client frame: %v", err)
	}
	if gotFrame.Action != protocol.EventTaskGroupUpdated {
		t.Fatalf("expected relayed %s, got %+v", protocol.EventTaskGroupUpdated, gotFrame)
	}
	time.Sleep(150 * time.Millisecond)
	if got := env.pushHits.Load(); got != 3 {
		t.Fatalf("expected offline push suppressed while client online, got %d hits", got)
	}
}

func TestIsKnownActionCoversCLIAccountRPCs(t *testing.T) {
	allowed := []string{
		protocol.ActionListCLIAccounts,
		protocol.ActionGetCLILoginStatus,
		protocol.ActionStartCLILogin,
		protocol.ActionSubmitCLILoginCode,
		protocol.ActionCancelCLILogin,
		protocol.ActionSwitchCLIAccount,
		protocol.ActionRefreshCLIAccount,
		protocol.ActionUpdateCLIAccount,
		protocol.ActionDeleteCLIAccount,
	}
	for _, action := range allowed {
		if !isKnownAction(action) {
			t.Fatalf("expected Hub relay isKnownAction(%q) == true", action)
		}
	}

	// Events and unknown actions must not be accepted as RPC actions.
	disallowed := []string{
		protocol.EventCLIAccountUpdated,
		protocol.EventCLILoginUpdated,
		"unknown_cli_account_action",
	}
	for _, action := range disallowed {
		if isKnownAction(action) {
			t.Fatalf("expected Hub relay isKnownAction(%q) == false", action)
		}
	}
}

func TestIsKnownActionCoversCoworkerRPCs(t *testing.T) {
	allowed := []string{
		// Read RPCs (4)
		protocol.ActionListCoworkers,
		protocol.ActionGetCoworker,
		protocol.ActionListWorkrooms,
		protocol.ActionGetWorkroom,
		// Signed Write RPCs (16)
		protocol.ActionCreateCoworker,
		protocol.ActionUpdateCoworker,
		protocol.ActionDeleteCoworker,
		protocol.ActionTrustCoworker,
		protocol.ActionAIDraftCoworker,
		protocol.ActionCancelCoworkerDraft,
		protocol.ActionDismissCoworkerDraft,
		protocol.ActionCreateWorkroom,
		protocol.ActionUpdateWorkroom,
		protocol.ActionPostWorkroomMessage,
		protocol.ActionPauseWorkroom,
		protocol.ActionResumeWorkroom,
		protocol.ActionAcknowledgeWorkroom,
		protocol.ActionArchiveWorkroom,
		protocol.ActionUnarchiveWorkroom,
		protocol.ActionInviteWorkroomMember,
		protocol.ActionRemoveWorkroomMember,
		protocol.ActionSetWorkroomLead,
		protocol.ActionRefreshWorkroomMember,
		protocol.ActionAbortWorkroomMember,
	}
	if len(allowed) != 24 {
		t.Fatalf("expected 24 coworker actions, got %d", len(allowed))
	}
	for _, action := range allowed {
		if !isKnownAction(action) {
			t.Fatalf("expected Hub relay isKnownAction(%q) == true", action)
		}
	}

	disallowed := []string{
		protocol.EventCoworkerRosterUpdated,
		protocol.EventCoworkerDraftJobUpdated,
		protocol.EventWorkroomUpdated,
		protocol.EventWorkroomMessage,
		protocol.EventWorkroomMemberStatus,
		protocol.EventWorkroomNeedsAttention,
		"unknown_coworker_action",
	}
	for _, action := range disallowed {
		if isKnownAction(action) {
			t.Fatalf("expected Hub relay isKnownAction(%q) == false", action)
		}
	}
}

func TestRPCTimeoutForAction(t *testing.T) {
	if got := rpcTimeoutForAction(protocol.ActionAIDraftCoworker); got != aiDraftCoworkerRPCTimeout || got < 120*time.Second {
		t.Fatalf("expected ActionAIDraftCoworker timeout >= 120s, got %v", got)
	}
	if got := rpcTimeoutForAction(protocol.ActionRefreshCLIAccount); got != refreshAccountRPCTimeout || got < 60*time.Second {
		t.Fatalf("expected ActionRefreshCLIAccount timeout >= 60s, got %v", got)
	}
	if got := rpcTimeoutForAction(protocol.ActionSelfUpdate); got != selfUpdateRPCTimeout || got < 6*time.Minute {
		t.Fatalf("expected ActionSelfUpdate timeout >= 6m, got %v", got)
	}
	if got := rpcTimeoutForAction(protocol.ActionListCoworkers); got != rpcTimeout {
		t.Fatalf("expected default rpcTimeout %v, got %v", rpcTimeout, got)
	}
}

func TestWorkroomNeedsAttentionOfflinePushAndSilentWhenOnline(t *testing.T) {
	env := newTestHubEnv(t)
	cookies := env.loginOwner(t)
	machineID, _, mPriv := env.enrollMachine(t, cookies, "coworker-box")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	agentConn, err := dialAndAuthAgent(t, ctx, env.srv.URL, machineID, mPriv)
	if err != nil {
		t.Fatalf("dialAndAuthAgent: %v", err)
	}
	defer agentConn.CloseNow()

	sendAttention := func(ev protocol.WorkroomNeedsAttentionEvent) {
		t.Helper()
		payload, _ := json.Marshal(ev)
		frameBytes, _ := json.Marshal(protocol.WireFrame{
			Type:      protocol.FrameTypeEvent,
			Action:    protocol.EventWorkroomNeedsAttention,
			MachineID: machineID,
			Payload:   payload,
		})
		if err := agentConn.Write(ctx, websocket.MessageText, frameBytes); err != nil {
			t.Fatalf("write workroom.needs_attention event: %v", err)
		}
	}

	// 1. Offline client + Notify=true -> triggers push notification.
	sendAttention(protocol.WorkroomNeedsAttentionEvent{
		MachineID:   machineID,
		MachineName: "coworker-box",
		RoomID:      "rm-1",
		Title:       "Workroom needs decision",
		Body:        "@owner please approve API shape",
		Notify:      true,
	})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && env.pushHits.Load() < 1 {
		time.Sleep(20 * time.Millisecond)
	}
	if got := env.pushHits.Load(); got != 1 {
		t.Fatalf("expected 1 offline push for workroom.needs_attention, got %d", got)
	}

	// 2. Offline client + Notify=false -> suppressed.
	sendAttention(protocol.WorkroomNeedsAttentionEvent{
		MachineID:   machineID,
		MachineName: "coworker-box",
		RoomID:      "rm-1",
		Title:       "Silent update",
		Body:        "Should not push",
		Notify:      false,
	})
	time.Sleep(150 * time.Millisecond)
	if got := env.pushHits.Load(); got != 1 {
		t.Fatalf("expected Notify=false to suppress push, got %d hits", got)
	}

	// 3. Connect an authenticated client WS -> event relayed to client, offline push suppressed.
	clientWSURL := "ws" + strings.TrimPrefix(env.srv.URL, "http") + "/ws/client"
	header := http.Header{}
	for _, c := range cookies {
		header.Add("Cookie", c.Name+"="+c.Value)
	}
	clientConn, _, err := websocket.Dial(ctx, clientWSURL, &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatalf("dial /ws/client: %v", err)
	}
	defer clientConn.CloseNow()

	regDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(regDeadline) {
		env.rt.mu.RLock()
		n := len(env.rt.clients)
		env.rt.mu.RUnlock()
		if n == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	sendAttention(protocol.WorkroomNeedsAttentionEvent{
		MachineID:   machineID,
		MachineName: "coworker-box",
		RoomID:      "rm-1",
		Title:       "While client online",
		Body:        "@owner check live UI",
		Notify:      true,
	})
	_, rawClientFrame, err := clientConn.Read(ctx)
	if err != nil {
		t.Fatalf("read client frame: %v", err)
	}
	var gotFrame protocol.WireFrame
	if err := json.Unmarshal(rawClientFrame, &gotFrame); err != nil {
		t.Fatalf("unmarshal client frame: %v", err)
	}
	if gotFrame.Action != protocol.EventWorkroomNeedsAttention {
		t.Fatalf("expected relayed %s, got %+v", protocol.EventWorkroomNeedsAttention, gotFrame)
	}
	time.Sleep(150 * time.Millisecond)
	if got := env.pushHits.Load(); got != 1 {
		t.Fatalf("expected offline push suppressed while client online, got %d hits", got)
	}
}
