package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/cory/actrls/internal/agent/config"
	"github.com/cory/actrls/internal/protocol"
	"github.com/google/uuid"
)

// CodexDriverOptions configures the native `codex app-server --stdio` driver.
type CodexDriverOptions struct {
	DefaultBinary  string
	Args           []string // defaults to []string{"app-server", "--stdio"}
	ExtraEnv       []string
	InitTimeout    time.Duration
	RequestTimeout time.Duration
}

type codexPendingReq struct {
	threadID string
	method   string
	rawPerms json.RawMessage // original requested permissions for item/permissions/requestApproval
	ch       chan InteractionResponse
}

type codexThreadMeta struct {
	threadID       string
	projectPath    string
	permissionMode string
	allowFull      bool
	config         protocol.SessionConfigState
	activeTurnID   string
}

// CodexDriver implements Driver using Codex's official `codex app-server --stdio` JSON-RPC protocol.
type CodexDriver struct {
	opts CodexDriverOptions

	connStartMu sync.Mutex
	mu          sync.Mutex
	cb          DriverCallbacks
	conn        *jsonrpcConn
	lastUsedAt  time.Time
	threads     map[string]*codexThreadMeta
	pending     map[string]*codexPendingReq
	catalog     *protocol.CLICatalog
	baseCtx     context.Context
	cancel      context.CancelFunc
}

func NewCodexDriver(opts CodexDriverOptions) *CodexDriver {
	if strings.TrimSpace(opts.DefaultBinary) == "" {
		opts.DefaultBinary = "codex"
	}
	if len(opts.Args) == 0 {
		opts.Args = []string{"app-server", "--stdio"}
	}
	if opts.InitTimeout <= 0 {
		opts.InitTimeout = 10 * time.Second
	}
	if opts.RequestTimeout <= 0 {
		opts.RequestTimeout = 30 * time.Second
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &CodexDriver{
		opts:    opts,
		threads: make(map[string]*codexThreadMeta),
		pending: make(map[string]*codexPendingReq),
		baseCtx: ctx,
		cancel:  cancel,
	}
}

func (d *CodexDriver) AgentType() string { return "codex" }

func (d *CodexDriver) resolveBinary(policy config.CLIPolicy) string {
	if p := strings.TrimSpace(policy.BinaryPath); p != "" {
		return p
	}
	return d.opts.DefaultBinary
}

func (d *CodexDriver) Available(policy config.CLIPolicy) bool {
	return binaryAvailable(d.resolveBinary(policy))
}

func (d *CodexDriver) SetCallbacks(cb DriverCallbacks) {
	d.mu.Lock()
	d.cb = cb
	d.mu.Unlock()
}

func (d *CodexDriver) ensureConn(ctx context.Context, policy config.CLIPolicy) (*jsonrpcConn, error) {
	bin := d.resolveBinary(policy)
	d.mu.Lock()
	if d.conn != nil {
		select {
		case <-d.conn.Done():
			d.conn = nil
		default:
			c := d.conn
			d.lastUsedAt = time.Now()
			d.mu.Unlock()
			return c, nil
		}
	}
	d.mu.Unlock()

	d.connStartMu.Lock()
	defer d.connStartMu.Unlock()

	d.mu.Lock()
	if d.conn != nil {
		select {
		case <-d.conn.Done():
			d.conn = nil
		default:
			c := d.conn
			d.lastUsedAt = time.Now()
			d.mu.Unlock()
			return c, nil
		}
	}
	d.mu.Unlock()

	conn, err := startJSONRPCProcess(d.baseCtx, bin, d.opts.Args, "", d.opts.ExtraEnv, rpcHandlers{
		OnRequest:      d.handleServerRequest,
		OnNotification: d.handleNotification,
		OnExit:         d.handleConnExit,
	})
	if err != nil {
		return nil, err
	}

	initCtx, cancel := context.WithTimeout(ctx, d.opts.InitTimeout)
	defer cancel()
	initParams := map[string]any{
		"clientInfo":   map[string]any{"name": "actrls", "version": "0.2.0"},
		"capabilities": map[string]any{"experimentalApi": true},
	}
	var initRes json.RawMessage
	if err := conn.Call(initCtx, "initialize", initParams, &initRes); err != nil {
		_ = conn.Close(context.Background())
		return nil, fmt.Errorf("codex app-server initialize: %w", err)
	}
	_ = conn.Notify("initialized", map[string]any{})

	d.mu.Lock()
	d.conn = conn
	d.lastUsedAt = time.Now()
	d.mu.Unlock()
	return conn, nil
}

func (d *CodexDriver) handleConnExit(exited *jsonrpcConn, err error) {
	d.mu.Lock()
	if d.conn != exited {
		d.mu.Unlock()
		return
	}
	tids := make([]string, 0, len(d.threads))
	for tid := range d.threads {
		tids = append(tids, tid)
	}
	d.threads = make(map[string]*codexThreadMeta)
	for id, pr := range d.pending {
		close(pr.ch)
		delete(d.pending, id)
	}
	d.conn = nil
	cb := d.cb
	d.mu.Unlock()

	if cb.OnProcessExited != nil && len(tids) > 0 {
		cb.OnProcessExited("codex", tids, err)
	}
}

func (d *CodexDriver) EvictIdleProcess(ctx context.Context, idleTTL time.Duration) {
	d.mu.Lock()
	if d.conn == nil || len(d.threads) > 0 || time.Since(d.lastUsedAt) < idleTTL {
		d.mu.Unlock()
		return
	}
	conn := d.conn
	d.conn = nil
	d.mu.Unlock()
	_ = conn.Close(ctx)
}

func (d *CodexDriver) ListCatalog(ctx context.Context, policy config.CLIPolicy) (*protocol.CLICatalog, error) {
	conn, err := d.ensureConn(ctx, policy)
	if err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, d.opts.RequestTimeout)
	defer cancel()

	var res struct {
		Data []struct {
			ID                        string `json:"id"`
			Model                     string `json:"model"`
			DisplayName               string `json:"displayName"`
			Hidden                    bool   `json:"hidden"`
			IsDefault                 bool   `json:"isDefault"`
			DefaultReasoningEffort    string `json:"defaultReasoningEffort"`
			SupportedReasoningEfforts []struct {
				ReasoningEffort string `json:"reasoningEffort"`
			} `json:"supportedReasoningEfforts"`
		} `json:"data"`
	}
	if err := conn.Call(callCtx, "model/list", map[string]any{"limit": 100}, &res); err != nil {
		return nil, fmt.Errorf("codex model/list: %w", err)
	}

	models := make([]protocol.ModelOption, 0, len(res.Data))
	var defaultModel, defaultEffort string
	var defaultEfforts []string
	for _, item := range res.Data {
		if item.Hidden {
			continue
		}
		id := strings.TrimSpace(item.Model)
		if id == "" {
			id = strings.TrimSpace(item.ID)
		}
		name := strings.TrimSpace(item.DisplayName)
		if name == "" {
			name = id
		}
		efforts := make([]string, 0, len(item.SupportedReasoningEfforts))
		for _, e := range item.SupportedReasoningEfforts {
			if ev := strings.TrimSpace(e.ReasoningEffort); ev != "" {
				efforts = append(efforts, ev)
			}
		}
		models = append(models, protocol.ModelOption{
			ID:               id,
			Name:             name,
			SupportedEfforts: efforts,
			DefaultEffort:    item.DefaultReasoningEffort,
			IsDefault:        item.IsDefault,
		})
		if item.IsDefault || defaultModel == "" {
			defaultModel = id
			defaultEffort = item.DefaultReasoningEffort
			defaultEfforts = efforts
		}
	}

	cat := &protocol.CLICatalog{
		AgentType:          "codex",
		NativeSupported:    true,
		DefaultModel:       defaultModel,
		DefaultEffort:      defaultEffort,
		Models:             models,
		Efforts:            defaultEfforts,
		PromptCapabilities: &protocol.PromptCapabilities{Image: true, EmbeddedContext: true},
	}
	d.mu.Lock()
	d.catalog = cat
	d.mu.Unlock()
	return cat, nil
}

func codexPolicyArgs(permMode string, allowFull bool) (approvalPolicy string, sandboxMode string, sandboxPolicy map[string]any) {
	if permMode == "full-access" && allowFull {
		return "never", "danger-full-access", map[string]any{"type": "dangerFullAccess"}
	}
	return "on-request", "workspace-write", map[string]any{"type": "workspaceWrite"}
}

func effortsForCodexModel(models []protocol.ModelOption, modelID string) []string {
	for _, m := range models {
		if m.ID == modelID && len(m.SupportedEfforts) > 0 {
			return append([]string(nil), m.SupportedEfforts...)
		}
	}
	if len(models) > 0 && len(models[0].SupportedEfforts) > 0 {
		return append([]string(nil), models[0].SupportedEfforts...)
	}
	return []string{"low", "medium", "high", "xhigh"}
}

func (d *CodexDriver) OpenSession(ctx context.Context, req OpenSessionRequest) (*ActiveSessionSnapshot, error) {
	conn, err := d.ensureConn(ctx, req.Policy)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	cat := d.catalog
	d.mu.Unlock()
	if cat == nil || len(cat.Models) == 0 {
		cat, _ = d.ListCatalog(ctx, req.Policy)
	}
	var models []protocol.ModelOption
	if cat != nil {
		models = cat.Models
	}

	permMode := normalizePermissionMode("", req.Policy)
	if req.Patch.PermissionMode != nil {
		permMode = normalizePermissionMode(*req.Patch.PermissionMode, req.Policy)
	}
	approvalPolicy, sandboxMode, _ := codexPolicyArgs(permMode, req.Policy.AllowFullAccess)

	callCtx, cancel := context.WithTimeout(ctx, d.opts.RequestTimeout)
	defer cancel()

	var res struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
		Model           string `json:"model"`
		ReasoningEffort string `json:"reasoningEffort"`
	}

	if req.CreateNew || strings.TrimSpace(req.SessionID) == "" {
		params := map[string]any{
			"cwd":            req.ProjectPath,
			"approvalPolicy": approvalPolicy,
			"sandbox":        sandboxMode,
		}
		if req.Patch.Model != nil && strings.TrimSpace(*req.Patch.Model) != "" {
			params["model"] = strings.TrimSpace(*req.Patch.Model)
		}
		if err := conn.Call(callCtx, "thread/start", params, &res); err != nil {
			return nil, fmt.Errorf("codex thread/start: %w", err)
		}
	} else {
		params := map[string]any{
			"threadId":       req.SessionID,
			"cwd":            req.ProjectPath,
			"approvalPolicy": approvalPolicy,
			"sandbox":        sandboxMode,
		}
		if req.Patch.Model != nil && strings.TrimSpace(*req.Patch.Model) != "" {
			params["model"] = strings.TrimSpace(*req.Patch.Model)
		}
		if err := conn.Call(callCtx, "thread/resume", params, &res); err != nil {
			return nil, fmt.Errorf("codex thread/resume: %w", err)
		}
		if res.Thread.ID == "" {
			res.Thread.ID = req.SessionID
		}
	}

	tid := strings.TrimSpace(res.Thread.ID)
	if tid == "" {
		return nil, fmt.Errorf("codex app-server returned empty thread id")
	}

	curModel := strings.TrimSpace(res.Model)
	if req.Patch.Model != nil && strings.TrimSpace(*req.Patch.Model) != "" {
		curModel = strings.TrimSpace(*req.Patch.Model)
	}
	if curModel == "" && cat != nil {
		curModel = cat.DefaultModel
	}
	curEffort := strings.TrimSpace(res.ReasoningEffort)
	if req.Patch.Effort != nil && strings.TrimSpace(*req.Patch.Effort) != "" {
		curEffort = strings.TrimSpace(*req.Patch.Effort)
	}
	if curEffort == "" && cat != nil {
		curEffort = cat.DefaultEffort
	}

	cfg := protocol.SessionConfigState{
		PermissionMode:     permMode,
		AllowFullAccess:    req.Policy.AllowFullAccess,
		CurrentModel:       curModel,
		AvailableModels:    models,
		CurrentEffort:      curEffort,
		AvailableEfforts:   effortsForCodexModel(models, curModel),
		PromptCapabilities: &protocol.PromptCapabilities{Image: true, EmbeddedContext: true},
		RuntimeActive:      true,
	}

	d.mu.Lock()
	d.threads[tid] = &codexThreadMeta{
		threadID:       tid,
		projectPath:    req.ProjectPath,
		permissionMode: permMode,
		allowFull:      req.Policy.AllowFullAccess,
		config:         cfg,
	}
	d.mu.Unlock()

	if req.Patch.Effort != nil && strings.TrimSpace(*req.Patch.Effort) != "" {
		_, _ = d.UpdateConfig(ctx, tid, ConfigPatch{Effort: req.Patch.Effort}, req.Policy)
	}

	return &ActiveSessionSnapshot{
		SessionID: tid,
		Config:    cfg,
		Running:   false,
	}, nil
}

func (d *CodexDriver) UpdateConfig(ctx context.Context, sessionID string, patch ConfigPatch, policy config.CLIPolicy) (*protocol.SessionConfigState, error) {
	conn, err := d.ensureConn(ctx, policy)
	if err != nil {
		return nil, err
	}

	d.mu.Lock()
	meta, ok := d.threads[sessionID]
	if !ok {
		d.mu.Unlock()
		return nil, fmt.Errorf("codex thread %q not open", sessionID)
	}
	nextPerm := meta.permissionMode
	if patch.PermissionMode != nil {
		nextPerm = normalizePermissionMode(*patch.PermissionMode, policy)
	}
	nextModel := meta.config.CurrentModel
	if patch.Model != nil && strings.TrimSpace(*patch.Model) != "" {
		nextModel = strings.TrimSpace(*patch.Model)
	}
	models := meta.config.AvailableModels
	nextEffort := meta.config.CurrentEffort
	if patch.Effort != nil && strings.TrimSpace(*patch.Effort) != "" {
		nextEffort = strings.TrimSpace(*patch.Effort)
	} else if patch.Model != nil && nextModel != meta.config.CurrentModel {
		// Reset effort if the newly selected model does not support the previous effort.
		nextEffort = reconcileCodexEffort(models, nextModel, nextEffort)
	}
	d.mu.Unlock()

	approvalPolicy, _, sandboxPolicy := codexPolicyArgs(nextPerm, policy.AllowFullAccess)
	params := map[string]any{
		"threadId": sessionID,
	}
	if patch.Model != nil && nextModel != "" {
		params["model"] = nextModel
	}
	if nextEffort != "" && (patch.Effort != nil || patch.Model != nil) {
		params["effort"] = nextEffort
	}
	if patch.PermissionMode != nil {
		params["approvalPolicy"] = approvalPolicy
		params["sandboxPolicy"] = sandboxPolicy
	}

	callCtx, cancel := context.WithTimeout(ctx, d.opts.RequestTimeout)
	defer cancel()
	if len(params) > 1 {
		if err := conn.Call(callCtx, "thread/settings/update", params, nil); err != nil {
			// Stable codex app-server versions may not implement experimental thread/settings/update;
			// turn/start carries model, effort, approvalPolicy, and sandboxPolicy on every turn.
			var rpcErr *JSONRPCError
			if !errors.As(err, &rpcErr) || rpcErr.Code != -32601 {
				return nil, fmt.Errorf("codex thread/settings/update: %w", err)
			}
		}
	}

	d.mu.Lock()
	meta, ok = d.threads[sessionID]
	if !ok {
		d.mu.Unlock()
		return nil, fmt.Errorf("codex thread %q closed", sessionID)
	}
	meta.permissionMode = nextPerm
	meta.allowFull = policy.AllowFullAccess
	meta.config.PermissionMode = nextPerm
	meta.config.AllowFullAccess = policy.AllowFullAccess
	meta.config.CurrentModel = nextModel
	meta.config.CurrentEffort = nextEffort
	meta.config.AvailableEfforts = effortsForCodexModel(models, nextModel)
	out := meta.config
	d.mu.Unlock()
	return &out, nil
}

func (d *CodexDriver) SendPrompt(ctx context.Context, sessionID string, input PromptInput, patch *ConfigPatch, policy config.CLIPolicy) error {
	if !input.HasContent() {
		return fmt.Errorf("prompt text or attachments required")
	}
	conn, err := d.ensureConn(ctx, policy)
	if err != nil {
		return err
	}

	d.mu.Lock()
	meta, ok := d.threads[sessionID]
	if !ok {
		d.mu.Unlock()
		return fmt.Errorf("codex thread %q not open", sessionID)
	}
	permMode := meta.permissionMode
	model := meta.config.CurrentModel
	effort := meta.config.CurrentEffort
	if patch != nil {
		if patch.PermissionMode != nil {
			permMode = normalizePermissionMode(*patch.PermissionMode, policy)
		}
		if patch.Model != nil && strings.TrimSpace(*patch.Model) != "" {
			model = strings.TrimSpace(*patch.Model)
		}
		if patch.Effort != nil && strings.TrimSpace(*patch.Effort) != "" {
			effort = strings.TrimSpace(*patch.Effort)
		}
	}
	d.mu.Unlock()

	approvalPolicy, _, sandboxPolicy := codexPolicyArgs(permMode, policy.AllowFullAccess)
	params := map[string]any{
		"threadId":       sessionID,
		"input":          buildCodexInputItems(input),
		"approvalPolicy": approvalPolicy,
		"sandboxPolicy":  sandboxPolicy,
	}
	if model != "" {
		params["model"] = model
	}
	if effort != "" {
		params["effort"] = effort
	}

	callCtx, cancel := context.WithTimeout(ctx, d.opts.RequestTimeout)
	defer cancel()
	var res struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if err := conn.Call(callCtx, "turn/start", params, &res); err != nil {
		return fmt.Errorf("codex turn/start: %w", err)
	}

	d.mu.Lock()
	if cur, exists := d.threads[sessionID]; exists {
		cur.activeTurnID = res.Turn.ID
	}
	d.mu.Unlock()
	return nil
}

func buildCodexInputItems(input PromptInput) []map[string]any {
	items := make([]map[string]any, 0, 1+len(input.Images)+len(input.Files))
	if strings.TrimSpace(input.Text) != "" {
		items = append(items, map[string]any{
			"type": "text",
			"text": input.Text,
		})
	}
	for _, img := range input.Images {
		items = append(items, map[string]any{
			"type": "image",
			"url":  "data:" + img.MIMEType + ";base64," + img.DataBase64,
		})
	}
	for _, f := range input.Files {
		if f.Mode == "embedded" {
			items = append(items, map[string]any{
				"type": "text",
				"text": formatCodexEmbeddedFile(f),
			})
		} else {
			items = append(items, map[string]any{
				"type": "mention",
				"name": f.RelPath,
				"path": f.AbsPath,
			})
		}
	}
	return items
}

func escapeXMLAttr(s string) string {
	return strings.NewReplacer(
		"&", "&amp;",
		`"`, "&quot;",
		"<", "&lt;",
		">", "&gt;",
	).Replace(s)
}

func formatCodexEmbeddedFile(f ResolvedFile) string {
	var header strings.Builder
	header.WriteString("<file path=\"")
	header.WriteString(escapeXMLAttr(f.RelPath))
	header.WriteString("\"")
	if f.StartLine > 0 {
		if f.EndLine > f.StartLine {
			fmt.Fprintf(&header, " lines=\"%d-%d\"", f.StartLine, f.EndLine)
		} else {
			fmt.Fprintf(&header, " lines=\"%d\"", f.StartLine)
		}
	}
	header.WriteString(">\n")
	header.WriteString(f.Content)
	if !strings.HasSuffix(f.Content, "\n") {
		header.WriteByte('\n')
	}
	header.WriteString("</file>")
	return header.String()
}

func (d *CodexDriver) RespondInteraction(_ context.Context, _ string, resp InteractionResponse) error {
	d.mu.Lock()
	pr, ok := d.pending[resp.InteractionID]
	if ok {
		delete(d.pending, resp.InteractionID)
	}
	d.mu.Unlock()
	if !ok {
		return fmt.Errorf("interaction %q not pending", resp.InteractionID)
	}
	select {
	case pr.ch <- resp:
		return nil
	default:
		return fmt.Errorf("interaction %q already answered", resp.InteractionID)
	}
}

func (d *CodexDriver) CancelTurn(ctx context.Context, sessionID string) error {
	d.mu.Lock()
	conn := d.conn
	turnID := ""
	if meta, ok := d.threads[sessionID]; ok {
		turnID = meta.activeTurnID
		meta.activeTurnID = ""
	}
	for id, pr := range d.pending {
		if pr.threadID == sessionID {
			delete(d.pending, id)
			close(pr.ch)
		}
	}
	cb := d.cb
	d.mu.Unlock()
	if conn == nil || turnID == "" {
		if cb.OnTurnFinished != nil {
			cb.OnTurnFinished(SessionKey{AgentType: "codex", SessionID: sessionID}, "", nil)
		}
		return nil
	}
	cCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return conn.Call(cCtx, "turn/interrupt", map[string]any{
		"threadId": sessionID,
		"turnId":   turnID,
	}, nil)
}

func (d *CodexDriver) CloseSession(ctx context.Context, sessionID string) error {
	d.mu.Lock()
	conn := d.conn
	delete(d.threads, sessionID)
	for id, pr := range d.pending {
		if pr.threadID == sessionID {
			delete(d.pending, id)
			close(pr.ch)
		}
	}
	d.mu.Unlock()

	if conn != nil {
		cCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_ = conn.Call(cCtx, "thread/unsubscribe", map[string]any{"threadId": sessionID}, nil)
		cancel()

		d.mu.Lock()
		shouldClose := d.conn == conn && len(d.threads) == 0
		if shouldClose {
			d.conn = nil
		}
		d.mu.Unlock()
		if shouldClose {
			_ = conn.Close(ctx)
		}
	}
	return nil
}

func reconcileCodexEffort(models []protocol.ModelOption, modelID, current string) string {
	for _, m := range models {
		if m.ID == modelID {
			for _, e := range m.SupportedEfforts {
				if e == current {
					return current
				}
			}
			return m.DefaultEffort
		}
	}
	return current
}

func (d *CodexDriver) Shutdown(ctx context.Context) error {
	d.cancel()
	d.mu.Lock()
	conn := d.conn
	d.conn = nil
	for id, pr := range d.pending {
		delete(d.pending, id)
		close(pr.ch)
	}
	d.threads = make(map[string]*codexThreadMeta)
	d.mu.Unlock()
	if conn != nil {
		return conn.Close(ctx)
	}
	return nil
}

// --- Incoming Codex App-Server Notifications & Server Requests ---

func (d *CodexDriver) handleNotification(method string, params json.RawMessage) {
	d.mu.Lock()
	cb := d.cb
	d.mu.Unlock()

	switch method {
	case "item/agentMessage/delta":
		var p struct {
			ThreadID string `json:"threadId"`
			TurnID   string `json:"turnId"`
			Delta    string `json:"delta"`
		}
		if json.Unmarshal(params, &p) == nil && p.ThreadID != "" && p.Delta != "" {
			if cb.OnContentDelta != nil {
				cb.OnContentDelta(SessionKey{AgentType: "codex", SessionID: p.ThreadID}, p.TurnID, p.Delta)
			}
		}

	case "item/started":
		var p struct {
			ThreadID string `json:"threadId"`
			Item     struct {
				Type    string `json:"type"`
				Command string `json:"command"`
			} `json:"item"`
		}
		if json.Unmarshal(params, &p) == nil && p.ThreadID != "" && cb.OnActivity != nil {
			key := SessionKey{AgentType: "codex", SessionID: p.ThreadID}
			switch p.Item.Type {
			case "commandExecution":
				label := "Running command..."
				if cmd := strings.TrimSpace(p.Item.Command); cmd != "" {
					if len([]rune(cmd)) > 64 {
						cmd = string([]rune(cmd)[:64]) + "..."
					}
					label = "Running: " + cmd
				}
				cb.OnActivity(key, protocol.LiveActivity{Phase: "tool", Label: label})
			case "fileChange":
				cb.OnActivity(key, protocol.LiveActivity{Phase: "tool", Label: "Editing files..."})
			case "reasoning":
				cb.OnActivity(key, protocol.LiveActivity{Phase: "thinking", Label: "Thinking..."})
			case "mcpToolCall":
				cb.OnActivity(key, protocol.LiveActivity{Phase: "tool", Label: "Calling tool..."})
			}
		}

	case "turn/started":
		var p struct {
			ThreadID string `json:"threadId"`
			Turn     struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		if json.Unmarshal(params, &p) == nil && p.ThreadID != "" {
			d.mu.Lock()
			if cur, ok := d.threads[p.ThreadID]; ok && p.Turn.ID != "" {
				cur.activeTurnID = p.Turn.ID
			}
			d.mu.Unlock()
		}

	case "turn/completed":
		var p struct {
			ThreadID string `json:"threadId"`
			Turn     struct {
				ID     string `json:"id"`
				Status string `json:"status"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			} `json:"turn"`
		}
		if json.Unmarshal(params, &p) == nil && p.ThreadID != "" {
			d.mu.Lock()
			if cur, ok := d.threads[p.ThreadID]; ok {
				cur.activeTurnID = ""
			}
			d.mu.Unlock()
			var turnErr error
			if p.Turn.Status == "failed" {
				msg := "turn failed"
				if p.Turn.Error != nil && p.Turn.Error.Message != "" {
					msg = p.Turn.Error.Message
				}
				turnErr = fmt.Errorf("%s", msg)
			}
			if cb.OnTurnFinished != nil {
				cb.OnTurnFinished(SessionKey{AgentType: "codex", SessionID: p.ThreadID}, p.Turn.ID, turnErr)
			}
		}
	}
}

func (d *CodexDriver) handleServerRequest(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case "item/commandExecution/requestApproval":
		return d.handleCommandApproval(ctx, params)
	case "item/fileChange/requestApproval":
		return d.handleFileChangeApproval(ctx, params)
	case "item/permissions/requestApproval":
		return d.handlePermissionsApproval(ctx, params)
	case "item/tool/requestUserInput":
		return d.handleRequestUserInput(ctx, params)
	default:
		return nil, ErrRPCMethodNotFound
	}
}

func (d *CodexDriver) waitInteraction(ctx context.Context, threadID, method string, rawPerms json.RawMessage, item protocol.PendingInteraction) (InteractionResponse, bool) {
	interactionID := "codex-" + uuid.NewString()
	item.InteractionID = interactionID
	item.AgentType = "codex"
	item.SessionID = threadID
	item.CreatedAt = time.Now().Unix()

	ch := make(chan InteractionResponse, 1)
	d.mu.Lock()
	d.pending[interactionID] = &codexPendingReq{
		threadID: threadID,
		method:   method,
		rawPerms: rawPerms,
		ch:       ch,
	}
	cb := d.cb
	d.mu.Unlock()

	defer func() {
		d.mu.Lock()
		delete(d.pending, interactionID)
		d.mu.Unlock()
	}()

	if cb.OnInteractionRequested != nil {
		cb.OnInteractionRequested(SessionKey{AgentType: "codex", SessionID: threadID}, item)
	}

	select {
	case resp, ok := <-ch:
		return resp, ok
	case <-ctx.Done():
		return InteractionResponse{}, false
	}
}

func (d *CodexDriver) handleCommandApproval(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		ThreadID string `json:"threadId"`
		Command  string `json:"command"`
		CWD      string `json:"cwd"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	item := protocol.PendingInteraction{
		Kind:    "approval",
		Title:   "Approve command execution",
		Summary: strings.TrimSpace(p.Command),
		Detail:  strings.TrimSpace(firstNonEmpty(p.Reason, p.CWD)),
		Options: []protocol.InteractionOption{
			{ID: "accept", Label: "Allow once", Style: "primary"},
			{ID: "acceptForSession", Label: "Allow for session", Style: "secondary"},
			{ID: "decline", Label: "Decline", Style: "danger"},
		},
	}
	resp, ok := d.waitInteraction(ctx, p.ThreadID, "item/commandExecution/requestApproval", nil, item)
	if !ok {
		return map[string]any{"decision": "cancel"}, nil
	}
	decision := strings.TrimSpace(resp.Decision)
	if decision != "accept" && decision != "acceptForSession" && decision != "decline" && decision != "cancel" {
		decision = "decline"
	}
	return map[string]any{"decision": decision}, nil
}

func (d *CodexDriver) handleFileChangeApproval(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		ThreadID  string `json:"threadId"`
		GrantRoot string `json:"grantRoot"`
		Reason    string `json:"reason"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	item := protocol.PendingInteraction{
		Kind:    "approval",
		Title:   "Approve file changes",
		Summary: strings.TrimSpace(firstNonEmpty(p.GrantRoot, p.Reason, "Apply proposed workspace file edits")),
		Detail:  strings.TrimSpace(p.Reason),
		Options: []protocol.InteractionOption{
			{ID: "accept", Label: "Allow once", Style: "primary"},
			{ID: "acceptForSession", Label: "Allow for session", Style: "secondary"},
			{ID: "decline", Label: "Decline", Style: "danger"},
		},
	}
	resp, ok := d.waitInteraction(ctx, p.ThreadID, "item/fileChange/requestApproval", nil, item)
	if !ok {
		return map[string]any{"decision": "cancel"}, nil
	}
	decision := strings.TrimSpace(resp.Decision)
	if decision != "accept" && decision != "acceptForSession" && decision != "decline" && decision != "cancel" {
		decision = "decline"
	}
	return map[string]any{"decision": decision}, nil
}

func (d *CodexDriver) handlePermissionsApproval(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		ThreadID    string          `json:"threadId"`
		Reason      string          `json:"reason"`
		Permissions json.RawMessage `json:"permissions"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	summary := strings.TrimSpace(p.Reason)
	if summary == "" {
		summary = strings.TrimSpace(string(p.Permissions))
	}
	item := protocol.PendingInteraction{
		Kind:    "approval",
		Title:   "Approve additional permissions",
		Summary: summary,
		Options: []protocol.InteractionOption{
			{ID: "turn", Label: "Allow for turn", Style: "primary"},
			{ID: "session", Label: "Allow for session", Style: "secondary"},
			{ID: "decline", Label: "Decline", Style: "danger"},
		},
	}
	resp, ok := d.waitInteraction(ctx, p.ThreadID, "item/permissions/requestApproval", p.Permissions, item)
	if !ok || resp.Decision == "decline" || resp.Decision == "" {
		return map[string]any{"permissions": map[string]any{}, "scope": "turn"}, nil
	}
	scope := "turn"
	if resp.Decision == "session" {
		scope = "session"
	}
	var granted any = map[string]any{}
	if len(p.Permissions) > 0 {
		_ = json.Unmarshal(p.Permissions, &granted)
	}
	return map[string]any{"permissions": granted, "scope": scope}, nil
}

func (d *CodexDriver) handleRequestUserInput(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		ThreadID  string `json:"threadId"`
		Questions []struct {
			ID       string `json:"id"`
			Header   string `json:"header"`
			Question string `json:"question"`
			IsOther  bool   `json:"isOther"`
			Options  []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}

	questions := make([]protocol.InteractionQuestion, 0, len(p.Questions))
	for _, q := range p.Questions {
		opts := make([]protocol.InteractionOption, 0, len(q.Options))
		for _, o := range q.Options {
			opts = append(opts, protocol.InteractionOption{
				ID:          o.Label,
				Label:       o.Label,
				Description: o.Description,
			})
		}
		questions = append(questions, protocol.InteractionQuestion{
			ID:              q.ID,
			Header:          q.Header,
			Prompt:          q.Question,
			AllowCustomText: q.IsOther || len(opts) == 0,
			Options:         opts,
		})
	}
	title := "Agent question"
	if len(questions) > 0 && questions[0].Header != "" {
		title = questions[0].Header
	}
	item := protocol.PendingInteraction{
		Kind:      "question",
		Title:     title,
		Questions: questions,
	}
	resp, ok := d.waitInteraction(ctx, p.ThreadID, "item/tool/requestUserInput", nil, item)
	if !ok {
		return map[string]any{"answers": map[string]any{}}, nil
	}

	answers := make(map[string]map[string][]string, len(questions))
	for _, q := range questions {
		var vals []string
		if selected, exists := resp.Answers[q.ID]; exists {
			for _, s := range selected {
				if t := strings.TrimSpace(s); t != "" {
					vals = append(vals, t)
				}
			}
		}
		if custom := strings.TrimSpace(resp.CustomTexts[q.ID]); custom != "" {
			vals = append(vals, custom)
		}
		if vals == nil {
			vals = []string{}
		}
		answers[q.ID] = map[string][]string{"answers": vals}
	}
	return map[string]any{"answers": answers}, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
