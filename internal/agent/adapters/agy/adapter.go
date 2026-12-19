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
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/adapters"
	"github.com/66Ronghua99/Hydra/internal/protocol"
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

type cachedSession struct {
	key      adapters.FileStatKey
	fullStat adapters.FileStatSnapshot
	fromOrca bool
	rec      *adapters.SessionRecord
}

type cachedSummaryDB struct {
	dbStat      adapters.FileStatSnapshot
	walStat     adapters.FileStatSnapshot
	journalStat adapters.FileStatSnapshot
	metas       map[string]summaryMeta
}

type Adapter struct {
	brainRoot         string
	orcaSessionsRoot  string
	binary            string
	nowFunc           func() time.Time
	cache             adapters.FileParseCache[*cachedSession]
	parseCount        atomic.Int64
	summaryMu         sync.Mutex
	summaryCache      map[string]cachedSummaryDB
	summaryQueryCount atomic.Int64
}

func defaultOrcaSessionsRoot() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "orca", "agy-sessions")
	case "linux":
		if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
			return filepath.Join(xdg, "orca", "agy-sessions")
		}
		return filepath.Join(home, ".config", "orca", "agy-sessions")
	default:
		return ""
	}
}

func New(brainRoot, binary string) *Adapter {
	orcaRoot := ""
	if brainRoot == "" {
		home, _ := os.UserHomeDir()
		brainRoot = filepath.Join(home, ".gemini", "antigravity-cli", "brain")
		orcaRoot = defaultOrcaSessionsRoot()
	}
	brainRoot = filepath.Clean(brainRoot)
	if binary == "" {
		binary = "agy"
	}
	return &Adapter{
		brainRoot:        brainRoot,
		orcaSessionsRoot: orcaRoot,
		binary:           binary,
	}
}

// WithOrcaSessionsRoot overrides (or disables via "none"/"0"/"false"/"off") read-only discovery
// of Orca-isolated agy session directories (e.g. ~/Library/Application Support/orca/agy-sessions).
// An empty string preserves the existing default.
func (a *Adapter) WithOrcaSessionsRoot(dir string) *Adapter {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return a
	}
	if strings.EqualFold(trimmed, "none") || trimmed == "0" || strings.EqualFold(trimmed, "false") || strings.EqualFold(trimmed, "off") {
		a.orcaSessionsRoot = ""
		a.cache.Clear()
		return a
	}
	if abs, err := filepath.Abs(trimmed); err == nil {
		trimmed = abs
	}
	a.orcaSessionsRoot = filepath.Clean(trimmed)
	a.cache.Clear()
	return a
}

func (a *Adapter) Name() string       { return "agy" }
func (a *Adapter) BinaryName() string { return filepath.Base(a.binary) }
func (a *Adapter) WatchRoots() []string {
	if a.orcaSessionsRoot != "" {
		return []string{a.brainRoot, a.orcaSessionsRoot}
	}
	return []string{a.brainRoot}
}

// ShouldWatchDir prunes agy's high-churn steps/, scratch/, and artifact subdirectories
// so fsnotify only watches paths that can contain <conv-id>/.system_generated/logs/transcript.jsonl
// (and, under Orca's isolated agy-sessions root, <hash>/brain/<conv-id>/.system_generated/logs).
func (a *Adapter) ShouldWatchDir(root, dir string) bool {
	cleanRoot := filepath.Clean(root)
	cleanDir := filepath.Clean(dir)
	if cleanRoot == a.brainRoot {
		rel, err := filepath.Rel(a.brainRoot, cleanDir)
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
	if a.orcaSessionsRoot != "" && cleanRoot == a.orcaSessionsRoot {
		rel, err := filepath.Rel(a.orcaSessionsRoot, cleanDir)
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
			// <hash> (also watches <hash>/conversation_summaries.db and -wal)
			return parts[0] != "" && !strings.HasPrefix(parts[0], ".")
		case 2:
			return parts[0] != "" && !strings.HasPrefix(parts[0], ".") && parts[1] == "brain"
		case 3:
			return parts[0] != "" && !strings.HasPrefix(parts[0], ".") && parts[1] == "brain" && parts[2] != "" && !strings.HasPrefix(parts[2], ".")
		case 4:
			return parts[0] != "" && !strings.HasPrefix(parts[0], ".") && parts[1] == "brain" && parts[2] != "" && !strings.HasPrefix(parts[2], ".") && parts[3] == ".system_generated"
		case 5:
			return parts[0] != "" && !strings.HasPrefix(parts[0], ".") && parts[1] == "brain" && parts[2] != "" && !strings.HasPrefix(parts[2], ".") && parts[3] == ".system_generated" && parts[4] == "logs"
		default:
			return false
		}
	}
	return true
}

// ExtraWatchFiles returns conversation_summaries.db and its WAL file so status
// transitions (RUNNING <-> IDLE) trigger immediate fsnotify scans without expanding WatchRoots.
func (a *Adapter) ExtraWatchFiles() []string {
	dbPath := filepath.Join(filepath.Dir(a.brainRoot), "conversation_summaries.db")
	return []string{dbPath, dbPath + "-wal"}
}

type summaryMeta struct {
	Title          string
	ProjectPath    string
	WorkspacePaths []string
	Status         string
	ParentID       string
	NestingDepth   int
	UpdatedAt      int64
}

func (a *Adapter) loadSummaryMetadata(ctx context.Context, rootDir, dbPath string) map[string]summaryMeta {
	if strings.TrimSpace(rootDir) == "" || strings.TrimSpace(dbPath) == "" {
		return nil
	}
	cleanDBPath := filepath.Clean(dbPath)
	// Verify dbPath is a non-symlink regular file confined inside rootDir before handing it to SQLite
	// (prevents symlink escapes outside rootDir and blocks on FIFOs/special files).
	f, dbInfo, err := openRegularUnderRoot(rootDir, dbPath)
	if err != nil {
		return nil
	}
	_ = f.Close()
	dbStat := adapters.SnapshotFileStat(dbInfo)
	var walStat, journalStat adapters.FileStatSnapshot

	// Also verify sibling SQLite WAL/SHM files (if present) are non-symlink regular files inside rootDir.
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		sib := dbPath + suffix
		if info, lerr := os.Lstat(sib); lerr == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				return nil
			}
			sf, sInfo, serr := openRegularUnderRoot(rootDir, sib)
			if serr != nil {
				return nil
			}
			_ = sf.Close()
			switch suffix {
			case "-wal":
				walStat = adapters.SnapshotFileStat(sInfo)
			case "-journal":
				journalStat = adapters.SnapshotFileStat(sInfo)
			}
		}
	}

	a.summaryMu.Lock()
	if cached, ok := a.summaryCache[cleanDBPath]; ok &&
		cached.dbStat == dbStat &&
		cached.walStat == walStat &&
		cached.journalStat == journalStat {
		a.summaryMu.Unlock()
		return cached.metas
	}
	a.summaryMu.Unlock()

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
			a.summaryQueryCount.Add(1)
			a.summaryMu.Lock()
			if a.summaryCache == nil {
				a.summaryCache = make(map[string]cachedSummaryDB)
			}
			a.summaryCache[cleanDBPath] = cachedSummaryDB{
				dbStat:      dbStat,
				walStat:     walStat,
				journalStat: journalStat,
				metas:       metas,
			}
			a.summaryMu.Unlock()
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
		wsPaths := workspacePaths(urisRaw)
		firstPath := ""
		if len(wsPaths) > 0 {
			firstPath = wsPaths[0]
		}
		out[convID] = summaryMeta{
			Title:          strings.TrimSpace(title),
			ProjectPath:    firstPath,
			WorkspacePaths: wsPaths,
			Status:         strings.TrimSpace(status),
			ParentID:       strings.TrimSpace(parentID),
			NestingDepth:   depth,
			UpdatedAt:      parseSQLiteTimestamp(modRaw),
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func workspacePaths(urisRaw string) []string {
	var uris []string
	if json.Unmarshal([]byte(urisRaw), &uris) != nil {
		return nil
	}
	var out []string
	for _, raw := range uris {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if strings.HasPrefix(raw, "file://") {
			if u, err := url.Parse(raw); err == nil && u.Path != "" {
				out = append(out, filepath.Clean(u.Path))
			}
			continue
		}
		if filepath.IsAbs(raw) {
			out = append(out, filepath.Clean(raw))
		}
	}
	return out
}

func selectWorkspacePath(ctx context.Context, paths []string, allowedRoots []string) string {
	// Keep only the most specific (leaf) workspace paths so an ancestor such as $HOME
	// does not shadow a nested project or sensitive/internal directory (e.g. ~/.hydra/...).
	leaves := make([]string, 0, len(paths))
	for i, p := range paths {
		shadowed := false
		for j, other := range paths {
			if i != j && isSubpath(p, other) {
				shadowed = true
				break
			}
		}
		if !shadowed {
			leaves = append(leaves, p)
		}
	}
	for _, p := range leaves {
		if adapters.IsProjectPathAllowedInContext(ctx, p, allowedRoots) {
			return p
		}
	}
	if len(leaves) > 0 {
		return leaves[0]
	}
	return ""
}

func isSubpath(parent, candidate string) bool {
	rel, err := filepath.Rel(filepath.Clean(parent), filepath.Clean(candidate))
	if err != nil || rel == "." || rel == ".." {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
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
	now := time.Now()
	if a.nowFunc != nil {
		now = a.nowFunc()
	}

	seenPaths := make(map[string]struct{})
	scanComplete := true

	primaryRoot := filepath.Dir(a.brainRoot)
	primaryDB := filepath.Join(primaryRoot, "conversation_summaries.db")
	out, primaryComplete, err := a.discoverBrainRoot(ctx, primaryRoot, a.brainRoot, primaryDB, allowedRoots, now, "", "", seenPaths)
	if err != nil {
		return nil, err
	}
	if !primaryComplete {
		scanComplete = false
	}
	if a.orcaSessionsRoot == "" {
		if ctx.Err() == nil && scanComplete {
			a.cache.Prune(seenPaths)
		}
		return out, nil
	}

	seenPrimary := make(map[string]struct{}, len(out))
	for _, rec := range out {
		seenPrimary[rec.SessionID] = struct{}{}
	}

	orcaEntries, err := os.ReadDir(a.orcaSessionsRoot)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			scanComplete = false
		}
		if ctx.Err() == nil && scanComplete {
			a.cache.Prune(seenPaths)
		}
		return out, nil
	}
	orcaBest := make(map[string]adapters.SessionRecord)
	for _, sub := range orcaEntries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !sub.IsDir() || sub.Type()&os.ModeSymlink != 0 || strings.HasPrefix(sub.Name(), ".") {
			continue
		}
		subDir := filepath.Join(a.orcaSessionsRoot, sub.Name())
		brainDir := filepath.Join(subDir, "brain")
		dbPath := filepath.Join(subDir, "conversation_summaries.db")
		recs, subComplete, derr := a.discoverBrainRoot(ctx, subDir, brainDir, dbPath, allowedRoots, now, subDir, "orca", seenPaths)
		if derr != nil {
			return nil, derr
		}
		if !subComplete {
			scanComplete = false
		}
		for _, rec := range recs {
			if _, dup := seenPrimary[rec.SessionID]; dup {
				continue
			}
			if prev, exists := orcaBest[rec.SessionID]; !exists ||
				rec.UpdatedAt > prev.UpdatedAt ||
				(rec.UpdatedAt == prev.UpdatedAt && rec.FilePath < prev.FilePath) {
				orcaBest[rec.SessionID] = rec
			}
		}
	}
	if len(orcaBest) > 0 {
		orcaIDs := make([]string, 0, len(orcaBest))
		for id := range orcaBest {
			orcaIDs = append(orcaIDs, id)
		}
		sort.Strings(orcaIDs)
		for _, id := range orcaIDs {
			out = append(out, orcaBest[id])
		}
	}
	if ctx.Err() == nil && scanComplete {
		a.cache.Prune(seenPaths)
	}
	return out, nil
}

func (a *Adapter) discoverBrainRoot(
	ctx context.Context,
	summaryRootDir, brainDir, dbPath string,
	allowedRoots []string,
	now time.Time,
	appDataDir string,
	externalSource string,
	seenPaths map[string]struct{},
) ([]adapters.SessionRecord, bool, error) {
	brainInfo, lerr := os.Lstat(brainDir)
	if lerr != nil {
		if errors.Is(lerr, os.ErrNotExist) {
			return nil, true, nil
		}
		return nil, false, nil
	}
	if !brainInfo.IsDir() || brainInfo.Mode()&os.ModeSymlink != 0 {
		return nil, true, nil
	}
	entries, err := os.ReadDir(brainDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, true, nil
		}
		return nil, false, nil
	}
	metas := a.loadSummaryMetadata(ctx, summaryRootDir, dbPath)
	var out []adapters.SessionRecord
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		if !e.IsDir() || e.Type()&os.ModeSymlink != 0 || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		logsDir := filepath.Join(brainDir, e.Name(), ".system_generated", "logs")
		tp := filepath.Join(logsDir, "transcript.jsonl")
		if !adapters.IsUnderAnyRoot(tp, []string{brainDir}) {
			continue
		}
		info, err := os.Stat(tp)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				fullTP := filepath.Join(logsDir, "transcript_full.jsonl")
				if !adapters.IsUnderAnyRoot(fullTP, []string{brainDir}) {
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
		if !errors.Is(err, os.ErrNotExist) {
			seenPaths[filepath.Clean(tp)] = struct{}{}
		}
		if err != nil || rec == nil {
			continue
		}
		rec.SessionID = e.Name()
		if appDataDir != "" {
			rec.AppDataDir = filepath.Clean(appDataDir)
			rec.ExternalSource = externalSource
		}
		if meta, ok := metas[e.Name()]; ok {
			selectedPath := selectWorkspacePath(ctx, meta.WorkspacePaths, allowedRoots)
			if selectedPath == "" {
				selectedPath = meta.ProjectPath
			}
			if selectedPath != "" && (strings.TrimSpace(rec.ProjectPath) == "" || !adapters.IsProjectPathAllowedInContext(ctx, rec.ProjectPath, allowedRoots)) {
				rec.ProjectPath = selectedPath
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
	return out, true, nil
}

func openRegularUnderRoot(rootDir, filePath string) (*os.File, os.FileInfo, error) {
	rootClean := filepath.Clean(rootDir)
	rootReal, err := filepath.EvalSymlinks(rootClean)
	if err != nil {
		return nil, nil, err
	}
	cleanTarget := filepath.Clean(filePath)
	rel, err := filepath.Rel(rootClean, cleanTarget)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		rel, err = filepath.Rel(rootReal, cleanTarget)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, nil, os.ErrPermission
		}
	}
	root, err := os.OpenRoot(rootReal)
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

func (a *Adapter) openRegularUnderBrain(filePath string) (*os.File, os.FileInfo, bool, error) {
	f, fi, err := openRegularUnderRoot(a.brainRoot, filePath)
	if err == nil {
		return f, fi, false, nil
	}
	if a.orcaSessionsRoot != "" {
		if of, ofi, oerr := openRegularUnderRoot(a.orcaSessionsRoot, filePath); oerr == nil {
			return of, ofi, true, nil
		}
	}
	return nil, nil, false, err
}

func (a *Adapter) statRegularUnderBrain(filePath string) adapters.FileStatSnapshot {
	f, fi, _, err := a.openRegularUnderBrain(filePath)
	if err != nil {
		return adapters.FileStatSnapshot{}
	}
	_ = f.Close()
	return adapters.SnapshotFileStat(fi)
}

func (a *Adapter) ParseSessionFile(filePath string) (*adapters.SessionRecord, error) {
	cleanPath := filepath.Clean(filePath)
	f, info, fromOrca, err := a.openRegularUnderBrain(filePath)
	if err != nil {
		a.cache.Delete(cleanPath)
		return nil, err
	}
	defer f.Close()

	key, hasKey := adapters.NewFileStatKey(cleanPath, info)
	isFullTranscript := filepath.Base(cleanPath) == "transcript_full.jsonl"
	var fullStat adapters.FileStatSnapshot
	if !isFullTranscript {
		fullPath := filepath.Join(filepath.Dir(cleanPath), "transcript_full.jsonl")
		fullStat = a.statRegularUnderBrain(fullPath)
	}
	if hasKey {
		if entry, hit := a.cache.Get(cleanPath); hit &&
			entry.key == key &&
			entry.fromOrca == fromOrca &&
			entry.fullStat == fullStat {
			rec := adapters.CloneSessionRecord(entry.rec)
			rec.FilePath = filePath
			return rec, nil
		}
	}

	a.parseCount.Add(1)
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
	if fromOrca {
		rec.ExternalSource = "orca"
		// Derive immediate <orcaSessionsRoot>/<hash> from .../<hash>/brain/<conv-id>/.system_generated/logs/transcript*.jsonl
		brainDir := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Clean(filePath)))))
		if filepath.Base(brainDir) == "brain" {
			candidate := filepath.Clean(filepath.Dir(brainDir))
			orcaClean := filepath.Clean(a.orcaSessionsRoot)
			if filepath.Dir(candidate) == orcaClean && adapters.IsUnderAnyRoot(candidate, []string{orcaClean}) {
				rec.AppDataDir = candidate
			}
		}
	}
	if info != nil {
		rec.UpdatedAt = info.ModTime().Unix()
	}

	type parsedEntry struct {
		lineNum            int
		hasStepIndex       bool
		stepIndex          int
		rowType            string
		content            string
		askQuestions       []agyAskQuestion
		ts                 int64
		imgCount           int
		needsFullText      bool
		needsFullAskArgs   bool
		isAskQuestionReply bool
	}

	reader := bufio.NewReaderSize(f, readBufSize)
	var entries []parsedEntry
	var pendingToolCalls []string
	needHydration := false
	lineNum := 0
	for {
		rawLine, oversized, readErr := adapters.ReadLineCapped(reader, adapters.MaxJSONLLineBytes)
		if len(rawLine) > 0 || oversized || readErr == nil {
			lineNum++
		}
		if oversized {
			pendingToolCalls = nil
		} else if len(rawLine) > 0 {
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
					ToolCalls       []agyToolCall     `json:"tool_calls"`
					Attachments     []struct {
						Type     string `json:"type"`
						MIMEType string `json:"mime_type"`
						MimeType string `json:"mimeType"`
					} `json:"attachments"`
				}
				if json.Unmarshal(line, &row) != nil {
					pendingToolCalls = nil
				} else {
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
						pendingToolCalls = nil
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
						pendingToolCalls = nil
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
						// Track tool_calls names strictly for positional correlation with ask_question GENERIC replies;
						// only inspect args for ask_question tool calls, never emit thinking or other tool_calls args.
						pendingToolCalls = pendingToolCalls[:0]
						for _, tc := range row.ToolCalls {
							pendingToolCalls = append(pendingToolCalls, tc.Name)
						}
						needsFull := needsContentHydration(row.TruncatedFields, row.Content)
						askQuestions, askNeedsHyd := extractAskQuestions(row.ToolCalls)
						needsFullAsk := hasAskQuestionToolCall(row.ToolCalls) &&
							(askNeedsHyd || hasTruncatedToolCallsField(row.TruncatedFields))
						if needsFull || needsFullAsk {
							needHydration = true
						}
						if strings.TrimSpace(row.Content) != "" || len(askQuestions) > 0 || needsFull || needsFullAsk {
							entry := parsedEntry{
								lineNum:          lineNum,
								rowType:          row.Type,
								content:          row.Content,
								askQuestions:     askQuestions,
								ts:               ts,
								needsFullText:    needsFull,
								needsFullAskArgs: needsFullAsk,
							}
							if row.StepIndex != nil {
								entry.hasStepIndex = true
								entry.stepIndex = *row.StepIndex
							}
							entries = append(entries, entry)
						}
					case "GENERIC":
						var toolName string
						if len(pendingToolCalls) > 0 {
							toolName = pendingToolCalls[0]
							pendingToolCalls = pendingToolCalls[1:]
						}
						if !strings.EqualFold(strings.TrimSpace(toolName), "ask_question") {
							break
						}
						if st := strings.TrimSpace(row.Status); st != "" && !strings.EqualFold(st, "DONE") {
							break
						}
						if hasNonEmptyJSONError(row.Error) {
							break
						}
						needsFull := needsContentHydration(row.TruncatedFields, row.Content)
						if needsFull {
							needHydration = true
						}
						if strings.TrimSpace(row.Content) != "" || needsFull {
							entry := parsedEntry{
								lineNum:            lineNum,
								rowType:            row.Type,
								content:            row.Content,
								ts:                 ts,
								needsFullText:      needsFull,
								isAskQuestionReply: true,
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

	hydrationStable := true
	if needHydration && !isFullTranscript {
		fullTargets := make([]fullHydrationTarget, 0, len(entries))
		for i := range entries {
			if entries[i].needsFullText || entries[i].needsFullAskArgs {
				fullTargets = append(fullTargets, fullHydrationTarget{
					entryIdx:            i,
					lineNum:             entries[i].lineNum,
					hasStepIndex:        entries[i].hasStepIndex,
					stepIndex:           entries[i].stepIndex,
					rowType:             entries[i].rowType,
					compactContent:      entries[i].content,
					needsFullText:       entries[i].needsFullText,
					needsFullAskArgs:    entries[i].needsFullAskArgs,
					compactAskQuestions: entries[i].askQuestions,
				})
			}
		}
		hydrated, hydratedStat, stable := a.hydrateFullContents(filePath, fullTargets)
		fullStat = hydratedStat
		hydrationStable = stable
		if len(hydrated) > 0 {
			for idx, h := range hydrated {
				if h.hasContent && strings.TrimSpace(h.content) != "" {
					entries[idx].content = h.content
				}
				if h.hasAskQuestions && len(h.askQuestions) > 0 {
					entries[idx].askQuestions = h.askQuestions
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
			if askMD := formatAgyAskQuestions(entry.askQuestions); askMD != "" {
				if c != "" {
					c += "\n\n" + askMD
				} else {
					c = askMD
				}
			}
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
		case "GENERIC":
			if !entry.isAskQuestionReply {
				continue
			}
			c := cleanAgyAskQuestionReply(entry.content)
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
	if hasKey && hydrationStable {
		if postInfo, postErr := f.Stat(); postErr == nil &&
			postInfo.Size() == info.Size() &&
			postInfo.ModTime().UnixNano() == info.ModTime().UnixNano() {
			a.cache.Set(cleanPath, &cachedSession{
				key:      key,
				fullStat: fullStat,
				fromOrca: fromOrca,
				rec:      adapters.CloneSessionRecord(rec),
			})
		}
	}
	return rec, nil
}

type agyToolCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type agyAskOption struct {
	Label       string
	Description string
}

type agyAskQuestion struct {
	Question      string
	Options       []agyAskOption
	IsMultiSelect bool
}

type fullHydrationTarget struct {
	entryIdx            int
	lineNum             int
	hasStepIndex        bool
	stepIndex           int
	rowType             string
	compactContent      string
	needsFullText       bool
	needsFullAskArgs    bool
	compactAskQuestions []agyAskQuestion
}

type hydratedFullRow struct {
	hasContent      bool
	content         string
	hasAskQuestions bool
	askQuestions    []agyAskQuestion
}

func isAskQuestionTool(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), "ask_question")
}

func hasAskQuestionToolCall(toolCalls []agyToolCall) bool {
	for _, tc := range toolCalls {
		if isAskQuestionTool(tc.Name) {
			return true
		}
	}
	return false
}

func hasTruncatedToolCallsField(truncatedFields []string) bool {
	for _, f := range truncatedFields {
		if f == "tool_calls" || strings.HasPrefix(f, "tool_calls.") || strings.HasPrefix(f, "tool_calls[") {
			return true
		}
	}
	return false
}

func extractAskQuestions(toolCalls []agyToolCall) ([]agyAskQuestion, bool) {
	var out []agyAskQuestion
	needsHydration := false
	for _, tc := range toolCalls {
		if !isAskQuestionTool(tc.Name) {
			continue
		}
		qs, needHyd := parseAskQuestionArgs(tc.Args)
		if needHyd {
			needsHydration = true
		}
		out = append(out, qs...)
	}
	return out, needsHydration
}

func parseAskQuestionArgs(raw json.RawMessage) ([]agyAskQuestion, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false
	}
	needsHydration := hasAgyTruncationMarker(string(trimmed))

	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) != nil {
			return nil, true
		}
		if hasAgyTruncationMarker(s) {
			needsHydration = true
		}
		sTrimmed := strings.TrimSpace(s)
		if sTrimmed == "" {
			return nil, needsHydration
		}
		trimmed = []byte(sTrimmed)
		if trimmed[0] != '{' {
			return nil, true
		}
	}

	var args struct {
		Questions     json.RawMessage `json:"questions"`
		Question      string          `json:"question"`
		Prompt        string          `json:"prompt"`
		Options       json.RawMessage `json:"options"`
		IsMultiSelect json.RawMessage `json:"is_multi_select"`
		MultiSelect   json.RawMessage `json:"multi_select"`
	}
	if json.Unmarshal(trimmed, &args) != nil {
		return nil, true
	}

	qRaw := bytes.TrimSpace(args.Questions)
	if len(qRaw) > 0 && !bytes.Equal(qRaw, []byte("null")) {
		qs, qNeedsHyd := parseAskQuestionList(qRaw)
		if qNeedsHyd {
			needsHydration = true
		}
		return qs, needsHydration
	}

	qText := strings.TrimSpace(args.Question)
	if qText == "" {
		qText = strings.TrimSpace(args.Prompt)
	}
	if qText == "" {
		return nil, needsHydration
	}
	if hasAgyTruncationMarker(qText) {
		needsHydration = true
	}
	opts, optTrunc := parseAskQuestionOptions(args.Options)
	if optTrunc {
		needsHydration = true
	}
	return []agyAskQuestion{{
		Question:      qText,
		Options:       opts,
		IsMultiSelect: parseJSONBool(args.IsMultiSelect) || parseJSONBool(args.MultiSelect),
	}}, needsHydration
}

func parseAskQuestionList(raw json.RawMessage) ([]agyAskQuestion, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false
	}
	needsHydration := hasAgyTruncationMarker(string(trimmed))

	// Compact transcript.jsonl stores args.questions as a JSON-encoded string.
	if trimmed[0] == '"' {
		var encoded string
		if json.Unmarshal(trimmed, &encoded) != nil {
			return nil, true
		}
		if hasAgyTruncationMarker(encoded) {
			needsHydration = true
		}
		trimmed = bytes.TrimSpace([]byte(encoded))
		if len(trimmed) == 0 {
			return nil, needsHydration
		}
	}

	var rawItems []json.RawMessage
	if json.Unmarshal(trimmed, &rawItems) != nil {
		return nil, true
	}
	var out []agyAskQuestion
	for _, rawItem := range rawItems {
		var item struct {
			Question      string          `json:"question"`
			Prompt        string          `json:"prompt"`
			Options       json.RawMessage `json:"options"`
			IsMultiSelect json.RawMessage `json:"is_multi_select"`
			MultiSelect   json.RawMessage `json:"multi_select"`
		}
		if json.Unmarshal(rawItem, &item) != nil {
			continue
		}
		qText := strings.TrimSpace(item.Question)
		if qText == "" {
			qText = strings.TrimSpace(item.Prompt)
		}
		if qText == "" {
			continue
		}
		if hasAgyTruncationMarker(qText) {
			needsHydration = true
		}
		opts, optTrunc := parseAskQuestionOptions(item.Options)
		if optTrunc {
			needsHydration = true
		}
		out = append(out, agyAskQuestion{
			Question:      qText,
			Options:       opts,
			IsMultiSelect: parseJSONBool(item.IsMultiSelect) || parseJSONBool(item.MultiSelect),
		})
	}
	return out, needsHydration
}

func parseAskQuestionOptions(raw json.RawMessage) ([]agyAskOption, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false
	}
	truncated := hasAgyTruncationMarker(string(trimmed))
	if trimmed[0] == '"' {
		var encoded string
		if json.Unmarshal(trimmed, &encoded) != nil {
			return nil, true
		}
		if hasAgyTruncationMarker(encoded) {
			truncated = true
		}
		trimmed = bytes.TrimSpace([]byte(encoded))
		if len(trimmed) == 0 {
			return nil, truncated
		}
	}
	var rawOpts []json.RawMessage
	if json.Unmarshal(trimmed, &rawOpts) != nil {
		return nil, true
	}
	var out []agyAskOption
	for _, ro := range rawOpts {
		ro = bytes.TrimSpace(ro)
		if len(ro) == 0 || bytes.Equal(ro, []byte("null")) {
			continue
		}
		var s string
		if json.Unmarshal(ro, &s) == nil {
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			if hasAgyTruncationMarker(s) {
				truncated = true
			}
			out = append(out, agyAskOption{Label: s})
			continue
		}
		var obj struct {
			Label       string `json:"label"`
			Title       string `json:"title"`
			Description string `json:"description"`
		}
		if json.Unmarshal(ro, &obj) != nil {
			continue
		}
		label := strings.TrimSpace(obj.Label)
		if label == "" {
			label = strings.TrimSpace(obj.Title)
		}
		if label == "" {
			continue
		}
		desc := strings.TrimSpace(obj.Description)
		if hasAgyTruncationMarker(label) || hasAgyTruncationMarker(desc) {
			truncated = true
		}
		out = append(out, agyAskOption{
			Label:       label,
			Description: desc,
		})
	}
	return out, truncated
}

func parseJSONBool(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	var b bool
	if json.Unmarshal(trimmed, &b) == nil {
		return b
	}
	return false
}

func normalizeInlineMarkdownText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.Join(strings.Fields(s), " ")
}

func formatAgyAskQuestions(questions []agyAskQuestion) string {
	if len(questions) == 0 {
		return ""
	}
	valid := make([]agyAskQuestion, 0, len(questions))
	for _, q := range questions {
		prompt := strings.ReplaceAll(q.Question, "\r\n", "\n")
		prompt = strings.ReplaceAll(prompt, "\r", "\n")
		prompt = strings.TrimSpace(prompt)
		if prompt == "" {
			continue
		}
		q.Question = prompt
		valid = append(valid, q)
	}
	if len(valid) == 0 {
		return ""
	}
	multiQuestion := len(valid) > 1
	blocks := make([]string, 0, len(valid))
	for i, q := range valid {
		var sb strings.Builder
		isSingleLine := !strings.Contains(q.Question, "\n")
		hasBold := strings.Contains(q.Question, "**")
		if multiQuestion {
			if isSingleLine && !hasBold {
				fmt.Fprintf(&sb, "**%d. %s**", i+1, q.Question)
			} else {
				fmt.Fprintf(&sb, "**%d.** %s", i+1, q.Question)
			}
		} else {
			if isSingleLine && !hasBold {
				fmt.Fprintf(&sb, "**%s**", q.Question)
			} else {
				sb.WriteString(q.Question)
			}
		}
		if q.IsMultiSelect {
			if isSingleLine {
				sb.WriteString(" *(select all that apply)*")
			} else {
				sb.WriteString("\n*(select all that apply)*")
			}
		}
		for _, opt := range q.Options {
			label := normalizeInlineMarkdownText(opt.Label)
			if label == "" {
				continue
			}
			desc := normalizeInlineMarkdownText(opt.Description)
			sb.WriteString("\n- ")
			sb.WriteString(label)
			if desc != "" {
				sb.WriteString(" — ")
				sb.WriteString(desc)
			}
		}
		blocks = append(blocks, sb.String())
	}
	return strings.Join(blocks, "\n\n")
}

func fullAskQuestionsMatchCompact(compact, full []agyAskQuestion) bool {
	if len(full) == 0 {
		return false
	}
	if len(compact) == 0 {
		return true
	}
	cq := strings.TrimSpace(compact[0].Question)
	fq := strings.TrimSpace(full[0].Question)
	if cq == "" {
		return true
	}
	if hasAgyTruncationMarker(cq) {
		return fullContentMatchesCompact(cq, fq)
	}
	return cq == fq
}

func matchFullHydrationRow(tgt fullHydrationTarget, rowType, fullContent string, toolCalls []agyToolCall) (hydratedFullRow, bool) {
	if rowType != tgt.rowType {
		return hydratedFullRow{}, false
	}
	var out hydratedFullRow
	if tgt.needsFullText {
		if !fullContentMatchesCompact(tgt.compactContent, fullContent) {
			return hydratedFullRow{}, false
		}
		out.hasContent = true
		out.content = fullContent
	}
	if tgt.needsFullAskArgs {
		if !tgt.needsFullText && strings.TrimSpace(tgt.compactContent) != strings.TrimSpace(fullContent) {
			return hydratedFullRow{}, false
		}
		if !hasAskQuestionToolCall(toolCalls) {
			return hydratedFullRow{}, false
		}
		qs, _ := extractAskQuestions(toolCalls)
		if len(qs) > 0 {
			if !fullAskQuestionsMatchCompact(tgt.compactAskQuestions, qs) {
				return hydratedFullRow{}, false
			}
			out.hasAskQuestions = true
			out.askQuestions = qs
		} else if !tgt.needsFullText {
			return hydratedFullRow{}, false
		}
	}
	if !out.hasContent && !out.hasAskQuestions {
		return hydratedFullRow{}, false
	}
	return out, true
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

func (a *Adapter) hydrateFullContents(compactPath string, targets []fullHydrationTarget) (map[int]hydratedFullRow, adapters.FileStatSnapshot, bool) {
	if len(targets) == 0 {
		return nil, adapters.FileStatSnapshot{}, true
	}
	fullPath := filepath.Join(filepath.Dir(compactPath), "transcript_full.jsonl")
	f, fi, _, err := a.openRegularUnderBrain(fullPath)
	if err != nil {
		return nil, adapters.FileStatSnapshot{}, true
	}
	defer f.Close()
	fullStat := adapters.SnapshotFileStat(fi)

	byLine := make(map[int]fullHydrationTarget, len(targets))
	byStep := make(map[int][]fullHydrationTarget, len(targets))
	maxNeededLine := 0
	remainingGenericSteps := 0
	for _, tgt := range targets {
		byLine[tgt.lineNum] = tgt
		if tgt.lineNum > maxNeededLine {
			maxNeededLine = tgt.lineNum
		}
		if tgt.hasStepIndex {
			byStep[tgt.stepIndex] = append(byStep[tgt.stepIndex], tgt)
			if tgt.rowType == "GENERIC" {
				remainingGenericSteps++
			}
		}
	}

	hydrated := make(map[int]hydratedFullRow, len(targets))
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
			} else if tgt.rowType == "GENERIC" {
				remainingGenericSteps--
			}
		}
		if len(rest) == 0 {
			delete(byStep, stepIdx)
		} else {
			byStep[stepIdx] = rest
		}
	}

	resolveOneByStep := func(stepIdx int, rowType, content string, toolCalls []agyToolCall) {
		cands := byStep[stepIdx]
		if len(cands) == 0 {
			return
		}
		matched := false
		var rest []fullHydrationTarget
		for _, tgt := range cands {
			if _, already := hydrated[tgt.entryIdx]; already {
				if tgt.rowType == "GENERIC" {
					remainingGenericSteps--
				}
				continue
			}
			if !matched {
				if h, ok := matchFullHydrationRow(tgt, rowType, content, toolCalls); ok {
					hydrated[tgt.entryIdx] = h
					delete(byLine, tgt.lineNum)
					if tgt.rowType == "GENERIC" {
						remainingGenericSteps--
					}
					matched = true
					continue
				}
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
						StepIndex *int          `json:"step_index"`
						Type      string        `json:"type"`
						Content   string        `json:"content"`
						ToolCalls []agyToolCall `json:"tool_calls"`
					}
					if json.Unmarshal(line, &row) == nil {
						stepMatches := (!tgt.hasStepIndex && row.StepIndex == nil) ||
							(tgt.hasStepIndex && row.StepIndex != nil && *row.StepIndex == tgt.stepIndex)
						if stepMatches {
							if h, ok := matchFullHydrationRow(tgt, row.Type, row.Content, row.ToolCalls); ok {
								hydrated[tgt.entryIdx] = h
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
			if bytes.Contains(rawLine, []byte(`"USER_INPUT"`)) ||
				bytes.Contains(rawLine, []byte(`"PLANNER_RESPONSE"`)) ||
				(remainingGenericSteps > 0 && bytes.Contains(rawLine, []byte(`"GENERIC"`))) {
				line := bytes.TrimSpace(rawLine)
				if len(line) > 0 {
					var row struct {
						StepIndex *int          `json:"step_index"`
						Type      string        `json:"type"`
						Content   string        `json:"content"`
						ToolCalls []agyToolCall `json:"tool_calls"`
					}
					if json.Unmarshal(line, &row) == nil && row.StepIndex != nil {
						resolveOneByStep(*row.StepIndex, row.Type, row.Content, row.ToolCalls)
					}
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	postFI, postErr := f.Stat()
	stable := postErr == nil && fi != nil &&
		postFI.Size() == fi.Size() &&
		postFI.ModTime().UnixNano() == fi.ModTime().UnixNano()
	return hydrated, fullStat, stable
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

var agyAskErrorOrCancelPrefixes = []string{
	"encountered error in step execution:",
	"error in step execution:",
	"error executing tool",
	"tool execution failed",
	"step execution failed",
	"user cancelled",
	"user canceled",
	"user declined",
	"user rejected",
	"question cancelled",
	"question canceled",
	"cancelled by user",
	"canceled by user",
}

func isAgyPreambleLine(line string) bool {
	lower := strings.ToLower(strings.TrimSpace(line))
	return strings.HasPrefix(lower, "created at:") ||
		strings.HasPrefix(lower, "completed at:") ||
		strings.HasPrefix(lower, "duration:")
}

func isAnswerLabelPrefix(line string, minNum int) (rest string, ok bool) {
	if len(line) < 3 || line[0] != 'A' {
		return "", false
	}
	i := 1
	num := 0
	for i < len(line) && line[i] >= '0' && line[i] <= '9' {
		num = num*10 + int(line[i]-'0')
		i++
	}
	if i == 1 || num < minNum || i >= len(line) || line[i] != ':' {
		return "", false
	}
	return line[i+1:], true
}

func hasSubsequentAnswerLabel(body string) bool {
	lines := strings.Split(body, "\n")
	for _, line := range lines[1:] {
		if _, ok := isAnswerLabelPrefix(line, 2); ok {
			return true
		}
	}
	return false
}

func cleanAgyAskQuestionReply(raw string) string {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	lines := strings.Split(normalized, "\n")
	idx := 0
	for idx < len(lines) {
		trimmedLine := strings.TrimSpace(lines[idx])
		if trimmedLine == "" || isAgyPreambleLine(trimmedLine) {
			idx++
			continue
		}
		break
	}
	body := strings.TrimSpace(strings.Join(lines[idx:], "\n"))
	if body == "" {
		return ""
	}
	lower := strings.ToLower(body)
	for _, prefix := range agyAskErrorOrCancelPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return ""
		}
	}
	if rest, ok := isAnswerLabelPrefix(body, 1); ok && strings.HasPrefix(body, "A1:") {
		if !hasSubsequentAnswerLabel(body) {
			return strings.TrimSpace(rest)
		}
		// Multi-question reply: ensure at least one answer line contains actual text.
		hasContent := false
		for _, line := range strings.Split(body, "\n") {
			if after, isLabel := isAnswerLabelPrefix(line, 1); isLabel {
				if strings.TrimSpace(after) != "" {
					hasContent = true
					break
				}
			} else if strings.TrimSpace(line) != "" {
				hasContent = true
				break
			}
		}
		if !hasContent {
			return ""
		}
		return body
	}
	return body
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
