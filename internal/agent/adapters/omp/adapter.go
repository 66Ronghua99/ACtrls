package omp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
	sessionsRoot string
	binary       string
	nowFunc      func() time.Time
}

func New(sessionsRoot, binary string) *Adapter {
	if strings.TrimSpace(sessionsRoot) == "" {
		home, _ := os.UserHomeDir()
		sessionsRoot = filepath.Join(home, ".omp", "agent", "sessions")
	}
	sessionsRoot = filepath.Clean(sessionsRoot)
	if strings.TrimSpace(binary) == "" {
		binary = "omp"
	}
	return &Adapter{sessionsRoot: sessionsRoot, binary: binary}
}

func (a *Adapter) Name() string        { return "omp" }
func (a *Adapter) BinaryName() string  { return filepath.Base(a.binary) }
func (a *Adapter) WatchRoots() []string { return []string{a.sessionsRoot} }

func (a *Adapter) ShouldWatchDir(_, dir string) bool {
	base := filepath.Base(filepath.Clean(dir))
	return base != ".git" && base != "node_modules"
}

func (a *Adapter) Discover(ctx context.Context, allowedRoots []string) ([]adapters.SessionRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := os.Stat(a.sessionsRoot); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	var out []adapters.SessionRecord
	walkErr := filepath.WalkDir(a.sessionsRoot, func(path string, d fs.DirEntry, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		if !adapters.IsUnderAnyRoot(path, []string{a.sessionsRoot}) {
			return nil
		}
		rec, perr := a.ParseSessionFile(path)
		if perr != nil || rec == nil || strings.TrimSpace(rec.SessionID) == "" {
			return nil
		}
		if !adapters.IsProjectPathAllowed(rec.ProjectPath, allowedRoots) {
			return nil
		}
		out = append(out, *rec)
		return nil
	})
	if walkErr != nil && ctx.Err() != nil {
		return nil, ctx.Err()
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
		AgentType: "omp",
		FilePath:  filePath,
		Status:    "idle",
	}
	if info != nil {
		rec.UpdatedAt = info.ModTime().Unix()
	}

	reader := bufio.NewReaderSize(f, 64*1024)
	var seq int64
	hasOpenTurn := false
	for {
		rawLine, oversized, readErr := adapters.ReadLineCapped(reader, adapters.MaxJSONLLineBytes)
		if !oversized && len(rawLine) > 0 {
			line := strings.TrimSpace(string(rawLine))
			if line != "" {
				parseOMPLine(line, rec, &seq, &hasOpenTurn)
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
	if hasOpenTurn && !rec.IsAutomated && info != nil && now.Sub(info.ModTime()) <= runningStaleWindow {
		rec.Status = "running"
	} else {
		rec.Status = "idle"
	}
	return rec, nil
}

func parseOMPLine(line string, rec *adapters.SessionRecord, seq *int64, hasOpenTurn *bool) {
	var row struct {
		Type      string          `json:"type"`
		ID        string          `json:"id"`
		CWD       string          `json:"cwd"`
		Title     string          `json:"title"`
		Timestamp json.RawMessage `json:"timestamp"`
		Message   json.RawMessage `json:"message"`
	}
	if json.Unmarshal([]byte(line), &row) != nil {
		return
	}

	switch row.Type {
	case "session":
		if row.ID != "" {
			rec.SessionID = row.ID
		}
		if row.CWD != "" {
			rec.ProjectPath = row.CWD
		}
	case "title":
		if row.Title != "" {
			rec.Title = row.Title
		}
	case "message":
		var msg struct {
			Role       string          `json:"role"`
			StopReason string          `json:"stopReason"`
			Content    json.RawMessage `json:"content"`
		}
		if json.Unmarshal(row.Message, &msg) != nil {
			return
		}
		if msg.Role == "toolResult" || msg.Role == "bashExecution" {
			*hasOpenTurn = true
			return // strips toolResult, bashExecution, system, etc.
		}
		if msg.Role != "user" && msg.Role != "assistant" {
			return // strips system, etc.
		}
		text, hasToolCall := inspectOMPContent(msg.Content, msg.Role == "user")
		if msg.Role == "assistant" {
			stopReason := strings.ToLower(strings.TrimSpace(msg.StopReason))
			switch stopReason {
			case "tooluse", "tool_use":
				*hasOpenTurn = true
			case "stop", "end_turn", "aborted", "error", "length":
				*hasOpenTurn = false
			default:
				*hasOpenTurn = hasToolCall || text == ""
			}
		} else if text != "" {
			*hasOpenTurn = true
		}
		if text == "" {
			return
		}
		*seq++
		ts := parseTimestamp(row.Timestamp, rec.UpdatedAt)
		rec.Messages = append(rec.Messages, protocol.ContentMessage{
			Seq:       *seq,
			Role:      msg.Role,
			Markdown:  text,
			Timestamp: ts,
			Origin:    "local",
		})
		if msg.Role == "user" {
			rec.LatestUserSeq = *seq
			if rec.Title == "" {
				rec.Title = adapters.TruncatePreview(text, 60)
			}
		} else {
			rec.LatestAssistantSeq = *seq
			rec.LatestAssistantMarkdown = text
		}
	}
}

func parseTimestamp(raw json.RawMessage, fallback int64) int64 {
	if len(raw) == 0 {
		return fallback
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(s)); err == nil {
			return t.Unix()
		}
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
	return fallback
}

func isInjectedOMPUserBlock(text string) bool {
	trimmed := strings.TrimSpace(text)
	for _, prefix := range []string{"<system-reminder>", "<environment_context>"} {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
}

func inspectOMPContent(raw json.RawMessage, filterUserInjections bool) (string, bool) {
	var str string
	if json.Unmarshal(raw, &str) == nil {
		str = strings.TrimSpace(str)
		if filterUserInjections && isInjectedOMPUserBlock(str) {
			return "", false
		}
		return str, false
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return "", false
	}
	var parts []string
	hasToolCall := false
	for _, b := range blocks {
		switch b.Type {
		case "text":
			t := strings.TrimSpace(b.Text)
			if t != "" && (!filterUserInjections || !isInjectedOMPUserBlock(t)) {
				parts = append(parts, t)
			}
		case "toolCall", "tool_use":
			hasToolCall = true
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n")), hasToolCall
}

func (a *Adapter) approvalMode(opts adapters.PromptOptions) string {
	perm := strings.TrimSpace(opts.PermissionMode)
	if perm == "" {
		perm = strings.TrimSpace(opts.Policy.DefaultPermission)
	}
	if perm == "full-access" && opts.Policy.AllowFullAccess {
		return "yolo"
	}
	return "write"
}

func validateSessionID(id string) error {
	if id == "" || strings.TrimSpace(id) != id {
		return fmt.Errorf("omp: invalid session id")
	}
	if strings.HasPrefix(id, "-") || id == "." || id == ".." {
		return fmt.Errorf("omp: invalid session id %q", id)
	}
	for _, r := range id {
		if r == 0 || r == '\n' || r == '\r' || r == '/' || r == '\\' || r < 0x20 || r == 0x7f {
			return fmt.Errorf("omp: invalid session id %q", id)
		}
	}
	return nil
}

func (a *Adapter) RunFollowUp(ctx context.Context, rec adapters.SessionRecord, prompt string, opts adapters.PromptOptions) (*exec.Cmd, error) {
	if err := validateSessionID(rec.SessionID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(rec.ProjectPath) == "" {
		return nil, fmt.Errorf("omp: project path is required")
	}
	if strings.ContainsRune(prompt, 0) {
		return nil, fmt.Errorf("omp: prompt must not contain NUL byte")
	}
	bin := a.binary
	if opts.Policy.BinaryPath != "" {
		bin = opts.Policy.BinaryPath
	}
	args := []string{"-p", "--mode=json", "--approval-mode=" + a.approvalMode(opts), "-r", rec.SessionID, "--cwd=" + rec.ProjectPath, "--", prompt}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = rec.ProjectPath
	return cmd, nil
}

func (a *Adapter) RunNewSession(ctx context.Context, projectPath, prompt string, opts adapters.PromptOptions) (*exec.Cmd, error) {
	if strings.TrimSpace(projectPath) == "" {
		return nil, fmt.Errorf("omp: project path is required")
	}
	if strings.ContainsRune(prompt, 0) {
		return nil, fmt.Errorf("omp: prompt must not contain NUL byte")
	}
	bin := a.binary
	if opts.Policy.BinaryPath != "" {
		bin = opts.Policy.BinaryPath
	}
	args := []string{"-p", "--mode=json", "--approval-mode=" + a.approvalMode(opts), "--cwd=" + projectPath, "--", prompt}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = projectPath
	return cmd, nil
}

func (a *Adapter) InteractiveNewSessionSpec(projectPath, prompt string, opts adapters.PromptOptions) (adapters.InteractiveLaunchSpec, error) {
	if strings.TrimSpace(projectPath) == "" {
		return adapters.InteractiveLaunchSpec{}, fmt.Errorf("omp: project path is required")
	}
	if strings.ContainsRune(prompt, 0) {
		return adapters.InteractiveLaunchSpec{}, fmt.Errorf("omp: prompt must not contain NUL byte")
	}
	bin := a.binary
	if opts.Policy.BinaryPath != "" {
		bin = opts.Policy.BinaryPath
	}
	args := []string{"--approval-mode=" + a.approvalMode(opts), "--cwd=" + projectPath}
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
		return adapters.InteractiveLaunchSpec{}, fmt.Errorf("omp: project path is required")
	}
	if strings.ContainsRune(prompt, 0) {
		return adapters.InteractiveLaunchSpec{}, fmt.Errorf("omp: prompt must not contain NUL byte")
	}
	bin := a.binary
	if opts.Policy.BinaryPath != "" {
		bin = opts.Policy.BinaryPath
	}
	args := []string{"--approval-mode=" + a.approvalMode(opts), "--cwd=" + rec.ProjectPath, "-r", rec.SessionID}
	return adapters.InteractiveLaunchSpec{
		Binary:               bin,
		Args:                 args,
		NeedsPromptInjection: true,
	}, nil
}
