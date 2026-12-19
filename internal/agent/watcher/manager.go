package watcher

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/adapters"
	"github.com/66Ronghua99/Hydra/internal/agent/checkpoint"
	"github.com/66Ronghua99/Hydra/internal/agent/clidesc"
	"github.com/66Ronghua99/Hydra/internal/agent/client"
	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/files"
	"github.com/66Ronghua99/Hydra/internal/agent/presence"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/agent/store"
	"github.com/66Ronghua99/Hydra/internal/agent/tmux"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	"github.com/google/uuid"
)

const (
	fsDebounceInterval     = 250 * time.Millisecond
	fallbackScanInterval   = 5 * time.Second
	pendingCreateExitGrace = 2 * time.Minute

	maxPromptImages         = 4
	maxSingleImageBytes     = 2 << 20
	maxTotalImageBytes      = 6 << 20
	maxPromptFiles          = 10
	maxSingleFileEmbedBytes = files.DefaultContextEmbedBytes
	maxTotalFileEmbedBytes  = 256 << 10
)

// ContextFileResolver validates and prepares project files for prompt context injection.
type ContextFileResolver interface {
	ResolveContextFile(projectPath, relPath string, startLine, endLine int, maxEmbedBytes int) (*files.ContextFile, *protocol.RPCError)
}

var (
	_ client.SessionProvider = (*Manager)(nil)
	_ TmuxBridge             = (*tmux.Bridge)(nil)
)

// EventSink forwards real-time session events (session.updated, session.turn_completed,
// session.interaction_requested, session.interaction_resolved, session.live_update)
// to the Hub over the outbound tunnel.
type EventSink func(ctx context.Context, action string, payload any) error

// TmuxBridge abstracts local tmux inspection and bounded prompt/key injection
// (implemented by *tmux.Bridge).
type TmuxBridge interface {
	Available() bool
	ListPanes(ctx context.Context) ([]tmux.PaneInfo, error)
	SendPrompt(ctx context.Context, paneID, text string) error
	SendQuickKey(ctx context.Context, paneID, key string) error
	CaptureTail(ctx context.Context, paneID string, lines int) (string, error)
}

type cachedSession struct {
	rec                 adapters.SessionRecord
	rawAdapterStatus    string
	rawAdapterUpdatedAt int64
	paneID              string
	pane                *tmux.PaneInfo
	mode                string // "native" | "managed" | "local_tmux" | "local_readonly"
	hasUnread           bool
	isBot               bool
	effectiveAutomated  bool
	createdRemotely     bool
	evaluatedSeq        int64
	evaluatedHash       string
	contentHash         string
	pendingTurnEval     bool
}

type activeGrace struct {
	seq    int64
	hash   string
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

type staleRunningSuppression struct {
	untilUnix int64
	status    string // "idle" | "error"
}

type nativeSessionError struct {
	message           string
	occurredAt        int64
	baselineUpdatedAt int64
	baselineSeq       int64
	baselineUserSeq   int64
}

type pendingUserMessage struct {
	id            string
	markdown      string
	timestamp     int64
	createdAt     time.Time
	baseUserCount int
	expectedSeq   int64
	nonNative     bool
}

// Manager discovers CLI agent sessions, watches transcript roots, correlates local tmux panes,
// tracks server-aware unread/presence state, and coordinates native interactive & fallback runs.
type Manager struct {
	cfg         *config.Config
	state       *store.StateStore
	tmux        TmuxBridge
	runs        *adapters.RunManager
	adapters    map[string]adapters.AgentAdapter
	rt          *runtime.Manager
	files       ContextFileResolver
	policy      PromptPolicyChecker
	checkpoints *checkpoint.Manager
	emit        EventSink

	sampleDesktopIdle  func(ctx context.Context) (int64, bool)
	auditFn            func(action, status, detail string)
	nowFunc            func() time.Time
	botSessionLookup      func(agentType, sessionID string) bool
	internalPathLookup    func(projectPath string) bool
	botSessionResolver    func(agentType, sessionID string) (workDir, projectRoot string, ok bool)
	managedWorktreeDir    string
	extraManagedWorktrees []string
	debounceInterval   time.Duration
	fallbackInterval   time.Duration

	tmuxOpsMu     sync.Mutex
	tmuxBusy      map[string]bool
	sessionOpsMu  sync.Mutex
	sessionOpBusy map[string]bool

	scanInitOnce sync.Once
	scanSem      chan struct{}
	baselined    atomic.Bool
	baselineOnce sync.Once
	baselineDone chan struct{}

	mu                    sync.RWMutex
	sessions              map[string]cachedSession // key: agent:sessionID
	staleRunning          map[string]staleRunningSuppression
	nativeErrors          map[string]nativeSessionError
	childAutomated        map[string]bool      // key: agent:sessionID spawned under an active managed runtime turn
	recentRuntimePaths    map[string]time.Time // clean projectPath -> last time a native/managed session was running there
	pendingUserMsgs       map[string][]pendingUserMessage
	lastNativeTurnEndedAt map[string]int64 // key: agent:sessionID -> unix timestamp of last native turn completion

	pendingMu      sync.Mutex
	pendingCreates []*pendingCreate

	baseCtx    context.Context
	baseCancel context.CancelFunc

	lifeMu          sync.Mutex
	started         bool
	stopping        bool
	startCtx        context.Context
	bgIdleListeners []func(agentType, sessionID string)
	bgWG            sync.WaitGroup

	graceMu       sync.Mutex
	graceStopping bool
	graces        map[string]*activeGrace
	graceWG       sync.WaitGroup

	queueMu               sync.Mutex
	promptQueues          map[string]*sessionPromptQueue // key: agent:sessionID
	totalQueuedImageBytes int64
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
		if enabled[a.Name()] {
			amap[a.Name()] = a
		}
	}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &Manager{
		cfg:                cfg,
		state:              st,
		tmux:               tb,
		runs:               adapters.NewRunManager(),
		adapters:           amap,
		emit:               emit,
		sampleDesktopIdle:  presence.SampleDesktopIdleSec,
		debounceInterval:   fsDebounceInterval,
		fallbackInterval:   fallbackScanInterval,
		tmuxBusy:           make(map[string]bool),
		sessionOpBusy:      make(map[string]bool),
		scanSem:            make(chan struct{}, 1),
		baselineDone:       make(chan struct{}),
		sessions:           make(map[string]cachedSession),
		staleRunning:       make(map[string]staleRunningSuppression),
		nativeErrors:       make(map[string]nativeSessionError),
		childAutomated:     make(map[string]bool),
		recentRuntimePaths:    make(map[string]time.Time),
		pendingUserMsgs:       make(map[string][]pendingUserMessage),
		lastNativeTurnEndedAt: make(map[string]int64),
		baseCtx:               baseCtx,
		baseCancel:         baseCancel,
		graces:             make(map[string]*activeGrace),
		promptQueues:       make(map[string]*sessionPromptQueue),
	}
}

// SetRuntime attaches the native interactive runtime Manager to this watcher Manager.
func (m *Manager) SetRuntime(rt *runtime.Manager) {
	m.lifeMu.Lock()
	m.rt = rt
	m.lifeMu.Unlock()
	if rt != nil {
		rt.SetDefaultWatcherHooks(m.LookupSessionSeqWatermark, m.ScanSessionNow)
		rt.SetCheckAdapterStillRunning(m.IsAdapterBackgroundRunning)
	}
}

// AddBackgroundIdleListener registers a callback invoked whenever an adapter with
// out-of-band background execution (e.g. agy) transitions out of its background RUNNING state.
func (m *Manager) AddBackgroundIdleListener(fn func(agentType, sessionID string)) {
	if fn == nil {
		return
	}
	m.lifeMu.Lock()
	m.bgIdleListeners = append(m.bgIdleListeners, fn)
	m.lifeMu.Unlock()
}

func (m *Manager) isBackgroundRunningFreshLocked(key string, rawUpdatedAt, turnStartedAt int64) bool {
	if rawUpdatedAt == 0 {
		return true
	}
	baseline := turnStartedAt
	if baseline == 0 {
		baseline = m.lastNativeTurnEndedAt[key]
	}
	return baseline == 0 || rawUpdatedAt >= baseline-2
}

func (m *Manager) isBackgroundRunningFresh(key string, rawUpdatedAt, turnStartedAt int64) bool {
	m.mu.RLock()
	fresh := m.isBackgroundRunningFreshLocked(key, rawUpdatedAt, turnStartedAt)
	m.mu.RUnlock()
	return fresh
}

// IsAdapterBackgroundRunning reports whether agentType exposes out-of-band background
// run state (e.g. agy conversation_summaries.db CASCADE_RUN_STATUS_RUNNING) and the
// latest adapter scan shows the session is still freshly running on disk.
func (m *Manager) IsAdapterBackgroundRunning(agentType, sessionID string) bool {
	if m == nil || !clidesc.HasBackgroundRunState(agentType) {
		return false
	}
	var turnStartedAt int64
	if rt := m.runtimeMgr(); rt != nil {
		if ov, ok := rt.OverlaySummary(agentType, sessionID); ok {
			turnStartedAt = ov.LastTurnStartedAt
		}
	}
	key := m.runs.Key(agentType, sessionID)
	m.mu.RLock()
	cs, ok := m.sessions[key]
	if !ok || cs.rawAdapterStatus != "running" {
		m.mu.RUnlock()
		return false
	}
	fresh := m.isBackgroundRunningFreshLocked(key, cs.rawAdapterUpdatedAt, turnStartedAt)
	m.mu.RUnlock()
	return fresh
}

func (m *Manager) onAdapterBackgroundIdle(ctx context.Context, agentType, sessionID string) {
	if rt := m.runtimeMgr(); rt != nil {
		rt.FinishBackgroundWakeup(agentType, sessionID)
	}
	m.lifeMu.Lock()
	listeners := make([]func(string, string), len(m.bgIdleListeners))
	copy(listeners, m.bgIdleListeners)
	m.lifeMu.Unlock()
	for _, fn := range listeners {
		fn(agentType, sessionID)
	}

	key := m.runs.Key(agentType, sessionID)
	shouldDispatch := false
	m.queueMu.Lock()
	if q := m.promptQueues[key]; q != nil && q.waitingBackgroundIdle {
		q.waitingBackgroundIdle = false
		if !q.paused && !q.draining && len(q.items) > 0 {
			shouldDispatch = true
		}
	}
	m.queueMu.Unlock()
	if shouldDispatch && !m.isStopping() {
		rt := m.runtimeMgr()
		if rt == nil || !rt.IsSessionBusy(agentType, sessionID) {
			m.tryStartFIFOOrTargetDispatch(agentType, sessionID, "")
		}
	}
	_ = ctx
}

// SetBotSessionLookup attaches a predicate identifying autonomous Task Hub / Coworker Bot sessions.
// Bot sessions are always treated as automated so they stay out of the human Inbox.
func (m *Manager) SetBotSessionLookup(fn func(agentType, sessionID string) bool) {
	m.lifeMu.Lock()
	m.botSessionLookup = fn
	m.lifeMu.Unlock()
}

// SetInternalPathLookup attaches a predicate identifying internal Hydra workspace directories
// (such as Coworker draft/scratch/worktree directories) whose sessions should always be treated
// as automated/bot sessions out of the human Inbox & Projects list.
func (m *Manager) SetInternalPathLookup(fn func(projectPath string) bool) {
	m.lifeMu.Lock()
	m.internalPathLookup = fn
	m.lifeMu.Unlock()
}

// SetBotSessionResolver attaches the managed worktree directory and Bot session metadata resolver
// so watcher can safely inspect live/historical Bot sessions in managed worktrees while still
// enforcing allowed_roots on each Bot's owning project root.
func (m *Manager) SetBotSessionResolver(worktreeDir string, fn func(agentType, sessionID string) (workDir, projectRoot string, ok bool)) {
	cleaned := strings.TrimSpace(worktreeDir)
	if cleaned != "" {
		cleaned = filepath.Clean(cleaned)
		if eval, err := filepath.EvalSymlinks(cleaned); err == nil {
			cleaned = filepath.Clean(eval)
		}
	}
	m.lifeMu.Lock()
	m.managedWorktreeDir = cleaned
	m.botSessionResolver = fn
	m.lifeMu.Unlock()
}

func (m *Manager) isBotSession(agentType, sessionID string) bool {
	m.lifeMu.Lock()
	fn := m.botSessionLookup
	resolver := m.botSessionResolver
	m.lifeMu.Unlock()
	if fn != nil && fn(agentType, sessionID) {
		return true
	}
	if resolver != nil {
		_, _, ok := resolver(agentType, sessionID)
		return ok
	}
	return false
}

func (m *Manager) isBotOrInternalSession(agentType, sessionID, projectPath string) bool {
	if m.isBotSession(agentType, sessionID) {
		return true
	}
	if strings.TrimSpace(projectPath) == "" {
		return false
	}
	m.lifeMu.Lock()
	pathFn := m.internalPathLookup
	m.lifeMu.Unlock()
	return pathFn != nil && pathFn(projectPath)
}

// AddManagedWorktreeDirs registers additional managed worktree/scratch base directories
// (such as Coworker Workroom worktrees and scratch roots) for authorized Bot/Workroom session discovery.
func (m *Manager) AddManagedWorktreeDirs(dirs ...string) {
	m.lifeMu.Lock()
	defer m.lifeMu.Unlock()
	for _, dir := range dirs {
		cleaned := strings.TrimSpace(dir)
		if cleaned == "" {
			continue
		}
		cleaned = filepath.Clean(cleaned)
		if eval, err := filepath.EvalSymlinks(cleaned); err == nil {
			cleaned = filepath.Clean(eval)
		}
		dup := cleaned == m.managedWorktreeDir
		for _, existing := range m.extraManagedWorktrees {
			if existing == cleaned {
				dup = true
				break
			}
		}
		if !dup {
			m.extraManagedWorktrees = append(m.extraManagedWorktrees, cleaned)
		}
	}
}

func (m *Manager) managedWorktreeDirsLocked() []string {
	dirs := make([]string, 0, 1+len(m.extraManagedWorktrees))
	if m.managedWorktreeDir != "" {
		dirs = append(dirs, m.managedWorktreeDir)
	}
	dirs = append(dirs, m.extraManagedWorktrees...)
	return dirs
}

func (m *Manager) resolveAuthorizedBotSession(agentType, sessionID, sessionPath string) (string, bool) {
	m.lifeMu.Lock()
	resolver := m.botSessionResolver
	wtDirs := m.managedWorktreeDirsLocked()
	m.lifeMu.Unlock()
	if resolver == nil {
		return "", false
	}
	workDir, projectRoot, ok := resolver(agentType, sessionID)
	if !ok {
		return "", false
	}
	workDir = strings.TrimSpace(workDir)
	projectRoot = strings.TrimSpace(projectRoot)
	if projectRoot != "" && !adapters.IsProjectPathAllowed(projectRoot, m.cfg.AllowedRoots) {
		return "", false
	}
	effectiveDir := workDir
	if effectiveDir == "" {
		effectiveDir = projectRoot
	}
	if effectiveDir == "" {
		return "", false
	}
	// Defense-in-depth: even when projectRoot is allowed, effectiveDir must live under
	// allowed_roots, os.TempDir(), or a managed worktree directory (with symlink + separator checks).
	validWorkRoots := make([]string, 0, len(m.cfg.AllowedRoots)+1)
	validWorkRoots = append(validWorkRoots, m.cfg.AllowedRoots...)
	if tmpDir := strings.TrimSpace(os.TempDir()); tmpDir != "" {
		validWorkRoots = append(validWorkRoots, tmpDir)
	}
	inManagedWT := false
	for _, wtDir := range wtDirs {
		if wtDir != "" && adapters.IsManagedWorktreePath(effectiveDir, wtDir) {
			inManagedWT = true
			break
		}
	}
	if !adapters.IsProjectPathAllowed(effectiveDir, validWorkRoots) && !inManagedWT {
		return "", false
	}
	sp := strings.TrimSpace(sessionPath)
	if sp != "" && !samePath(sp, effectiveDir) && !adapters.IsProjectPathAllowed(sp, m.cfg.AllowedRoots) {
		return "", false
	}
	return effectiveDir, true
}

func (m *Manager) isSessionPathAllowed(agentType, sessionID, sessionPath string) bool {
	if strings.TrimSpace(sessionPath) != "" && adapters.IsProjectPathAllowed(sessionPath, m.cfg.AllowedRoots) {
		return true
	}
	_, ok := m.resolveAuthorizedBotSession(agentType, sessionID, sessionPath)
	return ok
}

func (m *Manager) isChildAutomated(key string) bool {
	m.mu.RLock()
	v := m.childAutomated[key]
	m.mu.RUnlock()
	return v
}

const childAutomatedGraceWindow = 15 * time.Second

func (m *Manager) collectActiveRuntimePaths() []string {
	now := m.now()
	activeSet := make(map[string]struct{})
	addPath := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		activeSet[filepath.Clean(p)] = struct{}{}
	}
	if rt := m.runtimeMgr(); rt != nil {
		for _, p := range rt.RunningProjectPaths() {
			addPath(p)
		}
	}
	type sessRef struct {
		agentType   string
		sessionID   string
		projectPath string
	}
	m.mu.RLock()
	refs := make([]sessRef, 0, len(m.sessions))
	for _, cs := range m.sessions {
		if cs.rec.ProjectPath != "" {
			refs = append(refs, sessRef{
				agentType:   cs.rec.AgentType,
				sessionID:   cs.rec.SessionID,
				projectPath: cs.rec.ProjectPath,
			})
		}
	}
	m.mu.RUnlock()
	for _, ref := range refs {
		if m.isSessionRunning(ref.agentType, ref.sessionID) {
			addPath(ref.projectPath)
		}
	}
	m.mu.Lock()
	for p := range activeSet {
		m.recentRuntimePaths[p] = now
	}
	for p, ts := range m.recentRuntimePaths {
		if now.Sub(ts) <= childAutomatedGraceWindow {
			activeSet[p] = struct{}{}
		} else {
			delete(m.recentRuntimePaths, p)
		}
	}
	m.mu.Unlock()
	if len(activeSet) == 0 {
		return nil
	}
	out := make([]string, 0, len(activeSet))
	for p := range activeSet {
		out = append(out, p)
	}
	return out
}

func matchesAnyActiveRuntimePath(activePaths []string, candidate string) bool {
	if len(activePaths) == 0 || strings.TrimSpace(candidate) == "" {
		return false
	}
	for _, ap := range activePaths {
		if sameOrSubPath(ap, candidate) {
			return true
		}
	}
	return false
}

// SetFileResolver attaches the read-only ContextFileResolver used to validate project file attachments.
func (m *Manager) SetFileResolver(r ContextFileResolver) {
	m.lifeMu.Lock()
	m.files = r
	m.lifeMu.Unlock()
}

func (m *Manager) fileResolver() ContextFileResolver {
	m.lifeMu.Lock()
	r := m.files
	m.lifeMu.Unlock()
	return r
}

func (m *Manager) runtimeMgr() *runtime.Manager {
	m.lifeMu.Lock()
	rt := m.rt
	m.lifeMu.Unlock()
	return rt
}

// LookupSessionMeta returns the project name and title for a cached session.
func (m *Manager) LookupSessionMeta(agentType, sessionID string) (string, string) {
	key := m.runs.Key(agentType, sessionID)
	m.mu.RLock()
	cs, ok := m.sessions[key]
	m.mu.RUnlock()
	if !ok {
		return "", ""
	}
	return projectName(cs.rec.ProjectPath), cs.rec.Title
}

// LookupSessionAppDataDir returns any isolated CLI app-data directory associated with a session
// (e.g. Orca's ~/Library/Application Support/orca/agy-sessions/<hash>), or "" for the default dir.
func (m *Manager) LookupSessionAppDataDir(agentType, sessionID string) string {
	key := m.runs.Key(agentType, sessionID)
	m.mu.RLock()
	cs, ok := m.sessions[key]
	m.mu.RUnlock()
	if !ok {
		return ""
	}
	return cs.rec.AppDataDir
}

// LookupSessionSeqWatermark returns the latest persisted assistant and user display sequence
// watermarks known to watcher for (agentType, sessionID), including any rebind history prefix offset.
// Used by runtime.Manager to lock turnBaseSeq when a native turn starts and to verify whether
// partial output landed on disk when a turn ends.
func (m *Manager) LookupSessionSeqWatermark(agentType, sessionID string) (assistantSeq int64, userSeq int64) {
	key := m.runs.Key(agentType, sessionID)
	m.mu.RLock()
	cs, ok := m.sessions[key]
	m.mu.RUnlock()

	var prefixLen, prefixAssistantSeq, prefixUserSeq int64
	var st *store.SessionState
	if m.state != nil {
		if s, err := m.state.Get(agentType, sessionID); err == nil && s != nil {
			st = s
			if s.HistoryPrefixJSON != "" {
				prefix := parseHistoryPrefix(s.HistoryPrefixJSON)
				prefixLen = int64(len(prefix))
				for i, msg := range prefix {
					seq := msg.Seq
					if seq <= 0 {
						seq = int64(i + 1)
					}
					switch msg.Role {
					case "assistant":
						if seq > prefixAssistantSeq {
							prefixAssistantSeq = seq
						}
					case "user":
						if seq > prefixUserSeq {
							prefixUserSeq = seq
						}
					}
				}
			}
		}
	}

	addPrefix := false
	if ok {
		assistantSeq = cs.rec.LatestAssistantSeq
		userSeq = cs.rec.LatestUserSeq
		// Synthetic cached sessions (FilePath == "") already store watermarks in
		// display-seq space from HistoryPrefixJSON; only disk-backed records hold
		// raw disk seqs that require adding prefixLen.
		if strings.TrimSpace(cs.rec.FilePath) != "" {
			addPrefix = true
		}
	} else if st != nil {
		assistantSeq = st.LastContentSeq
		userSeq = st.LastUserSeq
		addPrefix = true
	}
	if addPrefix && prefixLen > 0 {
		if assistantSeq > 0 {
			assistantSeq += prefixLen
		} else {
			assistantSeq = prefixAssistantSeq
		}
		if userSeq > 0 {
			userSeq += prefixLen
		} else {
			userSeq = prefixUserSeq
		}
	}
	return assistantSeq, userSeq
}

// ScanSessionNow performs a targeted, single-session transcript rescan bounded to 1 second
// so turn-end projection handoff observes fresh disk watermarks before releasing activeTurn.
func (m *Manager) ScanSessionNow(ctx context.Context, agentType, sessionID string) {
	if m.isStopping() {
		return
	}
	adapter, ok := m.adapters[agentType]
	if !ok || adapter == nil {
		return
	}
	if ctx == nil {
		ctx = m.baseCtx
		if ctx == nil {
			ctx = context.Background()
		}
	}
	scanCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if scanCtx.Err() != nil {
		return
	}

	key := m.runs.Key(agentType, sessionID)
	m.mu.RLock()
	cs, hasCached := m.sessions[key]
	m.mu.RUnlock()

	if hasCached && !clidesc.HasBackgroundRunState(agentType) && strings.TrimSpace(cs.rec.FilePath) != "" && adapters.IsUnderAnyRoot(cs.rec.FilePath, adapter.WatchRoots()) {
		rec, err := adapter.ParseSessionFile(cs.rec.FilePath)
		if err == nil && rec != nil {
			m.mu.Lock()
			if cur, exists := m.sessions[key]; exists {
				if rec.LatestAssistantSeq > cur.rec.LatestAssistantSeq {
					cur.rec.LatestAssistantSeq = rec.LatestAssistantSeq
				}
				if rec.LatestUserSeq > cur.rec.LatestUserSeq {
					cur.rec.LatestUserSeq = rec.LatestUserSeq
				}
				if rec.LatestAssistantMarkdown != "" {
					cur.rec.LatestAssistantMarkdown = rec.LatestAssistantMarkdown
				}
				if rec.UpdatedAt > cur.rec.UpdatedAt {
					cur.rec.UpdatedAt = rec.UpdatedAt
				}
				if rec.Title != "" && cur.rec.Title == "" {
					cur.rec.Title = rec.Title
				}
				m.sessions[key] = cur
			}
			m.mu.Unlock()
		}
		return
	}

	// Fallback for newly created sessions not yet cached or adapters with out-of-band
	// background run state (e.g. agy conversation_summaries.db): bounded single-adapter discover.
	discoverRoots := append([]string(nil), m.cfg.AllowedRoots...)
	m.lifeMu.Lock()
	wtDirs := m.managedWorktreeDirsLocked()
	m.lifeMu.Unlock()
	discoverCtx := adapters.WithManagedWorktreeDirs(scanCtx, wtDirs)
	recs, err := adapter.Discover(discoverCtx, discoverRoots)
	if err != nil {
		return
	}
	var best adapters.SessionRecord
	found := false
	for _, rec := range recs {
		if rec.SessionID != sessionID {
			continue
		}
		if !m.isSessionPathAllowed(rec.AgentType, rec.SessionID, rec.ProjectPath) {
			continue
		}
		if !found || preferDiscoveredRecord(rec, best) {
			best = rec
			found = true
		}
	}
	if !found {
		return
	}
	rec := best
	bgSettled := false
	m.mu.Lock()
	if cur, exists := m.sessions[key]; exists {
		prevRawStatus := cur.rawAdapterStatus
		wasSynthetic := strings.TrimSpace(cur.rec.FilePath) == ""
		if rec.FilePath != "" {
			cur.rec.FilePath = rec.FilePath
		}
		cur.rawAdapterStatus = rec.Status
		cur.rawAdapterUpdatedAt = rec.UpdatedAt
		if clidesc.HasBackgroundRunState(agentType) && prevRawStatus == "running" && rec.Status != "running" {
			bgSettled = true
		}
		if wasSynthetic && strings.TrimSpace(rec.FilePath) != "" {
			cur.rec.LatestAssistantSeq = rec.LatestAssistantSeq
			cur.rec.LatestUserSeq = rec.LatestUserSeq
		} else {
			if rec.LatestAssistantSeq > cur.rec.LatestAssistantSeq {
				cur.rec.LatestAssistantSeq = rec.LatestAssistantSeq
			}
			if rec.LatestUserSeq > cur.rec.LatestUserSeq {
				cur.rec.LatestUserSeq = rec.LatestUserSeq
			}
		}
		if rec.LatestAssistantMarkdown != "" {
			cur.rec.LatestAssistantMarkdown = rec.LatestAssistantMarkdown
		}
		if rec.UpdatedAt > cur.rec.UpdatedAt {
			cur.rec.UpdatedAt = rec.UpdatedAt
		}
		m.sessions[key] = cur
	} else {
		m.sessions[key] = cachedSession{
			rec:                 rec,
			rawAdapterStatus:    rec.Status,
			rawAdapterUpdatedAt: rec.UpdatedAt,
			mode:                "native",
		}
	}
	m.mu.Unlock()
	if bgSettled {
		m.onAdapterBackgroundIdle(ctx, agentType, sessionID)
	}
}

func (m *Manager) suppressStaleRunningLocked(key string, updatedAt int64, status string) {
	if m.staleRunning == nil {
		m.staleRunning = make(map[string]staleRunningSuppression)
	}
	until := m.now().Unix()
	if updatedAt > until {
		until = updatedAt
	}
	if status == "" {
		status = "idle"
	}
	m.staleRunning[key] = staleRunningSuppression{
		untilUnix: until,
		status:    status,
	}
}

func (m *Manager) clearStaleRunning(key string) {
	m.mu.Lock()
	delete(m.staleRunning, key)
	m.mu.Unlock()
}

// ClearNativeTurnError clears any cached in-memory turn error for a session after a clean completion or retry.
func (m *Manager) ClearNativeTurnError(agentType, sessionID string) {
	key := m.runs.Key(agentType, sessionID)
	m.mu.Lock()
	delete(m.nativeErrors, key)
	m.mu.Unlock()
}

func effectiveErrorTimestamp(lastErrorAt, updatedAt int64) int64 {
	if lastErrorAt > 0 {
		return lastErrorAt
	}
	if updatedAt > 0 {
		return updatedAt
	}
	return 0
}

func isErrorDismissed(lastErrorAt, updatedAt, dismissedErrorAt int64) bool {
	if dismissedErrorAt <= 0 {
		return false
	}
	return effectiveErrorTimestamp(lastErrorAt, updatedAt) <= dismissedErrorAt
}

func (m *Manager) hasNativeError(key string) bool {
	m.mu.RLock()
	_, ok := m.nativeErrors[key]
	m.mu.RUnlock()
	return ok
}

// DismissSessionError persists a per-session error dismissal watermark, clears
// runtime and watcher in-memory error state (without interrupting running or
// waiting_input sessions), and immediately emits session.updated.
func (m *Manager) DismissSessionError(ctx context.Context, agentType, sessionID string) error {
	if m.state == nil {
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: "state store not configured"}
	}
	key := m.runs.Key(agentType, sessionID)
	nowUnix := m.now().Unix()

	dismissedAt := nowUnix
	rtBusy := false
	if rt := m.runtimeMgr(); rt != nil {
		if ov, ok := rt.OverlaySummary(agentType, sessionID); ok {
			if ov.Status == "running" || ov.Status == "waiting_input" || ov.PendingInteractionCount > 0 {
				rtBusy = true
			} else if ov.LastErrorAt > dismissedAt {
				dismissedAt = ov.LastErrorAt
			}
		}
	}

	m.mu.RLock()
	cur, hasCur := m.sessions[key]
	ne, hasNE := m.nativeErrors[key]
	m.mu.RUnlock()

	if rtBusy || m.isSessionRunning(agentType, sessionID) ||
		(hasCur && (cur.rec.Status == "running" || cur.rec.Status == "waiting_input")) {
		m.NotifySessionStateChanged(ctx, agentType, sessionID)
		return nil
	}

	if hasCur {
		if cur.rec.Status == "error" {
			if errAt := effectiveErrorTimestamp(cur.rec.LastErrorAt, cur.rec.UpdatedAt); errAt > dismissedAt {
				dismissedAt = errAt
			}
		} else if cur.rec.LastErrorAt > dismissedAt {
			dismissedAt = cur.rec.LastErrorAt
		}
	}
	if hasNE && ne.occurredAt > dismissedAt {
		dismissedAt = ne.occurredAt
	}

	if err := m.state.DismissError(agentType, sessionID, dismissedAt); err != nil {
		return err
	}

	if rt := m.runtimeMgr(); rt != nil {
		if clearedErrAt, _ := rt.ClearSessionError(ctx, agentType, sessionID); clearedErrAt > dismissedAt {
			dismissedAt = clearedErrAt
			if err := m.state.DismissError(agentType, sessionID, dismissedAt); err != nil {
				return err
			}
		}
	}

	m.mu.Lock()
	if curNE, ok := m.nativeErrors[key]; ok && curNE.occurredAt <= dismissedAt {
		delete(m.nativeErrors, key)
	}
	if sup, ok := m.staleRunning[key]; ok && sup.status == "error" {
		sup.status = "idle"
		m.staleRunning[key] = sup
	}
	if latest, ok := m.sessions[key]; ok && latest.rec.Status == "error" {
		if isErrorDismissed(latest.rec.LastErrorAt, latest.rec.UpdatedAt, dismissedAt) {
			latest.rec.Status = "idle"
			latest.rec.LastError = ""
			latest.rec.LastErrorAt = 0
			m.sessions[key] = latest
		}
	}
	m.mu.Unlock()

	m.NotifySessionStateChanged(ctx, agentType, sessionID)
	return nil
}

// MarkNativeTurnFailed resets a cached session's status to "error" and records its sanitized
// ephemeral diagnostic error when a native turn/process fails before disk reflects completion.
func (m *Manager) MarkNativeTurnFailed(ctx context.Context, agentType, sessionID, errMsg string) {
	key := m.runs.Key(agentType, sessionID)
	cleanErr := protocol.SanitizeErrorSummary(errMsg)
	if cleanErr == "" {
		cleanErr = "Agent turn failed"
	}
	nowUnix := m.now().Unix()
	var emitCS cachedSession
	var found bool
	m.mu.Lock()
	var updatedAt, baseSeq, baseUserSeq int64
	if cur, ok := m.sessions[key]; ok {
		updatedAt = cur.rec.UpdatedAt
		baseSeq = cur.rec.LatestAssistantSeq
		baseUserSeq = cur.rec.LatestUserSeq
		cur.rec.Status = "error"
		cur.rec.LastError = cleanErr
		cur.rec.LastErrorAt = nowUnix
		m.sessions[key] = cur
		emitCS = cur
		found = true
	}
	baselineUpdatedAt := nowUnix
	if updatedAt > baselineUpdatedAt {
		baselineUpdatedAt = updatedAt
	}
	if m.nativeErrors == nil {
		m.nativeErrors = make(map[string]nativeSessionError)
	}
	m.nativeErrors[key] = nativeSessionError{
		message:           cleanErr,
		occurredAt:        nowUnix,
		baselineUpdatedAt: baselineUpdatedAt,
		baselineSeq:       baseSeq,
		baselineUserSeq:   baseUserSeq,
	}
	m.suppressStaleRunningLocked(key, updatedAt, "error")
	m.mu.Unlock()
	if found {
		m.emitSessionUpdated(ctx, emitCS, nil)
	}
}

func (m *Manager) applyNativeErrorLocked(key string, rec *adapters.SessionRecord) bool {
	ne, hasErr := m.nativeErrors[key]
	if !hasErr {
		return false
	}
	if rec.Status == "running" {
		delete(m.nativeErrors, key)
		return false
	}
	baselineUpdatedAt := ne.baselineUpdatedAt
	if baselineUpdatedAt == 0 {
		baselineUpdatedAt = ne.occurredAt
	}
	if rec.UpdatedAt <= baselineUpdatedAt {
		if rec.LatestAssistantSeq > ne.baselineSeq {
			ne.baselineSeq = rec.LatestAssistantSeq
		}
		if rec.LatestUserSeq > ne.baselineUserSeq {
			ne.baselineUserSeq = rec.LatestUserSeq
		}
		m.nativeErrors[key] = ne
	} else if rec.LatestAssistantSeq > ne.baselineSeq || rec.LatestUserSeq > ne.baselineUserSeq {
		delete(m.nativeErrors, key)
		return false
	}
	rec.Status = "error"
	if rec.LastError == "" {
		rec.LastError = ne.message
		rec.LastErrorAt = ne.occurredAt
	}
	return true
}

// TriggerScan runs a non-baseline discovery scan (e.g. immediately after a native turn completes).
func (m *Manager) TriggerScan(ctx context.Context) {
	if m.isStopping() {
		return
	}
	if ctx == nil {
		ctx = m.baseCtx
		if ctx == nil {
			ctx = context.Background()
		}
	}
	if ctx.Err() != nil {
		return
	}
	m.scanAll(ctx, false)
}

func (m *Manager) tryAcquireSessionOp(key string) bool {
	m.sessionOpsMu.Lock()
	defer m.sessionOpsMu.Unlock()
	if m.sessionOpBusy == nil {
		m.sessionOpBusy = make(map[string]bool)
	}
	if m.sessionOpBusy[key] {
		return false
	}
	m.sessionOpBusy[key] = true
	return true
}

func (m *Manager) releaseSessionOp(key string) {
	m.sessionOpsMu.Lock()
	delete(m.sessionOpBusy, key)
	m.sessionOpsMu.Unlock()
}

func (m *Manager) tryAcquireTmuxOp(key string) bool {
	m.tmuxOpsMu.Lock()
	defer m.tmuxOpsMu.Unlock()
	if m.tmuxBusy == nil {
		m.tmuxBusy = make(map[string]bool)
	}
	if m.tmuxBusy[key] {
		return false
	}
	m.tmuxBusy[key] = true
	return true
}

func (m *Manager) releaseTmuxOp(key string) {
	m.tmuxOpsMu.Lock()
	delete(m.tmuxBusy, key)
	m.tmuxOpsMu.Unlock()
}

// SetAuditFunc registers an optional audit logger (e.g. ControlGuard.RecordAudit)
// for recording managed tmux lifecycle events (reap, LRU eviction, manual close).
func (m *Manager) SetAuditFunc(fn func(action, status, detail string)) {
	m.lifeMu.Lock()
	m.auditFn = fn
	m.lifeMu.Unlock()
}

func (m *Manager) recordAudit(action, status, detail string) {
	m.lifeMu.Lock()
	fn := m.auditFn
	m.lifeMu.Unlock()
	if fn != nil {
		fn(action, status, detail)
	}
}

func (m *Manager) now() time.Time {
	if m.nowFunc != nil {
		return m.nowFunc()
	}
	return time.Now()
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
		m.clearAllPromptQueues()
		m.stopAllGraceTimers()
		// Abort all managed runs gracefully via -pgid (SIGINT -> SIGTERM -> SIGKILL)
		// BEFORE cancelling m.baseCtx so exec.CommandContext does not preempt with SIGKILL.
		m.runs.AbortAll()
		m.baseCancel()
		m.graceWG.Wait()
		m.bgWG.Wait()
	}()

	return m.runWatchLoop(runCtx, m.debounceInterval, func(scanCtx context.Context, baseline bool) {
		if baseline {
			m.scanAllOrBaseline(scanCtx)
		} else {
			m.scanAll(scanCtx, false)
		}
	})
}

func (m *Manager) ensureScanInit() {
	m.scanInitOnce.Do(func() {
		if m.scanSem == nil {
			m.scanSem = make(chan struct{}, 1)
		}
		if m.baselineDone == nil {
			m.baselineDone = make(chan struct{})
		}
	})
}

func (m *Manager) acquireScanLock(ctx context.Context) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return false
	}
	m.ensureScanInit()
	select {
	case m.scanSem <- struct{}{}:
		if ctx.Err() != nil {
			<-m.scanSem
			return false
		}
		return true
	case <-ctx.Done():
		return false
	}
}

func (m *Manager) releaseScanLock() {
	<-m.scanSem
}

func (m *Manager) isBaselined() bool {
	return m.baselined.Load()
}

func (m *Manager) markBaselined() {
	m.ensureScanInit()
	m.baselined.Store(true)
	m.baselineOnce.Do(func() {
		close(m.baselineDone)
	})
}

func (m *Manager) ensureBaseline(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.isBaselined() {
		return nil
	}
	m.ensureScanInit()
	select {
	case <-m.baselineDone:
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	case m.scanSem <- struct{}{}:
		defer m.releaseScanLock()
		if err := ctx.Err(); err != nil {
			return err
		}
		if m.isBaselined() {
			return nil
		}
		m.scanAllLocked(ctx, true)
		if err := ctx.Err(); err != nil {
			return err
		}
		m.markBaselined()
		return nil
	}
}

func (m *Manager) scanAllOrBaseline(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !m.acquireScanLock(ctx) {
		return
	}
	defer m.releaseScanLock()
	initial := !m.isBaselined()
	m.scanAllLocked(ctx, initial)
	if initial && ctx.Err() == nil {
		m.markBaselined()
	}
}

func preferDiscoveredRecord(candidate, existing adapters.SessionRecord) bool {
	if candidate.IsAutomated != existing.IsAutomated {
		return !candidate.IsAutomated
	}
	candPrimary := strings.TrimSpace(candidate.AppDataDir) == ""
	existPrimary := strings.TrimSpace(existing.AppDataDir) == ""
	if candPrimary != existPrimary {
		return candPrimary
	}
	if candidate.UpdatedAt != existing.UpdatedAt {
		return candidate.UpdatedAt > existing.UpdatedAt
	}
	if candidate.LatestAssistantSeq != existing.LatestAssistantSeq {
		return candidate.LatestAssistantSeq > existing.LatestAssistantSeq
	}
	if candidate.LatestUserSeq != existing.LatestUserSeq {
		return candidate.LatestUserSeq > existing.LatestUserSeq
	}
	candHasPath := strings.TrimSpace(candidate.FilePath) != ""
	existHasPath := strings.TrimSpace(existing.FilePath) != ""
	if candHasPath != existHasPath {
		return candHasPath
	}
	return candidate.FilePath < existing.FilePath
}

func (m *Manager) dedupeDiscoveredRecords(recs []adapters.SessionRecord) []adapters.SessionRecord {
	if len(recs) <= 1 {
		return recs
	}
	indexByKey := make(map[string]int, len(recs))
	out := make([]adapters.SessionRecord, 0, len(recs))
	for _, rec := range recs {
		key := m.runs.Key(rec.AgentType, rec.SessionID)
		if idx, exists := indexByKey[key]; exists {
			if preferDiscoveredRecord(rec, out[idx]) {
				out[idx] = rec
			}
			continue
		}
		indexByKey[key] = len(out)
		out = append(out, rec)
	}
	return out
}

func (m *Manager) scanAll(ctx context.Context, initialBaseline bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !m.acquireScanLock(ctx) {
		return
	}
	defer m.releaseScanLock()
	m.scanAllLocked(ctx, initialBaseline)
	if initialBaseline && ctx.Err() == nil {
		m.markBaselined()
	}
}

func (m *Manager) scanAllLocked(ctx context.Context, initialBaseline bool) {

	var panes []tmux.PaneInfo
	if m.tmux != nil {
		panes, _ = m.tmux.ListPanes(ctx)
	}

	seen := make(map[string]struct{})
	succeededAdapters := make(map[string]bool, len(m.adapters))
	activeRuntimePaths := m.collectActiveRuntimePaths()

	discoverRoots := append([]string(nil), m.cfg.AllowedRoots...)
	m.lifeMu.Lock()
	wtDirs := m.managedWorktreeDirsLocked()
	m.lifeMu.Unlock()
	discoverCtx := adapters.WithManagedWorktreeDirs(ctx, wtDirs)

	for _, a := range m.adapters {
		if ctx.Err() != nil {
			return
		}
		recs, err := a.Discover(discoverCtx, discoverRoots)
		if err != nil {
			continue
		}
		succeededAdapters[a.Name()] = true

		type preparedRec struct {
			rec                  adapters.SessionRecord
			rawAdapterStatus     string
			rawAdapterUpdatedAt  int64
			key                  string
			hadPrevBefore        bool
			hasOverlay           bool
			hasLiveError         bool
			isRunning            bool
			isBot                bool
			everRemote           bool
			createdRemotely      bool
			nativeTakeoverPaneID string
			effectiveAutomated   bool
		}

		// Deduplicate allowed records per (agentType, sessionID) before mutating state.db
		// or emitting events so colliding files from any adapter cannot thrash unread cursors.
		allowedRecs := make([]adapters.SessionRecord, 0, len(recs))
		for _, rec := range recs {
			if ctx.Err() != nil {
				return
			}
			if !m.isSessionPathAllowed(rec.AgentType, rec.SessionID, rec.ProjectPath) {
				continue
			}
			allowedRecs = append(allowedRecs, rec)
		}
		dedupedRecs := m.dedupeDiscoveredRecords(allowedRecs)

		prepared := make([]preparedRec, 0, len(dedupedRecs))
		for _, rec := range dedupedRecs {
			if ctx.Err() != nil {
				return
			}
			rawAdapterStatus := rec.Status
			rawAdapterUpdatedAt := rec.UpdatedAt
			key := m.runs.Key(rec.AgentType, rec.SessionID)
			seen[key] = struct{}{}

			m.mu.RLock()
			_, hadPrevBefore := m.sessions[key]
			wasChildAuto := m.childAutomated[key]
			m.mu.RUnlock()

			if !initialBaseline && !hadPrevBefore && rec.AppDataDir == "" {
				if matched := m.correlatePendingCreate(rec); matched {
					if m.state != nil {
						_ = m.state.MarkCreatedRemotely(rec.AgentType, rec.SessionID)
					}
				}
			}

			var everRemote, createdRemotely bool
			var takeoverPaneID string
			var dismissedErrorAt int64
			if m.state != nil {
				if existingSt, getErr := m.state.Get(rec.AgentType, rec.SessionID); getErr == nil && existingSt != nil {
					everRemote = existingSt.EverRemote
					createdRemotely = existingSt.CreatedRemotely
					takeoverPaneID = existingSt.NativeTakeoverPaneID
					dismissedErrorAt = existingSt.DismissedErrorAt
				}
			}
			if rec.Status == "error" && isErrorDismissed(rec.LastErrorAt, rec.UpdatedAt, dismissedErrorAt) {
				rec.Status = "idle"
				rec.LastError = ""
				rec.LastErrorAt = 0
			}
			isBot := m.isBotOrInternalSession(rec.AgentType, rec.SessionID, rec.ProjectPath)
			effectiveAutomated := (rec.IsAutomated || wasChildAuto) && !everRemote
			var ov runtime.SessionOverlay
			var hasOverlay bool
			hasLiveError := false
			if rt := m.runtimeMgr(); rt != nil {
				ov, hasOverlay = rt.OverlaySummary(rec.AgentType, rec.SessionID)
				// If an external isolated host (e.g. Orca) started a newer turn on disk while ACtrls
				// still held a stale idle handle, release ACtrls's idle handle and honor disk "running".
				if rec.AppDataDir != "" && hasOverlay && ov.Status == "idle" && rec.Status == "running" && rec.UpdatedAt > ov.LastActivityAt {
					rt.CloseSession(ctx, rec.AgentType, rec.SessionID)
					hasOverlay = false
				}
			}
			isRunning := m.isSessionRunning(rec.AgentType, rec.SessionID)
			switch {
			case hasOverlay:
				switch ov.Status {
				case "running", "waiting_input":
					rec.Status = ov.Status
					rec.LastError = ""
					rec.LastErrorAt = 0
					effectiveAutomated = false
					m.clearStaleRunning(key)
					m.ClearNativeTurnError(rec.AgentType, rec.SessionID)
				case "error":
					rec.Status = "error"
					hasLiveError = true
					if ov.LastError != "" {
						rec.LastError = ov.LastError
						rec.LastErrorAt = ov.LastErrorAt
					}
				case "idle":
					if clidesc.HasBackgroundRunState(rec.AgentType) &&
						rawAdapterStatus == "running" &&
						m.isBackgroundRunningFresh(key, rawAdapterUpdatedAt, ov.LastTurnStartedAt) {
						rec.Status = "running"
						rec.LastError = ""
						rec.LastErrorAt = 0
						m.clearStaleRunning(key)
						m.ClearNativeTurnError(rec.AgentType, rec.SessionID)
					} else if ov.HasExecutedTurn {
						rec.Status = "idle"
						rec.LastError = ""
						rec.LastErrorAt = 0
						m.clearStaleRunning(key)
						m.ClearNativeTurnError(rec.AgentType, rec.SessionID)
					} else {
						if rec.Status == "running" {
							rec.Status = "idle"
						}
						m.mu.Lock()
						hasLiveError = m.applyNativeErrorLocked(key, &rec)
						m.mu.Unlock()
					}
				default:
					if ov.Status != "" {
						rec.Status = ov.Status
					}
				}
			case isRunning:
				rec.Status = "running"
				rec.LastError = ""
				rec.LastErrorAt = 0
				effectiveAutomated = false
				m.clearStaleRunning(key)
				m.ClearNativeTurnError(rec.AgentType, rec.SessionID)
			default:
				m.mu.Lock()
				if sup, suppressed := m.staleRunning[key]; suppressed {
					if rec.Status != "running" || rec.UpdatedAt > sup.untilUnix {
						delete(m.staleRunning, key)
					} else {
						rec.Status = sup.status
					}
				}
				hasLiveError = m.applyNativeErrorLocked(key, &rec)
				m.mu.Unlock()
			}
			if isBot {
				effectiveAutomated = true
			}
			prepared = append(prepared, preparedRec{
				rec:                  rec,
				rawAdapterStatus:     rawAdapterStatus,
				rawAdapterUpdatedAt:  rawAdapterUpdatedAt,
				key:                  key,
				hadPrevBefore:        hadPrevBefore,
				hasOverlay:           hasOverlay,
				hasLiveError:         hasLiveError,
				isRunning:            isRunning,
				isBot:                isBot,
				everRemote:           everRemote,
				createdRemotely:      createdRemotely,
				nativeTakeoverPaneID: takeoverPaneID,
				effectiveAutomated:   effectiveAutomated,
			})
		}

		// Exclusive 1-to-1 local_tmux pane binding for this adapter:
		// Sessions explicitly taken over by the native runtime skip re-binding to the taken-over pane.
		paneBySession := make(map[string]*tmux.PaneInfo)
		usedPane := make(map[string]bool)
		isTakenOver := func(item preparedRec, paneID string) bool {
			return item.nativeTakeoverPaneID != "" && (item.nativeTakeoverPaneID == "*" || item.nativeTakeoverPaneID == paneID)
		}

		for i := range panes {
			p := &panes[i]
			if usedPane[p.PaneID] ||
				p.CurrentCommand != a.BinaryName() ||
				strings.TrimSpace(p.CurrentPath) == "" ||
				!adapters.IsProjectPathAllowed(p.CurrentPath, m.cfg.AllowedRoots) {
				continue
			}
			if p.BoundSessionID != "" {
				usedPane[p.PaneID] = true
				for _, item := range prepared {
					if item.rec.AppDataDir != "" {
						continue
					}
					if _, alreadyBound := paneBySession[item.key]; alreadyBound {
						continue
					}
					if isTakenOver(item, p.PaneID) {
						continue
					}
					if item.rec.SessionID == p.BoundSessionID &&
						item.rec.ProjectPath != "" &&
						samePath(p.CurrentPath, item.rec.ProjectPath) {
						paneCopy := *p
						paneBySession[item.key] = &paneCopy
						break
					}
				}
			}
		}
		for i := range panes {
			p := &panes[i]
			if usedPane[p.PaneID] ||
				p.BoundSessionID != "" ||
				p.CurrentCommand != a.BinaryName() ||
				strings.TrimSpace(p.CurrentPath) == "" ||
				!adapters.IsProjectPathAllowed(p.CurrentPath, m.cfg.AllowedRoots) {
				continue
			}
			bestIdx := -1
			for idx, item := range prepared {
				if item.rec.AppDataDir != "" {
					continue
				}
				if _, alreadyBound := paneBySession[item.key]; alreadyBound {
					continue
				}
				if isTakenOver(item, p.PaneID) {
					continue
				}
				if item.effectiveAutomated || item.createdRemotely || m.isSessionRunning(item.rec.AgentType, item.rec.SessionID) {
					continue
				}
				if item.rec.ProjectPath == "" || !samePath(p.CurrentPath, item.rec.ProjectPath) {
					continue
				}
				if bestIdx < 0 || item.rec.UpdatedAt > prepared[bestIdx].rec.UpdatedAt {
					bestIdx = idx
				}
			}
			if bestIdx >= 0 {
				usedPane[p.PaneID] = true
				paneCopy := *p
				paneBySession[prepared[bestIdx].key] = &paneCopy
			}
		}

		rt := m.runtimeMgr()
		defaultMode := "managed"
		if rt != nil && rt.HasNativeDriver(a.Name()) {
			defaultMode = "native"
		}

		for _, item := range prepared {
			if ctx.Err() != nil {
				return
			}
			rec := item.rec
			key := item.key
			effectiveAutomated := item.effectiveAutomated
			matchedPane := paneBySession[key]
			if !initialBaseline && !item.hadPrevBefore && rec.AppDataDir == "" && !item.isBot && !item.everRemote && !item.createdRemotely && !item.hasOverlay && !item.isRunning && matchedPane == nil {
				if matchesAnyActiveRuntimePath(activeRuntimePaths, rec.ProjectPath) {
					m.mu.Lock()
					m.childAutomated[key] = true
					m.mu.Unlock()
					effectiveAutomated = true
				}
			}
			mode := defaultMode
			if matchedPane != nil {
				mode = "local_tmux"
			}

			suppressUnread := initialBaseline || effectiveAutomated
			st, hasNewContent, err := m.state.SyncSessionBaselineOrUpdate(
				rec.AgentType, rec.SessionID,
				rec.LatestAssistantSeq, rec.LatestAssistantMarkdown,
				rec.LatestUserSeq, suppressUnread,
				clidesc.ParserVersion(rec.AgentType),
			)
			if err != nil {
				continue
			}
			if !item.hasLiveError && rec.Status == "error" && isErrorDismissed(rec.LastErrorAt, rec.UpdatedAt, st.DismissedErrorAt) {
				rec.Status = "idle"
				rec.LastError = ""
				rec.LastErrorAt = 0
			}

			hasUnread := st.HasUnread() && !effectiveAutomated && rec.Status != "running" && rec.Status != "waiting_input"
			if !hasUnread {
				m.cancelGraceTimer(key)
			}

			var pendingDiskUserCount int
			var pendingHasDiskMsgs bool
			var pendingMergedUserSeq int64
			checkPending := m.hasPendingUserMessages(key)
			if checkPending {
				var prefixLen, prefixUserCount int
				if st.HistoryPrefixJSON != "" {
					prefix := parseHistoryPrefix(st.HistoryPrefixJSON)
					prefixLen = len(prefix)
					prefixUserCount = countUserMessages(prefix)
				}
				if len(rec.Messages) > 0 {
					pendingHasDiskMsgs = true
					pendingDiskUserCount = prefixUserCount + countUserMessages(rec.Messages)
				} else if rec.LatestUserSeq > 0 {
					pendingMergedUserSeq = int64(prefixLen) + rec.LatestUserSeq
				}
			}

			m.mu.Lock()
			pendingEvicted := false
			if checkPending {
				pendingEvicted = m.reconcilePendingUserMessagesLocked(
					key,
					pendingDiskUserCount,
					pendingHasDiskMsgs,
					pendingMergedUserSeq,
					m.now(),
				)
			}
			prev, hadPrev := m.sessions[key]
			evaluatedSeq := prev.evaluatedSeq
			evaluatedHash := prev.evaluatedHash
			if initialBaseline || effectiveAutomated || st.LastContentSeq < evaluatedSeq {
				evaluatedSeq = st.LastContentSeq
				evaluatedHash = st.LastContentHash
			}
			turnProgressed := st.LastContentSeq > evaluatedSeq ||
				(st.LastContentSeq > 0 && st.LastContentSeq == evaluatedSeq && st.LastContentHash != evaluatedHash)
			shouldEvaluateTurn := !initialBaseline &&
				!effectiveAutomated &&
				rec.Status == "idle" &&
				hasUnread &&
				(hasNewContent || (hadPrev && (prev.rec.Status == "running" || prev.rec.Status == "waiting_input" || prev.pendingTurnEval))) &&
				turnProgressed
			if shouldEvaluateTurn {
				evaluatedSeq = st.LastContentSeq
				evaluatedHash = st.LastContentHash
			}

			bgSettled := hadPrev &&
				clidesc.HasBackgroundRunState(rec.AgentType) &&
				prev.rawAdapterStatus == "running" &&
				item.rawAdapterStatus != "running"

			cs := cachedSession{
				rec:                 rec,
				rawAdapterStatus:    item.rawAdapterStatus,
				rawAdapterUpdatedAt: item.rawAdapterUpdatedAt,
				mode:                mode,
				pane:                matchedPane,
				hasUnread:           hasUnread,
				isBot:               item.isBot,
				effectiveAutomated:  effectiveAutomated,
				createdRemotely:     item.createdRemotely,
				evaluatedSeq:        evaluatedSeq,
				evaluatedHash:       evaluatedHash,
				contentHash:         st.LastContentHash,
			}
			if matchedPane != nil {
				cs.paneID = matchedPane.PaneID
			}
			m.sessions[key] = cs
			m.mu.Unlock()

			if !initialBaseline && bgSettled {
				m.onAdapterBackgroundIdle(ctx, rec.AgentType, rec.SessionID)
			}

			if !initialBaseline {
				statusChanged := !hadPrev || prev.rec.Status != rec.Status
				errChanged := hadPrev && (prev.rec.LastError != rec.LastError || prev.rec.LastErrorAt != rec.LastErrorAt)
				unreadChanged := hadPrev && prev.hasUnread != hasUnread
				modeChanged := hadPrev && (prev.mode != mode || prev.paneID != cs.paneID)
				userChanged := hadPrev && prev.rec.LatestUserSeq != rec.LatestUserSeq
				hashChanged := hadPrev && prev.contentHash != st.LastContentHash
				botOrAutoChanged := hadPrev && (prev.isBot != item.isBot || prev.effectiveAutomated != effectiveAutomated)
				if hasNewContent || statusChanged || errChanged || unreadChanged || modeChanged || userChanged || hashChanged || botOrAutoChanged || pendingEvicted {
					m.emitSessionUpdated(ctx, cs, &st)
				}
				if shouldEvaluateTurn {
					m.handleTurnCompleted(ctx, cs, st)
				}
			}
		}
	}

	if ctx.Err() != nil {
		return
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
		delete(m.staleRunning, key)
		delete(m.nativeErrors, key)
		delete(m.childAutomated, key)
		delete(m.pendingUserMsgs, key)
		delete(m.lastNativeTurnEndedAt, key)
		prunedKeys = append(prunedKeys, key)
	}
	m.mu.Unlock()

	for _, key := range prunedKeys {
		m.cancelGraceTimer(key)
		m.clearPromptQueueByKey(ctx, key, "", "")
	}
	m.prunePendingCreates()
}

func (m *Manager) handleTurnCompleted(ctx context.Context, cs cachedSession, st store.SessionState) {
	if st.Hidden {
		return
	}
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
		m.startGraceTimer(parentCtx, key, cs, targetSeq, st.LastContentHash, snap, grace)
	}
}

func (m *Manager) startGraceTimer(
	parentCtx context.Context,
	key string,
	cs cachedSession,
	targetSeq int64,
	targetHash string,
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
		if existing.seq > targetSeq || (existing.seq == targetSeq && existing.hash == targetHash) {
			m.graceMu.Unlock()
			return
		}
		existing.cancel()
	}
	graceCtx, cancel := context.WithCancel(parentCtx)
	entry := &activeGrace{
		seq:    targetSeq,
		hash:   targetHash,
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
		if err != nil || curSt == nil || curSt.LastReadSeq >= targetSeq || curSt.LastContentSeq > targetSeq || (curSt.LastContentSeq == targetSeq && curSt.LastContentHash != targetHash) {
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
					cur.hasUnread = updatedSt.HasUnread() && !cur.effectiveAutomated && cur.rec.Status != "running" && cur.rec.Status != "waiting_input"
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
		if err != nil || curSt == nil || curSt.LastReadSeq >= targetSeq || curSt.LastContentSeq > targetSeq || (curSt.LastContentSeq == targetSeq && curSt.LastContentHash != targetHash) {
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

// Stop marks the watcher manager as stopping, drops in-memory pending prompt queues,
// aborts active managed runs, cancels background contexts, and waits for background
// goroutines to finish cleanly.
func (m *Manager) Stop() {
	m.lifeMu.Lock()
	m.stopping = true
	m.startCtx = nil
	m.lifeMu.Unlock()

	m.clearAllPromptQueues()
	m.stopAllGraceTimers()
	m.runs.AbortAll()
	if m.baseCancel != nil {
		m.baseCancel()
	}
	m.graceWG.Wait()
	m.bgWG.Wait()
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
	rt := m.runtimeMgr()
	m.mu.Lock()
	if cur, ok := m.sessions[key]; ok && cur.paneID == paneID {
		cur.paneID = ""
		cur.pane = nil
		if rt != nil && rt.HasNativeDriver(cur.rec.AgentType) {
			cur.mode = "native"
		} else {
			cur.mode = "managed"
		}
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
		if strings.TrimSpace(p.CurrentPath) == "" || !adapters.IsProjectPathAllowed(p.CurrentPath, m.cfg.AllowedRoots) {
			return false, true
		}
		if !samePath(p.CurrentPath, cs.rec.ProjectPath) {
			return false, false
		}
		if p.BoundSessionID != "" && p.BoundSessionID != cs.rec.SessionID {
			return false, false
		}
		// local_tmux: never allow an unbound personal pane to hijack a remotely created session.
		if p.BoundSessionID == "" && cs.createdRemotely {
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
	if rec.AppDataDir != "" {
		return false
	}
	now := m.now()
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
	now := m.now()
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
	if rt := m.runtimeMgr(); rt != nil && rt.IsSessionBusy(agentType, sessionID) {
		return true
	}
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
	var lastRead, lastContent, lastUser int64
	var contentHash string
	var hasUnread, watched, pinned, everRemote bool
	var permMode, model, effort, agentMode string
	if st != nil {
		lastRead = st.LastReadSeq
		lastContent = st.LastContentSeq
		lastUser = st.LastUserSeq
		if len(st.LastContentHash) > 16 {
			contentHash = st.LastContentHash[:16]
		} else {
			contentHash = st.LastContentHash
		}
		hasUnread = st.HasUnread()
		watched = st.Watched
		pinned = st.Pinned
		everRemote = st.EverRemote
		permMode = st.PermissionMode
		model = st.Model
		effort = st.Effort
		agentMode = st.AgentMode
	}
	key := m.runs.Key(cs.rec.AgentType, cs.rec.SessionID)
	if st == nil || st.PendingRewindBeforeSeq <= 0 {
		if pendingSeq := m.effectivePendingUserSeq(key); pendingSeq > lastUser {
			lastUser = pendingSeq
		}
	}
	isBot := m.isBotOrInternalSession(cs.rec.AgentType, cs.rec.SessionID, cs.rec.ProjectPath)
	effectiveAutomated := (cs.rec.IsAutomated || m.isChildAutomated(key)) && !everRemote
	status := cs.rec.Status
	lastError := cs.rec.LastError
	lastErrorAt := cs.rec.LastErrorAt
	if status == "error" && st != nil && !m.hasNativeError(key) && isErrorDismissed(lastErrorAt, cs.rec.UpdatedAt, st.DismissedErrorAt) {
		status = "idle"
		lastError = ""
		lastErrorAt = 0
	}
	lastActivityAt := cs.rec.UpdatedAt
	controlMode := cs.mode
	var pendingInteractionCount int
	if rt := m.runtimeMgr(); rt != nil {
		if ov, ok := rt.OverlaySummary(cs.rec.AgentType, cs.rec.SessionID); ok {
			if ov.LastActivityAt > 0 {
				lastActivityAt = ov.LastActivityAt
			}
			switch ov.Status {
			case "running", "waiting_input":
				status = ov.Status
				lastError = ""
				lastErrorAt = 0
				effectiveAutomated = false
			case "error":
				status = "error"
				if ov.LastError != "" {
					lastError = ov.LastError
					lastErrorAt = ov.LastErrorAt
				}
			case "idle":
				if cs.rec.AppDataDir != "" && status == "running" && cs.rec.UpdatedAt > ov.LastActivityAt {
					// External host (e.g. Orca) started a newer turn on disk; do not mask with stale idle overlay.
				} else if clidesc.HasBackgroundRunState(cs.rec.AgentType) &&
					cs.rawAdapterStatus == "running" &&
					m.isBackgroundRunningFresh(key, cs.rawAdapterUpdatedAt, ov.LastTurnStartedAt) {
					status = "running"
					lastError = ""
					lastErrorAt = 0
				} else if ov.HasExecutedTurn {
					status = "idle"
					lastError = ""
					lastErrorAt = 0
				} else if status != "error" {
					status = "idle"
				}
			default:
				if ov.Status != "" {
					status = ov.Status
				}
			}
			if ov.PermissionMode != "" {
				permMode = ov.PermissionMode
			}
			if ov.Model != "" {
				model = ov.Model
			}
			if ov.Effort != "" {
				effort = ov.Effort
			}
			if ov.AgentMode != "" {
				agentMode = ov.AgentMode
			}
			pendingInteractionCount = ov.PendingInteractionCount
			if controlMode != "local_tmux" {
				controlMode = "native"
			}
		} else if controlMode == "managed" && rt.HasNativeDriver(cs.rec.AgentType) {
			controlMode = "native"
		}
	}
	if status != "waiting_input" && m.isSessionRunning(cs.rec.AgentType, cs.rec.SessionID) {
		status = "running"
		lastError = ""
		lastErrorAt = 0
		effectiveAutomated = false
	}
	if status != "error" {
		lastError = ""
		lastErrorAt = 0
	}
	if isBot {
		effectiveAutomated = true
	}
	if effectiveAutomated || status == "running" || status == "waiting_input" {
		hasUnread = false
	}
	var runningSince int64
	if status == "running" || status == "waiting_input" {
		runningSince = cs.rec.UpdatedAt
	}
	title := cs.rec.Title
	if st != nil && strings.TrimSpace(st.SeededTitle) != "" {
		if strings.TrimSpace(title) == "" || strings.HasPrefix(strings.TrimSpace(title), rebindContextStartTag) || strings.HasPrefix(strings.TrimSpace(st.SeededTitle), "Fork: ") {
			title = strings.TrimSpace(st.SeededTitle)
		}
	} else if strings.HasPrefix(strings.TrimSpace(title), rebindContextStartTag) {
		title = adapters.TruncatePreview(stripRebindContextEnvelope(title), 60)
	}
	return protocol.SessionSummary{
		MachineID:               m.cfg.MachineID,
		AgentType:               cs.rec.AgentType,
		ProjectID:               projectID(cs.rec.ProjectPath),
		ProjectName:             projectName(cs.rec.ProjectPath),
		ProjectPath:             cs.rec.ProjectPath,
		IsGitRepo:               isGitRepo(cs.rec.ProjectPath),
		SessionID:               cs.rec.SessionID,
		Title:                   title,
		Status:                  status,
		ControlMode:             controlMode,
		ExternalSource:          cs.rec.ExternalSource,
		PaneID:                  cs.paneID,
		PermissionMode:          permMode,
		Model:                   model,
		Effort:                  effort,
		AgentMode:               agentMode,
		PendingInteractionCount: pendingInteractionCount,
		QueuedPromptCount:       m.queuedPromptCount(key),
		LastContentSeq:          lastContent,
		LastReadSeq:             lastRead,
		LastUserSeq:             lastUser,
		ContentHash:             contentHash,
		HasUnread:               hasUnread,
		Watched:                 watched,
		Pinned:                  pinned,
		IsAutomated:             effectiveAutomated,
		IsBot:                   isBot,
		LastCompletedAt:         cs.rec.UpdatedAt,
		RunningSince:            runningSince,
		LastActivityAt:          lastActivityAt,
		LastError:               lastError,
		LastErrorAt:             lastErrorAt,
		Preview:                 adapters.TruncatePreview(cs.rec.LatestAssistantMarkdown, 160),
	}
}

// NotifySessionStateChanged synchronizes the in-memory session cache after an RPC
// or runtime state mutation (mark_read, set_watch, set_pin, set_session_config,
// waiting_input), cancels any obsolete grace timer, and emits a full session.updated summary.
func (m *Manager) NotifySessionStateChanged(ctx context.Context, agentType, sessionID string) bool {
	var st *store.SessionState
	if m.state != nil {
		st, _ = m.state.Get(agentType, sessionID)
	}
	key := m.runs.Key(agentType, sessionID)
	if st != nil && !st.HasUnread() {
		m.cancelGraceTimer(key)
	}
	var overlay runtime.SessionOverlay
	var hasOverlay bool
	if rt := m.runtimeMgr(); rt != nil {
		overlay, hasOverlay = rt.OverlaySummary(agentType, sessionID)
	}
	var emitCS cachedSession
	var found bool
	var curProjectPath string
	m.mu.RLock()
	if cur, ok := m.sessions[key]; ok {
		curProjectPath = cur.rec.ProjectPath
	}
	m.mu.RUnlock()
	isBot := m.isBotOrInternalSession(agentType, sessionID, curProjectPath)
	m.mu.Lock()
	if cur, ok := m.sessions[key]; ok {
		prevStatus := cur.rec.Status
		cur.isBot = isBot
		if isBot {
			cur.effectiveAutomated = true
		}
		if hasOverlay && overlay.Status != "" {
			switch overlay.Status {
			case "running", "waiting_input":
				cur.rec.Status = overlay.Status
				cur.rec.LastError = ""
				cur.rec.LastErrorAt = 0
				delete(m.nativeErrors, key)
				if cur.rec.ProjectPath != "" {
					m.recentRuntimePaths[filepath.Clean(cur.rec.ProjectPath)] = m.now()
				}
			case "error":
				cur.rec.Status = "error"
				if overlay.LastError != "" {
					cur.rec.LastError = overlay.LastError
					cur.rec.LastErrorAt = overlay.LastErrorAt
				}
			case "idle":
				bgFresh := clidesc.HasBackgroundRunState(agentType) &&
					cur.rawAdapterStatus == "running" &&
					m.isBackgroundRunningFreshLocked(key, cur.rawAdapterUpdatedAt, overlay.LastTurnStartedAt)
				if bgFresh {
					cur.rec.Status = "running"
					cur.rec.LastError = ""
					cur.rec.LastErrorAt = 0
					delete(m.nativeErrors, key)
				} else if overlay.HasExecutedTurn {
					cur.rec.Status = "idle"
					cur.rec.LastError = ""
					cur.rec.LastErrorAt = 0
					delete(m.nativeErrors, key)
				} else if cur.rec.Status != "error" {
					cur.rec.Status = "idle"
				}
			default:
				cur.rec.Status = overlay.Status
			}
		}
		if cur.rec.Status == "error" && !(hasOverlay && overlay.Status == "error") {
			if _, hasNE := m.nativeErrors[key]; !hasNE && st != nil && isErrorDismissed(cur.rec.LastErrorAt, cur.rec.UpdatedAt, st.DismissedErrorAt) {
				cur.rec.Status = "idle"
				cur.rec.LastError = ""
				cur.rec.LastErrorAt = 0
			}
		}
		if (prevStatus == "running" || prevStatus == "waiting_input") && cur.rec.Status == "idle" {
			cur.pendingTurnEval = true
		} else if cur.rec.Status == "running" || cur.rec.Status == "waiting_input" || cur.rec.Status == "error" {
			cur.pendingTurnEval = false
		}
		if st != nil {
			cur.hasUnread = st.HasUnread() && !cur.effectiveAutomated && cur.rec.Status != "running" && cur.rec.Status != "waiting_input"
		}
		m.sessions[key] = cur
		emitCS = cur
		found = true
	}
	m.mu.Unlock()
	if found {
		m.emitSessionUpdated(ctx, emitCS, st)
	}
	return found
}

func (m *Manager) emitSessionUpdated(ctx context.Context, cs cachedSession, st *store.SessionState) {
	if m.emit == nil {
		return
	}
	if st == nil && m.state != nil {
		st, _ = m.state.Get(cs.rec.AgentType, cs.rec.SessionID)
	}
	if st != nil && st.Hidden {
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
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !m.isBaselined() {
		if err := m.ensureBaseline(ctx); err != nil {
			return nil, err
		}
	}

	m.mu.RLock()
	snaps := make([]cachedSession, 0, len(m.sessions))
	seen := make(map[string]bool, len(m.sessions))
	for k, cs := range m.sessions {
		snaps = append(snaps, cs)
		seen[k] = true
	}
	m.mu.RUnlock()

	if m.state != nil {
		if seeded, err := m.state.ListSeededSessions(); err == nil {
			for _, st := range seeded {
				k := m.runs.Key(st.AgentType, st.SessionID)
				if seen[k] || strings.TrimSpace(st.SeededProjectPath) == "" {
					continue
				}
				if _, ok := m.adapters[st.AgentType]; !ok {
					continue
				}
				if !adapters.IsProjectPathAllowed(st.SeededProjectPath, m.cfg.AllowedRoots) {
					continue
				}
				snaps = append(snaps, m.syntheticCachedSession(st))
				seen[k] = true
			}
		}
	}

	out := make([]protocol.SessionSummary, 0, len(snaps))
	for _, cs := range snaps {
		var st *store.SessionState
		if m.state != nil {
			st, _ = m.state.Get(cs.rec.AgentType, cs.rec.SessionID)
			if st != nil && st.Hidden {
				continue
			}
		}
		out = append(out, m.buildSummary(cs, st))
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
	cs, st, rpcErr := m.lookupSessionForAction(agentType, sessionID)
	if rpcErr != nil {
		if rpcErr.Code == protocol.ErrNotFound {
			return []protocol.ContentMessage{}, nil
		}
		return nil, fmt.Errorf("%s", rpcErr.Message)
	}
	if strings.TrimSpace(cs.rec.FilePath) != "" {
		adapter := m.adapters[agentType]
		if !adapters.IsUnderAnyRoot(cs.rec.FilePath, adapter.WatchRoots()) {
			return nil, fmt.Errorf("session transcript path outside watch roots")
		}
	}
	msgs, err := m.readFullDisplayMessages(agentType, sessionID, cs, st, true)
	if err != nil {
		return nil, err
	}
	// Server-side turn ownership: while a healthy native turn owns live output, suppress
	// uncommitted mid-turn assistant echoes (seq > turnBaseSeq) so clients never render
	// duplicate bubbles alongside live_segments. Always preserve user messages and prior turns.
	if rt := m.runtimeMgr(); rt != nil {
		if active, turnBaseSeq, suppressMidTurnAssistant := rt.ActiveTurnOwnership(agentType, sessionID); active && suppressMidTurnAssistant {
			filtered := make([]protocol.ContentMessage, 0, len(msgs))
			for _, msg := range msgs {
				if msg.Role == "assistant" && msg.Seq > turnBaseSeq {
					continue
				}
				filtered = append(filtered, msg)
			}
			msgs = filtered
		}
	}
	if st == nil || st.PendingRewindBeforeSeq <= 0 {
		msgs = m.overlayPendingUserMessages(m.runs.Key(agentType, sessionID), msgs)
	}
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

func (m *Manager) GetCLICatalog(ctx context.Context, agentType, projectPath string) (*protocol.CLICatalog, *protocol.RPCError) {
	if _, ok := m.adapters[agentType]; !ok {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "adapter not enabled"}
	}
	rt := m.runtimeMgr()
	if rt == nil {
		policy := m.cfg.CLIPolicies[agentType]
		return &protocol.CLICatalog{
			AgentType:         agentType,
			NativeSupported:   false,
			AllowFullAccess:   policy.AllowFullAccess,
			DefaultPermission: "default",
			Models:            []protocol.ModelOption{},
		}, nil
	}
	return rt.ListCatalog(ctx, agentType, projectPath)
}

func (m *Manager) GetSessionLiveState(ctx context.Context, agentType, sessionID string) (*protocol.SessionLiveState, *protocol.RPCError) {
	cs, st, rpcErr := m.lookupSessionForAction(agentType, sessionID)
	if rpcErr != nil {
		return nil, rpcErr
	}
	attachWatcherState := func(live *protocol.SessionLiveState) *protocol.SessionLiveState {
		if live == nil {
			return nil
		}
		if st != nil && st.PendingRewindBeforeSeq > 0 {
			live.PendingRewindBeforeSeq = st.PendingRewindBeforeSeq
			live.PendingRewindPrompt = st.PendingRewindPrompt
		}
		views, queuePaused, queuePauseReason := m.queuedPromptViews(agentType, sessionID)
		if len(views) > 0 {
			live.QueuedPrompts = views
			live.QueuePaused = queuePaused
			live.QueuePauseReason = queuePauseReason
		}
		return live
	}
	rt := m.runtimeMgr()
	key := m.runs.Key(agentType, sessionID)
	diskErrDismissed := st != nil && !m.hasNativeError(key) && isErrorDismissed(cs.rec.LastErrorAt, cs.rec.UpdatedAt, st.DismissedErrorAt)
	if rt == nil {
		policy := m.cfg.CLIPolicies[agentType]
		status := cs.rec.Status
		lastErr := cs.rec.LastError
		lastErrAt := cs.rec.LastErrorAt
		if status == "error" && diskErrDismissed {
			status = "idle"
			lastErr = ""
			lastErrAt = 0
		}
		return attachWatcherState(&protocol.SessionLiveState{
			AgentType: agentType,
			SessionID: sessionID,
			Status:    status,
			Config: protocol.SessionConfigState{
				PermissionMode:  "default",
				AllowFullAccess: policy.AllowFullAccess,
				AvailableModels: []protocol.ModelOption{},
			},
			PendingInteractions: []protocol.PendingInteraction{},
			LastError:           lastErr,
			LastErrorAt:         lastErrAt,
		}), nil
	}
	// Do not eagerly spawn an isolated CLI process (e.g. Orca agy-sessions/<hash>) merely
	// to view or monitor a session; attach lazily only when the user actually sends a write RPC.
	openIfInactive := cs.mode != "local_tmux" && cs.rec.AppDataDir == "" && !m.isBotOrInternalSession(agentType, sessionID, cs.rec.ProjectPath)
	live, rpcErr := rt.GetSessionLiveState(ctx, agentType, sessionID, cs.rec.ProjectPath, openIfInactive)
	if rpcErr == nil && live != nil {
		ov, hasOv := rt.OverlaySummary(agentType, sessionID)
		preserveDiskErr := cs.rec.Status == "error" && !diskErrDismissed && live.Status == "idle" && (!hasOv || !ov.HasExecutedTurn)
		preserveDiskRunning := (cs.rec.Status == "running" && live.Status == "idle" && !live.Config.RuntimeActive && !hasOv) ||
			(live.Status == "idle" && m.IsAdapterBackgroundRunning(agentType, sessionID))
		if preserveDiskErr {
			live.Status = "error"
			if live.LastError == "" {
				live.LastError = cs.rec.LastError
				live.LastErrorAt = cs.rec.LastErrorAt
			}
		} else if preserveDiskRunning {
			live.Status = "running"
		} else {
			if live.Status == "error" && live.LastError == "" && cs.rec.LastError != "" {
				live.LastError = cs.rec.LastError
				live.LastErrorAt = cs.rec.LastErrorAt
			}
			effectiveSummaryStatus := live.Status
			if effectiveSummaryStatus == "background_running" || effectiveSummaryStatus == "cancelling" {
				effectiveSummaryStatus = "running"
			}
			if live.Config.RuntimeActive && effectiveSummaryStatus != "" && effectiveSummaryStatus != cs.rec.Status {
				m.NotifySessionStateChanged(ctx, agentType, sessionID)
			}
		}
	}
	return attachWatcherState(live), rpcErr
}

func (m *Manager) SetSessionConfig(ctx context.Context, agentType, sessionID, projectPath string, patch runtime.ConfigPatch) (*protocol.SessionConfigState, *protocol.RPCError) {
	cs, _, rpcErr := m.lookupSessionForAction(agentType, sessionID)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if cs.mode == "local_tmux" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "session is controlled by local tmux; switch to native takeover first"}
	}
	if cs.rec.AppDataDir != "" {
		if busyErr := m.checkSessionIdle(agentType, sessionID, cs); busyErr != nil {
			return nil, busyErr
		}
	}
	effectivePath := cs.rec.ProjectPath
	if effectivePath == "" {
		effectivePath = projectPath
	}
	if strings.TrimSpace(effectivePath) == "" || !m.isSessionPathAllowed(agentType, sessionID, effectivePath) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "session project path outside allowed_roots"}
	}
	rt := m.runtimeMgr()
	if rt == nil {
		if m.state != nil {
			_ = m.state.SetSessionConfig(agentType, sessionID, patch.PermissionMode, patch.Model, patch.Effort, patch.AgentMode)
		}
		m.NotifySessionStateChanged(ctx, agentType, sessionID)
		live, err := m.GetSessionLiveState(ctx, agentType, sessionID)
		if err != nil {
			return nil, err
		}
		return &live.Config, nil
	}
	return rt.SetSessionConfig(ctx, agentType, sessionID, effectivePath, patch)
}

func (m *Manager) RespondInteraction(ctx context.Context, agentType, sessionID string, resp runtime.InteractionResponse) *protocol.RPCError {
	if _, ok := m.adapters[agentType]; !ok {
		return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "adapter not enabled"}
	}
	rt := m.runtimeMgr()
	if rt == nil {
		return &protocol.RPCError{Code: protocol.ErrNotFound, Message: "native interactive runtime not configured"}
	}
	return rt.RespondInteraction(ctx, agentType, sessionID, resp)
}

func (m *Manager) TakeoverNative(ctx context.Context, agentType, sessionID, projectPath string) (*protocol.SessionSummary, *protocol.RPCError) {
	if _, ok := m.adapters[agentType]; !ok {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "adapter not enabled"}
	}
	rt := m.runtimeMgr()
	if rt == nil || !rt.HasNativeDriver(agentType) {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "native interactive runtime unavailable for " + agentType}
	}
	key := m.runs.Key(agentType, sessionID)
	m.mu.RLock()
	cs, ok := m.sessions[key]
	m.mu.RUnlock()
	if !ok {
		return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "session not found"}
	}
	if cs.rec.AppDataDir != "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "external isolated session already uses native ACP directly"}
	}
	effectivePath := cs.rec.ProjectPath
	if effectivePath == "" {
		effectivePath = projectPath
	}
	if strings.TrimSpace(effectivePath) == "" || !adapters.IsProjectPathAllowed(effectivePath, m.cfg.AllowedRoots) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "session project path outside allowed_roots"}
	}

	paneToOverride := cs.paneID
	// Verify native session open/resume succeeds BEFORE persisting takeover state.
	if _, rpcErr := rt.EnsureSession(ctx, agentType, sessionID, effectivePath); rpcErr != nil {
		return nil, rpcErr
	}
	if m.state != nil {
		if err := m.state.SetNativeTakeover(agentType, sessionID, paneToOverride); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
		}
	}

	var updatedCS cachedSession
	var found bool
	m.mu.Lock()
	if cur, exists := m.sessions[key]; exists {
		cur.mode = "native"
		cur.paneID = ""
		cur.pane = nil
		m.sessions[key] = cur
		updatedCS = cur
		found = true
	}
	m.mu.Unlock()
	if !found {
		return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "session not found"}
	}

	summary := m.buildSummary(updatedCS, nil)
	m.emitSessionUpdated(ctx, updatedCS, nil)
	m.recordAudit("takeover_native", "ok", fmt.Sprintf("agent=%s session=%s prev_pane=%s", agentType, sessionID, paneToOverride))
	return &summary, nil
}

var allowedImageMIMEs = map[string]bool{
	"image/png":  true,
	"image/jpeg": true,
	"image/webp": true,
	"image/gif":  true,
}

func (m *Manager) resolvePromptInput(projectPath, text string, attachments []protocol.PromptAttachment) (runtime.PromptInput, *protocol.RPCError) {
	input := runtime.PromptInput{Text: text}
	if strings.TrimSpace(text) == "" && len(attachments) == 0 {
		return input, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "prompt text or attachments required"}
	}
	if len(attachments) == 0 {
		return input, nil
	}

	resolver := m.fileResolver()
	imgCount := 0
	totalImgBytes := 0
	fileCount := 0
	remainingEmbed := maxTotalFileEmbedBytes

	for _, att := range attachments {
		switch strings.ToLower(strings.TrimSpace(att.Type)) {
		case "image":
			imgCount++
			if imgCount > maxPromptImages {
				return runtime.PromptInput{}, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: fmt.Sprintf("too many image attachments (max %d)", maxPromptImages),
				}
			}
			mime := strings.ToLower(strings.TrimSpace(att.MIMEType))
			if !allowedImageMIMEs[mime] {
				return runtime.PromptInput{}, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: fmt.Sprintf("unsupported image mime_type %q", att.MIMEType),
				}
			}
			b64 := strings.TrimSpace(att.DataBase64)
			if b64 == "" {
				return runtime.PromptInput{}, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: "image attachment data_base64 is required",
				}
			}
			if strings.ContainsAny(b64, "\r\n\t ") {
				return runtime.PromptInput{}, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: "image attachment data_base64 must not contain whitespace or newlines",
				}
			}
			if base64.StdEncoding.DecodedLen(len(b64)) > maxSingleImageBytes+2 {
				return runtime.PromptInput{}, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: fmt.Sprintf("image attachment exceeds %d bytes limit", maxSingleImageBytes),
				}
			}
			decoded, err := base64.StdEncoding.DecodeString(b64)
			if err != nil || len(decoded) == 0 {
				return runtime.PromptInput{}, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: "image attachment contains invalid base64 data",
				}
			}
			if len(decoded) > maxSingleImageBytes {
				return runtime.PromptInput{}, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: fmt.Sprintf("image attachment exceeds %d bytes limit", maxSingleImageBytes),
				}
			}
			totalImgBytes += len(decoded)
			if totalImgBytes > maxTotalImageBytes {
				return runtime.PromptInput{}, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: fmt.Sprintf("total image attachments exceed %d bytes limit", maxTotalImageBytes),
				}
			}
			detected := http.DetectContentType(decoded)
			if detected != mime {
				return runtime.PromptInput{}, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: fmt.Sprintf("image content type mismatch: declared %q, detected %q", mime, detected),
				}
			}
			input.Images = append(input.Images, runtime.ResolvedImage{
				MIMEType:   mime,
				DataBase64: base64.StdEncoding.EncodeToString(decoded),
				Name:       strings.TrimSpace(att.Name),
				SizeBytes:  len(decoded),
			})

		case "project_file":
			fileCount++
			if fileCount > maxPromptFiles {
				return runtime.PromptInput{}, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: fmt.Sprintf("too many project file attachments (max %d)", maxPromptFiles),
				}
			}
			if resolver == nil {
				return runtime.PromptInput{}, &protocol.RPCError{
					Code:    protocol.ErrInternal,
					Message: "file context resolver not configured",
				}
			}
			budget := maxSingleFileEmbedBytes
			if remainingEmbed < budget {
				budget = remainingEmbed
			}
			cf, rpcErr := resolver.ResolveContextFile(projectPath, att.Path, att.StartLine, att.EndLine, budget)
			if rpcErr != nil {
				return runtime.PromptInput{}, rpcErr
			}
			if cf.Mode == "embedded" {
				remainingEmbed -= len(cf.Content)
				if remainingEmbed < 0 {
					remainingEmbed = 0
				}
			}
			input.Files = append(input.Files, runtime.ResolvedFile{
				RelPath:   cf.RelPath,
				AbsPath:   cf.AbsPath,
				URI:       cf.URI,
				MIMEType:  cf.MIMEType,
				StartLine: cf.StartLine,
				EndLine:   cf.EndLine,
				Mode:      cf.Mode,
				Content:   cf.Content,
				SizeBytes: cf.SizeBytes,
			})

		default:
			return runtime.PromptInput{}, &protocol.RPCError{
				Code:    protocol.ErrBadRequest,
				Message: fmt.Sprintf("unsupported attachment type %q", att.Type),
			}
		}
	}
	return input, nil
}

func derivePromptTitle(input runtime.PromptInput) string {
	if strings.TrimSpace(input.Text) != "" {
		return adapters.TruncatePreview(input.Text, 60)
	}
	if len(input.Images) == 1 && len(input.Files) == 0 {
		return "[Image]"
	}
	if len(input.Images) > 1 && len(input.Files) == 0 {
		return fmt.Sprintf("[%d images]", len(input.Images))
	}
	if len(input.Files) > 0 {
		return adapters.TruncatePreview("@"+input.Files[0].RelPath, 60)
	}
	return "New Session"
}

func (m *Manager) computeNextPromptSeq(agentType, sessionID string, cs cachedSession, st *store.SessionState) (nextUserSeq int64, curUserCount int, curLastSeq int64) {
	nextUserSeq = 1
	if curMsgs, err := m.readFullDisplayMessages(agentType, sessionID, cs, st, true); err == nil {
		curUserCount = countUserMessages(curMsgs)
		if len(curMsgs) > 0 {
			curLastSeq = curMsgs[len(curMsgs)-1].Seq
			nextUserSeq = curLastSeq + 1
		}
	}
	if curLastSeq == 0 {
		if st != nil {
			var prefixLen int64
			if st.HistoryPrefixJSON != "" {
				prefixLen = int64(len(parseHistoryPrefix(st.HistoryPrefixJSON)))
			}
			curLastSeq = prefixLen + max(st.LastUserSeq, st.LastContentSeq)
		} else {
			curLastSeq = max(cs.rec.LatestUserSeq, cs.rec.LatestAssistantSeq)
		}
	}
	return nextUserSeq, curUserCount, curLastSeq
}

func (m *Manager) executeNativeSend(
	ctx context.Context,
	agentType, sessionID string,
	cs cachedSession,
	st *store.SessionState,
	rawText string,
	input runtime.PromptInput,
	patch runtime.ConfigPatch,
	markRemoteOrigin bool,
) *protocol.RPCError {
	rt := m.runtimeMgr()
	if rt == nil || !rt.HasNativeDriver(agentType) {
		return &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "native interactive runtime unavailable for " + agentType}
	}
	key := m.runs.Key(agentType, sessionID)
	nextUserSeq, curUserCount, curLastSeq := m.computeNextPromptSeq(agentType, sessionID, cs, st)
	pendingMarkdown := formatPendingUserMarkdown(rawText, len(input.Images), input.Files)

	// If this is the first prompt on a mid-history ACP fork, inject its seeded context once.
	clearSeed := false
	if st != nil && st.PendingContextSeed {
		if envelope := buildRebindContextEnvelope(parseHistoryPrefix(st.HistoryPrefixJSON)); envelope != "" {
			if strings.TrimSpace(input.Text) != "" {
				input.Text = envelope + "\n\n" + input.Text
			} else {
				input.Text = envelope
			}
			clearSeed = true
		}
	}
	cpID := m.capturePreTurnCheckpoint(ctx, agentType, sessionID, cs.rec.ProjectPath, nextUserSeq)
	m.cancelGraceTimer(key)
	pendingID := m.enqueuePendingUserMessage(key, pendingMarkdown, curUserCount, curLastSeq, false)
	if rpcErr := rt.SendPrompt(ctx, agentType, sessionID, cs.rec.ProjectPath, input, patch); rpcErr != nil {
		m.removePendingUserMessage(key, pendingID)
		if rpcErr.Code != protocol.ErrBadRequest {
			m.NotifySessionStateChanged(ctx, agentType, sessionID)
		}
		if cpID != "" && m.state != nil {
			if pruned, _ := m.state.PruneCheckpointsFromSeq(agentType, sessionID, nextUserSeq); len(pruned) > 0 {
				if cpMgr := m.checkpointMgr(); cpMgr != nil {
					cpMgr.DeleteRefs(ctx, cs.rec.ProjectPath, pruned)
				}
			}
		}
		return rpcErr
	}
	if clearSeed && m.state != nil {
		_ = m.state.ClearPendingContextSeed(agentType, sessionID)
	}
	if markRemoteOrigin && m.state != nil {
		_ = m.state.MarkRemoteOrigin(agentType, sessionID, true)
	}
	if len(input.Images) > 0 || len(input.Files) > 0 {
		m.recordAudit("send_prompt_attachments", "ok", fmt.Sprintf("agent=%s session=%s images=%d files=%d", agentType, sessionID, len(input.Images), len(input.Files)))
	}
	m.clearStaleRunning(key)
	m.ClearNativeTurnError(agentType, sessionID)
	return nil
}

func (m *Manager) SendPrompt(ctx context.Context, agentType, sessionID, text string, attachments []protocol.PromptAttachment, patch runtime.ConfigPatch) (*protocol.SendPromptResponse, *protocol.RPCError) {
	key := m.runs.Key(agentType, sessionID)
	if !m.tryAcquireSessionOp(key) {
		return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "another session mutation is already in progress"}
	}
	defer m.releaseSessionOp(key)

	cs, st, rpcErr := m.lookupSessionForAction(agentType, sessionID)
	if rpcErr != nil {
		return nil, rpcErr
	}
	adapter := m.adapters[agentType]
	busyErr := m.checkSessionIdle(agentType, sessionID, cs)
	queueEligible := m.isPromptQueueEligible(agentType, cs, st)
	if busyErr != nil {
		rt := m.runtimeMgr()
		rtBusy := rt != nil && rt.IsSessionBusy(agentType, sessionID)
		bgRunning := m.IsAdapterBackgroundRunning(agentType, sessionID)
		if !queueEligible || (!rtBusy && !bgRunning) {
			return nil, busyErr
		}
		return m.enqueueQueuedPrompt(ctx, agentType, sessionID, cs, text, attachments, patch)
	}
	if queueEligible && m.hasQueuedOrDraining(key) {
		return m.enqueueQueuedPrompt(ctx, agentType, sessionID, cs, text, attachments, patch)
	}

	// ACP lazy in-place rebind: user clicked Back earlier and is now sending the revised message.
	if st != nil && st.PendingRewindBeforeSeq > 0 {
		return m.executeACPRebindSend(ctx, agentType, sessionID, cs, st, text, attachments, patch)
	}

	if cs.mode == "local_tmux" && cs.paneID != "" && m.tmux != nil {
		if !m.tryAcquireTmuxOp(key) {
			return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session tmux operation already in progress"}
		}
		defer m.releaseTmuxOp(key)

		m.mu.RLock()
		if latest, okLatest := m.sessions[key]; okLatest {
			cs = latest
		}
		m.mu.RUnlock()

		if cs.mode == "local_tmux" && cs.paneID != "" {
			matched, forbidden := m.verifyLiveTmuxPane(ctx, adapter, cs)
			if forbidden {
				m.clearStaleTmuxPane(key, cs.paneID)
				return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "tmux pane working directory outside allowed_roots"}
			}
			if matched {
				if len(attachments) > 0 {
					return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "attachments require native interactive runtime; switch to Native Takeover first"}
				}
				nextUserSeq, curUserCount, curLastSeq := m.computeNextPromptSeq(agentType, sessionID, cs, st)
				m.capturePreTurnCheckpoint(ctx, agentType, sessionID, cs.rec.ProjectPath, nextUserSeq)
				m.cancelGraceTimer(key)
				pendingID := m.enqueuePendingUserMessage(key, formatPendingUserMarkdown(text, 0, nil), curUserCount, curLastSeq, true)
				if err := m.tmux.SendPrompt(ctx, cs.paneID, text); err != nil {
					m.removePendingUserMessage(key, pendingID)
					return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
				}
				m.clearStaleRunning(key)
				m.ClearNativeTurnError(agentType, sessionID)
				m.emitSessionUpdated(ctx, cs, nil)
				return &protocol.SendPromptResponse{OK: true}, nil
			}
			m.clearStaleTmuxPane(key, cs.paneID)
		}
	}

	// Primary path: persistent native interactive runtime (ACP / Codex app-server).
	if rt := m.runtimeMgr(); rt != nil && rt.HasNativeDriver(agentType) {
		input, rpcErr := m.resolvePromptInput(cs.rec.ProjectPath, text, attachments)
		if rpcErr != nil {
			return nil, rpcErr
		}
		if rpcErr := m.executeNativeSend(ctx, agentType, sessionID, cs, st, text, input, patch, false); rpcErr != nil {
			return nil, rpcErr
		}
		return &protocol.SendPromptResponse{OK: true}, nil
	}

	if len(attachments) > 0 {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "attachments require native interactive runtime"}
	}

	// Fallback path: legacy one-shot CLI execution when native runtime is unavailable/disabled.
	runCtx, ok := m.managedRunContext()
	if !ok {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session watcher is shutting down"}
	}
	permMode := ""
	if patch.PermissionMode != nil {
		permMode = strings.TrimSpace(*patch.PermissionMode)
	}
	cmd, err := adapter.RunFollowUp(runCtx, cs.rec, text, adapters.PromptOptions{
		PermissionMode: permMode,
		Policy:         m.cfg.CLIPolicies[agentType],
	})
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	nextUserSeq, curUserCount, curLastSeq := m.computeNextPromptSeq(agentType, sessionID, cs, st)
	m.capturePreTurnCheckpoint(ctx, agentType, sessionID, cs.rec.ProjectPath, nextUserSeq)
	m.cancelGraceTimer(key)
	pendingID := m.enqueuePendingUserMessage(key, formatPendingUserMarkdown(text, 0, nil), curUserCount, curLastSeq, true)
	if rpcErr := m.startManagedRun(key, cmd, func(_ error) {
		if m.isStopping() || runCtx.Err() != nil {
			return
		}
		m.scanAll(runCtx, false)
		if !m.isSessionRunning(agentType, sessionID) && m.ClearPendingUserMessages(agentType, sessionID) {
			m.NotifySessionStateChanged(runCtx, agentType, sessionID)
		}
	}); rpcErr != nil {
		m.removePendingUserMessage(key, pendingID)
		return nil, rpcErr
	}

	m.clearStaleRunning(key)
	m.ClearNativeTurnError(agentType, sessionID)
	m.markSessionRunning(runCtx, key)
	return &protocol.SendPromptResponse{OK: true}, nil
}

func (m *Manager) markSessionRunning(ctx context.Context, key string) {
	var cs cachedSession
	var updated bool
	m.mu.Lock()
	if cur, ok := m.sessions[key]; ok && m.isSessionRunning(cur.rec.AgentType, cur.rec.SessionID) {
		cur.rec.Status = "running"
		cur.rec.LastError = ""
		cur.rec.LastErrorAt = 0
		m.sessions[key] = cur
		cs = cur
		updated = true
	}
	m.mu.Unlock()
	if updated {
		m.emitSessionUpdated(ctx, cs, nil)
	}
}

func (m *Manager) CreateSession(ctx context.Context, agentType, projectPath, text string, attachments []protocol.PromptAttachment, patch runtime.ConfigPatch) (*protocol.SessionSummary, *protocol.RPCError) {
	adapter, ok := m.adapters[agentType]
	if !ok {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "adapter not enabled"}
	}
	projectPath = strings.TrimSpace(projectPath)
	if projectPath == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "project_path is required"}
	}
	if !filepath.IsAbs(projectPath) {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "project_path must be absolute"}
	}
	if !adapters.IsProjectPathAllowed(projectPath, m.cfg.AllowedRoots) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project path outside allowed_roots"}
	}
	canonicalPath, evalErr := filepath.EvalSymlinks(filepath.Clean(projectPath))
	if evalErr != nil {
		if errors.Is(evalErr, os.ErrNotExist) {
			return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "project directory not found"}
		}
		if errors.Is(evalErr, os.ErrPermission) {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project directory permission denied"}
		}
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: evalErr.Error()}
	}
	canonicalPath = filepath.Clean(canonicalPath)
	if !adapters.IsProjectPathAllowed(canonicalPath, m.cfg.AllowedRoots) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project path outside allowed_roots"}
	}
	info, statErr := os.Stat(canonicalPath)
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "project directory not found"}
		}
		if errors.Is(statErr, os.ErrPermission) {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project directory permission denied"}
		}
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: statErr.Error()}
	}
	if !info.IsDir() {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "project_path must be a directory"}
	}

	// Primary path: native interactive runtime creates the session directly with real sessionID.
	if rt := m.runtimeMgr(); rt != nil && rt.HasNativeDriver(agentType) {
		input, rpcErr := m.resolvePromptInput(canonicalPath, text, attachments)
		if rpcErr != nil {
			return nil, rpcErr
		}
		pendingMarkdown := formatPendingUserMarkdown(text, len(input.Images), input.Files)
		sessionID, cfgState, rpcErr := rt.CreateSession(ctx, agentType, canonicalPath, input, patch)
		if rpcErr != nil {
			return nil, rpcErr
		}
		if len(input.Images) > 0 || len(input.Files) > 0 {
			m.recordAudit("create_session_attachments", "ok", fmt.Sprintf("agent=%s session=%s images=%d files=%d", agentType, sessionID, len(input.Images), len(input.Files)))
		}
		if m.state != nil {
			_ = m.state.MarkCreatedRemotely(agentType, sessionID)
		}
		now := m.now()
		nowUnix := now.Unix()
		rec := adapters.SessionRecord{
			AgentType:   agentType,
			SessionID:   sessionID,
			Title:       derivePromptTitle(input),
			ProjectPath: canonicalPath,
			Status:      "running",
			UpdatedAt:   nowUnix,
		}
		cs := cachedSession{
			rec:             rec,
			mode:            "native",
			createdRemotely: true,
		}
		key := m.runs.Key(agentType, sessionID)
		var pendingID string
		if strings.TrimSpace(pendingMarkdown) != "" {
			pendingID = "pum-" + uuid.NewString()
		}
		m.mu.Lock()
		m.sessions[key] = cs
		if pendingID != "" {
			m.pendingUserMsgs[key] = append(m.pendingUserMsgs[key], pendingUserMessage{
				id:            pendingID,
				markdown:      pendingMarkdown,
				timestamp:     nowUnix,
				createdAt:     now,
				baseUserCount: 0,
				expectedSeq:   1,
				nonNative:     false,
			})
		}
		m.mu.Unlock()
		// Re-check runtime status after registration so a turn that terminated or
		// crashed concurrently with registration cannot leave an orphaned native pending entry.
		if pendingID != "" && !rt.IsSessionBusy(agentType, sessionID) {
			m.removePendingUserMessage(key, pendingID)
		}

		summary := m.buildSummary(cs, nil)
		if cfgState != nil {
			summary.PermissionMode = cfgState.PermissionMode
			summary.Model = cfgState.CurrentModel
			summary.Effort = cfgState.CurrentEffort
			summary.AgentMode = cfgState.CurrentAgentMode
		}
		m.emitSessionUpdated(ctx, cs, nil)
		return &summary, nil
	}

	if len(attachments) > 0 {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "attachments require native interactive runtime"}
	}

	// Fallback path: legacy one-shot CLI execution.
	runCtx, ok := m.managedRunContext()
	if !ok {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "session watcher is shutting down"}
	}
	permMode := ""
	if patch.PermissionMode != nil {
		permMode = strings.TrimSpace(*patch.PermissionMode)
	}
	cmd, err := adapter.RunNewSession(runCtx, canonicalPath, text, adapters.PromptOptions{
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
	now := time.Now()
	pc := &pendingCreate{
		agentType:   agentType,
		projectPath: canonicalPath,
		pendingID:   pendingID,
		runKey:      runKey,
		createdAt:   now,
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
		MachineID:    m.cfg.MachineID,
		AgentType:    agentType,
		ProjectID:    projectID(canonicalPath),
		ProjectName:  projectName(canonicalPath),
		ProjectPath:  canonicalPath,
		IsGitRepo:    isGitRepo(canonicalPath),
		SessionID:    pendingID,
		Title:        adapters.TruncatePreview(text, 60),
		Status:       "running",
		ControlMode:  "managed",
		RunningSince: now.Unix(),
	}, nil
}

func (m *Manager) AbortSession(ctx context.Context, agentType, sessionID string) *protocol.RPCError {
	m.ClearNativeTurnError(agentType, sessionID)
	hadPending := m.ClearPendingUserMessages(agentType, sessionID)
	// Plain user Stop pauses any pending prompt queue and clears any Insert target
	// BEFORE cancelling the runtime turn so OnTurnFinished never auto-dispatches.
	m.pauseSessionPromptQueue(ctx, agentType, sessionID, "Session was stopped")
	if rt := m.runtimeMgr(); rt != nil && rt.IsSessionBusy(agentType, sessionID) {
		return rt.CancelTurn(ctx, agentType, sessionID)
	}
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
		if matched {
			if err := m.tmux.SendQuickKey(ctx, cs.paneID, "C-c"); err != nil {
				return &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
			}
			if hadPending {
				m.NotifySessionStateChanged(ctx, agentType, sessionID)
			}
			return nil
		}
		m.clearStaleTmuxPane(key, cs.paneID)
	}
	if ok && cs.rec.Status == "running" {
		if cs.rec.AppDataDir != "" {
			return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "session is currently running externally (Orca); stop it in Orca first"}
		}
		var emitCS cachedSession
		var cleared bool
		m.mu.Lock()
		if cur, exists := m.sessions[key]; exists && cur.rec.AppDataDir == "" && cur.rec.Status == "running" {
			m.suppressStaleRunningLocked(key, cur.rec.UpdatedAt, "idle")
			cur.rec.Status = "idle"
			m.sessions[key] = cur
			emitCS = cur
			cleared = true
		}
		m.mu.Unlock()
		if cleared {
			m.emitSessionUpdated(ctx, emitCS, nil)
			m.recordAudit("abort_stale_running", "ok", fmt.Sprintf("agent=%s session=%s", agentType, sessionID))
			return nil
		}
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

func sameOrSubPath(parent, child string) bool {
	if samePath(parent, child) {
		return true
	}
	cp, cc := filepath.Clean(parent), filepath.Clean(child)
	if rp, err := filepath.EvalSymlinks(cp); err == nil {
		cp = filepath.Clean(rp)
	}
	if rc, err := filepath.EvalSymlinks(cc); err == nil {
		cc = filepath.Clean(rc)
	}
	if cp == cc {
		return true
	}
	return strings.HasPrefix(cc, cp+string(filepath.Separator))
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
