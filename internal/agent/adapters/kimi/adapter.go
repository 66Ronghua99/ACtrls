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
	"time"

	"github.com/cory/actrls/internal/agent/adapters"
	"github.com/cory/actrls/internal/protocol"
)

const runningStaleWindow = 5 * time.Minute

var (
	_ adapters.AgentAdapter       = (*Adapter)(nil)
	_ adapters.InteractiveAdapter = (*Adapter)(nil)
	_ adapters.WatchDirFilter     = (*Adapter)(nil)
)

type Adapter struct {
	baseDir string
	binary  string
	nowFunc func() time.Time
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
	var out []adapters.SessionRecord
	for _, id := range order {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		row := byID[id]
		if !adapters.IsProjectPathAllowed(row.WorkDir, allowedRoots) {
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
		if perr != nil || rec == nil {
			continue
		}
		rec.SessionID = row.SessionID
		rec.ProjectPath = row.WorkDir
		out = append(out, *rec)
	}
	return out, nil
}

func (a *Adapter) ParseSessionFile(filePath string) (*adapters.SessionRecord, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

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
	now := time.Now()
	if a.nowFunc != nil {
		now = a.nowFunc()
	}
	if state.hasOpenTurn && !rec.IsAutomated && info != nil && now.Sub(info.ModTime()) <= runningStaleWindow {
		rec.Status = "running"
	} else {
		rec.Status = "idle"
	}
	return rec, nil
}

type kimiParseState struct {
	lastTurnPrompt   string
	lastLoopStepUUID string
	hasOpenTurn      bool
}

func parseKimiLine(line string, rec *adapters.SessionRecord, seq *int64, state *kimiParseState) {
	var row struct {
		Type    string          `json:"type"`
		Time    json.RawMessage `json:"time"`
		Input   json.RawMessage `json:"input"`
		Message json.RawMessage `json:"message"`
		Event   json.RawMessage `json:"event"`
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
		appendKimiMessage(rec, seq, "user", text, ts)

	case "turn.end", "turn.complete", "turn.aborted", "turn.error":
		state.hasOpenTurn = false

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
		state.lastLoopStepUUID = ""
		appendKimiMessage(rec, seq, "assistant", text, ts)

	case "context.append_loop_event":
		var ev struct {
			Type     string `json:"type"`
			StepUUID string `json:"stepUuid"`
			Part     struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"part"`
		}
		if json.Unmarshal(row.Event, &ev) != nil {
			return
		}
		switch ev.Type {
		case "turn.end", "turn.complete", "turn.aborted", "turn.error":
			state.hasOpenTurn = false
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
	for _, b := range blocks {
		if b.Type == "text" {
			t := strings.TrimSpace(b.Text)
			if t != "" && !isInjectedKimiUserBlock(t) {
				parts = append(parts, t)
			}
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n"))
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

func (a *Adapter) InteractiveNewSessionSpec(projectPath, prompt string, opts adapters.PromptOptions) (adapters.InteractiveLaunchSpec, error) {
	if strings.TrimSpace(projectPath) == "" {
		return adapters.InteractiveLaunchSpec{}, fmt.Errorf("kimi-code: project path is required")
	}
	if strings.ContainsRune(prompt, 0) {
		return adapters.InteractiveLaunchSpec{}, fmt.Errorf("kimi-code: prompt must not contain NUL byte")
	}
	bin := a.binary
	if opts.Policy.BinaryPath != "" {
		bin = opts.Policy.BinaryPath
	}
	args := append([]string(nil), a.permArgs(opts)...)
	return adapters.InteractiveLaunchSpec{
		Binary:               bin,
		Args:                 args,
		NeedsPromptInjection: true,
	}, nil
}

func (a *Adapter) InteractiveResumeSpec(rec adapters.SessionRecord, prompt string, opts adapters.PromptOptions) (adapters.InteractiveLaunchSpec, error) {
	if err := validateSessionID(rec.SessionID); err != nil {
		return adapters.InteractiveLaunchSpec{}, err
	}
	if strings.TrimSpace(rec.ProjectPath) == "" {
		return adapters.InteractiveLaunchSpec{}, fmt.Errorf("kimi-code: project path is required")
	}
	if strings.ContainsRune(prompt, 0) {
		return adapters.InteractiveLaunchSpec{}, fmt.Errorf("kimi-code: prompt must not contain NUL byte")
	}
	bin := a.binary
	if opts.Policy.BinaryPath != "" {
		bin = opts.Policy.BinaryPath
	}
	args := []string{"-S", rec.SessionID}
	args = append(args, a.permArgs(opts)...)
	return adapters.InteractiveLaunchSpec{
		Binary:               bin,
		Args:                 args,
		NeedsPromptInjection: true,
	}, nil
}
