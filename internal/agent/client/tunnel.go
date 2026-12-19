package client

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/files"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/agent/skillsmgr"
	"github.com/66Ronghua99/Hydra/internal/agent/store"
	"github.com/66Ronghua99/Hydra/internal/agent/taskhub"
	"github.com/66Ronghua99/Hydra/internal/agent/tmux"
	"github.com/66Ronghua99/Hydra/internal/crypto"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	"github.com/66Ronghua99/Hydra/internal/updater"
	"github.com/66Ronghua99/Hydra/internal/version"
	"github.com/coder/websocket"
)

const (
	maxConcurrentRPCs    = 32
	dialTimeout          = 15 * time.Second
	handshakeTimeout     = 10 * time.Second
	writeTimeout         = 20 * time.Second
	rpcTimeout            = 25 * time.Second
	refreshAccountTimeout  = 60 * time.Second
	aiDraftCoworkerTimeout = 120 * time.Second
	selfUpdateRPCTimeout  = 6 * time.Minute
	pingInterval         = 25 * time.Second
	pingTimeout          = 20 * time.Second
	rpcDrainTimeout      = 100 * time.Millisecond
	agentReadLimit       = 16 << 20
	initialBackoff       = time.Second
	maxBackoff           = 30 * time.Second
)

// TmuxController abstracts tmux pane inspection and bounded key injection (implemented by *tmux.Bridge).
type TmuxController interface {
	Available() bool
	ListPanes(ctx context.Context) ([]tmux.PaneInfo, error)
	CaptureTail(ctx context.Context, paneID string, lines int) (string, error)
	SendQuickKey(ctx context.Context, paneID, key string) error
}

// SessionProvider abstracts CLI adapter & native runtime session operations (implemented by watcher.Manager).
type SessionProvider interface {
	ListSessions(ctx context.Context) ([]protocol.SessionSummary, error)
	ReadMessages(ctx context.Context, agentType, sessionID string, beforeSeq int64, limit int) ([]protocol.ContentMessage, error)
	GetCLICatalog(ctx context.Context, agentType, projectPath string) (*protocol.CLICatalog, *protocol.RPCError)
	GetSessionLiveState(ctx context.Context, agentType, sessionID string) (*protocol.SessionLiveState, *protocol.RPCError)
	CheckpointDiff(ctx context.Context, agentType, sessionID string, targetSeq int64) (*protocol.CheckpointDiffResponse, *protocol.RPCError)
	SendPrompt(ctx context.Context, agentType, sessionID, text string, attachments []protocol.PromptAttachment, patch runtime.ConfigPatch) (*protocol.SendPromptResponse, *protocol.RPCError)
	CreateSession(ctx context.Context, agentType, projectPath, text string, attachments []protocol.PromptAttachment, patch runtime.ConfigPatch) (*protocol.SessionSummary, *protocol.RPCError)
	SetSessionConfig(ctx context.Context, agentType, sessionID, projectPath string, patch runtime.ConfigPatch) (*protocol.SessionConfigState, *protocol.RPCError)
	RespondInteraction(ctx context.Context, agentType, sessionID string, resp runtime.InteractionResponse) *protocol.RPCError
	TakeoverNative(ctx context.Context, agentType, sessionID, projectPath string) (*protocol.SessionSummary, *protocol.RPCError)
	RewindSession(ctx context.Context, req protocol.RewindSessionPayload) (*protocol.RewindSessionResponse, *protocol.RPCError)
	ForkSession(ctx context.Context, req protocol.ForkSessionPayload) (*protocol.ForkSessionResponse, *protocol.RPCError)
	AbortSession(ctx context.Context, agentType, sessionID string) *protocol.RPCError
	CancelQueuedPrompt(ctx context.Context, agentType, sessionID, queueID string) (*protocol.QueuedPromptActionResponse, *protocol.RPCError)
	InsertQueuedPrompt(ctx context.Context, agentType, sessionID, queueID string) (*protocol.QueuedPromptActionResponse, *protocol.RPCError)
	PauseAllPromptQueues(ctx context.Context, reason string)
}

// SelfUpdater abstracts atomic self-update execution (implemented by *updater.Updater).
type SelfUpdater interface {
	Eligible() (bool, string)
	Apply(ctx context.Context, params updater.ApplyParams) (*updater.Result, error)
}

type stateChangeNotifier interface {
	NotifySessionStateChanged(ctx context.Context, agentType, sessionID string) bool
}

type errorDismisser interface {
	DismissSessionError(ctx context.Context, agentType, sessionID string) error
}

type activeConn struct {
	conn    *websocket.Conn
	ctx     context.Context
	writeMu sync.Mutex
}

// connRPCTracker tracks in-flight RPC goroutines for a single connection and
// supports a bounded, zero-goroutine drain wait on disconnect.
type connRPCTracker struct {
	mu       sync.Mutex
	inFlight int
	draining bool
	drained  chan struct{}
}

func (t *connRPCTracker) add() {
	t.mu.Lock()
	t.inFlight++
	t.mu.Unlock()
}

func (t *connRPCTracker) done() {
	t.mu.Lock()
	t.inFlight--
	if t.inFlight == 0 && t.draining && t.drained != nil {
		close(t.drained)
		t.drained = nil
	}
	t.mu.Unlock()
}

func (t *connRPCTracker) waitBounded(timeout time.Duration) {
	t.mu.Lock()
	if t.inFlight == 0 {
		t.mu.Unlock()
		return
	}
	t.draining = true
	ch := make(chan struct{})
	t.drained = ch
	t.mu.Unlock()

	if timeout <= 0 {
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
	}
}

// TunnelClient maintains the outbound authenticated WSS tunnel from agent-server to the Hub
// and dispatches incoming RPC requests with local ControlGuard verification.
type TunnelClient struct {
	cfg     *config.Config
	privKey ed25519.PrivateKey
	guard   *guard.Guard
	state   *store.StateStore
	tmux    TmuxController
	files   *files.Service

	spMu     sync.RWMutex
	sessions SessionProvider
	tasks    *taskhub.Manager
	skills    *skillsmgr.Manager
	accounts  AccountsService
	coworkers CoworkerService
	updater   SelfUpdater
	netGet   NetworkConfigGetter
	netSet   NetworkConfigSetter

	hubClientOnce sync.Once
	hubClient     *http.Client

	mu     sync.Mutex
	active *activeConn
	rpcSem chan struct{}

	// Optional test timing overrides (zero means package defaults).
	rpcTimeoutOverride      time.Duration
	writeTimeoutOverride    time.Duration
	pingIntervalOverride    time.Duration
	pingTimeoutOverride     time.Duration
	rpcDrainTimeoutOverride time.Duration
	initialBackoffOverride  time.Duration
}

func NewTunnelClient(
	cfg *config.Config,
	privKey ed25519.PrivateKey,
	g *guard.Guard,
	st *store.StateStore,
	tb TmuxController,
	fs *files.Service,
	sp SessionProvider,
) *TunnelClient {
	return &TunnelClient{
		cfg:      cfg,
		privKey:  privKey,
		guard:    g,
		state:    st,
		tmux:     tb,
		files:    fs,
		sessions: sp,
		rpcSem:   make(chan struct{}, maxConcurrentRPCs),
	}
}

func (tc *TunnelClient) getRPCSem() chan struct{} {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if tc.rpcSem == nil {
		tc.rpcSem = make(chan struct{}, maxConcurrentRPCs)
	}
	return tc.rpcSem
}

func (tc *TunnelClient) effectiveRPCTimeout() time.Duration {
	if tc.rpcTimeoutOverride > 0 {
		return tc.rpcTimeoutOverride
	}
	return rpcTimeout
}

func (tc *TunnelClient) effectiveWriteTimeout() time.Duration {
	if tc.writeTimeoutOverride > 0 {
		return tc.writeTimeoutOverride
	}
	return writeTimeout
}

func (tc *TunnelClient) effectivePingInterval() time.Duration {
	if tc.pingIntervalOverride > 0 {
		return tc.pingIntervalOverride
	}
	return pingInterval
}

func (tc *TunnelClient) effectivePingTimeout() time.Duration {
	if tc.pingTimeoutOverride > 0 {
		return tc.pingTimeoutOverride
	}
	return pingTimeout
}

func (tc *TunnelClient) effectiveRPCDrainTimeout() time.Duration {
	if tc.rpcDrainTimeoutOverride > 0 {
		return tc.rpcDrainTimeoutOverride
	}
	return rpcDrainTimeout
}

func (tc *TunnelClient) effectiveInitialBackoff() time.Duration {
	if tc.initialBackoffOverride > 0 {
		return tc.initialBackoffOverride
	}
	return initialBackoff
}

// SetSessionProvider binds or replaces the SessionProvider safely at runtime.
func (tc *TunnelClient) SetSessionProvider(sp SessionProvider) {
	tc.spMu.Lock()
	tc.sessions = sp
	tc.spMu.Unlock()
}

// SetTaskHub binds or replaces the local Task Hub manager safely at runtime.
func (tc *TunnelClient) SetTaskHub(th *taskhub.Manager) {
	tc.spMu.Lock()
	tc.tasks = th
	tc.spMu.Unlock()
}

func (tc *TunnelClient) taskHub() *taskhub.Manager {
	tc.spMu.RLock()
	th := tc.tasks
	tc.spMu.RUnlock()
	return th
}

// SetSkillsManager binds or replaces the local bundled skills manager safely at runtime.
func (tc *TunnelClient) SetSkillsManager(sm *skillsmgr.Manager) {
	tc.spMu.Lock()
	tc.skills = sm
	tc.spMu.Unlock()
}

func (tc *TunnelClient) skillsManager() *skillsmgr.Manager {
	tc.spMu.RLock()
	sm := tc.skills
	tc.spMu.RUnlock()
	return sm
}

// SetAccountsManager binds or replaces the local CLI account manager safely at runtime.
func (tc *TunnelClient) SetAccountsManager(am AccountsService) {
	tc.spMu.Lock()
	tc.accounts = am
	tc.spMu.Unlock()
}

func (tc *TunnelClient) accountsManager() AccountsService {
	tc.spMu.RLock()
	am := tc.accounts
	tc.spMu.RUnlock()
	return am
}

// SetCoworker binds or replaces the local Coworker & Workroom service safely at runtime.
func (tc *TunnelClient) SetCoworker(cw CoworkerService) {
	tc.spMu.Lock()
	tc.coworkers = cw
	tc.spMu.Unlock()
}

func (tc *TunnelClient) coworkerService() CoworkerService {
	tc.spMu.RLock()
	cw := tc.coworkers
	tc.spMu.RUnlock()
	return cw
}

// SetUpdater binds or replaces the local self-updater safely at runtime.
func (tc *TunnelClient) SetUpdater(upd SelfUpdater) {
	tc.spMu.Lock()
	tc.updater = upd
	tc.spMu.Unlock()
}

func (tc *TunnelClient) selfUpdater() SelfUpdater {
	tc.spMu.RLock()
	upd := tc.updater
	tc.spMu.RUnlock()
	return upd
}

// SetNetworkConfigHandlers binds or replaces the machine network acceleration
// config read/write callbacks safely at runtime.
func (tc *TunnelClient) SetNetworkConfigHandlers(get NetworkConfigGetter, set NetworkConfigSetter) {
	tc.spMu.Lock()
	tc.netGet = get
	tc.netSet = set
	tc.spMu.Unlock()
}

func (tc *TunnelClient) networkConfigGetter() NetworkConfigGetter {
	tc.spMu.RLock()
	get := tc.netGet
	tc.spMu.RUnlock()
	return get
}

func (tc *TunnelClient) networkConfigSetter() NetworkConfigSetter {
	tc.spMu.RLock()
	set := tc.netSet
	tc.spMu.RUnlock()
	return set
}

// hubHTTPClient returns a dedicated HTTP client for dialing the outbound Hub WSS
// tunnel with Proxy explicitly disabled so local proxy settings never break
// connectivity to the Hub.
func (tc *TunnelClient) hubHTTPClient() *http.Client {
	tc.hubClientOnce.Do(func() {
		tc.hubClient = &http.Client{
			Transport: &http.Transport{
				Proxy: nil,
				DialContext: (&net.Dialer{
					Timeout:   dialTimeout,
					KeepAlive: 30 * time.Second,
				}).DialContext,
				TLSHandshakeTimeout:   15 * time.Second,
				ResponseHeaderTimeout: 15 * time.Second,
				IdleConnTimeout:       30 * time.Second,
				TLSClientConfig: &tls.Config{
					MinVersion: tls.VersionTLS12,
				},
			},
		}
	})
	return tc.hubClient
}

func toRPCError(err error) *protocol.RPCError {
	if err == nil {
		return nil
	}
	var rpcErr *protocol.RPCError
	if errors.As(err, &rpcErr) {
		return rpcErr
	}
	return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
}

func (tc *TunnelClient) sessionProvider() SessionProvider {
	tc.spMu.RLock()
	sp := tc.sessions
	tc.spMu.RUnlock()
	return sp
}

func (tc *TunnelClient) wsURL() string {
	u := strings.TrimRight(strings.TrimSpace(tc.cfg.HubURL), "/")
	switch {
	case strings.HasPrefix(u, "https://"):
		return "wss://" + strings.TrimPrefix(u, "https://") + "/ws/agent"
	case strings.HasPrefix(u, "http://"):
		return "ws://" + strings.TrimPrefix(u, "http://") + "/ws/agent"
	case strings.HasPrefix(u, "wss://"), strings.HasPrefix(u, "ws://"):
		return u + "/ws/agent"
	default:
		return "wss://" + u + "/ws/agent"
	}
}

// Run maintains the outbound tunnel with exponential backoff until ctx is cancelled.
func (tc *TunnelClient) Run(ctx context.Context) error {
	initBackoff := tc.effectiveInitialBackoff()
	backoff := initBackoff
	for {
		connected, err := tc.connectAndServe(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if connected {
			backoff = initBackoff
		}
		log.Printf("agent-server disconnected (%v); reconnecting in %s", err, backoff)
		timer := time.NewTimer(backoff)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

// EmitEvent pushes a real-time event frame to the Hub over the active tunnel.
func (tc *TunnelClient) EmitEvent(ctx context.Context, action string, payload any) error {
	if strings.TrimSpace(action) == "" {
		return fmt.Errorf("event action is required")
	}
	raw, err := marshalNoEscape(payload)
	if err != nil {
		return err
	}
	return tc.writeFrame(ctx, protocol.WireFrame{
		Type:      protocol.FrameTypeEvent,
		Action:    action,
		MachineID: tc.cfg.MachineID,
		Payload:   raw,
	})
}

func (tc *TunnelClient) writeFrame(ctx context.Context, f protocol.WireFrame) error {
	tc.mu.Lock()
	ac := tc.active
	tc.mu.Unlock()
	if ac == nil {
		return fmt.Errorf("tunnel not connected")
	}
	return tc.writeFrameTo(ctx, ac, f)
}

func (tc *TunnelClient) writeFrameTo(ctx context.Context, ac *activeConn, f protocol.WireFrame) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if ac.ctx != nil && ac.ctx.Err() != nil {
		return ac.ctx.Err()
	}
	b, err := marshalNoEscape(f)
	if err != nil {
		return err
	}
	ac.writeMu.Lock()
	defer ac.writeMu.Unlock()
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if ac.ctx != nil && ac.ctx.Err() != nil {
		return ac.ctx.Err()
	}

	baseCtx := ac.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	wctx, cancel := context.WithTimeout(baseCtx, tc.effectiveWriteTimeout())
	defer cancel()
	return ac.conn.Write(wctx, websocket.MessageText, b)
}

func (tc *TunnelClient) connectAndServe(ctx context.Context) (bool, error) {
	dialCtx, dialCancel := context.WithTimeout(ctx, dialTimeout)
	conn, _, err := websocket.Dial(dialCtx, tc.wsURL(), &websocket.DialOptions{
		HTTPClient:      tc.hubHTTPClient(),
		CompressionMode: websocket.CompressionNoContextTakeover,
	})
	dialCancel()
	if err != nil {
		return false, err
	}
	conn.SetReadLimit(agentReadLimit)

	var heartbeatWG sync.WaitGroup
	var rpcTracker connRPCTracker
	var ac *activeConn
	connCtx, connCancel := context.WithCancel(ctx)
	defer func() {
		if ac != nil {
			tc.mu.Lock()
			if tc.active == ac {
				tc.active = nil
			}
			tc.mu.Unlock()
		}
		connCancel()
		_ = conn.CloseNow()
		heartbeatWG.Wait()
		rpcTracker.waitBounded(tc.effectiveRPCDrainTimeout())
	}()

	// Ed25519 challenge-response handshake
	hsCtx, hsCancel := context.WithTimeout(connCtx, handshakeTimeout)
	defer hsCancel()

	_, rawChal, err := conn.Read(hsCtx)
	if err != nil {
		return false, fmt.Errorf("read challenge: %w", err)
	}
	var chalFrame protocol.WireFrame
	if err := json.Unmarshal(rawChal, &chalFrame); err != nil || chalFrame.Type != protocol.FrameTypeAuthChallenge {
		return false, fmt.Errorf("unexpected handshake frame: %s", chalFrame.Type)
	}
	var chal protocol.AuthChallenge
	if err := json.Unmarshal(chalFrame.Payload, &chal); err != nil || chal.Nonce == "" || chal.Timestamp == 0 {
		return false, fmt.Errorf("invalid auth challenge payload")
	}

	sig := crypto.SignBytes(tc.privKey, crypto.ChallengeMessage(tc.cfg.MachineID, chal.Nonce, chal.Timestamp))
	verInfo := version.Current()
	mode := ""
	if tc.guard != nil {
		mode = tc.guard.Mode()
	}
	arPayload, err := json.Marshal(protocol.AuthResponse{
		MachineID: tc.cfg.MachineID,
		Nonce:     chal.Nonce,
		Timestamp: chal.Timestamp,
		Signature: sig,
		Version:   verInfo.Version,
		Channel:   verInfo.Channel,
		Commit:    verInfo.Commit,
		OS:        verInfo.OS,
		Arch:      verInfo.Arch,
		Mode:      mode,
	})
	if err != nil {
		return false, err
	}
	arBytes, err := json.Marshal(protocol.WireFrame{
		Type:    protocol.FrameTypeAuthResponse,
		Payload: arPayload,
	})
	if err != nil {
		return false, err
	}
	if err := conn.Write(hsCtx, websocket.MessageText, arBytes); err != nil {
		return false, err
	}

	_, rawOK, err := conn.Read(hsCtx)
	if err != nil {
		return false, err
	}
	var okFrame protocol.WireFrame
	if err := json.Unmarshal(rawOK, &okFrame); err != nil || okFrame.Type != protocol.FrameTypeAuthOK || (okFrame.MachineID != "" && okFrame.MachineID != tc.cfg.MachineID) {
		return false, fmt.Errorf("auth rejected")
	}

	ac = &activeConn{
		conn: conn,
		ctx:  connCtx,
	}
	tc.mu.Lock()
	tc.active = ac
	tc.mu.Unlock()

	// Periodic WebSocket heartbeat so half-open TCP drops recover promptly.
	heartbeatWG.Add(1)
	go func() {
		defer heartbeatWG.Done()
		ticker := time.NewTicker(tc.effectivePingInterval())
		defer ticker.Stop()
		for {
			select {
			case <-connCtx.Done():
				return
			case <-ticker.C:
				pctx, pcancel := context.WithTimeout(connCtx, tc.effectivePingTimeout())
				err := conn.Ping(pctx)
				pcancel()
				if err != nil {
					if connCtx.Err() == nil {
						_ = conn.CloseNow()
					}
					return
				}
			}
		}
	}()

	sem := tc.getRPCSem()
	for {
		_, msg, err := conn.Read(connCtx)
		if err != nil {
			return true, err
		}
		var frame protocol.WireFrame
		if err := json.Unmarshal(msg, &frame); err != nil {
			continue
		}
		if frame.Type != protocol.FrameTypeRPCRequest {
			continue
		}
		select {
		case sem <- struct{}{}:
			rpcTracker.add()
			go func(req protocol.WireFrame) {
				defer func() {
					<-sem
					rpcTracker.done()
				}()
				tc.handleRPC(connCtx, ac, req)
			}(frame)
		default:
			_ = tc.writeFrameTo(connCtx, ac, protocol.WireFrame{
				Type:      protocol.FrameTypeRPCResponse,
				ID:        frame.ID,
				Action:    frame.Action,
				MachineID: tc.cfg.MachineID,
				Error: &protocol.RPCError{
					Code:    protocol.ErrInternal,
					Message: "too many concurrent RPC requests",
				},
			})
		}
	}
}

func (tc *TunnelClient) handleRPC(connCtx context.Context, ac *activeConn, req protocol.WireFrame) {
	timeout := tc.effectiveRPCTimeout()
	if req.Action == protocol.ActionSelfUpdate {
		timeout = selfUpdateRPCTimeout
	} else if req.Action == protocol.ActionRefreshCLIAccount && tc.rpcTimeoutOverride <= 0 {
		timeout = refreshAccountTimeout
	} else if req.Action == protocol.ActionAIDraftCoworker && tc.rpcTimeoutOverride <= 0 {
		timeout = aiDraftCoworkerTimeout
	}
	rpcCtx, rpcCancel := context.WithTimeout(connCtx, timeout)
	defer rpcCancel()

	payload, rpcErr := tc.dispatch(rpcCtx, req.Action, req.Payload)
	if rpcCtx.Err() != nil || connCtx.Err() != nil {
		return
	}
	resp := protocol.WireFrame{
		Type:      protocol.FrameTypeRPCResponse,
		ID:        req.ID,
		Action:    req.Action,
		MachineID: tc.cfg.MachineID,
		Error:     rpcErr,
	}
	if rpcErr == nil && payload != nil {
		raw, err := marshalNoEscape(payload)
		if err != nil {
			resp.Error = &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
		} else {
			resp.Payload = raw
		}
	}
	_ = tc.writeFrameTo(rpcCtx, ac, resp)
}

func (tc *TunnelClient) dispatch(ctx context.Context, action string, rawPayload json.RawMessage) (any, *protocol.RPCError) {
	if protocol.IsControlWriteAction(action) {
		if tc.guard == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "control guard not configured"}
		}
		strictEnvBytes, err := protocol.CanonicalPayloadBytes(rawPayload)
		if err != nil || len(strictEnvBytes) == 0 || strictEnvBytes[0] != '{' {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid signed write envelope"}
		}
		var env protocol.SignedWriteEnvelope
		if err := json.Unmarshal(strictEnvBytes, &env); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid signed write envelope"}
		}
		if env.Action != action {
			return nil, &protocol.RPCError{Code: protocol.ErrInvalidSignature, Message: "envelope action mismatch"}
		}
		if rpcErr := tc.guard.VerifyWrite(env, time.Now()); rpcErr != nil {
			return nil, rpcErr
		}
		canonPayload, err := protocol.CanonicalPayloadBytes(env.Payload)
		if err != nil || len(canonPayload) == 0 || canonPayload[0] != '{' {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "signed write payload must be a JSON object"}
		}
		env.Payload = json.RawMessage(canonPayload)
		return tc.dispatchSignedWrite(ctx, env)
	}

	if res, rpcErr, handled := tc.dispatchSessionRead(ctx, action, rawPayload); handled {
		return res, rpcErr
	}
	if res, rpcErr, handled := tc.dispatchTaskHubRead(ctx, action, rawPayload); handled {
		return res, rpcErr
	}
	if res, rpcErr, handled := tc.dispatchMachineRead(action); handled {
		return res, rpcErr
	}
	if res, rpcErr, handled := tc.dispatchAccountsRead(ctx, action, rawPayload); handled {
		return res, rpcErr
	}
	if res, rpcErr, handled := tc.dispatchCoworkerRead(ctx, action, rawPayload); handled {
		return res, rpcErr
	}
	return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "unknown action: " + action}
}

func (tc *TunnelClient) dispatchSignedWrite(ctx context.Context, env protocol.SignedWriteEnvelope) (any, *protocol.RPCError) {
	if res, rpcErr, handled := tc.dispatchSessionWrite(ctx, env); handled {
		return res, rpcErr
	}
	if res, rpcErr, handled := tc.dispatchTaskHubWrite(ctx, env); handled {
		return res, rpcErr
	}
	if res, rpcErr, handled := tc.dispatchMachineWrite(ctx, env); handled {
		return res, rpcErr
	}
	if res, rpcErr, handled := tc.dispatchAccountsWrite(ctx, env); handled {
		return res, rpcErr
	}
	if res, rpcErr, handled := tc.dispatchCoworkerWrite(ctx, env); handled {
		return res, rpcErr
	}
	return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "unsupported write action"}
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
