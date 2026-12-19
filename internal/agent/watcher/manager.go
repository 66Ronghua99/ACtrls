package watcher

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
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
)

const (
	fsDebounceInterval     = 250 * time.Millisecond
	fallbackScanInterval   = 5 * time.Second
	pendingCreateExitGrace = 2 * time.Minute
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

	sampleDesktopIdle     func(ctx context.Context) (int64, bool)
	auditFn               func(action, status, detail string)
	nowFunc               func() time.Time
	botSessionLookup      func(agentType, sessionID string) bool
	internalPathLookup    func(projectPath string) bool
	botSessionResolver    func(agentType, sessionID string) (workDir, projectRoot string, ok bool)
	managedWorktreeDir    string
	extraManagedWorktrees []string
	debounceInterval      time.Duration
	fallbackInterval      time.Duration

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
		cfg:                   cfg,
		state:                 st,
		tmux:                  tb,
		runs:                  adapters.NewRunManager(),
		adapters:              amap,
		emit:                  emit,
		sampleDesktopIdle:     presence.SampleDesktopIdleSec,
		debounceInterval:      fsDebounceInterval,
		fallbackInterval:      fallbackScanInterval,
		tmuxBusy:              make(map[string]bool),
		sessionOpBusy:         make(map[string]bool),
		scanSem:               make(chan struct{}, 1),
		baselineDone:          make(chan struct{}),
		sessions:              make(map[string]cachedSession),
		staleRunning:          make(map[string]staleRunningSuppression),
		nativeErrors:          make(map[string]nativeSessionError),
		childAutomated:        make(map[string]bool),
		recentRuntimePaths:    make(map[string]time.Time),
		pendingUserMsgs:       make(map[string][]pendingUserMessage),
		lastNativeTurnEndedAt: make(map[string]int64),
		baseCtx:               baseCtx,
		baseCancel:            baseCancel,
		graces:                make(map[string]*activeGrace),
		promptQueues:          make(map[string]*sessionPromptQueue),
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
