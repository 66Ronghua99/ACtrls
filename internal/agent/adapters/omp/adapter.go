package omp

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
	sessionsRoot string
	binary       string
	nowFunc      func() time.Time
	cache        adapters.FileParseCache[*cachedSession]
	parseCount   atomic.Int64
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
			a.cache.Clear()
			return nil, nil
		}
		return nil, err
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
		rec, perr := a.ParseSessionFile(path)
		if !errors.Is(perr, os.ErrNotExist) {
			seenPaths[filepath.Clean(path)] = struct{}{}
		}
		if perr != nil || rec == nil || strings.TrimSpace(rec.SessionID) == "" {
			return nil
		}
		if !adapters.IsProjectPathAllowedInContext(ctx, rec.ProjectPath, allowedRoots) {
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
		AgentType: "omp",
		FilePath:  filePath,
		Status:    "idle",
	}
	if info != nil {
		rec.UpdatedAt = info.ModTime().Unix()
	}

	reader := bufio.NewReaderSize(f, 64*1024)
	var seq int64
	state := &ompParseState{}
	for {
		rawLine, oversized, readErr := adapters.ReadLineCapped(reader, adapters.MaxJSONLLineBytes)
		if !oversized && len(rawLine) > 0 {
			line := strings.TrimSpace(string(rawLine))
			if line != "" {
				parseOMPLine(line, rec, &seq, state)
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

type ompParseState struct {
	hasOpenTurn       bool
	hasUnrecoveredErr bool
	lastErr           string
	lastErrAt         int64
}

func parseOMPLine(line string, rec *adapters.SessionRecord, seq *int64, state *ompParseState) {
	var row struct {
		Type         string          `json:"type"`
		ID           string          `json:"id"`
		CWD          string          `json:"cwd"`
		Title        string          `json:"title"`
		Timestamp    json.RawMessage `json:"timestamp"`
		Message      json.RawMessage `json:"message"`
		Error        json.RawMessage `json:"error"`
		ErrorMessage string          `json:"errorMessage"`
	}
	if json.Unmarshal([]byte(line), &row) != nil {
		return
	}
	ts := parseTimestamp(row.Timestamp, rec.UpdatedAt)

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
	case "error":
		state.hasOpenTurn = false
		state.hasUnrecoveredErr = true
		var msgStr string
		_ = json.Unmarshal(row.Message, &msgStr)
		state.lastErr = protocol.ExtractSanitizedError(row.Error, row.ErrorMessage, msgStr, "Agent turn failed")
		state.lastErrAt = ts
	case "message":
		var msg struct {
			Role          string          `json:"role"`
			ToolName      string          `json:"toolName"`
			ToolNameSnake string          `json:"tool_name"`
			IsError       bool            `json:"isError"`
			IsErrorSnake  bool            `json:"is_error"`
			StopReason    string          `json:"stopReason"`
			ErrorMessage  string          `json:"errorMessage"`
			Error         json.RawMessage `json:"error"`
			Content       json.RawMessage `json:"content"`
			Details       json.RawMessage `json:"details"`
		}
		if json.Unmarshal(row.Message, &msg) != nil {
			return
		}
		if msg.Role == "toolResult" || msg.Role == "bashExecution" {
			state.hasOpenTurn = true
			toolName := strings.TrimSpace(msg.ToolName)
			if toolName == "" {
				toolName = strings.TrimSpace(msg.ToolNameSnake)
			}
			isErr := msg.IsError || msg.IsErrorSnake || hasNonEmptyJSONError(msg.Error)
			if msg.Role == "toolResult" && strings.EqualFold(toolName, "ask") && !isErr {
				if answer := extractOMPAskReply(msg.Content, msg.Details); answer != "" {
					state.hasUnrecoveredErr = false
					state.lastErr = ""
					state.lastErrAt = 0
					*seq++
					rec.Messages = append(rec.Messages, protocol.ContentMessage{
						Seq:       *seq,
						Role:      "user",
						Markdown:  answer,
						Timestamp: ts,
						Origin:    "local",
					})
					rec.LatestUserSeq = *seq
				}
			}
			return // strips all other toolResult, bashExecution, system, etc.
		}
		if msg.Role != "user" && msg.Role != "assistant" {
			return // strips system, etc.
		}
		text, hasToolCall := inspectOMPContent(msg.Content, msg.Role == "user")
		stopReason := ""
		if msg.Role == "assistant" {
			stopReason = strings.ToLower(strings.TrimSpace(msg.StopReason))
			switch stopReason {
			case "tooluse", "tool_use":
				state.hasOpenTurn = true
			case "error":
				state.hasOpenTurn = false
				state.hasUnrecoveredErr = true
				state.lastErr = protocol.ExtractSanitizedError(msg.Error, msg.ErrorMessage, "Agent turn failed")
				state.lastErrAt = ts
			case "stop", "end_turn", "aborted", "length":
				state.hasOpenTurn = false
			default:
				state.hasOpenTurn = hasToolCall || text == ""
			}
		} else if text != "" {
			state.hasOpenTurn = true
		}
		if text == "" {
			return
		}
		if msg.Role == "user" || stopReason != "error" {
			state.hasUnrecoveredErr = false
			state.lastErr = ""
			state.lastErrAt = 0
		}
		*seq++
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
	imageCount := 0
	for _, b := range blocks {
		switch b.Type {
		case "text":
			t := strings.TrimSpace(b.Text)
			if t != "" && (!filterUserInjections || !isInjectedOMPUserBlock(t)) {
				parts = append(parts, t)
			}
		case "image", "input_image":
			if filterUserInjections {
				imageCount++
			}
		case "toolCall", "tool_use":
			hasToolCall = true
		}
	}
	joined := strings.TrimSpace(strings.Join(parts, "\n\n"))
	if filterUserInjections {
		joined = adapters.AppendImageMarker(joined, imageCount)
	}
	return joined, hasToolCall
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

var ompAskCancelPrefixes = []string{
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
	"no answer provided",
}

func extractOMPAskReply(rawContent, rawDetails json.RawMessage) string {
	var detailsObj struct {
		Cancelled       bool            `json:"cancelled"`
		Canceled        bool            `json:"canceled"`
		Aborted         bool            `json:"aborted"`
		IsError         bool            `json:"isError"`
		IsErrorSnake    bool            `json:"is_error"`
		Status          string          `json:"status"`
		Error           json.RawMessage `json:"error"`
		Answer          string          `json:"answer"`
		SelectedOption  string          `json:"selectedOption"`
		SelectedOptions []string        `json:"selectedOptions"`
		CustomInput     string          `json:"customInput"`
		Answers         json.RawMessage `json:"answers"`
		Results         []struct {
			Header          string   `json:"header"`
			Question        string   `json:"question"`
			Answer          string   `json:"answer"`
			SelectedOption  string   `json:"selectedOption"`
			SelectedOptions []string `json:"selectedOptions"`
			CustomInput     string   `json:"customInput"`
			Answers         []string `json:"answers"`
		} `json:"results"`
	}
	hasDetails := len(bytes.TrimSpace(rawDetails)) > 0 && json.Unmarshal(rawDetails, &detailsObj) == nil
	if hasDetails {
		if detailsObj.Cancelled || detailsObj.Canceled || detailsObj.Aborted ||
			detailsObj.IsError || detailsObj.IsErrorSnake || hasNonEmptyJSONError(detailsObj.Error) {
			return ""
		}
		switch strings.ToLower(strings.TrimSpace(detailsObj.Status)) {
		case "cancelled", "canceled", "aborted", "error", "failed", "rejected":
			return ""
		}
	}

	rawText, _ := inspectOMPContent(rawContent, false)
	if cleaned, ok := cleanOMPAskText(rawText); ok {
		return cleaned
	}
	if strings.TrimSpace(rawText) != "" {
		// Content explicitly indicated cancellation/error; do not fall back to details.
		return ""
	}
	if !hasDetails {
		return ""
	}

	if len(detailsObj.Results) > 0 {
		var lines []string
		for _, r := range detailsObj.Results {
			val := formatOMPAskValues(r.SelectedOptions, r.SelectedOption, r.Answers, r.Answer, r.CustomInput)
			if val == "" {
				continue
			}
			if len(detailsObj.Results) == 1 {
				return val
			}
			label := strings.TrimSpace(r.Header)
			if label == "" {
				label = strings.TrimSpace(r.Question)
			}
			if label != "" {
				lines = append(lines, label+": "+val)
			} else {
				lines = append(lines, val)
			}
		}
		return strings.TrimSpace(strings.Join(lines, "\n"))
	}

	if val := formatOMPAskValues(detailsObj.SelectedOptions, detailsObj.SelectedOption, nil, detailsObj.Answer, detailsObj.CustomInput); val != "" {
		return val
	}
	return formatOMPAskAnswersRaw(detailsObj.Answers)
}

func cleanOMPAskText(raw string) (string, bool) {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	trimmed := strings.TrimSpace(normalized)
	if trimmed == "" {
		return "", false
	}
	lower := strings.ToLower(trimmed)
	for _, prefix := range []string{
		"user selected:",
		"user provided custom input:",
		"user answered:",
		"user answers:",
	} {
		if strings.HasPrefix(lower, prefix) {
			rest := strings.TrimSpace(trimmed[len(prefix):])
			if rest == "" {
				return "", false
			}
			return rest, true
		}
	}
	if lower == "cancelled" || lower == "canceled" || lower == "aborted" {
		return "", false
	}
	for _, prefix := range ompAskCancelPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return "", false
		}
	}
	return trimmed, true
}

func formatOMPAskValues(selectedOpts []string, selectedOpt string, answers []string, answer, customInput string) string {
	var parts []string
	seen := make(map[string]struct{})
	add := func(s string) {
		t := strings.TrimSpace(s)
		if t == "" {
			return
		}
		if _, dup := seen[t]; dup {
			return
		}
		seen[t] = struct{}{}
		parts = append(parts, t)
	}
	for _, s := range selectedOpts {
		add(s)
	}
	add(selectedOpt)
	for _, s := range answers {
		add(s)
	}
	add(answer)
	add(customInput)
	return strings.Join(parts, ", ")
}

func formatOMPAskAnswersRaw(raw json.RawMessage) string {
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
		return formatOMPAskValues(nil, "", list, "", "")
	}
	var strMap map[string]string
	if json.Unmarshal(trimmed, &strMap) == nil && len(strMap) > 0 {
		keys := make([]string, 0, len(strMap))
		for k := range strMap {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		var lines []string
		for _, k := range keys {
			v := strings.TrimSpace(strMap[k])
			if v == "" {
				continue
			}
			if len(keys) == 1 {
				return v
			}
			lines = append(lines, strings.TrimSpace(k)+": "+v)
		}
		return strings.Join(lines, "\n")
	}
	return ""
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
