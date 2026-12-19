package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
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
	ID         string
	CWD        string
	Model      string
	Effort     string
	Mode       string
	CancelTurn context.CancelFunc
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
			ID:     id,
			CWD:    strings.TrimSpace(cwd),
			Model:  "gemini-fake-fast",
			Effort: "low",
			Mode:   "default",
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
		s.writeResult(env.ID, map[string]any{
			"protocolVersion": 1,
			"agentCapabilities": map[string]any{
				"loadSession":         true,
				"sessionCapabilities": map[string]any{"fork": map[string]any{}},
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
		if st, ok := s.sessions[p.SessionID]; ok && st.CancelTurn != nil {
			st.CancelTurn()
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
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"prompt"`
		}
		_ = json.Unmarshal(env.Params, &p)
		var parts []string
		for _, item := range p.Prompt {
			if item.Text != "" {
				parts = append(parts, item.Text)
			}
		}
		promptText := strings.Join(parts, "\n")
		st := s.getOrCreateSession(p.SessionID, "")
		reqID := append(json.RawMessage(nil), env.ID...)
		go s.handlePrompt(st, reqID, promptText)
	default:
		if len(env.ID) > 0 && string(env.ID) != "null" {
			s.writeError(env.ID, -32601, "method not found: "+env.Method)
		}
	}
}

var (
	reDelay     = regexp.MustCompile(`\[delay:(\d+)\]`)
	reRPCError  = regexp.MustCompile(`\[rpc-error:([^\]]+)\]`)
	reWriteFile = regexp.MustCompile(`\[write-file:([^:\]]+):([^\]]*)\]`)
)

func (s *server) handlePrompt(st *sessionState, reqID json.RawMessage, promptText string) {
	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	if st.CancelTurn != nil {
		st.CancelTurn()
	}
	st.CancelTurn = cancel
	cwd := st.CWD
	s.mu.Unlock()
	defer func() {
		cancel()
		s.mu.Lock()
		st.CancelTurn = nil
		s.mu.Unlock()
	}()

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
	if m := reDelay.FindStringSubmatch(promptText); len(m) == 2 {
		if ms, err := strconv.Atoi(m[1]); err == nil && ms >= 0 && ms <= 60000 {
			delay = time.Duration(ms) * time.Millisecond
		}
	}

	var writtenFiles []string
	for _, m := range reWriteFile.FindAllStringSubmatch(promptText, -1) {
		rel := strings.TrimSpace(m[1])
		content := m[2]
		if err := safeWriteInsideDir(cwd, rel, content); err != nil {
			s.writeError(reqID, -32000, "write-file failed: "+err.Error())
			return
		}
		writtenFiles = append(writtenFiles, rel)
	}

	if strings.Contains(promptText, "[need-approval]") {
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

	if strings.Contains(promptText, "[crash-eof]") {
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

	if strings.Contains(promptText, "[stream-error]") || reRPCError.MatchString(promptText) {
		errMsg := "upstream stream interrupted (simulated)"
		if m := reRPCError.FindStringSubmatch(promptText); len(m) == 2 {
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

	chunks := []string{
		"FAKE_ACP_REPLY: ",
		strings.TrimSpace(promptText),
	}
	if len(writtenFiles) > 0 {
		chunks = append(chunks, "\n\nWrote files: "+strings.Join(writtenFiles, ", "))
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
