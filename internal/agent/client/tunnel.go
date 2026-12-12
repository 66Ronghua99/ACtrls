package client

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/cory/actrls/internal/agent/config"
	"github.com/cory/actrls/internal/agent/files"
	"github.com/cory/actrls/internal/agent/guard"
	"github.com/cory/actrls/internal/agent/store"
	"github.com/cory/actrls/internal/agent/tmux"
	"github.com/cory/actrls/internal/crypto"
	"github.com/cory/actrls/internal/protocol"
)

const (
	maxConcurrentRPCs = 32
	dialTimeout       = 15 * time.Second
	handshakeTimeout  = 10 * time.Second
	writeTimeout      = 10 * time.Second
	rpcTimeout        = 25 * time.Second
	pingInterval      = 25 * time.Second
	pingTimeout       = 10 * time.Second
	agentReadLimit    = 4 << 20
	initialBackoff    = time.Second
	maxBackoff        = 30 * time.Second
)

// TmuxController abstracts tmux pane inspection and bounded key injection (implemented by *tmux.Bridge).
type TmuxController interface {
	Available() bool
	ListPanes(ctx context.Context) ([]tmux.PaneInfo, error)
	CaptureTail(ctx context.Context, paneID string, lines int) (string, error)
	SendQuickKey(ctx context.Context, paneID, key string) error
}

// SessionProvider abstracts CLI adapter session operations (implemented by AdapterManager).
type SessionProvider interface {
	ListSessions(ctx context.Context) ([]protocol.SessionSummary, error)
	ReadMessages(ctx context.Context, agentType, sessionID string, beforeSeq int64, limit int) ([]protocol.ContentMessage, error)
	SendPrompt(ctx context.Context, agentType, sessionID, text, permMode string, useTmux bool) *protocol.RPCError
	CreateSession(ctx context.Context, agentType, projectPath, text, permMode string, useTmux bool) (*protocol.SessionSummary, *protocol.RPCError)
	AbortSession(ctx context.Context, agentType, sessionID string) *protocol.RPCError
	CloseManagedTmuxPane(ctx context.Context, agentType, sessionID, paneID string) *protocol.RPCError
}

type stateChangeNotifier interface {
	NotifySessionStateChanged(ctx context.Context, agentType, sessionID string) bool
}

type activeConn struct {
	conn    *websocket.Conn
	ctx     context.Context
	writeMu sync.Mutex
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

	mu     sync.Mutex
	active *activeConn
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
	}
}

// SetSessionProvider binds or replaces the SessionProvider safely at runtime.
func (tc *TunnelClient) SetSessionProvider(sp SessionProvider) {
	tc.spMu.Lock()
	tc.sessions = sp
	tc.spMu.Unlock()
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
	backoff := initialBackoff
	for {
		connected, err := tc.connectAndServe(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if connected {
			backoff = initialBackoff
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
	b, err := marshalNoEscape(f)
	if err != nil {
		return err
	}
	ac.writeMu.Lock()
	defer ac.writeMu.Unlock()
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}

	wctx, cancel := context.WithTimeout(ac.ctx, writeTimeout)
	defer cancel()
	return ac.conn.Write(wctx, websocket.MessageText, b)
}

func (tc *TunnelClient) connectAndServe(ctx context.Context) (bool, error) {
	dialCtx, dialCancel := context.WithTimeout(ctx, dialTimeout)
	conn, _, err := websocket.Dial(dialCtx, tc.wsURL(), nil)
	dialCancel()
	if err != nil {
		return false, err
	}
	conn.SetReadLimit(agentReadLimit)

	var wg sync.WaitGroup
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
		wg.Wait()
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
	arPayload, err := json.Marshal(protocol.AuthResponse{
		MachineID: tc.cfg.MachineID,
		Nonce:     chal.Nonce,
		Timestamp: chal.Timestamp,
		Signature: sig,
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
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(pingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-connCtx.Done():
				return
			case <-ticker.C:
				pctx, pcancel := context.WithTimeout(connCtx, pingTimeout)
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

	sem := make(chan struct{}, maxConcurrentRPCs)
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
			wg.Add(1)
			go func(req protocol.WireFrame) {
				defer wg.Done()
				defer func() { <-sem }()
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
	rpcCtx, rpcCancel := context.WithTimeout(connCtx, rpcTimeout)
	defer rpcCancel()

	payload, rpcErr := tc.dispatch(rpcCtx, req.Action, req.Payload)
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
	_ = tc.writeFrameTo(connCtx, ac, resp)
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
		allowManagedTmux := tc.cfg != nil && tc.cfg.IsManagedTmuxAllowed()
		sp := tc.sessionProvider()
		if sp == nil {
			return map[string]any{
				"mode":               mode,
				"sessions":           []protocol.SessionSummary{},
				"tmux_available":     tmuxAvailable,
				"allow_managed_tmux": allowManagedTmux,
			}, nil
		}
		list, err := sp.ListSessions(ctx)
		if err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
		}
		if list == nil {
			list = []protocol.SessionSummary{}
		}
		return map[string]any{
			"mode":               mode,
			"sessions":           list,
			"tmux_available":     tmuxAvailable,
			"allow_managed_tmux": allowManagedTmux,
		}, nil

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

	case protocol.ActionTmuxClosePane:
		var p struct {
			Agent     string `json:"agent"`
			SessionID string `json:"session_id"`
			PaneID    string `json:"pane_id"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid tmux_close_pane"}
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		p.PaneID = strings.TrimSpace(p.PaneID)
		if p.Agent == "" || p.SessionID == "" || p.PaneID == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent, session_id, and pane_id are required"}
		}
		if err := tmux.ValidatePaneID(p.PaneID); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, ""); rpcErr != nil {
			return nil, rpcErr
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}
		}
		if rpcErr := sp.CloseManagedTmuxPane(ctx, p.Agent, p.SessionID, p.PaneID); rpcErr != nil {
			return nil, rpcErr
		}
		return map[string]any{"ok": true}, nil

	case protocol.ActionSendPrompt:
		var p struct {
			Agent          string `json:"agent"`
			SessionID      string `json:"session_id"`
			ProjectPath    string `json:"project_path"`
			Text           string `json:"text"`
			PermissionMode string `json:"permission_mode"`
			UseTmux        bool   `json:"use_tmux"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid send_prompt"}
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.SessionID = strings.TrimSpace(p.SessionID)
		p.ProjectPath = strings.TrimSpace(p.ProjectPath)
		p.PermissionMode = strings.TrimSpace(p.PermissionMode)
		if p.Agent == "" || p.SessionID == "" || strings.TrimSpace(p.Text) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent, session_id, and text are required"}
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, p.ProjectPath); rpcErr != nil {
			return nil, rpcErr
		}
		if strings.EqualFold(p.PermissionMode, "full-access") && !tc.guard.AllowFullAccess(p.Agent) {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "full-access permission mode is disabled by local machine policy"}
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}
		}
		if tc.state != nil {
			_ = tc.state.MarkRemoteOrigin(p.Agent, p.SessionID, true)
		}
		if rpcErr := sp.SendPrompt(ctx, p.Agent, p.SessionID, p.Text, p.PermissionMode, p.UseTmux); rpcErr != nil {
			return nil, rpcErr
		}
		return map[string]any{"ok": true}, nil

	case protocol.ActionCreateSession:
		var p struct {
			Agent          string `json:"agent"`
			ProjectPath    string `json:"project_path"`
			Text           string `json:"text"`
			PermissionMode string `json:"permission_mode"`
			UseTmux        bool   `json:"use_tmux"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid create_session"}
		}
		p.Agent = strings.TrimSpace(p.Agent)
		p.ProjectPath = strings.TrimSpace(p.ProjectPath)
		p.PermissionMode = strings.TrimSpace(p.PermissionMode)
		if p.Agent == "" || p.ProjectPath == "" || strings.TrimSpace(p.Text) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "agent, project_path, and text are required"}
		}
		if rpcErr := tc.guard.ValidateCLIAndPath(p.Agent, p.ProjectPath); rpcErr != nil {
			return nil, rpcErr
		}
		if strings.EqualFold(p.PermissionMode, "full-access") && !tc.guard.AllowFullAccess(p.Agent) {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "full-access permission mode is disabled by local machine policy"}
		}
		sp := tc.sessionProvider()
		if sp == nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session provider not configured"}
		}
		sess, rpcErr := sp.CreateSession(ctx, p.Agent, p.ProjectPath, p.Text, p.PermissionMode, p.UseTmux)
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
