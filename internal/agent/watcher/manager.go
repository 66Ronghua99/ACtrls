package watcher

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cory/actrls/internal/agent/adapters"
	"github.com/cory/actrls/internal/agent/client"
	"github.com/cory/actrls/internal/agent/config"
	"github.com/cory/actrls/internal/agent/presence"
	"github.com/cory/actrls/internal/agent/store"
	"github.com/cory/actrls/internal/agent/tmux"
	"github.com/cory/actrls/internal/protocol"
	"github.com/fsnotify/fsnotify"
	"github.com/google/uuid"
)

const (
	maxWatchDepth          = 4
	maxWatchedDirs         = 512
	fsDebounceInterval     = 250 * time.Millisecond
	fallbackScanInterval   = 5 * time.Second
	pendingCreateExitGrace = 2 * time.Minute
)

var (
	_ client.SessionProvider = (*Manager)(nil)
	_ TmuxBridge             = (*tmux.Bridge)(nil)
)

// EventSink forwards real-time session events (session.updated, session.turn_completed)
// to the Hub over the outbound tunnel.
type EventSink func(ctx context.Context, action string, payload any) error

// TmuxBridge abstracts local tmux inspection and bounded prompt/key injection.
type TmuxBridge interface {
	ListPanes(ctx context.Context) ([]tmux.PaneInfo, error)
	SendPrompt(ctx context.Context, paneID, text string) error
	SendQuickKey(ctx context.Context, paneID, key string) error
}

type cachedSession struct {
	rec                adapters.SessionRecord
	paneID             string
	pane               *tmux.PaneInfo
	mode               string // "managed" | "local_tmux" | "local_readonly"
	hasUnread          bool
	effectiveAutomated bool
	evaluatedSeq       int64
}

type activeGrace struct {
	seq    int64
	cancel context.CancelFunc
}

type pendingCreate struct {
	agentType        string
	projectPath      string
	pendingID        string
	runKey           string
	createdAt        time.Time
	exitedAt         time.Time
	knownIDs         map[string]struct{}
	claimedSessionID string
}

// Manager discovers CLI agent sessions, watches transcript roots, correlates tmux panes,
// tracks server-aware unread/presence state, and executes managed follow-up/new runs.
type Manager struct {
	cfg      *config.Config
	state    *store.StateStore
	tmux     TmuxBridge
	runs     *adapters.RunManager
	adapters map[string]adapters.AgentAdapter
	emit     EventSink

	sampleDesktopIdle func(ctx context.Context) (int64, bool)
	debounceInterval  time.Duration
	fallbackInterval  time.Duration

	scanMu    sync.Mutex
	baselined bool

	mu       sync.RWMutex
	sessions map[string]cachedSession // key: agent:sessionID

	pendingMu      sync.Mutex
	pendingCreates []*pendingCreate

	baseCtx    context.Context
	baseCancel context.CancelFunc

	lifeMu   sync.Mutex
	started  bool
	stopping bool
	startCtx context.Context
	bgWG     sync.WaitGroup

	graceMu       sync.Mutex
	graceStopping bool
	graces        map[string]*activeGrace
	graceWG       sync.WaitGroup
}

func NewManager(
	cfg *config.Config,
	st *store.StateStore,
	tb TmuxBridge,
	list []adapters.AgentAdapter,
	emit EventSink,
) *Manager {
	if cfg == nil {
		cfg = &config.Config{}
	}
	enabled := make(map[string]bool, len(cfg.EnabledCLIs))
	for _, c := range cfg.EnabledCLIs {
		c = strings.TrimSpace(c)
		if c != "" {
			enabled[c] = true
		}
	}
	amap := make(map[string]adapters.AgentAdapter)
	for _, a := range list {
		if a == nil {
			continue
		}
		if len(enabled) == 0 || enabled[a.Name()] {
			amap[a.Name()] = a
		}
	}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &Manager{
		cfg:               cfg,
		state:             st,
		tmux:              tb,
		runs:              adapters.NewRunManager(),
		adapters:          amap,
		emit:              emit,
		sampleDesktopIdle: presence.SampleDesktopIdleSec,
		debounceInterval:  fsDebounceInterval,
		fallbackInterval:  fallbackScanInterval,
		sessions:          make(map[string]cachedSession),
		baseCtx:           baseCtx,
		baseCancel:        baseCancel,
		graces:            make(map[string]*activeGrace),
	}
}

// InitBaseline runs the initial session discovery baseline once (if not already run)
// so existing transcripts do not flood unread badges when RPCs begin arriving.
func (m *Manager) InitBaseline(ctx context.Context) {
	m.scanAllOrBaseline(ctx)
}

// Start performs the initial baseline scan (suppressing unread floods), watches adapter
// roots with fsnotify + debouncing and a 5s fallback ticker, and cleans up grace timers
// and managed runs before returning when ctx is cancelled.
func (m *Manager) Start(ctx context.Context) error {
	runCtx, runCancel := context.WithCancel(ctx)

	m.lifeMu.Lock()
	m.started = true
	m.stopping = false
	m.startCtx = runCtx
	m.lifeMu.Unlock()

	m.graceMu.Lock()
	m.graceStopping = false
	m.graceMu.Unlock()

	defer func() {
		m.lifeMu.Lock()
		m.stopping = true
		m.startCtx = nil
		m.lifeMu.Unlock()

		runCancel()
		m.stopAllGraceTimers()
		// Abort all managed runs gracefully via -pgid (SIGINT -> SIGTERM -> SIGKILL)
		// BEFORE cancelling m.baseCtx so exec.CommandContext does not preempt with SIGKILL.
		m.runs.AbortAll()
		m.baseCancel()
		m.graceWG.Wait()
		m.bgWG.Wait()
	}()

	// 1. Initial baseline scan so existing sessions never flood unread badges.
	m.scanAllOrBaseline(runCtx)

	roots := m.collectWatchRoots()
	watched := make(map[string]struct{})

	fw, err := fsnotify.NewWatcher()
	if err == nil {
		defer fw.Close()
		for _, root := range roots {
			addWatchTree(fw, root, roots, watched)
		}
	}

	debounceInterval := m.debounceInterval
	if debounceInterval <= 0 {
		debounceInterval = fsDebounceInterval
	}
	fallbackInterval := m.fallbackInterval
	if fallbackInterval <= 0 {
		fallbackInterval = fallbackScanInterval
	}

	ticker := time.NewTicker(fallbackInterval)
	defer ticker.Stop()

	var debounceTimer *time.Timer
	var debounceC <-chan time.Time
	defer func() {
		if debounceTimer != nil {
			debounceTimer.Stop()
		}
	}()
	triggerDebounce := func() {
		if debounceTimer == nil {
			debounceTimer = time.NewTimer(debounceInterval)
			debounceC = debounceTimer.C
		} else {
			debounceTimer.Reset(debounceInterval)
		}
	}

	var eventsCh chan fsnotify.Event
	var errorsCh chan error
	if fw != nil {
		eventsCh = fw.Events
		errorsCh = fw.Errors
	}

	for {
		select {
		case <-runCtx.Done():
			return ctx.Err()
		case <-ticker.C:
			if fw != nil {
				syncWatchTrees(fw, roots, watched)
			}
			m.scanAll(runCtx, false)
		case <-debounceC:
			debounceTimer = nil
			debounceC = nil
			m.scanAll(runCtx, false)
		case ev, ok := <-eventsCh:
			if !ok {
				eventsCh = nil
				continue
			}
			if ev.Has(fsnotify.Create) {
				if info, statErr := os.Lstat(ev.Name); statErr == nil && info.IsDir() {
					addWatchTree(fw, ev.Name, roots, watched)
				}
			}
			if ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename) {
				pruneWatchedDir(fw, ev.Name, watched)
			}
			if ev.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename) != 0 {
				triggerDebounce()
			}
		case _, ok := <-errorsCh:
			if !ok {
				errorsCh = nil
				continue
			}
			if fw != nil {
				resyncWatchTrees(fw, roots, watched)
			}
			triggerDebounce()
		}
	}
}

func (m *Manager) collectWatchRoots() []string {
	seen := make(map[string]struct{})
	var roots []string
	for _, a := range m.adapters {
		for _, r := range a.WatchRoots() {
			r = strings.TrimSpace(r)
			if r == "" {
				continue
			}
			clean := filepath.Clean(r)
			if _, ok := seen[clean]; ok {
				continue
			}
			seen[clean] = struct{}{}
			roots = append(roots, clean)
		}
	}
	sort.Strings(roots)
	return roots
}

func minDepthUnderRoots(dir string, roots []string) (int, bool) {
	cleanDir := filepath.Clean(dir)
	best := -1
	for _, root := range roots {
		rel, err := filepath.Rel(root, cleanDir)
		if err != nil {
			continue
		}
		if rel == "." {
			return 0, true
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		depth := strings.Count(rel, string(filepath.Separator)) + 1
		if best == -1 || depth < best {
			best = depth
		}
	}
	if best < 0 {
		return 0, false
	}
	return best, true
}

func addWatchTree(fw *fsnotify.Watcher, startDir string, roots []string, watched map[string]struct{}) {
	if fw == nil || len(watched) >= maxWatchedDirs {
		return
	}
	cleanStart := filepath.Clean(startDir)
	info, err := os.Lstat(cleanStart)
	if err != nil || !info.IsDir() {
		return
	}
	_ = filepath.WalkDir(cleanStart, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d == nil {
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		depth, under := minDepthUnderRoots(path, roots)
		if !under || depth > maxWatchDepth {
			return filepath.SkipDir
		}
		cleanPath := filepath.Clean(path)
		if _, exists := watched[cleanPath]; exists {
			return nil
		}
		if len(watched) >= maxWatchedDirs {
			return fs.SkipAll
		}
		if addErr := fw.Add(cleanPath); addErr == nil {
			watched[cleanPath] = struct{}{}
		}
		return nil
	})
}

func pruneWatchedDir(fw *fsnotify.Watcher, path string, watched map[string]struct{}) {
	clean := filepath.Clean(path)
	prefix := clean + string(filepath.Separator)
	for p := range watched {
		if p == clean || strings.HasPrefix(p, prefix) {
			_ = fw.Remove(p)
			delete(watched, p)
		}
	}
}

func pruneMissingWatched(fw *fsnotify.Watcher, watched map[string]struct{}) {
	if fw == nil {
		return
	}
	for p := range watched {
		info, err := os.Stat(p)
		if err != nil || !info.IsDir() {
			_ = fw.Remove(p)
			delete(watched, p)
		}
	}
}

func syncWatchTrees(fw *fsnotify.Watcher, roots []string, watched map[string]struct{}) {
	if fw == nil {
		return
	}
	pruneMissingWatched(fw, watched)
	for _, root := range roots {
		addWatchTree(fw, root, roots, watched)
	}
}

func resyncWatchTrees(fw *fsnotify.Watcher, roots []string, watched map[string]struct{}) {
	if fw == nil {
		return
	}
	for p := range watched {
		_ = fw.Remove(p)
		delete(watched, p)
	}
	for _, root := range roots {
		addWatchTree(fw, root, roots, watched)
	}
}

func (m *Manager) scanAllOrBaseline(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	m.scanMu.Lock()
	defer m.scanMu.Unlock()
	if ctx.Err() != nil {
		return
	}
	initial := !m.baselined
	m.scanAllLocked(ctx, initial)
	if initial && ctx.Err() == nil {
		m.baselined = true
	}
}

func (m *Manager) scanAll(ctx context.Context, initialBaseline bool) {
	if ctx.Err() != nil {
		return
	}
	m.scanMu.Lock()
	defer m.scanMu.Unlock()
	if ctx.Err() != nil {
		return
	}
	m.scanAllLocked(ctx, initialBaseline)
	if initialBaseline && ctx.Err() == nil {
		m.baselined = true
	}
}

func (m *Manager) scanAllLocked(ctx context.Context, initialBaseline bool) {

	var panes []tmux.PaneInfo
	if m.tmux != nil {
		panes, _ = m.tmux.ListPanes(ctx)
	}

	seen := make(map[string]struct{})
	succeededAdapters := make(map[string]bool, len(m.adapters))

	for _, a := range m.adapters {
		if ctx.Err() != nil {
			return
		}
		recs, err := a.Discover(ctx, m.cfg.AllowedRoots)
		if err != nil {
			continue
		}
		succeededAdapters[a.Name()] = true

		for _, rec := range recs {
			if ctx.Err() != nil {
				return
			}
			key := m.runs.Key(rec.AgentType, rec.SessionID)
			seen[key] = struct{}{}

			m.mu.RLock()
			_, hadPrevBefore := m.sessions[key]
			m.mu.RUnlock()

			if !initialBaseline && !hadPrevBefore && m.correlatePendingCreate(rec) {
				_ = m.state.MarkRemoteOrigin(rec.AgentType, rec.SessionID, true)
			}

			var everRemote bool
			if existingSt, getErr := m.state.Get(rec.AgentType, rec.SessionID); getErr == nil && existingSt != nil {
				everRemote = existingSt.EverRemote
			}
			effectiveAutomated := rec.IsAutomated && !everRemote
			if m.isSessionRunning(rec.AgentType, rec.SessionID) {
				rec.Status = "running"
				effectiveAutomated = false
			}

			var matchedPane *tmux.PaneInfo
			mode := "managed"
			for i := range panes {
				p := &panes[i]
				if p.CurrentCommand == a.BinaryName() &&
					rec.ProjectPath != "" &&
					samePath(p.CurrentPath, rec.ProjectPath) &&
					adapters.IsUnderAnyRoot(p.CurrentPath, m.cfg.AllowedRoots) {
					paneCopy := *p
					matchedPane = &paneCopy
					mode = "local_tmux"
					break
				}
			}

			suppressUnread := initialBaseline || effectiveAutomated
			st, hasNewContent, err := m.state.SyncSessionBaselineOrUpdate(
				rec.AgentType, rec.SessionID,
				rec.LatestAssistantSeq, rec.LatestAssistantMarkdown,
				rec.LatestUserSeq, suppressUnread,
			)
			if err != nil {
				continue
			}

			hasUnread := st.HasUnread() && !effectiveAutomated
			if !hasUnread {
				m.cancelGraceTimer(key)
			}

			m.mu.Lock()
			prev, hadPrev := m.sessions[key]
			evaluatedSeq := prev.evaluatedSeq
			if initialBaseline || effectiveAutomated {
				evaluatedSeq = st.LastContentSeq
			}
			shouldEvaluateTurn := !initialBaseline &&
				!effectiveAutomated &&
				rec.Status == "idle" &&
				hasUnread &&
				(hasNewContent || (hadPrev && prev.rec.Status == "running")) &&
				st.LastContentSeq > evaluatedSeq
			if shouldEvaluateTurn {
				evaluatedSeq = st.LastContentSeq
			}

			cs := cachedSession{
				rec:                rec,
				mode:               mode,
				pane:               matchedPane,
				hasUnread:          hasUnread,
				effectiveAutomated: effectiveAutomated,
				evaluatedSeq:       evaluatedSeq,
			}
			if matchedPane != nil {
				cs.paneID = matchedPane.PaneID
			}
			m.sessions[key] = cs
			m.mu.Unlock()

			if !initialBaseline {
				statusChanged := !hadPrev || prev.rec.Status != rec.Status
				unreadChanged := hadPrev && prev.hasUnread != hasUnread
				if hasNewContent || statusChanged || unreadChanged {
					m.emitSessionUpdated(ctx, cs, &st)
				}
				if shouldEvaluateTurn {
					m.handleTurnCompleted(ctx, cs, st)
				}
			}
		}
	}

	// Prune sessions that disappeared from disk (unless currently running in RunManager).
	var prunedKeys []string
	m.mu.Lock()
	for key, cs := range m.sessions {
		if !succeededAdapters[cs.rec.AgentType] {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		if m.isSessionRunning(cs.rec.AgentType, cs.rec.SessionID) {
			continue
		}
		delete(m.sessions, key)
		prunedKeys = append(prunedKeys, key)
	}
	m.mu.Unlock()

	for _, key := range prunedKeys {
		m.cancelGraceTimer(key)
	}
	m.prunePendingCreates()
}

func (m *Manager) handleTurnCompleted(ctx context.Context, cs cachedSession, st store.SessionState) {
	rec := cs.rec
	key := m.runs.Key(rec.AgentType, rec.SessionID)
	snap := m.samplePresence(ctx, cs.paneID)
	decision := presence.EvaluateTurnCompletion(st.LastOrigin, st.Watched, snap, int64(m.cfg.IdleThresholdSec))
	if decision == presence.DecisionNotifyNow {
		m.cancelGraceTimer(key)
		m.emitTurnCompleted(ctx, rec, true)
		_ = m.state.MarkRemoteOrigin(rec.AgentType, rec.SessionID, false)
		return
	}
	if decision == presence.DecisionWaitGrace {
		targetSeq := st.LastContentSeq
		if targetSeq <= 0 {
			return
		}
		grace := time.Duration(m.cfg.GraceWindowSec) * time.Second
		if grace <= 0 {
			grace = 25 * time.Second
		}
		parentCtx := m.graceParentCtx(ctx)
		if parentCtx.Err() != nil {
			return
		}
		m.startGraceTimer(parentCtx, key, cs, targetSeq, snap, grace)
	}
}

func (m *Manager) startGraceTimer(
	parentCtx context.Context,
	key string,
	cs cachedSession,
	targetSeq int64,
	beforeSnap presence.ActivitySnapshot,
	grace time.Duration,
) {
	rec := cs.rec

	m.graceMu.Lock()
	if m.graceStopping {
		m.graceMu.Unlock()
		return
	}
	if existing, ok := m.graces[key]; ok {
		if existing.seq >= targetSeq {
			m.graceMu.Unlock()
			return
		}
		existing.cancel()
	}
	graceCtx, cancel := context.WithCancel(parentCtx)
	entry := &activeGrace{
		seq:    targetSeq,
		cancel: cancel,
	}
	m.graces[key] = entry
	m.graceWG.Add(1)
	m.graceMu.Unlock()

	go func() {
		defer m.graceWG.Done()
		defer cancel()
		defer func() {
			m.graceMu.Lock()
			if m.graces[key] == entry {
				delete(m.graces, key)
			}
			m.graceMu.Unlock()
		}()

		timer := time.NewTimer(grace)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-graceCtx.Done():
			return
		}

		// Re-check current session cache and persisted cursors before sampling presence.
		curCS, ok := m.getCachedSession(key)
		if !ok || curCS.rec.Status == "running" || m.isSessionRunning(rec.AgentType, rec.SessionID) {
			return
		}
		curSt, err := m.state.Get(rec.AgentType, rec.SessionID)
		if err != nil || curSt == nil || curSt.LastReadSeq >= targetSeq || curSt.LastContentSeq > targetSeq {
			return
		}

		afterSnap := m.samplePresence(graceCtx, curCS.paneID)
		if graceCtx.Err() != nil {
			return
		}
		if presence.EvaluateAfterGrace(beforeSnap, afterSnap) == presence.DecisionAutoRead {
			_ = m.state.MarkRead(rec.AgentType, rec.SessionID, targetSeq)
			if updatedSt, getErr := m.state.Get(rec.AgentType, rec.SessionID); getErr == nil && updatedSt != nil {
				var emitCS cachedSession
				var found bool
				m.mu.Lock()
				if cur, ok := m.sessions[key]; ok {
					cur.hasUnread = updatedSt.HasUnread()
					m.sessions[key] = cur
					emitCS = cur
					found = true
				}
				m.mu.Unlock()
				if found {
					m.emitSessionUpdated(graceCtx, emitCS, updatedSt)
				}
			}
			return
		}

		// Re-verify fresh session cache and state right before emitting notification.
		curCS, ok = m.getCachedSession(key)
		if !ok || curCS.rec.Status == "running" || m.isSessionRunning(rec.AgentType, rec.SessionID) {
			return
		}
		curSt, err = m.state.Get(rec.AgentType, rec.SessionID)
		if err != nil || curSt == nil || curSt.LastReadSeq >= targetSeq || curSt.LastContentSeq > targetSeq {
			return
		}
		if graceCtx.Err() != nil {
			return
		}
		m.emitSessionUpdated(graceCtx, curCS, curSt)
		m.emitTurnCompleted(graceCtx, curCS.rec, true)
	}()
}

func (m *Manager) cancelGraceTimer(key string) {
	m.graceMu.Lock()
	entry, ok := m.graces[key]
	if ok {
		delete(m.graces, key)
	}
	m.graceMu.Unlock()
	if ok && entry != nil {
		entry.cancel()
	}
}

func (m *Manager) stopAllGraceTimers() {
	m.graceMu.Lock()
	m.graceStopping = true
	entries := make([]*activeGrace, 0, len(m.graces))
	for k, e := range m.graces {
		entries = append(entries, e)
		delete(m.graces, k)
	}
	m.graceMu.Unlock()
	for _, e := range entries {
		e.cancel()
	}
}

func (m *Manager) graceParentCtx(fallback context.Context) context.Context {
	m.lifeMu.Lock()
	defer m.lifeMu.Unlock()
	if m.startCtx != nil {
		return m.startCtx
	}
	if fallback != nil {
		return fallback
	}
	return m.baseCtx
}

func (m *Manager) managedRunContext() (context.Context, bool) {
	m.lifeMu.Lock()
	defer m.lifeMu.Unlock()
	if m.stopping || m.baseCtx.Err() != nil {
		return nil, false
	}
	return m.baseCtx, true
}

func (m *Manager) isStopping() bool {
	m.lifeMu.Lock()
	stopping := m.stopping
	m.lifeMu.Unlock()
	return stopping
}

func (m *Manager) startManagedRun(key string, cmd *exec.Cmd, onExit func(error)) *protocol.RPCError {
	m.lifeMu.Lock()
	if m.stopping || m.baseCtx.Err() != nil {
		m.lifeMu.Unlock()
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: "session watcher is shutting down"}
	}
	m.bgWG.Add(1)
	rpcErr := m.runs.Start(key, cmd, func(err error) {
		defer m.bgWG.Done()
		if onExit != nil {
			onExit(err)
		}
	})
	if rpcErr != nil {
		m.bgWG.Done()
	}
	m.lifeMu.Unlock()
	return rpcErr
}

func (m *Manager) getCachedSession(key string) (cachedSession, bool) {
	m.mu.RLock()
	cs, ok := m.sessions[key]
	m.mu.RUnlock()
	return cs, ok
}

func (m *Manager) clearStaleTmuxPane(key, paneID string) {
	m.mu.Lock()
	if cur, ok := m.sessions[key]; ok && cur.paneID == paneID {
		cur.paneID = ""
		cur.pane = nil
		cur.mode = "managed"
		m.sessions[key] = cur
	}
	m.mu.Unlock()
}

func (m *Manager) verifyLiveTmuxPane(ctx context.Context, adapter adapters.AgentAdapter, cs cachedSession) (matched bool, pathForbidden bool) {
	if m.tmux == nil || adapter == nil || strings.TrimSpace(cs.paneID) == "" {
		return false, false
	}
	panes, err := m.tmux.ListPanes(ctx)
	if err != nil {
		return false, false
	}
	for _, p := range panes {
		if p.PaneID != cs.paneID {
			continue
		}
		if p.CurrentCommand != adapter.BinaryName() {
			return false, false
		}
		if strings.TrimSpace(p.CurrentPath) == "" || !adapters.IsUnderAnyRoot(p.CurrentPath, m.cfg.AllowedRoots) {
			return false, true
		}
		if !samePath(p.CurrentPath, cs.rec.ProjectPath) {
			return false, false
		}
		return true, false
	}
	return false, false
}

func (m *Manager) registerPendingCreate(pc *pendingCreate) {
	m.pendingMu.Lock()
	m.pendingCreates = append(m.pendingCreates, pc)
	m.pendingMu.Unlock()
}

func (m *Manager) removePendingCreate(target *pendingCreate) {
	m.pendingMu.Lock()
	for i, pc := range m.pendingCreates {
		if pc == target {
			m.pendingCreates = append(m.pendingCreates[:i], m.pendingCreates[i+1:]...)
			break
		}
	}
	m.pendingMu.Unlock()
}

func (m *Manager) markPendingCreateExited(target *pendingCreate) {
	m.pendingMu.Lock()
	target.exitedAt = time.Now()
	m.pendingMu.Unlock()
}

func (m *Manager) correlatePendingCreate(rec adapters.SessionRecord) bool {
	now := time.Now()
	m.pendingMu.Lock()
	defer m.pendingMu.Unlock()
	for _, pc := range m.pendingCreates {
		if pc.claimedSessionID != "" {
			continue
		}
		if pc.agentType != rec.AgentType {
			continue
		}
		if !samePath(pc.projectPath, rec.ProjectPath) {
			continue
		}
		if _, known := pc.knownIDs[rec.SessionID]; known {
			continue
		}
		if !pc.exitedAt.IsZero() && now.Sub(pc.exitedAt) > pendingCreateExitGrace {
			continue
		}
		pc.claimedSessionID = rec.SessionID
		return true
	}
	return false
}

func (m *Manager) prunePendingCreates() {
	now := time.Now()
	m.pendingMu.Lock()
	kept := m.pendingCreates[:0]
	for _, pc := range m.pendingCreates {
		if pc.exitedAt.IsZero() {
			kept = append(kept, pc)
			continue
		}
		if pc.claimedSessionID == "" && now.Sub(pc.exitedAt) <= pendingCreateExitGrace {
			kept = append(kept, pc)
		}
	}
	m.pendingCreates = kept
	m.pendingMu.Unlock()
}

func (m *Manager) pendingRunKeyForSession(agentType, sessionID string) string {
	m.pendingMu.Lock()
	defer m.pendingMu.Unlock()
	for _, pc := range m.pendingCreates {
		if pc.agentType == agentType && (pc.pendingID == sessionID || pc.claimedSessionID == sessionID) {
			return pc.runKey
		}
	}
	return ""
}

func (m *Manager) isSessionRunning(agentType, sessionID string) bool {
	if m.runs.IsRunning(m.runs.Key(agentType, sessionID)) {
		return true
	}
	if pendingKey := m.pendingRunKeyForSession(agentType, sessionID); pendingKey != "" {
		return m.runs.IsRunning(pendingKey)
	}
	return false
}

// samplePresence queries live tmux pane state for paneID (when present) so
// EvaluateAfterGrace compares fresh post-grace activity against pre-grace activity.
func (m *Manager) samplePresence(ctx context.Context, paneID string) presence.ActivitySnapshot {
	snap := presence.ActivitySnapshot{}
	if paneID != "" && m.tmux != nil {
		if panes, err := m.tmux.ListPanes(ctx); err == nil {
			for _, p := range panes {
				if p.PaneID == paneID {
					snap.HasTmux = true
					snap.TmuxAttached = p.Attached
					snap.TmuxIdleSec = p.ClientIdleSec
					return snap
				}
			}
		}
	}
	if m.sampleDesktopIdle != nil {
		if idle, ok := m.sampleDesktopIdle(ctx); ok {
			snap.HasDesktopHID = true
			snap.DesktopIdleSec = idle
		}
	}
	return snap
}

func (m *Manager) buildSummary(cs cachedSession, st *store.SessionState) protocol.SessionSummary {
	if st == nil && m.state != nil {
		st, _ = m.state.Get(cs.rec.AgentType, cs.rec.SessionID)
	}
	var lastRead, lastContent int64
	var hasUnread, watched, pinned, everRemote bool
	if st != nil {
		lastRead = st.LastReadSeq
		lastContent = st.LastContentSeq
		hasUnread = st.HasUnread()
		watched = st.Watched
		pinned = st.Pinned
		everRemote = st.EverRemote
	}
	effectiveAutomated := cs.rec.IsAutomated && !everRemote
	status := cs.rec.Status
	if m.isSessionRunning(cs.rec.AgentType, cs.rec.SessionID) {
		status = "running"
		effectiveAutomated = false
	}
	if effectiveAutomated {
		hasUnread = false
	}
	var runningSince int64
	if status == "running" {
		runningSince = cs.rec.UpdatedAt
	}
	return protocol.SessionSummary{
		MachineID:       m.cfg.MachineID,
		AgentType:       cs.rec.AgentType,
		ProjectID:       projectID(cs.rec.ProjectPath),
		ProjectName:     projectName(cs.rec.ProjectPath),
		ProjectPath:     cs.rec.ProjectPath,
		IsGitRepo:       isGitRepo(cs.rec.ProjectPath),
		SessionID:       cs.rec.SessionID,
		Title:           cs.rec.Title,
		Status:          status,
		ControlMode:     cs.mode,
		PaneID:          cs.paneID,
		LastContentSeq:  lastContent,
		LastReadSeq:     lastRead,
		HasUnread:       hasUnread,
		Watched:         watched,
		Pinned:          pinned,
		IsAutomated:     effectiveAutomated,
		LastCompletedAt: cs.rec.UpdatedAt,
		RunningSince:    runningSince,
		Preview:         adapters.TruncatePreview(cs.rec.LatestAssistantMarkdown, 160),
	}
}

func (m *Manager) emitSessionUpdated(ctx context.Context, cs cachedSession, st *store.SessionState) {
	if m.emit == nil {
		return
	}
	summary := m.buildSummary(cs, st)
	_ = m.emit(ctx, "session.updated", summary)
}

func (m *Manager) emitTurnCompleted(ctx context.Context, rec adapters.SessionRecord, notify bool) {
	if m.emit == nil {
		return
	}
	_ = m.emit(ctx, "session.turn_completed", protocol.TurnCompletedEvent{
		MachineID:   m.cfg.MachineID,
		MachineName: m.cfg.MachineName,
		AgentType:   rec.AgentType,
		ProjectName: projectName(rec.ProjectPath),
		SessionID:   rec.SessionID,
		Title:       rec.Title,
		Status:      rec.Status,
		Preview:     adapters.TruncatePreview(rec.LatestAssistantMarkdown, 160),
		CompletedAt: time.Now().Unix(),
		Notify:      notify,
	})
}

func (m *Manager) ListSessions(ctx context.Context) ([]protocol.SessionSummary, error) {
	m.scanAllOrBaseline(ctx)

	m.mu.RLock()
	snaps := make([]cachedSession, 0, len(m.sessions))
	for _, cs := range m.sessions {
		snaps = append(snaps, cs)
	}
	m.mu.RUnlock()

	out := make([]protocol.SessionSummary, 0, len(snaps))
	for _, cs := range snaps {
		out = append(out, m.buildSummary(cs, nil))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastCompletedAt != out[j].LastCompletedAt {
			return out[i].LastCompletedAt > out[j].LastCompletedAt
		}
		if out[i].AgentType != out[j].AgentType {
			return out[i].AgentType < out[j].AgentType
		}
		return out[i].SessionID < out[j].SessionID
	})
	return out, nil
}

func (m *Manager) ReadMessages(ctx context.Context, agentType, sessionID string, beforeSeq int64, limit int) ([]protocol.ContentMessage, error) {
	m.mu.RLock()
	cs, ok := m.sessions[m.runs.Key(agentType, sessionID)]
	m.mu.RUnlock()
	if !ok {
		return []protocol.ContentMessage{}, nil
	}
	adapter, ok := m.adapters[agentType]
	if !ok {
		return []protocol.ContentMessage{}, nil
	}
	if strings.TrimSpace(cs.rec.ProjectPath) == "" || !adapters.IsUnderAnyRoot(cs.rec.ProjectPath, m.cfg.AllowedRoots) {
		return nil, fmt.Errorf("session project path outside allowed roots")
	}
	if strings.TrimSpace(cs.rec.FilePath) == "" {
		return []protocol.ContentMessage{}, nil
	}
	if !adapters.IsUnderAnyRoot(cs.rec.FilePath, adapter.WatchRoots()) {
		return nil, fmt.Errorf("session transcript path outside watch roots")
	}
	if _, err := os.Stat(cs.rec.FilePath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []protocol.ContentMessage{}, nil
		}
		return nil, err
	}
	fresh, err := adapter.ParseSessionFile(cs.rec.FilePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []protocol.ContentMessage{}, nil
		}
		return nil, err
	}
	msgs := fresh.Messages
	if beforeSeq > 0 {
		filtered := make([]protocol.ContentMessage, 0, len(msgs))
		for _, msg := range msgs {
			if msg.Seq < beforeSeq {
				filtered = append(filtered, msg)
			}
		}
		msgs = filtered
	}
	if limit > 0 && len(msgs) > limit {
		msgs = msgs[len(msgs)-limit:]
	}
	if len(msgs) == 0 {
		return []protocol.ContentMessage{}, nil
	}
	out := make([]protocol.ContentMessage, len(msgs))
	copy(out, msgs)
	return out, nil
}

func (m *Manager) SendPrompt(ctx context.Context, agentType, sessionID, text, permMode string) *protocol.RPCError {
	adapter, ok := m.adapters[agentType]
	if !ok {
		return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "adapter not enabled"}
	}
	key := m.runs.Key(agentType, sessionID)
	m.mu.RLock()
	cs, ok := m.sessions[key]
	m.mu.RUnlock()
	if !ok {
		return &protocol.RPCError{Code: protocol.ErrNotFound, Message: "session not found"}
	}
	if strings.TrimSpace(cs.rec.ProjectPath) == "" || !adapters.IsUnderAnyRoot(cs.rec.ProjectPath, m.cfg.AllowedRoots) {
		return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "session project path outside allowed_roots"}
	}
	if cs.rec.Status == "running" || m.isSessionRunning(agentType, sessionID) {
		return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session is currently running"}
	}
	if cs.mode == "local_tmux" && cs.paneID != "" && m.tmux != nil {
		matched, forbidden := m.verifyLiveTmuxPane(ctx, adapter, cs)
		if forbidden {
			m.clearStaleTmuxPane(key, cs.paneID)
			return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "tmux pane working directory outside allowed_roots"}
		}
		if matched {
			m.cancelGraceTimer(key)
			if err := m.tmux.SendPrompt(ctx, cs.paneID, text); err != nil {
				return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
			}
			return nil
		}
		// Pane exited CLI or no longer matches; fall back cleanly to managed execution.
		m.clearStaleTmuxPane(key, cs.paneID)
	}

	runCtx, ok := m.managedRunContext()
	if !ok {
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: "session watcher is shutting down"}
	}
	cmd, err := adapter.RunFollowUp(runCtx, cs.rec, text, adapters.PromptOptions{
		PermissionMode: permMode,
		Policy:         m.cfg.CLIPolicies[agentType],
	})
	if err != nil {
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	m.cancelGraceTimer(key)
	if rpcErr := m.startManagedRun(key, cmd, func(_ error) {
		if m.isStopping() || runCtx.Err() != nil {
			return
		}
		m.scanAll(runCtx, false)
	}); rpcErr != nil {
		return rpcErr
	}

	m.markSessionRunning(runCtx, key)
	return nil
}

func (m *Manager) markSessionRunning(ctx context.Context, key string) {
	var cs cachedSession
	var updated bool
	m.mu.Lock()
	if cur, ok := m.sessions[key]; ok && m.isSessionRunning(cur.rec.AgentType, cur.rec.SessionID) {
		cur.rec.Status = "running"
		m.sessions[key] = cur
		cs = cur
		updated = true
	}
	m.mu.Unlock()
	if updated {
		m.emitSessionUpdated(ctx, cs, nil)
	}
}

func (m *Manager) CreateSession(ctx context.Context, agentType, projectPath, text, permMode string) (*protocol.SessionSummary, *protocol.RPCError) {
	adapter, ok := m.adapters[agentType]
	if !ok {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "adapter not enabled"}
	}
	projectPath = strings.TrimSpace(projectPath)
	if projectPath == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "project_path is required"}
	}
	if !adapters.IsUnderAnyRoot(projectPath, m.cfg.AllowedRoots) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project path outside allowed_roots"}
	}

	runCtx, ok := m.managedRunContext()
	if !ok {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session watcher is shutting down"}
	}
	cmd, err := adapter.RunNewSession(runCtx, projectPath, text, adapters.PromptOptions{
		PermissionMode: permMode,
		Policy:         m.cfg.CLIPolicies[agentType],
	})
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}

	knownIDs := make(map[string]struct{})
	m.mu.RLock()
	for _, cs := range m.sessions {
		if cs.rec.AgentType == agentType {
			knownIDs[cs.rec.SessionID] = struct{}{}
		}
	}
	m.mu.RUnlock()

	pendingID := "pending-" + uuid.NewString()
	runKey := m.runs.Key(agentType, pendingID)
	pc := &pendingCreate{
		agentType:   agentType,
		projectPath: filepath.Clean(projectPath),
		pendingID:   pendingID,
		runKey:      runKey,
		createdAt:   time.Now(),
		knownIDs:    knownIDs,
	}
	m.registerPendingCreate(pc)

	if rpcErr := m.startManagedRun(runKey, cmd, func(_ error) {
		m.markPendingCreateExited(pc)
		if m.isStopping() || runCtx.Err() != nil {
			return
		}
		m.scanAll(runCtx, false)
	}); rpcErr != nil {
		m.removePendingCreate(pc)
		return nil, rpcErr
	}
	return &protocol.SessionSummary{
		MachineID:   m.cfg.MachineID,
		AgentType:   agentType,
		ProjectID:   projectID(projectPath),
		ProjectName: projectName(projectPath),
		ProjectPath: projectPath,
		IsGitRepo:   isGitRepo(projectPath),
		SessionID:   pendingID,
		Title:       adapters.TruncatePreview(text, 60),
		Status:      "running",
		ControlMode: "managed",
	}, nil
}

func (m *Manager) AbortSession(ctx context.Context, agentType, sessionID string) *protocol.RPCError {
	key := m.runs.Key(agentType, sessionID)
	if m.runs.IsRunning(key) {
		return m.runs.Abort(key)
	}
	if pendingKey := m.pendingRunKeyForSession(agentType, sessionID); pendingKey != "" && m.runs.IsRunning(pendingKey) {
		return m.runs.Abort(pendingKey)
	}
	m.mu.RLock()
	cs, ok := m.sessions[key]
	m.mu.RUnlock()
	if ok && cs.mode == "local_tmux" && cs.paneID != "" && m.tmux != nil {
		adapter := m.adapters[agentType]
		matched, _ := m.verifyLiveTmuxPane(ctx, adapter, cs)
		if !matched {
			m.clearStaleTmuxPane(key, cs.paneID)
			return &protocol.RPCError{Code: protocol.ErrNotFound, Message: "no running task to abort"}
		}
		if err := m.tmux.SendQuickKey(ctx, cs.paneID, "C-c"); err != nil {
			return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
		}
		return nil
	}
	return &protocol.RPCError{Code: protocol.ErrNotFound, Message: "no running task to abort"}
}

func samePath(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if ca == cb {
		return true
	}
	ra, errA := filepath.EvalSymlinks(ca)
	rb, errB := filepath.EvalSymlinks(cb)
	return errA == nil && errB == nil && filepath.Clean(ra) == filepath.Clean(rb)
}

func projectName(projectPath string) string {
	trimmed := strings.TrimSpace(projectPath)
	if trimmed == "" {
		return ""
	}
	return filepath.Base(filepath.Clean(trimmed))
}

func projectID(projectPath string) string {
	trimmed := strings.TrimSpace(projectPath)
	if trimmed == "" {
		return ""
	}
	return adapters.ProjectID(trimmed)
}

func isGitRepo(projectPath string) bool {
	trimmed := strings.TrimSpace(projectPath)
	if trimmed == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(trimmed, ".git"))
	return err == nil
}
