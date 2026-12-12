package agy

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/cory/actrls/internal/agent/adapters"
	"github.com/cory/actrls/internal/protocol"
	_ "modernc.org/sqlite"
)

const (
	readBufSize        = 64 * 1024
	runningStaleWindow = 5 * time.Minute
)

var (
	_ adapters.AgentAdapter            = (*Adapter)(nil)
	_ adapters.InteractiveAdapter      = (*Adapter)(nil)
	_ adapters.WatchDirFilter          = (*Adapter)(nil)
	_ adapters.ExtraWatchFilesProvider = (*Adapter)(nil)
)

type Adapter struct {
	brainRoot string
	binary    string
	nowFunc   func() time.Time
}

func New(brainRoot, binary string) *Adapter {
	if brainRoot == "" {
		home, _ := os.UserHomeDir()
		brainRoot = filepath.Join(home, ".gemini", "antigravity-cli", "brain")
	}
	brainRoot = filepath.Clean(brainRoot)
	if binary == "" {
		binary = "agy"
	}
	return &Adapter{brainRoot: brainRoot, binary: binary}
}

func (a *Adapter) Name() string         { return "agy" }
func (a *Adapter) BinaryName() string   { return filepath.Base(a.binary) }
func (a *Adapter) WatchRoots() []string { return []string{a.brainRoot} }

// ShouldWatchDir prunes agy's high-churn steps/, scratch/, and artifact subdirectories
// so fsnotify only watches paths that can contain <conv-id>/.system_generated/logs/transcript.jsonl.
func (a *Adapter) ShouldWatchDir(root, dir string) bool {
	if filepath.Clean(root) != a.brainRoot {
		return true
	}
	rel, err := filepath.Rel(a.brainRoot, filepath.Clean(dir))
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	parts := strings.Split(rel, string(filepath.Separator))
	switch len(parts) {
	case 1:
		return parts[0] != "" && !strings.HasPrefix(parts[0], ".")
	case 2:
		return parts[1] == ".system_generated"
	case 3:
		return parts[1] == ".system_generated" && parts[2] == "logs"
	default:
		return false
	}
}

// ExtraWatchFiles returns conversation_summaries.db and its WAL file so status
// transitions (RUNNING <-> IDLE) trigger immediate fsnotify scans without expanding WatchRoots.
func (a *Adapter) ExtraWatchFiles() []string {
	dbPath := filepath.Join(filepath.Dir(a.brainRoot), "conversation_summaries.db")
	return []string{dbPath, dbPath + "-wal"}
}

type summaryMeta struct {
	Title        string
	ProjectPath  string
	Status       string
	ParentID     string
	NestingDepth int
	UpdatedAt    int64
}

func (a *Adapter) loadSummaryMetadata(ctx context.Context) map[string]summaryMeta {
	dbPath := filepath.Join(filepath.Dir(a.brainRoot), "conversation_summaries.db")
	if _, err := os.Stat(dbPath); err != nil {
		return nil
	}
	// Try standard read-only mode first; fall back to immutable read-only when WAL exists without -shm.
	queries := []string{
		"mode=ro&_busy_timeout=2000",
		"mode=ro&immutable=1&_busy_timeout=2000",
	}
	var lastErr error
	for _, rawQuery := range queries {
		uri := (&url.URL{
			Scheme:   "file",
			Path:     filepath.ToSlash(dbPath),
			RawQuery: rawQuery,
		}).String()
		metas, err := querySummaryMetadata(ctx, uri)
		if err == nil {
			return metas
		}
		lastErr = err
	}
	if lastErr != nil {
		log.Printf("agy: failed reading conversation_summaries.db (%s): %v", dbPath, lastErr)
	}
	return nil
}

func querySummaryMetadata(ctx context.Context, uri string) (map[string]summaryMeta, error) {
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	rows, err := db.QueryContext(ctx, `
		SELECT conversation_id, title, workspace_uris, status, parent_conversation_id, nesting_depth, last_modified_time
		FROM conversation_summaries`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]summaryMeta)
	for rows.Next() {
		var convID, title, urisRaw, status, parentID, modRaw string
		var depth int
		if err := rows.Scan(&convID, &title, &urisRaw, &status, &parentID, &depth, &modRaw); err != nil {
			continue
		}
		convID = strings.TrimSpace(convID)
		if convID == "" {
			continue
		}
		out[convID] = summaryMeta{
			Title:        strings.TrimSpace(title),
			ProjectPath:  firstWorkspacePath(urisRaw),
			Status:       strings.TrimSpace(status),
			ParentID:     strings.TrimSpace(parentID),
			NestingDepth: depth,
			UpdatedAt:    parseSQLiteTimestamp(modRaw),
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func firstWorkspacePath(urisRaw string) string {
	var uris []string
	if json.Unmarshal([]byte(urisRaw), &uris) != nil {
		return ""
	}
	for _, raw := range uris {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if strings.HasPrefix(raw, "file://") {
			if u, err := url.Parse(raw); err == nil && u.Path != "" {
				return filepath.Clean(u.Path)
			}
		}
		if filepath.IsAbs(raw) {
			return filepath.Clean(raw)
		}
	}
	return ""
}

func parseSQLiteTimestamp(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	layouts := []string{
		time.RFC3339Nano,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.Unix()
		}
	}
	return 0
}

func (a *Adapter) Discover(ctx context.Context, allowedRoots []string) ([]adapters.SessionRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(a.brainRoot)
	if err != nil {
		return nil, nil
	}
	metas := a.loadSummaryMetadata(ctx)
	now := time.Now()
	if a.nowFunc != nil {
		now = a.nowFunc()
	}

	var out []adapters.SessionRecord
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !e.IsDir() {
			continue
		}
		tp := filepath.Join(a.brainRoot, e.Name(), ".system_generated", "logs", "transcript.jsonl")
		if !adapters.IsUnderAnyRoot(tp, []string{a.brainRoot}) {
			continue
		}
		info, err := os.Stat(tp)
		if err != nil {
			continue
		}
		rec, err := a.ParseSessionFile(tp)
		if err != nil || rec == nil {
			continue
		}
		rec.SessionID = e.Name()
		if meta, ok := metas[e.Name()]; ok {
			if strings.TrimSpace(rec.ProjectPath) == "" && meta.ProjectPath != "" {
				rec.ProjectPath = meta.ProjectPath
			}
			if meta.Title != "" {
				rec.Title = meta.Title
			}
			if meta.ParentID != "" || meta.NestingDepth > 0 {
				rec.IsAutomated = true
			}
			if meta.UpdatedAt > rec.UpdatedAt {
				rec.UpdatedAt = meta.UpdatedAt
			}
			latestMod := info.ModTime()
			if meta.UpdatedAt > latestMod.Unix() {
				latestMod = time.Unix(meta.UpdatedAt, 0)
			}
			if !rec.IsAutomated &&
				strings.Contains(strings.ToUpper(meta.Status), "RUNNING") &&
				now.Sub(latestMod) <= runningStaleWindow {
				rec.Status = "running"
			}
		}
		if strings.TrimSpace(rec.ProjectPath) == "" || !adapters.IsProjectPathAllowed(rec.ProjectPath, allowedRoots) {
			continue
		}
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
	// Derive conversation ID from .../<conv-id>/.system_generated/logs/transcript.jsonl
	convID := filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Clean(filePath)))))
	if convID == "." || convID == "/" || convID == string(filepath.Separator) {
		convID = ""
	}
	rec := &adapters.SessionRecord{
		AgentType: "agy",
		SessionID: convID,
		FilePath:  filePath,
		Status:    "idle",
	}
	if info != nil {
		rec.UpdatedAt = info.ModTime().Unix()
	}

	reader := bufio.NewReaderSize(f, readBufSize)
	var seq int64
	for {
		rawLine, oversized, readErr := adapters.ReadLineCapped(reader, adapters.MaxJSONLLineBytes)
		if !oversized && len(rawLine) > 0 {
			line := bytes.TrimSpace(rawLine)
			if len(line) > 0 {
				var row struct {
					Type        string `json:"type"`
					Content     string `json:"content"`
					CreatedAt   string `json:"created_at"`
					Status      string `json:"status"`
					ProjectPath string `json:"project_path"`
					CWD         string `json:"cwd"`
					Workspace   string `json:"workspace"`
				}
				if json.Unmarshal(line, &row) == nil {
					if rec.ProjectPath == "" {
						switch {
						case strings.TrimSpace(row.ProjectPath) != "":
							rec.ProjectPath = strings.TrimSpace(row.ProjectPath)
						case strings.TrimSpace(row.CWD) != "":
							rec.ProjectPath = strings.TrimSpace(row.CWD)
						case strings.TrimSpace(row.Workspace) != "":
							rec.ProjectPath = strings.TrimSpace(row.Workspace)
						}
					}

					ts := rec.UpdatedAt
					if t, parseErr := time.Parse(time.RFC3339Nano, row.CreatedAt); parseErr == nil {
						ts = t.Unix()
					}
					switch row.Type {
					case "USER_INPUT":
						c := cleanAgyUserInput(row.Content)
						if c != "" {
							seq++
							rec.Messages = append(rec.Messages, protocol.ContentMessage{
								Seq:       seq,
								Role:      "user",
								Markdown:  c,
								Timestamp: ts,
								Origin:    "local",
							})
							rec.LatestUserSeq = seq
							if rec.Title == "" {
								rec.Title = adapters.TruncatePreview(c, 60)
							}
						}
					case "PLANNER_RESPONSE":
						// Strictly read Content only; thinking and tool_calls are intentionally excluded.
						c := strings.TrimSpace(row.Content)
						if c != "" {
							seq++
							rec.Messages = append(rec.Messages, protocol.ContentMessage{
								Seq:       seq,
								Role:      "assistant",
								Markdown:  c,
								Timestamp: ts,
								Origin:    "local",
							})
							rec.LatestAssistantSeq = seq
							rec.LatestAssistantMarkdown = c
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
	return rec, nil
}

func cleanAgyUserInput(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	const openTag = "<USER_REQUEST>"
	const closeTag = "</USER_REQUEST>"
	if start := strings.Index(trimmed, openTag); start >= 0 {
		rest := trimmed[start+len(openTag):]
		if end := strings.Index(rest, closeTag); end >= 0 {
			return strings.TrimSpace(rest[:end])
		}
		trimmed = strings.TrimSpace(rest)
	}
	for _, tag := range []string{"ADDITIONAL_METADATA", "USER_SETTINGS_CHANGE"} {
		open := "<" + tag + ">"
		close := "</" + tag + ">"
		for {
			s := strings.Index(trimmed, open)
			if s < 0 {
				break
			}
			e := strings.Index(trimmed[s:], close)
			if e < 0 {
				trimmed = strings.TrimSpace(trimmed[:s])
				break
			}
			trimmed = strings.TrimSpace(trimmed[:s] + "\n" + trimmed[s+e+len(close):])
		}
	}
	return strings.TrimSpace(trimmed)
}

func (a *Adapter) buildPermissionArgs(opts adapters.PromptOptions) []string {
	perm := opts.PermissionMode
	if perm == "" {
		perm = opts.Policy.DefaultPermission
	}
	if perm == "full-access" && opts.Policy.AllowFullAccess {
		return []string{"--dangerously-skip-permissions"}
	}
	return nil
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
	args := append(a.buildPermissionArgs(opts), "--resume", rec.SessionID, "-p="+prompt)
	cmd := exec.CommandContext(ctx, bin, args...)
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
	args := append(a.buildPermissionArgs(opts), "-p="+prompt)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = projectPath
	return cmd, nil
}

func (a *Adapter) InteractiveNewSessionSpec(projectPath, prompt string, opts adapters.PromptOptions) (adapters.InteractiveLaunchSpec, error) {
	if strings.TrimSpace(projectPath) == "" {
		return adapters.InteractiveLaunchSpec{}, fmt.Errorf("project path is required")
	}
	if strings.ContainsRune(prompt, 0) {
		return adapters.InteractiveLaunchSpec{}, fmt.Errorf("prompt must not contain NUL byte")
	}
	bin := a.binary
	if p := strings.TrimSpace(opts.Policy.BinaryPath); p != "" {
		bin = p
	}
	args := append(a.buildPermissionArgs(opts), "-i="+prompt)
	return adapters.InteractiveLaunchSpec{
		Binary:               bin,
		Args:                 args,
		NeedsPromptInjection: false,
	}, nil
}

func (a *Adapter) InteractiveResumeSpec(rec adapters.SessionRecord, prompt string, opts adapters.PromptOptions) (adapters.InteractiveLaunchSpec, error) {
	if err := validateSessionID(rec.SessionID); err != nil {
		return adapters.InteractiveLaunchSpec{}, err
	}
	if strings.TrimSpace(rec.ProjectPath) == "" {
		return adapters.InteractiveLaunchSpec{}, fmt.Errorf("project path is required")
	}
	if strings.ContainsRune(prompt, 0) {
		return adapters.InteractiveLaunchSpec{}, fmt.Errorf("prompt must not contain NUL byte")
	}
	bin := a.binary
	if p := strings.TrimSpace(opts.Policy.BinaryPath); p != "" {
		bin = p
	}
	args := append(a.buildPermissionArgs(opts), "--conversation="+rec.SessionID, "-i="+prompt)
	return adapters.InteractiveLaunchSpec{
		Binary:               bin,
		Args:                 args,
		NeedsPromptInjection: false,
	}, nil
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
