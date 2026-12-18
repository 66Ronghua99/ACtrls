package kimi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/adapters"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

const runningStaleWindow = 5 * time.Minute

var (
	_ adapters.AgentAdapter   = (*Adapter)(nil)
	_ adapters.WatchDirFilter = (*Adapter)(nil)
)

type cachedSession struct {
	key               adapters.FileStatKey
	rec               *adapters.SessionRecord
	hasOpenTurn       bool
	hasUnrecoveredErr bool
	lastErr           string
	lastErrAt         int64
	hasModTime        bool
	modTime           time.Time
}

type Adapter struct {
	baseDir    string
	binary     string
	nowFunc    func() time.Time
	cache      adapters.FileParseCache[*cachedSession]
	parseCount atomic.Int64
}

func New(baseDir, binary string) *Adapter {
	if strings.TrimSpace(baseDir) == "" {
		home, _ := os.UserHomeDir()
		baseDir = filepath.Join(home, ".kimi-code")
	}
	baseDir = filepath.Clean(baseDir)
	if strings.TrimSpace(binary) == "" {
		candidate := filepath.Join(baseDir, "bin", "kimi")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			binary = candidate
		} else {
			binary = "kimi"
		}
	}
	return &Adapter{baseDir: baseDir, binary: binary}
}

func (a *Adapter) Name() string        { return "kimi-code" }
func (a *Adapter) BinaryName() string  { return filepath.Base(a.binary) }
func (a *Adapter) WatchRoots() []string { return []string{filepath.Join(a.baseDir, "sessions"), a.baseDir} }

// ShouldWatchDir keeps fsnotify focused on baseDir (session_index.jsonl) and
// sessions/<wd>/<sess>/agents/main, skipping bin/, cache/, and other noisy dirs.
func (a *Adapter) ShouldWatchDir(root, dir string) bool {
	cleanDir := filepath.Clean(dir)
	cleanRoot := filepath.Clean(root)
	if cleanRoot == a.baseDir {
		if cleanDir == a.baseDir {
			return true
		}
		rel, err := filepath.Rel(a.baseDir, cleanDir)
		if err != nil {
			return false
		}
		return rel == "sessions" || strings.HasPrefix(rel, "sessions"+string(filepath.Separator))
	}
	base := filepath.Base(cleanDir)
	return base != ".git" && base != "node_modules" && base != "cache" && base != "bin"
}

type indexRow struct {
	SessionID  string `json:"sessionId"`
	WorkDir    string `json:"workDir"`
	SessionDir string `json:"sessionDir"`
}

func (a *Adapter) Discover(ctx context.Context, allowedRoots []string) ([]adapters.SessionRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	idxPath := filepath.Join(a.baseDir, "session_index.jsonl")
	if !adapters.IsUnderAnyRoot(idxPath, []string{a.baseDir}) {
		return nil, nil
	}
	f, err := os.Open(idxPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			a.cache.Clear()
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	byID := make(map[string]indexRow)
	var order []string
	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rawLine, oversized, readErr := adapters.ReadLineCapped(reader, adapters.MaxJSONLLineBytes)
		if !oversized && len(rawLine) > 0 {
			line := strings.TrimSpace(string(rawLine))
			if line != "" {
				var row indexRow
				if json.Unmarshal([]byte(line), &row) == nil && strings.TrimSpace(row.SessionID) != "" {
					if _, exists := byID[row.SessionID]; !exists {
						order = append(order, row.SessionID)
					}
					byID[row.SessionID] = row
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return nil, readErr
		}
	}

	baseRoots := []string{a.baseDir}
	seenPaths := make(map[string]struct{})
	var out []adapters.SessionRecord
	for _, id := range order {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		row := byID[id]
		if !adapters.IsProjectPathAllowedInContext(ctx, row.WorkDir, allowedRoots) {
			continue
		}

		sessDir := strings.TrimSpace(row.SessionDir)
		if sessDir == "" {
			continue
		}
		if !filepath.IsAbs(sessDir) {
			sessDir = filepath.Join(a.baseDir, sessDir)
		}
		sessDir = filepath.Clean(sessDir)
		if !adapters.IsUnderAnyRoot(sessDir, baseRoots) {
			continue
		}

		wirePath := filepath.Join(sessDir, "agents", "main", "wire.jsonl")
		if !adapters.IsUnderAnyRoot(wirePath, baseRoots) {
			continue
		}

		rec, perr := a.ParseSessionFile(wirePath)
		if !errors.Is(perr, os.ErrNotExist) {
			seenPaths[filepath.Clean(wirePath)] = struct{}{}
		}
		if perr != nil || rec == nil {
			continue
		}
		rec.SessionID = row.SessionID
		rec.ProjectPath = row.WorkDir
		out = append(out, *rec)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	a.cache.Prune(seenPaths)
	return out, nil
}

func (a *Adapter) applyStatus(rec *adapters.SessionRecord, entry *cachedSession) {
	rec.Status = "idle"
	rec.LastError = ""
	rec.LastErrorAt = 0

	now := time.Now()
	if a.nowFunc != nil {
		now = a.nowFunc()
	}
	if entry.hasOpenTurn && !rec.IsAutomated && entry.hasModTime && now.Sub(entry.modTime) <= runningStaleWindow {
		rec.Status = "running"
	} else if entry.hasUnrecoveredErr {
		rec.Status = "error"
		rec.LastError = entry.lastErr
		rec.LastErrorAt = entry.lastErrAt
	}
}

func (a *Adapter) ParseSessionFile(filePath string) (*adapters.SessionRecord, error) {
	cleanPath := filepath.Clean(filePath)
	if statInfo, statErr := os.Stat(filePath); statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			a.cache.Delete(cleanPath)
		}
		return nil, statErr
	} else if key, ok := adapters.NewFileStatKey(cleanPath, statInfo); ok {
		if entry, hit := a.cache.Get(cleanPath); hit && entry.key == key {
			rec := adapters.CloneSessionRecord(entry.rec)
			rec.FilePath = filePath
			a.applyStatus(rec, entry)
			return rec, nil
		}
	}

	f, err := os.Open(filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			a.cache.Delete(cleanPath)
		}
		return nil, err
	}
	defer f.Close()

	a.parseCount.Add(1)

	info, _ := f.Stat()
	rec := &adapters.SessionRecord{
		AgentType: "kimi-code",
		FilePath:  filePath,
		Status:    "idle",
	}
	if info != nil {
		rec.UpdatedAt = info.ModTime().Unix()
	}

	reader := bufio.NewReaderSize(f, 64*1024)
	var seq int64
	state := &kimiParseState{}
	for {
		rawLine, oversized, readErr := adapters.ReadLineCapped(reader, adapters.MaxJSONLLineBytes)
		if !oversized && len(rawLine) > 0 {
			line := strings.TrimSpace(string(rawLine))
			if line != "" {
				parseKimiLine(line, rec, &seq, state)
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return rec, readErr
		}
	}
	entry := &cachedSession{
		hasOpenTurn:       state.hasOpenTurn,
		hasUnrecoveredErr: state.hasUnrecoveredErr,
		lastErr:           state.lastErr,
		lastErrAt:         state.lastErrAt,
	}
	if info != nil {
		entry.hasModTime = true
		entry.modTime = info.ModTime()
	}
	if key, ok := adapters.NewFileStatKey(cleanPath, info); ok {
		if postInfo, postErr := f.Stat(); postErr == nil &&
			postInfo.Size() == info.Size() &&
			postInfo.ModTime().UnixNano() == info.ModTime().UnixNano() {
			stored := *entry
			stored.key = key
			stored.rec = adapters.CloneSessionRecord(rec)
			a.cache.Set(cleanPath, &stored)
		}
	}
	a.applyStatus(rec, entry)
	return rec, nil
}

type kimiParseState struct {
	lastTurnPrompt        string
	lastLoopStepUUID      string
	hasOpenTurn           bool
	hasUnrecoveredErr     bool
	lastErr               string
	lastErrAt             int64
	askToolCallIDs        map[string]struct{}
	emittedAskToolCallIDs map[string]struct{}
}

func (s *kimiParseState) recordAskToolCall(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	if s.askToolCallIDs == nil {
		s.askToolCallIDs = make(map[string]struct{})
	}
	s.askToolCallIDs[id] = struct{}{}
}

func (s *kimiParseState) isAskToolCall(id string) bool {
	id = strings.TrimSpace(id)
	if id == "" || s.askToolCallIDs == nil {
		return false
	}
	_, ok := s.askToolCallIDs[id]
	return ok
}

func (s *kimiParseState) hasEmittedAskToolCall(id string) bool {
	id = strings.TrimSpace(id)
	if id == "" || s.emittedAskToolCallIDs == nil {
		return false
	}
	_, ok := s.emittedAskToolCallIDs[id]
	return ok
}

func (s *kimiParseState) markAskToolCallEmitted(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	if s.emittedAskToolCallIDs == nil {
		s.emittedAskToolCallIDs = make(map[string]struct{})
	}
	s.emittedAskToolCallIDs[id] = struct{}{}
}

func parseKimiLine(line string, rec *adapters.SessionRecord, seq *int64, state *kimiParseState) {
	var row struct {
		Type    string          `json:"type"`
		Time    json.RawMessage `json:"time"`
		Input   json.RawMessage `json:"input"`
		Message json.RawMessage `json:"message"`
		Event   json.RawMessage `json:"event"`
		Error   json.RawMessage `json:"error"`
		Reason  string          `json:"reason"`
	}
	if json.Unmarshal([]byte(line), &row) != nil {
		return
	}
	ts := parseKimiTimestamp(row.Time, rec.UpdatedAt)

	switch row.Type {
	case "turn.prompt":
		text := extractKimiUserText(row.Input)
		if text == "" {
			return
		}
		state.lastLoopStepUUID = ""
		state.lastTurnPrompt = text
		state.hasOpenTurn = true
		state.hasUnrecoveredErr = false
		state.lastErr = ""
		state.lastErrAt = 0
		appendKimiMessage(rec, seq, "user", text, ts)

	case "turn.end", "turn.complete", "turn.aborted":
		state.hasOpenTurn = false

	case "turn.error":
		state.hasOpenTurn = false
		state.hasUnrecoveredErr = true
		state.lastErr = protocol.ExtractSanitizedError(row.Error, extractKimiErrorString(row.Message), row.Reason, "Agent turn failed")
		state.lastErrAt = ts

	case "context.append_message":
		var msg struct {
			Role            string            `json:"role"`
			Origin          json.RawMessage   `json:"origin"`
			ToolCallID      string            `json:"toolCallId"`
			ToolCallIDSnake string            `json:"tool_call_id"`
			ToolName        string            `json:"toolName"`
			ToolNameSnake   string            `json:"tool_name"`
			Name            string            `json:"name"`
			IsError         bool              `json:"isError"`
			IsErrorSnake    bool              `json:"is_error"`
			Error           json.RawMessage   `json:"error"`
			Content         json.RawMessage   `json:"content"`
			ToolCalls       []json.RawMessage `json:"toolCalls"`
			ToolCallsSnake  []json.RawMessage `json:"tool_calls"`
		}
		if json.Unmarshal(row.Message, &msg) != nil {
			return
		}
		if msg.Role == "tool" {
			state.hasOpenTurn = true
			tcID := firstNonEmptyString(msg.ToolCallID, msg.ToolCallIDSnake)
			toolName := firstNonEmptyString(msg.ToolName, msg.ToolNameSnake, msg.Name)
			isAsk := (tcID != "" && state.isAskToolCall(tcID)) || isKimiAskUserQuestionTool(toolName)
			if isAsk && !state.hasEmittedAskToolCall(tcID) && !msg.IsError && !msg.IsErrorSnake && !hasNonEmptyJSONError(msg.Error) {
				if answer := extractKimiAskAnswer(msg.Content); answer != "" {
					state.lastTurnPrompt = ""
					state.lastLoopStepUUID = ""
					state.hasUnrecoveredErr = false
					state.lastErr = ""
					state.lastErrAt = 0
					appendKimiUserReply(rec, seq, answer, ts)
					state.markAskToolCallEmitted(tcID)
				}
			}
			return // strips all other tool, system, etc.
		}
		if msg.Role != "user" && msg.Role != "assistant" {
			return // strips system, etc.
		}
		if msg.Role == "user" {
			if isFilteredKimiOrigin(msg.Origin) {
				return
			}
			text := extractKimiUserText(msg.Content)
			if text == "" {
				return
			}
			state.hasOpenTurn = true
			state.hasUnrecoveredErr = false
			state.lastErr = ""
			state.lastErrAt = 0
			if state.lastTurnPrompt != "" && text == state.lastTurnPrompt {
				state.lastTurnPrompt = ""
				return // avoid duplicating prompt already emitted by turn.prompt
			}
			state.lastTurnPrompt = ""
			state.lastLoopStepUUID = ""
			appendKimiMessage(rec, seq, "user", text, ts)
			return
		}
		allToolCalls := msg.ToolCalls
		if len(msg.ToolCallsSnake) > 0 {
			allToolCalls = append(allToolCalls, msg.ToolCallsSnake...)
		}
		for _, rawTC := range allToolCalls {
			recordKimiToolCallIfAsk(rawTC, state)
		}
		text := extractKimiText(msg.Content)
		if len(allToolCalls) > 0 || text == "" {
			state.hasOpenTurn = true
		} else {
			state.hasOpenTurn = false
		}
		if text == "" {
			return
		}
		state.hasUnrecoveredErr = false
		state.lastErr = ""
		state.lastErrAt = 0
		state.lastLoopStepUUID = ""
		appendKimiMessage(rec, seq, "assistant", text, ts)

	case "context.append_loop_event":
		var ev struct {
			Type            string          `json:"type"`
			StepUUID        string          `json:"stepUuid"`
			ID              string          `json:"id"`
			ToolCallID      string          `json:"toolCallId"`
			ToolCallIDSnake string          `json:"tool_call_id"`
			Name            string          `json:"name"`
			ToolName        string          `json:"toolName"`
			ToolNameSnake   string          `json:"tool_name"`
			ToolCall        json.RawMessage `json:"toolCall"`
			ToolCallSnake   json.RawMessage `json:"tool_call"`
			IsError         bool            `json:"isError"`
			IsErrorSnake    bool            `json:"is_error"`
			Error           json.RawMessage `json:"error"`
			Message         string          `json:"message"`
			Reason          string          `json:"reason"`
			Result          json.RawMessage `json:"result"`
			ReturnValue     json.RawMessage `json:"returnValue"`
			ReturnValSnake  json.RawMessage `json:"return_value"`
			Output          json.RawMessage `json:"output"`
			Content         json.RawMessage `json:"content"`
			Part            struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"part"`
		}
		if json.Unmarshal(row.Event, &ev) != nil {
			return
		}
		switch ev.Type {
		case "turn.end", "turn.complete", "turn.aborted":
			state.hasOpenTurn = false
			return
		case "turn.error":
			state.hasOpenTurn = false
			state.hasUnrecoveredErr = true
			state.lastErr = protocol.ExtractSanitizedError(ev.Error, ev.Message, ev.Reason, "Agent turn failed")
			state.lastErrAt = ts
			return
		case "step.start":
			state.hasOpenTurn = true
			return
		case "tool.call":
			state.hasOpenTurn = true
			tcID := firstNonEmptyString(ev.ToolCallID, ev.ToolCallIDSnake, ev.ID)
			toolName := firstNonEmptyString(ev.Name, ev.ToolName, ev.ToolNameSnake)
			if isKimiAskUserQuestionTool(toolName) && tcID != "" {
				state.recordAskToolCall(tcID)
			}
			recordKimiToolCallIfAsk(ev.ToolCall, state)
			recordKimiToolCallIfAsk(ev.ToolCallSnake, state)
			return
		case "tool.result":
			state.hasOpenTurn = true
			tcID := firstNonEmptyString(ev.ToolCallID, ev.ToolCallIDSnake)
			toolName := firstNonEmptyString(ev.ToolName, ev.ToolNameSnake, ev.Name)
			isAsk := (tcID != "" && state.isAskToolCall(tcID)) || isKimiAskUserQuestionTool(toolName)
			if isAsk && !state.hasEmittedAskToolCall(tcID) && !ev.IsError && !ev.IsErrorSnake && !hasNonEmptyJSONError(ev.Error) {
				if answer := extractKimiAskAnswer(ev.ReturnValue, ev.ReturnValSnake, ev.Result, ev.Output, ev.Content); answer != "" {
					state.lastTurnPrompt = ""
					state.lastLoopStepUUID = ""
					state.hasUnrecoveredErr = false
					state.lastErr = ""
					state.lastErrAt = 0
					appendKimiUserReply(rec, seq, answer, ts)
					state.markAskToolCallEmitted(tcID)
				}
			}
			return
		case "content.part":
			if ev.Part.Type != "text" {
				return // strips think / thinking blocks
			}
			text := strings.TrimSpace(ev.Part.Text)
			if text == "" {
				return
			}
			state.lastTurnPrompt = ""
			state.hasUnrecoveredErr = false
			state.lastErr = ""
			state.lastErrAt = 0
			if ev.StepUUID != "" && ev.StepUUID == state.lastLoopStepUUID && len(rec.Messages) > 0 && rec.Messages[len(rec.Messages)-1].Role == "assistant" {
				last := &rec.Messages[len(rec.Messages)-1]
				last.Markdown = strings.TrimSpace(last.Markdown + "\n\n" + text)
				last.Timestamp = ts
				rec.LatestAssistantMarkdown = last.Markdown
				return
			}
			state.lastLoopStepUUID = ev.StepUUID
			appendKimiMessage(rec, seq, "assistant", text, ts)
		}
	}
}

func extractKimiErrorString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

func appendKimiMessage(rec *adapters.SessionRecord, seq *int64, role, text string, ts int64) {
	*seq++
	rec.Messages = append(rec.Messages, protocol.ContentMessage{
		Seq:       *seq,
		Role:      role,
		Markdown:  text,
		Timestamp: ts,
		Origin:    "local",
	})
	if role == "user" {
		rec.LatestUserSeq = *seq
		if rec.Title == "" {
			rec.Title = adapters.TruncatePreview(text, 60)
		}
	} else {
		rec.LatestAssistantSeq = *seq
		rec.LatestAssistantMarkdown = text
	}
}

func appendKimiUserReply(rec *adapters.SessionRecord, seq *int64, text string, ts int64) {
	*seq++
	rec.Messages = append(rec.Messages, protocol.ContentMessage{
		Seq:       *seq,
		Role:      "user",
		Markdown:  text,
		Timestamp: ts,
		Origin:    "local",
	})
	rec.LatestUserSeq = *seq
}

func firstNonEmptyString(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func hasNonEmptyJSONError(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		return strings.TrimSpace(s) != ""
	}
	return true
}

func isKimiAskUserQuestionTool(name string) bool {
	trimmed := strings.TrimSpace(name)
	return strings.EqualFold(trimmed, "AskUserQuestion") || strings.EqualFold(trimmed, "ask_user_question")
}

func recordKimiToolCallIfAsk(raw json.RawMessage, state *kimiParseState) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return
	}
	var tc struct {
		ID              string `json:"id"`
		ToolCallID      string `json:"toolCallId"`
		ToolCallIDSnake string `json:"tool_call_id"`
		Name            string `json:"name"`
		ToolName        string `json:"toolName"`
		ToolNameSnake   string `json:"tool_name"`
		Function        *struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if json.Unmarshal(raw, &tc) != nil {
		return
	}
	fnName := ""
	if tc.Function != nil {
		fnName = tc.Function.Name
	}
	name := firstNonEmptyString(tc.Name, tc.ToolName, tc.ToolNameSnake, fnName)
	id := firstNonEmptyString(tc.ToolCallID, tc.ToolCallIDSnake, tc.ID)
	if isKimiAskUserQuestionTool(name) && id != "" {
		state.recordAskToolCall(id)
	}
}

var kimiAskErrorOrCancelPrefixes = []string{
	"user cancelled",
	"user canceled",
	"user aborted",
	"user declined",
	"user dismissed",
	"user rejected",
	"question cancelled",
	"question canceled",
	"cancelled by user",
	"canceled by user",
	"error:",
	"tool error:",
}

func extractKimiAskAnswer(raws ...json.RawMessage) string {
	for _, raw := range raws {
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			continue
		}
		if answer, handled := parseKimiAskRaw(trimmed); handled {
			return answer
		}
	}
	return ""
}

func parseKimiAskRaw(trimmed []byte) (string, bool) {
	// 1. JSON string: may contain structured JSON or plain text.
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			return "", false
		}
		if strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[") {
			if inner, ok := parseKimiAskJSONContainer([]byte(s)); ok {
				return inner, true
			}
		}
		return cleanKimiAskText(s), true
	}
	// 2. JSON object / array directly.
	if ans, ok := parseKimiAskJSONContainer(trimmed); ok {
		return ans, true
	}
	return "", false
}

func parseKimiAskJSONContainer(trimmed []byte) (string, bool) {
	// Content block array: [{"type":"text","text":"..."}]
	if len(trimmed) > 0 && trimmed[0] == '[' {
		text := extractKimiText(trimmed)
		if text == "" {
			return "", false
		}
		if strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[") {
			if inner, ok := parseKimiAskJSONContainer([]byte(text)); ok {
				return inner, true
			}
		}
		return cleanKimiAskText(text), true
	}
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return "", false
	}
	var obj struct {
		IsError      bool            `json:"isError"`
		IsErrorSnake bool            `json:"is_error"`
		Cancelled    bool            `json:"cancelled"`
		Canceled     bool            `json:"canceled"`
		Aborted      bool            `json:"aborted"`
		Status       string          `json:"status"`
		Error        json.RawMessage `json:"error"`
		Answers      json.RawMessage `json:"answers"`
		Output       json.RawMessage `json:"output"`
		Content      json.RawMessage `json:"content"`
		Message      json.RawMessage `json:"message"`
	}
	if json.Unmarshal(trimmed, &obj) != nil {
		return "", false
	}
	if obj.IsError || obj.IsErrorSnake || obj.Cancelled || obj.Canceled || obj.Aborted || hasNonEmptyJSONError(obj.Error) {
		return "", true
	}
	switch strings.ToLower(strings.TrimSpace(obj.Status)) {
	case "error", "failed", "cancelled", "canceled", "aborted", "rejected":
		return "", true
	}
	if len(bytes.TrimSpace(obj.Answers)) > 0 && !bytes.Equal(bytes.TrimSpace(obj.Answers), []byte("null")) {
		return formatKimiAnswersJSON(obj.Answers), true
	}
	for _, field := range []json.RawMessage{obj.Output, obj.Content, obj.Message} {
		ft := bytes.TrimSpace(field)
		if len(ft) == 0 || bytes.Equal(ft, []byte("null")) {
			continue
		}
		if ans, ok := parseKimiAskRaw(ft); ok {
			return ans, true
		}
	}
	return "", false
}

func formatKimiAnswersJSON(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	// Map of question/id -> string, []string, or {"answers": []string}
	var objMap map[string]json.RawMessage
	if json.Unmarshal(trimmed, &objMap) == nil {
		if len(objMap) == 0 {
			return ""
		}
		keys := make([]string, 0, len(objMap))
		for k := range objMap {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		type kv struct{ k, v string }
		var entries []kv
		for _, k := range keys {
			v := extractAnswerEntryValue(objMap[k])
			if v != "" {
				entries = append(entries, kv{k: strings.TrimSpace(k), v: v})
			}
		}
		if len(entries) == 0 {
			return ""
		}
		if len(entries) == 1 {
			return entries[0].v
		}
		lines := make([]string, 0, len(entries))
		for _, e := range entries {
			if e.k != "" {
				lines = append(lines, e.k+": "+e.v)
			} else {
				lines = append(lines, e.v)
			}
		}
		return strings.Join(lines, "\n")
	}
	// Array of objects: [{"question":"...","answer":"..."}] or []string
	var strList []string
	if json.Unmarshal(trimmed, &strList) == nil {
		var clean []string
		for _, s := range strList {
			if t := strings.TrimSpace(s); t != "" {
				clean = append(clean, t)
			}
		}
		return strings.Join(clean, ", ")
	}
	var items []struct {
		Header   string   `json:"header"`
		Question string   `json:"question"`
		Answer   string   `json:"answer"`
		Answers  []string `json:"answers"`
	}
	if json.Unmarshal(trimmed, &items) == nil && len(items) > 0 {
		var lines []string
		for _, it := range items {
			val := strings.TrimSpace(it.Answer)
			if val == "" && len(it.Answers) > 0 {
				var vals []string
				for _, a := range it.Answers {
					if t := strings.TrimSpace(a); t != "" {
						vals = append(vals, t)
					}
				}
				val = strings.Join(vals, ", ")
			}
			if val == "" {
				continue
			}
			if len(items) == 1 {
				return val
			}
			label := firstNonEmptyString(it.Header, it.Question)
			if label != "" {
				lines = append(lines, label+": "+val)
			} else {
				lines = append(lines, val)
			}
		}
		return strings.Join(lines, "\n")
	}
	return ""
}

func extractAnswerEntryValue(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		return strings.TrimSpace(s)
	}
	var list []string
	if json.Unmarshal(trimmed, &list) == nil {
		var clean []string
		for _, item := range list {
			if t := strings.TrimSpace(item); t != "" {
				clean = append(clean, t)
			}
		}
		return strings.Join(clean, ", ")
	}
	var nested struct {
		Answers []string `json:"answers"`
		Answer  string   `json:"answer"`
	}
	if json.Unmarshal(trimmed, &nested) == nil {
		if len(nested.Answers) > 0 {
			var clean []string
			for _, item := range nested.Answers {
				if t := strings.TrimSpace(item); t != "" {
					clean = append(clean, t)
				}
			}
			return strings.Join(clean, ", ")
		}
		return strings.TrimSpace(nested.Answer)
	}
	return ""
}

func cleanKimiAskText(raw string) string {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	trimmed := strings.TrimSpace(normalized)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	for _, prefix := range []string{
		"user has answered your questions:",
		"user selected:",
		"user provided custom input:",
		"user answered:",
		"user answers:",
	} {
		if strings.HasPrefix(lower, prefix) {
			rest := strings.TrimSpace(trimmed[len(prefix):])
			const trailingNote = ". You can now continue with the user's answers in mind."
			if strings.HasSuffix(rest, trailingNote) {
				rest = strings.TrimSpace(strings.TrimSuffix(rest, trailingNote))
			}
			return rest
		}
	}
	if lower == "cancelled" || lower == "canceled" || lower == "aborted" {
		return ""
	}
	for _, prefix := range kimiAskErrorOrCancelPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return ""
		}
	}
	return trimmed
}

var injectedKimiUserPrefixes = []string{
	"<system-reminder>",
	"<kimi-skill-loaded",
	"<skill-loaded",
	"<bash-input>",
	"<bash-stdout>",
	"<bash-stderr>",
	"User activated the skill ",
	"Skill tool loaded instructions for this request.",
}

func isFilteredKimiOrigin(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	var origin struct {
		Kind string `json:"kind"`
	}
	if json.Unmarshal(trimmed, &origin) != nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(origin.Kind)) {
	case "skill_activation", "injection", "task":
		return true
	default:
		return false
	}
}

func isInjectedKimiUserBlock(text string) bool {
	trimmed := strings.TrimSpace(text)
	for _, prefix := range injectedKimiUserPrefixes {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
}

func extractKimiUserText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		s = strings.TrimSpace(s)
		if s == "" || isInjectedKimiUserBlock(s) {
			return ""
		}
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	imageCount := 0
	for _, b := range blocks {
		switch b.Type {
		case "text":
			t := strings.TrimSpace(b.Text)
			if t != "" && !isInjectedKimiUserBlock(t) {
				parts = append(parts, t)
			}
		case "image", "image_url", "input_image":
			imageCount++
		}
	}
	return adapters.AppendImageMarker(strings.Join(parts, "\n\n"), imageCount)
}

func parseKimiTimestamp(raw json.RawMessage, fallback int64) int64 {
	if len(raw) == 0 {
		return fallback
	}
	var n float64
	if json.Unmarshal(raw, &n) == nil {
		ts := int64(n)
		for ts > 1_000_000_000_000 {
			ts /= 1000
		}
		if ts > 0 {
			return ts
		}
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(s)); err == nil {
			return t.Unix()
		}
	}
	return fallback
}

func extractKimiText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" {
			if t := strings.TrimSpace(b.Text); t != "" {
				parts = append(parts, t)
			}
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n"))
}

func (a *Adapter) permArgs(opts adapters.PromptOptions) []string {
	perm := strings.TrimSpace(opts.PermissionMode)
	if perm == "" {
		perm = strings.TrimSpace(opts.Policy.DefaultPermission)
	}
	if perm == "full-access" && opts.Policy.AllowFullAccess {
		return []string{"--yolo"}
	}
	// kimi CLI forbids combining --auto with --prompt (-p), so default mode omits --auto.
	return nil
}

func validateSessionID(id string) error {
	if id == "" || strings.TrimSpace(id) != id {
		return fmt.Errorf("kimi-code: invalid session id")
	}
	if strings.HasPrefix(id, "-") || id == "." || id == ".." {
		return fmt.Errorf("kimi-code: invalid session id %q", id)
	}
	for _, r := range id {
		if r == 0 || r == '\n' || r == '\r' || r == '/' || r == '\\' || r < 0x20 || r == 0x7f {
			return fmt.Errorf("kimi-code: invalid session id %q", id)
		}
	}
	return nil
}

func (a *Adapter) RunFollowUp(ctx context.Context, rec adapters.SessionRecord, prompt string, opts adapters.PromptOptions) (*exec.Cmd, error) {
	if err := validateSessionID(rec.SessionID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(rec.ProjectPath) == "" {
		return nil, fmt.Errorf("kimi-code: project path is required")
	}
	if strings.ContainsRune(prompt, 0) {
		return nil, fmt.Errorf("kimi-code: prompt must not contain NUL byte")
	}
	bin := a.binary
	if opts.Policy.BinaryPath != "" {
		bin = opts.Policy.BinaryPath
	}
	args := []string{"-S", rec.SessionID}
	args = append(args, a.permArgs(opts)...)
	args = append(args, "--output-format", "stream-json", "-p="+prompt)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = rec.ProjectPath
	return cmd, nil
}

func (a *Adapter) RunNewSession(ctx context.Context, projectPath, prompt string, opts adapters.PromptOptions) (*exec.Cmd, error) {
	if strings.TrimSpace(projectPath) == "" {
		return nil, fmt.Errorf("kimi-code: project path is required")
	}
	if strings.ContainsRune(prompt, 0) {
		return nil, fmt.Errorf("kimi-code: prompt must not contain NUL byte")
	}
	bin := a.binary
	if opts.Policy.BinaryPath != "" {
		bin = opts.Policy.BinaryPath
	}
	args := a.permArgs(opts)
	args = append(args, "--output-format", "stream-json", "-p="+prompt)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = projectPath
	return cmd, nil
}
