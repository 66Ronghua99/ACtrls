package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type sessionState struct {
	ID                string
	CWD               string
	Model             string
	Effort            string
	Mode              string
	CoworkerCLIPrefix string
	CloseCh           chan struct{}
	closeOnce         sync.Once
	CancelTurn        context.CancelFunc
}

func (st *sessionState) markClosed() {
	st.closeOnce.Do(func() {
		if st.CloseCh != nil {
			close(st.CloseCh)
		}
	})
}

type server struct {
	in       io.Reader
	out      io.Writer
	brainDir string
	exitFn   func(int)

	writeMu sync.Mutex
	enc     *json.Encoder

	mu          sync.Mutex
	sessions    map[string]*sessionState
	pendingReqs map[string]chan rpcEnvelope
	nextSessSeq atomic.Int64
	nextReqSeq  atomic.Int64
}

func newServer(in io.Reader, out io.Writer, brainDir string, exitFn func(int)) *server {
	if exitFn == nil {
		exitFn = os.Exit
	}
	return &server{
		in:          in,
		out:         out,
		brainDir:    strings.TrimSpace(brainDir),
		exitFn:      exitFn,
		enc:         json.NewEncoder(out),
		sessions:    make(map[string]*sessionState),
		pendingReqs: make(map[string]chan rpcEnvelope),
	}
}

func (s *server) writeJSON(v any) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.enc.Encode(v)
}

func (s *server) writeResult(id json.RawMessage, result any) {
	_ = s.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      json.RawMessage(id),
		"result":  result,
	})
}

func (s *server) writeError(id json.RawMessage, code int, msg string) {
	_ = s.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      json.RawMessage(id),
		"error": map[string]any{
			"code":    code,
			"message": msg,
		},
	})
}

func (s *server) emitUpdate(sessionID string, update map[string]any) {
	_ = s.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"method":  "session/update",
		"params": map[string]any{
			"sessionId": sessionID,
			"update":    update,
		},
	})
}

func (s *server) callClient(ctx context.Context, method string, params any) (rpcEnvelope, error) {
	idStr := fmt.Sprintf("fake-srv-%d", s.nextReqSeq.Add(1))
	ch := make(chan rpcEnvelope, 1)
	s.mu.Lock()
	s.pendingReqs[idStr] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pendingReqs, idStr)
		s.mu.Unlock()
	}()

	if err := s.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      idStr,
		"method":  method,
		"params":  params,
	}); err != nil {
		return rpcEnvelope{}, err
	}

	select {
	case resp := <-ch:
		return resp, nil
	case <-ctx.Done():
		return rpcEnvelope{}, ctx.Err()
	}
}

func (s *server) makeConfigOptions(st *sessionState) []map[string]any {
	model := "gemini-fake-fast"
	effort := "low"
	mode := "default"
	if st != nil {
		if st.Model != "" {
			model = st.Model
		}
		if st.Effort != "" {
			effort = st.Effort
		}
		if st.Mode != "" {
			mode = st.Mode
		}
	}
	return []map[string]any{
		{
			"id": "model", "name": "Model", "category": "model", "type": "select", "currentValue": model,
			"options": []map[string]any{
				{"value": "gemini-fake-fast", "name": "Gemini Fake Fast"},
				{"value": "gemini-fake-pro", "name": "Gemini Fake Pro"},
			},
		},
		{
			"id": "thought_level", "name": "Thinking Level", "category": "thought_level", "type": "select", "currentValue": effort,
			"options": []map[string]any{
				{"value": "low", "name": "Low"},
				{"value": "medium", "name": "Medium"},
				{"value": "high", "name": "High"},
			},
		},
		{
			"id": "mode", "name": "Mode", "category": "mode", "type": "select", "currentValue": mode,
			"options": []map[string]any{
				{"value": "default", "name": "Default"},
				{"value": "auto", "name": "Auto"},
				{"value": "plan", "name": "Plan"},
			},
		},
	}
}

func (s *server) newSessionID() string {
	seq := s.nextSessSeq.Add(1)
	var raw [4]byte
	_, _ = rand.Read(raw[:])
	return fmt.Sprintf("fake-acp-%d-%s", seq, hex.EncodeToString(raw[:]))
}

func (s *server) getOrCreateSession(id, cwd string) *sessionState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "" {
		id = s.newSessionID()
	}
	st, ok := s.sessions[id]
	if !ok {
		st = &sessionState{
			ID:      id,
			CWD:     strings.TrimSpace(cwd),
			Model:   "gemini-fake-fast",
			Effort:  "low",
			Mode:    "default",
			CloseCh: make(chan struct{}),
		}
		s.sessions[id] = st
	} else if strings.TrimSpace(cwd) != "" {
		st.CWD = strings.TrimSpace(cwd)
	}
	return st
}

func (s *server) run() error {
	scanner := bufio.NewScanner(s.in)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var env rpcEnvelope
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			continue
		}
		if env.Method == "" {
			s.handleClientResponse(env)
			continue
		}
		s.handleRequest(env)
	}
	return scanner.Err()
}

func (s *server) handleClientResponse(env rpcEnvelope) {
	var idStr string
	if err := json.Unmarshal(env.ID, &idStr); err != nil {
		idStr = strings.TrimSpace(string(env.ID))
	}
	s.mu.Lock()
	ch := s.pendingReqs[idStr]
	s.mu.Unlock()
	if ch != nil {
		select {
		case ch <- env:
		default:
		}
	}
}

func (s *server) handleRequest(env rpcEnvelope) {
	switch env.Method {
	case "initialize":
		imageSupported := strings.TrimSpace(os.Getenv("HYDRA_FAKE_ACP_DISABLE_IMAGE")) != "1"
		s.writeResult(env.ID, map[string]any{
			"protocolVersion": 1,
			"agentCapabilities": map[string]any{
				"loadSession":         true,
				"sessionCapabilities": map[string]any{"fork": map[string]any{}},
				"promptCapabilities": map[string]any{
					"image":           imageSupported,
					"embeddedContext": true,
				},
			},
		})
	case "session/list":
		s.mu.Lock()
		items := make([]map[string]any, 0, len(s.sessions))
		for _, st := range s.sessions {
			items = append(items, map[string]any{
				"sessionId": st.ID,
				"cwd":       st.CWD,
			})
		}
		s.mu.Unlock()
		s.writeResult(env.ID, map[string]any{"sessions": items})
	case "session/new", "session/resume", "session/load":
		var p struct {
			SessionID string `json:"sessionId"`
			CWD       string `json:"cwd"`
		}
		_ = json.Unmarshal(env.Params, &p)
		st := s.getOrCreateSession(strings.TrimSpace(p.SessionID), p.CWD)
		s.writeResult(env.ID, map[string]any{
			"sessionId":     st.ID,
			"configOptions": s.makeConfigOptions(st),
		})
	case "session/fork":
		var p struct {
			SessionID string `json:"sessionId"`
			CWD       string `json:"cwd"`
		}
		_ = json.Unmarshal(env.Params, &p)
		st := s.getOrCreateSession(strings.TrimSpace(p.SessionID)+"-forked", p.CWD)
		s.writeResult(env.ID, map[string]any{
			"sessionId":     st.ID,
			"configOptions": s.makeConfigOptions(st),
		})
	case "session/close":
		var p struct {
			SessionID string `json:"sessionId"`
		}
		_ = json.Unmarshal(env.Params, &p)
		s.mu.Lock()
		if st, ok := s.sessions[p.SessionID]; ok {
			if st.CancelTurn != nil {
				st.CancelTurn()
			}
			st.markClosed()
		}
		delete(s.sessions, p.SessionID)
		s.mu.Unlock()
		s.writeResult(env.ID, map[string]any{})
	case "session/set_config_option":
		var p struct {
			SessionID string `json:"sessionId"`
			ConfigID  string `json:"configId"`
			Value     string `json:"value"`
		}
		_ = json.Unmarshal(env.Params, &p)
		st := s.getOrCreateSession(p.SessionID, "")
		s.mu.Lock()
		switch p.ConfigID {
		case "model":
			st.Model = p.Value
		case "thought_level":
			st.Effort = p.Value
		case "mode":
			st.Mode = p.Value
		}
		opts := s.makeConfigOptions(st)
		s.mu.Unlock()
		s.writeResult(env.ID, map[string]any{"configOptions": opts})
	case "session/set_model":
		var p struct {
			SessionID string `json:"sessionId"`
			ModelID   string `json:"modelId"`
		}
		_ = json.Unmarshal(env.Params, &p)
		st := s.getOrCreateSession(p.SessionID, "")
		s.mu.Lock()
		st.Model = p.ModelID
		opts := s.makeConfigOptions(st)
		s.mu.Unlock()
		s.writeResult(env.ID, map[string]any{"configOptions": opts})
	case "session/set_mode":
		var p struct {
			SessionID string `json:"sessionId"`
			ModeID    string `json:"modeId"`
		}
		_ = json.Unmarshal(env.Params, &p)
		st := s.getOrCreateSession(p.SessionID, "")
		s.mu.Lock()
		st.Mode = p.ModeID
		opts := s.makeConfigOptions(st)
		s.mu.Unlock()
		s.writeResult(env.ID, map[string]any{"configOptions": opts})
	case "session/cancel":
		var p struct {
			SessionID string `json:"sessionId"`
		}
		_ = json.Unmarshal(env.Params, &p)
		s.mu.Lock()
		if st, ok := s.sessions[p.SessionID]; ok && st.CancelTurn != nil {
			st.CancelTurn()
		}
		s.mu.Unlock()
		if len(env.ID) > 0 && string(env.ID) != "null" {
			s.writeResult(env.ID, map[string]any{})
		}
	case "session/prompt":
		var p struct {
			SessionID string `json:"sessionId"`
			Prompt    []struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				MIMEType string `json:"mimeType"`
				Data     string `json:"data"`
				URI      string `json:"uri"`
				Name     string `json:"name"`
				Resource *struct {
					URI      string `json:"uri"`
					MIMEType string `json:"mimeType"`
					Text     string `json:"text"`
				} `json:"resource"`
			} `json:"prompt"`
		}
		_ = json.Unmarshal(env.Params, &p)
		var parts []string
		var imageDescs []string
		var fileDescs []string
		for _, item := range p.Prompt {
			switch item.Type {
			case "image":
				decoded, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(item.Data))
				mime := strings.TrimSpace(item.MIMEType)
				if mime == "" {
					mime = "unknown"
				}
				imageDescs = append(imageDescs, fmt.Sprintf("%s:%dB", mime, len(decoded)))
			case "resource":
				if item.Resource != nil {
					name := attachmentBaseName(item.Resource.URI, "")
					fileDescs = append(fileDescs, "embedded:"+name)
				}
			case "resource_link":
				name := attachmentBaseName(item.URI, item.Name)
				fileDescs = append(fileDescs, "link:"+name)
			default:
				if item.Text != "" {
					parts = append(parts, item.Text)
				}
			}
		}
		promptText := strings.Join(parts, "\n")
		recvSummary := formatRecvAttachments(imageDescs, fileDescs)
		st := s.getOrCreateSession(p.SessionID, "")
		reqID := append(json.RawMessage(nil), env.ID...)
		go s.handlePrompt(st, reqID, promptText, recvSummary, len(imageDescs)+len(fileDescs) > 0)
	default:
		if len(env.ID) > 0 && string(env.ID) != "null" {
			s.writeError(env.ID, -32601, "method not found: "+env.Method)
		}
	}
}

var (
	reDelay        = regexp.MustCompile(`\[delay:(\d+)\]`)
	reRPCError     = regexp.MustCompile(`\[rpc-error:([^\]]+)\]`)
	reWriteFile    = regexp.MustCompile(`\[write-file:([^:\]]+):([^\]]*)\]`)
	reDraftOK      = regexp.MustCompile(`\[draft-ok:([a-z0-9_-]+):([^\]]+)\]`)
	reCWPrefix     = regexp.MustCompile(`(?m)^\s*([^\n` + "`" + `]+?coworker --sock "[^"]+" --room "[^"]+" --coworker "[^"]+" --token-file "[^"]+")\s+send\b`)
	reCWSend       = regexp.MustCompile(`\[cw-send:([^:\]]+):([^\]]*)\]`)
	reCWSendB64    = regexp.MustCompile(`\[cw-send-b64:([^:\]]+):([A-Za-z0-9+/=_-]+)\]`)
	reCWComplete   = regexp.MustCompile(`\[cw-complete:([^\]]+)\]`)
)

func runCoworkerShellCmd(ctx context.Context, cwd, script string) (string, error) {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
	if strings.TrimSpace(cwd) != "" {
		cmd.Dir = cwd
	}
	// Intentionally restrict PATH to minimal system dirs so E2E verifies that the
	// bootstrap preamble's resolved absolute hydra binary works without PATH assumptions.
	cmd.Env = []string{
		"PATH=/usr/bin:/bin",
		"HOME=" + os.Getenv("HOME"),
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%v (%s)", err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func parseCWTargetAndKind(raw string) (to string, kind string) {
	parts := strings.SplitN(strings.TrimSpace(raw), "|", 2)
	to = strings.TrimSpace(parts[0])
	if len(parts) == 2 {
		kind = strings.TrimSpace(parts[1])
	}
	return to, kind
}

func attachmentBaseName(rawURI, fallbackName string) string {
	if s := strings.TrimSpace(fallbackName); s != "" {
		return filepath.Base(s)
	}
	u := strings.TrimSpace(rawURI)
	if idx := strings.IndexByte(u, '#'); idx >= 0 {
		u = u[:idx]
	}
	u = strings.TrimPrefix(u, "file://")
	if u == "" {
		return "unknown"
	}
	return filepath.Base(u)
}

func formatRecvAttachments(imageDescs, fileDescs []string) string {
	imgPart := "images=0"
	if len(imageDescs) > 0 {
		imgPart = fmt.Sprintf("images=%d(%s)", len(imageDescs), strings.Join(imageDescs, ","))
	}
	filePart := "files=0"
	if len(fileDescs) > 0 {
		filePart = fmt.Sprintf("files=%d(%s)", len(fileDescs), strings.Join(fileDescs, ","))
	}
	return imgPart + " " + filePart
}

func (s *server) handlePrompt(st *sessionState, reqID json.RawMessage, promptText, recvSummary string, hasAttachments bool) {
	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	if st.CancelTurn != nil {
		st.CancelTurn()
	}
	st.CancelTurn = cancel
	cwd := st.CWD
	if m := reCWPrefix.FindStringSubmatch(promptText); len(m) == 2 {
		st.CoworkerCLIPrefix = strings.TrimSpace(m[1])
	}
	cwPrefix := st.CoworkerCLIPrefix
	closeCh := st.CloseCh
	s.mu.Unlock()
	defer func() {
		cancel()
		s.mu.Lock()
		st.CancelTurn = nil
		s.mu.Unlock()
	}()

	// For Workroom turns that include the one-time bootstrap preamble + inbox batch,
	// evaluate deterministic test directives strictly against the inbox portion so
	// text in SOUL.md or Goal cannot misfire directives on every turn.
	directiveText := promptText
	if idx := strings.LastIndex(promptText, "[Workroom Inbox"); idx >= 0 {
		directiveText = promptText[idx:]
	}

	_ = s.appendTranscript(st.ID, cwd, map[string]any{
		"type":         "USER_INPUT",
		"content":      promptText,
		"project_path": cwd,
		"created_at":   time.Now().UTC().Format(time.RFC3339Nano),
	})

	// Always emit hidden reasoning + tool activity so E2E verifies Content-Only Sync.
	s.emitUpdate(st.ID, map[string]any{
		"sessionUpdate": "agent_thought_chunk",
		"content":       map[string]any{"type": "text", "text": "FAKE_INTERNAL_THOUGHT_MUST_NOT_LEAK"},
	})
	s.emitUpdate(st.ID, map[string]any{
		"sessionUpdate": "tool_call",
		"title":         "Inspect QA workspace",
		"kind":          "read",
	})
	_ = s.appendTranscript(st.ID, cwd, map[string]any{
		"type":         "SYSTEM_MESSAGE",
		"content":      "FAKE_SYSTEM_MESSAGE_MUST_NOT_LEAK",
		"project_path": cwd,
	})
	_ = s.appendTranscript(st.ID, cwd, map[string]any{
		"type":         "GENERIC",
		"content":      "FAKE_TOOL_STDOUT_MUST_NOT_LEAK",
		"project_path": cwd,
	})

	delay := 40 * time.Millisecond
	if m := reDelay.FindStringSubmatch(directiveText); len(m) == 2 {
		if ms, err := strconv.Atoi(m[1]); err == nil && ms >= 0 && ms <= 60000 {
			delay = time.Duration(ms) * time.Millisecond
		}
	}

	// Deterministic AI Coworker Draft blueprint responses.
	if strings.Contains(promptText, "You are drafting a Hydra AI Coworker blueprint") {
		if !sleepCtx(ctx, delay) {
			s.writeResult(reqID, map[string]any{"stopReason": "cancelled"})
			return
		}
		if strings.Contains(promptText, "[draft-fail]") {
			s.emitMessageAndPersist(st.ID, cwd, "INVALID_DRAFT_NON_JSON_OUTPUT")
			s.writeResult(reqID, map[string]any{"stopReason": "end_turn"})
			return
		}
		if m := reDraftOK.FindStringSubmatch(promptText); len(m) == 3 {
			draftID := strings.TrimSpace(m[1])
			draftName := strings.TrimSpace(m[2])
			payload, _ := json.Marshal(map[string]any{
				"id":             draftID,
				"name":           draftName,
				"title":          "QA Drafted Specialist",
				"avatar":         "QA",
				"color":          "#6366f1",
				"description":    "Drafted asynchronously via fake-acp for QA verification.",
				"cli_permission": "default",
				"skills":         []string{"qa", "audit"},
				"soul_md":        fmt.Sprintf("# %s\n\nDeterministic QA drafted coworker blueprint.\n", draftName),
			})
			s.emitMessageAndPersist(st.ID, cwd, "```json\n"+string(payload)+"\n```")
			s.writeResult(reqID, map[string]any{"stopReason": "end_turn"})
			return
		}
	}

	var writtenFiles []string
	for _, m := range reWriteFile.FindAllStringSubmatch(directiveText, -1) {
		rel := strings.TrimSpace(m[1])
		content := m[2]
		if err := safeWriteInsideDir(cwd, rel, content); err != nil {
			s.writeError(reqID, -32000, "write-file failed: "+err.Error())
			return
		}
		writtenFiles = append(writtenFiles, rel)
	}

	if strings.Contains(directiveText, "[need-approval]") {
		resp, err := s.callClient(ctx, "session/request_permission", map[string]any{
			"sessionId": st.ID,
			"toolCall": map[string]any{
				"toolCallId": "fake-tc-1",
				"title":      "Run QA verification command",
				"kind":       "execute",
				"rawInput":   map[string]any{"command": "echo qa-approved"},
			},
			"options": []map[string]any{
				{"optionId": "allow_once", "name": "Allow once", "kind": "allow_once"},
				{"optionId": "reject_once", "name": "Reject", "kind": "reject_once"},
			},
		})
		if err != nil {
			s.writeResult(reqID, map[string]any{"stopReason": "cancelled"})
			return
		}
		reply := "APPROVAL_RESULT: " + strings.TrimSpace(string(resp.Result))
		s.emitMessageAndPersist(st.ID, cwd, reply)
		s.writeResult(reqID, map[string]any{"stopReason": "end_turn"})
		return
	}

	// Deterministic Coworker CLI actions executed via /bin/sh with minimal PATH
	// using the exact bootstrap preamble command and shell-safe <<'EOF' heredoc.
	var cwOutputs []string
	if cwPrefix != "" {
		for _, m := range reCWSend.FindAllStringSubmatch(directiveText, -1) {
			to, kind := parseCWTargetAndKind(m[1])
			body := strings.ReplaceAll(m[2], "{{RECV_ATTACHMENTS}}", recvSummary)
			kindArg := ""
			if kind != "" {
				kindArg = fmt.Sprintf(" --kind %q", kind)
			}
			script := fmt.Sprintf("%s send --to %q%s --body-file - <<'HYDRA_QA_EOF'\n%s\nHYDRA_QA_EOF\n", cwPrefix, to, kindArg, body)
			out, err := runCoworkerShellCmd(ctx, cwd, script)
			if err != nil {
				s.writeError(reqID, -32002, "cw-send failed: "+err.Error())
				return
			}
			cwOutputs = append(cwOutputs, strings.TrimSpace(out))
		}
		for _, m := range reCWSendB64.FindAllStringSubmatch(directiveText, -1) {
			to, kind := parseCWTargetAndKind(m[1])
			decoded, derr := base64.StdEncoding.DecodeString(m[2])
			if derr != nil {
				decoded, derr = base64.RawURLEncoding.DecodeString(m[2])
			}
			if derr != nil {
				s.writeError(reqID, -32002, "cw-send-b64 decode failed: "+derr.Error())
				return
			}
			kindArg := ""
			if kind != "" {
				kindArg = fmt.Sprintf(" --kind %q", kind)
			}
			decodedBody := strings.ReplaceAll(string(decoded), "{{RECV_ATTACHMENTS}}", recvSummary)
			script := fmt.Sprintf("%s send --to %q%s --body-file - <<'HYDRA_QA_EOF'\n%s\nHYDRA_QA_EOF\n", cwPrefix, to, kindArg, decodedBody)
			out, err := runCoworkerShellCmd(ctx, cwd, script)
			if err != nil {
				s.writeError(reqID, -32002, "cw-send-b64 failed: "+err.Error())
				return
			}
			cwOutputs = append(cwOutputs, strings.TrimSpace(out))
		}
		if strings.Contains(directiveText, "[cw-inbox]") {
			out, err := runCoworkerShellCmd(ctx, cwd, cwPrefix+" inbox")
			if err != nil {
				s.writeError(reqID, -32002, "cw-inbox failed: "+err.Error())
				return
			}
			cwOutputs = append(cwOutputs, strings.TrimSpace(out))
		}
		if m := reCWComplete.FindStringSubmatch(directiveText); len(m) == 2 {
			script := fmt.Sprintf("%s complete --summary-file - <<'HYDRA_QA_EOF'\n%s\nHYDRA_QA_EOF\n", cwPrefix, m[1])
			out, err := runCoworkerShellCmd(ctx, cwd, script)
			if err != nil {
				s.writeError(reqID, -32002, "cw-complete failed: "+err.Error())
				return
			}
			cwOutputs = append(cwOutputs, strings.TrimSpace(out))
		}
		if strings.Contains(directiveText, "[cw-idle]") {
			out, err := runCoworkerShellCmd(ctx, cwd, cwPrefix+" idle")
			if err != nil {
				s.writeError(reqID, -32002, "cw-idle failed: "+err.Error())
				return
			}
			cwOutputs = append(cwOutputs, strings.TrimSpace(out))
		}
	}

	if strings.Contains(directiveText, "[hang-ignore-cancel]") {
		s.emitMessageAndPersist(st.ID, cwd, "HUNG_AFTER_OUTPUT: simulated wedged background child process")
		// Intentionally ignore session/cancel (ctx.Done()) to faithfully reproduce a
		// wedged ACP turn where a background child process prevents session/prompt from returning.
		if closeCh != nil {
			<-closeCh
		}
		return
	}

	if strings.Contains(directiveText, "[crash-eof]") {
		partial := "PARTIAL_BEFORE_CRASH"
		s.emitUpdate(st.ID, map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]any{"type": "text", "text": partial},
		})
		_ = s.appendTranscript(st.ID, cwd, map[string]any{
			"type":         "PLANNER_RESPONSE",
			"thinking":     "FAKE_INTERNAL_THOUGHT_MUST_NOT_LEAK",
			"tool_calls":   []map[string]any{{"name": "fake_tool"}},
			"content":      partial,
			"project_path": cwd,
			"created_at":   time.Now().UTC().Format(time.RFC3339Nano),
		})
		time.Sleep(25 * time.Millisecond)
		s.exitFn(1)
		return
	}

	if strings.Contains(directiveText, "[stream-error]") || reRPCError.MatchString(directiveText) {
		errMsg := "upstream stream interrupted (simulated)"
		if m := reRPCError.FindStringSubmatch(directiveText); len(m) == 2 {
			errMsg = strings.TrimSpace(m[1])
		}
		partial := "PARTIAL_BEFORE_ERROR"
		s.emitUpdate(st.ID, map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]any{"type": "text", "text": partial},
		})
		if !sleepCtx(ctx, delay) {
			s.writeResult(reqID, map[string]any{"stopReason": "cancelled"})
			return
		}
		s.writeError(reqID, -32001, errMsg)
		return
	}

	replyPrompt := strings.ReplaceAll(strings.TrimSpace(promptText), "{{RECV_ATTACHMENTS}}", recvSummary)
	chunks := []string{
		"FAKE_ACP_REPLY: ",
		replyPrompt,
	}
	if hasAttachments && !strings.Contains(promptText, "{{RECV_ATTACHMENTS}}") {
		chunks = append(chunks, "\n\nAttachments: "+recvSummary)
	}
	if len(writtenFiles) > 0 {
		chunks = append(chunks, "\n\nWrote files: "+strings.Join(writtenFiles, ", "))
	}
	if len(cwOutputs) > 0 {
		chunks = append(chunks, "\n\nCoworker CLI: "+strings.Join(cwOutputs, " | "))
	}

	var full strings.Builder
	for i, chunk := range chunks {
		if i > 0 && !sleepCtx(ctx, delay) {
			s.writeResult(reqID, map[string]any{"stopReason": "cancelled"})
			return
		}
		full.WriteString(chunk)
		s.emitUpdate(st.ID, map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]any{"type": "text", "text": chunk},
		})
	}

	if !sleepCtx(ctx, delay) {
		s.writeResult(reqID, map[string]any{"stopReason": "cancelled"})
		return
	}

	_ = s.appendTranscript(st.ID, cwd, map[string]any{
		"type":         "PLANNER_RESPONSE",
		"thinking":     "FAKE_INTERNAL_THOUGHT_MUST_NOT_LEAK",
		"tool_calls":   []map[string]any{{"name": "fake_tool"}},
		"content":      full.String(),
		"project_path": cwd,
		"created_at":   time.Now().UTC().Format(time.RFC3339Nano),
	})

	s.writeResult(reqID, map[string]any{"stopReason": "end_turn"})
}

func (s *server) emitMessageAndPersist(sessionID, cwd, text string) {
	s.emitUpdate(sessionID, map[string]any{
		"sessionUpdate": "agent_message_chunk",
		"content":       map[string]any{"type": "text", "text": text},
	})
	_ = s.appendTranscript(sessionID, cwd, map[string]any{
		"type":         "PLANNER_RESPONSE",
		"thinking":     "FAKE_INTERNAL_THOUGHT_MUST_NOT_LEAK",
		"tool_calls":   []map[string]any{{"name": "fake_tool"}},
		"content":      text,
		"project_path": cwd,
		"created_at":   time.Now().UTC().Format(time.RFC3339Nano),
	})
}

func (s *server) appendTranscript(sessionID, cwd string, row map[string]any) error {
	if s.brainDir == "" || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	safeID := filepath.Base(strings.TrimSpace(sessionID))
	if safeID == "." || safeID == ".." || safeID == "" {
		return errors.New("invalid session id")
	}
	logDir := filepath.Join(s.brainDir, safeID, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(row)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(logDir, "transcript.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

func safeWriteInsideDir(baseDir, relPath, content string) error {
	baseDir = strings.TrimSpace(baseDir)
	if baseDir == "" {
		return errors.New("session cwd is empty")
	}
	if filepath.IsAbs(relPath) || strings.TrimSpace(relPath) == "" {
		return errors.New("relative path required")
	}
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return err
	}
	if resolvedBase, err := filepath.EvalSymlinks(absBase); err == nil {
		absBase = resolvedBase
	}
	target := filepath.Clean(filepath.Join(absBase, relPath))
	rel, err := filepath.Rel(absBase, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("path escapes workspace")
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	return os.WriteFile(target, []byte(content), 0o644)
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func main() {
	brainDir := strings.TrimSpace(os.Getenv("HYDRA_AGY_BRAIN_DIR"))
	if brainDir == "" {
		brainDir = strings.TrimSpace(os.Getenv("ACTRLS_AGY_BRAIN_DIR"))
	}
	srv := newServer(os.Stdin, os.Stdout, brainDir, os.Exit)
	if err := srv.run(); err != nil {
		fmt.Fprintf(os.Stderr, "fake-acp error: %v\n", err)
		os.Exit(1)
	}
}
