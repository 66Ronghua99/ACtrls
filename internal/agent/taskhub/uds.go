package taskhub

import (
	"context"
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

const maxUDSBodyBytes = 1 << 20 // 1 MiB

// UDSMode controls which endpoints are exposed on a Unix socket:
// - "run": strictly /v1/run/* (all HYDRA_RUN_TOKEN authenticated) for Bot subprocesses.
// - "control": discovery + untrusted pack init (auto_trust forced false) + trusted-bot task create
//              (privileged admin operations like trust_bot, save_bot_memory, worktree cleanup, and purge
//               require Owner Ed25519 signature over Hub or local physical `agent-server bot-trust`).
const (
	UDSModeControl = "control"
	UDSModeRun     = "run"
)

type UDSServer struct {
	sockPath string
	mode     string
	mgr      *Manager
	mu       sync.Mutex
	ln       net.Listener
	srv      *http.Server
	closedCh chan struct{}
	closeOnce sync.Once
}

func NewUDSServer(sockPath string, mgr *Manager) *UDSServer {
	return NewUDSServerWithMode(sockPath, UDSModeControl, mgr)
}

func NewRunUDSServer(sockPath string, mgr *Manager) *UDSServer {
	return NewUDSServerWithMode(sockPath, UDSModeRun, mgr)
}

func NewUDSServerWithMode(sockPath, mode string, mgr *Manager) *UDSServer {
	if mode != UDSModeRun {
		mode = UDSModeControl
	}
	return &UDSServer{
		sockPath: sockPath,
		mode:     mode,
		mgr:      mgr,
		closedCh: make(chan struct{}),
	}
}

func (u *UDSServer) SockPath() string {
	return u.sockPath
}

func (u *UDSServer) Handler() http.Handler {
	mux := http.NewServeMux()
	// Token-gated Bot run endpoints (available on run.sock and control.sock when presenting a valid run token)
	mux.HandleFunc("/v1/run/progress", u.handleRunProgress)
	mux.HandleFunc("/v1/run/emit", u.handleRunEmit)
	mux.HandleFunc("/v1/run/ask", u.handleRunAsk)
	mux.HandleFunc("/v1/run/complete", u.handleRunComplete)

	if u.mode == UDSModeRun {
		return mux
	}

	// Non-privileged discovery, untrusted draft scaffolding, and trusted-bot task dispatch.
	// Privileged admin actions (trust_bot, set_bot_enabled, save_bot_memory, worktree cleanup, purge)
	// are intentionally NOT exposed unauthenticated on this socket.
	mux.HandleFunc("/v1/bots", u.handleBots)
	mux.HandleFunc("/v1/bots/schema", u.handleBotSchema)
	mux.HandleFunc("/v1/bots/validate", u.handleValidate)
	mux.HandleFunc("/v1/bots/init", u.handleInitPack)
	mux.HandleFunc("/v1/bots/memory", u.handleBotMemoryReadOnly)
	mux.HandleFunc("/v1/task-types", u.handleTaskTypes)
	mux.HandleFunc("/v1/task-groups", u.handleTaskGroups)
	mux.HandleFunc("/v1/task-groups/", u.handleTaskGroupByID)
	mux.HandleFunc("/v1/tasks", u.handleTasks)
	mux.HandleFunc("/v1/tasks/metrics", u.handleMetrics)
	mux.HandleFunc("/v1/tasks/", u.handleTaskByID)
	mux.HandleFunc("/v1/worktrees", u.handleWorktrees)
	return mux
}

func (u *UDSServer) Start(ctx context.Context) error {
	if strings.TrimSpace(u.sockPath) == "" {
		return fmt.Errorf("uds socket path must not be empty")
	}
	dir := filepath.Dir(u.sockPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("mkdir uds dir: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("chmod uds dir: %w", err)
	}
	if info, err := os.Lstat(u.sockPath); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return fmt.Errorf("refusing to overwrite non-socket file at %q", u.sockPath)
		}
		if err := os.Remove(u.sockPath); err != nil {
			return fmt.Errorf("remove stale socket: %w", err)
		}
	}

	ln, err := net.Listen("unix", u.sockPath)
	if err != nil {
		return fmt.Errorf("listen unix %s: %w", u.sockPath, err)
	}
	if err := os.Chmod(u.sockPath, 0o600); err != nil {
		_ = ln.Close()
		return fmt.Errorf("chmod unix socket: %w", err)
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

func decodeUDSJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, maxUDSBodyBytes+1))
	if err != nil {
		return err
	}
	if len(body) > maxUDSBodyBytes {
		return fmt.Errorf("request body exceeds 1 MiB limit")
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return nil
	}
	return json.Unmarshal(body, dst)
}

func writeUDSJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeUDSError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	code := string(protocol.ErrInternal)
	msg := err.Error()
	var rpcErr *protocol.RPCError
	if errors.As(err, &rpcErr) {
		code = string(rpcErr.Code)
		msg = rpcErr.Message
		switch rpcErr.Code {
		case protocol.ErrBadRequest:
			status = http.StatusBadRequest
		case protocol.ErrUnauthorized, protocol.ErrPathForbidden, protocol.ErrMachineReadOnly:
			status = http.StatusForbidden
		case protocol.ErrNotFound:
			status = http.StatusNotFound
		case protocol.ErrSessionBusy:
			status = http.StatusConflict
		}
	}
	writeUDSJSON(w, status, map[string]string{"code": code, "error": msg})
}

func (u *UDSServer) requireRunToken(w http.ResponseWriter, r *http.Request) (*RunTokenContext, bool) {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(auth, "Bearer ") {
		writeUDSJSON(w, http.StatusUnauthorized, map[string]string{"code": string(protocol.ErrUnauthorized), "error": "missing run token"})
		return nil, false
	}
	tok := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	rc, ok := u.mgr.LookupRunToken(tok)
	if !ok {
		writeUDSJSON(w, http.StatusUnauthorized, map[string]string{"code": string(protocol.ErrUnauthorized), "error": "invalid or expired run token"})
		return nil, false
	}
	return rc, true
}

func (u *UDSServer) handleBots(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	proj := r.URL.Query().Get("project")
	resp, err := u.mgr.ListBots(r.Context(), proj)
	if err != nil {
		writeUDSError(w, err)
		return
	}
	writeUDSJSON(w, http.StatusOK, resp)
}

func (u *UDSServer) handleTaskTypes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	proj := r.URL.Query().Get("project")
	resp, err := u.mgr.ListBots(r.Context(), proj)
	if err != nil {
		writeUDSError(w, err)
		return
	}
	writeUDSJSON(w, http.StatusOK, map[string]any{"task_types": resp.TaskTypes})
}

func (u *UDSServer) handleValidate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ProjectRoot string `json:"project_root"`
	}
	if err := decodeUDSJSON(r, &req); err != nil {
		writeUDSJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	reg, rep, err := u.mgr.ValidateScope(req.ProjectRoot)
	if err != nil {
		writeUDSError(w, err)
		return
	}
	writeUDSJSON(w, http.StatusOK, map[string]any{
		"scope_root": reg.ScopeRoot,
		"is_git":     reg.IsGitRepo,
		"valid":      rep.Valid,
		"errors":     rep.Errors,
		"warnings":   rep.Warnings,
		"groups":     reg.Groups,
	})
}

// handleInitPack scaffolds untrusted draft files only (AutoTrust is strictly forced false on UDS).
func (u *UDSServer) handleInitPack(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req protocol.InitBotPackRequest
	if err := decodeUDSJSON(r, &req); err != nil {
		writeUDSJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	req.AutoTrust = false
	resp, err := u.mgr.InitPack(r.Context(), req, "local-cli")
	if err != nil {
		writeUDSError(w, err)
		return
	}
	writeUDSJSON(w, http.StatusOK, resp)
}

func (u *UDSServer) handleBotMemoryReadOnly(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	resp, err := u.mgr.GetBotMemory(r.Context(), r.URL.Query().Get("project"), r.URL.Query().Get("bot_id"))
	if err != nil {
		writeUDSError(w, err)
		return
	}
	writeUDSJSON(w, http.StatusOK, resp)
}

func (u *UDSServer) handleBotSchema(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	writeUDSJSON(w, http.StatusOK, u.mgr.GetBotSchema())
}

func (u *UDSServer) handleTaskGroups(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		resp, err := u.mgr.ListTaskGroups(r.Context(), protocol.ListTaskGroupsRequest{
			Scope:           r.URL.Query().Get("scope"),
			ProjectRoot:     r.URL.Query().Get("project"),
			Status:          r.URL.Query().Get("status"),
			IncludeArchived: r.URL.Query().Get("include_archived") == "true",
		})
		if err != nil {
			writeUDSError(w, err)
			return
		}
		writeUDSJSON(w, http.StatusOK, resp)
	case http.MethodPost:
		var req protocol.CreateTaskGroupRequest
		if err := decodeUDSJSON(r, &req); err != nil {
			writeUDSJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		// Unauthenticated local-cli callers are strictly restricted to draft Task Groups.
		req.Draft = true
		tg, err := u.mgr.CreateTaskGroup(r.Context(), req, "local-cli")
		if err != nil {
			writeUDSError(w, err)
			return
		}
		writeUDSJSON(w, http.StatusCreated, tg)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (u *UDSServer) handleTaskGroupByID(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/v1/task-groups/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || len(parts) > 2 || parts[0] == "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	groupID := parts[0]
	sub := ""
	if len(parts) == 2 {
		sub = parts[1]
	}

	// Privileged mutations (approve, update, cancel, archive) are intentionally NOT exposed on control.sock.
	switch sub {
	case "":
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		detail, err := u.mgr.GetTaskGroupDetail(r.Context(), groupID)
		if err != nil {
			writeUDSError(w, err)
			return
		}
		writeUDSJSON(w, http.StatusOK, detail)
	case "submit":
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		summary, err := u.mgr.SubmitTaskGroup(r.Context(), groupID)
		if err != nil {
			writeUDSError(w, err)
			return
		}
		writeUDSJSON(w, http.StatusOK, summary)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (u *UDSServer) handleTasks(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		resp, err := u.mgr.ListTasks(r.Context(), protocol.ListTasksRequest{
			Scope:           r.URL.Query().Get("scope"),
			ProjectRoot:     r.URL.Query().Get("project"),
			GroupID:         r.URL.Query().Get("group_id"),
			TaskGroupID:     r.URL.Query().Get("task_group_id"),
			BotID:           r.URL.Query().Get("bot_id"),
			Status:          r.URL.Query().Get("status"),
			RootID:          r.URL.Query().Get("root_id"),
			IncludeArchived: r.URL.Query().Get("include_archived") == "true",
		})
		if err != nil {
			writeUDSError(w, err)
			return
		}
		writeUDSJSON(w, http.StatusOK, resp)
	case http.MethodPost:
		var req protocol.CreateTaskRequest
		if err := decodeUDSJSON(r, &req); err != nil {
			writeUDSJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		task, err := u.mgr.CreateTask(r.Context(), req, "local-cli")
		if err != nil {
			writeUDSError(w, err)
			return
		}
		writeUDSJSON(w, http.StatusCreated, task)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (u *UDSServer) handleTaskByID(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/v1/tasks/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || len(parts) > 2 || parts[0] == "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	taskID := parts[0]
	sub := ""
	if len(parts) == 2 {
		sub = parts[1]
	}

	switch {
	case sub == "" && r.Method == http.MethodGet:
		detail, err := u.mgr.GetTaskDetail(r.Context(), taskID)
		if err != nil {
			writeUDSError(w, err)
			return
		}
		writeUDSJSON(w, http.StatusOK, detail)
	case sub == "trace" && r.Method == http.MethodGet:
		detail, err := u.mgr.GetTaskDetail(r.Context(), taskID)
		if err != nil {
			writeUDSError(w, err)
			return
		}
		writeUDSJSON(w, http.StatusOK, map[string]any{"task": detail.Task, "events": detail.Events})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (u *UDSServer) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	resp, err := u.mgr.GetTaskMetrics(r.Context(), protocol.GetTaskMetricsRequest{
		ProjectRoot: r.URL.Query().Get("project"),
	})
	if err != nil {
		writeUDSError(w, err)
		return
	}
	writeUDSJSON(w, http.StatusOK, resp)
}

func (u *UDSServer) handleWorktrees(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	resp, err := u.mgr.ListWorktrees(r.Context(), r.URL.Query().Get("project"))
	if err != nil {
		writeUDSError(w, err)
		return
	}
	writeUDSJSON(w, http.StatusOK, resp)
}

// --- Bot Run Token-Gated Handlers ---

func (u *UDSServer) handleRunProgress(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	rc, ok := u.requireRunToken(w, r)
	if !ok {
		return
	}
	var req struct {
		Message string `json:"message"`
	}
	if err := decodeUDSJSON(r, &req); err != nil || strings.TrimSpace(req.Message) == "" {
		writeUDSJSON(w, http.StatusBadRequest, map[string]string{"error": "message is required"})
		return
	}
	if err := u.mgr.RecordProgress(r.Context(), rc, req.Message); err != nil {
		writeUDSError(w, err)
		return
	}
	writeUDSJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (u *UDSServer) handleRunEmit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	rc, ok := u.requireRunToken(w, r)
	if !ok {
		return
	}
	var req protocol.CreateTaskRequest
	if err := decodeUDSJSON(r, &req); err != nil {
		writeUDSJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	child, err := u.mgr.StageEmit(r.Context(), rc, req)
	if err != nil {
		writeUDSError(w, err)
		return
	}
	writeUDSJSON(w, http.StatusCreated, child)
}

func (u *UDSServer) handleRunAsk(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	rc, ok := u.requireRunToken(w, r)
	if !ok {
		return
	}
	var req struct {
		Prompt  string   `json:"prompt"`
		Options []string `json:"options"`
	}
	if err := decodeUDSJSON(r, &req); err != nil || strings.TrimSpace(req.Prompt) == "" {
		writeUDSJSON(w, http.StatusBadRequest, map[string]string{"error": "prompt is required"})
		return
	}
	ask, err := u.mgr.RaiseAsk(r.Context(), rc, req.Prompt, req.Options)
	if err != nil {
		writeUDSError(w, err)
		return
	}
	writeUDSJSON(w, http.StatusCreated, ask)
}

func (u *UDSServer) handleRunComplete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	rc, ok := u.requireRunToken(w, r)
	if !ok {
		return
	}
	var req struct {
		Summary      string            `json:"summary"`
		Deliverables map[string]string `json:"deliverables"`
	}
	if err := decodeUDSJSON(r, &req); err != nil {
		writeUDSJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	task, gates, err := u.mgr.CompleteRun(r.Context(), rc, req.Summary, req.Deliverables)
	if err != nil {
		writeUDSError(w, err)
		return
	}
	writeUDSJSON(w, http.StatusOK, map[string]any{"task": task, "gates": gates})
}
