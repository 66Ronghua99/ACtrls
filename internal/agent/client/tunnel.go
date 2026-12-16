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
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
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
)

const (
	maxConcurrentRPCs    = 32
	dialTimeout          = 15 * time.Second
	handshakeTimeout     = 10 * time.Second
	writeTimeout         = 20 * time.Second
	rpcTimeout           = 25 * time.Second
	selfUpdateRPCTimeout = 6 * time.Minute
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

// NetworkConfigGetter returns the redacted machine network acceleration view.
type NetworkConfigGetter func() protocol.NetworkAccelConfigView

// NetworkConfigSetter validates, persists, hot-applies, and returns the redacted network view.
type NetworkConfigSetter func(req protocol.SetMachineNetworkConfigPayload) (protocol.NetworkAccelConfigView, *protocol.RPCError)

// MachineNetworkManager holds the live machine network acceleration config and
// coordinates credential preservation, validation, atomic persistence, updater
// hot-reload, and runtime proxy env generation.
type MachineNetworkManager struct {
	mu        sync.RWMutex
	hubURL    string
	cfg       updater.NetworkConfig
	source    string
	updatedAt int64
	persist   func(updater.NetworkConfig) error
	onApply   func(updater.NetworkConfig) error
}

// NewMachineNetworkManager constructs a thread-safe machine network config manager.
func NewMachineNetworkManager(
	hubURL string,
	initial updater.NetworkConfig,
	source string,
	persist func(updater.NetworkConfig) error,
	onApply func(updater.NetworkConfig) error,
) *MachineNetworkManager {
	norm := updater.NormalizeNetworkConfig(initial)
	src := strings.TrimSpace(source)
	if src == "" {
		src = "default"
	}
	return &MachineNetworkManager{
		hubURL:  strings.TrimSpace(hubURL),
		cfg:     norm,
		source:  src,
		persist: persist,
		onApply: onApply,
	}
}

// View returns a safe, credential-redacted snapshot of the current network config.
func (m *MachineNetworkManager) View() protocol.NetworkAccelConfigView {
	m.mu.RLock()
	cfg := m.cfg
	source := m.source
	updatedAt := m.updatedAt
	m.mu.RUnlock()
	return buildNetworkConfigView(cfg, source, updatedAt)
}

// RuntimeProxyEnv returns proxy environment variables for newly spawned CLI runtimes.
func (m *MachineNetworkManager) RuntimeProxyEnv() []string {
	m.mu.RLock()
	cfg := m.cfg
	hubURL := m.hubURL
	m.mu.RUnlock()
	return config.BuildRuntimeProxyEnv(cfg, hubURL)
}

// Current returns the normalized live NetworkConfig.
func (m *MachineNetworkManager) Current() updater.NetworkConfig {
	m.mu.RLock()
	cfg := m.cfg
	m.mu.RUnlock()
	return cfg
}

// Update validates, resolves PreserveProxyCredentials, persists, and hot-applies a new config.
func (m *MachineNetworkManager) Update(req protocol.SetMachineNetworkConfigPayload) (protocol.NetworkAccelConfigView, *protocol.RPCError) {
	if strings.ContainsAny(req.Mode, "\r\n\x00") ||
		strings.ContainsAny(req.ProxyURL, "\r\n\x00") ||
		strings.ContainsAny(req.MirrorURL, "\r\n\x00") ||
		strings.ContainsAny(req.NoProxy, "\r\n\x00") {
		return protocol.NetworkAccelConfigView{}, &protocol.RPCError{
			Code:    protocol.ErrBadRequest,
			Message: "network config fields must not contain control characters",
		}
	}

	mode := updater.NetworkMode(strings.TrimSpace(req.Mode))
	switch mode {
	case updater.NetworkModeDirect, updater.NetworkModeProxy, updater.NetworkModeMirror:
	default:
		return protocol.NetworkAccelConfigView{}, &protocol.RPCError{
			Code:    protocol.ErrBadRequest,
			Message: fmt.Sprintf("invalid network mode %q (must be direct, proxy, or mirror)", req.Mode),
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	existingProxy := strings.TrimSpace(m.cfg.ProxyURL)
	existingMasked, existingHasCreds := updater.RedactProxyURL(existingProxy)
	submittedProxy := strings.TrimSpace(req.ProxyURL)

	resolvedProxy := req.ProxyURL
	if req.PreserveProxyCredentials {
		switch {
		case submittedProxy == "":
			if !existingHasCreds || existingProxy == "" {
				return protocol.NetworkAccelConfigView{}, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: "cannot preserve proxy credentials: no existing proxy credentials stored",
				}
			}
			resolvedProxy = existingProxy
		case existingProxy != "" && submittedProxy == existingMasked:
			resolvedProxy = existingProxy
		}
	}

	candidate := updater.NetworkConfig{
		Mode:            updater.NetworkMode(req.Mode),
		ProxyURL:        resolvedProxy,
		MirrorURL:       req.MirrorURL,
		NoProxy:         req.NoProxy,
		ApplyToRuntimes: req.ApplyToRuntimes,
	}
	if err := updater.ValidateNetworkConfig(candidate, false); err != nil {
		return protocol.NetworkAccelConfigView{}, &protocol.RPCError{
			Code:    protocol.ErrBadRequest,
			Message: redactSecretFromText(err.Error(), resolvedProxy),
		}
	}
	nextCfg := updater.NormalizeNetworkConfig(candidate)

	if m.persist != nil {
		if err := m.persist(nextCfg); err != nil {
			return protocol.NetworkAccelConfigView{}, &protocol.RPCError{
				Code:    protocol.ErrInternal,
				Message: redactSecretFromText(fmt.Sprintf("persist network config: %v", err), resolvedProxy),
			}
		}
	}
	if m.onApply != nil {
		if err := m.onApply(nextCfg); err != nil {
			if m.persist != nil && m.source == "config" {
				_ = m.persist(m.cfg)
			}
			return protocol.NetworkAccelConfigView{}, &protocol.RPCError{
				Code:    protocol.ErrInternal,
				Message: redactSecretFromText(fmt.Sprintf("apply network config: %v", err), resolvedProxy),
			}
		}
	}

	m.cfg = nextCfg
	m.source = "config"
	m.updatedAt = time.Now().Unix()
	return buildNetworkConfigView(m.cfg, m.source, m.updatedAt), nil
}

func buildNetworkConfigView(cfg updater.NetworkConfig, source string, updatedAt int64) protocol.NetworkAccelConfigView {
	norm := updater.NormalizeNetworkConfig(cfg)
	maskedProxy, hasCreds := updater.RedactProxyURL(norm.ProxyURL)
	return protocol.NetworkAccelConfigView{
		Mode:                string(norm.Mode),
		ProxyURL:            maskedProxy,
		HasProxyCredentials: hasCreds,
		MirrorURL:           norm.MirrorURL,
		NoProxy:             norm.NoProxy,
		ApplyToRuntimes:     norm.ApplyToRuntimes,
		EffectiveSource:     source,
		UpdatedAt:           updatedAt,
	}
}

func redactSecretFromText(msg, rawProxy string) string {
	trimmed := strings.TrimSpace(rawProxy)
	if trimmed == "" || msg == "" {
		return msg
	}
	masked, hasCreds := updater.RedactProxyURL(trimmed)
	if !hasCreds {
		return msg
	}
	out := strings.ReplaceAll(msg, trimmed, masked)
	if u, err := url.Parse(trimmed); err == nil && u.User != nil {
		out = strings.ReplaceAll(out, u.String(), masked)
		if pass, ok := u.User.Password(); ok && pass != "" {
			out = strings.ReplaceAll(out, pass, "***")
		}
	}
	return out
}

func formatNetworkAuditDetail(mode, maskedProxy, mirrorURL string, applyToRuntimes bool, errMsg string) string {
	parts := []string{
		"mode=" + strings.TrimSpace(mode),
		fmt.Sprintf("apply_to_runtimes=%t", applyToRuntimes),
	}
	if p := strings.TrimSpace(maskedProxy); p != "" {
		parts = append(parts, "proxy="+p)
	}
	if m := strings.TrimSpace(mirrorURL); m != "" {
		parts = append(parts, "mirror="+m)
	}
	if e := strings.TrimSpace(errMsg); e != "" {
		parts = append(parts, "err="+e)
	}
	return strings.Join(parts, " ")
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
	skills   *skillsmgr.Manager
	updater  SelfUpdater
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

	switch action {
	case protocol.ActionListSessions:
		mode := config.ModeControl
		if tc.guard != nil {
			mode = tc.guard.Mode()
		}
		tmuxAvailable := tc.tmux != nil && tc.tmux.Available()
		var list []protocol.SessionSummary
		if sp := tc.sessionProvider(); sp != nil {
			var err error
			list, err = sp.ListSessions(ctx)
			if err != nil {
				return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
			}
		}
		if list == nil {
			list = []protocol.SessionSummary{}
		}
		resp := map[string]any{
			"mode":           mode,
			"sessions":       list,
			"tmux_available": tmuxAvailable,
		}
		if th := tc.taskHub(); th != nil {
			if tasksNeedsYou, err := th.CountNeedsYou(ctx); err == nil {
				resp["tasks_needs_you"] = tasksNeedsYou
			}
		}
		return resp, nil

	case protocol.ActionGetCLICatalog:
		if tc.guard == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "control guard not configured"}
		}
		var p struct {
			Agent       string `json:"agent"`
			ProjectPath string `json:"project_path"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid get_cli_catalog"}
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.ProjectPath = strings.TrimSpace(p.ProjectPath)
		if p.Agent == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent is required"}
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, p.ProjectPath); rpcErr != nil {
			return nil, rpcErr
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}
		}
		return sp.GetCLICatalog(ctx, p.Agent, p.ProjectPath)

	case protocol.ActionGetSessionLiveState:
		if tc.guard == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "control guard not configured"}
		}
		var p struct {
			Agent     string `json:"agent"`
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid get_session_live_state"}
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		if p.Agent == "" || p.SessionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent and session_id are required"}
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, ""); rpcErr != nil {
			return nil, rpcErr
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}
		}
		return sp.GetSessionLiveState(ctx, p.Agent, p.SessionID)

	case protocol.ActionReadMessages:
		var p struct {
			Agent     string `json:"agent"`
			SessionID string `json:"session_id"`
			BeforeSeq int64  `json:"before_seq"`
			Limit     int    `json:"limit"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid read_messages request"}
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		if p.Agent == "" || p.SessionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent and session_id are required"}
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}
		}
		msgs, err := sp.ReadMessages(ctx, p.Agent, p.SessionID, p.BeforeSeq, p.Limit)
		if err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
		}
		if msgs == nil {
			msgs = []protocol.ContentMessage{}
		}
		return map[string]any{"messages": msgs}, nil

	case protocol.ActionMarkRead:
		var p struct {
			Agent     string `json:"agent"`
			SessionID string `json:"session_id"`
			Seq       int64  `json:"seq"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid mark_read"}
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		if p.Agent == "" || p.SessionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent and session_id are required"}
		}
		if tc.state == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "state store not configured"}
		}
		if err := tc.state.MarkRead(p.Agent, p.SessionID, p.Seq); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
		}
		if notifier, ok := tc.sessionProvider().(stateChangeNotifier); ok {
			notifier.NotifySessionStateChanged(ctx, p.Agent, p.SessionID)
		}
		return map[string]any{"ok": true}, nil

	case protocol.ActionSetWatch:
		var p struct {
			Agent     string `json:"agent"`
			SessionID string `json:"session_id"`
			Watched   bool   `json:"watched"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid set_watch"}
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		if p.Agent == "" || p.SessionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent and session_id are required"}
		}
		if tc.state == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "state store not configured"}
		}
		if err := tc.state.SetWatched(p.Agent, p.SessionID, p.Watched); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
		}
		if notifier, ok := tc.sessionProvider().(stateChangeNotifier); ok {
			notifier.NotifySessionStateChanged(ctx, p.Agent, p.SessionID)
		}
		return map[string]any{"ok": true}, nil

	case protocol.ActionSetPin:
		var p struct {
			Agent     string `json:"agent"`
			SessionID string `json:"session_id"`
			Pinned    bool   `json:"pinned"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid set_pin"}
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		if p.Agent == "" || p.SessionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent and session_id are required"}
		}
		if tc.state == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "state store not configured"}
		}
		if err := tc.state.SetPinned(p.Agent, p.SessionID, p.Pinned); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
		}
		emitted := false
		if notifier, ok := tc.sessionProvider().(stateChangeNotifier); ok {
			emitted = notifier.NotifySessionStateChanged(ctx, p.Agent, p.SessionID)
		}
		if !emitted {
			_ = tc.EmitEvent(ctx, "session.updated", map[string]any{
				"agent_type": p.Agent,
				"session_id": p.SessionID,
				"pinned":     p.Pinned,
			})
		}
		return map[string]any{"ok": true}, nil

	case protocol.ActionDismissError:
		var p struct {
			Agent     string `json:"agent"`
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid dismiss_error"}
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		if p.Agent == "" || p.SessionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent and session_id are required"}
		}
		if tc.state == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "state store not configured"}
		}
		sp := tc.sessionProvider()
		if dismisser, ok := sp.(errorDismisser); ok {
			if err := dismisser.DismissSessionError(ctx, p.Agent, p.SessionID); err != nil {
				return nil, toRPCError(err)
			}
			return map[string]any{"ok": true}, nil
		}
		if err := tc.state.DismissError(p.Agent, p.SessionID, time.Now().Unix()); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
		}
		if notifier, ok := sp.(stateChangeNotifier); ok {
			notifier.NotifySessionStateChanged(ctx, p.Agent, p.SessionID)
		}
		return map[string]any{"ok": true}, nil

	case protocol.ActionFileTree:
		var p struct {
			ProjectPath    string `json:"project_path"`
			RelDir         string `json:"rel_dir"`
			IncludeIgnored bool   `json:"include_ignored"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid file_tree"}
		}
		p.ProjectPath = strings.TrimSpace(p.ProjectPath)
		if p.ProjectPath == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "project_path is required"}
		}
		if tc.files == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "files service not configured"}
		}
		entries, rpcErr := tc.files.ListTree(p.ProjectPath, p.RelDir, p.IncludeIgnored)
		if rpcErr != nil {
			return nil, rpcErr
		}
		if entries == nil {
			entries = []protocol.FileTreeEntry{}
		}
		return map[string]any{"entries": entries}, nil

	case protocol.ActionFileRead:
		var p struct {
			ProjectPath string `json:"project_path"`
			Path        string `json:"path"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid file_read"}
		}
		p.ProjectPath = strings.TrimSpace(p.ProjectPath)
		if p.ProjectPath == "" || strings.TrimSpace(p.Path) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "project_path and path are required"}
		}
		if tc.files == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "files service not configured"}
		}
		return tc.files.ReadFile(p.ProjectPath, p.Path)

	case protocol.ActionFileSearch:
		var p struct {
			ProjectPath string `json:"project_path"`
			Query       string `json:"query"`
			Limit       int    `json:"limit"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid file_search"}
		}
		p.ProjectPath = strings.TrimSpace(p.ProjectPath)
		if p.ProjectPath == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "project_path is required"}
		}
		if tc.files == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "files service not configured"}
		}
		return tc.files.SearchFiles(p.ProjectPath, p.Query, p.Limit)

	case protocol.ActionListDirs:
		var p struct {
			Path       string `json:"path"`
			ShowHidden bool   `json:"show_hidden"`
		}
		if len(bytes.TrimSpace(rawPayload)) > 0 {
			if err := json.Unmarshal(rawPayload, &p); err != nil {
				return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid list_dirs"}
			}
		}
		if tc.files == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "files service not configured"}
		}
		return tc.files.ListDirs(p.Path, p.ShowHidden)

	case protocol.ActionGitDiff:
		var p struct {
			ProjectPath string `json:"project_path"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid git_diff"}
		}
		p.ProjectPath = strings.TrimSpace(p.ProjectPath)
		if p.ProjectPath == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "project_path is required"}
		}
		if tc.files == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "files service not configured"}
		}
		return tc.files.GitDiff(ctx, p.ProjectPath)

	case protocol.ActionCheckpointDiff:
		var p struct {
			Agent     string `json:"agent"`
			AgentType string `json:"agent_type"`
			SessionID string `json:"session_id"`
			TargetSeq int64  `json:"target_seq"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid checkpoint_diff"}
		}
		agent := strings.TrimSpace(p.AgentType)
		if agent == "" {
			agent = strings.TrimSpace(p.Agent)
		}
		p.SessionID = strings.TrimSpace(p.SessionID)
		if agent == "" || p.SessionID == "" || p.TargetSeq <= 0 {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent_type, session_id, and target_seq are required"}
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}
		}
		return sp.CheckpointDiff(ctx, agent, p.SessionID, p.TargetSeq)

	case protocol.ActionTmuxTail:
		var p struct {
			PaneID string `json:"pane_id"`
			Lines  int    `json:"lines"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid tmux_tail"}
		}
		p.PaneID = strings.TrimSpace(p.PaneID)
		if err := tmux.ValidatePaneID(p.PaneID); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
		}
		if rpcErr := tc.verifyTmuxPaneAllowed(ctx, p.PaneID); rpcErr != nil {
			return nil, rpcErr
		}
		txt, err := tc.tmux.CaptureTail(ctx, p.PaneID, p.Lines)
		if err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
		}
		return map[string]any{"output": txt}, nil

	case protocol.ActionListBots:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var p struct {
			ProjectRoot string `json:"project_root"`
		}
		_ = json.Unmarshal(rawPayload, &p)
		resp, err := th.ListBots(ctx, p.ProjectRoot)
		if err != nil {
			return nil, toRPCError(err)
		}
		return resp, nil

	case protocol.ActionListTasks:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.ListTasksRequest
		if len(rawPayload) > 0 {
			if err := json.Unmarshal(rawPayload, &req); err != nil {
				return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid list_tasks payload"}
			}
		}
		resp, err := th.ListTasks(ctx, req)
		if err != nil {
			return nil, toRPCError(err)
		}
		return resp, nil

	case protocol.ActionGetTaskDetail:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.GetTaskDetailRequest
		if err := json.Unmarshal(rawPayload, &req); err != nil || strings.TrimSpace(req.TaskID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_id is required"}
		}
		resp, err := th.GetTaskDetail(ctx, strings.TrimSpace(req.TaskID))
		if err != nil {
			return nil, toRPCError(err)
		}
		return resp, nil

	case protocol.ActionListWorktrees:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.ListWorktreesRequest
		_ = json.Unmarshal(rawPayload, &req)
		resp, err := th.ListWorktrees(ctx, req.ProjectRoot)
		if err != nil {
			return nil, toRPCError(err)
		}
		return resp, nil

	case protocol.ActionGetBotMemory:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.GetBotMemoryRequest
		if err := json.Unmarshal(rawPayload, &req); err != nil || strings.TrimSpace(req.BotID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "bot_id is required"}
		}
		resp, err := th.GetBotMemory(ctx, req.ScopeRoot, strings.TrimSpace(req.BotID))
		if err != nil {
			return nil, toRPCError(err)
		}
		return resp, nil

	case protocol.ActionGetTaskMetrics:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.GetTaskMetricsRequest
		_ = json.Unmarshal(rawPayload, &req)
		resp, err := th.GetTaskMetrics(ctx, req)
		if err != nil {
			return nil, toRPCError(err)
		}
		return resp, nil

	case protocol.ActionListTaskGroups:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.ListTaskGroupsRequest
		if len(bytes.TrimSpace(rawPayload)) > 0 {
			if err := json.Unmarshal(rawPayload, &req); err != nil {
				return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid list_task_groups payload"}
			}
		}
		resp, err := th.ListTaskGroups(ctx, req)
		if err != nil {
			return nil, toRPCError(err)
		}
		return resp, nil

	case protocol.ActionGetTaskGroupDetail:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.GetTaskGroupDetailRequest
		if err := json.Unmarshal(rawPayload, &req); err != nil || strings.TrimSpace(req.TaskGroupID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_group_id is required"}
		}
		resp, err := th.GetTaskGroupDetail(ctx, strings.TrimSpace(req.TaskGroupID))
		if err != nil {
			return nil, toRPCError(err)
		}
		return resp, nil

	case protocol.ActionGetBotSchema:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		return th.GetBotSchema(), nil

	case protocol.ActionGetMachineSkillsStatus:
		sm := tc.skillsManager()
		if sm == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "skills manager not configured"}
		}
		resp, err := sm.Status()
		if err != nil {
			return nil, toRPCError(err)
		}
		return resp, nil

	case protocol.ActionGetMachineNetworkConfig:
		get := tc.networkConfigGetter()
		if get == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "network config not configured"}
		}
		return get(), nil

	default:
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "unknown action: " + action}
	}
}

func (tc *TunnelClient) verifyTmuxPaneAllowed(ctx context.Context, paneID string) *protocol.RPCError {
	if tc.tmux == nil {
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: "tmux bridge not configured"}
	}
	if tc.guard == nil {
		return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "control guard not configured"}
	}
	panes, err := tc.tmux.ListPanes(ctx)
	if err != nil {
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	for _, pane := range panes {
		if pane.PaneID == paneID {
			if strings.TrimSpace(pane.CurrentPath) == "" || !tc.guard.IsPathAllowed(pane.CurrentPath) {
				return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "tmux pane working directory outside allowed_roots"}
			}
			return nil
		}
	}
	return &protocol.RPCError{Code: protocol.ErrNotFound, Message: "tmux pane not found"}
}

func (tc *TunnelClient) dispatchSignedWrite(ctx context.Context, env protocol.SignedWriteEnvelope) (any, *protocol.RPCError) {
	switch env.Action {
	case protocol.ActionSetMachineMode:
		var p struct {
			Mode string `json:"mode"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid mode payload"}
		}
		p.Mode = strings.TrimSpace(p.Mode)
		if p.Mode == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "mode is required"}
		}
		if err := tc.guard.SetMode(p.Mode); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
		}
		mode := tc.guard.Mode()
		if mode == config.ModeReadOnly {
			if th := tc.taskHub(); th != nil {
				th.AbortAllActiveRuns(ctx, "machine switched to read-only kill-switch mode")
			}
			if sp := tc.sessionProvider(); sp != nil {
				sp.PauseAllPromptQueues(ctx, "Machine switched to read-only mode")
			}
		}
		_ = tc.EmitEvent(ctx, "machine.status", map[string]any{
			"machine_id": tc.cfg.MachineID,
			"online":     true,
			"mode":       mode,
		})
		return map[string]any{"mode": mode}, nil

	case protocol.ActionTmuxSendKeys:
		var p struct {
			PaneID string `json:"pane_id"`
			Key    string `json:"key"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid tmux_send_keys"}
		}
		p.PaneID = strings.TrimSpace(p.PaneID)
		p.Key = strings.TrimSpace(p.Key)
		if p.PaneID == "" || p.Key == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "pane_id and key are required"}
		}
		if err := tmux.ValidatePaneID(p.PaneID); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
		}
		if rpcErr := tc.verifyTmuxPaneAllowed(ctx, p.PaneID); rpcErr != nil {
			return nil, rpcErr
		}
		if err := tc.tmux.SendQuickKey(ctx, p.PaneID, p.Key); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
		}
		return map[string]any{"ok": true}, nil

	case protocol.ActionSetSessionConfig:
		var p struct {
			Agent          string  `json:"agent"`
			SessionID      string  `json:"session_id"`
			ProjectPath    string  `json:"project_path"`
			PermissionMode *string `json:"permission_mode,omitempty"`
			Model          *string `json:"model,omitempty"`
			Effort         *string `json:"effort,omitempty"`
			AgentMode      *string `json:"agent_mode,omitempty"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid set_session_config"}
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		p.ProjectPath = strings.TrimSpace(p.ProjectPath)
		if p.Agent == "" || p.SessionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent and session_id are required"}
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, p.ProjectPath); rpcErr != nil {
			return nil, rpcErr
		}
		if p.PermissionMode != nil && strings.EqualFold(strings.TrimSpace(*p.PermissionMode), "full-access") && !tc.guard.AllowFullAccess(p.Agent) {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "full-access permission mode is disabled by local machine policy"}
		}
		if p.Model != nil {
			if rpcErr := tc.guard.ValidateModel(p.Agent, *p.Model); rpcErr != nil {
				return nil, rpcErr
			}
		}
		if p.AgentMode != nil {
			if rpcErr := tc.guard.ValidateAgentMode(p.Agent, *p.AgentMode); rpcErr != nil {
				return nil, rpcErr
			}
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}
		}
		return sp.SetSessionConfig(ctx, p.Agent, p.SessionID, p.ProjectPath, runtime.ConfigPatch{
			PermissionMode: p.PermissionMode,
			Model:          p.Model,
			Effort:         p.Effort,
			AgentMode:      p.AgentMode,
		})

	case protocol.ActionRespondInteraction:
		var p struct {
			Agent         string              `json:"agent"`
			SessionID     string              `json:"session_id"`
			InteractionID string              `json:"interaction_id"`
			Decision      string              `json:"decision,omitempty"`
			Answers       map[string][]string `json:"answers,omitempty"`
			CustomTexts   map[string]string   `json:"custom_texts,omitempty"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid respond_interaction"}
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		p.InteractionID = strings.TrimSpace(p.InteractionID)
		if p.Agent == "" || p.SessionID == "" || p.InteractionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent, session_id, and interaction_id are required"}
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, ""); rpcErr != nil {
			return nil, rpcErr
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}
		}
		if rpcErr := sp.RespondInteraction(ctx, p.Agent, p.SessionID, runtime.InteractionResponse{
			InteractionID: p.InteractionID,
			Decision:      p.Decision,
			Answers:       p.Answers,
			CustomTexts:   p.CustomTexts,
		}); rpcErr != nil {
			return nil, rpcErr
		}
		return map[string]any{"ok": true}, nil

	case protocol.ActionTakeoverNative:
		var p struct {
			Agent       string `json:"agent"`
			SessionID   string `json:"session_id"`
			ProjectPath string `json:"project_path"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid takeover_native"}
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		p.ProjectPath = strings.TrimSpace(p.ProjectPath)
		if p.Agent == "" || p.SessionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent and session_id are required"}
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, p.ProjectPath); rpcErr != nil {
			return nil, rpcErr
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}
		}
		return sp.TakeoverNative(ctx, p.Agent, p.SessionID, p.ProjectPath)

	case protocol.ActionRewindSession:
		var p protocol.RewindSessionPayload
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid rewind_session"}
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		p.RestoreCheckpointID = strings.TrimSpace(p.RestoreCheckpointID)
		if p.Agent == "" || p.SessionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent and session_id are required"}
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, ""); rpcErr != nil {
			return nil, rpcErr
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}
		}
		return sp.RewindSession(ctx, p)

	case protocol.ActionForkSession:
		var p protocol.ForkSessionPayload
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid fork_session"}
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		if p.Agent == "" || p.SessionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent and session_id are required"}
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, ""); rpcErr != nil {
			return nil, rpcErr
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}
		}
		return sp.ForkSession(ctx, p)

	case protocol.ActionSendPrompt:
		var p struct {
			Agent          string                      `json:"agent"`
			SessionID      string                      `json:"session_id"`
			ProjectPath    string                      `json:"project_path"`
			Text           string                      `json:"text"`
			Attachments    []protocol.PromptAttachment `json:"attachments,omitempty"`
			PermissionMode *string                     `json:"permission_mode,omitempty"`
			Model          *string                     `json:"model,omitempty"`
			Effort         *string                     `json:"effort,omitempty"`
			AgentMode      *string                     `json:"agent_mode,omitempty"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid send_prompt"}
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		p.ProjectPath = strings.TrimSpace(p.ProjectPath)
		if p.Agent == "" || p.SessionID == "" || (strings.TrimSpace(p.Text) == "" && len(p.Attachments) == 0) {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent, session_id, and text or attachments are required"}
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, p.ProjectPath); rpcErr != nil {
			return nil, rpcErr
		}
		if p.PermissionMode != nil && strings.EqualFold(strings.TrimSpace(*p.PermissionMode), "full-access") && !tc.guard.AllowFullAccess(p.Agent) {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "full-access permission mode is disabled by local machine policy"}
		}
		if p.Model != nil {
			if rpcErr := tc.guard.ValidateModel(p.Agent, *p.Model); rpcErr != nil {
				return nil, rpcErr
			}
		}
		if p.AgentMode != nil {
			if rpcErr := tc.guard.ValidateAgentMode(p.Agent, *p.AgentMode); rpcErr != nil {
				return nil, rpcErr
			}
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}
		}
		resp, rpcErr := sp.SendPrompt(ctx, p.Agent, p.SessionID, p.Text, p.Attachments, runtime.ConfigPatch{
			PermissionMode: p.PermissionMode,
			Model:          p.Model,
			Effort:         p.Effort,
			AgentMode:      p.AgentMode,
		})
		if rpcErr != nil {
			return nil, rpcErr
		}
		targetID := p.SessionID
		if resp != nil && strings.TrimSpace(resp.ReboundSessionID) != "" {
			targetID = strings.TrimSpace(resp.ReboundSessionID)
		}
		if tc.state != nil {
			_ = tc.state.MarkRemoteOrigin(p.Agent, targetID, true)
		}
		if resp == nil {
			resp = &protocol.SendPromptResponse{OK: true}
		}
		return resp, nil

	case protocol.ActionCreateSession:
		var p struct {
			Agent          string                      `json:"agent"`
			ProjectPath    string                      `json:"project_path"`
			Text           string                      `json:"text"`
			Attachments    []protocol.PromptAttachment `json:"attachments,omitempty"`
			PermissionMode *string                     `json:"permission_mode,omitempty"`
			Model          *string                     `json:"model,omitempty"`
			Effort         *string                     `json:"effort,omitempty"`
			AgentMode      *string                     `json:"agent_mode,omitempty"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid create_session"}
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.ProjectPath = strings.TrimSpace(p.ProjectPath)
		if p.Agent == "" || p.ProjectPath == "" || (strings.TrimSpace(p.Text) == "" && len(p.Attachments) == 0) {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent, project_path, and text or attachments are required"}
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, p.ProjectPath); rpcErr != nil {
			return nil, rpcErr
		}
		if p.PermissionMode != nil && strings.EqualFold(strings.TrimSpace(*p.PermissionMode), "full-access") && !tc.guard.AllowFullAccess(p.Agent) {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "full-access permission mode is disabled by local machine policy"}
		}
		if p.Model != nil {
			if rpcErr := tc.guard.ValidateModel(p.Agent, *p.Model); rpcErr != nil {
				return nil, rpcErr
			}
		}
		if p.AgentMode != nil {
			if rpcErr := tc.guard.ValidateAgentMode(p.Agent, *p.AgentMode); rpcErr != nil {
				return nil, rpcErr
			}
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}
		}
		sess, rpcErr := sp.CreateSession(ctx, p.Agent, p.ProjectPath, p.Text, p.Attachments, runtime.ConfigPatch{
			PermissionMode: p.PermissionMode,
			Model:          p.Model,
			Effort:         p.Effort,
			AgentMode:      p.AgentMode,
		})
		if rpcErr != nil {
			return nil, rpcErr
		}
		if tc.state != nil && sess != nil && sess.SessionID != "" {
			_ = tc.state.MarkRemoteOrigin(p.Agent, sess.SessionID, true)
		}
		return sess, nil

	case protocol.ActionAbortSession:
		var p struct {
			Agent     string `json:"agent"`
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid abort_session"}
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		if p.Agent == "" || p.SessionID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent and session_id are required"}
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, ""); rpcErr != nil {
			return nil, rpcErr
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}
		}
		if rpcErr := sp.AbortSession(ctx, p.Agent, p.SessionID); rpcErr != nil {
			return nil, rpcErr
		}
		return map[string]any{"ok": true}, nil

	case protocol.ActionCancelQueuedPrompt:
		var p protocol.QueuedPromptActionRequest
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid cancel_queued_prompt"}
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		p.QueueID = strings.TrimSpace(p.QueueID)
		if p.Agent == "" || p.SessionID == "" || p.QueueID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent, session_id, and queue_id are required"}
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, ""); rpcErr != nil {
			return nil, rpcErr
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}
		}
		return sp.CancelQueuedPrompt(ctx, p.Agent, p.SessionID, p.QueueID)

	case protocol.ActionInsertQueuedPrompt:
		var p protocol.QueuedPromptActionRequest
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid insert_queued_prompt"}
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		p.QueueID = strings.TrimSpace(p.QueueID)
		if p.Agent == "" || p.SessionID == "" || p.QueueID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent, session_id, and queue_id are required"}
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, ""); rpcErr != nil {
			return nil, rpcErr
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}
		}
		return sp.InsertQueuedPrompt(ctx, p.Agent, p.SessionID, p.QueueID)

	case protocol.ActionCreateTask:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.CreateTaskRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid create_task payload"}
		}
		t, err := th.CreateTask(ctx, req, "owner")
		if err != nil {
			return nil, toRPCError(err)
		}
		return t, nil

	case protocol.ActionCancelTask:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.CancelTaskRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.TaskID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_id is required"}
		}
		t, err := th.CancelTask(ctx, strings.TrimSpace(req.TaskID), req.Reason)
		if err != nil {
			return nil, toRPCError(err)
		}
		return t, nil

	case protocol.ActionRetryTask:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.RetryTaskRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.TaskID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_id is required"}
		}
		t, err := th.RetryTask(ctx, strings.TrimSpace(req.TaskID))
		if err != nil {
			return nil, toRPCError(err)
		}
		return t, nil

	case protocol.ActionResumeTask:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.ResumeTaskRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.TaskID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_id is required"}
		}
		t, err := th.ResumeTask(ctx, strings.TrimSpace(req.TaskID), req.Note)
		if err != nil {
			return nil, toRPCError(err)
		}
		return t, nil

	case protocol.ActionResolveTaskAsk:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.ResolveTaskAskRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.AskID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "ask_id is required"}
		}
		t, err := th.ResolveAsk(ctx, req, "owner")
		if err != nil {
			return nil, toRPCError(err)
		}
		return t, nil

	case protocol.ActionTrustBot:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.TrustBotRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.BotID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "bot_id is required"}
		}
		summary, err := th.TrustBot(ctx, req, "owner")
		if err != nil {
			return nil, toRPCError(err)
		}
		return summary, nil

	case protocol.ActionSetBotEnabled:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.SetBotEnabledRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.BotID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "bot_id is required"}
		}
		if err := th.SetBotEnabled(ctx, req); err != nil {
			return nil, toRPCError(err)
		}
		return map[string]any{"ok": true}, nil

	case protocol.ActionInitBotPack:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.InitBotPackRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.Pack) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "pack is required"}
		}
		resp, err := th.InitPack(ctx, req, "owner")
		if err != nil {
			return nil, toRPCError(err)
		}
		return resp, nil

	case protocol.ActionCleanupWorktree:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.CleanupWorktreeRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.WorktreePath) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "worktree_path is required"}
		}
		if err := th.CleanupWorktree(ctx, req); err != nil {
			return nil, toRPCError(err)
		}
		return map[string]any{"ok": true}, nil

	case protocol.ActionSaveBotMemory:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.SaveBotMemoryRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.BotID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "bot_id is required"}
		}
		resp, err := th.SaveBotMemory(ctx, req)
		if err != nil {
			return nil, toRPCError(err)
		}
		return resp, nil

	case protocol.ActionArchiveTasks:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.ArchiveTasksRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid archive_tasks payload"}
		}
		resp, err := th.ArchiveTasks(ctx, req)
		if err != nil {
			return nil, toRPCError(err)
		}
		return resp, nil

	case protocol.ActionCreateTaskGroup:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.CreateTaskGroupRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid create_task_group payload"}
		}
		resp, err := th.CreateTaskGroup(ctx, req, "owner")
		if err != nil {
			return nil, toRPCError(err)
		}
		return resp, nil

	case protocol.ActionApproveTaskGroup:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.ApproveTaskGroupRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.TaskGroupID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_group_id is required"}
		}
		resp, err := th.ApproveTaskGroup(ctx, req, "owner")
		if err != nil {
			return nil, toRPCError(err)
		}
		return resp, nil

	case protocol.ActionUpdateTaskGroup:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.UpdateTaskGroupRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.TaskGroupID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_group_id is required"}
		}
		resp, err := th.UpdateTaskGroup(ctx, req)
		if err != nil {
			return nil, toRPCError(err)
		}
		return resp, nil

	case protocol.ActionCancelTaskGroup:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.CancelTaskGroupRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.TaskGroupID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_group_id is required"}
		}
		resp, err := th.CancelTaskGroup(ctx, req)
		if err != nil {
			return nil, toRPCError(err)
		}
		return resp, nil

	case protocol.ActionArchiveTaskGroup:
		th := tc.taskHub()
		if th == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "task hub not configured"}
		}
		var req protocol.ArchiveTaskGroupRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil || strings.TrimSpace(req.TaskGroupID) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_group_id is required"}
		}
		resp, err := th.ArchiveTaskGroup(ctx, req)
		if err != nil {
			return nil, toRPCError(err)
		}
		return resp, nil

	case protocol.ActionSyncMachineSkills:
		sm := tc.skillsManager()
		if sm == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "skills manager not configured"}
		}
		var req protocol.SyncMachineSkillsRequest
		if len(env.Payload) > 0 && string(bytes.TrimSpace(env.Payload)) != "null" {
			if err := json.Unmarshal(env.Payload, &req); err != nil {
				return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid sync_machine_skills payload"}
			}
		}
		resp, err := sm.Sync(req.Agents)
		if err != nil {
			return nil, toRPCError(err)
		}
		return resp, nil

	case protocol.ActionUninstallMachineSkills:
		sm := tc.skillsManager()
		if sm == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "skills manager not configured"}
		}
		var req protocol.UninstallMachineSkillsRequest
		if len(env.Payload) > 0 && string(bytes.TrimSpace(env.Payload)) != "null" {
			if err := json.Unmarshal(env.Payload, &req); err != nil {
				return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid uninstall_machine_skills payload"}
			}
		}
		resp, err := sm.Uninstall(req.Agents)
		if err != nil {
			return nil, toRPCError(err)
		}
		return resp, nil

	case protocol.ActionSelfUpdate:
		upd := tc.selfUpdater()
		if upd == nil {
			tc.guard.RecordAudit(protocol.ActionSelfUpdate, "rejected", "updater_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrUpdateNotSupported, Message: "self-updater not configured"}
		}
		var req protocol.SelfUpdateRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(protocol.ActionSelfUpdate, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid self_update payload"}
		}
		req.Channel = strings.TrimSpace(req.Channel)
		req.Version = strings.TrimSpace(req.Version)
		req.Commit = strings.TrimSpace(req.Commit)
		req.AssetURL = strings.TrimSpace(req.AssetURL)
		req.SHA256 = strings.TrimSpace(req.SHA256)
		if req.Channel == "" || req.Version == "" || req.AssetURL == "" || req.SHA256 == "" {
			tc.guard.RecordAudit(protocol.ActionSelfUpdate, "failed", "missing_required_fields")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "channel, version, asset_url, and sha256 are required"}
		}
		if req.Channel != "release" && req.Channel != "dev" {
			tc.guard.RecordAudit(protocol.ActionSelfUpdate, "failed", "invalid_channel="+req.Channel)
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "channel must be release or dev"}
		}
		res, err := upd.Apply(ctx, updater.ApplyParams{
			Channel:  req.Channel,
			Version:  req.Version,
			Commit:   req.Commit,
			AssetURL: req.AssetURL,
			SHA256:   req.SHA256,
		})
		if err != nil {
			switch {
			case errors.Is(err, updater.ErrInProgress):
				tc.guard.RecordAudit(protocol.ActionSelfUpdate, "rejected", fmt.Sprintf("in_progress version=%s", req.Version))
				return nil, &protocol.RPCError{Code: protocol.ErrUpdateInProgress, Message: err.Error()}
			case errors.Is(err, updater.ErrNotSupported):
				tc.guard.RecordAudit(protocol.ActionSelfUpdate, "rejected", fmt.Sprintf("not_supported version=%s", req.Version))
				return nil, &protocol.RPCError{Code: protocol.ErrUpdateNotSupported, Message: err.Error()}
			default:
				tc.guard.RecordAudit(protocol.ActionSelfUpdate, "failed", fmt.Sprintf("version=%s err=%s", req.Version, err.Error()))
				return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
			}
		}
		tc.guard.RecordAudit(protocol.ActionSelfUpdate, "ok", fmt.Sprintf("previous=%s target=%s commit=%s sha256=%s", res.PreviousVersion, res.TargetVersion, req.Commit, req.SHA256))
		return &protocol.SelfUpdateResponse{
			Status:          res.Status,
			PreviousVersion: res.PreviousVersion,
			TargetVersion:   res.TargetVersion,
		}, nil

	case protocol.ActionSetMachineNetworkConfig:
		set := tc.networkConfigSetter()
		if set == nil {
			tc.guard.RecordAudit(protocol.ActionSetMachineNetworkConfig, "rejected", "network_config_not_configured")
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "network config not configured"}
		}
		var req protocol.SetMachineNetworkConfigPayload
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			tc.guard.RecordAudit(protocol.ActionSetMachineNetworkConfig, "failed", "invalid_payload")
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid set_machine_network_config payload"}
		}
		view, rpcErr := set(req)
		if rpcErr != nil {
			maskedProxy, _ := updater.RedactProxyURL(req.ProxyURL)
			safeErr := redactSecretFromText(rpcErr.Message, req.ProxyURL)
			safeRPCErr := &protocol.RPCError{Code: rpcErr.Code, Message: safeErr}
			tc.guard.RecordAudit(
				protocol.ActionSetMachineNetworkConfig,
				"failed",
				formatNetworkAuditDetail(req.Mode, maskedProxy, req.MirrorURL, req.ApplyToRuntimes, safeErr),
			)
			return nil, safeRPCErr
		}
		maskedProxy, _ := updater.RedactProxyURL(view.ProxyURL)
		tc.guard.RecordAudit(
			protocol.ActionSetMachineNetworkConfig,
			"ok",
			formatNetworkAuditDetail(view.Mode, maskedProxy, view.MirrorURL, view.ApplyToRuntimes, ""),
		)
		return view, nil

	default:
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "unsupported write action"}
	}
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
