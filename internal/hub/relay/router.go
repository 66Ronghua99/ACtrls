package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/66Ronghua99/Hydra/internal/crypto"
	"github.com/66Ronghua99/Hydra/internal/hub/auth"
	"github.com/66Ronghua99/Hydra/internal/hub/notify"
	"github.com/66Ronghua99/Hydra/internal/hub/store"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	"github.com/google/uuid"
)

const (
	agentPreAuthReadLimit = 4096
	agentReadLimit        = 16 << 20
	clientReadLimit       = 64 << 10
	maxRPCBodyBytes       = 12 << 20
	maxEnrollBodyBytes    = 8192
	maxMachineMetaLen     = 128
	wsHandshakeTimeout    = 10 * time.Second
	wsPingInterval        = 25 * time.Second
	wsPingTimeout         = 20 * time.Second
	agentWriteTimeout         = 20 * time.Second
	rpcTimeout                = 20 * time.Second
	refreshAccountRPCTimeout  = 65 * time.Second
	aiDraftCoworkerRPCTimeout = 125 * time.Second
	selfUpdateRPCTimeout      = 6*time.Minute + 15*time.Second
	streamSessionTimeout      = 8 * time.Second
	notifyTimeout         = 15 * time.Second
	clientSendBuffer      = 64
	clientWriteTimeout    = 5 * time.Second
)

var (
	errMachineDisconnected = errors.New("machine disconnected")
	// ErrMachineOffline indicates the target machine is not currently connected to the Hub.
	ErrMachineOffline = errors.New("machine is offline")
)

// MachineRuntimeMeta holds ephemeral in-memory runtime metadata reported by
// an online agent-server during WebSocket handshake (never persisted to Hub DB).
type MachineRuntimeMeta struct {
	MachineID string
	Name      string
	Online    bool
	Mode      string
	Version   string
	Channel   string
	Commit    string
	OS        string
	Arch      string
}

type machineConn struct {
	id           string
	name         string
	osName       string
	arch         string
	mode         string
	version      string
	channel      string
	commit       string
	conn         *websocket.Conn
	connCtx      context.Context
	writeTimeout time.Duration
	writeMu      sync.Mutex
	pendMu       sync.Mutex
	pending      map[string]chan protocol.WireFrame
	closed       chan struct{}
	closeOnce    sync.Once
}

func (mc *machineConn) markClosed() {
	mc.closeOnce.Do(func() {
		close(mc.closed)
	})
}

func (mc *machineConn) isClosed() bool {
	select {
	case <-mc.closed:
		return true
	default:
		return false
	}
}

func (mc *machineConn) sendFrame(frame protocol.WireFrame) error {
	b, err := marshalNoEscape(frame)
	if err != nil {
		return err
	}
	baseCtx := mc.connCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	wt := mc.writeTimeout
	if wt <= 0 {
		wt = agentWriteTimeout
	}
	mc.writeMu.Lock()
	defer mc.writeMu.Unlock()
	if mc.isClosed() {
		return errors.New("machine connection closed")
	}
	wctx, cancel := context.WithTimeout(baseCtx, wt)
	defer cancel()
	return mc.conn.Write(wctx, websocket.MessageText, b)
}

func (mc *machineConn) callRPC(ctx context.Context, action string, payload json.RawMessage) (protocol.WireFrame, error) {
	if err := ctx.Err(); err != nil {
		return protocol.WireFrame{}, err
	}
	select {
	case <-mc.closed:
		return protocol.WireFrame{}, errMachineDisconnected
	default:
	}

	reqID := uuid.NewString()
	ch := make(chan protocol.WireFrame, 1)
	mc.pendMu.Lock()
	mc.pending[reqID] = ch
	mc.pendMu.Unlock()
	defer func() {
		mc.pendMu.Lock()
		delete(mc.pending, reqID)
		mc.pendMu.Unlock()
	}()

	err := mc.sendFrame(protocol.WireFrame{
		Type:      protocol.FrameTypeRPCRequest,
		ID:        reqID,
		Action:    action,
		MachineID: mc.id,
		Payload:   payload,
	})
	if err != nil {
		select {
		case <-mc.closed:
			return protocol.WireFrame{}, errMachineDisconnected
		default:
			return protocol.WireFrame{}, err
		}
	}

	select {
	case resp := <-ch:
		return resp, nil
	case <-mc.closed:
		return protocol.WireFrame{}, errMachineDisconnected
	case <-ctx.Done():
		return protocol.WireFrame{}, ctx.Err()
	}
}

type clientConn struct {
	id       string
	deviceID string
	conn     *websocket.Conn
	send     chan []byte
	closed   chan struct{}
	once     sync.Once
}

func (cc *clientConn) close() {
	cc.once.Do(func() {
		close(cc.closed)
		_ = cc.conn.CloseNow()
	})
}

func (cc *clientConn) enqueue(msg []byte) bool {
	select {
	case <-cc.closed:
		return false
	default:
	}
	select {
	case cc.send <- msg:
		return true
	case <-cc.closed:
		return false
	default:
		// Slow or dead client: disconnect without blocking other clients.
		cc.close()
		return false
	}
}

type Router struct {
	store         *store.Store
	auth          *auth.Service
	notifier      *notify.Dispatcher
	publicBaseURL string

	mu                 sync.RWMutex
	machines           map[string]*machineConn
	clients            map[string]*clientConn
	onMachineConnected func(MachineRuntimeMeta)

	// Optional test timing overrides (zero means package defaults).
	wsPingIntervalOverride    time.Duration
	wsPingTimeoutOverride     time.Duration
	agentWriteTimeoutOverride time.Duration
}

func (rt *Router) effectiveWSPingInterval() time.Duration {
	if rt.wsPingIntervalOverride > 0 {
		return rt.wsPingIntervalOverride
	}
	return wsPingInterval
}

func (rt *Router) effectiveWSPingTimeout() time.Duration {
	if rt.wsPingTimeoutOverride > 0 {
		return rt.wsPingTimeoutOverride
	}
	return wsPingTimeout
}

func (rt *Router) effectiveAgentWriteTimeout() time.Duration {
	if rt.agentWriteTimeoutOverride > 0 {
		return rt.agentWriteTimeoutOverride
	}
	return agentWriteTimeout
}

func NewRouter(st *store.Store, authSvc *auth.Service, disp *notify.Dispatcher, publicBaseURL string) *Router {
	rt := &Router{
		store:         st,
		auth:          authSvc,
		notifier:      disp,
		publicBaseURL: strings.TrimRight(publicBaseURL, "/"),
		machines:      make(map[string]*machineConn),
		clients:       make(map[string]*clientConn),
	}
	if authSvc != nil {
		authSvc.SetOnDeviceRevoked(rt.DisconnectDevice)
	}
	return rt
}

// DisconnectDevice immediately closes and unregisters all active /ws/client
// connections for deviceID (or all active clients when deviceID is empty).
func (rt *Router) DisconnectDevice(deviceID string) {
	rt.mu.Lock()
	var toClose []*clientConn
	for id, cc := range rt.clients {
		if deviceID == "" || cc.deviceID == deviceID {
			toClose = append(toClose, cc)
			delete(rt.clients, id)
		}
	}
	rt.mu.Unlock()
	for _, cc := range toClose {
		cc.close()
	}
}

func (rt *Router) RegisterRoutes(mux *http.ServeMux) {
	mux.Handle("POST /api/machines/pairing-token", rt.auth.RequireAuth(http.HandlerFunc(rt.handleCreatePairingToken)))
	mux.HandleFunc("POST /api/machines/enroll", rt.handleEnroll)
	mux.Handle("GET /api/machines", rt.auth.RequireAuth(http.HandlerFunc(rt.handleListMachines)))
	mux.Handle("DELETE /api/machines/{id}", rt.auth.RequireAuth(http.HandlerFunc(rt.handleRevokeMachine)))
	mux.Handle("GET /api/machines/sessions/stream", rt.auth.RequireAuth(http.HandlerFunc(rt.handleStreamSessions)))
	mux.Handle("POST /api/machines/{id}/rpc", rt.auth.RequireAuth(http.HandlerFunc(rt.handleMachineRPC)))
	mux.HandleFunc("GET /ws/agent", rt.handleAgentWS)
	mux.Handle("GET /ws/client", rt.auth.RequireAuth(http.HandlerFunc(rt.handleClientWS)))
}

func (rt *Router) handleCreatePairingToken(w http.ResponseWriter, r *http.Request) {
	owner, err := rt.store.GetOwner()
	if err != nil {
		writeRelayError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if owner == nil {
		writeRelayError(w, http.StatusServiceUnavailable, "hub not initialized")
		return
	}
	pub, err := crypto.DecodePublicKey(owner.OwnerPubKey)
	if err != nil {
		writeRelayError(w, http.StatusInternalServerError, "invalid owner pubkey")
		return
	}
	token, err := crypto.RandomToken("actrl_pair_", 24)
	if err != nil {
		writeRelayError(w, http.StatusInternalServerError, "internal error")
		return
	}
	expiresAt := time.Now().Add(10 * time.Minute).Unix()
	if err := rt.store.CreatePairingToken(crypto.HashToken(token), expiresAt); err != nil {
		writeRelayError(w, http.StatusInternalServerError, "internal error")
		return
	}
	fp := crypto.PublicKeyFingerprint(pub)
	cmd := fmt.Sprintf("agent-server enroll --hub %s --token %s --owner-pubkey %s", rt.publicBaseURL, token, fp)
	writeRelayJSON(w, http.StatusOK, map[string]any{
		"token":             token,
		"expires_at":        expiresAt,
		"owner_fingerprint": fp,
		"enroll_command":    cmd,
	})
}

type enrollRequest struct {
	Token         string `json:"token"`
	Name          string `json:"name"`
	OS            string `json:"os"`
	MachinePubKey string `json:"machine_pubkey"`
}

func (rt *Router) handleEnroll(w http.ResponseWriter, r *http.Request) {
	ip := auth.ClientIP(r)
	if !rt.auth.LimitPublicIP(ip) {
		writeRelayError(w, http.StatusTooManyRequests, "rate limited")
		return
	}
	var req enrollRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxEnrollBodyBytes)).Decode(&req); err != nil {
		rt.auth.RecordPublicFailure(ip)
		writeRelayError(w, http.StatusBadRequest, "invalid body")
		return
	}
	name := truncateString(strings.TrimSpace(req.Name), maxMachineMetaLen)
	osName := truncateString(strings.TrimSpace(req.OS), maxMachineMetaLen)
	if _, err := crypto.DecodePublicKey(req.MachinePubKey); err != nil || name == "" || req.Token == "" {
		rt.auth.RecordPublicFailure(ip)
		writeRelayError(w, http.StatusBadRequest, "invalid enroll payload")
		return
	}
	ok, err := rt.store.ConsumePairingToken(crypto.HashToken(req.Token), time.Now().Unix())
	if err != nil {
		writeRelayError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !ok {
		rt.auth.RecordPublicFailure(ip)
		writeRelayError(w, http.StatusUnauthorized, "invalid or expired pairing token")
		return
	}
	owner, err := rt.store.GetOwner()
	if err != nil {
		writeRelayError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if owner == nil {
		writeRelayError(w, http.StatusServiceUnavailable, "hub not initialized")
		return
	}
	machineID := "m_" + uuid.NewString()[:12]
	if err := rt.store.RegisterMachine(store.MachineRecord{
		ID:         machineID,
		Name:       name,
		OS:         osName,
		PubKey:     req.MachinePubKey,
		LastSeenAt: time.Now().Unix(),
	}); err != nil {
		writeRelayError(w, http.StatusInternalServerError, "failed to register machine")
		return
	}
	_ = rt.store.AppendAudit("machine:"+machineID, "machine_enrolled", "name="+name, ip)
	writeRelayJSON(w, http.StatusOK, map[string]any{
		"machine_id":   machineID,
		"owner_pubkey": owner.OwnerPubKey,
	})
}

// SetOnMachineConnected registers an optional callback invoked after an agent
// completes Ed25519 handshake and is registered online. Invoked outside rt.mu.
func (rt *Router) SetOnMachineConnected(fn func(MachineRuntimeMeta)) {
	rt.mu.Lock()
	rt.onMachineConnected = fn
	rt.mu.Unlock()
}

// ListMachineRuntimeMeta returns a thread-safe snapshot of in-memory runtime
// metadata for all currently connected machines, keyed by machine_id.
func (rt *Router) ListMachineRuntimeMeta() map[string]MachineRuntimeMeta {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	out := make(map[string]MachineRuntimeMeta, len(rt.machines))
	for id, mc := range rt.machines {
		out[id] = MachineRuntimeMeta{
			MachineID: mc.id,
			Name:      mc.name,
			Online:    true,
			Mode:      mc.mode,
			Version:   mc.version,
			Channel:   mc.channel,
			Commit:    mc.commit,
			OS:        mc.osName,
			Arch:      mc.arch,
		}
	}
	return out
}

// CallMachineRPC dispatches a single RPC request to a currently connected machine
// over its outbound agent WebSocket tunnel and waits for the response frame.
func (rt *Router) CallMachineRPC(ctx context.Context, machineID, action string, payload json.RawMessage) (protocol.WireFrame, error) {
	id := strings.TrimSpace(machineID)
	if id == "" {
		return protocol.WireFrame{}, ErrMachineOffline
	}
	if strings.TrimSpace(action) == "" {
		return protocol.WireFrame{}, fmt.Errorf("rpc action must not be empty")
	}
	rt.mu.RLock()
	mc, ok := rt.machines[id]
	rt.mu.RUnlock()
	if !ok || mc == nil {
		return protocol.WireFrame{}, ErrMachineOffline
	}
	return mc.callRPC(ctx, action, payload)
}

func (rt *Router) handleListMachines(w http.ResponseWriter, r *http.Request) {
	recs, err := rt.store.ListMachines()
	if err != nil {
		writeRelayError(w, http.StatusInternalServerError, "failed to list machines")
		return
	}
	rt.mu.RLock()
	out := make([]protocol.MachineInfo, 0, len(recs))
	for _, m := range recs {
		mc, online := rt.machines[m.ID]
		info := protocol.MachineInfo{
			ID:         m.ID,
			Name:       m.Name,
			OS:         m.OS,
			Online:     online,
			LastSeenAt: m.LastSeenAt,
		}
		if online && mc != nil {
			if mc.osName != "" {
				info.OS = mc.osName
			}
			info.Arch = mc.arch
			info.Mode = mc.mode
			info.Version = mc.version
			info.Channel = mc.channel
			info.Commit = mc.commit
		}
		out = append(out, info)
	}
	rt.mu.RUnlock()
	writeRelayJSON(w, http.StatusOK, map[string]any{"machines": out})
}

func (rt *Router) handleRevokeMachine(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeRelayError(w, http.StatusBadRequest, "missing machine id")
		return
	}
	if err := rt.store.RevokeMachine(id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeRelayError(w, http.StatusNotFound, "machine not found")
			return
		}
		writeRelayError(w, http.StatusInternalServerError, "failed to revoke machine")
		return
	}

	var prev *machineConn
	rt.mu.Lock()
	if mc, ok := rt.machines[id]; ok {
		prev = mc
		delete(rt.machines, id)
	}
	rt.mu.Unlock()
	if prev != nil {
		prev.markClosed()
		go func(c *websocket.Conn) {
			_ = c.Close(websocket.StatusPolicyViolation, "machine revoked")
		}(prev.conn)
		rt.broadcastMachineStatus(id, false)
	}

	_ = rt.store.AppendAudit("owner", "machine_revoked", "machine_id="+id, auth.ClientIP(r))
	writeRelayJSON(w, http.StatusOK, map[string]any{"revoked": id})
}

type rpcHTTPRequest struct {
	Action  string          `json:"action"`
	Payload json.RawMessage `json:"payload"`
}

func (rt *Router) handleMachineRPC(w http.ResponseWriter, r *http.Request) {
	machineID := strings.TrimSpace(r.PathValue("id"))
	if machineID == "" {
		writeRelayJSON(w, http.StatusBadRequest, protocol.WireFrame{
			Type:  protocol.FrameTypeRPCResponse,
			Error: &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "missing machine id"},
		})
		return
	}
	var req rpcHTTPRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRPCBodyBytes)).Decode(&req); err != nil {
		writeRelayJSON(w, http.StatusBadRequest, protocol.WireFrame{
			Type:  protocol.FrameTypeRPCResponse,
			Error: &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid rpc body"},
		})
		return
	}
	if !isKnownAction(req.Action) {
		writeRelayJSON(w, http.StatusBadRequest, protocol.WireFrame{
			Type:  protocol.FrameTypeRPCResponse,
			Error: &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "unknown or empty rpc action"},
		})
		return
	}
	if protocol.IsControlWriteAction(req.Action) {
		var env protocol.SignedWriteEnvelope
		if err := json.Unmarshal(req.Payload, &env); err != nil ||
			env.MachineID != machineID ||
			env.Action != req.Action ||
			strings.TrimSpace(env.OwnerSig) == "" ||
			strings.TrimSpace(env.ReqID) == "" ||
			strings.TrimSpace(env.Nonce) == "" ||
			env.IssuedAt == 0 {
			writeRelayJSON(w, http.StatusBadRequest, protocol.WireFrame{
				Type:  protocol.FrameTypeRPCResponse,
				Error: &protocol.RPCError{Code: protocol.ErrInvalidSignature, Message: "control write action requires valid signed envelope"},
			})
			return
		}
	}

	rt.mu.RLock()
	mc, ok := rt.machines[machineID]
	rt.mu.RUnlock()
	if !ok {
		writeRelayJSON(w, http.StatusServiceUnavailable, protocol.WireFrame{
			Type:  protocol.FrameTypeRPCResponse,
			Error: &protocol.RPCError{Code: protocol.ErrMachineOffline, Message: "machine is offline"},
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), rpcTimeoutForAction(req.Action))
	defer cancel()
	// Forward req.Payload bytes verbatim without re-marshaling SignedWriteEnvelope.
	resp, err := mc.callRPC(ctx, req.Action, req.Payload)
	if err != nil {
		if errors.Is(err, errMachineDisconnected) {
			writeRelayJSON(w, http.StatusServiceUnavailable, protocol.WireFrame{
				Type:  protocol.FrameTypeRPCResponse,
				Error: &protocol.RPCError{Code: protocol.ErrMachineOffline, Message: err.Error()},
			})
			return
		}
		writeRelayJSON(w, http.StatusGatewayTimeout, protocol.WireFrame{
			Type:  protocol.FrameTypeRPCResponse,
			Error: &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()},
		})
		return
	}
	writeRelayJSON(w, http.StatusOK, resp)
}

func (rt *Router) handleStreamSessions(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeRelayError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	rt.mu.RLock()
	conns := make([]*machineConn, 0, len(rt.machines))
	for _, mc := range rt.machines {
		conns = append(conns, mc)
	}
	rt.mu.RUnlock()

	var writeMu sync.Mutex
	var wg sync.WaitGroup
	for _, mc := range conns {
		wg.Add(1)
		go func(m *machineConn) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(r.Context(), streamSessionTimeout)
			defer cancel()
			resp, err := m.callRPC(ctx, protocol.ActionListSessions, json.RawMessage(`{}`))
			line := map[string]any{"machine_id": m.id}
			if err != nil {
				line["error"] = err.Error()
			} else if resp.Error != nil {
				line["error"] = resp.Error.Message
			} else if len(bytes.TrimSpace(resp.Payload)) > 0 {
				line["data"] = resp.Payload
			} else {
				line["data"] = json.RawMessage("null")
			}
			b, marshalErr := marshalNoEscape(line)
			if marshalErr != nil {
				return
			}
			writeMu.Lock()
			_, _ = w.Write(append(b, '\n'))
			flusher.Flush()
			writeMu.Unlock()
		}(mc)
	}
	wg.Wait()
}

func (rt *Router) handleAgentWS(w http.ResponseWriter, r *http.Request) {
	ip := auth.ClientIP(r)
	if !rt.auth.LimitPublicIP(ip) {
		writeRelayError(w, http.StatusTooManyRequests, "rate limited")
		return
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		CompressionMode: websocket.CompressionNoContextTakeover,
	})
	if err != nil {
		return
	}
	conn.SetReadLimit(agentPreAuthReadLimit)
	defer func() { _ = conn.CloseNow() }()

	// 1. Ed25519 Challenge-Response Authentication
	nonce, err := crypto.RandomToken("", 32)
	if err != nil {
		return
	}
	ts := time.Now().Unix()
	chalPayload, err := json.Marshal(protocol.AuthChallenge{Nonce: nonce, Timestamp: ts})
	if err != nil {
		return
	}
	chalBytes, err := json.Marshal(protocol.WireFrame{Type: protocol.FrameTypeAuthChallenge, Payload: chalPayload})
	if err != nil {
		return
	}
	hsCtx, hsCancel := context.WithTimeout(r.Context(), wsHandshakeTimeout)
	defer hsCancel()
	if err := conn.Write(hsCtx, websocket.MessageText, chalBytes); err != nil {
		return
	}
	_, msg, err := conn.Read(hsCtx)
	if err != nil {
		rt.auth.RecordPublicFailure(ip)
		return
	}
	var respFrame protocol.WireFrame
	if err := json.Unmarshal(msg, &respFrame); err != nil || respFrame.Type != protocol.FrameTypeAuthResponse {
		rt.auth.RecordPublicFailure(ip)
		_ = conn.Close(websocket.StatusPolicyViolation, "invalid auth response")
		return
	}
	var ar protocol.AuthResponse
	if err := json.Unmarshal(respFrame.Payload, &ar); err != nil || ar.MachineID == "" || ar.Nonce != nonce || ar.Timestamp != ts {
		rt.auth.RecordPublicFailure(ip)
		_ = conn.Close(websocket.StatusPolicyViolation, "invalid auth challenge payload")
		return
	}
	rec, err := rt.store.GetMachine(ar.MachineID)
	if err != nil || rec == nil || rec.Revoked {
		rt.auth.RecordPublicFailure(ip)
		_ = conn.Close(websocket.StatusPolicyViolation, "unknown or revoked machine")
		return
	}
	pub, err := crypto.DecodePublicKey(rec.PubKey)
	if err != nil || !crypto.VerifyBytes(pub, crypto.ChallengeMessage(ar.MachineID, nonce, ts), ar.Signature) {
		rt.auth.RecordPublicFailure(ip)
		_ = conn.Close(websocket.StatusPolicyViolation, "invalid signature")
		return
	}
	conn.SetReadLimit(agentReadLimit)
	okBytes, err := json.Marshal(protocol.WireFrame{Type: protocol.FrameTypeAuthOK, MachineID: rec.ID})
	if err != nil {
		return
	}

	connCtx, connCancel := context.WithCancel(r.Context())
	defer connCancel()

	mode := strings.TrimSpace(ar.Mode)
	if mode != "control" && mode != "readonly" {
		mode = ""
	}
	mc := &machineConn{
		id:           rec.ID,
		name:         rec.Name,
		osName:       truncateString(strings.TrimSpace(ar.OS), maxMachineMetaLen),
		arch:         truncateString(strings.TrimSpace(ar.Arch), maxMachineMetaLen),
		mode:         mode,
		version:      truncateString(strings.TrimSpace(ar.Version), maxMachineMetaLen),
		channel:      truncateString(strings.TrimSpace(ar.Channel), maxMachineMetaLen),
		commit:       truncateString(strings.TrimSpace(ar.Commit), maxMachineMetaLen),
		conn:         conn,
		connCtx:      connCtx,
		writeTimeout: rt.effectiveAgentWriteTimeout(),
		pending:      make(map[string]chan protocol.WireFrame),
		closed:       make(chan struct{}),
	}

	// Register mc and verify non-revoked status BEFORE sending FrameTypeAuthOK so that:
	// 1) Any RPC/stream fired immediately after the agent receives auth_ok sees mc online.
	// 2) Holding mc.writeMu across registration + auth_ok guarantees auth_ok is strictly the
	//    first frame written on the wire even if a concurrent RPC arrives immediately.
	// 3) Revoked machines never receive auth_ok while preserving revoke-vs-connect race safety.
	var prev *machineConn
	mc.writeMu.Lock()
	rt.mu.Lock()
	if existing, exists := rt.machines[rec.ID]; exists {
		prev = existing
	}
	rt.machines[rec.ID] = mc
	rt.mu.Unlock()

	if err := rt.store.TouchMachine(rec.ID, time.Now().Unix()); err != nil {
		mc.markClosed()
		rt.mu.Lock()
		if cur, ok := rt.machines[rec.ID]; ok && cur == mc {
			delete(rt.machines, rec.ID)
		}
		rt.mu.Unlock()
		mc.writeMu.Unlock()
		if prev != nil {
			prev.markClosed()
			go func(c *websocket.Conn) {
				_ = c.Close(websocket.StatusPolicyViolation, "machine revoked")
			}(prev.conn)
		}
		_ = conn.Close(websocket.StatusPolicyViolation, "machine revoked")
		return
	}

	writeErr := conn.Write(hsCtx, websocket.MessageText, okBytes)
	if writeErr != nil {
		mc.markClosed()
		rt.mu.Lock()
		if cur, ok := rt.machines[rec.ID]; ok && cur == mc {
			if prev != nil && !prev.isClosed() {
				rt.machines[rec.ID] = prev
			} else {
				delete(rt.machines, rec.ID)
			}
		}
		rt.mu.Unlock()
		mc.writeMu.Unlock()
		return
	}
	mc.writeMu.Unlock()
	if prev != nil {
		prev.markClosed()
		go func(c *websocket.Conn) {
			_ = c.Close(websocket.StatusNormalClosure, "replaced by new connection")
		}(prev.conn)
	}
	rt.broadcastMachineStatus(rec.ID, true)
	rt.mu.RLock()
	onConn := rt.onMachineConnected
	rt.mu.RUnlock()
	if onConn != nil {
		onConn(MachineRuntimeMeta{
			MachineID: mc.id,
			Name:      mc.name,
			Online:    true,
			Mode:      mc.mode,
			Version:   mc.version,
			Channel:   mc.channel,
			Commit:    mc.commit,
			OS:        mc.osName,
			Arch:      mc.arch,
		})
	}

	defer func() {
		mc.markClosed()
		connCancel()
		removed := false
		rt.mu.Lock()
		if cur, ok := rt.machines[rec.ID]; ok && cur == mc {
			delete(rt.machines, rec.ID)
			removed = true
		}
		rt.mu.Unlock()
		if removed {
			_ = rt.store.TouchMachine(rec.ID, time.Now().Unix())
			rt.broadcastMachineStatus(rec.ID, false)
		}
	}()

	// 2. Heartbeat goroutine (25s ping, 20s timeout)
	pingStop := make(chan struct{})
	defer close(pingStop)
	go func() {
		ticker := time.NewTicker(rt.effectiveWSPingInterval())
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				pctx, cancel := context.WithTimeout(connCtx, rt.effectiveWSPingTimeout())
				err := conn.Ping(pctx)
				cancel()
				if err != nil {
					_ = conn.CloseNow()
					return
				}
			case <-pingStop:
				return
			case <-connCtx.Done():
				return
			}
		}
	}()

	// 3. Relay read loop
	for {
		_, raw, err := conn.Read(connCtx)
		if err != nil {
			return
		}
		var frame protocol.WireFrame
		if err := json.Unmarshal(raw, &frame); err != nil {
			continue
		}
		frame.MachineID = rec.ID
		switch frame.Type {
		case protocol.FrameTypeRPCResponse:
			mc.pendMu.Lock()
			ch, ok := mc.pending[frame.ID]
			mc.pendMu.Unlock()
			if ok {
				select {
				case ch <- frame:
				default:
				}
			}
		case protocol.FrameTypeEvent:
			rt.handleAgentEvent(frame)
		}
	}
}

func (rt *Router) handleClientWS(w http.ResponseWriter, r *http.Request) {
	deviceID := auth.DeviceIDFromContext(r.Context())
	if deviceID == "" {
		var ok bool
		deviceID, ok = rt.auth.ValidateRequest(r)
		if !ok {
			writeRelayError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
	}

	// Reject malformed Origin headers explicitly; websocket.Accept with
	// InsecureSkipVerify=false and OriginPatterns=nil enforces same-origin
	// CSRF protection for browser clients.
	if origin := r.Header.Get("Origin"); origin != "" {
		if u, err := url.Parse(origin); err != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
			writeRelayError(w, http.StatusForbidden, "origin not allowed")
			return
		}
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		CompressionMode: websocket.CompressionNoContextTakeover,
	})
	if err != nil {
		return
	}
	conn.SetReadLimit(clientReadLimit)

	cc := &clientConn{
		id:       uuid.NewString(),
		deviceID: deviceID,
		conn:     conn,
		send:     make(chan []byte, clientSendBuffer),
		closed:   make(chan struct{}),
	}

	rt.mu.Lock()
	rt.clients[cc.id] = cc
	rt.mu.Unlock()

	if active, err := rt.store.IsDeviceActive(deviceID); err != nil || !active {
		rt.mu.Lock()
		delete(rt.clients, cc.id)
		rt.mu.Unlock()
		cc.close()
		return
	}

	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		ticker := time.NewTicker(rt.effectiveWSPingInterval())
		defer ticker.Stop()
		for {
			select {
			case msg := <-cc.send:
				wctx, cancel := context.WithTimeout(r.Context(), clientWriteTimeout)
				err := conn.Write(wctx, websocket.MessageText, msg)
				cancel()
				if err != nil {
					cc.close()
					return
				}
			case <-ticker.C:
				pctx, cancel := context.WithTimeout(r.Context(), rt.effectiveWSPingTimeout())
				err := conn.Ping(pctx)
				cancel()
				if err != nil {
					cc.close()
					return
				}
			case <-cc.closed:
				return
			case <-r.Context().Done():
				cc.close()
				return
			}
		}
	}()

	defer func() {
		rt.mu.Lock()
		delete(rt.clients, cc.id)
		rt.mu.Unlock()
		cc.close()
		<-writerDone
	}()

	for {
		if _, _, err := conn.Read(r.Context()); err != nil {
			return
		}
	}
}

func (rt *Router) handleAgentEvent(frame protocol.WireFrame) {
	if frame.Action == "machine.status" {
		var st struct {
			Mode string `json:"mode"`
		}
		if json.Unmarshal(frame.Payload, &st) == nil {
			mode := strings.TrimSpace(st.Mode)
			if mode == "control" || mode == "readonly" {
				rt.mu.Lock()
				if mc, ok := rt.machines[frame.MachineID]; ok {
					mc.mode = mode
				}
				rt.mu.Unlock()
			}
		}
	}
	onlineClients := rt.broadcastToClients(frame)
	if onlineClients > 0 || rt.notifier == nil {
		return
	}
	switch frame.Action {
	case "session.turn_completed":
		var ev protocol.TurnCompletedEvent
		if json.Unmarshal(frame.Payload, &ev) == nil && ev.Notify {
			ev.MachineID = frame.MachineID
			title := fmt.Sprintf("[%s · %s] %s", ev.MachineName, ev.AgentType, ev.ProjectName)
			body := ev.Preview
			if body == "" {
				body = ev.Title + " completed"
			}
			clickURL := fmt.Sprintf("%s/m/%s/s/%s", rt.publicBaseURL, url.PathEscape(ev.MachineID), url.PathEscape(ev.SessionID))
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
				defer cancel()
				rt.notifier.Send(ctx, title, body, clickURL)
			}()
		}
	case "session.interaction_requested":
		var ev protocol.InteractionRequestedEvent
		if json.Unmarshal(frame.Payload, &ev) == nil && ev.Notify {
			ev.MachineID = frame.MachineID
			machineLabel := ev.MachineName
			if machineLabel == "" {
				machineLabel = ev.MachineID
			}
			projLabel := ev.ProjectName
			if projLabel == "" {
				projLabel = ev.SessionTitle
			}
			title := fmt.Sprintf("[%s · %s] %s", machineLabel, ev.AgentType, projLabel)
			prefix := "Approval needed: "
			if ev.Kind == "question" {
				prefix = "Question: "
			}
			detail := strings.TrimSpace(ev.Summary)
			if detail == "" {
				detail = strings.TrimSpace(ev.Title)
			}
			if detail == "" && len(ev.Questions) > 0 {
				detail = strings.TrimSpace(ev.Questions[0].Prompt)
			}
			if runes := []rune(detail); len(runes) > 180 {
				detail = string(runes[:180]) + "..."
			}
			body := prefix + detail
			clickURL := fmt.Sprintf("%s/m/%s/s/%s", rt.publicBaseURL, url.PathEscape(ev.MachineID), url.PathEscape(ev.SessionID))
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
				defer cancel()
				rt.notifier.Send(ctx, title, body, clickURL)
			}()
		}
	case protocol.EventTaskAskOpened:
		var ev protocol.TaskAskOpenedEvent
		if json.Unmarshal(frame.Payload, &ev) == nil && ev.Notify {
			machineLabel := ev.MachineName
			if machineLabel == "" {
				machineLabel = frame.MachineID
			}
			title := fmt.Sprintf("[%s · Tasks] Needs You", machineLabel)
			if ev.ProjectName != "" {
				title = fmt.Sprintf("[%s · %s] Needs You", machineLabel, ev.ProjectName)
			}
			detail := strings.TrimSpace(ev.Ask.Prompt)
			if detail == "" {
				detail = strings.TrimSpace(ev.TaskTitle)
			}
			if runes := []rune(detail); len(runes) > 180 {
				detail = string(runes[:180]) + "..."
			}
			clickURL := fmt.Sprintf("%s/#tasks", rt.publicBaseURL)
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
				defer cancel()
				rt.notifier.Send(ctx, title, detail, clickURL)
			}()
		}
	case protocol.EventTaskChainCompleted:
		var ev protocol.TaskChainCompletedEvent
		if json.Unmarshal(frame.Payload, &ev) == nil && ev.Notify {
			machineLabel := ev.MachineName
			if machineLabel == "" {
				machineLabel = frame.MachineID
			}
			title := fmt.Sprintf("[%s · Tasks] %s", machineLabel, ev.Status)
			if ev.ProjectName != "" {
				title = fmt.Sprintf("[%s · %s] Task %s", machineLabel, ev.ProjectName, ev.Status)
			}
			body := strings.TrimSpace(ev.Title)
			if body == "" {
				body = fmt.Sprintf("Task chain %s (%d tasks)", ev.Status, ev.TaskCount)
			}
			if runes := []rune(body); len(runes) > 180 {
				body = string(runes[:180]) + "..."
			}
			clickURL := fmt.Sprintf("%s/#tasks", rt.publicBaseURL)
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
				defer cancel()
				rt.notifier.Send(ctx, title, body, clickURL)
			}()
		}
	case protocol.EventTaskGroupUpdated:
		var ev protocol.TaskGroupSummary
		if json.Unmarshal(frame.Payload, &ev) == nil && ev.Status == "pending_approval" && ev.Notify {
			machineLabel := strings.TrimSpace(ev.MachineName)
			if machineLabel == "" {
				machineLabel = frame.MachineID
			}
			title := fmt.Sprintf("[%s · Tasks] Approval Needed", machineLabel)
			projName := strings.TrimSpace(ev.ProjectName)
			if projName != "" && projName != "Global" {
				title = fmt.Sprintf("[%s · %s] Approval Needed", machineLabel, projName)
			}
			body := strings.TrimSpace(ev.Title)
			if body == "" {
				body = "Task group awaiting approval"
			}
			if runes := []rune(body); len(runes) > 180 {
				body = string(runes[:180]) + "..."
			}
			clickURL := fmt.Sprintf("%s/#tasks", rt.publicBaseURL)
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
				defer cancel()
				rt.notifier.Send(ctx, title, body, clickURL)
			}()
		}
	case protocol.EventWorkroomNeedsAttention:
		var ev protocol.WorkroomNeedsAttentionEvent
		if json.Unmarshal(frame.Payload, &ev) == nil && ev.Notify {
			machineLabel := strings.TrimSpace(ev.MachineName)
			if machineLabel == "" {
				machineLabel = frame.MachineID
			}
			title := strings.TrimSpace(ev.Title)
			if title == "" {
				title = fmt.Sprintf("[%s · Coworkers] Needs Attention", machineLabel)
			} else if machineLabel != "" && !strings.Contains(title, machineLabel) {
				title = fmt.Sprintf("[%s] %s", machineLabel, title)
			}
			body := strings.TrimSpace(ev.Body)
			if body == "" {
				body = "Workroom requires your attention"
			}
			if runes := []rune(body); len(runes) > 180 {
				body = string(runes[:180]) + "..."
			}
			clickURL := fmt.Sprintf("%s/#coworkers", rt.publicBaseURL)
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
				defer cancel()
				rt.notifier.Send(ctx, title, body, clickURL)
			}()
		}
	}
}

func (rt *Router) broadcastMachineStatus(machineID string, online bool) {
	payload, err := json.Marshal(map[string]any{"machine_id": machineID, "online": online})
	if err != nil {
		return
	}
	rt.broadcastToClients(protocol.WireFrame{
		Type:      protocol.FrameTypeEvent,
		Action:    "machine.status",
		MachineID: machineID,
		Payload:   payload,
	})
}

// BroadcastEvent marshals payload and sends a FrameTypeEvent WireFrame to all
// connected /ws/client WebSocket clients.
func (rt *Router) BroadcastEvent(action string, payload any) int {
	var raw json.RawMessage
	switch v := payload.(type) {
	case nil:
		raw = nil
	case json.RawMessage:
		raw = v
	case []byte:
		raw = json.RawMessage(v)
	default:
		b, err := marshalNoEscape(v)
		if err != nil {
			return 0
		}
		raw = b
	}
	return rt.broadcastToClients(protocol.WireFrame{
		Type:    protocol.FrameTypeEvent,
		Action:  action,
		Payload: raw,
	})
}

func (rt *Router) broadcastToClients(frame protocol.WireFrame) int {
	b, err := marshalNoEscape(frame)
	if err != nil {
		return 0
	}

	rt.mu.RLock()
	targets := make([]*clientConn, 0, len(rt.clients))
	for _, cc := range rt.clients {
		targets = append(targets, cc)
	}
	rt.mu.RUnlock()

	delivered := 0
	for _, cc := range targets {
		if cc.enqueue(b) {
			delivered++
		}
	}
	return delivered
}

func isKnownAction(action string) bool {
	switch action {
	case protocol.ActionSendPrompt,
		protocol.ActionCreateSession,
		protocol.ActionAbortSession,
		protocol.ActionTmuxSendKeys,
		protocol.ActionSetMachineMode,
		protocol.ActionSetSessionConfig,
		protocol.ActionRespondInteraction,
		protocol.ActionTakeoverNative,
		protocol.ActionRewindSession,
		protocol.ActionForkSession,
		protocol.ActionCancelQueuedPrompt,
		protocol.ActionInsertQueuedPrompt,
		protocol.ActionListSessions,
		protocol.ActionReadMessages,
		protocol.ActionMarkRead,
		protocol.ActionSetWatch,
		protocol.ActionSetPin,
		protocol.ActionDismissError,
		protocol.ActionGitDiff,
		protocol.ActionCheckpointDiff,
		protocol.ActionFileTree,
		protocol.ActionFileRead,
		protocol.ActionFileSearch,
		protocol.ActionListDirs,
		protocol.ActionTmuxTail,
		protocol.ActionGetCLICatalog,
		protocol.ActionGetSessionLiveState,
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
		protocol.ActionGetMachineNetworkConfig,
		protocol.ActionSetMachineNetworkConfig,
		protocol.ActionListCLIAccounts,
		protocol.ActionGetCLILoginStatus,
		protocol.ActionStartCLILogin,
		protocol.ActionSubmitCLILoginCode,
		protocol.ActionCancelCLILogin,
		protocol.ActionSwitchCLIAccount,
		protocol.ActionRefreshCLIAccount,
		protocol.ActionUpdateCLIAccount,
		protocol.ActionDeleteCLIAccount,
		protocol.ActionListCoworkers,
		protocol.ActionGetCoworker,
		protocol.ActionListWorkrooms,
		protocol.ActionGetWorkroom,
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
		protocol.ActionAbortWorkroomMember:
		return true
	default:
		return false
	}
}

func rpcTimeoutForAction(action string) time.Duration {
	switch action {
	case protocol.ActionSelfUpdate:
		return selfUpdateRPCTimeout
	case protocol.ActionAIDraftCoworker:
		return aiDraftCoworkerRPCTimeout
	case protocol.ActionRefreshCLIAccount:
		return refreshAccountRPCTimeout
	default:
		return rpcTimeout
	}
}

func writeRelayError(w http.ResponseWriter, status int, msg string) {
	writeRelayJSON(w, status, map[string]string{"error": msg})
}

func writeRelayJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func marshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	b := buf.Bytes()
	if len(b) > 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	return b, nil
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
