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
	"slices"
	"strings"
	"syscall"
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
		logsDir := filepath.Join(a.brainRoot, e.Name(), ".system_generated", "logs")
		tp := filepath.Join(logsDir, "transcript.jsonl")
		if !adapters.IsUnderAnyRoot(tp, []string{a.brainRoot}) {
			continue
		}
		info, err := os.Stat(tp)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				fullTP := filepath.Join(logsDir, "transcript_full.jsonl")
				if !adapters.IsUnderAnyRoot(fullTP, []string{a.brainRoot}) {
					continue
				}
				info, err = os.Stat(fullTP)
				if err != nil {
					continue
				}
				tp = fullTP
			} else {
				continue
			}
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
				rec.LastError = ""
				rec.LastErrorAt = 0
			} else if !rec.IsAutomated &&
				(strings.Contains(strings.ToUpper(meta.Status), "ERROR") ||
					strings.Contains(strings.ToUpper(meta.Status), "FAILED")) {
				rec.Status = "error"
				if rec.LastError == "" {
					rec.LastError = "Agent interrupted"
				}
				if rec.LastErrorAt == 0 {
					rec.LastErrorAt = rec.UpdatedAt
				}
			}
		}
		if strings.TrimSpace(rec.ProjectPath) == "" || !adapters.IsProjectPathAllowedInContext(ctx, rec.ProjectPath, allowedRoots) {
			continue
		}
		out = append(out, *rec)
	}
	return out, nil
}

func (a *Adapter) openRegularUnderBrain(filePath string) (*os.File, os.FileInfo, error) {
	brainClean := filepath.Clean(a.brainRoot)
	brainReal, err := filepath.EvalSymlinks(brainClean)
	if err != nil {
		return nil, nil, err
	}
	cleanTarget := filepath.Clean(filePath)
	rel, err := filepath.Rel(brainClean, cleanTarget)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		rel, err = filepath.Rel(brainReal, cleanTarget)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, nil, os.ErrPermission
		}
	}
	root, err := os.OpenRoot(brainReal)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()

	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, fmt.Errorf("transcript path is not a regular file")
	}
	return f, fi, nil
}

func (a *Adapter) ParseSessionFile(filePath string) (*adapters.SessionRecord, error) {
	f, info, err := a.openRegularUnderBrain(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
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

	type parsedEntry struct {
		lineNum       int
		hasStepIndex  bool
		stepIndex     int
		rowType       string
		content       string
		ts            int64
		imgCount      int
		needsFullText bool
	}

	reader := bufio.NewReaderSize(f, readBufSize)
	var entries []parsedEntry
	needHydration := false
	lineNum := 0
	for {
		rawLine, oversized, readErr := adapters.ReadLineCapped(reader, adapters.MaxJSONLLineBytes)
		if len(rawLine) > 0 || oversized || readErr == nil {
			lineNum++
		}
		if !oversized && len(rawLine) > 0 {
			line := bytes.TrimSpace(rawLine)
			if len(line) > 0 {
				var row struct {
					StepIndex       *int              `json:"step_index"`
					Type            string            `json:"type"`
					Content         string            `json:"content"`
					Message         string            `json:"message"`
					Error           json.RawMessage   `json:"error"`
					TruncatedFields []string          `json:"truncated_fields"`
					CreatedAt       string            `json:"created_at"`
					Status          string            `json:"status"`
					ProjectPath     string            `json:"project_path"`
					CWD             string            `json:"cwd"`
					Workspace       string            `json:"workspace"`
					Images          []json.RawMessage `json:"images"`
					Attachments     []struct {
						Type     string `json:"type"`
						MIMEType string `json:"mime_type"`
						MimeType string `json:"mimeType"`
					} `json:"attachments"`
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
						imgCount := len(row.Images)
						for _, att := range row.Attachments {
							if strings.EqualFold(att.Type, "image") ||
								strings.HasPrefix(strings.ToLower(att.MIMEType), "image/") ||
								strings.HasPrefix(strings.ToLower(att.MimeType), "image/") {
								imgCount++
							}
						}
						needsFull := needsContentHydration(row.TruncatedFields, row.Content)
						if needsFull {
							needHydration = true
						}
						entry := parsedEntry{
							lineNum:       lineNum,
							rowType:       row.Type,
							content:       row.Content,
							ts:            ts,
							imgCount:      imgCount,
							needsFullText: needsFull,
						}
						if row.StepIndex != nil {
							entry.hasStepIndex = true
							entry.stepIndex = *row.StepIndex
						}
						entries = append(entries, entry)
					case "ERROR_MESSAGE":
						errText := protocol.ExtractSanitizedError(row.Error, row.Content, row.Message)
						if errText == "" {
							errText = "Agent encountered an error"
						}
						entries = append(entries, parsedEntry{
							lineNum: lineNum,
							rowType: row.Type,
							content: errText,
							ts:      ts,
						})
					case "PLANNER_RESPONSE":
						// Strictly read Content only; thinking and tool_calls are intentionally excluded.
						needsFull := needsContentHydration(row.TruncatedFields, row.Content)
						if needsFull {
							needHydration = true
						}
						if strings.TrimSpace(row.Content) != "" || needsFull {
							entry := parsedEntry{
								lineNum:       lineNum,
								rowType:       row.Type,
								content:       row.Content,
								ts:            ts,
								needsFullText: needsFull,
							}
							if row.StepIndex != nil {
								entry.hasStepIndex = true
								entry.stepIndex = *row.StepIndex
							}
							entries = append(entries, entry)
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

	if needHydration && filepath.Base(filePath) != "transcript_full.jsonl" {
		fullTargets := make([]fullHydrationTarget, 0, len(entries))
		for i := range entries {
			if entries[i].needsFullText {
				fullTargets = append(fullTargets, fullHydrationTarget{
					entryIdx:       i,
					lineNum:        entries[i].lineNum,
					hasStepIndex:   entries[i].hasStepIndex,
					stepIndex:      entries[i].stepIndex,
					rowType:        entries[i].rowType,
					compactContent: entries[i].content,
				})
			}
		}
		if hydrated := a.hydrateFullContents(filePath, fullTargets); len(hydrated) > 0 {
			for idx, fullContent := range hydrated {
				if strings.TrimSpace(fullContent) != "" {
					entries[idx].content = fullContent
				}
			}
		}
	}

	var seq int64
	hasUnrecoveredErr := false
	var lastErr string
	var lastErrAt int64
	for _, entry := range entries {
		switch entry.rowType {
		case "USER_INPUT":
			c := adapters.AppendImageMarker(cleanAgyUserInput(entry.content), entry.imgCount)
			if c != "" {
				hasUnrecoveredErr = false
				lastErr = ""
				lastErrAt = 0
				seq++
				rec.Messages = append(rec.Messages, protocol.ContentMessage{
					Seq:       seq,
					Role:      "user",
					Markdown:  c,
					Timestamp: entry.ts,
					Origin:    "local",
				})
				rec.LatestUserSeq = seq
				if rec.Title == "" {
					rec.Title = adapters.TruncatePreview(c, 60)
				}
			}
		case "PLANNER_RESPONSE":
			c := strings.TrimSpace(entry.content)
			if c != "" {
				hasUnrecoveredErr = false
				lastErr = ""
				lastErrAt = 0
				seq++
				rec.Messages = append(rec.Messages, protocol.ContentMessage{
					Seq:       seq,
					Role:      "assistant",
					Markdown:  c,
					Timestamp: entry.ts,
					Origin:    "local",
				})
				rec.LatestAssistantSeq = seq
				rec.LatestAssistantMarkdown = c
			}
		case "ERROR_MESSAGE":
			// Content-Only Sync: never emit ERROR_MESSAGE into rec.Messages or advance seq.
			hasUnrecoveredErr = true
			lastErr = entry.content
			lastErrAt = entry.ts
		}
	}
	if hasUnrecoveredErr {
		rec.Status = "error"
		rec.LastError = lastErr
		rec.LastErrorAt = lastErrAt
	}
	return rec, nil
}

type fullHydrationTarget struct {
	entryIdx       int
	lineNum        int
	hasStepIndex   bool
	stepIndex      int
	rowType        string
	compactContent string
}

func needsContentHydration(truncatedFields []string, content string) bool {
	if slices.Contains(truncatedFields, "content") {
		return true
	}
	return hasAgyTruncationMarker(content)
}

func findAgyTruncationMarker(s string) (start, end int, ok bool) {
	const prefix = "<truncated "
	const suffix = " bytes>"
	offset := 0
	for {
		idx := strings.Index(s[offset:], prefix)
		if idx < 0 {
			return 0, 0, false
		}
		mStart := offset + idx
		afterIdx := mStart + len(prefix)
		digits := 0
		for afterIdx+digits < len(s) && s[afterIdx+digits] >= '0' && s[afterIdx+digits] <= '9' {
			digits++
		}
		if digits > 0 && strings.HasPrefix(s[afterIdx+digits:], suffix) {
			return mStart, afterIdx + digits + len(suffix), true
		}
		offset = afterIdx
	}
}

func hasAgyTruncationMarker(s string) bool {
	_, _, ok := findAgyTruncationMarker(s)
	return ok
}

// fullContentMatchesCompact verifies that a candidate full transcript content
// aligns with the compact truncated preview, preventing cross-wiring unrelated
// turns if step indices were reset or lines drifted.
func fullContentMatchesCompact(compact, full string) bool {
	if strings.TrimSpace(full) == "" {
		return false
	}
	foundMarker := false
	offset := 0
	for offset < len(compact) {
		relStart, relEnd, ok := findAgyTruncationMarker(compact[offset:])
		if !ok {
			break
		}
		foundMarker = true
		mStart := offset + relStart
		mEnd := offset + relEnd
		prefix := strings.TrimSuffix(compact[:mStart], "\n")
		suffix := strings.TrimPrefix(compact[mEnd:], "\n")
		prefixOK := prefix == "" || strings.HasPrefix(full, prefix)
		suffixOK := prefix != "" || suffix == "" || strings.HasSuffix(full, suffix)
		if prefixOK && suffixOK {
			return true
		}
		offset = mEnd
	}
	// If compact had truncated_fields=["content"] without the literal marker,
	// accept non-empty full content matched by line/step_index + type.
	return !foundMarker
}

func (a *Adapter) hydrateFullContents(compactPath string, targets []fullHydrationTarget) map[int]string {
	if len(targets) == 0 {
		return nil
	}
	fullPath := filepath.Join(filepath.Dir(compactPath), "transcript_full.jsonl")
	f, _, err := a.openRegularUnderBrain(fullPath)
	if err != nil {
		return nil
	}
	defer f.Close()

	byLine := make(map[int]fullHydrationTarget, len(targets))
	byStep := make(map[int][]fullHydrationTarget, len(targets))
	maxNeededLine := 0
	for _, tgt := range targets {
		byLine[tgt.lineNum] = tgt
		if tgt.lineNum > maxNeededLine {
			maxNeededLine = tgt.lineNum
		}
		if tgt.hasStepIndex {
			byStep[tgt.stepIndex] = append(byStep[tgt.stepIndex], tgt)
		}
	}

	hydrated := make(map[int]string, len(targets))
	reader := bufio.NewReaderSize(f, readBufSize)
	lineAligned := true
	rewound := false
	lineNum := 0

	removeStepTarget := func(stepIdx, entryIdx int) {
		cands := byStep[stepIdx]
		if len(cands) == 0 {
			return
		}
		var rest []fullHydrationTarget
		for _, tgt := range cands {
			if tgt.entryIdx != entryIdx {
				rest = append(rest, tgt)
			}
		}
		if len(rest) == 0 {
			delete(byStep, stepIdx)
		} else {
			byStep[stepIdx] = rest
		}
	}

	resolveOneByStep := func(stepIdx int, rowType, content string) {
		cands := byStep[stepIdx]
		if len(cands) == 0 {
			return
		}
		matched := false
		var rest []fullHydrationTarget
		for _, tgt := range cands {
			if _, already := hydrated[tgt.entryIdx]; already {
				continue
			}
			if !matched && tgt.rowType == rowType && fullContentMatchesCompact(tgt.compactContent, content) {
				hydrated[tgt.entryIdx] = content
				delete(byLine, tgt.lineNum)
				matched = true
				continue
			}
			rest = append(rest, tgt)
		}
		if len(rest) == 0 {
			delete(byStep, stepIdx)
		} else {
			byStep[stepIdx] = rest
		}
	}

	for len(hydrated) < len(targets) {
		if lineAligned {
			lineNum++
			if lineNum > maxNeededLine {
				break
			}
			tgt, wanted := byLine[lineNum]
			if !wanted {
				if derr := discardLine(reader); derr != nil {
					break
				}
				continue
			}
			rawLine, oversized, readErr := adapters.ReadLineCapped(reader, adapters.MaxJSONLLineBytes)
			if !oversized && len(rawLine) > 0 {
				line := bytes.TrimSpace(rawLine)
				if len(line) > 0 {
					var row struct {
						StepIndex *int   `json:"step_index"`
						Type      string `json:"type"`
						Content   string `json:"content"`
					}
					if json.Unmarshal(line, &row) == nil {
						stepMatches := (!tgt.hasStepIndex && row.StepIndex == nil) ||
							(tgt.hasStepIndex && row.StepIndex != nil && *row.StepIndex == tgt.stepIndex)
						if row.Type == tgt.rowType && stepMatches && fullContentMatchesCompact(tgt.compactContent, row.Content) {
							hydrated[tgt.entryIdx] = row.Content
							delete(byLine, lineNum)
							if tgt.hasStepIndex {
								removeStepTarget(tgt.stepIndex, tgt.entryIdx)
							}
						} else {
							lineAligned = false
						}
					} else {
						lineAligned = false
					}
				} else {
					lineAligned = false
				}
			}
			if !lineAligned {
				if len(byStep) == 0 {
					break
				}
				if !rewound {
					rewound = true
					if _, serr := f.Seek(0, io.SeekStart); serr != nil {
						break
					}
					reader.Reset(f)
					continue
				}
			}
			if readErr != nil {
				break
			}
			continue
		}

		// Fallback when compact and full line numbers drifted: match remaining targets by step_index + type.
		if len(byStep) == 0 {
			break
		}
		rawLine, oversized, readErr := adapters.ReadLineCapped(reader, adapters.MaxJSONLLineBytes)
		if !oversized && len(rawLine) > 0 {
			if bytes.Contains(rawLine, []byte(`"USER_INPUT"`)) || bytes.Contains(rawLine, []byte(`"PLANNER_RESPONSE"`)) {
				line := bytes.TrimSpace(rawLine)
				if len(line) > 0 {
					var row struct {
						StepIndex *int   `json:"step_index"`
						Type      string `json:"type"`
						Content   string `json:"content"`
					}
					if json.Unmarshal(line, &row) == nil && row.StepIndex != nil {
						resolveOneByStep(*row.StepIndex, row.Type, row.Content)
					}
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	return hydrated
}

func discardLine(r *bufio.Reader) error {
	for {
		_, err := r.ReadSlice('\n')
		if err == nil {
			return nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return err
	}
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
