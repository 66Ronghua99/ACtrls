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
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/adapters"
	"github.com/66Ronghua99/Hydra/internal/protocol"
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
	seenSessionMeta := false
	hasOpenTask := false
	hasUnrecoveredErr := false
	var lastErr string
	var lastErrAt int64
	currentTurnID := ""
	requestUserInputCalls := make(map[string]codexQuestionMeta)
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
							ID             string          `json:"id"`
							SessionID      string          `json:"session_id"`
							ParentThreadID string          `json:"parent_thread_id"`
							CWD            string          `json:"cwd"`
							Originator     string          `json:"originator"`
							Source         json.RawMessage `json:"source"`
						}
						if json.Unmarshal(env.Payload, &meta) == nil {
							// Codex forked/subagent rollouts prepend the child's own session_meta
							// first, followed by inherited ancestor session_meta headers. Only the
							// first session_meta defines this rollout file's identity and origin;
							// subsequent headers may only backfill missing SessionID/ProjectPath.
							// Prefer payload.id (the rollout's own unique thread ID) over
							// payload.session_id, which newer subagent/review rollouts populate
							// with the parent thread ID.
							metaSessionID := strings.TrimSpace(meta.ID)
							if metaSessionID == "" {
								metaSessionID = strings.TrimSpace(meta.SessionID)
							}
							metaCWD := strings.TrimSpace(meta.CWD)
							hasMetaFields := metaSessionID != "" ||
								metaCWD != "" ||
								strings.TrimSpace(meta.Originator) != "" ||
								strings.TrimSpace(meta.ParentThreadID) != "" ||
								(len(bytes.TrimSpace(meta.Source)) > 0 && !bytes.Equal(bytes.TrimSpace(meta.Source), []byte("null")))
							if !seenSessionMeta {
								if hasMetaFields {
									seenSessionMeta = true
									if metaSessionID != "" {
										rec.SessionID = metaSessionID
									}
									if metaCWD != "" {
										rec.ProjectPath = metaCWD
									}
									if isAutomatedCodexMeta(meta.Originator, meta.Source, meta.ParentThreadID) {
										rec.IsAutomated = true
									}
								}
							} else {
								if rec.SessionID == "" && metaSessionID != "" {
									rec.SessionID = metaSessionID
								}
								if rec.ProjectPath == "" && metaCWD != "" {
									rec.ProjectPath = metaCWD
								}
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
							case "task_started", "turn_started":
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
								currentTurnID = ""
								if strings.EqualFold(strings.TrimSpace(ev.Status), "failed") ||
									strings.EqualFold(strings.TrimSpace(ev.Status), "error") ||
									(len(bytes.TrimSpace(ev.Error)) > 0 && !bytes.Equal(bytes.TrimSpace(ev.Error), []byte("null"))) {
									hasUnrecoveredErr = true
									lastErr = protocol.ExtractSanitizedError(ev.Error, ev.Message, ev.Reason, "Agent turn failed")
									lastErrAt = ts
								}
							case "turn_aborted":
								hasOpenTask = false
								currentTurnID = ""
								if len(bytes.TrimSpace(ev.Error)) > 0 && !bytes.Equal(bytes.TrimSpace(ev.Error), []byte("null")) {
									hasUnrecoveredErr = true
									lastErr = protocol.ExtractSanitizedError(ev.Error, ev.Message, "Agent turn failed")
									lastErrAt = ts
								}
							case "error", "stream_error", "turn_failed", "task_failed":
								if !willRetry {
									hasOpenTask = false
									if ev.Type == "turn_failed" || ev.Type == "task_failed" {
										currentTurnID = ""
									}
									hasUnrecoveredErr = true
									lastErr = protocol.ExtractSanitizedError(ev.Error, ev.Message, ev.Reason, "Agent turn failed")
									lastErrAt = ts
								}
							}
						}
					case "response_item":
						var item struct {
							Type      string          `json:"type"`
							Role      string          `json:"role"`
							Name      string          `json:"name"`
							CallID    string          `json:"call_id"`
							Arguments json.RawMessage `json:"arguments"`
							Output    json.RawMessage `json:"output"`
							Content   []struct {
								Type string `json:"type"`
								Text string `json:"text"`
							} `json:"content"`
						}
						if json.Unmarshal(env.Payload, &item) == nil {
							switch item.Type {
							case "function_call":
								if strings.EqualFold(strings.TrimSpace(item.Name), "request_user_input") {
									if cid := strings.TrimSpace(item.CallID); cid != "" {
										requestUserInputCalls[cid] = parseCodexQuestionMeta(item.Arguments)
									}
								}
							case "function_call_output":
								if cid := strings.TrimSpace(item.CallID); cid != "" {
									if qMeta, ok := requestUserInputCalls[cid]; ok {
										delete(requestUserInputCalls, cid)
										if answer := extractCodexUserInputAnswer(item.Output, qMeta); answer != "" {
											hasUnrecoveredErr = false
											lastErr = ""
											lastErrAt = 0
											seq++
											rec.Messages = append(rec.Messages, protocol.ContentMessage{
												Seq:       seq,
												Role:      "user",
												Markdown:  answer,
												Timestamp: ts,
												Origin:    "local",
												TurnID:    currentTurnID,
											})
											rec.LatestUserSeq = seq
										}
									}
								}
							case "message":
								if item.Role == "user" || item.Role == "assistant" {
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

func isAutomatedCodexMeta(originator string, rawSource json.RawMessage, parentThreadID string) bool {
	if strings.TrimSpace(parentThreadID) != "" {
		return true
	}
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

var injectedCodexUserXMLTags = []string{
	"skill",
	"skills_instructions",
	"environment_context",
	"user_action",
	"instructions",
	"user_instructions",
	"developer_instructions",
	"permissions instructions",
	"collaboration_mode",
	"turn_aborted",
	"subagent_notification",
	"system-reminder",
	"multi_agent_role",
	"multi_agent_mode",
	"tools",
	"ide_context",
	"active_file",
	"apps_instructions",
	"mcp_instructions",
}

func isInjectedCodexUserBlock(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "# agents.md instructions") {
		return true
	}
	if !strings.HasPrefix(lower, "<") {
		return false
	}
	rest := lower[1:]
	for _, tag := range injectedCodexUserXMLTags {
		if !strings.HasPrefix(rest, tag) {
			continue
		}
		after := rest[len(tag):]
		if len(after) == 0 {
			continue
		}
		switch after[0] {
		case '>', ' ', '\t', '\n', '\r', '/':
			return true
		}
	}
	return false
}

type codexQuestionMeta struct {
	order  []string
	labels map[string]string
}

func parseCodexQuestionMeta(rawArgs json.RawMessage) codexQuestionMeta {
	trimmed := bytes.TrimSpace(rawArgs)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return codexQuestionMeta{}
	}
	var str string
	if json.Unmarshal(trimmed, &str) == nil {
		trimmed = bytes.TrimSpace([]byte(str))
	}
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return codexQuestionMeta{}
	}
	var args struct {
		Questions []struct {
			ID     string `json:"id"`
			Header string `json:"header"`
		} `json:"questions"`
	}
	if json.Unmarshal(trimmed, &args) != nil || len(args.Questions) == 0 {
		return codexQuestionMeta{}
	}
	meta := codexQuestionMeta{
		order:  make([]string, 0, len(args.Questions)),
		labels: make(map[string]string, len(args.Questions)),
	}
	for _, q := range args.Questions {
		id := strings.TrimSpace(q.ID)
		if id == "" {
			continue
		}
		meta.order = append(meta.order, id)
		if h := strings.TrimSpace(q.Header); h != "" {
			meta.labels[id] = h
		}
	}
	return meta
}

func hasNonEmptyCodexJSONError(raw json.RawMessage) bool {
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

var codexUserInputCancelPrefixes = []string{
	"user cancelled",
	"user canceled",
	"user aborted",
	"user declined",
	"user rejected",
	"request_user_input cancelled",
	"request_user_input canceled",
	"request_user_input failed",
	"error:",
	"failed:",
}

func extractCodexUserInputAnswer(rawOutput json.RawMessage, meta codexQuestionMeta) string {
	trimmed := bytes.TrimSpace(rawOutput)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	// 1. JSON string (standard Codex function_call_output format)
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			return ""
		}
		if strings.HasPrefix(s, "{") {
			if ans, ok := parseCodexUserInputObject([]byte(s), meta); ok {
				return ans
			}
		}
		return cleanCodexPlainUserInputAnswer(s)
	}
	// 2. Direct JSON object
	if trimmed[0] == '{' {
		if ans, ok := parseCodexUserInputObject(trimmed, meta); ok {
			return ans
		}
		return ""
	}
	// 3. Array of text items
	if trimmed[0] == '[' {
		var items []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(trimmed, &items) == nil {
			var parts []string
			for _, it := range items {
				if t := strings.TrimSpace(it.Text); t != "" {
					parts = append(parts, t)
				}
			}
			joined := strings.TrimSpace(strings.Join(parts, "\n"))
			if joined == "" {
				return ""
			}
			if strings.HasPrefix(joined, "{") {
				if ans, ok := parseCodexUserInputObject([]byte(joined), meta); ok {
					return ans
				}
			}
			return cleanCodexPlainUserInputAnswer(joined)
		}
	}
	return ""
}

func parseCodexUserInputObject(raw []byte, meta codexQuestionMeta) (string, bool) {
	var obj struct {
		Cancelled    bool            `json:"cancelled"`
		Canceled     bool            `json:"canceled"`
		Aborted      bool            `json:"aborted"`
		IsError      bool            `json:"isError"`
		IsErrorSnake bool            `json:"is_error"`
		Status       string          `json:"status"`
		Error        json.RawMessage `json:"error"`
		Answers      json.RawMessage `json:"answers"`
	}
	if json.Unmarshal(raw, &obj) != nil {
		return "", false
	}
	if obj.Cancelled || obj.Canceled || obj.Aborted || obj.IsError || obj.IsErrorSnake || hasNonEmptyCodexJSONError(obj.Error) {
		return "", true
	}
	switch strings.ToLower(strings.TrimSpace(obj.Status)) {
	case "cancelled", "canceled", "aborted", "error", "failed", "rejected":
		return "", true
	}
	ansRaw := bytes.TrimSpace(obj.Answers)
	if len(ansRaw) == 0 || bytes.Equal(ansRaw, []byte("null")) {
		return "", false
	}
	var ansMap map[string]json.RawMessage
	if json.Unmarshal(ansRaw, &ansMap) == nil {
		if len(ansMap) == 0 {
			return "", true
		}
		seen := make(map[string]struct{}, len(ansMap))
		orderedKeys := make([]string, 0, len(ansMap))
		for _, k := range meta.order {
			if _, exists := ansMap[k]; exists {
				orderedKeys = append(orderedKeys, k)
				seen[k] = struct{}{}
			}
		}
		var extraKeys []string
		for k := range ansMap {
			if _, ok := seen[k]; !ok {
				extraKeys = append(extraKeys, k)
			}
		}
		slices.Sort(extraKeys)
		orderedKeys = append(orderedKeys, extraKeys...)

		type pair struct{ label, val string }
		var pairs []pair
		for _, k := range orderedKeys {
			val := extractCodexAnswerValue(ansMap[k])
			if val == "" {
				continue
			}
			label := strings.TrimSpace(meta.labels[k])
			if label == "" {
				label = strings.TrimSpace(k)
			}
			pairs = append(pairs, pair{label: label, val: val})
		}
		if len(pairs) == 0 {
			return "", true
		}
		if len(pairs) == 1 {
			return pairs[0].val, true
		}
		lines := make([]string, 0, len(pairs))
		for _, p := range pairs {
			if p.label != "" {
				lines = append(lines, p.label+": "+p.val)
			} else {
				lines = append(lines, p.val)
			}
		}
		return strings.Join(lines, "\n"), true
	}
	return "", false
}

func extractCodexAnswerValue(raw json.RawMessage) string {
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

func cleanCodexPlainUserInputAnswer(raw string) string {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	trimmed := strings.TrimSpace(normalized)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if lower == "cancelled" || lower == "canceled" || lower == "aborted" {
		return ""
	}
	for _, prefix := range codexUserInputCancelPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return ""
		}
	}
	return trimmed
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
