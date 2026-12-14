package codex

import (
	"bufio"
	"bytes"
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
	"sync/atomic"
	"time"

	"github.com/cory/actrls/internal/agent/adapters"
	"github.com/cory/actrls/internal/protocol"
)

const (
	readBufSize        = 64 * 1024
	runningStaleWindow = 5 * time.Minute
)

var _ adapters.AgentAdapter = (*Adapter)(nil)

type cachedSession struct {
	key               adapters.FileStatKey
	rec               *adapters.SessionRecord
	hasOpenTask       bool
	hasUnrecoveredErr bool
	lastErr           string
	lastErrAt         int64
	hasModTime        bool
	modTime           time.Time
}

type Adapter struct {
	sessionsRoot string
	binary       string
	nowFunc      func() time.Time
	cache        adapters.FileParseCache[*cachedSession]
	parseCount   atomic.Int64
}

func New(sessionsRoot, binary string) *Adapter {
	if sessionsRoot == "" {
		home, _ := os.UserHomeDir()
		sessionsRoot = filepath.Join(home, ".codex", "sessions")
	}
	sessionsRoot = filepath.Clean(sessionsRoot)
	if binary == "" {
		binary = "codex"
	}
	return &Adapter{sessionsRoot: sessionsRoot, binary: binary}
}

func (a *Adapter) Name() string         { return "codex" }
func (a *Adapter) BinaryName() string   { return filepath.Base(a.binary) }
func (a *Adapter) WatchRoots() []string { return []string{a.sessionsRoot} }

func (a *Adapter) Discover(ctx context.Context, allowedRoots []string) ([]adapters.SessionRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := os.Stat(a.sessionsRoot); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			a.cache.Clear()
		}
		return nil, nil
	}
	seenPaths := make(map[string]struct{})
	walkIncomplete := false
	var out []adapters.SessionRecord
	walkErr := filepath.WalkDir(a.sessionsRoot, func(path string, d fs.DirEntry, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				walkIncomplete = true
			}
			return nil
		}
		if d == nil || d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		if !adapters.IsUnderAnyRoot(path, []string{a.sessionsRoot}) {
			return nil
		}
		rec, parseErr := a.ParseSessionFile(path)
		if !errors.Is(parseErr, os.ErrNotExist) {
			seenPaths[filepath.Clean(path)] = struct{}{}
		}
		if parseErr != nil || rec == nil || rec.SessionID == "" {
			return nil
		}
		if strings.TrimSpace(rec.ProjectPath) == "" || !adapters.IsProjectPathAllowedInContext(ctx, rec.ProjectPath, allowedRoots) {
			return nil
		}
		out = append(out, *rec)
		return nil
	})
	if walkErr != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if ctx.Err() == nil && walkErr == nil && !walkIncomplete {
		a.cache.Prune(seenPaths)
	}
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
	if entry.hasOpenTask && !rec.IsAutomated && entry.hasModTime && now.Sub(entry.modTime) <= runningStaleWindow {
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
		AgentType: "codex",
		FilePath:  filePath,
		Status:    "idle",
	}
	if info != nil {
		rec.UpdatedAt = info.ModTime().Unix()
	}

	reader := bufio.NewReaderSize(f, readBufSize)
	var seq int64
	hasOpenTask := false
	hasUnrecoveredErr := false
	var lastErr string
	var lastErrAt int64
	currentTurnID := ""
	for {
		rawLine, oversized, readErr := adapters.ReadLineCapped(reader, adapters.MaxJSONLLineBytes)
		if !oversized && len(rawLine) > 0 {
			line := bytes.TrimSpace(rawLine)
			if len(line) > 0 {
				var env struct {
					Type      string          `json:"type"`
					Timestamp string          `json:"timestamp"`
					Payload   json.RawMessage `json:"payload"`
				}
				if json.Unmarshal(line, &env) == nil {
					ts := parseISOOrNow(env.Timestamp, rec.UpdatedAt)
					switch env.Type {
					case "session_meta":
						var meta struct {
							ID         string          `json:"id"`
							SessionID  string          `json:"session_id"`
							CWD        string          `json:"cwd"`
							Originator string          `json:"originator"`
							Source     json.RawMessage `json:"source"`
						}
						if json.Unmarshal(env.Payload, &meta) == nil {
							if s := strings.TrimSpace(meta.SessionID); s != "" {
								rec.SessionID = s
							} else if s := strings.TrimSpace(meta.ID); s != "" {
								rec.SessionID = s
							}
							if cwd := strings.TrimSpace(meta.CWD); cwd != "" {
								rec.ProjectPath = cwd
							}
							if isAutomatedCodexMeta(meta.Originator, meta.Source) {
								rec.IsAutomated = true
							}
						}
					case "turn_context":
						var tc struct {
							TurnID string `json:"turn_id"`
							ID     string `json:"id"`
						}
						if json.Unmarshal(env.Payload, &tc) == nil {
							if tid := strings.TrimSpace(tc.TurnID); tid != "" {
								currentTurnID = tid
							} else if tid := strings.TrimSpace(tc.ID); tid != "" {
								currentTurnID = tid
							}
						}
					case "event_msg":
						var ev struct {
							Type           string          `json:"type"`
							TurnID         string          `json:"turn_id"`
							ID             string          `json:"id"`
							Status         string          `json:"status"`
							Message        string          `json:"message"`
							Reason         string          `json:"reason"`
							Error          json.RawMessage `json:"error"`
							WillRetry      *bool           `json:"willRetry"`
							WillRetrySnake *bool           `json:"will_retry"`
						}
						if json.Unmarshal(env.Payload, &ev) == nil {
							willRetry := (ev.WillRetry != nil && *ev.WillRetry) || (ev.WillRetrySnake != nil && *ev.WillRetrySnake)
							switch ev.Type {
							case "task_started":
								hasOpenTask = true
								hasUnrecoveredErr = false
								lastErr = ""
								lastErrAt = 0
								if tid := strings.TrimSpace(ev.TurnID); tid != "" {
									currentTurnID = tid
								} else if tid := strings.TrimSpace(ev.ID); tid != "" {
									currentTurnID = tid
								}
							case "task_complete", "turn_complete":
								hasOpenTask = false
								if strings.EqualFold(strings.TrimSpace(ev.Status), "failed") ||
									strings.EqualFold(strings.TrimSpace(ev.Status), "error") ||
									(len(bytes.TrimSpace(ev.Error)) > 0 && !bytes.Equal(bytes.TrimSpace(ev.Error), []byte("null"))) {
									hasUnrecoveredErr = true
									lastErr = protocol.ExtractSanitizedError(ev.Error, ev.Message, ev.Reason, "Agent turn failed")
									lastErrAt = ts
								}
							case "turn_aborted":
								hasOpenTask = false
								if len(bytes.TrimSpace(ev.Error)) > 0 && !bytes.Equal(bytes.TrimSpace(ev.Error), []byte("null")) {
									hasUnrecoveredErr = true
									lastErr = protocol.ExtractSanitizedError(ev.Error, ev.Message, "Agent turn failed")
									lastErrAt = ts
								}
							case "error", "stream_error", "turn_failed", "task_failed":
								if !willRetry {
									hasOpenTask = false
									hasUnrecoveredErr = true
									lastErr = protocol.ExtractSanitizedError(ev.Error, ev.Message, ev.Reason, "Agent turn failed")
									lastErrAt = ts
								}
							}
						}
					case "response_item":
						var item struct {
							Type    string `json:"type"`
							Role    string `json:"role"`
							Content []struct {
								Type string `json:"type"`
								Text string `json:"text"`
							} `json:"content"`
						}
						if json.Unmarshal(env.Payload, &item) == nil && item.Type == "message" &&
							(item.Role == "user" || item.Role == "assistant") {
							var parts []string
							imageCount := 0
							for _, blk := range item.Content {
								if item.Role == "user" {
									switch blk.Type {
									case "input_text":
										t := strings.TrimSpace(blk.Text)
										if t != "" && !isInjectedCodexUserBlock(t) {
											parts = append(parts, t)
										}
									case "input_image", "image":
										imageCount++
									}
								} else if item.Role == "assistant" && blk.Type == "output_text" {
									if t := strings.TrimSpace(blk.Text); t != "" {
										parts = append(parts, t)
									}
								}
							}
							joined := strings.TrimSpace(strings.Join(parts, "\n\n"))
							if item.Role == "user" {
								joined = adapters.AppendImageMarker(joined, imageCount)
							}
							if joined != "" {
								hasUnrecoveredErr = false
								lastErr = ""
								lastErrAt = 0
								seq++
								rec.Messages = append(rec.Messages, protocol.ContentMessage{
									Seq:       seq,
									Role:      item.Role,
									Markdown:  joined,
									Timestamp: ts,
									Origin:    "local",
									TurnID:    currentTurnID,
								})
								if item.Role == "user" {
									rec.LatestUserSeq = seq
									if rec.Title == "" {
										rec.Title = adapters.TruncatePreview(joined, 60)
									}
								} else {
									rec.LatestAssistantSeq = seq
									rec.LatestAssistantMarkdown = joined
								}
							}
						}
					}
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

	entry := &cachedSession{
		hasOpenTask:       hasOpenTask,
		hasUnrecoveredErr: hasUnrecoveredErr,
		lastErr:           lastErr,
		lastErrAt:         lastErrAt,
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

func isAutomatedCodexMeta(originator string, rawSource json.RawMessage) bool {
	if strings.EqualFold(strings.TrimSpace(originator), "codex_exec") {
		return true
	}
	trimmed := bytes.TrimSpace(rawSource)
	if len(trimmed) == 0 {
		return false
	}
	if trimmed[0] == '{' {
		// Any structured source object (e.g. {"subagent": "review"} or {"subagent": {"thread_spawn": ...}})
		return true
	}
	var src string
	if json.Unmarshal(trimmed, &src) == nil {
		if strings.EqualFold(strings.TrimSpace(src), "exec") {
			return true
		}
	}
	return false
}

var injectedCodexUserPrefixes = []string{
	"# AGENTS.md instructions",
	"<environment_context>",
	"<user_action>",
	"<INSTRUCTIONS>",
	"<permissions instructions>",
	"<skills_instructions>",
	"<collaboration_mode>",
	"<turn_aborted>",
	"<subagent_notification>",
	"<system-reminder>",
	"<multi_agent_role>",
	"<multi_agent_mode>",
	"<tools>",
}

func isInjectedCodexUserBlock(text string) bool {
	trimmed := strings.TrimSpace(text)
	for _, prefix := range injectedCodexUserPrefixes {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
}

func (a *Adapter) buildExecArgs(opts adapters.PromptOptions) []string {
	args := []string{"exec"}
	perm := opts.PermissionMode
	if perm == "" {
		perm = opts.Policy.DefaultPermission
	}
	switch perm {
	case "full-access":
		if opts.Policy.AllowFullAccess {
			args = append(args, "--dangerously-bypass-approvals-and-sandbox")
		} else {
			args = append(args, "--sandbox", "workspace-write")
		}
	case "read-only":
		args = append(args, "--sandbox", "read-only")
	default:
		args = append(args, "--sandbox", "workspace-write")
	}
	return args
}

func (a *Adapter) RunFollowUp(ctx context.Context, rec adapters.SessionRecord, prompt string, opts adapters.PromptOptions) (*exec.Cmd, error) {
	if err := validateSessionID(rec.SessionID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(rec.ProjectPath) == "" {
		return nil, fmt.Errorf("project path is required")
	}
	if strings.ContainsRune(prompt, 0) {
		return nil, fmt.Errorf("prompt must not contain NUL byte")
	}
	bin := a.binary
	if p := strings.TrimSpace(opts.Policy.BinaryPath); p != "" {
		bin = p
	}
	args := append(a.buildExecArgs(opts), "resume", "--", rec.SessionID, prompt)
	cmd := exec.CommandContext(ctx, bin, args...)
	if prompt == "-" {
		cmd.Stdin = strings.NewReader(prompt)
	}
	cmd.Dir = rec.ProjectPath
	return cmd, nil
}

func (a *Adapter) RunNewSession(ctx context.Context, projectPath, prompt string, opts adapters.PromptOptions) (*exec.Cmd, error) {
	if strings.TrimSpace(projectPath) == "" {
		return nil, fmt.Errorf("project path is required")
	}
	if strings.ContainsRune(prompt, 0) {
		return nil, fmt.Errorf("prompt must not contain NUL byte")
	}
	bin := a.binary
	if p := strings.TrimSpace(opts.Policy.BinaryPath); p != "" {
		bin = p
	}
	args := append(a.buildExecArgs(opts), "--", prompt)
	cmd := exec.CommandContext(ctx, bin, args...)
	if prompt == "-" {
		cmd.Stdin = strings.NewReader(prompt)
	}
	cmd.Dir = projectPath
	return cmd, nil
}

func validateSessionID(id string) error {
	if id == "" || strings.TrimSpace(id) != id {
		return fmt.Errorf("invalid session id %q", id)
	}
	if strings.HasPrefix(id, "-") {
		return fmt.Errorf("invalid session id %q: must not start with '-'", id)
	}
	if id == "." || id == ".." {
		return fmt.Errorf("invalid session id %q", id)
	}
	for _, r := range id {
		if r == 0 || r == '\n' || r == '\r' || r == '/' || r == '\\' || r < 0x20 || r == 0x7f {
			return fmt.Errorf("invalid session id %q: contains forbidden character", id)
		}
	}
	return nil
}

func parseISOOrNow(raw string, fallback int64) int64 {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.Unix()
	}
	if fallback > 0 {
		return fallback
	}
	return time.Now().Unix()
}
