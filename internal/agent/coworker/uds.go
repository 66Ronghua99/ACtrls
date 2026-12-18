package coworker

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/66Ronghua99/Hydra/internal/protocol"
)

const (
	maxCoworkerUDSBodyBytes = 1 << 20 // 1 MiB

	HeaderRoomToken  = "X-Hydra-Room-Token"
	HeaderRoomID     = "X-Hydra-Room-Id"
	HeaderCoworkerID = "X-Hydra-Coworker-Id"
)

// UDSServer exposes the local HTTP-over-Unix-Socket API (~/.hydra/coworker.sock)
// used by `hydra coworker` CLI commands inside Coworker sessions.
type UDSServer struct {
	sockPath  string
	mgr       *Manager
	mu        sync.Mutex
	ln        net.Listener
	srv       *http.Server
	closedCh  chan struct{}
	closeOnce sync.Once
}

// NewUDSServer constructs a Coworker UDS server bound to sockPath (defaulting to mgr.SockPath()).
func NewUDSServer(sockPath string, mgr *Manager) *UDSServer {
	sp := strings.TrimSpace(sockPath)
	if sp == "" && mgr != nil {
		sp = mgr.SockPath()
	}
	return &UDSServer{
		sockPath: sp,
		mgr:      mgr,
		closedCh: make(chan struct{}),
	}
}

// SockPath returns the Unix socket filesystem path.
func (u *UDSServer) SockPath() string {
	return u.sockPath
}

// Handler returns the HTTP handler for testing or serving over the Unix socket.
func (u *UDSServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/coworker/send", u.handleSend)
	mux.HandleFunc("/v1/coworker/inbox", u.handleInbox)
	mux.HandleFunc("/v1/coworker/refresh", u.handleRefresh)
	mux.HandleFunc("/v1/coworker/memory", u.handleMemory)
	mux.HandleFunc("/v1/coworker/idle", u.handleIdle)
	mux.HandleFunc("/v1/coworker/complete", u.handleComplete)
	return mux
}

// Start creates the 0700 parent directory and 0600 Unix domain socket (refusing
// to overwrite any existing non-socket file) and begins serving requests.
func (u *UDSServer) Start(ctx context.Context) error {
	if strings.TrimSpace(u.sockPath) == "" {
		return fmt.Errorf("%w: uds socket path must not be empty", ErrInvalidInput)
	}
	if u.mgr == nil {
		return fmt.Errorf("%w: coworker manager is required", ErrInvalidInput)
	}
	dir := filepath.Dir(u.sockPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("mkdir coworker uds dir: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("chmod coworker uds dir: %w", err)
	}
	if info, err := os.Lstat(u.sockPath); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return fmt.Errorf("refusing to overwrite non-socket file at %q", u.sockPath)
		}
		if err := os.Remove(u.sockPath); err != nil {
			return fmt.Errorf("remove stale coworker socket: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("lstat coworker socket: %w", err)
	}

	ln, err := net.Listen("unix", u.sockPath)
	if err != nil {
		return fmt.Errorf("listen unix %s: %w", u.sockPath, err)
	}
	if err := os.Chmod(u.sockPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(u.sockPath)
		return fmt.Errorf("chmod coworker unix socket: %w", err)
	}

	srv := &http.Server{
		Handler:           u.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	u.mu.Lock()
	u.ln = ln
	u.srv = srv
	u.mu.Unlock()

	go func() {
		select {
		case <-ctx.Done():
			_ = u.Close()
		case <-u.closedCh:
		}
	}()
	go func() {
		_ = srv.Serve(ln)
	}()
	return nil
}

// Close gracefully shuts down the UDS server and removes its socket file.
func (u *UDSServer) Close() error {
	u.closeOnce.Do(func() {
		close(u.closedCh)
	})
	u.mu.Lock()
	srv := u.srv
	ln := u.ln
	u.srv = nil
	u.ln = nil
	u.mu.Unlock()

	if srv != nil {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(shutCtx)
		cancel()
	}
	if ln != nil {
		_ = ln.Close()
	}
	if info, err := os.Lstat(u.sockPath); err == nil && info.Mode()&os.ModeSocket != 0 {
		_ = os.Remove(u.sockPath)
	}
	return nil
}

type coworkerAuthContext struct {
	roomID     string
	coworkerID string
}

// authenticate verifies X-Hydra-Room-Token, X-Hydra-Room-Id, and X-Hydra-Coworker-Id
// using constant-time token comparison and Workroom membership verification.
func (u *UDSServer) authenticate(w http.ResponseWriter, r *http.Request) (coworkerAuthContext, bool) {
	if r.Method != http.MethodPost {
		writeCoworkerUDSJSON(w, http.StatusMethodNotAllowed, map[string]string{
			"code":  string(protocol.ErrBadRequest),
			"error": "method not allowed",
		})
		return coworkerAuthContext{}, false
	}

	token := strings.TrimSpace(r.Header.Get(HeaderRoomToken))
	roomID := strings.TrimSpace(r.Header.Get(HeaderRoomID))
	coworkerID := strings.TrimSpace(r.Header.Get(HeaderCoworkerID))

	if token == "" || roomID == "" || coworkerID == "" {
		writeCoworkerUDSJSON(w, http.StatusUnauthorized, map[string]string{
			"code":  string(protocol.ErrUnauthorized),
			"error": "missing required coworker authentication headers",
		})
		return coworkerAuthContext{}, false
	}
	if err := ValidateRoomID(roomID); err != nil {
		writeCoworkerUDSJSON(w, http.StatusUnauthorized, map[string]string{
			"code":  string(protocol.ErrUnauthorized),
			"error": "invalid room id",
		})
		return coworkerAuthContext{}, false
	}
	if err := ValidateCoworkerID(coworkerID); err != nil {
		writeCoworkerUDSJSON(w, http.StatusUnauthorized, map[string]string{
			"code":  string(protocol.ErrUnauthorized),
			"error": "invalid coworker id",
		})
		return coworkerAuthContext{}, false
	}

	expectedToken, err := u.mgr.Store().GetWorkroomToken(roomID)
	if err != nil {
		writeCoworkerUDSJSON(w, http.StatusUnauthorized, map[string]string{
			"code":  string(protocol.ErrUnauthorized),
			"error": "invalid room credentials",
		})
		return coworkerAuthContext{}, false
	}
	if len(expectedToken) != len(token) || subtle.ConstantTimeCompare([]byte(expectedToken), []byte(token)) != 1 {
		writeCoworkerUDSJSON(w, http.StatusUnauthorized, map[string]string{
			"code":  string(protocol.ErrUnauthorized),
			"error": "invalid room token",
		})
		return coworkerAuthContext{}, false
	}

	if _, err := u.mgr.Store().GetWorkroomMember(roomID, coworkerID); err != nil {
		writeCoworkerUDSJSON(w, http.StatusForbidden, map[string]string{
			"code":  string(protocol.ErrUnauthorized),
			"error": "coworker is not a member of this workroom",
		})
		return coworkerAuthContext{}, false
	}

	return coworkerAuthContext{
		roomID:     roomID,
		coworkerID: coworkerID,
	}, true
}

func (u *UDSServer) handleSend(w http.ResponseWriter, r *http.Request) {
	auth, ok := u.authenticate(w, r)
	if !ok {
		return
	}
	var req struct {
		To       []string `json:"to"`
		Kind     string   `json:"kind,omitempty"`
		Body     string   `json:"body"`
		RefMsgID int64    `json:"ref_msg_id,omitempty"`
	}
	if err := decodeCoworkerUDSJSON(r, &req); err != nil {
		writeCoworkerUDSError(w, fmt.Errorf("%w: %v", ErrInvalidInput, err))
		return
	}

	res, err := u.mgr.SendFromCoworker(r.Context(), auth.roomID, auth.coworkerID, req.To, req.Kind, req.Body, req.RefMsgID)
	if err != nil {
		writeCoworkerUDSError(w, err)
		return
	}
	writeCoworkerUDSJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"message_id":     res.MessageID,
		"unread_count":   res.UnreadCount,
		"unread_preview": res.UnreadPreview,
	})
}

func (u *UDSServer) handleInbox(w http.ResponseWriter, r *http.Request) {
	auth, ok := u.authenticate(w, r)
	if !ok {
		return
	}
	var req struct {
		Peek  bool `json:"peek,omitempty"`
		Limit int  `json:"limit,omitempty"`
	}
	if err := decodeCoworkerUDSJSON(r, &req); err != nil {
		writeCoworkerUDSError(w, fmt.Errorf("%w: %v", ErrInvalidInput, err))
		return
	}

	res, err := u.mgr.InboxForCoworker(auth.roomID, auth.coworkerID, req.Peek, req.Limit)
	if err != nil {
		writeCoworkerUDSError(w, err)
		return
	}
	writeCoworkerUDSJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"messages":         res.Messages,
		"last_read_msg_id": res.LastReadMsgID,
	})
}

func (u *UDSServer) handleRefresh(w http.ResponseWriter, r *http.Request) {
	auth, ok := u.authenticate(w, r)
	if !ok {
		return
	}
	var req struct {
		Summary        string `json:"summary"`
		ContinuePrompt string `json:"continue_prompt,omitempty"`
	}
	if err := decodeCoworkerUDSJSON(r, &req); err != nil {
		writeCoworkerUDSError(w, fmt.Errorf("%w: %v", ErrInvalidInput, err))
		return
	}

	if err := u.mgr.RequestRefresh(r.Context(), auth.roomID, auth.coworkerID, req.Summary, req.ContinuePrompt); err != nil {
		writeCoworkerUDSError(w, err)
		return
	}
	writeCoworkerUDSJSON(w, http.StatusOK, map[string]any{
		"ok": true,
	})
}

func (u *UDSServer) handleMemory(w http.ResponseWriter, r *http.Request) {
	auth, ok := u.authenticate(w, r)
	if !ok {
		return
	}
	var req struct {
		Action string `json:"action"`
		Entry  string `json:"entry,omitempty"`
	}
	if err := decodeCoworkerUDSJSON(r, &req); err != nil {
		writeCoworkerUDSError(w, fmt.Errorf("%w: %v", ErrInvalidInput, err))
		return
	}

	mem, err := u.mgr.CoworkerMemory(auth.roomID, auth.coworkerID, req.Action, req.Entry)
	if err != nil {
		writeCoworkerUDSError(w, err)
		return
	}
	writeCoworkerUDSJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"memory_md": mem,
	})
}

func (u *UDSServer) handleIdle(w http.ResponseWriter, r *http.Request) {
	auth, ok := u.authenticate(w, r)
	if !ok {
		return
	}
	var req struct{}
	if err := decodeCoworkerUDSJSON(r, &req); err != nil {
		writeCoworkerUDSError(w, fmt.Errorf("%w: %v", ErrInvalidInput, err))
		return
	}

	if err := u.mgr.MarkCoworkerIdle(auth.roomID, auth.coworkerID); err != nil {
		writeCoworkerUDSError(w, err)
		return
	}
	writeCoworkerUDSJSON(w, http.StatusOK, map[string]any{
		"ok": true,
	})
}

func (u *UDSServer) handleComplete(w http.ResponseWriter, r *http.Request) {
	auth, ok := u.authenticate(w, r)
	if !ok {
		return
	}
	var req struct {
		Summary string `json:"summary"`
	}
	if err := decodeCoworkerUDSJSON(r, &req); err != nil {
		writeCoworkerUDSError(w, fmt.Errorf("%w: %v", ErrInvalidInput, err))
		return
	}

	room, err := u.mgr.CompleteWorkroom(r.Context(), auth.roomID, auth.coworkerID, req.Summary)
	if err != nil {
		writeCoworkerUDSError(w, err)
		return
	}
	writeCoworkerUDSJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"workroom": room,
	})
}

func decodeCoworkerUDSJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, maxCoworkerUDSBodyBytes+1))
	if err != nil {
		return err
	}
	if len(body) > maxCoworkerUDSBodyBytes {
		return fmt.Errorf("request body exceeds 1 MiB limit")
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return nil
	}
	return json.Unmarshal(body, dst)
}

func writeCoworkerUDSJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeCoworkerUDSError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	code := string(protocol.ErrInternal)
	switch {
	case errors.Is(err, ErrInvalidInput):
		status = http.StatusBadRequest
		code = string(protocol.ErrBadRequest)
	case errors.Is(err, ErrNotFound):
		status = http.StatusNotFound
		code = string(protocol.ErrNotFound)
	case errors.Is(err, ErrReadOnly), errors.Is(err, ErrUntrusted):
		status = http.StatusForbidden
		code = string(protocol.ErrUnauthorized)
	case errors.Is(err, ErrConflict):
		status = http.StatusConflict
		code = string(protocol.ErrSessionBusy)
	}
	writeCoworkerUDSJSON(w, status, map[string]string{
		"code":  code,
		"error": err.Error(),
	})
}
