package kimi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cory/actrls/internal/agent/adapters"
	"github.com/cory/actrls/internal/protocol"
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
	lastTurnPrompt    string
	lastLoopStepUUID  string
	hasOpenTurn       bool
	hasUnrecoveredErr bool
	lastErr           string
	lastErrAt         int64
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
			Role      string            `json:"role"`
			Content   json.RawMessage   `json:"content"`
			ToolCalls []json.RawMessage `json:"toolCalls"`
		}
		if json.Unmarshal(row.Message, &msg) != nil {
			return
		}
		if msg.Role == "tool" {
			state.hasOpenTurn = true
			return // strips tool, system, etc.
		}
		if msg.Role != "user" && msg.Role != "assistant" {
			return // strips system, etc.
		}
		if msg.Role == "user" {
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
		text := extractKimiText(msg.Content)
		if len(msg.ToolCalls) > 0 || text == "" {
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
			Type     string          `json:"type"`
			StepUUID string          `json:"stepUuid"`
			Error    json.RawMessage `json:"error"`
			Message  string          `json:"message"`
			Reason   string          `json:"reason"`
			Part     struct {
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
		case "tool.call", "tool.result", "step.start":
			state.hasOpenTurn = true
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

var injectedKimiUserPrefixes = []string{
	"<system-reminder>",
	"<kimi-skill-loaded",
	"<bash-input>",
	"<bash-stdout>",
	"<bash-stderr>",
	"User activated the skill ",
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
