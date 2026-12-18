package taskhub

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

const (
	defaultSchedTickInterval   = 5 * time.Second
	defaultCronTickInterval    = 30 * time.Second
	defaultJanitorInterval     = 10 * time.Minute
	defaultSessionDrainTimeout = 15 * time.Second
	defaultHumanWaitTimeout    = 24 * time.Hour
	defaultBackgroundPoll      = 2 * time.Second
	defaultBackgroundWaitCap   = 30 * time.Minute
	defaultMaxHops             = 16
	hopLimitGrantIncrement     = 2
	maxBotMemoryBytes          = 256 * 1024

	runStateActive     = "active"
	runStateCompleting = "completing"
	runStateClosed     = "closed"
)

// RuntimeExecutor abstracts internal/agent/runtime.Manager for clean testing and wiring.
type RuntimeExecutor interface {
	CreateSession(ctx context.Context, agentType, projectPath string, input runtime.PromptInput, patch runtime.ConfigPatch) (string, *protocol.SessionConfigState, *protocol.RPCError)
	SendPrompt(ctx context.Context, agentType, sessionID, projectPath string, input runtime.PromptInput, patch runtime.ConfigPatch) *protocol.RPCError
	RespondInteraction(ctx context.Context, agentType, sessionID string, resp runtime.InteractionResponse) *protocol.RPCError
	HasPendingInteraction(agentType, sessionID, interactionID string) bool
	CancelTurn(ctx context.Context, agentType, sessionID string) *protocol.RPCError
	CloseSession(ctx context.Context, agentType, sessionID string)
	AddActivityListener(fn func(key runtime.SessionKey, act protocol.LiveActivity))
	AddTurnFinishedListener(fn func(key runtime.SessionKey, err error))
}

// LiveSessionChecker is an optional interface implemented by RuntimeExecutor
// backends (such as broker-backed runtime.Manager) that can report whether a
// CLI session survived an agent-server restart.
type LiveSessionChecker interface {
	HasLiveSession(agentType, sessionID string) bool
}

// RunTokenContext binds an in-memory short-lived HYDRA_RUN_TOKEN to a live Bot execution.
// Mutable fields (State, CompleteSeq, SessionID, MaxHops, ReminderSent, ReminderInFlight, ReminderRetryPending, LastActivityKey, GateCancel)
// are strictly guarded by Manager.mu.
type RunTokenContext struct {
	Token              string
	TokenFile          string
	EphemeralDir       string
	RunID              string
	TaskID             string
	BotID              string
	ScopeRoot          string
	RootID             string
	HopCount           int
	MaxHops            int
	CanEmit            bool
	AllowedEmits       map[string]bool
	CanNotify          bool
	WorkDir            string
	WorkspaceMode      string
	WorktreeInherited  bool
	VerifyCleanTree    bool
	BaselineGitHEAD    string
	BaselineGitStatus  string
	ProjectRoot        string
	BranchName         string
	BaseRef            string
	BaseCommit         string
	CLI                string
	SessionID          string
	State              string // active | completing | closed
	CompleteSeq        uint64
	GateCommands       []CommandGateSpec
	ApprovalOnComplete bool
	MaxRetries         int
	Attempt              int
	ReminderSent         bool
	ReminderInFlight     bool
	ReminderRetryPending bool
	DeadlineUnix         int64
	TimeoutSec           int
	WatchdogTask         Task
	WatchdogRun          TaskRun
	WatchdogBot          BotSpec
	WatchdogPaused       bool
	WatchdogRemaining    time.Duration
	WatchdogGen          uint64
	BackgroundWaiting    bool
	BackgroundWaitGen    uint64
	LastActivityKey      string
	CancelTimeout      context.CancelFunc
	GateCancel         context.CancelFunc
	checkpointMu       sync.Mutex
}

type ManagerOptions struct {
	GlobalDir                string // e.g. ~/.hydra
	WorktreeDir              string // e.g. ~/.hydra/worktrees
	SockPath                 string // e.g. ~/.hydra/run/control.sock
	RunSockPath              string // e.g. ~/.hydra/run/run.sock (bot-only restricted socket)
	TokenDir                 string // e.g. ~/.hydra/run/tokens (0700 dir for per-run 0600 token files)
	SchedTick                time.Duration
	CronTick                 time.Duration
	JanitorTick              time.Duration
	SessionDrainTimeout      time.Duration // graceful drain window after task completion; 0 uses default, <0 closes immediately
	HumanWaitTimeout         time.Duration // generous watchdog bound while awaiting Owner interaction response; 0 uses 24h
	BackgroundPollInterval   time.Duration // poll interval while deferring premature-idle reminders for agy background tasks
	BackgroundWaitCap        time.Duration // safety cap for deferring premature-idle reminders
	CheckAdapterStillRunning func(agentType, sessionID string) bool
	OnEvent                  func(action string, payload any)
	NowFunc                  func() time.Time
	LookPath                 func(file string) (string, error)
	CLISearchDirs            []string // optional non-PATH fallback dirs (defaults to ~/.local/bin and executable dir)
}

type drainingSession struct {
	doneCh    chan struct{}
	sigOnce   sync.Once
	closeOnce sync.Once
	ephDir    string
}

type groupLockEntry struct {
	mu   sync.Mutex
	refs int
}

func (d *drainingSession) signal() {
	d.sigOnce.Do(func() { close(d.doneCh) })
}

type Manager struct {
	cfg     *config.Config
	guard   *guard.Guard
	store   *Store
	rt      RuntimeExecutor
	wt      *WorktreeManager
	opts    ManagerOptions
	nowFunc func() time.Time

	wakeCh chan struct{}

	mu                 sync.Mutex
	tokens             map[string]*RunTokenContext
	runsByID           map[string]*RunTokenContext
	runsBySession      map[runtime.SessionKey]*RunTokenContext
	activeWorktrees      map[string]string // canonical worktreePath -> runID (prevents concurrent inherit/retry/cleanup TOCTOU)
	releasingWorktrees   map[string]bool   // canonical worktreePath -> in-flight clean branch_worktree release
	groupLocks           map[string]*groupLockEntry
	askLocks             map[string]*groupLockEntry
	resolvingRuntimeAsks map[string]bool
	bgIdleWaiters        map[runtime.SessionKey]chan struct{}
	drainingSessions     map[runtime.SessionKey]*drainingSession
	resumingTasks      map[string]bool   // serializes concurrent ResumeTask calls on the same taskID
	untrustedAlert     map[string]string // scope|botID -> alerted hash
	knownProjects      map[string]bool
	started            bool
	shuttingDown       bool

	baseCtx    context.Context
	baseCancel context.CancelFunc
	wg         sync.WaitGroup

	// testCompleteRunHook is an optional test-only synchronization point inside CompleteRun.
	testCompleteRunHook func(stage, runID string, completeSeq uint64)
}

func NewManager(
	cfg *config.Config,
	g *guard.Guard,
	st *Store,
	rt RuntimeExecutor,
	opts ManagerOptions,
) *Manager {
	if cfg == nil {
		cfg = &config.Config{}
	}
	if opts.WorktreeDir == "" && opts.GlobalDir != "" {
		opts.WorktreeDir = filepath.Join(opts.GlobalDir, "worktrees")
	}
	if opts.TokenDir == "" && opts.GlobalDir != "" {
		opts.TokenDir = filepath.Join(opts.GlobalDir, "run", "tokens")
	}
	if opts.RunSockPath == "" {
		opts.RunSockPath = opts.SockPath
	}
	if opts.SchedTick <= 0 {
		opts.SchedTick = defaultSchedTickInterval
	}
	if opts.CronTick <= 0 {
		opts.CronTick = defaultCronTickInterval
	}
	if opts.JanitorTick <= 0 {
		opts.JanitorTick = defaultJanitorInterval
	}
	if opts.SessionDrainTimeout == 0 {
		opts.SessionDrainTimeout = defaultSessionDrainTimeout
	}
	if opts.HumanWaitTimeout <= 0 {
		opts.HumanWaitTimeout = defaultHumanWaitTimeout
	}
	if opts.BackgroundPollInterval <= 0 {
		opts.BackgroundPollInterval = defaultBackgroundPoll
	}
	if opts.BackgroundWaitCap <= 0 {
		opts.BackgroundWaitCap = defaultBackgroundWaitCap
	}
	nowFn := opts.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}

	baseCtx, baseCancel := context.WithCancel(context.Background())
	m := &Manager{
		cfg:                  cfg,
		guard:                g,
		store:                st,
		rt:                   rt,
		opts:                 opts,
		nowFunc:              nowFn,
		wakeCh:               make(chan struct{}, 1),
		tokens:               make(map[string]*RunTokenContext),
		runsByID:             make(map[string]*RunTokenContext),
		runsBySession:        make(map[runtime.SessionKey]*RunTokenContext),
		activeWorktrees:      make(map[string]string),
		releasingWorktrees:   make(map[string]bool),
		groupLocks:           make(map[string]*groupLockEntry),
		askLocks:             make(map[string]*groupLockEntry),
		resolvingRuntimeAsks: make(map[string]bool),
		bgIdleWaiters:        make(map[runtime.SessionKey]chan struct{}),
		drainingSessions:     make(map[runtime.SessionKey]*drainingSession),
		resumingTasks:        make(map[string]bool),
		untrustedAlert:       make(map[string]string),
		knownProjects:        make(map[string]bool),
		baseCtx:              baseCtx,
		baseCancel:           baseCancel,
	}
	m.wt = NewWorktreeManager(opts.WorktreeDir, m.isPathAllowed)

	if rt != nil {
		rt.AddActivityListener(m.onRuntimeActivity)
		rt.AddTurnFinishedListener(m.onRuntimeTurnFinished)
		if il, ok := rt.(interface {
			AddInteractionRequestedListener(fn func(key runtime.SessionKey, item protocol.PendingInteraction))
		}); ok {
			il.AddInteractionRequestedListener(m.onRuntimeInteractionRequested)
		}
		if rl, ok := rt.(interface {
			AddInteractionResolvedListener(fn func(key runtime.SessionKey, interactionID string))
		}); ok {
			rl.AddInteractionResolvedListener(m.onRuntimeInteractionResolved)
		}
		if pl, ok := rt.(interface {
			AddPermissionDecisionListener(fn func(key runtime.SessionKey, dec runtime.PermissionDecision))
		}); ok {
			pl.AddPermissionDecisionListener(m.onRuntimePermissionDecision)
		}
	}
	return m
}

func (m *Manager) isPathAllowed(path string) bool {
	if m.guard != nil {
		return m.guard.IsPathAllowed(path)
	}
	// Fail closed if no ControlGuard is attached.
	return false
}

func (m *Manager) isReadOnly() bool {
	return m.guard != nil && m.guard.Mode() == config.ModeReadOnly
}

func (m *Manager) isShuttingDown() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.shuttingDown
}

func (m *Manager) checkWritable() error {
	if m.isReadOnly() {
		return &protocol.RPCError{Code: protocol.ErrMachineReadOnly, Message: "machine is in read-only mode"}
	}
	return nil
}

func (m *Manager) emitEvent(action string, payload any) {
	if m.opts.OnEvent != nil {
		m.opts.OnEvent(action, payload)
	}
}

func (m *Manager) triggerSchedule() {
	select {
	case m.wakeCh <- struct{}{}:
	default:
	}
}

// lockTaskGroup serializes mutating TaskGroup lifecycle operations and group-attached CreateTask
// calls per groupID without blocking unrelated groups or tasks.
func (m *Manager) lockTaskGroup(groupID string) func() {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return func() {}
	}
	m.mu.Lock()
	entry := m.groupLocks[groupID]
	if entry == nil {
		entry = &groupLockEntry{}
		m.groupLocks[groupID] = entry
	}
	entry.refs++
	m.mu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		m.mu.Lock()
		entry.refs--
		if entry.refs == 0 && m.groupLocks[groupID] == entry {
			delete(m.groupLocks, groupID)
		}
		m.mu.Unlock()
	}
}

// lockAsk serializes concurrent ResolveAsk / cross-resolution calls on the same askID.
func (m *Manager) lockAsk(askID string) func() {
	askID = strings.TrimSpace(askID)
	if askID == "" {
		return func() {}
	}
	m.mu.Lock()
	entry := m.askLocks[askID]
	if entry == nil {
		entry = &groupLockEntry{}
		m.askLocks[askID] = entry
	}
	entry.refs++
	m.mu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		m.mu.Lock()
		entry.refs--
		if entry.refs == 0 && m.askLocks[askID] == entry {
			delete(m.askLocks, askID)
		}
		m.mu.Unlock()
	}
}

// OnAdapterBackgroundIdle wakes any deferred premature-idle reminder waiter for (agentType, sessionID)
// when watcher observes that an out-of-band background runner (e.g. agy) has settled out of RUNNING.
func (m *Manager) OnAdapterBackgroundIdle(agentType, sessionID string) {
	if m == nil {
		return
	}
	key := runtime.SessionKey{AgentType: strings.TrimSpace(agentType), SessionID: strings.TrimSpace(sessionID)}
	m.mu.Lock()
	ch := m.bgIdleWaiters[key]
	m.mu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// RegisterProject remembers an allowed project root so ListBots and Cron discover its `.hydra/bots/` (or legacy `.actrl/bots/`).
func (m *Manager) RegisterProject(projectPath string) {
	canon, _, err := CanonicalProjectRoot(projectPath)
	if err != nil || canon == "" || !m.isPathAllowed(canon) {
		return
	}
	m.mu.Lock()
	m.knownProjects[canon] = true
	m.mu.Unlock()
}

// IsBotSession reports whether (agentType, sessionID) belongs to an autonomous Task Hub Bot run.
// Used by watcher.Manager to keep Bot sessions isolated from the human Inbox and turn notifications.
func (m *Manager) IsBotSession(agentType, sessionID string) bool {
	if m == nil {
		return false
	}
	agentType = strings.TrimSpace(agentType)
	sessionID = strings.TrimSpace(sessionID)
	if agentType == "" || sessionID == "" {
		return false
	}
	m.mu.Lock()
	_, active := m.runsBySession[runtime.SessionKey{AgentType: agentType, SessionID: sessionID}]
	m.mu.Unlock()
	if active {
		return true
	}
	if m.store == nil {
		return false
	}
	ok, err := m.store.HasRunWithSession(context.Background(), agentType, sessionID)
	return err == nil && ok
}

// CountNeedsYou returns the total number of items awaiting Owner attention across all scopes:
// open asks on non-archived tasks plus pending_approval task groups.
func (m *Manager) CountNeedsYou(ctx context.Context) (int, error) {
	if m == nil || m.store == nil {
		return 0, nil
	}
	return m.store.CountNeedsYou(ctx)
}

// WorktreeDir returns the canonical managed worktree base directory.
func (m *Manager) WorktreeDir() string {
	if m == nil || m.wt == nil {
		return ""
	}
	return m.wt.BaseDir()
}

// LookupBotSession returns the managed workDir and owning projectRoot for an active or historical
// Bot session so watcher.Manager can safely expose managed worktree sessions without widening allowed_roots.
func (m *Manager) LookupBotSession(agentType, sessionID string) (workDir, projectRoot string, ok bool) {
	if m == nil {
		return "", "", false
	}
	agentType = strings.TrimSpace(agentType)
	sessionID = strings.TrimSpace(sessionID)
	if agentType == "" || sessionID == "" {
		return "", "", false
	}
	m.mu.Lock()
	rc, active := m.runsBySession[runtime.SessionKey{AgentType: agentType, SessionID: sessionID}]
	if active && rc != nil {
		wd := rc.WorkDir
		pr := rc.ProjectRoot
		m.mu.Unlock()
		return wd, pr, true
	}
	m.mu.Unlock()
	if m.store == nil {
		return "", "", false
	}
	wd, pr, found, err := m.store.GetRunSessionMeta(context.Background(), agentType, sessionID)
	if err != nil || !found {
		return "", "", false
	}
	return wd, pr, true
}

func (m *Manager) Start(ctx context.Context) {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return
	}
	m.started = true
	m.mu.Unlock()

	keepRunIDs, keepTaskIDs, keepTokenFiles, rehydratedWatchdogs := m.rehydrateSurvivingRuns(ctx)
	m.cleanupStaleTokenFilesExcept(keepTokenFiles)

	if stale, err := m.store.RecoverInterruptedRunsExcept(ctx, keepRunIDs); err == nil {
		for _, r := range stale {
			_, _ = m.store.AppendEvent(ctx, TaskEvent{
				TaskID:  r.TaskID,
				RunID:   r.ID,
				Kind:    "error",
				Summary: "Run interrupted by agent-server restart",
			})
			if keepTaskIDs[r.TaskID] {
				continue
			}
			_ = m.store.CancelStagedChildren(ctx, r.TaskID)
			if !m.isReadOnly() {
				if task, tErr := m.store.GetTask(ctx, r.TaskID); tErr == nil && task != nil && task.Status == TaskStatusFailed {
					if _, bot, _, bErr := m.resolveBotForTask(ctx, task.ProjectRoot, task.Type, r.BotID); bErr == nil && bot != nil {
						trustStatus, enabled := m.trustStateForBot(ctx, *bot)
						if trustStatus == TrustStatusTrusted && enabled && r.Attempt <= bot.Budget.MaxRetries {
							if ok, qErr := m.store.QueueTaskForRetry(ctx, task.ID, TaskStatusFailed, ""); qErr == nil && ok {
								_, _ = m.store.AppendEvent(ctx, TaskEvent{
									TaskID:  task.ID,
									RunID:   r.ID,
									Kind:    "lifecycle",
									Summary: fmt.Sprintf("Auto-retrying task (attempt %d/%d, strategy=%s) after agent-server restart", r.Attempt+1, bot.Budget.MaxRetries+1, bot.Budget.EffectiveRetryStrategy()),
								})
								if updated, uErr := m.store.GetTask(ctx, task.ID); uErr == nil {
									m.emitTaskUpdated(*updated)
								}
							}
						}
					}
				}
			}
		}
	}

	for _, w := range rehydratedWatchdogs {
		m.startRunTimeoutWatchdog(w.runCtx, w.task, w.run, w.bot, w.rc, w.timeoutSec)
	}

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		ticker := time.NewTicker(m.opts.SchedTick)
		defer ticker.Stop()
		m.scheduleOnce(m.baseCtx)
		for {
			select {
			case <-ctx.Done():
				return
			case <-m.baseCtx.Done():
				return
			case <-m.wakeCh:
				m.scheduleOnce(m.baseCtx)
			case <-ticker.C:
				m.scheduleOnce(m.baseCtx)
			}
		}
	}()

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		ticker := time.NewTicker(m.opts.CronTick)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-m.baseCtx.Done():
				return
			case <-ticker.C:
				m.EvaluateCronTriggers(m.baseCtx, m.nowFunc())
			}
		}
	}()

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		ticker := time.NewTicker(m.opts.JanitorTick)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-m.baseCtx.Done():
				return
			case <-ticker.C:
				m.RunWorktreeJanitor(m.baseCtx)
			}
		}
	}()
}

// AbortAllActiveRuns immediately terminates all in-flight autonomous Bot runs
// (invoked when the Owner trips the emergency ModeReadOnly kill switch).
func (m *Manager) AbortAllActiveRuns(ctx context.Context, reason string) {
	m.mu.Lock()
	runIDs := make([]string, 0, len(m.runsByID))
	for id := range m.runsByID {
		runIDs = append(runIDs, id)
	}
	draining := make(map[runtime.SessionKey]*drainingSession, len(m.drainingSessions))
	for k, ds := range m.drainingSessions {
		draining[k] = ds
		delete(m.drainingSessions, k)
	}
	m.mu.Unlock()

	for k, ds := range draining {
		ds.signal()
		m.finishDrainingSession(ctx, k, ds, true)
	}

	for _, runID := range runIDs {
		m.mu.Lock()
		rc := m.runsByID[runID]
		taskID := ""
		if rc != nil {
			taskID = rc.TaskID
		}
		m.mu.Unlock()

		m.abortActiveRun(ctx, runID, RunStatusCancelled, reason)
		if taskID != "" {
			_ = m.store.CancelStagedChildren(ctx, taskID)
			_ = m.store.ExpireOpenAsksForTask(ctx, taskID)
			_ = m.store.UpdateTaskStatus(ctx, taskID, TaskStatusCancelled)
			_, _ = m.store.AppendEvent(ctx, TaskEvent{
				TaskID:  taskID,
				RunID:   runID,
				Kind:    "lifecycle",
				Summary: "Aborted: " + reason,
			})
			if updated, err := m.store.GetTask(ctx, taskID); err == nil {
				m.emitTaskUpdated(*updated)
			}
		}
	}
}

func (m *Manager) Shutdown() {
	m.mu.Lock()
	m.shuttingDown = true
	ids := make([]string, 0, len(m.runsByID))
	for id := range m.runsByID {
		ids = append(ids, id)
	}
	draining := make(map[runtime.SessionKey]*drainingSession, len(m.drainingSessions))
	for k, ds := range m.drainingSessions {
		draining[k] = ds
		delete(m.drainingSessions, k)
	}
	m.mu.Unlock()

	m.baseCancel()
	for _, id := range ids {
		m.revokeRun(id, true)
	}
	for k, ds := range draining {
		ds.signal()
		m.finishDrainingSession(context.Background(), k, ds, false)
	}
	m.wg.Wait()
}

// DetachShutdown performs a graceful restart shutdown: it stops background loops,
// cancels in-memory timeout watchdogs and in-flight gate contexts, and finishes
// already-draining sessions WITHOUT revoking active runs, deleting active .tok
// files, releasing DB resource locks, or closing live Bot runtime sessions.
func (m *Manager) DetachShutdown() {
	m.mu.Lock()
	m.shuttingDown = true
	cancels := make([]context.CancelFunc, 0, len(m.runsByID)*2)
	for _, rc := range m.runsByID {
		if rc.CancelTimeout != nil {
			cancels = append(cancels, rc.CancelTimeout)
		}
		if rc.GateCancel != nil {
			cancels = append(cancels, rc.GateCancel)
		}
	}
	draining := make(map[runtime.SessionKey]*drainingSession, len(m.drainingSessions))
	for k, ds := range m.drainingSessions {
		if m.runsBySession[k] == nil {
			draining[k] = ds
		}
		delete(m.drainingSessions, k)
	}
	m.mu.Unlock()

	m.baseCancel()
	for _, cancel := range cancels {
		cancel()
	}
	for k, ds := range draining {
		ds.signal()
		m.finishDrainingSession(context.Background(), k, ds, false)
	}
	m.wg.Wait()
}

func (m *Manager) collectScopes(ctx context.Context) []string {
	seen := map[string]bool{"": true}
	scopes := []string{""}

	if dbProjs, err := m.store.ListKnownProjectRoots(ctx); err == nil {
		for _, p := range dbProjs {
			if p != "" && !seen[p] && m.isPathAllowed(p) {
				seen[p] = true
				scopes = append(scopes, p)
			}
		}
	}
	m.mu.Lock()
	for p := range m.knownProjects {
		if p != "" && !seen[p] && m.isPathAllowed(p) {
			seen[p] = true
			scopes = append(scopes, p)
		}
	}
	m.mu.Unlock()

	sort.Strings(scopes[1:])
	return scopes
}

func (m *Manager) loadRegistryForScope(scopeRoot string) (*ScopeRegistry, error) {
	if scopeRoot != "" {
		canon, _, err := CanonicalProjectRoot(scopeRoot)
		if err != nil {
			return nil, err
		}
		if !m.isPathAllowed(canon) {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project_root outside allowed_roots"}
		}
		scopeRoot = canon
	}
	return LoadScopeRegistry(m.opts.GlobalDir, scopeRoot)
}

func (m *Manager) trustStateForBot(ctx context.Context, bot BotSpec) (status string, enabled bool) {
	rec, err := m.store.GetBotTrust(ctx, bot.ScopeRoot, bot.ID)
	if err != nil {
		return TrustStatusUntrusted, false
	}
	if rec.TrustedHash != bot.ConfigHash {
		return TrustStatusModified, false
	}
	return TrustStatusTrusted, rec.Enabled && bot.DefaultEnabled()
}

func (m *Manager) ValidateScope(projectRoot string) (*ScopeRegistry, ValidationReport, error) {
	reg, err := m.loadRegistryForScope(projectRoot)
	if err != nil {
		return nil, ValidationReport{}, err
	}
	rep := ValidateRegistry(reg, m.cfg)
	return reg, rep, nil
}

// InitPack scaffolds a built-in Starter Pack into Global or Project scope.
// When AutoTrust is true, ONLY newly scaffolded, validation-passing pack bots are trusted—never pre-existing untrusted bots.
func (m *Manager) InitPack(ctx context.Context, req protocol.InitBotPackRequest, actor string) (*protocol.ListBotsResponse, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	canon, _, err := CanonicalProjectRoot(req.ScopeRoot)
	if err != nil {
		return nil, err
	}
	targetDir := m.opts.GlobalDir
	if canon != "" {
		if !m.isPathAllowed(canon) {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project_root outside allowed_roots"}
		}
		projRel, err := resolveProjectBotConfigRelDir(canon)
		if err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: err.Error()}
		}
		if projRel == "" {
			projRel = ".hydra"
		}
		targetDir = filepath.Join(canon, projRel)
	}
	createdBotIDs, err := InitStarterPack(targetDir, req.Pack, m.cfg.EnabledCLIs)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
	}
	if canon != "" {
		m.RegisterProject(canon)
	}
	if req.AutoTrust && len(createdBotIDs) > 0 {
		reg, err := m.loadRegistryForScope(canon)
		if err == nil {
			rep := ValidateRegistry(reg, m.cfg)
			for _, bid := range createdBotIDs {
				b, ok := reg.Bots[bid]
				if !ok || rep.BotErrs[bid] != "" {
					continue
				}
				_ = m.store.UpsertBotTrust(ctx, BotTrustRecord{
					ScopeRoot:   b.ScopeRoot,
					BotID:       b.ID,
					TrustedHash: b.ConfigHash,
					Enabled:     b.DefaultEnabled(),
					TrustedBy:   actor,
					TrustedAt:   m.nowFunc().Unix(),
				})
			}
		}
	}
	m.emitEvent(protocol.EventBotRegistryUpdated, map[string]any{"scope_root": canon})
	m.triggerSchedule()
	return m.ListBots(ctx, canon)
}

func (m *Manager) TrustBot(ctx context.Context, req protocol.TrustBotRequest, actor string) (*protocol.BotSummary, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	canon, _, err := CanonicalProjectRoot(req.ScopeRoot)
	if err != nil {
		return nil, err
	}
	if canon != "" {
		if !m.isPathAllowed(canon) {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "scope_root outside allowed_roots"}
		}
		m.RegisterProject(canon)
	}
	reg, err := m.loadRegistryForScope(canon)
	if err != nil {
		return nil, err
	}
	bot, ok := reg.Bots[req.BotID]
	if !ok {
		return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: fmt.Sprintf("bot %q not found in scope %q", req.BotID, canon)}
	}
	rep := ValidateRegistry(reg, m.cfg)
	if bErr := rep.BotErrs[bot.ID]; bErr != "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("bot %q failed validation: %s", bot.ID, bErr)}
	}
	if req.ConfigHash != "" && req.ConfigHash != bot.ConfigHash {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "config_hash mismatch; reload bot definition before trusting"}
	}
	enabled := bot.DefaultEnabled()
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	if err := m.store.UpsertBotTrust(ctx, BotTrustRecord{
		ScopeRoot:   bot.ScopeRoot,
		BotID:       bot.ID,
		TrustedHash: bot.ConfigHash,
		Enabled:     enabled,
		TrustedBy:   actor,
		TrustedAt:   m.nowFunc().Unix(),
	}); err != nil {
		return nil, err
	}

	m.mu.Lock()
	delete(m.untrustedAlert, bot.ScopeRoot+"|"+bot.ID)
	m.mu.Unlock()

	m.emitEvent(protocol.EventBotRegistryUpdated, map[string]any{"scope_root": bot.ScopeRoot, "bot_id": bot.ID})
	m.triggerSchedule()

	summary := m.buildBotSummary(ctx, bot, reg.BotGroup[bot.ID], rep.BotErrs[bot.ID])
	return &summary, nil
}

func (m *Manager) SetBotEnabled(ctx context.Context, req protocol.SetBotEnabledRequest) error {
	if err := m.checkWritable(); err != nil {
		return err
	}
	canon, _, err := CanonicalProjectRoot(req.ScopeRoot)
	if err != nil {
		return err
	}
	if canon != "" && !m.isPathAllowed(canon) {
		return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "scope_root outside allowed_roots"}
	}
	if err := m.store.SetBotEnabled(ctx, canon, req.BotID, req.Enabled); err != nil {
		if errors.Is(err, ErrNotFound) {
			return &protocol.RPCError{Code: protocol.ErrNotFound, Message: "bot must be trusted before toggling enabled state"}
		}
		return err
	}
	m.emitEvent(protocol.EventBotRegistryUpdated, map[string]any{"scope_root": canon, "bot_id": req.BotID})
	if req.Enabled {
		m.triggerSchedule()
	}
	return nil
}

func (m *Manager) buildBotSummary(ctx context.Context, b BotSpec, groupID, valErr string) protocol.BotSummary {
	trustStatus, enabled := m.trustStateForBot(ctx, b)
	activeRuns, _ := m.store.CountActiveRunsForBot(ctx, b.ID, b.ScopeRoot)
	gateCmds := make([]string, 0, len(b.Gates.Commands))
	for _, g := range b.Gates.Commands {
		label := g.Name
		if label == "" {
			label = g.Cmd
		}
		gateCmds = append(gateCmds, label)
	}
	triggers := make([]protocol.BotCronSummary, 0, len(b.Triggers))
	for _, tr := range b.Triggers {
		var lastFired int64
		if cur, err := m.store.GetCronCursor(ctx, b.ScopeRoot, b.ID, tr.ID); err == nil {
			lastFired = cur.LastFiredAt
		}
		triggers = append(triggers, protocol.BotCronSummary{
			ID:            tr.ID,
			Schedule:      tr.Schedule,
			TaskType:      tr.TaskType,
			Title:         tr.Title,
			Timezone:      tr.Timezone,
			SkipIfRunning: tr.EffectiveSkipIfRunning(),
			LastFiredAt:   lastFired,
		})
	}
	projName := "Global"
	if b.ScopeRoot != "" {
		projName = filepath.Base(b.ScopeRoot)
	}
	var locks []protocol.ResourceLockSummary
	if len(b.Budget.Locks) > 0 {
		locks = make([]protocol.ResourceLockSummary, 0, len(b.Budget.Locks))
		for _, lk := range b.Budget.Locks {
			locks = append(locks, protocol.ResourceLockSummary{
				Key:   lk.Key,
				Limit: lk.EffectiveLimit(),
			})
		}
	}
	return protocol.BotSummary{
		ID:          b.ID,
		ScopeRoot:   b.ScopeRoot,
		ProjectName: projName,
		Name:        b.Name,
		Description: b.Description,
		Enabled:     enabled,
		TrustStatus: trustStatus,
		ConfigHash:  b.ConfigHash,
		Accepts:     append([]string(nil), b.Accepts...),
		Emits:       append([]string(nil), b.Emits...),
		GroupID:     groupID,
		Runtime: protocol.BotRuntimeSummary{
			CLI:        b.Runtime.CLI,
			Model:      b.Runtime.Model,
			Effort:     b.Runtime.Effort,
			AgentMode:  b.Runtime.AgentMode,
			TimeoutSec: b.Runtime.TimeoutSec,
		},
		Workspace: protocol.BotWorkspaceSummary{
			Mode:            b.Workspace.Mode,
			BranchField:     b.Workspace.BranchField,
			CreateFromField: b.Workspace.CreateFromField,
			SharedPaths:     append([]string(nil), b.Workspace.SharedPaths...),
			RetainHours:     b.Workspace.RetainHours,
		},
		Permissions: protocol.BotPermissionsSummary{
			CLIPermission:      b.Permissions.CLIPermission,
			EmitTasks:          b.Permissions.Actions.EmitTasks,
			NotifyOwner:        b.Permissions.Actions.NotifyOwner,
			ApprovalOnStart:    b.Permissions.Approval.OnStart,
			ApprovalOnComplete: b.Permissions.Approval.OnComplete,
		},
		Locks:           locks,
		GateCommands:    gateCmds,
		Triggers:        triggers,
		MaxConcurrency:  b.Budget.EffectiveConcurrency(),
		MaxRetries:      b.Budget.MaxRetries,
		RetryStrategy:   b.Budget.EffectiveRetryStrategy(),
		MaxHops:         b.Budget.MaxHops,
		ActiveRuns:      activeRuns,
		SoulPreview:     truncateRunes(b.SoulMD, maxSoulPreviewRunes),
		ValidationError: valErr,
	}
}

const (
	maxSoulPreviewRunes = 1500
	maxStageEmitPerRun  = 32
)

func truncateRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 || s == "" {
		return ""
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

func (m *Manager) ListBots(ctx context.Context, extraProjectRoot string) (*protocol.ListBotsResponse, error) {
	scopes := m.collectScopes(ctx)
	if strings.TrimSpace(extraProjectRoot) != "" {
		canon, _, err := CanonicalProjectRoot(extraProjectRoot)
		if err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
		}
		if canon != "" {
			if !m.isPathAllowed(canon) {
				return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project_root outside allowed_roots"}
			}
			found := false
			for _, s := range scopes {
				if s == canon {
					found = true
					break
				}
			}
			if !found {
				scopes = append(scopes, canon)
				sort.Strings(scopes[1:])
			}
		}
	}

	resp := &protocol.ListBotsResponse{
		MachineID: m.cfg.MachineID,
		Scopes:    make([]protocol.ProjectScopeSummary, 0, len(scopes)),
		Bots:      make([]protocol.BotSummary, 0),
		Groups:    make([]protocol.BotGroupSummary, 0),
		TaskTypes: make([]protocol.TaskTypeSummary, 0),
	}

	seenTypes := make(map[string]bool)
	for _, sc := range scopes {
		reg, err := m.loadRegistryForScope(sc)
		if err != nil {
			resp.ValidationIssues = append(resp.ValidationIssues, fmt.Sprintf("scope %q: %v", sc, err))
			continue
		}
		rep := ValidateRegistry(reg, m.cfg)
		resp.ValidationIssues = append(resp.ValidationIssues, rep.Errors...)

		botIDs := make([]string, 0, len(reg.Bots))
		for id := range reg.Bots {
			botIDs = append(botIDs, id)
		}
		sort.Strings(botIDs)
		for _, id := range botIDs {
			resp.Bots = append(resp.Bots, m.buildBotSummary(ctx, reg.Bots[id], reg.BotGroup[id], rep.BotErrs[id]))
		}
		for _, g := range reg.Groups {
			resp.Groups = append(resp.Groups, protocol.BotGroupSummary{
				ID:         g.ID,
				ScopeRoot:  g.ScopeRoot,
				Name:       g.Name,
				EntryTypes: g.EntryTypes,
				BotIDs:     g.BotIDs,
				Edges:      g.Edges,
				HasCycle:   g.HasCycle,
			})
		}

		typeNames := make([]string, 0, len(reg.TaskTypes))
		for tn := range reg.TaskTypes {
			typeNames = append(typeNames, tn)
		}
		sort.Strings(typeNames)
		for _, tn := range typeNames {
			ts := reg.TaskTypes[tn]
			key := ts.ScopeRoot + "|" + ts.Name
			if seenTypes[key] {
				continue
			}
			seenTypes[key] = true
			fields := make(map[string]protocol.TaskFieldSchema, len(ts.Fields))
			for fn, fs := range ts.Fields {
				fields[fn] = protocol.TaskFieldSchema{
					Type:        fs.Type,
					Required:    fs.Required,
					Default:     fs.Default,
					Values:      fs.Values,
					Description: fs.Description,
				}
			}
			resp.TaskTypes = append(resp.TaskTypes, protocol.TaskTypeSummary{
				Name:        ts.Name,
				ScopeRoot:   ts.ScopeRoot,
				Description: ts.Description,
				Fields:      fields,
			})
		}

		tasks, _ := m.store.ListTasks(ctx, TaskFilter{
			Scope:       scopeFilterKind(sc),
			ProjectRoot: sc,
			Limit:       500,
		})
		runningCount := 0
		needsYouCount := 0
		for _, t := range tasks {
			if t.Status == TaskStatusRunning || t.Status == TaskStatusGateChecking {
				runningCount++
			}
			if t.Status == TaskStatusNeedsYou || t.Status == TaskStatusPendingApproval {
				needsYouCount++
			}
		}
		scopeName := "Global"
		if sc != "" {
			scopeName = filepath.Base(sc)
		}
		resp.Scopes = append(resp.Scopes, protocol.ProjectScopeSummary{
			ScopeRoot:     sc,
			Name:          scopeName,
			IsGitRepo:     reg.IsGitRepo,
			BotCount:      len(reg.Bots),
			RunningTasks:  runningCount,
			NeedsYouCount: needsYouCount,
		})
	}

	return resp, nil
}

func normalizeDependsMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", DependsModeTask:
		return DependsModeTask, nil
	case DependsModeChain:
		return DependsModeChain, nil
	default:
		return "", fmt.Errorf("invalid depends_mode %q (expected task | chain)", raw)
	}
}

func scopeFilterKind(scopeRoot string) string {
	if scopeRoot == "" {
		return "global"
	}
	return "project"
}

func (m *Manager) resolveBotForTask(ctx context.Context, projectRoot, taskType, targetBotID string) (*ScopeRegistry, *BotSpec, bool, error) {
	reg, err := m.loadRegistryForScope(projectRoot)
	if err != nil {
		return nil, nil, false, err
	}
	if bot := matchBotInRegistry(reg, taskType, targetBotID); bot != nil {
		return reg, bot, projectRoot == "", nil
	}
	if projectRoot != "" {
		gReg, gErr := m.loadRegistryForScope("")
		if gErr == nil {
			if bot := matchBotInRegistry(gReg, taskType, targetBotID); bot != nil {
				return gReg, bot, true, nil
			}
		}
	}
	return reg, nil, projectRoot == "", nil
}

func matchBotInRegistry(reg *ScopeRegistry, taskType, targetBotID string) *BotSpec {
	if reg == nil {
		return nil
	}
	if targetBotID != "" {
		if b, ok := reg.Bots[targetBotID]; ok {
			for _, a := range b.Accepts {
				if a == taskType {
					cp := b
					return &cp
				}
			}
		}
		return nil
	}
	ids := make([]string, 0, len(reg.Bots))
	for id := range reg.Bots {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		b := reg.Bots[id]
		for _, a := range b.Accepts {
			if a == taskType {
				cp := b
				return &cp
			}
		}
	}
	return nil
}

func (m *Manager) GetBotSchema() protocol.BotSchemaResponse {
	return BotSchema()
}

func inheritGroupContextFields(typeSpec TaskTypeSpec, inputFields, groupCtx map[string]any) map[string]any {
	merged := make(map[string]any, len(inputFields)+len(typeSpec.Fields))
	for k, v := range inputFields {
		merged[k] = v
	}
	if len(groupCtx) == 0 || len(typeSpec.Fields) == 0 {
		return merged
	}
	for fieldName := range typeSpec.Fields {
		val, exists := merged[fieldName]
		if exists && val != nil && val != "" {
			continue
		}
		if ctxVal, ok := groupCtx[fieldName]; ok && ctxVal != nil && ctxVal != "" {
			merged[fieldName] = ctxVal
		}
	}
	return merged
}

// CreateTask validates task type, fields, permission intersection, queue limits, and enqueues a Task.
func (m *Manager) CreateTask(ctx context.Context, req protocol.CreateTaskRequest, createdBy string) (*Task, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	taskType := strings.TrimSpace(req.Type)
	title := strings.TrimSpace(req.Title)
	if taskType == "" || title == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "type and title are required"}
	}
	if taskType == DefaultTaskTypeFinish {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: `task type "finish" is reserved for Bot-to-Human terminal handoff and cannot be enqueued directly`}
	}

	canonProj, _, err := CanonicalProjectRoot(req.ProjectRoot)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
	}
	if canonProj != "" {
		if !m.isPathAllowed(canonProj) {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project_root outside allowed_roots"}
		}
		m.RegisterProject(canonProj)
	}

	taskGroupID := strings.TrimSpace(req.TaskGroupID)
	if taskGroupID != "" {
		unlockGroup := m.lockTaskGroup(taskGroupID)
		defer unlockGroup()
	}
	var taskGroup *TaskGroup
	if taskGroupID != "" {
		tg, gErr := m.store.GetTaskGroup(ctx, taskGroupID)
		if gErr != nil {
			return nil, mapStoreErr(gErr)
		}
		if tg.Status == TaskGroupStatusArchived {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("task group %q is archived", tg.ID)}
		}
		if tg.ProjectRoot != canonProj {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("task project_root %q does not match task group %q project_root %q", canonProj, tg.ID, tg.ProjectRoot)}
		}
		taskGroup = tg
	}

	reg, bot, _, err := m.resolveBotForTask(ctx, canonProj, taskType, req.TargetBotID)
	if err != nil {
		return nil, err
	}
	typeSpec, ok := reg.TaskTypes[taskType]
	if !ok {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("unknown task type %q", taskType)}
	}
	inputFields := req.Fields
	if taskGroup != nil {
		inputFields = inheritGroupContextFields(typeSpec, req.Fields, taskGroup.Context)
	}
	fields, err := ValidateTaskFields(typeSpec, inputFields)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
	}

	initialStatus := TaskStatusReady
	groupID := ""
	notifyOwner := true
	if createdBy == "local-cli" && bot == nil {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("no trusted bot configured to accept task type %q", taskType)}
	}
	if bot != nil {
		// Unprivileged local CLI callers may only enqueue tasks targeting already-trusted, valid bots.
		if createdBy == "local-cli" {
			trustStatus, enabled := m.trustStateForBot(ctx, *bot)
			if trustStatus != TrustStatusTrusted || !enabled {
				return nil, &protocol.RPCError{Code: protocol.ErrUnauthorized, Message: fmt.Sprintf("bot %q is not trusted/enabled; activate trust first", bot.ID)}
			}
		}
		eff, err := ResolveEffectivePolicy(m.cfg, *bot, req.PermissionGrant, req.RuntimeOverride)
		if err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
		}
		notifyOwner = eff.NotifyOwner
		if bot.Budget.MaxQueued > 0 {
			queued, _ := m.store.CountQueuedForType(ctx, canonProj, taskType)
			if queued >= bot.Budget.MaxQueued {
				return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("queue limit (%d) reached for bot %q", bot.Budget.MaxQueued, bot.ID)}
			}
		}
		if eff.ApprovalOnStart {
			initialStatus = TaskStatusPendingApproval
		}
		// Prevent prompt-injected bots from escalating via unauthenticated control.sock POST /v1/tasks:
		// local-cli tasks targeting write-capable bots require Owner Ed25519 sign-off before execution.
		// Even when attached to an already-active or paused Task Group, this check remains enforced.
		if createdBy == "local-cli" &&
			(eff.WorkspaceMode == WorkspaceWorktree || eff.WorkspaceMode == WorkspaceBranchWorktree || eff.WorkspaceMode == WorkspaceDirect || eff.CLIPermission != CLIPermDefault) {
			initialStatus = TaskStatusPendingApproval
		}
		groupID = reg.BotGroup[bot.ID]
	}

	// Tasks added to a draft Task Group are staged until SubmitTaskGroup / ApproveTaskGroup
	// so Owner sign-off happens once at the group level instead of N per-task asks.
	if taskGroup != nil && taskGroup.Status == TaskGroupStatusDraft {
		initialStatus = TaskStatusStaged
	}

	dependsMode, err := normalizeDependsMode(req.DependsMode)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
	}

	task, err := m.store.CreateTask(ctx, Task{
		Type:            taskType,
		Title:           title,
		ProjectRoot:     canonProj,
		GroupID:         groupID,
		TaskGroupID:     taskGroupID,
		TargetBotID:     strings.TrimSpace(req.TargetBotID),
		Status:          initialStatus,
		Fields:          fields,
		BodyMD:          req.BodyMD,
		PermissionGrant: req.PermissionGrant,
		RuntimeOverride: req.RuntimeOverride,
		DependsOn:       req.DependsOn,
		DependsMode:     dependsMode,
		CreatedBy:       createdBy,
	})
	if err != nil {
		return nil, mapStoreErr(err)
	}

	_, _ = m.store.AppendEvent(ctx, TaskEvent{
		TaskID:  task.ID,
		Kind:    "lifecycle",
		Summary: fmt.Sprintf("Task created (%s) by %s", task.Type, task.CreatedBy),
	})

	if initialStatus == TaskStatusPendingApproval {
		ask, _ := m.store.CreateAsk(ctx, TaskAsk{
			TaskID:  task.ID,
			Kind:    AskKindApprovalStart,
			Prompt:  fmt.Sprintf("Approve starting task %q (%s)?", task.Title, task.Type),
			Options: []string{"Approve", "Cancel"},
			Context: map[string]any{"type": task.Type, "project_root": task.ProjectRoot},
		})
		if ask != nil {
			m.emitAskOpened(*task, *ask, notifyOwner)
		}
	}

	m.emitTaskUpdated(*task)
	if initialStatus == TaskStatusReady {
		m.triggerSchedule()
	}
	return task, nil
}

func (m *Manager) CancelTask(ctx context.Context, taskID, reason string) (*Task, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	task, cancelled, err := m.store.CancelTaskIfNonTerminal(ctx, taskID)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	if !cancelled {
		// Task was already terminal (completed/failed/cancelled); never overwrite it.
		return task, nil
	}
	if task.ActiveRunID != "" {
		m.abortActiveRun(ctx, task.ActiveRunID, RunStatusCancelled, reason)
	} else {
		if task.ActiveSessionID != "" && task.AssignedCLI != "" && m.rt != nil {
			// Close any warm session retained for auto-resume while the task sat queued in ready.
			m.rt.CloseSession(ctx, task.AssignedCLI, task.ActiveSessionID)
		}
		m.releaseLatestBranchWorktreeIfClean(ctx, task.ID)
	}
	_ = m.store.CancelStagedChildren(ctx, task.ID)
	_ = m.store.ExpireOpenAsksForTask(ctx, task.ID)
	summary := "Task cancelled"
	if strings.TrimSpace(reason) != "" {
		summary += ": " + strings.TrimSpace(reason)
	}
	_, _ = m.store.AppendEvent(ctx, TaskEvent{TaskID: task.ID, Kind: "lifecycle", Summary: summary})
	m.notifyChainDependentsBlocked(ctx, *task, "cancelled")
	updated, _ := m.store.GetTask(ctx, task.ID)
	if updated != nil {
		m.emitTaskUpdated(*updated)
	}
	if task.ActiveRunID != "" {
		m.triggerSchedule()
	}
	return updated, nil
}

func (m *Manager) RetryTask(ctx context.Context, taskID string) (*Task, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	task, err := m.store.GetTask(ctx, taskID)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	if task.Status == TaskStatusRunning || task.Status == TaskStatusGateChecking {
		return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "task is currently running"}
	}
	if task.ActiveRunID != "" {
		m.abortActiveRun(ctx, task.ActiveRunID, RunStatusCancelled, "superseded by manual retry")
	} else {
		if task.ActiveSessionID != "" && task.AssignedCLI != "" && m.rt != nil {
			m.rt.CloseSession(ctx, task.AssignedCLI, task.ActiveSessionID)
		}
		m.releaseLatestBranchWorktreeIfClean(ctx, task.ID)
	}
	_ = m.store.CancelStagedChildren(ctx, task.ID)
	_ = m.store.ExpireOpenAsksForTask(ctx, task.ID)
	if _, err := m.store.QueueTaskForRetry(ctx, task.ID, "", RetryStrategyFresh); err != nil {
		return nil, err
	}
	_, _ = m.store.AppendEvent(ctx, TaskEvent{TaskID: task.ID, Kind: "lifecycle", Summary: "Task queued for manual clean retry"})
	updated, _ := m.store.GetTask(ctx, task.ID)
	if updated != nil {
		m.emitTaskUpdated(*updated)
	}
	m.triggerSchedule()
	return updated, nil
}

// ResumeTask queues an interrupted/failed/cancelled/paused task for scheduled in-place resume
// inside the prior native runtime session and worktree/workspace, enforcing bot max_concurrency
// uniformly through the scheduler.
func (m *Manager) ResumeTask(ctx context.Context, taskID, note string) (*Task, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	if m.rt == nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "native runtime is unavailable"}
	}

	m.mu.Lock()
	if m.resumingTasks[taskID] {
		m.mu.Unlock()
		return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "task resume is already in progress"}
	}
	m.resumingTasks[taskID] = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.resumingTasks, taskID)
		m.mu.Unlock()
	}()

	task, err := m.store.GetTask(ctx, taskID)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	if task.Type == DefaultTaskTypeFinish {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: `terminal "finish" tasks cannot be resumed`}
	}
	if task.Status == TaskStatusRunning || task.Status == TaskStatusGateChecking {
		return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "task is currently running"}
	}
	if task.Status == TaskStatusReady {
		return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "task is already queued"}
	}

	runs, err := m.store.ListRuns(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	var prevRun *TaskRun
	for i := len(runs) - 1; i >= 0; i-- {
		if strings.TrimSpace(runs[i].SessionID) != "" && strings.TrimSpace(runs[i].AgentType) != "" {
			cp := runs[i]
			prevRun = &cp
			break
		}
	}
	if prevRun == nil {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "no prior bot session found for this task; use Retry instead"}
	}

	botID := strings.TrimSpace(prevRun.BotID)
	if botID == "" {
		botID = strings.TrimSpace(task.AssignedBotID)
	}
	if botID == "" {
		botID = strings.TrimSpace(task.TargetBotID)
	}
	_, bot, _, err := m.resolveBotForTask(ctx, task.ProjectRoot, task.Type, botID)
	if err != nil {
		return nil, err
	}
	if bot == nil {
		return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: fmt.Sprintf("bot %q is no longer configured", botID)}
	}
	trustStatus, enabled := m.trustStateForBot(ctx, *bot)
	if trustStatus != TrustStatusTrusted || !enabled {
		return nil, &protocol.RPCError{Code: protocol.ErrUnauthorized, Message: fmt.Sprintf("bot %q is not trusted/enabled; activate trust before resuming", bot.ID)}
	}
	eff, err := ResolveEffectivePolicy(m.cfg, *bot, task.PermissionGrant, task.RuntimeOverride)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
	}
	if eff.CLI != prevRun.AgentType {
		return nil, &protocol.RPCError{
			Code:    protocol.ErrBadRequest,
			Message: fmt.Sprintf("bot CLI changed from %q to %q; use Retry instead of Resume", prevRun.AgentType, eff.CLI),
		}
	}

	switch eff.WorkspaceMode {
	case WorkspaceWorktree, WorkspaceBranchWorktree:
		if strings.TrimSpace(prevRun.WorktreePath) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "previous run had no worktree; use Retry instead"}
		}
		if err := m.validateResumableWorktree(prevRun.WorktreePath); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
		}
		if busy, bErr := m.isWorktreeBusy(ctx, prevRun.WorktreePath, task.ActiveRunID); bErr != nil || busy {
			return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "worktree is currently in use by another active run"}
		}
	case WorkspaceInheritWorktree:
		if strings.TrimSpace(prevRun.WorktreePath) == "" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "previous run had no worktree; use Retry instead"}
		}
		if err := m.validateResumableWorktree(prevRun.WorktreePath); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
		}
		if busy, bErr := m.isWorktreeBusy(ctx, prevRun.WorktreePath, task.ActiveRunID); bErr != nil || busy {
			return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "parent worktree is currently in use by another active run"}
		}
	case WorkspaceReadOnly, WorkspaceDirect:
		if task.ProjectRoot != "" && !m.isPathAllowed(task.ProjectRoot) {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project_root outside allowed_roots"}
		}
	}

	if task.ActiveRunID != "" {
		// Expire open asks first and re-check status so we do not abort a run just woken by ResolveAsk.
		_ = m.store.ExpireOpenAsksForTask(ctx, task.ID)
		cur, curErr := m.store.GetTask(ctx, task.ID)
		if curErr != nil {
			return nil, mapStoreErr(curErr)
		}
		if cur.Status == TaskStatusRunning || cur.Status == TaskStatusGateChecking || cur.Status == TaskStatusReady {
			return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "task is currently running or already queued"}
		}
		if cur.ActiveRunID != "" {
			m.abortActiveRun(ctx, cur.ActiveRunID, RunStatusCancelled, "superseded by resume")
		}
	}

	updatedTask, err := m.store.QueueTaskForResume(ctx, task.ID, bot.ID, note)
	if err != nil {
		if errors.Is(err, ErrConflict) {
			return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "task is currently running or already queued"}
		}
		return nil, mapStoreErr(err)
	}

	detail := map[string]any{
		"session_id": prevRun.SessionID,
		"bot_id":     bot.ID,
	}
	if trimmedNote := strings.TrimSpace(note); trimmedNote != "" {
		detail["note"] = truncateUTF8(trimmedNote, 600)
	}
	_, _ = m.store.AppendEvent(ctx, TaskEvent{
		TaskID:  updatedTask.ID,
		Kind:    "lifecycle",
		Summary: fmt.Sprintf("Queued for in-place resume (session %s)", prevRun.SessionID),
		Detail:  detail,
	})
	m.emitTaskUpdated(*updatedTask)
	m.triggerSchedule()
	return updatedTask, nil
}

func (m *Manager) validateResumableWorktree(wtPath string) error {
	cleanWT := filepath.Clean(strings.TrimSpace(wtPath))
	if cleanWT == "" || !filepath.IsAbs(cleanWT) {
		return errors.New("previous worktree path is invalid; use Retry instead")
	}
	info, err := os.Lstat(cleanWT)
	if err != nil {
		return errors.New("previous worktree no longer exists on disk; use Retry to provision a fresh worktree")
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("previous worktree path is not a regular directory; use Retry instead")
	}
	if strings.TrimSpace(m.opts.WorktreeDir) != "" {
		baseReal, errB := filepath.EvalSymlinks(m.opts.WorktreeDir)
		wtReal, errW := filepath.EvalSymlinks(cleanWT)
		if errB != nil || errW != nil {
			return errors.New("previous worktree path cannot be resolved safely; use Retry instead")
		}
		baseReal = filepath.Clean(baseReal)
		wtReal = filepath.Clean(wtReal)
		if wtReal != baseReal && !strings.HasPrefix(wtReal, baseReal+string(filepath.Separator)) {
			return errors.New("previous worktree is outside managed worktree directory; use Retry instead")
		}
	}
	return nil
}

func (m *Manager) buildResumePrompt(task Task, run, prevRun TaskRun, rc *RunTokenContext, note string) string {
	var b strings.Builder
	b.WriteString("Your previous attempt was interrupted and is now being RESUMED IN-PLACE in the same session and workspace.\n\n")
	fmt.Fprintf(&b, "- Task ID: `%s` (Attempt: %d)\n", task.ID, run.Attempt)
	fmt.Fprintf(&b, "- Working Directory: `%s`\n", rc.WorkDir)
	if rc.BranchName != "" {
		fmt.Fprintf(&b, "- Existing Branch: `%s`\n", rc.BranchName)
	}
	if strings.TrimSpace(prevRun.ErrorMsg) != "" {
		fmt.Fprintf(&b, "- Previous Interruption: %s\n", truncateUTF8(strings.TrimSpace(prevRun.ErrorMsg), 600))
	}
	if strings.TrimSpace(note) != "" {
		fmt.Fprintf(&b, "- Resume Note: %s\n", truncateUTF8(strings.TrimSpace(note), 600))
	}
	b.WriteString("\nInstructions:\n")
	b.WriteString("1. Inspect existing files / git status in the workspace first so you build on already completed work instead of redoing it.\n")
	b.WriteString("2. Any previously staged downstream emits were cleared on interruption; re-emit downstream tasks if still needed.\n")
	prefix := m.runCLIPrefix(rc.TokenFile)
	fmt.Fprintf(&b, "3. Use this refreshed run CLI prefix (your previous run token expired):\n   - Progress: `%s task progress --message \"...\"`\n", prefix)
	if rc.CanEmit {
		fmt.Fprintf(&b, "   - Emit: `%s task emit --type <type> --title \"...\"`\n", prefix)
	}
	fmt.Fprintf(&b, "   - Ask Human: `%s task ask --prompt \"...\"`\n", prefix)
	fmt.Fprintf(&b, "   - Complete (required): `%s task complete --summary \"...\"`\n", prefix)
	return b.String()
}

// ResolveAsk processes an Owner's signed resolution on a Needs You Ask.
func (m *Manager) ResolveAsk(ctx context.Context, req protocol.ResolveTaskAskRequest, resolvedBy string) (*Task, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	unlockAsk := m.lockAsk(req.AskID)
	defer unlockAsk()

	existingAsk, err := m.store.GetAsk(ctx, req.AskID)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	if existingAsk.Kind == AskKindRuntimeInteraction {
		return m.resolveRuntimeInteractionAskLocked(ctx, existingAsk, req, resolvedBy)
	}

	ask, err := m.store.ResolveAsk(ctx, req.AskID, resolvedBy, map[string]any{
		"decision": req.Decision,
		"note":     req.Note,
	})
	if err != nil {
		return nil, mapStoreErr(err)
	}
	task, err := m.store.GetTask(ctx, ask.TaskID)
	if err != nil {
		return nil, mapStoreErr(err)
	}

	_, _ = m.store.AppendEvent(ctx, TaskEvent{
		TaskID:  task.ID,
		RunID:   ask.RunID,
		Kind:    "ask",
		Summary: fmt.Sprintf("Owner resolved %s: %s", ask.Kind, req.Decision),
		Detail:  map[string]any{"decision": req.Decision, "note": req.Note},
	})

	reloadCtx := ctx

	switch ask.Kind {
	case AskKindApprovalStart:
		if req.Decision == "approve" {
			_ = m.store.UpdateTaskStatus(ctx, task.ID, TaskStatusReady)
			m.triggerSchedule()
		} else {
			_ = m.store.UpdateTaskStatus(ctx, task.ID, TaskStatusCancelled)
			m.notifyChainDependentsBlocked(ctx, *task, "cancelled")
		}
	case AskKindApprovalComplete:
		if req.Decision == "approve" {
			summary, _ := ask.Context["summary"].(string)
			delivs := map[string]string{}
			if rawD, ok := ask.Context["deliverables"].(map[string]any); ok {
				for k, v := range rawD {
					if s, ok := v.(string); ok {
						delivs[k] = s
					}
				}
			}
			m.finalizeTaskCompleted(ctx, task.ID, ask.RunID, TaskStatusNeedsYou, summary, delivs)
		} else if req.Decision == "cancel" {
			_ = m.store.CancelStagedChildren(ctx, task.ID)
			_ = m.store.UpdateTaskStatus(ctx, task.ID, TaskStatusCancelled)
			m.notifyChainDependentsBlocked(ctx, *task, "cancelled")
		} else {
			_ = m.store.CancelStagedChildren(ctx, task.ID)
			_ = m.store.UpdateTaskStatus(ctx, task.ID, TaskStatusReady)
			m.triggerSchedule()
		}
	case AskKindBotQuestion:
		if reason, _ := ask.Context["reason"].(string); reason == "remote_fetch_failed" {
			if req.Decision == "approve" || req.Decision == "retry" || req.Decision == "reject" {
				_ = m.store.CancelStagedChildren(ctx, task.ID)
				_ = m.store.UpdateTaskStatus(ctx, task.ID, TaskStatusReady)
				m.triggerSchedule()
				break
			}
			return m.CancelTask(ctx, task.ID, req.Note)
		}
		if req.Decision == "cancel" {
			return m.CancelTask(ctx, task.ID, req.Note)
		}
		_, isHop := ask.Context["hop_limit"]
		if isHop && req.Decision == "approve" {
			if _, incErr := m.store.IncrementTaskExtraHops(ctx, task.ID, hopLimitGrantIncrement); incErr != nil {
				return nil, mapStoreErr(incErr)
			}
		}
		m.mu.Lock()
		rc := m.runsByID[ask.RunID]
		var sessID, cli, workDir, tokenFile string
		newMaxHops := 0
		persistHopBump := false
		if rc != nil && (rc.State == runStateActive || (rc.State == runStateCompleting && task.Status == TaskStatusNeedsYou)) {
			if rc.State == runStateCompleting {
				if rc.GateCancel != nil {
					rc.GateCancel()
				}
				rc.State = runStateActive
				rc.CompleteSeq++
				rc.GateCancel = nil
			}
			if isHop && req.Decision == "approve" {
				// If this question was a hop-limit escalation, grant +2 extra hops.
				rc.MaxHops += hopLimitGrantIncrement
				newMaxHops = rc.MaxHops
				persistHopBump = true
			}
			sessID = rc.SessionID
			cli = rc.CLI
			workDir = rc.WorkDir
			tokenFile = rc.TokenFile
		}
		m.mu.Unlock()
		if persistHopBump {
			m.persistRunCheckpointForContext(ctx, rc)
		}

		remainingOpen, remErr := m.store.CountOpenAsksForTask(ctx, task.ID)
		if remErr != nil {
			return nil, mapStoreErr(remErr)
		}
		if remainingOpen > 0 {
			break
		}

		if sessID != "" && m.rt != nil {
			_ = m.store.UpdateTaskStatus(ctx, task.ID, TaskStatusRunning)
			var replyText string
			if isHop && req.Decision == "approve" {
				noteSuffix := ""
				if trimmedNote := strings.TrimSpace(req.Note); trimmedNote != "" {
					noteSuffix = "\nOwner note: " + trimmedNote
				}
				replyText = fmt.Sprintf("Owner approved +%d extra hops (effective max_hops=%d).%s\nPlease re-run your `%s task emit ...` command and then finalize with `%s task complete --summary \"...\"`.",
					hopLimitGrantIncrement, newMaxHops, noteSuffix, m.runCLIPrefix(tokenFile), m.runCLIPrefix(tokenFile))
			} else {
				replyText = fmt.Sprintf("Owner replied to your ask (%s): decision=%s\n%s\nPlease continue and finalize with `%s task complete --summary \"...\"`.",
					ask.Prompt, req.Decision, req.Note, m.runCLIPrefix(tokenFile))
			}
			if sendErr := m.rt.SendPrompt(ctx, cli, sessID, workDir, runtime.PromptInput{Text: replyText}, runtime.ConfigPatch{UseBotBroker: true}); sendErr != nil {
				cleanupCtx := context.WithoutCancel(ctx)
				m.revokeRun(ask.RunID, true)
				m.releaseBranchWorktreeIfClean(cleanupCtx, task.ID, ask.RunID)
				_ = m.store.FinishRun(cleanupCtx, ask.RunID, RunStatusInterrupted, fmt.Sprintf("failed to resume session after ask resolution: %s", sendErr.Message))
				_ = m.store.CancelStagedChildren(cleanupCtx, task.ID)
				_ = m.store.UpdateTaskStatus(cleanupCtx, task.ID, TaskStatusReady)
				m.triggerSchedule()
				reloadCtx = cleanupCtx
			}
		} else {
			cleanupCtx := context.WithoutCancel(ctx)
			if ask.RunID != "" {
				if _, _, existed, _ := m.revokeRunInternal(ask.RunID, true, false); existed {
					m.releaseBranchWorktreeIfClean(cleanupCtx, task.ID, ask.RunID)
					_ = m.store.FinishRun(cleanupCtx, ask.RunID, RunStatusInterrupted, "session unavailable after ask resolution; requeueing task")
				}
			}
			_ = m.store.CancelStagedChildren(cleanupCtx, task.ID)
			_ = m.store.UpdateTaskStatus(cleanupCtx, task.ID, TaskStatusReady)
			m.triggerSchedule()
			reloadCtx = cleanupCtx
		}
	case AskKindGateExhausted:
		if req.Decision == "approve" || req.Decision == "retry" {
			_ = m.store.CancelStagedChildren(ctx, task.ID)
			_ = m.store.UpdateTaskStatus(ctx, task.ID, TaskStatusReady)
			m.triggerSchedule()
		} else {
			_ = m.store.CancelStagedChildren(ctx, task.ID)
			_ = m.store.UpdateTaskStatus(ctx, task.ID, TaskStatusCancelled)
			m.notifyChainDependentsBlocked(ctx, *task, "cancelled")
		}
	case AskKindHumanFinish:
		if req.Decision == "approve" || req.Decision == "acknowledge" {
			_ = m.store.UpdateTaskStatus(ctx, task.ID, TaskStatusCompleted)
		} else {
			_ = m.store.UpdateTaskStatus(ctx, task.ID, TaskStatusCancelled)
			m.notifyChainDependentsBlocked(ctx, *task, "cancelled")
		}
		if updatedFinish, getErr := m.store.GetTask(ctx, task.ID); getErr == nil {
			m.emitTaskUpdated(*updatedFinish)
			m.checkRootChainCompletion(ctx, updatedFinish.RootID)
		}
		m.triggerSchedule()
	default:
		if req.Decision == "approve" {
			_ = m.store.UpdateTaskStatus(ctx, task.ID, TaskStatusReady)
			m.triggerSchedule()
		}
	}

	updated, _ := m.store.GetTask(reloadCtx, task.ID)
	if updated != nil {
		m.emitTaskUpdated(*updated)
	}
	return updated, nil
}

func (m *Manager) resolveRuntimeInteractionAskLocked(
	ctx context.Context,
	ask *TaskAsk,
	req protocol.ResolveTaskAskRequest,
	resolvedBy string,
) (*Task, error) {
	// Idempotent handling when already resolved/expired (e.g. concurrent double-submit
	// or already answered directly in SessionChatView).
	if ask.Status != AskStatusOpen {
		task, err := m.store.GetTask(ctx, ask.TaskID)
		if err != nil {
			return nil, mapStoreErr(err)
		}
		return task, nil
	}

	interactionID, _ := ask.Context["interaction_id"].(string)
	agentType, _ := ask.Context["agent_type"].(string)
	sessionID, _ := ask.Context["session_id"].(string)
	interactionID = strings.TrimSpace(interactionID)
	agentType = strings.TrimSpace(agentType)
	sessionID = strings.TrimSpace(sessionID)

	resp := runtime.InteractionResponse{
		InteractionID: interactionID,
		Answers:       req.Answers,
		CustomTexts:   req.CustomTexts,
	}
	optID := strings.TrimSpace(req.OptionID)
	dec := strings.TrimSpace(req.Decision)
	decLower := strings.ToLower(dec)
	switch {
	case optID != "":
		resp.Decision = optID
	case decLower == "cancel" || decLower == "cancelled" || decLower == "canceled" ||
		decLower == "decline" || decLower == "declined" || decLower == "reject" || decLower == "rejected":
		resp.Decision = dec
	case decLower == "submit_answers" || len(req.Answers) > 0 || len(req.CustomTexts) > 0:
		resp.Decision = ""
	default:
		resp.Decision = dec
	}

	m.mu.Lock()
	m.resolvingRuntimeAsks[ask.ID] = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.resolvingRuntimeAsks, ask.ID)
		m.mu.Unlock()
	}()

	alreadyGone := false
	if m.rt != nil && interactionID != "" && agentType != "" && sessionID != "" {
		if rpcErr := m.rt.RespondInteraction(ctx, agentType, sessionID, resp); rpcErr != nil {
			if rpcErr.Code == protocol.ErrNotFound {
				alreadyGone = true
			} else {
				// Transient runtime error: keep ask open so Owner can retry.
				return nil, rpcErr
			}
		}
	} else {
		alreadyGone = true
	}

	m.mu.Lock()
	rc := m.runsByID[ask.RunID]
	runActive := rc != nil && rc.State == runStateActive
	m.mu.Unlock()

	if alreadyGone && !runActive {
		_ = m.store.ExpireAsk(ctx, ask.ID)
	} else {
		resMap := map[string]any{
			"decision": dec,
		}
		if req.Note != "" {
			resMap["note"] = req.Note
		}
		if optID != "" {
			resMap["option_id"] = optID
		}
		if len(req.Answers) > 0 {
			resMap["answers"] = req.Answers
		}
		if len(req.CustomTexts) > 0 {
			resMap["custom_texts"] = req.CustomTexts
		}
		if alreadyGone {
			resMap["already_resolved"] = true
		}
		if _, err := m.store.ResolveAsk(ctx, ask.ID, resolvedBy, resMap); err != nil && !errors.Is(err, ErrNotFound) {
			return nil, mapStoreErr(err)
		}
	}

	_, _ = m.store.AppendEvent(ctx, TaskEvent{
		TaskID:  ask.TaskID,
		RunID:   ask.RunID,
		Kind:    "ask",
		Summary: fmt.Sprintf("Owner resolved %s: %s", ask.Kind, firstNonEmptyStr(optID, dec, "answered")),
		Detail: map[string]any{
			"interaction_id": interactionID,
			"decision":       dec,
			"option_id":      optID,
		},
	})

	if runActive {
		if !m.hasOtherOpenAsks(ctx, ask.TaskID, ask.ID) {
			m.resumeRunTimeoutWatchdog(rc)
			if curTask, tErr := m.store.GetTask(ctx, ask.TaskID); tErr == nil && curTask != nil && curTask.Status == TaskStatusNeedsYou {
				_ = m.store.UpdateTaskStatus(ctx, ask.TaskID, TaskStatusRunning)
			}
		}
	} else if alreadyGone {
		if !m.hasOtherOpenAsks(ctx, ask.TaskID, ask.ID) {
			if curTask, tErr := m.store.GetTask(ctx, ask.TaskID); tErr == nil && curTask != nil && curTask.Status == TaskStatusNeedsYou {
				m.failOrphanedNeedsYouTask(ctx, *curTask, "runtime interaction expired after Bot run ended")
			}
		}
	}

	updated, err := m.store.GetTask(ctx, ask.TaskID)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	if updated != nil {
		m.emitTaskUpdated(*updated)
	}
	return updated, nil
}

func (m *Manager) hasOtherOpenAsks(ctx context.Context, taskID, excludeAskID string) bool {
	asks, err := m.store.ListAsksByTask(ctx, taskID)
	if err != nil {
		return false
	}
	for _, a := range asks {
		if a.Status == AskStatusOpen && a.ID != excludeAskID {
			return true
		}
	}
	return false
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// --- Scheduler & Execution ---

func (m *Manager) scheduleOnce(ctx context.Context) {
	if m.isReadOnly() || m.isShuttingDown() || ctx.Err() != nil || m.rt == nil {
		return
	}
	scopes := m.collectScopes(ctx)

	// Load global registry once so global bots can also serve project scopes lacking a local acceptor.
	globalReg, _ := m.loadRegistryForScope("")
	var globalRep ValidationReport
	if globalReg != nil {
		globalRep = ValidateRegistry(globalReg, m.cfg)
	}

	for _, sc := range scopes {
		reg, err := m.loadRegistryForScope(sc)
		if err != nil {
			continue
		}
		rep := ValidateRegistry(reg, m.cfg)
		localAccepts := make(map[string]bool)
		for _, b := range reg.Bots {
			for _, a := range b.Accepts {
				localAccepts[a] = true
			}
		}

		// 1. Schedule scope-local bots.
		m.scheduleRegistryForScope(ctx, sc, sc == "", reg, rep, nil)

		// 2. For project scopes, let trusted global bots claim task types not accepted by any local project bot.
		if sc != "" && globalReg != nil && len(globalReg.Bots) > 0 {
			m.scheduleRegistryForScope(ctx, sc, true, globalReg, globalRep, localAccepts)
		}
	}
}

func (m *Manager) scheduleRegistryForScope(
	ctx context.Context,
	taskScope string,
	isGlobalBot bool,
	reg *ScopeRegistry,
	rep ValidationReport,
	excludeTypes map[string]bool,
) {
	botIDs := make([]string, 0, len(reg.Bots))
	for id := range reg.Bots {
		botIDs = append(botIDs, id)
	}
	sort.Strings(botIDs)

	for _, id := range botIDs {
		bot := reg.Bots[id]
		if rep.BotErrs[id] != "" {
			continue
		}
		trustStatus, enabled := m.trustStateForBot(ctx, bot)
		if trustStatus != TrustStatusTrusted {
			if trustStatus == TrustStatusModified {
				m.notifyModifiedBot(ctx, bot)
			}
			continue
		}
		if !enabled {
			continue
		}

		accepts := bot.Accepts
		if len(excludeTypes) > 0 {
			filtered := make([]string, 0, len(bot.Accepts))
			for _, a := range bot.Accepts {
				if !excludeTypes[a] {
					filtered = append(filtered, a)
				}
			}
			accepts = filtered
		}
		if len(accepts) == 0 {
			continue
		}

		var recentRuns int
		if bot.Budget.RateLimitPerHr > 0 {
			since := m.nowFunc().Add(-1 * time.Hour).Unix()
			recentRuns, _ = m.store.CountBotTasksSince(ctx, bot.ID, bot.ScopeRoot, since)
		}

		for {
			if bot.Budget.RateLimitPerHr > 0 && recentRuns >= bot.Budget.RateLimitPerHr {
				break
			}
			task, run, err := m.store.ClaimNextReady(
				ctx,
				taskScope,
				isGlobalBot,
				bot,
				reg.BotGroup[bot.ID],
				accepts,
			)
			if err != nil {
				var lockErr *TaskLockResolutionError
				if errors.As(err, &lockErr) && lockErr.TaskID != "" {
					// Only fail the task when this bot is the sole consumer or explicitly targeted,
					// preventing silent infinite scheduler spin without breaking multi-bot scopes.
					otherConsumer := false
					if lockErr.TargetBotID == "" && !excludeTypes[lockErr.TaskType] {
						for otherID, otherBot := range reg.Bots {
							if otherID == bot.ID || rep.BotErrs[otherID] != "" {
								continue
							}
							otherTrust, otherEnabled := m.trustStateForBot(ctx, otherBot)
							if otherTrust != TrustStatusTrusted || !otherEnabled {
								continue
							}
							for _, a := range otherBot.Accepts {
								if a == lockErr.TaskType {
									otherConsumer = true
									break
								}
							}
							if otherConsumer {
								break
							}
						}
					}
					if !otherConsumer {
						if updated, uErr := m.store.UpdateTaskResultIfStatus(ctx, lockErr.TaskID, TaskStatusReady, TaskStatusFailed, lockErr.Error(), nil); uErr == nil && updated {
							_, _ = m.store.AppendEvent(ctx, TaskEvent{
								TaskID:  lockErr.TaskID,
								Kind:    "error",
								Summary: "Failed to resolve resource locks",
								Detail: map[string]any{
									"bot_id": bot.ID,
									"error":  lockErr.Error(),
								},
							})
							m.emitEvent(protocol.EventTaskUpdated, map[string]any{
								"task_id":      lockErr.TaskID,
								"project_root": taskScope,
								"status":       TaskStatusFailed,
							})
						}
					}
				}
				break
			}
			if task == nil || run == nil {
				break
			}
			recentRuns++
			m.wg.Add(1)
			go func(t Task, r TaskRun, b BotSpec, registry *ScopeRegistry) {
				defer m.wg.Done()
				m.launchRun(m.baseCtx, t, r, b, registry)
			}(*task, *run, bot, reg)
		}
	}
}

func (m *Manager) notifyModifiedBot(ctx context.Context, bot BotSpec) {
	key := bot.ScopeRoot + "|" + bot.ID
	m.mu.Lock()
	if m.untrustedAlert[key] == bot.ConfigHash {
		m.mu.Unlock()
		return
	}
	m.untrustedAlert[key] = bot.ConfigHash
	m.mu.Unlock()

	m.emitEvent(protocol.EventBotRegistryUpdated, map[string]any{
		"scope_root":   bot.ScopeRoot,
		"bot_id":       bot.ID,
		"trust_status": TrustStatusModified,
	})
}

func shellQuoteArg(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '/' || c == '.' || c == '_' || c == '-' || c == '+' || c == ':' || c == '@' {
			continue
		}
		safe = false
		break
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (m *Manager) cliFallbackSearchDirs() []string {
	if m.opts.CLISearchDirs != nil {
		return m.opts.CLISearchDirs
	}
	if m.opts.LookPath != nil {
		return nil
	}
	var dirs []string
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"))
	}
	if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
		exeDir := filepath.Dir(exe)
		if len(dirs) == 0 || dirs[0] != exeDir {
			dirs = append(dirs, exeDir)
		}
	}
	return dirs
}

func (m *Manager) lookupCLIBinary(name string) (string, bool) {
	lookFn := m.opts.LookPath
	if lookFn == nil {
		lookFn = exec.LookPath
	}
	if p, err := lookFn(name); err == nil && strings.TrimSpace(p) != "" {
		return name, true
	}
	for _, dir := range m.cliFallbackSearchDirs() {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		candidate := filepath.Join(dir, name)
		if abs, err := filepath.Abs(candidate); err == nil {
			candidate = abs
		} else {
			candidate = filepath.Clean(candidate)
		}
		if strings.ContainsAny(candidate, "\n\r\x00") {
			continue
		}
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return shellQuoteArg(candidate), true
		}
	}
	return "", false
}

// resolveCLIBinary returns both the runnable CLI command (bare name when found in PATH,
// or a shell-quoted absolute path when found in ~/.local/bin or alongside agent-server)
// and the short display name ("hydra" or legacy "actrl") for prose/error messages.
func (m *Manager) resolveCLIBinary() (runnable string, display string) {
	if cmd, ok := m.lookupCLIBinary("hydra"); ok {
		return cmd, "hydra"
	}
	if cmd, ok := m.lookupCLIBinary("actrl"); ok {
		return cmd, "actrl"
	}
	return "hydra", "hydra"
}

func (m *Manager) runCLIPrefix(tokenFile string) string {
	cmd, _ := m.resolveCLIBinary()
	return m.runCLIPrefixFor(cmd, tokenFile)
}

func (m *Manager) runCLIPrefixFor(cmd, tokenFile string) string {
	sock := m.opts.RunSockPath
	if sock == "" {
		sock = m.opts.SockPath
	}
	sockFlag := ""
	if sock != "" {
		sockFlag = fmt.Sprintf(" --sock %q", sock)
	}
	return fmt.Sprintf("%s%s --token-file %q", cmd, sockFlag, tokenFile)
}

func (m *Manager) writeRunTokenFile(runID, token string) (string, error) {
	dir := m.opts.TokenDir
	if dir == "" {
		tmpDir, err := os.MkdirTemp("", "hydra-tokens-*")
		if err != nil {
			return "", err
		}
		dir = tmpDir
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	_ = os.Chmod(dir, 0o700)
	relName := sanitizeSlug(runID) + ".tok"
	if _, err := writeFileNoSymlink(dir, relName, []byte(token+"\n"), true); err != nil {
		return "", err
	}
	return filepath.Join(dir, relName), nil
}

// cleanupStaleTokenFiles removes any leftover *.tok files in TokenDir left behind by a prior crash/SIGKILL.
func (m *Manager) cleanupStaleTokenFiles() {
	m.cleanupStaleTokenFilesExcept(nil)
}

// cleanupStaleTokenFilesExcept removes leftover *.tok files in TokenDir except
// those basenames explicitly preserved for rehydrated live Bot runs.
func (m *Manager) cleanupStaleTokenFilesExcept(keepFiles map[string]bool) {
	dir := strings.TrimSpace(m.opts.TokenDir)
	if dir == "" {
		return
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".tok") {
			continue
		}
		if keepFiles[entry.Name()] {
			continue
		}
		full := filepath.Join(dir, entry.Name())
		if fi, statErr := os.Lstat(full); statErr == nil && fi.Mode().IsRegular() {
			_ = os.Remove(full)
		}
	}
}

func (m *Manager) launchRun(ctx context.Context, task Task, run TaskRun, bot BotSpec, reg *ScopeRegistry) {
	eff, err := ResolveEffectivePolicy(m.cfg, bot, task.PermissionGrant, task.RuntimeOverride)
	if err != nil {
		m.failRunAndMaybeRetry(ctx, task, run, bot, fmt.Sprintf("policy error: %v", err))
		return
	}

	token := mintRunToken()
	tokenFile, err := m.writeRunTokenFile(run.ID, token)
	if err != nil {
		m.failRunAndMaybeRetry(ctx, task, run, bot, fmt.Sprintf("mint run token file: %v", err))
		return
	}

	allowedEmits := make(map[string]bool, len(bot.Emits))
	for _, e := range bot.Emits {
		allowedEmits[e] = true
	}
	baseMaxHops := bot.Budget.MaxHops
	if baseMaxHops <= 0 {
		baseMaxHops = defaultMaxHops
	}
	extraHops := task.ExtraHops
	if extraHops < 0 {
		extraHops = 0
	}
	maxHops := baseMaxHops + extraHops

	var (
		runCtx        context.Context
		cancelTimeout context.CancelFunc
		deadlineUnix  int64
	)
	if eff.TimeoutSec > 0 {
		startedAt := run.StartedAt
		if startedAt <= 0 {
			startedAt = m.nowFunc().Unix()
		}
		deadlineUnix = startedAt + int64(eff.TimeoutSec)
		runCtx, cancelTimeout = context.WithTimeout(ctx, time.Duration(eff.TimeoutSec)*time.Second)
	} else {
		runCtx, cancelTimeout = context.WithCancel(ctx)
	}
	rc := &RunTokenContext{
		Token:              token,
		TokenFile:          tokenFile,
		RunID:              run.ID,
		TaskID:             task.ID,
		BotID:              bot.ID,
		ScopeRoot:          bot.ScopeRoot,
		RootID:             task.RootID,
		HopCount:           task.HopCount,
		MaxHops:            maxHops,
		CanEmit:            eff.EmitTasks,
		AllowedEmits:       allowedEmits,
		CanNotify:          eff.NotifyOwner,
		WorkspaceMode:      eff.WorkspaceMode,
		ProjectRoot:        task.ProjectRoot,
		CLI:                eff.CLI,
		State:              runStateActive,
		GateCommands:       append([]CommandGateSpec(nil), bot.Gates.Commands...),
		ApprovalOnComplete: eff.ApprovalOnComplete,
		MaxRetries:         bot.Budget.MaxRetries,
		Attempt:            run.Attempt,
		DeadlineUnix:       deadlineUnix,
		CancelTimeout:      cancelTimeout,
	}

	// Register run BEFORE provisioning worktree so CancelTask/ModeReadOnly can always find & abort it.
	m.mu.Lock()
	m.tokens[token] = rc
	m.runsByID[run.ID] = rc
	m.mu.Unlock()

	patch := buildRuntimeConfigPatch(eff)

	allowLocalFallback := m.hasApprovedLocalFallback(ctx, task.ID, run.Attempt)
	if allowLocalFallback {
		_, _ = m.store.AppendEvent(ctx, TaskEvent{
			TaskID:  task.ID,
			RunID:   run.ID,
			Kind:    "lifecycle",
			Summary: fmt.Sprintf("Owner approved one-shot local branch fallback for attempt %d after remote fetch failure", run.Attempt),
			Detail:  map[string]any{"local_fallback": true, "attempt": run.Attempt},
		})
	}
	var resolvedBase ResolvedBase

	wantResume := !allowLocalFallback && run.Attempt > 1 &&
		task.NextAttemptMode != RetryStrategyFresh &&
		(task.NextAttemptMode == RetryStrategyResume || bot.Budget.EffectiveRetryStrategy() == RetryStrategyResume)
	if wantResume {
		if m.tryLaunchResumeInPlace(ctx, runCtx, task, run, bot, reg, eff, rc, patch) {
			return
		}
	}

	workDir := ""
	branchName := ""
	wtPath := ""
	wtInherited := false
	ephemeralDir := ""

	switch eff.WorkspaceMode {
	case WorkspaceWorktree:
		if task.ProjectRoot == "" {
			m.failRunAndMaybeRetry(ctx, task, run, bot, "worktree mode requires a git project_root")
			return
		}
		baseBranch := m.resolveBaseBranch(ctx, task)
		wtSlug := task.ID
		if run.Attempt > 1 {
			wtSlug = fmt.Sprintf("%s-a%d", task.ID, run.Attempt)
		}
		wtPath, branchName, err = m.wt.Provision(runCtx, task.ProjectRoot, bot.ID, wtSlug, baseBranch, bot.Workspace.SharedPaths,
			WithAllowLocalFallback(allowLocalFallback), WithResolvedBase(&resolvedBase))
		if err != nil {
			var fetchErr *ErrRemoteFetchFailed
			if errors.As(err, &fetchErr) {
				m.handleRemoteFetchFailed(ctx, task, run, bot, eff, fetchErr)
				return
			}
			m.failRunAndMaybeRetry(ctx, task, run, bot, fmt.Sprintf("worktree provision failed: %v", err))
			return
		}
		_ = m.tryReserveWorktree(runCtx, wtPath, run.ID)
		workDir = wtPath
		_, _ = m.store.AppendEvent(ctx, TaskEvent{
			TaskID:  task.ID,
			RunID:   run.ID,
			Kind:    "lifecycle",
			Summary: fmt.Sprintf("Worktree provisioned on branch %s", branchName),
			Detail: map[string]any{
				"worktree_path": wtPath,
				"branch":        branchName,
				"base_ref":      resolvedBase.Ref,
				"base_commit":   resolvedBase.Commit,
			},
		})
	case WorkspaceBranchWorktree:
		if task.ProjectRoot == "" || !isValidGitWorktree(runCtx, task.ProjectRoot) {
			m.failRunAndMaybeRetry(ctx, task, run, bot, "branch_worktree mode requires a git project_root")
			return
		}
		var groupCtx map[string]any
		if task.TaskGroupID != "" {
			if tg, gErr := m.store.GetTaskGroup(ctx, task.TaskGroupID); gErr == nil && tg != nil {
				groupCtx = tg.Context
			}
		}
		targetBranch, createFrom := ResolveTargetBranch(bot, task, groupCtx)
		if targetBranch == "" {
			m.failRunAndMaybeRetry(ctx, task, run, bot, "branch_worktree mode could not resolve target branch from task fields or task group context")
			return
		}
		wtSlug := task.ID
		if run.Attempt > 1 {
			wtSlug = fmt.Sprintf("%s-a%d", task.ID, run.Attempt)
		}
		wtPath, branchName, err = m.wt.ProvisionBranch(runCtx, task.ProjectRoot, wtSlug, targetBranch, createFrom, bot.Workspace.SharedPaths,
			WithAllowLocalFallback(allowLocalFallback), WithResolvedBase(&resolvedBase))
		if err != nil {
			var checkedOutErr *ErrBranchCheckedOut
			if errors.As(err, &checkedOutErr) {
				m.handleBranchCheckedOut(ctx, task, run, bot, eff, checkedOutErr)
				return
			}
			var fetchErr *ErrRemoteFetchFailed
			if errors.As(err, &fetchErr) {
				m.handleRemoteFetchFailed(ctx, task, run, bot, eff, fetchErr)
				return
			}
			m.failRunAndMaybeRetry(ctx, task, run, bot, fmt.Sprintf("branch_worktree provision failed: %v", err))
			return
		}
		_ = m.tryReserveWorktree(runCtx, wtPath, run.ID)
		workDir = wtPath
		// Persist worktree_path immediately so a racing abortActiveRun can release it before FinishRun.
		_ = m.store.UpdateRunDetails(ctx, run.ID, eff.CLI, "", wtPath, branchName, wtInherited)
		_, _ = m.store.AppendEvent(ctx, TaskEvent{
			TaskID:  task.ID,
			RunID:   run.ID,
			Kind:    "lifecycle",
			Summary: fmt.Sprintf("Branch worktree provisioned on %s", branchName),
			Detail: map[string]any{
				"worktree_path": wtPath,
				"branch":        branchName,
				"mode":          WorkspaceBranchWorktree,
				"base_ref":      resolvedBase.Ref,
				"base_commit":   resolvedBase.Commit,
			},
		})
	case WorkspaceInheritWorktree:
		if task.ProjectRoot == "" {
			m.failRunAndMaybeRetry(ctx, task, run, bot, "inherit_worktree mode requires a git project_root")
			return
		}
		var fallbackReason string
		wtPath, branchName, wtInherited, fallbackReason, err = m.resolveInheritedWorktree(runCtx, task, run, bot, allowLocalFallback, &resolvedBase)
		if err != nil {
			var fetchErr *ErrRemoteFetchFailed
			if errors.As(err, &fetchErr) {
				m.handleRemoteFetchFailed(ctx, task, run, bot, eff, fetchErr)
				return
			}
			m.failRunAndMaybeRetry(ctx, task, run, bot, fmt.Sprintf("inherit_worktree provision failed: %v", err))
			return
		}
		workDir = wtPath
		if wtInherited {
			_, _ = m.store.AppendEvent(ctx, TaskEvent{
				TaskID:  task.ID,
				RunID:   run.ID,
				Kind:    "lifecycle",
				Summary: fmt.Sprintf("Attached to parent worktree (branch %s)", branchName),
				Detail: map[string]any{
					"worktree_path": wtPath,
					"branch":        branchName,
					"inherited":     true,
					"base_ref":      resolvedBase.Ref,
					"base_commit":   resolvedBase.Commit,
				},
			})
		} else {
			_, _ = m.store.AppendEvent(ctx, TaskEvent{
				TaskID:  task.ID,
				RunID:   run.ID,
				Kind:    "lifecycle",
				Summary: fmt.Sprintf("Parent worktree unavailable (%s); provisioned detached fallback worktree at %s", fallbackReason, branchName),
				Detail: map[string]any{
					"worktree_path":   wtPath,
					"branch":          branchName,
					"inherited":       false,
					"fallback_reason": fallbackReason,
					"base_ref":        resolvedBase.Ref,
					"base_commit":     resolvedBase.Commit,
				},
			})
		}
	case WorkspaceNone:
		// Never expose ~/.hydra (or ~/.actrl) as workspace; use an isolated empty ephemeral sandbox directory.
		ephemeralDir, err = os.MkdirTemp("", "hydra-ws-*")
		if err != nil {
			m.failRunAndMaybeRetry(ctx, task, run, bot, fmt.Sprintf("create ephemeral workspace: %v", err))
			return
		}
		_ = os.Chmod(ephemeralDir, 0o700)
		workDir = ephemeralDir
	case WorkspaceReadOnly, WorkspaceDirect:
		if task.ProjectRoot != "" {
			if !m.isPathAllowed(task.ProjectRoot) {
				m.failRunAndMaybeRetry(ctx, task, run, bot, "project_root outside allowed_roots")
				return
			}
			workDir = task.ProjectRoot
		} else {
			ephemeralDir, err = os.MkdirTemp("", "hydra-ws-*")
			if err != nil {
				m.failRunAndMaybeRetry(ctx, task, run, bot, fmt.Sprintf("create ephemeral workspace: %v", err))
				return
			}
			_ = os.Chmod(ephemeralDir, 0o700)
			workDir = ephemeralDir
		}
	}

	verifyClean, baseHEAD, baseStatus := captureReadOnlyBaseline(runCtx, eff.WorkspaceMode, workDir)
	m.mu.Lock()
	stillActive := m.runsByID[run.ID] == rc && rc.State == runStateActive
	if stillActive {
		rc.WorkDir = workDir
		rc.BranchName = branchName
		rc.WorktreeInherited = wtInherited
		rc.VerifyCleanTree = verifyClean
		rc.BaselineGitHEAD = baseHEAD
		rc.BaselineGitStatus = baseStatus
		rc.EphemeralDir = ephemeralDir
		rc.BaseRef = resolvedBase.Ref
		rc.BaseCommit = resolvedBase.Commit
	}
	m.mu.Unlock()

	if !stillActive || m.isReadOnly() {
		if wtPath != "" {
			m.releaseWorktree(wtPath, run.ID)
			if eff.WorkspaceMode == WorkspaceBranchWorktree {
				m.releaseBranchWorktreeIfClean(context.WithoutCancel(m.baseCtx), task.ID, run.ID)
			}
		}
		if ephemeralDir != "" {
			_ = os.RemoveAll(ephemeralDir)
		}
		m.revokeRun(run.ID, true)
		return
	}

	_, _ = m.store.AppendEvent(ctx, TaskEvent{
		TaskID:  task.ID,
		RunID:   run.ID,
		Kind:    "lifecycle",
		Summary: fmt.Sprintf("Claimed by %s (%s, attempt %d)", bot.ID, eff.CLI, run.Attempt),
	})

	if wtPath != "" || branchName != "" {
		_ = m.store.UpdateRunDetails(ctx, run.ID, eff.CLI, "", wtPath, branchName, wtInherited)
	}

	preamble := m.buildBotPreamble(task, run, bot, reg, rc)

	sessionID, _, rpcErr := m.rt.CreateSession(runCtx, eff.CLI, workDir, runtime.PromptInput{Text: preamble}, patch)
	if rpcErr != nil {
		if m.isShuttingDown() {
			return
		}
		m.failRunAndMaybeRetry(ctx, task, run, bot, fmt.Sprintf("runtime CreateSession failed: %s", rpcErr.Message))
		return
	}

	sKey := runtime.SessionKey{AgentType: eff.CLI, SessionID: sessionID}
	m.mu.Lock()
	if m.runsByID[run.ID] != rc || rc.State == runStateClosed {
		m.mu.Unlock()
		// Run was cancelled or completed while CreateSession was in flight: close orphan session immediately.
		m.rt.CloseSession(context.WithoutCancel(m.baseCtx), eff.CLI, sessionID)
		return
	}
	rc.SessionID = sessionID
	rc.WatchdogTask = task
	rc.WatchdogRun = run
	rc.WatchdogBot = bot
	if eff.TimeoutSec > 0 && rc.TimeoutSec == 0 {
		rc.TimeoutSec = eff.TimeoutSec
	}
	m.runsBySession[sKey] = rc
	detaching := m.shuttingDown
	m.mu.Unlock()

	// Use a non-cancelled context so a concurrent DetachShutdown never drops the
	// session binding / checkpoint for an already-created live broker session.
	persistCtx := context.WithoutCancel(ctx)
	_ = m.store.UpdateRunDetails(persistCtx, run.ID, eff.CLI, sessionID, wtPath, branchName, wtInherited)
	m.persistRunCheckpointForContext(persistCtx, rc)
	_ = m.store.UpdateTaskRunBinding(persistCtx, task.ID, run.ID, sessionID, branchName, eff.CLI)

	if detaching {
		return
	}
	if updated, err := m.store.GetTask(ctx, task.ID); err == nil {
		m.emitTaskUpdated(*updated)
	}

	m.startRunTimeoutWatchdog(runCtx, task, run, bot, rc, eff.TimeoutSec)
}

func buildRuntimeConfigPatch(eff EffectivePolicy) runtime.ConfigPatch {
	patch := runtime.ConfigPatch{
		UseBotBroker: true,
	}
	switch eff.CLIPermission {
	case CLIPermFullAccess:
		v := "full-access"
		patch.PermissionMode = &v
		patch.AutoApproveTools = true
		patch.ToolApprovalMode = runtime.ToolApprovalAll
	case CLIPermWorkspaceWrite:
		v := "default"
		patch.PermissionMode = &v
		patch.AutoApproveTools = true
		patch.ToolApprovalMode = runtime.ToolApprovalAll
	default:
		v := "default"
		patch.PermissionMode = &v
	}
	if eff.Model != "" {
		v := eff.Model
		patch.Model = &v
	}
	if eff.Effort != "" {
		v := eff.Effort
		patch.Effort = &v
	}
	if eff.AgentMode != "" {
		v := eff.AgentMode
		patch.AgentMode = &v
	}
	return patch
}

func captureReadOnlyBaseline(ctx context.Context, workspaceMode, workDir string) (verify bool, head, status string) {
	if (workspaceMode != WorkspaceReadOnly && workspaceMode != WorkspaceInheritWorktree) || strings.TrimSpace(workDir) == "" {
		return false, "", ""
	}
	if !isValidGitWorktree(ctx, workDir) {
		return false, "", ""
	}
	headOut, hErr := exec.CommandContext(ctx, "git", "-C", workDir, "rev-parse", "HEAD").Output()
	stOut, sErr := exec.CommandContext(ctx, "git", "-C", workDir, "status", "--porcelain=v1").Output()
	if hErr != nil || sErr != nil {
		return false, "", ""
	}
	return true, strings.TrimSpace(string(headOut)), string(stOut)
}

func gitRefMatchesWorktree(ctx context.Context, repoRoot, wtDir, wantBranch string) bool {
	wantBranch = strings.TrimSpace(wantBranch)
	if wantBranch == "" {
		return true
	}
	if err := validateGitRef(wantBranch); err != nil {
		return false
	}
	curBranchOut, err := exec.CommandContext(ctx, "git", "-C", wtDir, "rev-parse", "--abbrev-ref", "HEAD").Output()
	if err == nil && strings.TrimSpace(string(curBranchOut)) == wantBranch {
		return true
	}
	wtHead, err1 := exec.CommandContext(ctx, "git", "-C", wtDir, "rev-parse", "HEAD").Output()
	wantHead, err2 := exec.CommandContext(ctx, "git", "-C", repoRoot, "rev-parse", wantBranch).Output()
	return err1 == nil && err2 == nil && strings.TrimSpace(string(wtHead)) != "" && strings.TrimSpace(string(wtHead)) == strings.TrimSpace(string(wantHead))
}

func (m *Manager) resolveBaseBranch(ctx context.Context, task Task) string {
	if b, ok := task.Fields["base_branch"].(string); ok && strings.TrimSpace(b) != "" {
		return strings.TrimSpace(b)
	}
	if task.TaskGroupID != "" {
		if tg, gErr := m.store.GetTaskGroup(ctx, task.TaskGroupID); gErr == nil && tg != nil {
			if b, ok := tg.Context["base_branch"].(string); ok && strings.TrimSpace(b) != "" {
				return strings.TrimSpace(b)
			}
		}
	}
	return "HEAD"
}

func (m *Manager) resolveInheritedWorktree(ctx context.Context, task Task, run TaskRun, bot BotSpec, allowLocalFallback bool, base *ResolvedBase) (wtPath, branchName string, inherited bool, fallbackReason string, err error) {
	wantBranch := ""
	if b, ok := task.Fields["branch"].(string); ok {
		wantBranch = strings.TrimSpace(b)
	}
	if task.ParentID == "" {
		fallbackReason = "no parent task"
	} else {
		parentRuns, pErr := m.store.ListRuns(ctx, task.ParentID)
		if pErr != nil || len(parentRuns) == 0 {
			fallbackReason = "parent task has no runs"
		} else {
			var parentWT, parentBranch string
			for i := len(parentRuns) - 1; i >= 0; i-- {
				if strings.TrimSpace(parentRuns[i].WorktreePath) != "" {
					parentWT = parentRuns[i].WorktreePath
					parentBranch = parentRuns[i].BranchName
					break
				}
			}
			switch {
			case parentWT == "":
				fallbackReason = "parent task had no worktree"
			case m.validateResumableWorktree(parentWT) != nil || !isValidGitWorktree(ctx, parentWT):
				fallbackReason = "parent worktree missing or invalid on disk"
			case wantBranch != "" && !gitRefMatchesWorktree(ctx, task.ProjectRoot, parentWT, wantBranch):
				fallbackReason = fmt.Sprintf("parent worktree HEAD does not match branch %q", wantBranch)
			default:
				if !m.tryReserveWorktree(ctx, parentWT, run.ID) {
					fallbackReason = "parent worktree is actively reserved by another run"
				} else {
					resolvedBranch := parentBranch
					if wantBranch != "" {
						resolvedBranch = wantBranch
					}
					if base != nil {
						base.Ref, base.Commit = m.parentWorktreeBase(ctx, task.ParentID, parentWT)
						if base.Ref == "" && wantBranch == "" {
							if bb := m.resolveBaseBranch(ctx, task); bb != "HEAD" {
								base.Ref = "origin/" + bb
							}
						}
					}
					return parentWT, resolvedBranch, true, "", nil
				}
			}
		}
	}

	targetRef := wantBranch
	if targetRef == "" {
		targetRef = m.resolveBaseBranch(ctx, task)
	}
	wtSlug := task.ID
	if run.Attempt > 1 {
		wtSlug = fmt.Sprintf("%s-a%d", task.ID, run.Attempt)
	}
	wtDir, provErr := m.wt.ProvisionDetached(ctx, task.ProjectRoot, wtSlug, targetRef, bot.Workspace.SharedPaths,
		WithAllowLocalFallback(allowLocalFallback), WithResolvedBase(base))
	if provErr != nil {
		return "", "", false, fallbackReason, provErr
	}
	_ = m.tryReserveWorktree(ctx, wtDir, run.ID)
	return wtDir, targetRef, false, fallbackReason, nil
}

func (m *Manager) parentWorktreeBase(ctx context.Context, parentID, parentWT string) (string, string) {
	if events, err := m.store.ListEvents(ctx, parentID, 200); err == nil {
		for i := len(events) - 1; i >= 0; i-- {
			ev := events[i]
			if ev.Kind != "lifecycle" || ev.Detail == nil {
				continue
			}
			if ref, ok := ev.Detail["base_ref"].(string); ok && ref != "" {
				commit, _ := ev.Detail["base_commit"].(string)
				return ref, commit
			}
		}
	}
	commit, _ := revParseCommit(ctx, parentWT, "HEAD")
	return "", commit
}

func normalizeWorktreeKey(wtPath string) string {
	canon := filepath.Clean(strings.TrimSpace(wtPath))
	if canon == "" {
		return ""
	}
	if abs, err := filepath.Abs(canon); err == nil {
		canon = filepath.Clean(abs)
	}
	if eval, err := filepath.EvalSymlinks(canon); err == nil {
		canon = filepath.Clean(eval)
	}
	return canon
}

// isWorktreeBusy checks both in-memory reservations and persisted active runs (fail-closed on DB error).
func (m *Manager) isWorktreeBusy(ctx context.Context, wtPath, ignoreRunID string) (bool, error) {
	key := normalizeWorktreeKey(wtPath)
	if key == "" {
		return false, nil
	}
	m.mu.Lock()
	holder := m.activeWorktrees[key]
	m.mu.Unlock()
	if holder != "" && holder != ignoreRunID {
		return true, nil
	}
	return m.store.HasActiveRunUsingWorktree(ctx, wtPath, ignoreRunID)
}

// tryReserveWorktree atomically reserves wtPath for runID after verifying no other active run holds it.
func (m *Manager) tryReserveWorktree(ctx context.Context, wtPath, runID string) bool {
	key := normalizeWorktreeKey(wtPath)
	if key == "" || runID == "" {
		return false
	}
	m.mu.Lock()
	if holder := m.activeWorktrees[key]; holder != "" && holder != runID {
		m.mu.Unlock()
		return false
	}
	// Optimistically reserve before releasing lock so concurrent callers cannot slip through TOCTOU.
	m.activeWorktrees[key] = runID
	m.mu.Unlock()

	busy, err := m.store.HasActiveRunUsingWorktree(ctx, wtPath, runID)
	if err != nil || busy {
		m.releaseWorktree(wtPath, runID)
		return false
	}
	return true
}

func (m *Manager) releaseWorktree(wtPath, runID string) {
	key := normalizeWorktreeKey(wtPath)
	if key == "" {
		return
	}
	m.mu.Lock()
	if m.activeWorktrees[key] == runID {
		delete(m.activeWorktrees, key)
	}
	m.mu.Unlock()
}

func (m *Manager) notifyChainDependentsBlocked(ctx context.Context, task Task, terminalReason string) {
	if task.RootID == "" || task.Superseded {
		return
	}
	deps, err := m.store.ListReadyChainDependentsByRoot(ctx, task.RootID)
	if err != nil || len(deps) == 0 {
		return
	}
	for _, depTask := range deps {
		ev, evErr := m.store.AppendEvent(ctx, TaskEvent{
			TaskID:  depTask.ID,
			Kind:    "lifecycle",
			Summary: fmt.Sprintf("Blocked: upstream chain task %s (%s) ended %s; retry upstream or cancel this task", task.ID, task.Type, terminalReason),
			Detail:  map[string]any{"blocking_task_id": task.ID, "blocking_root_id": task.RootID, "reason": terminalReason},
		})
		if evErr == nil && ev != nil {
			m.emitEvent(protocol.EventTaskEventAppended, ev)
		}
	}
}

func (m *Manager) startRunTimeoutWatchdog(runCtx context.Context, task Task, run TaskRun, bot BotSpec, rc *RunTokenContext, timeoutSec int) {
	m.mu.Lock()
	if m.shuttingDown || m.runsByID[run.ID] != rc || rc.State != runStateActive {
		m.mu.Unlock()
		return
	}
	rc.WatchdogTask = task
	rc.WatchdogRun = run
	rc.WatchdogBot = bot
	if timeoutSec > 0 && rc.TimeoutSec == 0 {
		rc.TimeoutSec = timeoutSec
	}
	if rc.WatchdogGen > 0 {
		m.mu.Unlock()
		return
	}
	rc.WatchdogGen++
	gen := rc.WatchdogGen
	m.wg.Add(1)
	m.mu.Unlock()
	m.spawnWatchdogGoroutine(runCtx, task, run, bot, rc, timeoutSec, gen)
}

func (m *Manager) spawnWatchdogGoroutine(runCtx context.Context, task Task, run TaskRun, bot BotSpec, rc *RunTokenContext, timeoutSec int, gen uint64) {
	go func() {
		defer m.wg.Done()
		<-runCtx.Done()
		if !errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return
		}
		m.mu.Lock()
		active := !m.shuttingDown && m.runsByID[run.ID] == rc && rc.State != runStateClosed && rc.WatchdogGen == gen
		m.mu.Unlock()
		if !active {
			return
		}
		cli, sessID, existed, ok := m.revokeRunInternal(run.ID, false, true)
		if !ok || !existed {
			return
		}
		commitCtx := context.WithoutCancel(m.baseCtx)
		if sessID != "" && m.rt != nil {
			_ = m.rt.CancelTurn(commitCtx, cli, sessID)
			m.rt.CloseSession(commitCtx, cli, sessID)
		}
		m.releaseBranchWorktreeIfClean(commitCtx, task.ID, run.ID)
		_ = m.store.FinishRun(commitCtx, run.ID, RunStatusInterrupted, "run timed out")
		m.finalizeFailedRun(commitCtx, task, run, bot, RunStatusInterrupted, false, fmt.Sprintf("run exceeded timeout (%ds)", timeoutSec))
	}()
}

// pauseRunTimeoutWatchdog suspends the short execution deadline while a Bot run is
// paused in TaskStatusNeedsYou waiting for human interaction approval/input,
// replacing it with the generous HumanWaitTimeout bound (default 24h).
func (m *Manager) pauseRunTimeoutWatchdog(rc *RunTokenContext) {
	if rc == nil {
		return
	}
	m.mu.Lock()
	if m.shuttingDown || m.runsByID[rc.RunID] != rc || rc.State != runStateActive || rc.WatchdogPaused {
		m.mu.Unlock()
		return
	}
	var rem time.Duration
	if rc.DeadlineUnix > 0 {
		rem = time.Duration(rc.DeadlineUnix-m.nowFunc().Unix()) * time.Second
		if rem <= 0 {
			rem = 30 * time.Second
		}
	} else if rc.TimeoutSec > 0 {
		rem = time.Duration(rc.TimeoutSec) * time.Second
	}
	oldCancel := rc.CancelTimeout
	rc.WatchdogPaused = true
	rc.WatchdogRemaining = rem
	rc.WatchdogGen++
	gen := rc.WatchdogGen
	waitTimeout := m.opts.HumanWaitTimeout
	if waitTimeout <= 0 {
		waitTimeout = defaultHumanWaitTimeout
	}
	waitCtx, waitCancel := context.WithTimeout(m.baseCtx, waitTimeout)
	rc.CancelTimeout = waitCancel
	task := rc.WatchdogTask
	run := rc.WatchdogRun
	bot := rc.WatchdogBot
	hasMeta := run.ID != ""
	if hasMeta {
		m.wg.Add(1)
	}
	m.mu.Unlock()

	if oldCancel != nil {
		oldCancel()
	}
	if hasMeta {
		m.spawnWatchdogGoroutine(waitCtx, task, run, bot, rc, int(waitTimeout.Seconds()), gen)
	}
}

// resumeRunTimeoutWatchdog restores the saved execution timeout after a human
// interaction is resolved and the Bot run returns to TaskStatusRunning.
func (m *Manager) resumeRunTimeoutWatchdog(rc *RunTokenContext) {
	if rc == nil {
		return
	}
	m.mu.Lock()
	if m.shuttingDown || m.runsByID[rc.RunID] != rc || rc.State != runStateActive || !rc.WatchdogPaused {
		m.mu.Unlock()
		return
	}
	oldCancel := rc.CancelTimeout
	rem := rc.WatchdogRemaining
	rc.WatchdogPaused = false
	rc.WatchdogRemaining = 0
	rc.WatchdogGen++
	gen := rc.WatchdogGen
	task := rc.WatchdogTask
	run := rc.WatchdogRun
	bot := rc.WatchdogBot
	timeoutSec := rc.TimeoutSec
	var runCtx context.Context
	var spawn bool
	if rem > 0 && run.ID != "" {
		rc.DeadlineUnix = m.nowFunc().Add(rem).Unix()
		var newCancel context.CancelFunc
		runCtx, newCancel = context.WithTimeout(m.baseCtx, rem)
		rc.CancelTimeout = newCancel
		if timeoutSec <= 0 {
			timeoutSec = int(rem.Seconds())
		}
		m.wg.Add(1)
		spawn = true
	} else {
		rc.CancelTimeout = nil
	}
	m.mu.Unlock()

	if oldCancel != nil {
		oldCancel()
	}
	if spawn {
		m.spawnWatchdogGoroutine(runCtx, task, run, bot, rc, timeoutSec, gen)
	}
}

func isValidGitWorktree(ctx context.Context, dir string) bool {
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--is-inside-work-tree")
	out, err := cmd.Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

// tryLaunchResumeInPlace attempts to continue a retried run inside the previous attempt's
// worktree and native runtime session (Level 1). If the existing worktree is intact but the
// prior session cannot be reopened, it falls back to starting a fresh session inside the SAME
// worktree so half-finished edits are preserved (Level 2). Returns false only when the caller
// should proceed with a clean fresh worktree / session provision in this same attempt.
func (m *Manager) tryLaunchResumeInPlace(
	ctx context.Context,
	runCtx context.Context,
	task Task,
	run TaskRun,
	bot BotSpec,
	reg *ScopeRegistry,
	eff EffectivePolicy,
	rc *RunTokenContext,
	patch runtime.ConfigPatch,
) bool {
	runs, err := m.store.ListRuns(ctx, task.ID)
	if err != nil {
		return false
	}
	var prevRun *TaskRun
	for i := len(runs) - 1; i >= 0; i-- {
		if runs[i].ID == run.ID {
			continue
		}
		if strings.TrimSpace(runs[i].WorktreePath) != "" || strings.TrimSpace(runs[i].SessionID) != "" {
			cp := runs[i]
			prevRun = &cp
			break
		}
	}
	if prevRun == nil {
		return false
	}

	workDir := ""
	wtPath := ""
	branchName := prevRun.BranchName
	ephemeralDir := ""
	worktreeValid := false
	wtInherited := prevRun.WorktreeInherited

	switch eff.WorkspaceMode {
	case WorkspaceWorktree, WorkspaceBranchWorktree:
		if strings.TrimSpace(prevRun.WorktreePath) == "" ||
			m.validateResumableWorktree(prevRun.WorktreePath) != nil ||
			!isValidGitWorktree(runCtx, prevRun.WorktreePath) {
			_, _ = m.store.AppendEvent(ctx, TaskEvent{
				TaskID:  task.ID,
				RunID:   run.ID,
				Kind:    "lifecycle",
				Summary: "Prior worktree unavailable or invalid; falling back to fresh worktree",
			})
			return false
		}
		if !m.tryReserveWorktree(runCtx, prevRun.WorktreePath, run.ID) {
			_, _ = m.store.AppendEvent(ctx, TaskEvent{
				TaskID:  task.ID,
				RunID:   run.ID,
				Kind:    "lifecycle",
				Summary: "Prior worktree actively in use by another run; falling back to fresh worktree",
			})
			return false
		}
		wtPath = prevRun.WorktreePath
		workDir = wtPath
		worktreeValid = true
		wtInherited = false
	case WorkspaceInheritWorktree:
		if strings.TrimSpace(prevRun.WorktreePath) == "" ||
			m.validateResumableWorktree(prevRun.WorktreePath) != nil ||
			!isValidGitWorktree(runCtx, prevRun.WorktreePath) {
			return false
		}
		if !m.tryReserveWorktree(runCtx, prevRun.WorktreePath, run.ID) {
			return false
		}
		wtPath = prevRun.WorktreePath
		workDir = wtPath
		worktreeValid = true
	case WorkspaceNone:
		ephemeralDir, err = os.MkdirTemp("", "hydra-ws-*")
		if err != nil {
			return false
		}
		_ = os.Chmod(ephemeralDir, 0o700)
		workDir = ephemeralDir
	case WorkspaceReadOnly, WorkspaceDirect:
		if task.ProjectRoot != "" {
			if !m.isPathAllowed(task.ProjectRoot) {
				return false
			}
			workDir = task.ProjectRoot
		} else {
			ephemeralDir, err = os.MkdirTemp("", "hydra-ws-*")
			if err != nil {
				return false
			}
			_ = os.Chmod(ephemeralDir, 0o700)
			workDir = ephemeralDir
		}
	default:
		return false
	}

	verifyClean, baseHEAD, baseStatus := captureReadOnlyBaseline(runCtx, eff.WorkspaceMode, workDir)
	m.mu.Lock()
	stillActive := m.runsByID[run.ID] == rc && rc.State == runStateActive
	if stillActive {
		rc.WorkDir = workDir
		rc.BranchName = branchName
		rc.WorktreeInherited = wtInherited
		rc.VerifyCleanTree = verifyClean
		rc.BaselineGitHEAD = baseHEAD
		rc.BaselineGitStatus = baseStatus
		rc.EphemeralDir = ephemeralDir
	}
	m.mu.Unlock()
	if !stillActive || m.isReadOnly() {
		if wtPath != "" {
			m.releaseWorktree(wtPath, run.ID)
		}
		if ephemeralDir != "" {
			_ = os.RemoveAll(ephemeralDir)
		}
		m.revokeRun(run.ID, true)
		return true
	}

	// Level 1: Reuse existing session + existing workspace.
	manualResume := task.NextAttemptMode == RetryStrategyResume
	resumeNote := strings.TrimSpace(task.ResumeNote)
	if strings.TrimSpace(prevRun.SessionID) != "" && prevRun.AgentType == eff.CLI {
		sKey := runtime.SessionKey{AgentType: eff.CLI, SessionID: prevRun.SessionID}
		m.mu.Lock()
		if m.runsByID[run.ID] != rc || rc.State == runStateClosed {
			m.mu.Unlock()
			return true
		}
		var reclaimedDS *drainingSession
		if ds := m.drainingSessions[sKey]; ds != nil {
			delete(m.drainingSessions, sKey)
			reclaimedDS = ds
		}
		rc.SessionID = prevRun.SessionID
		rc.WatchdogTask = task
		rc.WatchdogRun = run
		rc.WatchdogBot = bot
		if eff.TimeoutSec > 0 && rc.TimeoutSec == 0 {
			rc.TimeoutSec = eff.TimeoutSec
		}
		m.runsBySession[sKey] = rc
		m.mu.Unlock()

		if reclaimedDS != nil {
			var oldEph string
			reclaimedDS.closeOnce.Do(func() {
				oldEph = reclaimedDS.ephDir
			})
			reclaimedDS.signal()
			if oldEph != "" {
				_ = os.RemoveAll(oldEph)
			}
		}

		promptNote := resumeNote
		if promptNote == "" && !manualResume {
			promptNote = "Automatic in-place resume after previous attempt ended"
		}
		resumePrompt := m.buildResumePrompt(task, run, *prevRun, rc, promptNote)
		if rpcErr := m.rt.SendPrompt(runCtx, eff.CLI, prevRun.SessionID, workDir, runtime.PromptInput{Text: resumePrompt}, patch); rpcErr == nil {
			m.mu.Lock()
			detaching := m.shuttingDown
			m.mu.Unlock()
			persistCtx := context.WithoutCancel(ctx)
			_ = m.store.UpdateRunDetails(persistCtx, run.ID, eff.CLI, prevRun.SessionID, wtPath, branchName, wtInherited)
			m.persistRunCheckpointForContext(persistCtx, rc)
			_ = m.store.UpdateTaskRunBinding(persistCtx, task.ID, run.ID, prevRun.SessionID, branchName, eff.CLI)
			evSummary := fmt.Sprintf("Auto-resumed in-place (attempt %d, session %s)", run.Attempt, prevRun.SessionID)
			if manualResume {
				evSummary = fmt.Sprintf("Resumed in-place (attempt %d, session %s)", run.Attempt, prevRun.SessionID)
			}
			_, _ = m.store.AppendEvent(persistCtx, TaskEvent{
				TaskID:  task.ID,
				RunID:   run.ID,
				Kind:    "lifecycle",
				Summary: evSummary,
				Detail:  map[string]any{"worktree_path": wtPath, "branch": branchName, "session_id": prevRun.SessionID},
			})
			if detaching {
				return true
			}
			if updated, getErr := m.store.GetTask(ctx, task.ID); getErr == nil {
				m.emitTaskUpdated(*updated)
			}
			m.startRunTimeoutWatchdog(runCtx, task, run, bot, rc, eff.TimeoutSec)
			return true
		} else {
			m.mu.Lock()
			if m.runsBySession[sKey] == rc {
				delete(m.runsBySession, sKey)
			}
			if rc.SessionID == prevRun.SessionID {
				rc.SessionID = ""
			}
			m.mu.Unlock()
			if reclaimedDS != nil && m.rt != nil {
				m.rt.CloseSession(context.WithoutCancel(m.baseCtx), eff.CLI, prevRun.SessionID)
			}
			_, _ = m.store.AppendEvent(ctx, TaskEvent{
				TaskID:  task.ID,
				RunID:   run.ID,
				Kind:    "lifecycle",
				Summary: "In-place session resume failed (" + truncateUTF8(rpcErr.Message, 180) + "); falling back",
			})
		}
	}

	// Level 2: Existing worktree is valid, so preserve its edits with a fresh native session.
	if worktreeValid && wtPath != "" {
		_, _ = m.store.AppendEvent(ctx, TaskEvent{
			TaskID:  task.ID,
			RunID:   run.ID,
			Kind:    "lifecycle",
			Summary: fmt.Sprintf("Claimed by %s (%s, attempt %d, reusing existing worktree %s)", bot.ID, eff.CLI, run.Attempt, branchName),
		})
		preamble := m.buildBotPreamble(task, run, bot, reg, rc) +
			"\n## Existing Worktree Continuation\n" +
			"You are continuing inside the existing worktree from the prior attempt (the previous CLI session could not be resumed).\n" +
			"Inspect `git status` and `git diff` first so you build directly on the existing edits instead of redoing work.\n"
		if resumeNote != "" {
			preamble += fmt.Sprintf("- Resume Note: %s\n", truncateUTF8(resumeNote, 600))
		}
		if wtPath != "" || branchName != "" {
			_ = m.store.UpdateRunDetails(ctx, run.ID, eff.CLI, "", wtPath, branchName, wtInherited)
		}
		sessionID, _, rpcErr := m.rt.CreateSession(runCtx, eff.CLI, workDir, runtime.PromptInput{Text: preamble}, patch)
		if rpcErr != nil {
			if m.isShuttingDown() {
				return true
			}
			m.failRunAndMaybeRetry(ctx, task, run, bot, fmt.Sprintf("runtime CreateSession failed: %s", rpcErr.Message))
			return true
		}
		sKey := runtime.SessionKey{AgentType: eff.CLI, SessionID: sessionID}
		m.mu.Lock()
		if m.runsByID[run.ID] != rc || rc.State == runStateClosed {
			m.mu.Unlock()
			m.rt.CloseSession(context.WithoutCancel(m.baseCtx), eff.CLI, sessionID)
			return true
		}
		rc.SessionID = sessionID
		rc.WatchdogTask = task
		rc.WatchdogRun = run
		rc.WatchdogBot = bot
		if eff.TimeoutSec > 0 && rc.TimeoutSec == 0 {
			rc.TimeoutSec = eff.TimeoutSec
		}
		m.runsBySession[sKey] = rc
		detaching := m.shuttingDown
		m.mu.Unlock()

		persistCtx := context.WithoutCancel(ctx)
		_ = m.store.UpdateRunDetails(persistCtx, run.ID, eff.CLI, sessionID, wtPath, branchName, wtInherited)
		m.persistRunCheckpointForContext(persistCtx, rc)
		_ = m.store.UpdateTaskRunBinding(persistCtx, task.ID, run.ID, sessionID, branchName, eff.CLI)
		if detaching {
			return true
		}
		if updated, getErr := m.store.GetTask(ctx, task.ID); getErr == nil {
			m.emitTaskUpdated(*updated)
		}
		m.startRunTimeoutWatchdog(runCtx, task, run, bot, rc, eff.TimeoutSec)
		return true
	}

	// Non-worktree mode where session resume failed: reset ephemeral dir and fall back to fresh CreateSession.
	if ephemeralDir != "" {
		m.mu.Lock()
		if rc.EphemeralDir == ephemeralDir {
			rc.EphemeralDir = ""
		}
		m.mu.Unlock()
		_ = os.RemoveAll(ephemeralDir)
	}
	return false
}

func (m *Manager) buildBotPreamble(task Task, run TaskRun, bot BotSpec, reg *ScopeRegistry, rc *RunTokenContext) string {
	var b strings.Builder
	b.WriteString("You are operating as an autonomous Hydra Bot.\n\n")
	if strings.TrimSpace(bot.SoulMD) != "" {
		b.WriteString("## Bot Role & Instructions (SOUL.md)\n")
		b.WriteString(strings.TrimSpace(bot.SoulMD))
		b.WriteString("\n\n")
	}
	b.WriteString("## Task Assignment\n")
	fmt.Fprintf(&b, "- Task ID: `%s` (Root: `%s`, Hop: %d, Attempt: %d)\n", task.ID, task.RootID, task.HopCount, run.Attempt)
	fmt.Fprintf(&b, "- Type: `%s`\n", task.Type)
	fmt.Fprintf(&b, "- Title: %s\n", task.Title)
	if task.ProjectRoot != "" {
		fmt.Fprintf(&b, "- Project Root: `%s`\n", task.ProjectRoot)
	}
	if rc.WorkDir != "" {
		fmt.Fprintf(&b, "- Working Directory: `%s`\n", rc.WorkDir)
	}
	if rc.BranchName != "" {
		switch {
		case rc.WorktreeInherited:
			fmt.Fprintf(&b, "- Inherited Read-Only Worktree Branch: `%s` (inspect/test only; do NOT modify files or switch branches)\n", rc.BranchName)
		case rc.WorkspaceMode == WorkspaceBranchWorktree:
			fmt.Fprintf(&b, "- Target Branch Worktree: `%s` (shared target branch; commit or clean working tree before completing)\n", rc.BranchName)
		default:
			fmt.Fprintf(&b, "- Isolated Branch: `%s`\n", rc.BranchName)
		}
	}
	if rc.BaseRef != "" {
		if rc.BaseCommit != "" {
			fmt.Fprintf(&b, "- Base Ref: `%s` (`%.12s`)\n", rc.BaseRef, rc.BaseCommit)
		} else {
			fmt.Fprintf(&b, "- Base Ref: `%s`\n", rc.BaseRef)
		}
	}
	if task.TaskGroupID != "" {
		if m.store != nil {
			if tg, gErr := m.store.GetTaskGroup(context.Background(), task.TaskGroupID); gErr == nil && tg != nil {
				fmt.Fprintf(&b, "- Task Group: %s (`%s`)\n", tg.Title, tg.ID)
				if desc := strings.TrimSpace(tg.Description); desc != "" {
					fmt.Fprintf(&b, "- Task Group Description: %s\n", truncatePreambleText(desc, maxTaskGroupDescBytes, "... (truncated)"))
				}
				if len(tg.Context) > 0 {
					keys := make([]string, 0, len(tg.Context))
					for k := range tg.Context {
						keys = append(keys, k)
					}
					sort.Strings(keys)
					parts := make([]string, 0, len(keys))
					for _, k := range keys {
						vb, _ := json.Marshal(tg.Context[k])
						parts = append(parts, fmt.Sprintf("%s=%s", k, truncateUTF8(string(vb), 120)))
					}
					fmt.Fprintf(&b, "- Task Group Context: %s\n", strings.Join(parts, ", "))
				}
			} else {
				fmt.Fprintf(&b, "- Task Group ID: `%s`\n", task.TaskGroupID)
			}
		} else {
			fmt.Fprintf(&b, "- Task Group ID: `%s`\n", task.TaskGroupID)
		}
	}
	if bot.MemoryPath != "" {
		fmt.Fprintf(&b, "- Persistent Memory File: `%s`\n", bot.MemoryPath)
	}
	if len(task.Fields) > 0 {
		fb, _ := json.MarshalIndent(task.Fields, "", "  ")
		b.WriteString("- Structured Fields:\n```json\n")
		b.Write(fb)
		b.WriteString("\n```\n")
	}
	if strings.TrimSpace(task.BodyMD) != "" {
		b.WriteString("\n### Task Specification\n")
		b.WriteString(task.BodyMD)
		b.WriteString("\n")
	}

	if run.Attempt > 1 && m.store != nil {
		if evs, err := m.store.ListEvents(context.Background(), task.ID, 50); err == nil {
			var failNotes []string
			for _, ev := range evs {
				if ev.Kind == "gate" || ev.Kind == "error" || ev.Kind == "ask" {
					failNotes = append(failNotes, fmt.Sprintf("- [%s] %s", ev.Kind, ev.Summary))
				}
			}
			if len(failNotes) > 0 {
				b.WriteString("\n### Prior Attempt Feedback\n")
				b.WriteString(strings.Join(failNotes, "\n"))
				b.WriteString("\n")
			}
		}
	}

	m.appendProvenanceContext(&b, task)

	b.WriteString("\n## Hydra Task Control CLI (Mandatory Protocol)\n")
	cliCmd, cliDisplay := m.resolveCLIBinary()
	prefix := m.runCLIPrefixFor(cliCmd, rc.TokenFile)
	fmt.Fprintf(&b, "- Report milestone: `%s task progress --message \"...\"`\n", prefix)
	if rc.CanEmit && len(bot.Emits) > 0 {
		fmt.Fprintf(&b, "- Stage downstream task (allowed types: %s): `%s task emit --type <type> --title \"...\" [--field k=v] [--body \"...\"]`\n",
			strings.Join(bot.Emits, ", "), prefix)
		if reg != nil {
			for _, et := range bot.Emits {
				if spec, ok := reg.TaskTypes[et]; ok && len(spec.Fields) > 0 {
					var fnames []string
					for fn, fs := range spec.Fields {
						reqMark := ""
						if fs.Required {
							reqMark = " (required)"
						}
						fnames = append(fnames, fmt.Sprintf("%s:%s%s", fn, fs.Type, reqMark))
					}
					sort.Strings(fnames)
					fmt.Fprintf(&b, "  - `%s` fields: %s\n", et, strings.Join(fnames, ", "))
				}
			}
		}
	}
	fmt.Fprintf(&b, "- Ask Owner / escalate blocker: `%s task ask --prompt \"...\" --option \"Approve\" --option \"Reject\"`\n", prefix)
	fmt.Fprintf(&b, "- Never call built-in interactive question tools (`ask_question`, `ask_user_question`, `requestUserInput`); always use `%s task ask` and stop the turn when Owner input is needed.\n", cliDisplay)
	fmt.Fprintf(&b, "- Complete task (REQUIRED when done): `%s task complete --summary \"...\" [--deliverable key=val]`\n", prefix)
	return b.String()
}

const (
	maxTaskGroupDescBytes = 1000
	maxOriginBodyBytes    = 4000
)

func truncatePreambleText(s string, maxBytes int, suffix string) string {
	if len(s) <= maxBytes {
		return s
	}
	return truncateUTF8(s, maxBytes) + suffix
}

func (m *Manager) appendProvenanceContext(b *strings.Builder, task Task) {
	if m.store == nil {
		return
	}
	isChildTask := task.ParentID != "" || (task.RootID != "" && task.RootID != task.ID)
	if !isChildTask {
		return
	}

	ctx := context.Background()
	var sec strings.Builder

	if task.RootID != "" && task.RootID != task.ID {
		if origin, err := m.store.GetTask(ctx, task.RootID); err == nil && origin != nil {
			sec.WriteString("\n#### Origin Task\n")
			fmt.Fprintf(&sec, "- ID: `%s`\n", origin.ID)
			fmt.Fprintf(&sec, "- Type: `%s`\n", origin.Type)
			fmt.Fprintf(&sec, "- Title: %s\n", origin.Title)
			if origin.CreatedBy != "" {
				fmt.Fprintf(&sec, "- Created By: `%s`\n", origin.CreatedBy)
			}
			if len(origin.Fields) > 0 {
				if fb, err := json.MarshalIndent(origin.Fields, "", "  "); err == nil {
					sec.WriteString("- Structured Fields:\n```json\n")
					sec.Write(fb)
					sec.WriteString("\n```\n")
				}
			}
			if body := strings.TrimSpace(origin.BodyMD); body != "" {
				sec.WriteString("- Specification:\n")
				sec.WriteString(truncatePreambleText(body, maxOriginBodyBytes, "\n... (truncated)"))
				sec.WriteString("\n")
			}
		}
	}

	if task.ParentID != "" {
		var parentLines []string
		if task.ParentID != task.RootID {
			if parent, err := m.store.GetTask(ctx, task.ParentID); err == nil && parent != nil {
				parentLines = append(parentLines, fmt.Sprintf("- Direct Parent Task: `%s` (`%s`) — %s", parent.ID, parent.Type, parent.Title))
			}
		}
		if runs, err := m.store.ListRuns(ctx, task.ParentID); err == nil && len(runs) > 0 {
			latestRun := runs[len(runs)-1]
			if latestRun.BotID != "" {
				parentLines = append(parentLines, fmt.Sprintf("- Direct Parent Bot: `%s`", latestRun.BotID))
			}
			if latestRun.BranchName != "" {
				parentLines = append(parentLines, fmt.Sprintf("- Direct Parent Run Branch: `%s`", latestRun.BranchName))
			}
		}
		if gateEv, err := m.store.GetLatestEventByKind(ctx, task.ParentID, "gate"); err == nil && gateEv != nil {
			if summary := strings.TrimSpace(gateEv.Summary); summary != "" {
				parentLines = append(parentLines, fmt.Sprintf("- Direct Parent Latest Gate: %s", summary))
			}
		}
		if len(parentLines) > 0 {
			sec.WriteString("\n#### Direct Parent Context\n")
			sec.WriteString(strings.Join(parentLines, "\n"))
			sec.WriteString("\n")
		}
	}

	if sec.Len() == 0 {
		return
	}

	b.WriteString("\n### System-Verified Reference Context (Read-Only, from tasks.db)\n")
	b.WriteString("The metadata below is recorded directly by Hydra from `tasks.db` and cannot be modified by upstream bots. Use it to cross-check upstream claims, original acceptance criteria, and parent run branch/gate state.\n")
	b.WriteString(sec.String())
}

// --- Bot Run Token APIs (invoked by restricted Run UDS server) ---

func (m *Manager) LookupRunToken(token string) (*RunTokenContext, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.shuttingDown {
		return nil, false
	}
	rc, ok := m.tokens[token]
	if !ok || rc.State == runStateClosed {
		return nil, false
	}
	return rc, true
}

func (m *Manager) RecordProgress(ctx context.Context, rc *RunTokenContext, message string) error {
	if err := m.checkWritable(); err != nil {
		return err
	}
	m.mu.Lock()
	active := rc.State == runStateActive
	m.mu.Unlock()
	if !active {
		return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "run is no longer active"}
	}
	ev, err := m.store.AppendEvent(ctx, TaskEvent{
		TaskID:  rc.TaskID,
		RunID:   rc.RunID,
		Kind:    "lifecycle",
		Summary: strings.TrimSpace(message),
	})
	if err != nil {
		return err
	}
	m.emitEvent(protocol.EventTaskEventAppended, ev)
	return nil
}

func (m *Manager) StageEmit(ctx context.Context, rc *RunTokenContext, req protocol.CreateTaskRequest) (*Task, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	state := rc.State
	maxHops := rc.MaxHops
	m.mu.Unlock()
	if state != runStateActive {
		return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "cannot emit after task completion started"}
	}
	if !rc.CanEmit {
		return nil, &protocol.RPCError{Code: protocol.ErrUnauthorized, Message: "this bot run is not permitted to emit downstream tasks"}
	}
	targetType := strings.TrimSpace(req.Type)
	if !rc.AllowedEmits[targetType] {
		return nil, &protocol.RPCError{Code: protocol.ErrUnauthorized, Message: fmt.Sprintf("bot %q is not allowed to emit task type %q", rc.BotID, targetType)}
	}
	nextHop := rc.HopCount + 1
	if maxHops > 0 && nextHop > maxHops {
		alreadyOpen := false
		if existingAsks, listErr := m.store.ListAsksByTask(ctx, rc.TaskID); listErr == nil {
			for _, a := range existingAsks {
				if a.Status == AskStatusOpen && a.Kind == AskKindBotQuestion {
					if _, isHop := a.Context["hop_limit"]; isHop {
						alreadyOpen = true
						break
					}
				}
			}
		}
		if alreadyOpen {
			_ = m.store.UpdateTaskStatus(ctx, rc.TaskID, TaskStatusNeedsYou)
			if task, err := m.store.GetTask(ctx, rc.TaskID); err == nil {
				m.emitTaskUpdated(*task)
			}
			return nil, &protocol.RPCError{
				Code:    protocol.ErrBadRequest,
				Message: fmt.Sprintf("max_hops (%d) exceeded; Owner approval is already pending in Needs You — wait for Owner response and do NOT call task complete", maxHops),
			}
		}
		ask, _ := m.store.CreateAsk(ctx, TaskAsk{
			TaskID:  rc.TaskID,
			RunID:   rc.RunID,
			Kind:    AskKindBotQuestion,
			Prompt:  fmt.Sprintf("Max hop limit (%d) reached while emitting %q (%s). Approve continuing?", maxHops, req.Title, targetType),
			Options: []string{"Approve", "Cancel"},
			Context: map[string]any{"hop_limit": maxHops, "target_type": targetType},
		})
		_ = m.store.UpdateTaskStatus(ctx, rc.TaskID, TaskStatusNeedsYou)
		if task, err := m.store.GetTask(ctx, rc.TaskID); err == nil {
			m.emitTaskUpdated(*task)
			if ask != nil {
				m.emitAskOpened(*task, *ask, rc.CanNotify)
			}
		}
		return nil, &protocol.RPCError{
			Code:    protocol.ErrBadRequest,
			Message: fmt.Sprintf("max_hops (%d) exceeded; awaiting Owner approval in Needs You — wait for Owner response and do NOT call task complete", maxHops),
		}
	}

	stagedByParent, err := m.store.CountStagedChildrenByParent(ctx, rc.TaskID)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: fmt.Sprintf("count staged children: %v", err)}
	}
	if stagedByParent >= maxStageEmitPerRun {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("per-run emit fan-out limit (%d) exceeded", maxStageEmitPerRun)}
	}

	// Confine emitted child tasks strictly to the parent's project scope (prevent cross-project escape).
	projRoot := rc.ProjectRoot
	if strings.TrimSpace(req.ProjectRoot) != "" {
		canon, _, err := CanonicalProjectRoot(req.ProjectRoot)
		if err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
		}
		if rc.ProjectRoot != "" && canon != rc.ProjectRoot {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "bot cannot emit tasks into a different project_root"}
		}
		if canon != "" && !m.isPathAllowed(canon) {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project_root outside allowed_roots"}
		}
		projRoot = canon
	}

	reg, childBot, _, err := m.resolveBotForTask(ctx, projRoot, targetType, req.TargetBotID)
	if err != nil {
		return nil, err
	}
	typeSpec, ok := reg.TaskTypes[targetType]
	if !ok {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("unknown task type %q", targetType)}
	}
	var parentTask *Task
	if pt, pErr := m.store.GetTask(ctx, rc.TaskID); pErr == nil && pt != nil {
		parentTask = pt
	}
	taskGroupID := ""
	var groupCtx map[string]any
	if parentTask != nil && parentTask.TaskGroupID != "" {
		if tg, gErr := m.store.GetTaskGroup(ctx, parentTask.TaskGroupID); gErr == nil && tg != nil && tg.ProjectRoot == projRoot {
			taskGroupID = parentTask.TaskGroupID
			groupCtx = tg.Context
		}
	}
	mergedFields := inheritGroupContextFields(typeSpec, req.Fields, groupCtx)
	fields, err := ValidateTaskFields(typeSpec, mergedFields)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
	}
	groupID := ""
	targetBotID := strings.TrimSpace(req.TargetBotID)
	if targetType == DefaultTaskTypeFinish {
		targetBotID = HumanConsumerID
		if parentTask != nil {
			groupID = parentTask.GroupID
		}
	} else if childBot != nil {
		if _, err := ResolveEffectivePolicy(m.cfg, *childBot, req.PermissionGrant, req.RuntimeOverride); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
		}
		if childBot.Budget.MaxQueued > 0 {
			queued, qErr := m.store.CountQueuedAndStagedForType(ctx, projRoot, targetType)
			if qErr != nil {
				return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: fmt.Sprintf("count queued tasks: %v", qErr)}
			}
			if queued >= childBot.Budget.MaxQueued {
				return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("queue limit (%d) reached for bot %q", childBot.Budget.MaxQueued, childBot.ID)}
			}
		}
		groupID = reg.BotGroup[childBot.ID]
	}

	dependsMode, err := normalizeDependsMode(req.DependsMode)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
	}

	childExtraHops := 0
	if parentTask != nil && parentTask.ExtraHops > 0 {
		childExtraHops = parentTask.ExtraHops
	}

	child, err := m.store.CreateTask(ctx, Task{
		RootID:          rc.RootID,
		ParentID:        rc.TaskID,
		HopCount:        nextHop,
		ExtraHops:       childExtraHops,
		Type:            targetType,
		Title:           strings.TrimSpace(req.Title),
		ProjectRoot:     projRoot,
		GroupID:         groupID,
		TaskGroupID:     taskGroupID,
		TargetBotID:     targetBotID,
		Status:          TaskStatusStaged,
		Fields:          fields,
		BodyMD:          req.BodyMD,
		DependsOn:       req.DependsOn,
		DependsMode:     dependsMode,
		PermissionGrant: req.PermissionGrant,
		RuntimeOverride: req.RuntimeOverride,
		CreatedBy:       "bot:" + rc.BotID,
	})
	if err != nil {
		return nil, err
	}
	ev, _ := m.store.AppendEvent(ctx, TaskEvent{
		TaskID:  rc.TaskID,
		RunID:   rc.RunID,
		Kind:    "emit",
		Summary: fmt.Sprintf("Staged downstream task %s (%s): %s", child.ID, child.Type, child.Title),
		Detail:  map[string]any{"child_task_id": child.ID, "child_type": child.Type},
	})
	if ev != nil {
		m.emitEvent(protocol.EventTaskEventAppended, ev)
	}
	m.emitTaskUpdated(*child)
	return child, nil
}

func (m *Manager) RaiseAsk(ctx context.Context, rc *RunTokenContext, prompt string, options []string) (*TaskAsk, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	active := rc.State == runStateActive
	m.mu.Unlock()
	if !active {
		return nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "run is no longer active"}
	}
	if len(options) == 0 {
		options = []string{"Approve", "Reject"}
	}
	ask, err := m.store.CreateAsk(ctx, TaskAsk{
		TaskID:  rc.TaskID,
		RunID:   rc.RunID,
		Kind:    AskKindBotQuestion,
		Prompt:  strings.TrimSpace(prompt),
		Options: options,
		Context: map[string]any{"bot_id": rc.BotID, "branch": rc.BranchName},
	})
	if err != nil {
		return nil, err
	}
	_ = m.store.UpdateTaskStatus(ctx, rc.TaskID, TaskStatusNeedsYou)
	_, _ = m.store.AppendEvent(ctx, TaskEvent{
		TaskID:  rc.TaskID,
		RunID:   rc.RunID,
		Kind:    "ask",
		Summary: fmt.Sprintf("Needs You: %s", truncateUTF8(prompt, 160)),
		Detail:  map[string]any{"ask_id": ask.ID},
	})
	if task, err := m.store.GetTask(ctx, rc.TaskID); err == nil {
		m.emitTaskUpdated(*task)
		m.emitAskOpened(*task, *ask, rc.CanNotify)
	}
	return ask, nil
}

// CompleteRun runs deterministic command gates under a manager-owned context (cancelled only by run abort/timeout),
// rejects duplicate completion calls, and atomically transitions the task only if still in gate_checking.
func (m *Manager) CompleteRun(ctx context.Context, rc *RunTokenContext, summary string, deliverables map[string]string) (*Task, []GateResult, error) {
	if err := m.checkWritable(); err != nil {
		return nil, nil, err
	}

	// Atomically claim the single completing slot on this run and register in m.wg
	// under m.mu so DetachShutdown/Shutdown waits for any in-flight completion.
	gateCtx, gateCancel := context.WithCancel(m.baseCtx)
	m.mu.Lock()
	if m.shuttingDown {
		m.mu.Unlock()
		gateCancel()
		return nil, nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "agent-server is restarting; retry task complete"}
	}
	if m.runsByID[rc.RunID] != rc || rc.State != runStateActive {
		m.mu.Unlock()
		gateCancel()
		return nil, nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "task completion already in progress or closed"}
	}
	rc.State = runStateCompleting
	rc.CompleteSeq++
	completeSeq := rc.CompleteSeq
	rc.GateCancel = gateCancel
	workDir := rc.WorkDir
	wsMode := rc.WorkspaceMode
	verifyClean := rc.VerifyCleanTree
	baseHEAD := rc.BaselineGitHEAD
	baseStatus := rc.BaselineGitStatus
	gates := append([]CommandGateSpec(nil), rc.GateCommands...)
	hook := m.testCompleteRunHook
	m.wg.Add(1)
	m.mu.Unlock()
	defer m.wg.Done()
	defer gateCancel()

	if hook != nil {
		hook("after_claim", rc.RunID, completeSeq)
	}

	task, err := m.store.GetTask(m.baseCtx, rc.TaskID)
	if err != nil {
		if m.isShuttingDown() {
			return nil, nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "agent-server is restarting; retry task complete"}
		}
		m.revokeRun(rc.RunID, true)
		return nil, nil, mapStoreErr(err)
	}
	if m.isShuttingDown() {
		return nil, nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "agent-server is restarting; retry task complete"}
	}
	if task.Status == TaskStatusCancelled {
		m.revokeRun(rc.RunID, true)
		return task, nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "task was cancelled"}
	}

	restoreActive := func() {
		if hook != nil {
			hook("before_restore", rc.RunID, completeSeq)
		}
		m.mu.Lock()
		if m.runsByID[rc.RunID] == rc && rc.State == runStateCompleting && rc.CompleteSeq == completeSeq {
			rc.State = runStateActive
			rc.GateCancel = nil
		}
		m.mu.Unlock()
	}

	openAsks, askErr := m.store.CountOpenAsksForTask(m.baseCtx, task.ID)
	if askErr != nil {
		if m.isShuttingDown() {
			return nil, nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "agent-server is restarting; retry task complete"}
		}
		restoreActive()
		return task, nil, mapStoreErr(askErr)
	}
	if task.Status == TaskStatusNeedsYou || openAsks > 0 {
		restoreActive()
		return task, nil, &protocol.RPCError{
			Code:    protocol.ErrSessionBusy,
			Message: "cannot complete task while awaiting Owner resolution (needs_you / open ask); stop and wait for Owner response instead of calling task complete",
		}
	}

	if rc.CanEmit && len(rc.AllowedEmits) > 0 && !rc.AllowedEmits[DefaultTaskTypeFinish] {
		stagedChildren, countErr := m.store.CountStagedChildrenByParent(m.baseCtx, task.ID)
		if countErr != nil {
			if m.isShuttingDown() {
				return nil, nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "agent-server is restarting; retry task complete"}
			}
			restoreActive()
			return task, nil, mapStoreErr(countErr)
		}
		if stagedChildren == 0 {
			sortedEmits := make([]string, 0, len(rc.AllowedEmits))
			for k := range rc.AllowedEmits {
				sortedEmits = append(sortedEmits, k)
			}
			sort.Strings(sortedEmits)
			restoreActive()
			return task, nil, &protocol.RPCError{
				Code:    protocol.ErrBadRequest,
				Message: fmt.Sprintf("bot %q must emit a downstream task (%s) before completing, or escalate to Owner via task ask", rc.BotID, strings.Join(sortedEmits, ", ")),
			}
		}
	}

	m.mu.Lock()
	shuttingDownPreGate := m.shuttingDown
	stillCompletingPreGate := !shuttingDownPreGate && m.runsByID[rc.RunID] == rc && rc.State == runStateCompleting && rc.CompleteSeq == completeSeq
	m.mu.Unlock()
	if shuttingDownPreGate {
		return nil, nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "agent-server is restarting; retry task complete"}
	}
	if !stillCompletingPreGate {
		return task, nil, &protocol.RPCError{
			Code:    protocol.ErrSessionBusy,
			Message: "cannot complete task while awaiting Owner resolution (needs_you / open ask); stop and wait for Owner response instead of calling task complete",
		}
	}

	_ = m.store.UpdateTaskStatus(m.baseCtx, task.ID, TaskStatusGateChecking)
	if cur, err := m.store.GetTask(m.baseCtx, task.ID); err == nil {
		m.emitTaskUpdated(*cur)
	}

	var gateResults []GateResult
	allPassed := true
	if verifyClean {
		startClean := time.Now()
		okSnap, curHEAD, curStatus := captureReadOnlyBaseline(gateCtx, WorkspaceReadOnly, workDir)
		if !okSnap || curHEAD != baseHEAD || curStatus != baseStatus {
			allPassed = false
			diffSummary := fmt.Sprintf("HEAD baseline=%s current=%s\nstatus:\n%s", baseHEAD, curHEAD, truncateUTF8(strings.TrimSpace(curStatus), 600))
			gateResults = append(gateResults, GateResult{
				Name:       "readonly-clean-tree",
				Cmd:        "git status --porcelain=v1",
				ExitCode:   1,
				DurationMs: time.Since(startClean).Milliseconds(),
				Passed:     false,
				OutputTail: "read-only workspace was modified during run: " + diffSummary,
			})
		}
	} else if wsMode == WorkspaceReadOnly || wsMode == WorkspaceInheritWorktree {
		gateResults = append(gateResults, GateResult{
			Name:    "readonly-clean-tree",
			Passed:  true,
			Skipped: true,
		})
	}
	if allPassed {
		cmdResults, cmdPassed := RunCommandGates(gateCtx, workDir, gates)
		gateResults = append(gateResults, cmdResults...)
		allPassed = cmdPassed
	}
	if !m.isShuttingDown() {
		for _, gr := range gateResults {
			var summary string
			detail := map[string]any{
				"passed":      gr.Passed,
				"cmd":         gr.Cmd,
				"exit_code":   gr.ExitCode,
				"duration_ms": gr.DurationMs,
				"timed_out":   gr.TimedOut,
				"output_tail": gr.OutputTail,
			}
			if gr.Skipped {
				summary = fmt.Sprintf("Gate %q skipped (non-git)", gr.Name)
				detail["skipped"] = true
			} else {
				state := "passed"
				if !gr.Passed {
					state = "failed"
				}
				summary = fmt.Sprintf("Gate %q %s (exit=%d, %dms)", gr.Name, state, gr.ExitCode, gr.DurationMs)
			}
			ev, _ := m.store.AppendEvent(m.baseCtx, TaskEvent{
				TaskID:  task.ID,
				RunID:   rc.RunID,
				Kind:    "gate",
				Summary: summary,
				Detail:  detail,
			})
			if ev != nil {
				m.emitEvent(protocol.EventTaskEventAppended, ev)
			}
		}
	}

	// Re-check run state after gates finish: if cancelled/aborted/detaching mid-gate, do NOT overwrite status or revoke surviving run!
	m.mu.Lock()
	shuttingDown := m.shuttingDown
	stillCompleting := !shuttingDown && m.runsByID[rc.RunID] == rc && rc.State == runStateCompleting && rc.CompleteSeq == completeSeq
	m.mu.Unlock()
	if shuttingDown {
		return nil, nil, &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "agent-server is restarting; retry task complete"}
	}
	// Once past the post-gate shuttingDown check, commit finalization using a non-cancelled
	// context so a concurrent DetachShutdown (waiting in m.wg.Wait) never leaves partial DB state.
	commitCtx := context.WithoutCancel(m.baseCtx)
	if !stillCompleting || m.isReadOnly() {
		updated, _ := m.store.GetTask(commitCtx, task.ID)
		return updated, gateResults, nil
	}

	if !allPassed {
		lastGate := gateResults[len(gateResults)-1]
		reason := fmt.Sprintf("command gate %q failed (exit=%d): %s", lastGate.Name, lastGate.ExitCode, truncateUTF8(lastGate.OutputTail, 300))
		m.revokeRun(rc.RunID, true)
		m.releaseBranchWorktreeIfClean(commitCtx, task.ID, rc.RunID)
		_ = m.store.FinishRun(commitCtx, rc.RunID, RunStatusFailed, reason)
		_ = m.store.CancelStagedChildren(commitCtx, task.ID)

		if rc.Attempt <= rc.MaxRetries {
			ok, _ := m.store.QueueTaskForRetry(commitCtx, task.ID, TaskStatusGateChecking, "")
			if ok {
				_, _ = m.store.AppendEvent(commitCtx, TaskEvent{
					TaskID:  task.ID,
					RunID:   rc.RunID,
					Kind:    "lifecycle",
					Summary: fmt.Sprintf("Auto-retrying task (attempt %d/%d) after gate failure", rc.Attempt+1, rc.MaxRetries+1),
				})
				updated, _ := m.store.GetTask(commitCtx, task.ID)
				if updated != nil {
					m.emitTaskUpdated(*updated)
				}
				m.triggerSchedule()
				return updated, gateResults, nil
			}
			updated, _ := m.store.GetTask(commitCtx, task.ID)
			return updated, gateResults, nil
		}

		ok, _ := m.store.UpdateTaskResultIfStatus(commitCtx, task.ID, TaskStatusGateChecking, TaskStatusNeedsYou, "", nil)
		if ok {
			ask, _ := m.store.CreateAsk(commitCtx, TaskAsk{
				TaskID:  task.ID,
				RunID:   rc.RunID,
				Kind:    AskKindGateExhausted,
				Prompt:  fmt.Sprintf("Task %q failed verification gate %q after %d attempts.", task.Title, lastGate.Name, rc.Attempt),
				Options: []string{"Retry", "Cancel"},
				Context: map[string]any{"gate": lastGate.Name, "output_tail": truncateUTF8(lastGate.OutputTail, 800)},
			})
			updated, _ := m.store.GetTask(commitCtx, task.ID)
			if updated != nil {
				m.emitTaskUpdated(*updated)
				if ask != nil {
					m.emitAskOpened(*updated, *ask, rc.CanNotify)
				}
			}
			m.triggerSchedule()
			return updated, gateResults, nil
		}
		m.triggerSchedule()
		updated, _ := m.store.GetTask(commitCtx, task.ID)
		return updated, gateResults, nil
	}

	if rc.ApprovalOnComplete {
		m.revokeRunGraceful(rc.RunID)
		// Release clean branch_worktree BEFORE FinishRun frees the git-branch lock so queued
		// follow-ups or Reject/Cancel resolutions never hit ErrBranchCheckedOut.
		m.releaseBranchWorktreeIfClean(commitCtx, task.ID, rc.RunID)
		_ = m.store.FinishRun(commitCtx, rc.RunID, RunStatusCompleted, "")
		ok, _ := m.store.UpdateTaskResultIfStatus(commitCtx, task.ID, TaskStatusGateChecking, TaskStatusNeedsYou, summary, deliverables)
		if ok {
			ask, _ := m.store.CreateAsk(commitCtx, TaskAsk{
				TaskID:  task.ID,
				RunID:   rc.RunID,
				Kind:    AskKindApprovalComplete,
				Prompt:  fmt.Sprintf("Approve completion of %q?\n%s", task.Title, truncateUTF8(summary, 280)),
				Options: []string{"Approve", "Reject", "Cancel"},
				Context: map[string]any{
					"summary":      summary,
					"deliverables": deliverables,
					"branch":       rc.BranchName,
					"gates":        gateResults,
				},
			})
			updated, _ := m.store.GetTask(commitCtx, task.ID)
			if updated != nil {
				m.emitTaskUpdated(*updated)
				if ask != nil {
					m.emitAskOpened(*updated, *ask, rc.CanNotify)
				}
			}
			m.triggerSchedule()
			return updated, gateResults, nil
		}
		m.triggerSchedule()
		updated, _ := m.store.GetTask(commitCtx, task.ID)
		return updated, gateResults, nil
	}

	m.finalizeTaskCompleted(commitCtx, task.ID, rc.RunID, TaskStatusGateChecking, summary, deliverables)
	updated, _ := m.store.GetTask(commitCtx, task.ID)
	return updated, gateResults, nil
}

func (m *Manager) handleBranchCheckedOut(ctx context.Context, task Task, run TaskRun, bot BotSpec, eff EffectivePolicy, checkedOutErr *ErrBranchCheckedOut) {
	m.revokeRun(run.ID, true)
	_ = m.store.FinishRun(ctx, run.ID, RunStatusFailed, checkedOutErr.Error())
	_ = m.store.CancelStagedChildren(ctx, task.ID)

	conflictPath := strings.TrimSpace(checkedOutErr.Path)
	prompt := fmt.Sprintf("Branch %q is already checked out at %q and cannot be checked out for task %q. Switch or release that worktree, then retry or cancel.", checkedOutErr.Branch, conflictPath, task.Title)
	if conflictPath == "" {
		prompt = fmt.Sprintf("Branch %q is already checked out in another worktree and cannot be checked out for task %q. Release that worktree, then retry or cancel.", checkedOutErr.Branch, task.Title)
	}
	ok, _ := m.store.UpdateTaskStatusIfNotCancelled(ctx, task.ID, TaskStatusNeedsYou, "")
	if ok {
		ask, _ := m.store.CreateAsk(ctx, TaskAsk{
			TaskID:  task.ID,
			RunID:   run.ID,
			Kind:    AskKindBotQuestion,
			Prompt:  prompt,
			Options: []string{"Retry", "Cancel"},
			Context: map[string]any{
				"reason":           "branch_checked_out",
				"branch":           checkedOutErr.Branch,
				"checked_out_path": conflictPath,
				"bot_id":           bot.ID,
			},
		})
		_, _ = m.store.AppendEvent(ctx, TaskEvent{
			TaskID:  task.ID,
			RunID:   run.ID,
			Kind:    "ask",
			Summary: fmt.Sprintf("Needs You: branch %q is already checked out at %q", checkedOutErr.Branch, conflictPath),
			Detail:  map[string]any{"branch": checkedOutErr.Branch, "checked_out_path": conflictPath},
		})
		if updated, err := m.store.GetTask(ctx, task.ID); err == nil && updated != nil {
			m.emitTaskUpdated(*updated)
			if ask != nil {
				m.emitAskOpened(*updated, *ask, eff.NotifyOwner)
			}
		}
	}
	m.triggerSchedule()
}

func (m *Manager) hasApprovedLocalFallback(ctx context.Context, taskID string, attempt int) bool {
	if attempt <= 1 {
		return false
	}
	asks, err := m.store.ListAsksByTask(ctx, taskID)
	if err != nil {
		return false
	}
	for _, ask := range asks {
		if ask.Kind != AskKindBotQuestion || ask.Status != AskStatusResolved {
			continue
		}
		if reason, _ := ask.Context["reason"].(string); reason != "remote_fetch_failed" {
			continue
		}
		if askAttempt, ok := askContextInt(ask.Context["attempt"]); !ok || askAttempt != attempt-1 {
			continue
		}
		if decision, _ := ask.Resolution["decision"].(string); decision == "approve" {
			return true
		}
	}
	return false
}

func askContextInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	default:
		return 0, false
	}
}

func (m *Manager) handleRemoteFetchFailed(ctx context.Context, task Task, run TaskRun, bot BotSpec, eff EffectivePolicy, fetchErr *ErrRemoteFetchFailed) {
	m.revokeRun(run.ID, true)
	_ = m.store.FinishRun(ctx, run.ID, RunStatusFailed, fetchErr.Error())
	_ = m.store.CancelStagedChildren(ctx, task.ID)

	prompt := fmt.Sprintf("Remote fetch failed for %s ref %q while provisioning worktree for task %q:\n%v\n\nChoose Retry Remote to fetch again, Use Local Branch to proceed once from the local branch, or Cancel.",
		fetchErr.Remote, fetchErr.Ref, task.Title, fetchErr.Err)
	ok, _ := m.store.UpdateTaskStatusIfNotCancelled(ctx, task.ID, TaskStatusNeedsYou, "")
	if ok {
		ask, _ := m.store.CreateAsk(ctx, TaskAsk{
			TaskID:  task.ID,
			RunID:   run.ID,
			Kind:    AskKindBotQuestion,
			Prompt:  prompt,
			Options: []string{"Retry Remote", "Use Local Branch", "Cancel"},
			Context: map[string]any{
				"reason":  "remote_fetch_failed",
				"remote":  fetchErr.Remote,
				"ref":     fetchErr.Ref,
				"bot_id":  bot.ID,
				"attempt": run.Attempt,
			},
		})
		_, _ = m.store.AppendEvent(ctx, TaskEvent{
			TaskID:  task.ID,
			RunID:   run.ID,
			Kind:    "ask",
			Summary: fmt.Sprintf("Needs You: remote fetch failed for %s ref %q", fetchErr.Remote, fetchErr.Ref),
			Detail:  map[string]any{"remote": fetchErr.Remote, "ref": fetchErr.Ref, "error": fetchErr.Err.Error()},
		})
		if updated, err := m.store.GetTask(ctx, task.ID); err == nil && updated != nil {
			m.emitTaskUpdated(*updated)
			if ask != nil {
				m.emitAskOpened(*updated, *ask, eff.NotifyOwner)
			}
		}
	}
	m.triggerSchedule()
}

func (m *Manager) releaseLatestBranchWorktreeIfClean(ctx context.Context, taskID string) {
	if m.wt == nil || strings.TrimSpace(taskID) == "" {
		return
	}
	runs, err := m.store.ListRuns(ctx, taskID)
	if err != nil || len(runs) == 0 {
		return
	}
	for i := len(runs) - 1; i >= 0; i-- {
		if strings.TrimSpace(runs[i].WorktreePath) != "" {
			m.releaseBranchWorktreeIfClean(ctx, taskID, runs[i].ID)
			return
		}
	}
}

func (m *Manager) releaseBranchWorktreeIfClean(ctx context.Context, taskID, runID string) {
	if m.wt == nil || strings.TrimSpace(runID) == "" {
		return
	}
	run, err := m.store.GetRun(ctx, runID)
	if err != nil || run == nil || strings.TrimSpace(run.WorktreePath) == "" {
		return
	}
	if strings.TrimSpace(taskID) == "" {
		taskID = run.TaskID
	}
	if _, statErr := os.Stat(run.WorktreePath); os.IsNotExist(statErr) {
		return
	}
	task, err := m.store.GetTask(ctx, taskID)
	if err != nil || task == nil {
		return
	}
	_, bot, _, bErr := m.resolveBotForTask(ctx, task.ProjectRoot, task.Type, run.BotID)
	if bErr != nil || bot == nil {
		return
	}
	wsMode := bot.Workspace.Mode
	if eff, eErr := ResolveEffectivePolicy(m.cfg, *bot, task.PermissionGrant, task.RuntimeOverride); eErr == nil {
		wsMode = eff.WorkspaceMode
	}
	if wsMode != WorkspaceBranchWorktree {
		return
	}

	key := normalizeWorktreeKey(run.WorktreePath)
	if key != "" {
		m.mu.Lock()
		if holder := m.activeWorktrees[key]; holder != "" && holder != runID {
			m.mu.Unlock()
			return
		}
		if m.releasingWorktrees[key] {
			m.mu.Unlock()
			return
		}
		m.releasingWorktrees[key] = true
		m.mu.Unlock()
		defer func() {
			m.mu.Lock()
			delete(m.releasingWorktrees, key)
			m.mu.Unlock()
		}()
	}
	if _, statErr := os.Stat(run.WorktreePath); os.IsNotExist(statErr) {
		return
	}

	clean, cleanErr := m.wt.IsWorktreeClean(ctx, run.WorktreePath)
	if cleanErr == nil && clean {
		m.releaseWorktree(run.WorktreePath, runID)
		if cErr := m.wt.Cleanup(ctx, task.ProjectRoot, run.WorktreePath); cErr != nil {
			_, _ = m.store.AppendEvent(ctx, TaskEvent{
				TaskID:  taskID,
				RunID:   runID,
				Kind:    "lifecycle",
				Summary: fmt.Sprintf("Warning: failed to release clean branch worktree (%s): %v", run.BranchName, cErr),
				Detail:  map[string]any{"worktree_path": run.WorktreePath, "branch": run.BranchName},
			})
			return
		}
		_, _ = m.store.AppendEvent(ctx, TaskEvent{
			TaskID:  taskID,
			RunID:   runID,
			Kind:    "lifecycle",
			Summary: fmt.Sprintf("Released clean branch worktree for %s", run.BranchName),
			Detail:  map[string]any{"worktree_path": run.WorktreePath, "branch": run.BranchName},
		})
		return
	}

	reason := "uncommitted changes or untracked files"
	if cleanErr != nil {
		reason = cleanErr.Error()
	}
	_, _ = m.store.AppendEvent(ctx, TaskEvent{
		TaskID:  taskID,
		RunID:   runID,
		Kind:    "lifecycle",
		Summary: fmt.Sprintf("Warning: retained dirty branch worktree for %s (%s)", run.BranchName, truncateUTF8(reason, 200)),
		Detail:  map[string]any{"worktree_path": run.WorktreePath, "branch": run.BranchName, "dirty": true},
	})
}

func (m *Manager) finalizeTaskCompleted(ctx context.Context, taskID, runID, expectedStatus, summary string, deliverables map[string]string) {
	m.revokeRunGraceful(runID)
	ok, err := m.store.UpdateTaskResultIfStatus(ctx, taskID, expectedStatus, TaskStatusCompleted, summary, deliverables)
	if err != nil || !ok {
		// Task was concurrently cancelled or transitioned elsewhere; do not overwrite or promote children.
		return
	}
	// Release clean branch_worktree BEFORE FinishRun frees the git-branch lock so the next queued run
	// on the same branch never races with worktree removal.
	m.releaseBranchWorktreeIfClean(ctx, taskID, runID)
	_ = m.store.FinishRun(ctx, runID, RunStatusCompleted, "")
	_, _ = m.store.AppendEvent(ctx, TaskEvent{
		TaskID:  taskID,
		RunID:   runID,
		Kind:    "lifecycle",
		Summary: "Task completed: " + truncateUTF8(summary, 240),
	})

	// Precompute child start-approval flags OUTSIDE SQLite write transaction (no git subprocess inside tx!).
	stagedChildren, _ := m.store.ListStagedChildren(ctx, taskID)
	statusMap := make(map[string]string, len(stagedChildren))
	notifyMap := make(map[string]bool, len(stagedChildren))
	finishSummaryMap := make(map[string]string)
	for _, child := range stagedChildren {
		if child.Type == DefaultTaskTypeFinish {
			finishSummary := ""
			if s, ok := child.Fields["summary"].(string); ok && strings.TrimSpace(s) != "" {
				finishSummary = strings.TrimSpace(s)
			} else if strings.TrimSpace(child.BodyMD) != "" {
				finishSummary = strings.TrimSpace(child.BodyMD)
			} else {
				finishSummary = child.Title
			}
			delivs := map[string]string{}
			if arts, ok := child.Fields["artifacts"].([]any); ok && len(arts) > 0 {
				var lines []string
				for _, a := range arts {
					if s, ok := a.(string); ok && strings.TrimSpace(s) != "" {
						lines = append(lines, strings.TrimSpace(s))
					}
				}
				if len(lines) > 0 {
					delivs["artifacts"] = strings.Join(lines, "\n")
				}
			} else if arts, ok := child.Fields["artifacts"].([]string); ok && len(arts) > 0 {
				delivs["artifacts"] = strings.Join(arts, "\n")
			}
			// Populate assigned_bot_id="human" and summary BEFORE promoting status so readers never see partial state.
			_ = m.store.UpdateTaskHumanDelivery(ctx, child.ID, HumanConsumerID, finishSummary, delivs)
			finishSummaryMap[child.ID] = finishSummary
			requiresAck, _ := child.Fields["requires_ack"].(bool)
			if requiresAck {
				statusMap[child.ID] = TaskStatusNeedsYou
			} else {
				statusMap[child.ID] = TaskStatusCompleted
			}
			notifyMap[child.ID] = true
			continue
		}
		nextSt := TaskStatusReady
		notify := true
		if _, bot, _, err := m.resolveBotForTask(ctx, child.ProjectRoot, child.Type, child.TargetBotID); err == nil && bot != nil {
			if eff, err := ResolveEffectivePolicy(m.cfg, *bot, child.PermissionGrant, child.RuntimeOverride); err == nil {
				notify = eff.NotifyOwner
				if eff.ApprovalOnStart {
					nextSt = TaskStatusPendingApproval
				}
			}
		}
		statusMap[child.ID] = nextSt
		notifyMap[child.ID] = notify
	}

	promoted, _ := m.store.PromoteStagedChildren(ctx, taskID, statusMap)
	for _, ch := range promoted {
		if ch.Type == DefaultTaskTypeFinish {
			finishSummary := finishSummaryMap[ch.ID]
			if finishSummary == "" {
				finishSummary = ch.ResultSummary
			}
			_, _ = m.store.AppendEvent(ctx, TaskEvent{
				TaskID:  ch.ID,
				Kind:    "lifecycle",
				Summary: "Delivered final handoff to Human: " + truncateUTF8(finishSummary, 200),
			})
			m.emitTaskUpdated(ch)
			if ch.Status == TaskStatusNeedsYou {
				ask, _ := m.store.CreateAsk(ctx, TaskAsk{
					TaskID:  ch.ID,
					Kind:    AskKindHumanFinish,
					Prompt:  fmt.Sprintf("Final handoff ready for Human: %s", ch.Title),
					Options: []string{"Acknowledge", "Close"},
					Context: map[string]any{"summary": finishSummary},
				})
				if ask != nil {
					m.emitAskOpened(ch, *ask, true)
				}
			}
			continue
		}
		m.emitTaskUpdated(ch)
		if ch.Status == TaskStatusPendingApproval {
			ask, _ := m.store.CreateAsk(ctx, TaskAsk{
				TaskID:  ch.ID,
				Kind:    AskKindApprovalStart,
				Prompt:  fmt.Sprintf("Approve starting downstream task %q (%s)?", ch.Title, ch.Type),
				Options: []string{"Approve", "Cancel"},
			})
			if ask != nil {
				m.emitAskOpened(ch, *ask, notifyMap[ch.ID])
			}
		}
	}

	if updated, err := m.store.GetTask(ctx, taskID); err == nil {
		m.emitTaskUpdated(*updated)
		m.checkRootChainCompletion(ctx, updated.RootID)
	}
	m.triggerSchedule()
}

func (m *Manager) checkRootChainCompletion(ctx context.Context, rootID string) {
	chain, err := m.store.ListTasksByRoot(ctx, rootID)
	if err != nil || len(chain) == 0 {
		return
	}
	anyFailed := false
	for _, t := range chain {
		if !IsTerminalTaskStatus(t.Status) {
			return
		}
		if t.Status == TaskStatusFailed {
			anyFailed = true
		}
	}
	root := chain[0]
	status := TaskStatusCompleted
	if anyFailed {
		status = TaskStatusFailed
	}

	notify := true
	if _, bot, _, err := m.resolveBotForTask(ctx, root.ProjectRoot, root.Type, root.AssignedBotID); err == nil && bot != nil {
		notify = bot.Permissions.Actions.NotifyOwner
	}

	projName := ""
	if root.ProjectRoot != "" {
		projName = filepath.Base(root.ProjectRoot)
	}
	m.emitEvent(protocol.EventTaskChainCompleted, protocol.TaskChainCompletedEvent{
		MachineID:   m.cfg.MachineID,
		MachineName: m.cfg.MachineName,
		ProjectName: projName,
		RootID:      rootID,
		Title:       root.Title,
		Status:      status,
		TaskCount:   len(chain),
		Notify:      notify,
	})
}

func (m *Manager) failRunAndMaybeRetry(ctx context.Context, task Task, run TaskRun, bot BotSpec, reason string) {
	m.failRunAndMaybeRetryWithStatus(ctx, task, run, bot, RunStatusFailed, true, reason)
}

func (m *Manager) failRunAndMaybeRetryWithStatus(ctx context.Context, task Task, run TaskRun, bot BotSpec, runStatus string, closeSession bool, reason string) {
	willRetry := run.Attempt <= bot.Budget.MaxRetries
	if !willRetry || bot.Budget.EffectiveRetryStrategy() == RetryStrategyFresh {
		closeSession = true
	}
	if _, _, _, ok := m.revokeRunInternal(run.ID, closeSession, true); !ok {
		return
	}
	m.finalizeFailedRun(context.WithoutCancel(ctx), task, run, bot, runStatus, closeSession, reason)
}

func (m *Manager) finalizeFailedRun(ctx context.Context, task Task, run TaskRun, bot BotSpec, runStatus string, releaseCleanBranchWT bool, reason string) {
	willRetry := run.Attempt <= bot.Budget.MaxRetries
	if releaseCleanBranchWT {
		// Release clean branch_worktree BEFORE FinishRun frees the git-branch lock on any
		// non-resumable failure (CreateSession error, retry_strategy=fresh, exhausted retries, etc.).
		if curRun, rErr := m.store.GetRun(ctx, run.ID); rErr == nil && curRun != nil && curRun.Status == RunStatusRunning {
			m.releaseBranchWorktreeIfClean(ctx, task.ID, run.ID)
		}
	}
	_ = m.store.FinishRun(ctx, run.ID, runStatus, reason)
	_ = m.store.CancelStagedChildren(ctx, task.ID)
	_, _ = m.store.AppendEvent(ctx, TaskEvent{
		TaskID:  task.ID,
		RunID:   run.ID,
		Kind:    "error",
		Summary: truncateUTF8(reason, 300),
	})

	if willRetry {
		ok, _ := m.store.UpdateTaskStatusIfNotCancelled(ctx, task.ID, TaskStatusReady, "")
		if ok {
			_, _ = m.store.AppendEvent(ctx, TaskEvent{
				TaskID:  task.ID,
				RunID:   run.ID,
				Kind:    "lifecycle",
				Summary: fmt.Sprintf("Auto-retrying task (attempt %d/%d, strategy=%s)", run.Attempt+1, bot.Budget.MaxRetries+1, bot.Budget.EffectiveRetryStrategy()),
			})
			m.triggerSchedule()
		}
	} else {
		if ok, _ := m.store.UpdateTaskStatusIfNotCancelled(ctx, task.ID, TaskStatusFailed, ""); ok {
			m.notifyChainDependentsBlocked(ctx, task, "failed")
		}
		m.triggerSchedule()
	}
	if updated, err := m.store.GetTask(ctx, task.ID); err == nil {
		m.emitTaskUpdated(*updated)
	}
}

func (m *Manager) abortActiveRun(ctx context.Context, runID, runStatus, reason string) {
	cli, sessID, existed, _ := m.revokeRunInternal(runID, false, false)
	if existed && sessID != "" && m.rt != nil {
		_ = m.rt.CancelTurn(ctx, cli, sessID)
		m.rt.CloseSession(ctx, cli, sessID)
	}
	// Use a non-cancelled context so a mid-RPC caller cancellation cannot leak a clean
	// branch_worktree or leave task_runs stuck in running state.
	cleanupCtx := context.WithoutCancel(ctx)
	// Release clean branch_worktree BEFORE FinishRun frees the git-branch lock.
	m.releaseBranchWorktreeIfClean(cleanupCtx, "", runID)
	_ = m.store.FinishRun(cleanupCtx, runID, runStatus, reason)
}

func (m *Manager) revokeRun(runID string, closeSession bool) {
	_, _, _, _ = m.revokeRunInternal(runID, closeSession, false)
}

func (m *Manager) revokeRunInternal(runID string, closeSession bool, skipIfShuttingDown bool) (string, string, bool, bool) {
	m.mu.Lock()
	if skipIfShuttingDown && m.shuttingDown {
		m.mu.Unlock()
		return "", "", false, false
	}
	rc := m.runsByID[runID]
	var cli, sessID, tokFile, ephDir, wtDir string
	existed := rc != nil
	if rc != nil {
		rc.State = runStateClosed
		delete(m.runsByID, runID)
		delete(m.tokens, rc.Token)
		if rc.SessionID != "" {
			delete(m.runsBySession, runtime.SessionKey{AgentType: rc.CLI, SessionID: rc.SessionID})
			cli = rc.CLI
			sessID = rc.SessionID
		}
		tokFile = rc.TokenFile
		ephDir = rc.EphemeralDir
		wtDir = rc.WorkDir
		if rc.CancelTimeout != nil {
			rc.CancelTimeout()
		}
		if rc.GateCancel != nil {
			rc.GateCancel()
		}
	}
	m.mu.Unlock()

	if wtDir != "" {
		m.releaseWorktree(wtDir, runID)
	}

	if tokFile != "" {
		_ = os.Remove(tokFile)
	}
	if ephDir != "" {
		_ = os.RemoveAll(ephDir)
	}
	if closeSession && sessID != "" && m.rt != nil {
		m.rt.CloseSession(context.WithoutCancel(m.baseCtx), cli, sessID)
	}
	return cli, sessID, existed, true
}

func (m *Manager) finishDrainingSession(ctx context.Context, key runtime.SessionKey, ds *drainingSession, cancelTurn bool) {
	ds.closeOnce.Do(func() {
		if m.rt != nil && key.SessionID != "" {
			if cancelTurn {
				_ = m.rt.CancelTurn(ctx, key.AgentType, key.SessionID)
			}
			m.rt.CloseSession(ctx, key.AgentType, key.SessionID)
		}
		if ds.ephDir != "" {
			_ = os.RemoveAll(ds.ephDir)
		}
	})
}

// revokeRunGraceful immediately revokes the run token, frees the Bot concurrency slot,
// and removes the token file, while allowing the CLI runtime session a short drain window
// to finish writing its final Markdown reply before calling CloseSession.
func (m *Manager) revokeRunGraceful(runID string) {
	m.mu.Lock()
	rc := m.runsByID[runID]
	var cli, sessID, tokFile, ephDir, wtDir string
	if rc != nil {
		rc.State = runStateClosed
		delete(m.runsByID, runID)
		delete(m.tokens, rc.Token)
		if rc.SessionID != "" {
			delete(m.runsBySession, runtime.SessionKey{AgentType: rc.CLI, SessionID: rc.SessionID})
			cli = rc.CLI
			sessID = rc.SessionID
		}
		tokFile = rc.TokenFile
		ephDir = rc.EphemeralDir
		wtDir = rc.WorkDir
		if rc.CancelTimeout != nil {
			rc.CancelTimeout()
		}
		if rc.GateCancel != nil {
			rc.GateCancel()
		}
	}
	m.mu.Unlock()

	if wtDir != "" {
		m.releaseWorktree(wtDir, runID)
	}

	if tokFile != "" {
		_ = os.Remove(tokFile)
	}
	if sessID == "" || m.rt == nil || m.opts.SessionDrainTimeout < 0 || m.isReadOnly() {
		if sessID != "" && m.rt != nil {
			m.rt.CloseSession(context.WithoutCancel(m.baseCtx), cli, sessID)
		}
		if ephDir != "" {
			_ = os.RemoveAll(ephDir)
		}
		return
	}

	key := runtime.SessionKey{AgentType: cli, SessionID: sessID}
	ds := &drainingSession{doneCh: make(chan struct{}), ephDir: ephDir}
	m.mu.Lock()
	if m.shuttingDown || m.baseCtx.Err() != nil || m.isReadOnly() {
		m.mu.Unlock()
		m.finishDrainingSession(context.Background(), key, ds, false)
		return
	}
	if prev := m.drainingSessions[key]; prev != nil {
		prev.signal()
	}
	m.drainingSessions[key] = ds
	m.wg.Add(1)
	m.mu.Unlock()

	go func() {
		defer m.wg.Done()
		timer := time.NewTimer(m.opts.SessionDrainTimeout)
		defer timer.Stop()
		select {
		case <-ds.doneCh:
		case <-timer.C:
		case <-m.baseCtx.Done():
		}
		m.mu.Lock()
		if m.drainingSessions[key] == ds {
			delete(m.drainingSessions, key)
		}
		reclaimed := m.runsBySession[key] != nil
		m.mu.Unlock()
		if !reclaimed {
			m.finishDrainingSession(context.Background(), key, ds, false)
		} else if ds.ephDir != "" {
			ds.closeOnce.Do(func() {
				_ = os.RemoveAll(ds.ephDir)
			})
		}
	}()
}

// --- Runtime Listeners ---

func (m *Manager) onRuntimeActivity(key runtime.SessionKey, act protocol.LiveActivity) {
	m.mu.Lock()
	if m.shuttingDown {
		m.mu.Unlock()
		return
	}
	rc := m.runsBySession[key]
	if rc == nil || rc.State != runStateActive {
		m.mu.Unlock()
		return
	}
	label := strings.TrimSpace(act.Label)
	if label == "" || act.Phase == "idle" || act.Phase == "thinking" {
		m.mu.Unlock()
		return
	}
	dedupKey := act.Phase + "|" + label
	if rc.LastActivityKey == dedupKey {
		m.mu.Unlock()
		return
	}
	rc.LastActivityKey = dedupKey
	taskID := rc.TaskID
	runID := rc.RunID
	m.mu.Unlock()

	kind := "tool"
	lower := strings.ToLower(act.Phase + " " + label)
	if strings.Contains(lower, "command") || strings.Contains(lower, "bash") || strings.Contains(lower, "shell") {
		kind = "command"
	} else if strings.Contains(lower, "edit") || strings.Contains(lower, "write") || strings.Contains(lower, "file") {
		kind = "file"
	}
	ev, err := m.store.AppendEvent(m.baseCtx, TaskEvent{
		TaskID:  taskID,
		RunID:   runID,
		Kind:    kind,
		Summary: label,
		Detail:  map[string]any{"phase": act.Phase},
	})
	if err == nil && ev != nil {
		m.emitEvent(protocol.EventTaskEventAppended, ev)
	}
}

func (m *Manager) onRuntimeInteractionRequested(key runtime.SessionKey, item protocol.PendingInteraction) {
	m.mu.Lock()
	if m.shuttingDown {
		m.mu.Unlock()
		return
	}
	rc := m.runsBySession[key]
	if rc == nil || rc.State != runStateActive {
		m.mu.Unlock()
		return
	}
	taskID := rc.TaskID
	runID := rc.RunID
	m.wg.Add(1)
	m.mu.Unlock()
	defer m.wg.Done()

	interactionID := strings.TrimSpace(item.InteractionID)
	if interactionID != "" {
		unlockInt := m.lockAsk("interaction:" + taskID + ":" + interactionID)
		defer unlockInt()
		// Re-check runtime state inside the per-interaction lock: if the interaction was
		// already answered/cancelled concurrently (e.g. via SessionChatView or CancelTurn),
		// do not create an orphaned open ask or pause the watchdog.
		if m.rt != nil && !m.rt.HasPendingInteraction(key.AgentType, key.SessionID, interactionID) {
			return
		}
		// Idempotent dedup: if an open runtime_interaction ask with the same deterministic
		// interaction_id already exists (e.g. broker hot-reload replay), skip duplicate creation.
		if existing, err := m.store.ListAsksByTask(m.baseCtx, taskID); err == nil {
			for _, a := range existing {
				if a.Status == AskStatusOpen && a.Kind == AskKindRuntimeInteraction {
					if cid, _ := a.Context["interaction_id"].(string); strings.TrimSpace(cid) == interactionID {
						return
					}
				}
			}
		}
	}

	prompt := firstNonEmptyStr(item.Title, item.Summary, "Agent requires input")
	ask, askErr := m.store.CreateAsk(m.baseCtx, TaskAsk{
		TaskID: taskID,
		RunID:  runID,
		Kind:   AskKindRuntimeInteraction,
		Prompt: prompt,
		Context: map[string]any{
			"interaction_id": interactionID,
			"agent_type":     key.AgentType,
			"session_id":     key.SessionID,
			"interaction":    item,
		},
	})
	if askErr != nil {
		return
	}

	if curTask, tErr := m.store.GetTask(m.baseCtx, taskID); tErr == nil && curTask != nil && curTask.Status == TaskStatusRunning {
		_ = m.store.UpdateTaskStatus(m.baseCtx, taskID, TaskStatusNeedsYou)
	}
	m.pauseRunTimeoutWatchdog(rc)

	title := strings.TrimSpace(item.Title)
	if title == "" {
		title = "CLI permission approval"
	}
	summary := "Waiting for session approval: " + title
	if item.Kind == "question" {
		summary = "Waiting for session input: " + title
	}
	ev, err := m.store.AppendEvent(m.baseCtx, TaskEvent{
		TaskID:  taskID,
		RunID:   runID,
		Kind:    "ask",
		Summary: summary,
		Detail: map[string]any{
			"ask_id":         ask.ID,
			"interaction_id": interactionID,
			"kind":           item.Kind,
			"title":          title,
		},
	})
	if err == nil && ev != nil {
		m.emitEvent(protocol.EventTaskEventAppended, ev)
	}

	if updated, uErr := m.store.GetTask(m.baseCtx, taskID); uErr == nil && updated != nil {
		m.emitAskOpened(*updated, *ask, true)
		m.emitTaskUpdated(*updated)
	}
}

func (m *Manager) onRuntimeInteractionResolved(key runtime.SessionKey, interactionID string) {
	interactionID = strings.TrimSpace(interactionID)
	if interactionID == "" {
		return
	}
	m.mu.Lock()
	if m.shuttingDown {
		m.mu.Unlock()
		return
	}
	rc := m.runsBySession[key]
	if rc == nil || rc.State != runStateActive {
		m.mu.Unlock()
		return
	}
	taskID := rc.TaskID
	runID := rc.RunID
	m.wg.Add(1)
	m.mu.Unlock()
	defer m.wg.Done()

	// Serialize with any concurrent onRuntimeInteractionRequested for the same
	// (taskID, interactionID) before reading open asks, then release before taking
	// any per-ask lock to prevent lock-order cycles with ResolveAsk.
	unlockInt := m.lockAsk("interaction:" + taskID + ":" + interactionID)
	asks, err := m.store.ListAsksByTask(m.baseCtx, taskID)
	unlockInt()
	if err != nil {
		return
	}
	resolvedAny := false
	for _, a := range asks {
		if a.Status != AskStatusOpen || a.Kind != AskKindRuntimeInteraction {
			continue
		}
		cid, _ := a.Context["interaction_id"].(string)
		if strings.TrimSpace(cid) != interactionID {
			continue
		}
		m.mu.Lock()
		inFlight := m.resolvingRuntimeAsks[a.ID]
		m.mu.Unlock()
		if inFlight {
			continue
		}
		unlock := m.lockAsk(a.ID)
		m.mu.Lock()
		inFlight = m.resolvingRuntimeAsks[a.ID]
		m.mu.Unlock()
		if inFlight {
			unlock()
			continue
		}
		_, rErr := m.store.ResolveAsk(m.baseCtx, a.ID, "session_chat", map[string]any{
			"decision":       "resolved_in_session_chat",
			"interaction_id": interactionID,
		})
		unlock()
		if rErr == nil {
			resolvedAny = true
			ev, evErr := m.store.AppendEvent(m.baseCtx, TaskEvent{
				TaskID:  taskID,
				RunID:   runID,
				Kind:    "ask",
				Summary: "Runtime interaction resolved in session chat",
				Detail: map[string]any{
					"ask_id":         a.ID,
					"interaction_id": interactionID,
				},
			})
			if evErr == nil && ev != nil {
				m.emitEvent(protocol.EventTaskEventAppended, ev)
			}
		}
	}
	if !resolvedAny {
		return
	}
	if !m.hasOtherOpenAsks(m.baseCtx, taskID, "") {
		m.resumeRunTimeoutWatchdog(rc)
		if curTask, tErr := m.store.GetTask(m.baseCtx, taskID); tErr == nil && curTask != nil && curTask.Status == TaskStatusNeedsYou {
			_ = m.store.UpdateTaskStatus(m.baseCtx, taskID, TaskStatusRunning)
		}
	}
	if updated, uErr := m.store.GetTask(m.baseCtx, taskID); uErr == nil && updated != nil {
		m.emitTaskUpdated(*updated)
	}
}

// ReconcilePendingRuntimeAsks expires any open runtime_interaction asks whose
// underlying runtime interaction no longer exists after startup rehydration and
// broker replay.
func (m *Manager) ReconcilePendingRuntimeAsks(ctx context.Context) {
	if m == nil || m.store == nil {
		return
	}
	if ctx == nil {
		ctx = m.baseCtx
	}
	openAsks, err := m.store.ListOpenAsks(ctx, "")
	if err != nil || len(openAsks) == 0 {
		return
	}
	affectedTasks := make(map[string]bool)
	for _, a := range openAsks {
		if a.Kind != AskKindRuntimeInteraction {
			continue
		}
		interactionID, _ := a.Context["interaction_id"].(string)
		agentType, _ := a.Context["agent_type"].(string)
		sessionID, _ := a.Context["session_id"].(string)
		stillPending := m.rt != nil &&
			strings.TrimSpace(interactionID) != "" &&
			strings.TrimSpace(agentType) != "" &&
			strings.TrimSpace(sessionID) != "" &&
			m.rt.HasPendingInteraction(agentType, sessionID, interactionID)
		if stillPending {
			continue
		}
		if err := m.store.ExpireAsk(ctx, a.ID); err == nil {
			affectedTasks[a.TaskID] = true
		}
	}
	for taskID := range affectedTasks {
		task, tErr := m.store.GetTask(ctx, taskID)
		if tErr != nil || task == nil {
			continue
		}
		if task.Status == TaskStatusNeedsYou && !m.hasOtherOpenAsks(ctx, taskID, "") {
			m.mu.Lock()
			rc := m.runsByID[task.ActiveRunID]
			active := rc != nil && rc.State == runStateActive
			m.mu.Unlock()
			if active {
				m.resumeRunTimeoutWatchdog(rc)
				_ = m.store.UpdateTaskStatus(ctx, taskID, TaskStatusRunning)
			} else {
				m.failOrphanedNeedsYouTask(ctx, *task, "runtime interaction expired after Bot run ended")
			}
		}
		if updated, uErr := m.store.GetTask(ctx, taskID); uErr == nil && updated != nil {
			m.emitTaskUpdated(*updated)
		}
	}
}

func (m *Manager) failOrphanedNeedsYouTask(ctx context.Context, task Task, reason string) {
	if task.ActiveRunID != "" {
		_ = m.store.FinishRun(ctx, task.ActiveRunID, RunStatusInterrupted, reason)
	}
	changed, err := m.store.FailOrphanedNeedsYouTask(ctx, task.ID, reason)
	if err != nil || !changed {
		return
	}
	_ = m.store.CancelStagedChildren(ctx, task.ID)
	ev, evErr := m.store.AppendEvent(ctx, TaskEvent{
		TaskID:  task.ID,
		RunID:   task.ActiveRunID,
		Kind:    "lifecycle",
		Summary: reason,
	})
	if evErr == nil && ev != nil {
		m.emitEvent(protocol.EventTaskEventAppended, ev)
	}
	m.notifyChainDependentsBlocked(ctx, task, "failed")
	m.triggerSchedule()
}

func (m *Manager) onRuntimePermissionDecision(key runtime.SessionKey, dec runtime.PermissionDecision) {
	m.mu.Lock()
	if m.shuttingDown {
		m.mu.Unlock()
		return
	}
	rc := m.runsBySession[key]
	if rc == nil || rc.State != runStateActive {
		m.mu.Unlock()
		return
	}
	taskID := rc.TaskID
	runID := rc.RunID
	m.mu.Unlock()

	title := strings.TrimSpace(dec.ToolTitle)
	if title == "" {
		title = strings.TrimSpace(dec.ToolKind)
	}
	if title == "" {
		title = "tool permission"
	}
	summary := fmt.Sprintf("Permission %s: %s", dec.Verdict, truncateUTF8(title, 120))
	if dec.Reason != "" {
		summary += fmt.Sprintf(" (%s)", dec.Reason)
	}
	ev, err := m.store.AppendEvent(m.baseCtx, TaskEvent{
		TaskID:  taskID,
		RunID:   runID,
		Kind:    "permission.decision",
		Summary: summary,
		Detail: map[string]any{
			"tool_title": dec.ToolTitle,
			"tool_kind":  dec.ToolKind,
			"verdict":    dec.Verdict,
			"option_id":  dec.OptionID,
			"reason":     dec.Reason,
		},
	})
	if err == nil && ev != nil {
		m.emitEvent(protocol.EventTaskEventAppended, ev)
	}
}

func (m *Manager) onRuntimeTurnFinished(key runtime.SessionKey, turnErr error) {
	m.mu.Lock()
	if m.shuttingDown {
		m.mu.Unlock()
		return
	}
	if ds := m.drainingSessions[key]; ds != nil {
		delete(m.drainingSessions, key)
		m.mu.Unlock()
		ds.signal()
		return
	}
	rc := m.runsBySession[key]
	if rc == nil || rc.State != runStateActive {
		m.mu.Unlock()
		return
	}
	taskID := rc.TaskID
	runID := rc.RunID
	botID := rc.BotID
	attempt := rc.Attempt
	cli := rc.CLI
	sessID := rc.SessionID
	workDir := rc.WorkDir
	tokenFile := rc.TokenFile
	m.wg.Add(1)
	m.mu.Unlock()
	defer m.wg.Done()

	if m.isReadOnly() || m.isShuttingDown() {
		return
	}
	task, err := m.store.GetTask(m.baseCtx, taskID)
	if err != nil || task.Status != TaskStatusRunning {
		return
	}
	if turnErr != nil {
		if m.isShuttingDown() {
			return
		}
		_, bot, _, _ := m.resolveBotForTask(m.baseCtx, task.ProjectRoot, task.Type, botID)
		var bSpec BotSpec
		if bot != nil {
			bSpec = *bot
		}
		errMsg := "runtime turn error: " + turnErr.Error()
		// Keep the runtime session warm when auto-retry will attempt an in-place resume via the scheduler.
		m.failRunAndMaybeRetryWithStatus(m.baseCtx, *task, TaskRun{ID: runID, TaskID: taskID, BotID: botID, Attempt: attempt}, bSpec, RunStatusInterrupted, false, errMsg)
		return
	}

	// Inspect structured TurnOutcome when available: abnormal outcomes (error/interrupted/truncated)
	// fail/retry immediately with the structured reason instead of sending a premature-idle Reminder.
	isWakeupTurn := false
	if m.rt != nil {
		if ol, ok := m.rt.(interface {
			LastTurnOutcome(agentType, sessionID string) (protocol.TurnOutcome, bool)
		}); ok {
			if outcome, hasOutcome := ol.LastTurnOutcome(key.AgentType, key.SessionID); hasOutcome {
				isWakeupTurn = strings.HasPrefix(outcome.TurnID, "wakeup-")
				switch outcome.State {
				case "error", "interrupted", "truncated":
					if m.isShuttingDown() {
						return
					}
					_, bot, _, _ := m.resolveBotForTask(m.baseCtx, task.ProjectRoot, task.Type, botID)
					var bSpec BotSpec
					if bot != nil {
						bSpec = *bot
					}
					reason := strings.TrimSpace(outcome.Error)
					if reason == "" {
						reason = strings.TrimSpace(outcome.StopReason)
					}
					if reason == "" {
						reason = fmt.Sprintf("runtime turn ended with state %q", outcome.State)
					}
					m.failRunAndMaybeRetryWithStatus(m.baseCtx, *task, TaskRun{ID: runID, TaskID: taskID, BotID: botID, Attempt: attempt}, bSpec, RunStatusInterrupted, false, "runtime turn "+outcome.State+": "+reason)
					return
				case "cancelled":
					return
				}
			}
		}
	}

	// For CLIs with out-of-band background execution (e.g. agy background commands/subagents),
	// defer the premature-idle Reminder until the adapter leaves its background RUNNING state.
	if m.opts.CheckAdapterStillRunning != nil && m.opts.CheckAdapterStillRunning(key.AgentType, key.SessionID) {
		m.deferPrematureIdleReminderForBackground(key, rc, taskID, runID, botID, attempt, cli, sessID, workDir, tokenFile)
		return
	}

	m.handleNormalTurnEndedWithoutFinalize(key, rc, task, runID, botID, attempt, cli, sessID, workDir, tokenFile, false, 0, isWakeupTurn)
}

func (m *Manager) deferPrematureIdleReminderForBackground(
	key runtime.SessionKey,
	rc *RunTokenContext,
	taskID, runID, botID string,
	attempt int,
	cli, sessID, workDir, tokenFile string,
) {
	var initialTurnSeq uint64
	var turnSeqProvider interface {
		TurnFinishedSeq(agentType, sessionID string) uint64
	}
	if m.rt != nil {
		if tp, ok := m.rt.(interface {
			TurnFinishedSeq(agentType, sessionID string) uint64
		}); ok {
			turnSeqProvider = tp
			initialTurnSeq = tp.TurnFinishedSeq(key.AgentType, key.SessionID)
		}
	}

	m.mu.Lock()
	if m.shuttingDown || m.runsBySession[key] != rc || rc.State != runStateActive {
		m.mu.Unlock()
		return
	}
	if prevCh := m.bgIdleWaiters[key]; prevCh != nil {
		select {
		case prevCh <- struct{}{}:
		default:
		}
	}
	rc.BackgroundWaiting = true
	rc.BackgroundWaitGen++
	waitGen := rc.BackgroundWaitGen
	wakeCh := make(chan struct{}, 1)
	m.bgIdleWaiters[key] = wakeCh
	pollInterval := m.opts.BackgroundPollInterval
	waitCap := m.opts.BackgroundWaitCap
	m.wg.Add(1)
	m.mu.Unlock()

	go func() {
		defer m.wg.Done()
		defer func() {
			m.mu.Lock()
			if rc.BackgroundWaitGen == waitGen {
				rc.BackgroundWaiting = false
				if m.bgIdleWaiters[key] == wakeCh {
					delete(m.bgIdleWaiters, key)
				}
			}
			m.mu.Unlock()
		}()

		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		capTimer := time.NewTimer(waitCap)
		defer capTimer.Stop()

		for {
			capReached := false
			select {
			case <-m.baseCtx.Done():
				return
			case <-capTimer.C:
				capReached = true
			case <-wakeCh:
			case <-ticker.C:
			}

			if m.isReadOnly() || m.isShuttingDown() {
				return
			}
			m.mu.Lock()
			stillActive := !m.shuttingDown && m.runsBySession[key] == rc && rc.State == runStateActive && rc.BackgroundWaitGen == waitGen
			m.mu.Unlock()
			if !stillActive {
				return
			}
			// If the runtime session is still busy (e.g. an active agy reactive-wakeup
			// turn that FinishBackgroundWakeup has not yet settled), never invoke
			// handleNormalTurnEndedWithoutFinalize: keep waiting while !capReached, or
			// yield on capReached so the active turn's onRuntimeTurnFinished (bounded by
			// the run's execution timeout watchdog) owns the idle transition cleanly.
			rtBusy := false
			if m.rt != nil {
				if bl, ok := m.rt.(interface {
					IsSessionBusy(agentType, sessionID string) bool
				}); ok {
					rtBusy = bl.IsSessionBusy(key.AgentType, key.SessionID)
				}
			}
			// Check TurnFinishedSeq AFTER IsSessionBusy so that if runtime.Manager's
			// handleTurnFinished transitioned IsSessionBusy -> false right before our
			// check, we are guaranteed to observe the incremented turnFinishedSeq and
			// yield to that turn's onRuntimeTurnFinished callback.
			if turnSeqProvider != nil && turnSeqProvider.TurnFinishedSeq(key.AgentType, key.SessionID) > initialTurnSeq {
				return
			}
			if rtBusy {
				if capReached {
					return
				}
				continue
			}
			if !capReached && m.opts.CheckAdapterStillRunning != nil && m.opts.CheckAdapterStillRunning(key.AgentType, key.SessionID) {
				continue
			}

			task, err := m.store.GetTask(m.baseCtx, taskID)
			if err != nil || task == nil || task.Status != TaskStatusRunning {
				return
			}
			m.handleNormalTurnEndedWithoutFinalize(key, rc, task, runID, botID, attempt, cli, sessID, workDir, tokenFile, true, waitGen, false)
			return
		}
	}()
}

func (m *Manager) handleNormalTurnEndedWithoutFinalize(
	key runtime.SessionKey,
	rc *RunTokenContext,
	task *Task,
	runID, botID string,
	attempt int,
	cli, sessID, workDir, tokenFile string,
	fromBgWaiter bool,
	expectedWaitGen uint64,
	isWakeupTurn bool,
) {
	m.mu.Lock()
	if m.shuttingDown || m.runsBySession[key] != rc || rc.State != runStateActive {
		m.mu.Unlock()
		return
	}
	if fromBgWaiter && rc.BackgroundWaitGen != expectedWaitGen {
		// Already disarmed by an intervening onRuntimeTurnFinished (e.g. FinishBackgroundWakeup).
		m.mu.Unlock()
		return
	}
	// Disarm any active background waiter so FinishBackgroundWakeup and OnAdapterBackgroundIdle
	// cannot both invoke handleNormalTurnEndedWithoutFinalize for the same idle transition.
	if rc.BackgroundWaiting {
		rc.BackgroundWaitGen++
		rc.BackgroundWaiting = false
		if ch := m.bgIdleWaiters[key]; ch != nil {
			delete(m.bgIdleWaiters, key)
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
	if rc.ReminderInFlight && isWakeupTurn {
		// A reminder SendPrompt goroutine is already in flight; do not treat an
		// overlapping synthetic reactive-wakeup settlement (FinishBackgroundWakeup)
		// as the Bot ignoring the reminder. Record that the wakeup turn ended during
		// flight so the goroutine can retry immediately if SendPrompt bounces with ErrSessionBusy.
		rc.ReminderRetryPending = true
		m.mu.Unlock()
		return
	}
	if !rc.ReminderSent && m.rt != nil && sessID != "" {
		rc.ReminderSent = true
		rc.ReminderInFlight = true
		rc.ReminderRetryPending = false
		m.wg.Add(1)
		m.mu.Unlock()
		m.persistRunCheckpointForContext(m.baseCtx, rc)
		prefix := m.runCLIPrefix(tokenFile)
		reminder := fmt.Sprintf("Reminder: your turn ended without finalizing the task. Please run `%s task complete --summary \"...\"` or `%s task ask --prompt \"...\"`.", prefix, prefix)
		taskID := task.ID
		go func() {
			defer m.wg.Done()
			clearInFlight := func(revertReminderSent bool) {
				m.mu.Lock()
				if m.runsBySession[key] == rc {
					rc.ReminderInFlight = false
					rc.ReminderRetryPending = false
					if revertReminderSent && !m.shuttingDown && rc.State == runStateActive {
						rc.ReminderSent = false
					}
				}
				m.mu.Unlock()
			}
			for sendAttempt := 0; sendAttempt < 2; sendAttempt++ {
				if m.isReadOnly() || m.isShuttingDown() {
					shuttingDown := m.isShuttingDown()
					clearInFlight(!shuttingDown)
					if !shuttingDown {
						m.persistRunCheckpointForContext(m.baseCtx, rc)
					}
					return
				}
				rpcErr := m.rt.SendPrompt(m.baseCtx, cli, sessID, workDir, runtime.PromptInput{Text: reminder}, runtime.ConfigPatch{UseBotBroker: true})
				if rpcErr == nil {
					clearInFlight(false)
					return
				}
				if rpcErr.Code == protocol.ErrSessionBusy {
					// Another turn (e.g. reactive wakeup) was active when SendPrompt ran.
					// If that turn already finished while SendPrompt was in flight
					// (ReminderRetryPending == true), retry SendPrompt once now; otherwise
					// clear ReminderSent so that turn's onRuntimeTurnFinished delivers it.
					retryNow := false
					m.mu.Lock()
					if m.runsBySession[key] == rc {
						if rc.ReminderRetryPending && sendAttempt == 0 && !m.shuttingDown && rc.State == runStateActive {
							rc.ReminderRetryPending = false
							retryNow = true
						} else {
							rc.ReminderInFlight = false
							rc.ReminderRetryPending = false
							if !m.shuttingDown && rc.State == runStateActive {
								rc.ReminderSent = false
							}
						}
					}
					m.mu.Unlock()
					if retryNow {
						continue
					}
					m.persistRunCheckpointForContext(m.baseCtx, rc)
					return
				}
				clearInFlight(false)
				if m.isShuttingDown() {
					return
				}
				curTask, tErr := m.store.GetTask(m.baseCtx, taskID)
				if tErr != nil || curTask == nil || curTask.Status != TaskStatusRunning {
					return
				}
				_, bot, _, _ := m.resolveBotForTask(m.baseCtx, curTask.ProjectRoot, curTask.Type, botID)
				var bSpec BotSpec
				if bot != nil {
					bSpec = *bot
				}
				errMsg := fmt.Sprintf("failed to send reminder prompt: %s", rpcErr.Message)
				m.failRunAndMaybeRetryWithStatus(m.baseCtx, *curTask, TaskRun{ID: runID, TaskID: curTask.ID, BotID: botID, Attempt: attempt}, bSpec, RunStatusInterrupted, false, errMsg)
				return
			}
		}()
		return
	}
	m.mu.Unlock()

	if m.isShuttingDown() {
		return
	}
	_, bot, _, _ := m.resolveBotForTask(m.baseCtx, task.ProjectRoot, task.Type, botID)
	var bSpec BotSpec
	if bot != nil {
		bSpec = *bot
	}
	_, cliDisplay := m.resolveCLIBinary()
	m.failRunAndMaybeRetry(m.baseCtx, *task, TaskRun{ID: runID, TaskID: task.ID, BotID: botID, Attempt: attempt}, bSpec, fmt.Sprintf("bot exited without calling %s task complete", cliDisplay))
}

// --- Cron Triggers & Worktree Janitor (Phase 2) ---

func (m *Manager) EvaluateCronTriggers(ctx context.Context, now time.Time) int {
	if m.isReadOnly() {
		return 0
	}
	fired := 0
	for _, sc := range m.collectScopes(ctx) {
		reg, err := m.loadRegistryForScope(sc)
		if err != nil {
			continue
		}
		rep := ValidateRegistry(reg, m.cfg)
		for _, bot := range reg.Bots {
			if len(bot.Triggers) == 0 || rep.BotErrs[bot.ID] != "" {
				continue
			}
			trustStatus, enabled := m.trustStateForBot(ctx, bot)
			if trustStatus != TrustStatusTrusted || !enabled {
				continue
			}
			for _, tr := range bot.Triggers {
				sched, err := ParseCron(tr.Schedule)
				if err != nil {
					continue
				}
				var lastFired int64
				if cur, err := m.store.GetCronCursor(ctx, bot.ScopeRoot, bot.ID, tr.ID); err == nil {
					lastFired = cur.LastFiredAt
				}
				due, fireMinute, err := sched.IsDue(lastFired, now, tr.Timezone)
				if err != nil || !due {
					continue
				}
				creator := fmt.Sprintf("cron:%s:%s:%s", bot.ScopeRoot, bot.ID, tr.ID)
				if tr.EffectiveSkipIfRunning() {
					active, _ := m.store.HasActiveTaskByCreator(ctx, bot.ScopeRoot, creator)
					if active {
						_ = m.store.UpsertCronCursor(ctx, CronCursor{
							ScopeRoot:   bot.ScopeRoot,
							BotID:       bot.ID,
							TriggerID:   tr.ID,
							LastFiredAt: fireMinute.Unix(),
						})
						continue
					}
				}
				title := strings.TrimSpace(tr.Title)
				if title == "" {
					title = fmt.Sprintf("[%s] %s", bot.Name, tr.ID)
				}
				task, err := m.CreateTask(ctx, protocol.CreateTaskRequest{
					Type:        tr.TaskType,
					Title:       title,
					ProjectRoot: bot.ScopeRoot,
					TargetBotID: bot.ID,
					Fields:      tr.Fields,
					BodyMD:      tr.BodyMD,
				}, creator)
				if err == nil && task != nil {
					_ = m.store.UpsertCronCursor(ctx, CronCursor{
						ScopeRoot:   bot.ScopeRoot,
						BotID:       bot.ID,
						TriggerID:   tr.ID,
						LastFiredAt: fireMinute.Unix(),
						LastTaskID:  task.ID,
					})
					fired++
				}
			}
		}
	}
	return fired
}

func (m *Manager) RunWorktreeJanitor(ctx context.Context) int {
	if m.isReadOnly() {
		return 0
	}
	recs, err := m.store.ListWorktreeRecords(ctx, "")
	if err != nil {
		return 0
	}
	cleaned := 0
	now := m.nowFunc().Unix()
	for _, rec := range recs {
		if !rec.ExistsOnDisk || !IsTerminalTaskStatus(rec.TaskStatus) {
			continue
		}
		if active, err := m.store.HasWorktreeActiveRefs(ctx, rec.WorktreePath); err != nil || active {
			continue
		}
		if !m.tryReserveWorktree(ctx, rec.WorktreePath, "janitor:"+rec.WorktreePath) {
			continue
		}
		retainHours := 24
		if reg, err := m.loadRegistryForScope(rec.ProjectRoot); err == nil {
			if b, ok := reg.Bots[rec.BotID]; ok && b.Workspace.RetainHours > 0 {
				retainHours = b.Workspace.RetainHours
			}
		}
		lastActive := rec.CreatedAt
		if latest, lErr := m.store.LatestWorktreeActivityUnix(ctx, rec.WorktreePath); lErr == nil && latest > lastActive {
			lastActive = latest
		}
		if now-lastActive >= int64(retainHours)*3600 {
			if err := m.wt.Cleanup(ctx, rec.ProjectRoot, rec.WorktreePath); err == nil {
				cleaned++
			}
		}
		m.releaseWorktree(rec.WorktreePath, "janitor:"+rec.WorktreePath)
	}
	return cleaned
}

// --- Task Group Lifecycle & Diagnostics ---

func deriveTaskGroupStatus(status string, counts protocol.TaskGroupCounts) string {
	if status != TaskGroupStatusActive {
		return status
	}
	if counts.Total == 0 {
		return TaskGroupStatusActive
	}
	if counts.NeedsYou > 0 || counts.PendingApproval > 0 {
		return TaskStatusNeedsYou
	}
	if counts.Running > 0 || counts.GateChecking > 0 {
		return TaskStatusRunning
	}
	if counts.Ready > 0 || counts.Staged > 0 {
		return TaskStatusReady
	}
	if counts.Failed > 0 {
		return TaskStatusFailed
	}
	if counts.Completed > 0 {
		return TaskStatusCompleted
	}
	return TaskStatusCancelled
}

func computeTaskGroupCounts(tasks []Task) protocol.TaskGroupCounts {
	var c protocol.TaskGroupCounts
	for _, t := range tasks {
		c.Total++
		switch t.Status {
		case TaskStatusStaged:
			c.Staged++
		case TaskStatusPendingApproval:
			c.PendingApproval++
		case TaskStatusReady:
			c.Ready++
		case TaskStatusRunning:
			c.Running++
		case TaskStatusGateChecking:
			c.GateChecking++
		case TaskStatusNeedsYou:
			c.NeedsYou++
		case TaskStatusCompleted:
			c.Completed++
		case TaskStatusFailed:
			c.Failed++
		case TaskStatusCancelled:
			c.Cancelled++
		}
	}
	return c
}

func toProtocolTaskGroupSummary(tg TaskGroup, tasks []Task) protocol.TaskGroupSummary {
	projName := "Global"
	if tg.ProjectRoot != "" {
		projName = filepath.Base(tg.ProjectRoot)
	}
	counts := computeTaskGroupCounts(tasks)
	return protocol.TaskGroupSummary{
		ID:            tg.ID,
		ProjectRoot:   tg.ProjectRoot,
		ProjectName:   projName,
		Title:         tg.Title,
		Description:   tg.Description,
		Status:        tg.Status,
		DerivedStatus: deriveTaskGroupStatus(tg.Status, counts),
		Context:       tg.Context,
		BotLimits:     tg.BotLimits,
		Counts:        counts,
		CreatedBy:     tg.CreatedBy,
		CreatedAt:     tg.CreatedAt,
		UpdatedAt:     tg.UpdatedAt,
	}
}

func (m *Manager) buildTaskGroupSummary(ctx context.Context, tg TaskGroup) protocol.TaskGroupSummary {
	tasks, _ := m.store.ListTasksByGroup(ctx, tg.ID, true)
	return toProtocolTaskGroupSummary(tg, tasks)
}

func (m *Manager) emitTaskGroupUpdated(summary protocol.TaskGroupSummary) {
	m.emitEvent(protocol.EventTaskGroupUpdated, summary)
}

func (m *Manager) CreateTaskGroup(ctx context.Context, req protocol.CreateTaskGroupRequest, createdBy string) (*protocol.TaskGroupSummary, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "title is required"}
	}
	canonProj, _, err := CanonicalProjectRoot(req.ProjectRoot)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
	}
	if canonProj != "" {
		if !m.isPathAllowed(canonProj) {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project_root outside allowed_roots"}
		}
		m.RegisterProject(canonProj)
	}
	if err := validateBotLimits(req.BotLimits); err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
	}

	status := TaskGroupStatusActive
	if createdBy == "local-cli" || req.Draft {
		status = TaskGroupStatusDraft
	}
	if strings.TrimSpace(createdBy) == "" {
		createdBy = "owner"
	}

	tg, err := m.store.CreateTaskGroup(ctx, TaskGroup{
		ProjectRoot: canonProj,
		Title:       title,
		Description: strings.TrimSpace(req.Description),
		Status:      status,
		Context:     req.Context,
		BotLimits:   req.BotLimits,
		CreatedBy:   createdBy,
	})
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
	}
	summary := toProtocolTaskGroupSummary(*tg, nil)
	m.emitTaskGroupUpdated(summary)
	return &summary, nil
}

func (m *Manager) SubmitTaskGroup(ctx context.Context, groupID string) (*protocol.TaskGroupSummary, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_group_id is required"}
	}
	unlockGroup := m.lockTaskGroup(groupID)
	defer unlockGroup()

	tg, err := m.store.GetTaskGroup(ctx, groupID)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	if tg.Status != TaskGroupStatusDraft {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("task group %q is in status %q, expected draft", tg.ID, tg.Status)}
	}

	rootStaged, err := m.store.ListRootStagedGroupTasks(ctx, tg.ID)
	if err != nil {
		return nil, err
	}
	if len(rootStaged) == 0 {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("task group %q has no staged tasks to submit", tg.ID)}
	}

	expectedIDs := make([]string, 0, len(rootStaged))
	allReadOnly := true
	for _, t := range rootStaged {
		expectedIDs = append(expectedIDs, t.ID)
		if !allReadOnly {
			continue
		}
		_, bot, _, bErr := m.resolveBotForTask(ctx, t.ProjectRoot, t.Type, t.TargetBotID)
		if bErr != nil || bot == nil {
			allReadOnly = false
			continue
		}
		trustStatus, enabled := m.trustStateForBot(ctx, *bot)
		if trustStatus != TrustStatusTrusted || !enabled {
			allReadOnly = false
			continue
		}
		eff, pErr := ResolveEffectivePolicy(m.cfg, *bot, t.PermissionGrant, t.RuntimeOverride)
		if pErr != nil {
			allReadOnly = false
			continue
		}
		strictlyReadOnly := (eff.WorkspaceMode == WorkspaceNone || eff.WorkspaceMode == WorkspaceReadOnly) &&
			eff.CLIPermission == CLIPermDefault &&
			!eff.ApprovalOnStart
		if !strictlyReadOnly {
			allReadOnly = false
		}
	}

	if allReadOnly {
		updatedTG, promoted, aErr := m.store.ActivateTaskGroupAndPromote(
			ctx,
			tg.ID,
			[]string{TaskGroupStatusDraft},
			nil,
			expectedIDs,
			true,
		)
		if aErr != nil {
			return nil, mapStoreErr(aErr)
		}
		for _, pt := range promoted {
			_, _ = m.store.AppendEvent(ctx, TaskEvent{
				TaskID:  pt.ID,
				Kind:    "lifecycle",
				Summary: fmt.Sprintf("Promoted to ready via read-only task group %s submission", tg.ID),
			})
			m.emitTaskUpdated(pt)
		}
		summary := m.buildTaskGroupSummary(ctx, *updatedTG)
		m.emitTaskGroupUpdated(summary)
		m.triggerSchedule()
		return &summary, nil
	}

	updatedTG, uErr := m.store.TransitionTaskGroupStatus(
		ctx,
		tg.ID,
		[]string{TaskGroupStatusDraft},
		TaskGroupUpdate{Status: TaskGroupStatusPendingApproval},
	)
	if uErr != nil {
		return nil, mapStoreErr(uErr)
	}
	summary := m.buildTaskGroupSummary(ctx, *updatedTG)
	eventSummary := summary
	eventSummary.MachineID = m.cfg.MachineID
	eventSummary.MachineName = m.cfg.MachineName
	eventSummary.Notify = true
	m.emitTaskGroupUpdated(eventSummary)
	return &summary, nil
}

func (m *Manager) ApproveTaskGroup(ctx context.Context, req protocol.ApproveTaskGroupRequest, actor string) (*protocol.TaskGroupSummary, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	groupID := strings.TrimSpace(req.TaskGroupID)
	decision := strings.ToLower(strings.TrimSpace(req.Decision))
	if groupID == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_group_id is required"}
	}
	if decision != "approve" && decision != "cancel" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "decision must be approve or cancel"}
	}
	if req.BotLimits != nil {
		if err := validateBotLimits(req.BotLimits); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
		}
	}
	unlockGroup := m.lockTaskGroup(groupID)
	defer unlockGroup()

	tg, err := m.store.GetTaskGroup(ctx, groupID)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	if tg.Status != TaskGroupStatusPendingApproval && tg.Status != TaskGroupStatusDraft {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("task group %q is in status %q and cannot be approved/cancelled via approve_task_group", tg.ID, tg.Status)}
	}
	if strings.TrimSpace(actor) == "" {
		actor = "owner"
	}

	if decision == "approve" {
		updatedTG, promoted, aErr := m.store.ActivateTaskGroupAndPromote(
			ctx,
			tg.ID,
			[]string{TaskGroupStatusDraft, TaskGroupStatusPendingApproval},
			req.BotLimits,
			nil,
			false,
		)
		if aErr != nil {
			return nil, mapStoreErr(aErr)
		}
		for _, pt := range promoted {
			var detail map[string]any
			if note := strings.TrimSpace(req.Note); note != "" {
				detail = map[string]any{"note": truncateUTF8(note, 600)}
			}
			_, _ = m.store.AppendEvent(ctx, TaskEvent{
				TaskID:  pt.ID,
				Kind:    "lifecycle",
				Summary: fmt.Sprintf("Approved and promoted to ready via task group %s by %s", tg.ID, actor),
				Detail:  detail,
			})
			m.emitTaskUpdated(pt)
		}
		summary := m.buildTaskGroupSummary(ctx, *updatedTG)
		m.emitTaskGroupUpdated(summary)
		m.triggerSchedule()
		return &summary, nil
	}

	// decision == "cancel"
	reason := "task group approval cancelled by " + actor
	if note := strings.TrimSpace(req.Note); note != "" {
		reason += ": " + note
	}
	tasks, err := m.store.ListTasksByGroup(ctx, tg.ID, false)
	if err != nil {
		return nil, err
	}
	for _, t := range tasks {
		if !IsTerminalTaskStatus(t.Status) {
			if _, cErr := m.CancelTask(ctx, t.ID, reason); cErr != nil && !isNotFoundErr(cErr) {
				return nil, cErr
			}
		}
	}
	updatedTG, uErr := m.store.ArchiveTaskGroup(
		ctx,
		tg.ID,
		[]string{TaskGroupStatusDraft, TaskGroupStatusPendingApproval},
	)
	if uErr != nil {
		return nil, mapStoreErr(uErr)
	}
	summary := m.buildTaskGroupSummary(ctx, *updatedTG)
	m.emitTaskGroupUpdated(summary)
	return &summary, nil
}

func (m *Manager) UpdateTaskGroup(ctx context.Context, req protocol.UpdateTaskGroupRequest) (*protocol.TaskGroupSummary, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	groupID := strings.TrimSpace(req.TaskGroupID)
	if groupID == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_group_id is required"}
	}
	unlockGroup := m.lockTaskGroup(groupID)
	defer unlockGroup()

	tg, err := m.store.GetTaskGroup(ctx, groupID)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	if tg.Status == TaskGroupStatusArchived {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("task group %q is archived", tg.ID)}
	}
	nextStatus := strings.TrimSpace(req.Status)
	allowedFrom := []string{TaskGroupStatusDraft, TaskGroupStatusPendingApproval, TaskGroupStatusActive, TaskGroupStatusPaused}
	if nextStatus != "" {
		if nextStatus != TaskGroupStatusActive && nextStatus != TaskGroupStatusPaused {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("invalid status %q for update_task_group (expected active | paused)", nextStatus)}
		}
		if tg.Status == TaskGroupStatusDraft || tg.Status == TaskGroupStatusPendingApproval {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("task group %q is %s; use approve_task_group to activate", tg.ID, tg.Status)}
		}
		allowedFrom = []string{TaskGroupStatusActive, TaskGroupStatusPaused}
	}
	if req.BotLimits != nil {
		if err := validateBotLimits(req.BotLimits); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
		}
	}

	updatedTG, err := m.store.TransitionTaskGroupStatus(ctx, tg.ID, allowedFrom, TaskGroupUpdate{
		Title:       strings.TrimSpace(req.Title),
		Description: req.Description,
		Status:      nextStatus,
		BotLimits:   req.BotLimits,
	})
	if err != nil {
		return nil, mapStoreErr(err)
	}
	summary := m.buildTaskGroupSummary(ctx, *updatedTG)
	m.emitTaskGroupUpdated(summary)
	if updatedTG.Status == TaskGroupStatusActive && (nextStatus == TaskGroupStatusActive || req.BotLimits != nil) {
		m.triggerSchedule()
	}
	return &summary, nil
}

func (m *Manager) CancelTaskGroup(ctx context.Context, req protocol.CancelTaskGroupRequest) (*protocol.TaskGroupSummary, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	groupID := strings.TrimSpace(req.TaskGroupID)
	if groupID == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_group_id is required"}
	}
	unlockGroup := m.lockTaskGroup(groupID)
	defer unlockGroup()

	tg, err := m.store.GetTaskGroup(ctx, groupID)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	origStatus := tg.Status
	pausedTemporarily := false
	// Temporarily pause active groups so the scheduler cannot claim ready member tasks mid-cancellation.
	if origStatus == TaskGroupStatusActive {
		if _, err := m.store.TransitionTaskGroupStatus(
			ctx,
			tg.ID,
			[]string{TaskGroupStatusActive},
			TaskGroupUpdate{Status: TaskGroupStatusPaused},
		); err != nil {
			return nil, mapStoreErr(err)
		}
		pausedTemporarily = true
	}

	restorePausedOnErr := func() {
		if !pausedTemporarily {
			return
		}
		rCtx := context.WithoutCancel(ctx)
		if restored, rErr := m.store.TransitionTaskGroupStatus(
			rCtx,
			tg.ID,
			[]string{TaskGroupStatusPaused},
			TaskGroupUpdate{Status: TaskGroupStatusActive},
		); rErr == nil && restored != nil {
			m.emitTaskGroupUpdated(m.buildTaskGroupSummary(rCtx, *restored))
			m.triggerSchedule()
			return
		}
		if cur, gErr := m.store.GetTaskGroup(rCtx, tg.ID); gErr == nil && cur != nil {
			m.emitTaskGroupUpdated(m.buildTaskGroupSummary(rCtx, *cur))
		}
	}

	reason := "task group cancelled"
	if r := strings.TrimSpace(req.Reason); r != "" {
		reason += ": " + r
	}

	var firstErr error
	for pass := 0; pass < 5; pass++ {
		tasks, listErr := m.store.ListTasksByGroup(ctx, tg.ID, false)
		if listErr != nil {
			restorePausedOnErr()
			return nil, mapStoreErr(listErr)
		}
		// Cancel queued/staged tasks first, then abort running/gate_checking tasks.
		var nonRunning []Task
		var runningTasks []Task
		for _, t := range tasks {
			if IsTerminalTaskStatus(t.Status) {
				continue
			}
			if t.Status == TaskStatusRunning || t.Status == TaskStatusGateChecking {
				runningTasks = append(runningTasks, t)
			} else {
				nonRunning = append(nonRunning, t)
			}
		}
		if len(nonRunning) == 0 && len(runningTasks) == 0 {
			break
		}
		for _, t := range nonRunning {
			if _, cErr := m.CancelTask(ctx, t.ID, reason); cErr != nil && !isNotFoundErr(cErr) && firstErr == nil {
				firstErr = cErr
			}
		}
		for _, t := range runningTasks {
			if _, cErr := m.CancelTask(ctx, t.ID, reason); cErr != nil && !isNotFoundErr(cErr) && firstErr == nil {
				firstErr = cErr
			}
		}
		if firstErr != nil {
			restorePausedOnErr()
			return nil, firstErr
		}
	}

	var (
		updatedTG *TaskGroup
		uErr      error
	)
	switch origStatus {
	case TaskGroupStatusDraft, TaskGroupStatusPendingApproval:
		updatedTG, uErr = m.store.ArchiveTaskGroup(ctx, tg.ID, []string{origStatus})
	case TaskGroupStatusActive:
		updatedTG, uErr = m.store.TransitionTaskGroupStatus(
			ctx,
			tg.ID,
			[]string{TaskGroupStatusPaused},
			TaskGroupUpdate{Status: TaskGroupStatusActive},
		)
	default:
		updatedTG, uErr = m.store.TransitionTaskGroupStatus(
			ctx,
			tg.ID,
			[]string{origStatus},
			TaskGroupUpdate{Status: origStatus},
		)
	}
	if uErr != nil {
		restorePausedOnErr()
		return nil, mapStoreErr(uErr)
	}
	summary := m.buildTaskGroupSummary(ctx, *updatedTG)
	m.emitTaskGroupUpdated(summary)
	m.triggerSchedule()
	return &summary, nil
}

func (m *Manager) ArchiveTaskGroup(ctx context.Context, req protocol.ArchiveTaskGroupRequest) (*protocol.TaskGroupSummary, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	groupID := strings.TrimSpace(req.TaskGroupID)
	if groupID == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_group_id is required"}
	}
	unlockGroup := m.lockTaskGroup(groupID)
	defer unlockGroup()

	updatedTG, err := m.store.ArchiveTaskGroup(ctx, groupID, nil)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	summary := m.buildTaskGroupSummary(ctx, *updatedTG)
	m.emitTaskGroupUpdated(summary)
	return &summary, nil
}

func (m *Manager) ListTaskGroups(ctx context.Context, req protocol.ListTaskGroupsRequest) (*protocol.ListTaskGroupsResponse, error) {
	proj := req.ProjectRoot
	if proj != "" {
		if canon, _, err := CanonicalProjectRoot(proj); err == nil {
			proj = canon
		}
	}
	groups, err := m.store.ListTaskGroups(ctx, TaskGroupFilter{
		Scope:           req.Scope,
		ProjectRoot:     proj,
		Status:          req.Status,
		IncludeArchived: req.IncludeArchived,
	})
	if err != nil {
		return nil, err
	}
	items := make([]protocol.TaskGroupSummary, 0, len(groups))
	for _, tg := range groups {
		items = append(items, m.buildTaskGroupSummary(ctx, tg))
	}
	return &protocol.ListTaskGroupsResponse{
		MachineID: m.cfg.MachineID,
		Groups:    items,
	}, nil
}

func (m *Manager) GetTaskGroupDetail(ctx context.Context, groupID string) (*protocol.TaskGroupDetailResponse, error) {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "task_group_id is required"}
	}
	tg, err := m.store.GetTaskGroup(ctx, groupID)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	tasks, err := m.store.ListTasksByGroup(ctx, tg.ID, true)
	if err != nil {
		return nil, err
	}
	openAsks, _ := m.store.ListOpenAsks(ctx, tg.ProjectRoot)
	asksByTask := make(map[string]int)
	for _, a := range openAsks {
		asksByTask[a.TaskID]++
	}
	wrr := newWaitingReasonResolver(m)
	wrr.groups[tg.ID] = tg
	wrr.groupsLoaded[tg.ID] = true

	taskItems := make([]protocol.TaskSummary, 0, len(tasks))
	for _, t := range tasks {
		s := toProtocolTaskSummary(t)
		s.OpenAskCount = asksByTask[t.ID]
		s.WaitingReason = wrr.resolve(ctx, t)
		taskItems = append(taskItems, s)
	}
	return &protocol.TaskGroupDetailResponse{
		MachineID: m.cfg.MachineID,
		Group:     toProtocolTaskGroupSummary(*tg, tasks),
		Tasks:     taskItems,
	}, nil
}

type waitingReasonResolver struct {
	mgr          *Manager
	groups       map[string]*TaskGroup
	groupsLoaded map[string]bool
	activeLocks  map[string]map[string]int
	regs         map[string]*ScopeRegistry
	regsLoaded   map[string]bool
	globalReg    *ScopeRegistry
	globalLoaded bool
	groupBotRuns map[string]int
}

func newWaitingReasonResolver(m *Manager) *waitingReasonResolver {
	return &waitingReasonResolver{
		mgr:          m,
		groups:       make(map[string]*TaskGroup),
		groupsLoaded: make(map[string]bool),
		activeLocks:  make(map[string]map[string]int),
		regs:         make(map[string]*ScopeRegistry),
		regsLoaded:   make(map[string]bool),
		groupBotRuns: make(map[string]int),
	}
}

func (r *waitingReasonResolver) getGroup(ctx context.Context, groupID string) *TaskGroup {
	if groupID == "" {
		return nil
	}
	if !r.groupsLoaded[groupID] {
		if tg, err := r.mgr.store.GetTaskGroup(ctx, groupID); err == nil {
			r.groups[groupID] = tg
		}
		r.groupsLoaded[groupID] = true
	}
	return r.groups[groupID]
}

func (r *waitingReasonResolver) getActiveLocks(ctx context.Context, scopeRoot string) map[string]int {
	if locks, ok := r.activeLocks[scopeRoot]; ok {
		return locks
	}
	locks, err := r.mgr.store.ActiveLockCounts(ctx, scopeRoot)
	if err != nil || locks == nil {
		locks = map[string]int{}
	}
	r.activeLocks[scopeRoot] = locks
	return locks
}

func (r *waitingReasonResolver) resolveBot(projectRoot, taskType, targetBotID string) *BotSpec {
	if projectRoot != "" {
		if !r.regsLoaded[projectRoot] {
			if reg, err := r.mgr.loadRegistryForScope(projectRoot); err == nil {
				r.regs[projectRoot] = reg
			}
			r.regsLoaded[projectRoot] = true
		}
		if bot := matchBotInRegistry(r.regs[projectRoot], taskType, targetBotID); bot != nil {
			return bot
		}
	}
	if !r.globalLoaded {
		if gReg, err := r.mgr.loadRegistryForScope(""); err == nil {
			r.globalReg = gReg
		}
		r.globalLoaded = true
	}
	return matchBotInRegistry(r.globalReg, taskType, targetBotID)
}

func (r *waitingReasonResolver) getGroupBotRunning(ctx context.Context, groupID, botID string) int {
	key := groupID + "|" + botID
	if cnt, ok := r.groupBotRuns[key]; ok {
		return cnt
	}
	cnt, _ := r.mgr.store.CountActiveRunsForBotInGroup(ctx, botID, groupID)
	r.groupBotRuns[key] = cnt
	return cnt
}

func (r *waitingReasonResolver) resolve(ctx context.Context, t Task) string {
	if t.Status == TaskStatusStaged {
		if t.ParentID == "" && t.TaskGroupID != "" {
			if tg := r.getGroup(ctx, t.TaskGroupID); tg != nil {
				if tg.Status == TaskGroupStatusDraft || tg.Status == TaskGroupStatusPendingApproval {
					return "waiting_group_approval"
				}
			}
		}
		return ""
	}
	if t.Status != TaskStatusReady {
		return ""
	}
	var tg *TaskGroup
	if t.TaskGroupID != "" {
		tg = r.getGroup(ctx, t.TaskGroupID)
		if tg != nil {
			switch tg.Status {
			case TaskGroupStatusDraft, TaskGroupStatusPendingApproval:
				return "waiting_group_approval"
			case TaskGroupStatusPaused:
				return "waiting_group_paused"
			}
		}
	}
	if len(t.DependsOn) > 0 {
		if ok, err := r.mgr.store.AreDependenciesCompleted(ctx, t.DependsOn, t.DependsMode); err == nil && !ok {
			return "waiting_dependencies"
		}
	}
	bot := r.resolveBot(t.ProjectRoot, t.Type, t.TargetBotID)
	if bot == nil {
		return ""
	}
	var groupCtx map[string]any
	if tg != nil {
		groupCtx = tg.Context
	}
	if locks, err := ResolveTaskLocks(*bot, t, groupCtx); err == nil && len(locks) > 0 {
		active := r.getActiveLocks(ctx, t.ProjectRoot)
		for _, lk := range locks {
			if active[lk.Key] >= lk.Limit {
				return "waiting_lock:" + lk.Key
			}
		}
	}
	if tg != nil {
		if limit, hasLimit := tg.BotLimits[bot.ID]; hasLimit {
			effLimit := limit
			if effLimit < 0 {
				effLimit = 0
			}
			if maxConc := bot.Budget.EffectiveConcurrency(); effLimit > maxConc {
				effLimit = maxConc
			}
			if r.getGroupBotRunning(ctx, tg.ID, bot.ID) >= effLimit {
				return "waiting_group_limit"
			}
		}
	}
	return ""
}

// --- Read / Phase 2 & 3 Management APIs ---

func (m *Manager) ListTasks(ctx context.Context, req protocol.ListTasksRequest) (*protocol.ListTasksResponse, error) {
	proj := req.ProjectRoot
	if proj != "" {
		if canon, _, err := CanonicalProjectRoot(proj); err == nil {
			proj = canon
		}
	}
	tasks, err := m.store.ListTasks(ctx, TaskFilter{
		Scope:           req.Scope,
		ProjectRoot:     proj,
		GroupID:         req.GroupID,
		TaskGroupID:     strings.TrimSpace(req.TaskGroupID),
		BotID:           req.BotID,
		Status:          req.Status,
		RootID:          req.RootID,
		IncludeArchived: req.IncludeArchived,
		Limit:           req.Limit,
	})
	if err != nil {
		return nil, err
	}
	openAsks, _ := m.store.ListOpenAsks(ctx, proj)
	asksByTask := make(map[string]int)
	askItems := make([]protocol.TaskAskItem, 0, len(openAsks))
	for _, a := range openAsks {
		asksByTask[a.TaskID]++
		askItems = append(askItems, toProtocolAsk(a))
	}
	wrr := newWaitingReasonResolver(m)
	items := make([]protocol.TaskSummary, 0, len(tasks))
	for _, t := range tasks {
		s := toProtocolTaskSummary(t)
		s.OpenAskCount = asksByTask[t.ID]
		s.WaitingReason = wrr.resolve(ctx, t)
		items = append(items, s)
	}
	return &protocol.ListTasksResponse{
		MachineID: m.cfg.MachineID,
		Tasks:     items,
		OpenAsks:  askItems,
	}, nil
}

func (m *Manager) GetTaskDetail(ctx context.Context, taskID string) (*protocol.TaskDetailResponse, error) {
	task, err := m.store.GetTask(ctx, taskID)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	runs, _ := m.store.ListRuns(ctx, task.ID)
	events, _ := m.store.ListEvents(ctx, task.ID, 300)
	asks, _ := m.store.ListAsksByTask(ctx, task.ID)
	children, _ := m.store.ListChildren(ctx, task.ID)

	runItems := make([]protocol.TaskRunSummary, 0, len(runs))
	for _, r := range runs {
		runItems = append(runItems, protocol.TaskRunSummary{
			ID:           r.ID,
			TaskID:       r.TaskID,
			BotID:        r.BotID,
			Attempt:      r.Attempt,
			AgentType:    r.AgentType,
			SessionID:    r.SessionID,
			WorktreePath: r.WorktreePath,
			BranchName:   r.BranchName,
			Status:       r.Status,
			ErrorMsg:     r.ErrorMsg,
			StartedAt:    r.StartedAt,
			FinishedAt:   r.FinishedAt,
		})
	}
	evItems := make([]protocol.TaskEventItem, 0, len(events))
	for _, e := range events {
		evItems = append(evItems, protocol.TaskEventItem{
			ID:        e.ID,
			TaskID:    e.TaskID,
			RunID:     e.RunID,
			Seq:       e.Seq,
			Kind:      e.Kind,
			Summary:   e.Summary,
			Detail:    e.Detail,
			CreatedAt: e.CreatedAt,
		})
	}
	askItems := make([]protocol.TaskAskItem, 0, len(asks))
	openCount := 0
	for _, a := range asks {
		if a.Status == AskStatusOpen {
			openCount++
		}
		askItems = append(askItems, toProtocolAsk(a))
	}
	wrr := newWaitingReasonResolver(m)
	childItems := make([]protocol.TaskSummary, 0, len(children))
	for _, c := range children {
		cs := toProtocolTaskSummary(c)
		cs.WaitingReason = wrr.resolve(ctx, c)
		childItems = append(childItems, cs)
	}

	ts := toProtocolTaskSummary(*task)
	ts.OpenAskCount = openCount
	ts.WaitingReason = wrr.resolve(ctx, *task)
	return &protocol.TaskDetailResponse{
		MachineID:       m.cfg.MachineID,
		Task:            ts,
		Fields:          task.Fields,
		BodyMD:          task.BodyMD,
		PermissionGrant: task.PermissionGrant,
		Runs:            runItems,
		Events:          evItems,
		Asks:            askItems,
		Children:        childItems,
	}, nil
}

func (m *Manager) ListWorktrees(ctx context.Context, projectRoot string) (*protocol.ListWorktreesResponse, error) {
	if projectRoot != "" {
		if canon, _, err := CanonicalProjectRoot(projectRoot); err == nil {
			projectRoot = canon
		}
	}
	recs, err := m.store.ListWorktreeRecords(ctx, projectRoot)
	if err != nil {
		return nil, err
	}
	return &protocol.ListWorktreesResponse{
		MachineID: m.cfg.MachineID,
		Worktrees: recs,
	}, nil
}

func (m *Manager) CleanupWorktree(ctx context.Context, req protocol.CleanupWorktreeRequest) error {
	if err := m.checkWritable(); err != nil {
		return err
	}
	canonWT := filepath.Clean(strings.TrimSpace(req.WorktreePath))
	if abs, err := filepath.Abs(canonWT); err == nil {
		canonWT = filepath.Clean(abs)
	}
	if eval, err := filepath.EvalSymlinks(canonWT); err == nil {
		canonWT = filepath.Clean(eval)
	}
	if active, err := m.store.HasWorktreeActiveRefs(ctx, canonWT); err != nil || active {
		return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "worktree is currently referenced by an active or queued task"}
	}
	if !m.tryReserveWorktree(ctx, canonWT, "cleanup:"+canonWT) {
		return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "worktree is currently reserved by an active run"}
	}
	defer m.releaseWorktree(canonWT, "cleanup:"+canonWT)
	if req.ProjectRoot != "" && !m.isPathAllowed(req.ProjectRoot) {
		return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project_root outside allowed_roots"}
	}
	return m.wt.Cleanup(ctx, req.ProjectRoot, canonWT)
}

func (m *Manager) GetBotMemory(ctx context.Context, scopeRoot, botID string) (*protocol.BotMemoryResponse, error) {
	canon, _, err := CanonicalProjectRoot(scopeRoot)
	if err != nil {
		return nil, err
	}
	if canon != "" && !m.isPathAllowed(canon) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "scope_root outside allowed_roots"}
	}
	reg, err := m.loadRegistryForScope(canon)
	if err != nil {
		return nil, err
	}
	bot, ok := reg.Bots[botID]
	if !ok {
		return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "bot not found"}
	}
	content := ""
	var updatedAt int64
	data, rErr := readFileNoSymlink(bot.DirPath, "MEMORY.md", maxBotMemoryBytes)
	if rErr != nil && !os.IsNotExist(rErr) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: rErr.Error()}
	}
	if rErr == nil {
		content = string(data)
		if info, err := os.Lstat(bot.MemoryPath); err == nil {
			updatedAt = info.ModTime().Unix()
		}
	}
	return &protocol.BotMemoryResponse{
		ScopeRoot: bot.ScopeRoot,
		BotID:     bot.ID,
		Path:      bot.MemoryPath,
		Content:   content,
		UpdatedAt: updatedAt,
	}, nil
}

func (m *Manager) SaveBotMemory(ctx context.Context, req protocol.SaveBotMemoryRequest) (*protocol.BotMemoryResponse, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	if len(req.Content) > maxBotMemoryBytes {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "MEMORY.md exceeds 256 KiB size limit"}
	}
	canon, _, err := CanonicalProjectRoot(req.ScopeRoot)
	if err != nil {
		return nil, err
	}
	if canon != "" && !m.isPathAllowed(canon) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "scope_root outside allowed_roots"}
	}
	reg, err := m.loadRegistryForScope(canon)
	if err != nil {
		return nil, err
	}
	bot, ok := reg.Bots[req.BotID]
	if !ok {
		return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "bot not found"}
	}
	if _, err := writeFileNoSymlink(bot.DirPath, "MEMORY.md", []byte(req.Content), true); err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: err.Error()}
	}
	return m.GetBotMemory(ctx, canon, req.BotID)
}

func (m *Manager) GetTaskMetrics(ctx context.Context, req protocol.GetTaskMetricsRequest) (*protocol.TaskMetricsResponse, error) {
	proj := req.ProjectRoot
	if proj != "" {
		if canon, _, err := CanonicalProjectRoot(proj); err == nil {
			proj = canon
		}
	}
	return m.store.GetMetrics(ctx, m.cfg.MachineID, proj, req.WindowHours)
}

func (m *Manager) ArchiveTasks(ctx context.Context, req protocol.ArchiveTasksRequest) (*protocol.ArchiveTasksResponse, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	proj := req.ProjectRoot
	if proj != "" {
		if canon, _, err := CanonicalProjectRoot(proj); err == nil {
			proj = canon
		}
	}

	groupIDs, err := m.store.ListArchivableTaskGroupIDs(ctx, proj, req.OlderThanHours)
	if err != nil {
		return nil, err
	}

	archivedTasks := 0
	archivedGroups := 0
	for _, gid := range groupIDs {
		var (
			updatedTG *TaskGroup
			nTasks    int
			ok        bool
			gErr      error
		)
		func(groupID string) {
			unlockGroup := m.lockTaskGroup(groupID)
			defer unlockGroup()
			updatedTG, nTasks, ok, gErr = m.store.ArchiveDoneTaskGroup(ctx, groupID, req.OlderThanHours)
			if gErr == nil && ok && updatedTG != nil {
				summary := m.buildTaskGroupSummary(ctx, *updatedTG)
				m.emitTaskGroupUpdated(summary)
			}
		}(gid)
		if gErr != nil {
			return nil, gErr
		}
		if ok {
			archivedGroups++
			archivedTasks += nTasks
		}
	}

	standaloneArchived, purged, err := m.store.ArchiveStandaloneTasks(ctx, proj, req.OlderThanHours, req.PurgeArchived)
	if err != nil {
		return nil, err
	}
	return &protocol.ArchiveTasksResponse{
		Archived:       archivedTasks + standaloneArchived,
		ArchivedGroups: archivedGroups,
		Purged:         purged,
	}, nil
}

// --- Helpers ---

func (m *Manager) emitTaskUpdated(t Task) {
	m.emitEvent(protocol.EventTaskUpdated, toProtocolTaskSummary(t))
}

func (m *Manager) emitAskOpened(t Task, a TaskAsk, notify bool) {
	projName := ""
	if t.ProjectRoot != "" {
		projName = filepath.Base(t.ProjectRoot)
	}
	m.emitEvent(protocol.EventTaskAskOpened, protocol.TaskAskOpenedEvent{
		MachineID:   m.cfg.MachineID,
		MachineName: m.cfg.MachineName,
		ProjectName: projName,
		TaskTitle:   t.Title,
		Ask:         toProtocolAsk(a),
		Notify:      notify,
	})
}

func toProtocolTaskSummary(t Task) protocol.TaskSummary {
	projName := "Global"
	if t.ProjectRoot != "" {
		projName = filepath.Base(t.ProjectRoot)
	}
	return protocol.TaskSummary{
		ID:              t.ID,
		RootID:          t.RootID,
		ParentID:        t.ParentID,
		HopCount:        t.HopCount,
		Type:            t.Type,
		Title:           t.Title,
		ProjectRoot:     t.ProjectRoot,
		ProjectName:     projName,
		GroupID:         t.GroupID,
		TaskGroupID:     t.TaskGroupID,
		TargetBotID:     t.TargetBotID,
		AssignedBotID:   t.AssignedBotID,
		AssignedCLI:     t.AssignedCLI,
		Status:          t.Status,
		ActiveRunID:     t.ActiveRunID,
		ActiveSessionID: t.ActiveSessionID,
		BranchName:      t.BranchName,
		ResultSummary:   t.ResultSummary,
		Deliverables:    t.Deliverables,
		DependsOn:       t.DependsOn,
		DependsMode:     t.DependsMode,
		CreatedBy:       t.CreatedBy,
		Archived:        t.Archived,
		CreatedAt:       t.CreatedAt,
		UpdatedAt:       t.UpdatedAt,
		RuntimeOverride: t.RuntimeOverride,
	}
}

func toProtocolAsk(a TaskAsk) protocol.TaskAskItem {
	item := protocol.TaskAskItem{
		ID:         a.ID,
		TaskID:     a.TaskID,
		RunID:      a.RunID,
		Kind:       a.Kind,
		Prompt:     a.Prompt,
		Options:    a.Options,
		Context:    a.Context,
		Status:     a.Status,
		Resolution: a.Resolution,
		ResolvedBy: a.ResolvedBy,
		CreatedAt:  a.CreatedAt,
		ResolvedAt: a.ResolvedAt,
	}
	if a.Context != nil {
		if raw, ok := a.Context["interaction"]; ok && raw != nil {
			switch v := raw.(type) {
			case protocol.PendingInteraction:
				cp := v
				if cp.InteractionID != "" || cp.Kind != "" {
					item.Interaction = &cp
				}
			case *protocol.PendingInteraction:
				if v != nil && (v.InteractionID != "" || v.Kind != "") {
					cp := *v
					item.Interaction = &cp
				}
			default:
				if rawBytes, err := json.Marshal(v); err == nil {
					var pi protocol.PendingInteraction
					if err := json.Unmarshal(rawBytes, &pi); err == nil && (pi.InteractionID != "" || pi.Kind != "") {
						item.Interaction = &pi
					}
				}
			}
		}
	}
	return item
}

func mapStoreErr(err error) error {
	if errors.Is(err, ErrNotFound) {
		return &protocol.RPCError{Code: protocol.ErrNotFound, Message: "resource not found"}
	}
	if errors.Is(err, ErrGroupBusy) {
		return &protocol.RPCError{Code: protocol.ErrSessionBusy, Message: "cannot archive task group with non-terminal tasks; cancel it first"}
	}
	if errors.Is(err, ErrConflict) {
		return &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
	}
	return err
}

func isNotFoundErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrNotFound) {
		return true
	}
	var rpcErr *protocol.RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrNotFound
}

func mintRunToken() string {
	var b [24]byte
	_, _ = rand.Read(b[:])
	return "rtk_" + hex.EncodeToString(b[:])
}

func sha256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func buildRunCheckpointLocked(rc *RunTokenContext) RunCheckpoint {
	var allowed []string
	if len(rc.AllowedEmits) > 0 {
		allowed = make([]string, 0, len(rc.AllowedEmits))
		for k, ok := range rc.AllowedEmits {
			if ok {
				allowed = append(allowed, k)
			}
		}
		sort.Strings(allowed)
	}
	var gates []CommandGateSpec
	if len(rc.GateCommands) > 0 {
		gates = append([]CommandGateSpec(nil), rc.GateCommands...)
	}
	return RunCheckpoint{
		TokenSHA256:        sha256Hex(rc.Token),
		TokenFile:          rc.TokenFile,
		EphemeralDir:       rc.EphemeralDir,
		ScopeRoot:          rc.ScopeRoot,
		RootID:             rc.RootID,
		HopCount:           rc.HopCount,
		MaxHops:            rc.MaxHops,
		CanEmit:            rc.CanEmit,
		AllowedEmits:       allowed,
		CanNotify:          rc.CanNotify,
		WorkDir:            rc.WorkDir,
		WorkspaceMode:      rc.WorkspaceMode,
		WorktreeInherited:  rc.WorktreeInherited,
		VerifyCleanTree:    rc.VerifyCleanTree,
		BaselineGitHEAD:    rc.BaselineGitHEAD,
		BaselineGitStatus:  rc.BaselineGitStatus,
		ProjectRoot:        rc.ProjectRoot,
		BranchName:         rc.BranchName,
		GateCommands:       gates,
		ApprovalOnComplete: rc.ApprovalOnComplete,
		MaxRetries:         rc.MaxRetries,
		ReminderSent:       rc.ReminderSent,
		DeadlineUnix:       rc.DeadlineUnix,
	}
}

func (m *Manager) persistRunCheckpointForContext(ctx context.Context, rc *RunTokenContext) {
	if m.store == nil || rc == nil {
		return
	}
	rc.checkpointMu.Lock()
	defer rc.checkpointMu.Unlock()

	m.mu.Lock()
	if m.runsByID[rc.RunID] != rc || rc.State == runStateClosed {
		m.mu.Unlock()
		return
	}
	runID := rc.RunID
	cp := buildRunCheckpointLocked(rc)
	m.mu.Unlock()

	b, err := json.Marshal(cp)
	if err != nil {
		return
	}
	_ = m.store.UpdateRunCheckpoint(context.WithoutCancel(ctx), runID, string(b))
}

// readVerifiedRunToken validates that tokenFile resolves cleanly to a regular,
// non-symlink *.tok file directly inside tokenDir and matches expectedSHA256
// using constant-time comparison.
func readVerifiedRunToken(tokenDir, tokenFile, expectedSHA256 string) (string, string, error) {
	tokenDir = strings.TrimSpace(tokenDir)
	tokenFile = strings.TrimSpace(tokenFile)
	expectedSHA256 = strings.TrimSpace(expectedSHA256)
	if tokenDir == "" || tokenFile == "" || len(expectedSHA256) != 64 {
		return "", "", errors.New("missing token dir, token file, or sha256")
	}
	if strings.ContainsRune(tokenFile, '\x00') || !filepath.IsAbs(tokenFile) {
		return "", "", errors.New("token file must be an absolute path")
	}
	for _, seg := range strings.Split(filepath.ToSlash(tokenFile), "/") {
		if seg == ".." {
			return "", "", errors.New("token file contains path traversal")
		}
	}
	dirInfo, err := os.Lstat(tokenDir)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 {
		return "", "", errors.New("token dir missing or symlink")
	}
	cleanDir := filepath.Clean(tokenDir)
	cleanFile := filepath.Clean(tokenFile)
	rel, relErr := filepath.Rel(cleanDir, cleanFile)
	if relErr != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		// Handle symlinked system prefixes (e.g. /var vs /private/var on macOS)
		// by resolving only the parent directory, never the leaf token file itself.
		evalDir, e1 := filepath.EvalSymlinks(cleanDir)
		evalParent, e2 := filepath.EvalSymlinks(filepath.Dir(cleanFile))
		if e1 != nil || e2 != nil {
			return "", "", errors.New("token file outside token dir")
		}
		candidate := filepath.Join(filepath.Clean(evalParent), filepath.Base(cleanFile))
		rel, relErr = filepath.Rel(filepath.Clean(evalDir), candidate)
		if relErr != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return "", "", errors.New("token file outside token dir")
		}
	}
	if rel != filepath.Base(rel) || !strings.HasSuffix(rel, ".tok") {
		return "", "", errors.New("token file must be a direct .tok file inside token dir")
	}
	data, err := readFileNoSymlink(tokenDir, rel, 4096)
	if err != nil {
		return "", "", err
	}
	rawToken := strings.TrimSpace(string(data))
	if rawToken == "" {
		return "", "", errors.New("token file is empty")
	}
	actualHash := sha256Hex(rawToken)
	if subtle.ConstantTimeCompare([]byte(actualHash), []byte(expectedSHA256)) != 1 {
		return "", "", errors.New("token sha256 mismatch")
	}
	return rawToken, rel, nil
}

type rehydratedWatchdog struct {
	runCtx     context.Context
	task       Task
	run        TaskRun
	bot        BotSpec
	rc         *RunTokenContext
	timeoutSec int
}

// rehydrateSurvivingRuns selectively re-attaches broker-backed Bot runs that
// survived an agent-server restart, restoring their in-memory RunTokenContext,
// active worktree reservation, and timeout watchdogs while enforcing ModeReadOnly,
// effective policy, workspace validation, and token integrity checks.
func (m *Manager) rehydrateSurvivingRuns(ctx context.Context) (map[string]bool, map[string]bool, map[string]bool, []rehydratedWatchdog) {
	if m.store == nil || m.rt == nil {
		return nil, nil, nil, nil
	}
	checker, ok := m.rt.(LiveSessionChecker)
	if !ok {
		return nil, nil, nil, nil
	}

	runs, err := m.store.ListRunningRuns(ctx)
	if err != nil || len(runs) == 0 {
		return nil, nil, nil, nil
	}

	// Emergency ModeReadOnly enforcement: never rehydrate runs; close any live Bot sessions
	// and let RecoverInterruptedRunsExcept mark them interrupted and release DB locks.
	if m.isReadOnly() {
		for _, run := range runs {
			if strings.TrimSpace(run.AgentType) != "" &&
				strings.TrimSpace(run.SessionID) != "" &&
				checker.HasLiveSession(run.AgentType, run.SessionID) {
				_ = m.rt.CancelTurn(ctx, run.AgentType, run.SessionID)
				m.rt.CloseSession(ctx, run.AgentType, run.SessionID)
			}
		}
		return nil, nil, nil, nil
	}

	keepRunIDs := make(map[string]bool)
	keepTaskIDs := make(map[string]bool)
	keepTokenFiles := make(map[string]bool)
	var watchdogs []rehydratedWatchdog
	cleanTokenDir := filepath.Clean(strings.TrimSpace(m.opts.TokenDir))

	for _, run := range runs {
		if strings.TrimSpace(run.AgentType) == "" || strings.TrimSpace(run.SessionID) == "" {
			continue
		}
		if !checker.HasLiveSession(run.AgentType, run.SessionID) {
			continue
		}
		closeOrphan := func() {
			_ = m.rt.CancelTurn(ctx, run.AgentType, run.SessionID)
			m.rt.CloseSession(ctx, run.AgentType, run.SessionID)
		}
		if strings.TrimSpace(run.CheckpointJSON) == "" {
			closeOrphan()
			continue
		}

		var cp RunCheckpoint
		if err := json.Unmarshal([]byte(run.CheckpointJSON), &cp); err != nil {
			closeOrphan()
			continue
		}
		rawToken, tokBaseName, err := readVerifiedRunToken(m.opts.TokenDir, cp.TokenFile, cp.TokenSHA256)
		if err != nil {
			closeOrphan()
			continue
		}

		task, err := m.store.GetTask(ctx, run.TaskID)
		if err != nil || task == nil {
			closeOrphan()
			continue
		}
		switch task.Status {
		case TaskStatusRunning, TaskStatusGateChecking:
			if task.ActiveRunID != "" && task.ActiveRunID != run.ID {
				closeOrphan()
				continue
			}
		case TaskStatusNeedsYou:
			// Only preserve live Bot runs paused on RaiseAsk or max_hops escalation, where
			// run.Status is still running and task.ActiveRunID is bound to this exact run.
			if task.ActiveRunID != run.ID {
				closeOrphan()
				continue
			}
		default:
			closeOrphan()
			continue
		}

		// Fail closed if the Bot definition cannot be resolved, is no longer trusted/enabled,
		// or fails effective policy / CLI checks.
		_, b, _, bErr := m.resolveBotForTask(ctx, task.ProjectRoot, task.Type, run.BotID)
		if bErr != nil || b == nil {
			closeOrphan()
			continue
		}
		trustStatus, botEnabled := m.trustStateForBot(ctx, *b)
		if trustStatus != TrustStatusTrusted || !botEnabled {
			closeOrphan()
			continue
		}
		botSpec := *b
		eff, polErr := ResolveEffectivePolicy(m.cfg, botSpec, task.PermissionGrant, task.RuntimeOverride)
		if polErr != nil || eff.CLI != run.AgentType {
			closeOrphan()
			continue
		}
		if cp.WorkspaceMode != "" && cp.WorkspaceMode != eff.WorkspaceMode {
			closeOrphan()
			continue
		}

		// Derive and validate workDir strictly by effective WorkspaceMode rather than trusting cp.WorkDir.
		var (
			workDir      string
			ephemeralDir string
			canonWT      string
		)
		switch eff.WorkspaceMode {
		case WorkspaceWorktree, WorkspaceBranchWorktree, WorkspaceInheritWorktree:
			wtPath := strings.TrimSpace(run.WorktreePath)
			if task.ProjectRoot == "" || !m.isPathAllowed(task.ProjectRoot) ||
				wtPath == "" || strings.TrimSpace(m.opts.WorktreeDir) == "" ||
				m.validateResumableWorktree(wtPath) != nil ||
				!isValidGitWorktree(ctx, wtPath) {
				closeOrphan()
				continue
			}
			workDir = filepath.Clean(wtPath)
			canonWT = normalizeWorktreeKey(workDir)
		case WorkspaceNone:
			ephemeralDir = validateEphemeralDir(cp.EphemeralDir)
			if ephemeralDir == "" {
				closeOrphan()
				continue
			}
			workDir = ephemeralDir
		case WorkspaceReadOnly, WorkspaceDirect:
			if task.ProjectRoot != "" {
				if !m.isPathAllowed(task.ProjectRoot) {
					closeOrphan()
					continue
				}
				if fi, statErr := os.Stat(task.ProjectRoot); statErr != nil || !fi.IsDir() {
					closeOrphan()
					continue
				}
				workDir = task.ProjectRoot
			} else {
				ephemeralDir = validateEphemeralDir(cp.EphemeralDir)
				if ephemeralDir == "" {
					closeOrphan()
					continue
				}
				workDir = ephemeralDir
			}
		default:
			closeOrphan()
			continue
		}
		if strings.TrimSpace(cp.WorkDir) != "" && normalizeWorktreeKey(cp.WorkDir) != normalizeWorktreeKey(workDir) {
			closeOrphan()
			continue
		}

		// Fail closed if a readonly/inherit_worktree git worktree lacks its clean-tree verification baseline.
		verifyCleanTree := false
		baselineGitHEAD := ""
		baselineGitStatus := ""
		if eff.WorkspaceMode == WorkspaceReadOnly || eff.WorkspaceMode == WorkspaceInheritWorktree {
			if isValidGitWorktree(ctx, workDir) {
				if !cp.VerifyCleanTree || strings.TrimSpace(cp.BaselineGitHEAD) == "" {
					closeOrphan()
					continue
				}
				verifyCleanTree = true
				baselineGitHEAD = strings.TrimSpace(cp.BaselineGitHEAD)
				baselineGitStatus = cp.BaselineGitStatus
			}
		}

		// Constrain all capability and budget flags from eff / botSpec (never widen from SQLite checkpoint).
		gateCommands := append([]CommandGateSpec(nil), botSpec.Gates.Commands...)
		canEmit := eff.EmitTasks && cp.CanEmit
		canNotify := eff.NotifyOwner && cp.CanNotify
		approvalOnComplete := eff.ApprovalOnComplete || cp.ApprovalOnComplete
		maxRetries := botSpec.Budget.MaxRetries
		if maxRetries < 0 {
			maxRetries = 0
		}
		if cp.MaxRetries > 0 && cp.MaxRetries < maxRetries {
			maxRetries = cp.MaxRetries
		}

		allowedEmits := make(map[string]bool)
		if canEmit {
			botEmitSet := make(map[string]bool, len(botSpec.Emits))
			for _, e := range botSpec.Emits {
				botEmitSet[e] = true
			}
			for _, et := range cp.AllowedEmits {
				if et != "" && botEmitSet[et] {
					allowedEmits[et] = true
				}
			}
		}

		baseMaxHops := botSpec.Budget.MaxHops
		if baseMaxHops <= 0 {
			baseMaxHops = defaultMaxHops
		}
		extraHops := task.ExtraHops
		if extraHops < 0 {
			extraHops = 0
		}
		legacyApprovedHopAsks := 0
		if asks, aErr := m.store.ListAsksByTask(ctx, task.ID); aErr == nil {
			for _, ask := range asks {
				if ask.RunID == run.ID && ask.Kind == AskKindBotQuestion && ask.Status == AskStatusResolved {
					if _, isHop := ask.Context["hop_limit"]; isHop {
						if dec, _ := ask.Resolution["decision"].(string); dec == "approve" {
							legacyApprovedHopAsks++
						}
					}
				}
			}
		}
		if legacyExtra := legacyApprovedHopAsks * hopLimitGrantIncrement; legacyExtra > extraHops {
			extraHops = legacyExtra
		}
		maxHops := baseMaxHops + extraHops

		rootID := task.RootID
		if rootID == "" {
			rootID = task.ID
		}

		deadlineUnix := cp.DeadlineUnix
		if eff.TimeoutSec > 0 && run.StartedAt > 0 {
			policyDeadline := run.StartedAt + int64(eff.TimeoutSec)
			if deadlineUnix <= 0 || deadlineUnix > policyDeadline {
				deadlineUnix = policyDeadline
			}
		}

		var (
			runCtx        context.Context
			cancelTimeout context.CancelFunc
			armWatchdog   bool
			timeoutSec    int
		)
		if deadlineUnix > 0 {
			armWatchdog = true
			remaining := time.Duration(deadlineUnix-m.nowFunc().Unix()) * time.Second
			if run.StartedAt > 0 && deadlineUnix > run.StartedAt {
				timeoutSec = int(deadlineUnix - run.StartedAt)
			} else if eff.TimeoutSec > 0 {
				timeoutSec = eff.TimeoutSec
			}
			if remaining <= 0 {
				runCtx, cancelTimeout = context.WithDeadline(m.baseCtx, time.Now().Add(-time.Second))
			} else {
				runCtx, cancelTimeout = context.WithTimeout(m.baseCtx, remaining)
			}
		} else {
			runCtx, cancelTimeout = context.WithCancel(m.baseCtx)
		}

		sKey := runtime.SessionKey{AgentType: run.AgentType, SessionID: run.SessionID}

		rc := &RunTokenContext{
			Token:              rawToken,
			TokenFile:          filepath.Join(cleanTokenDir, tokBaseName),
			EphemeralDir:       ephemeralDir,
			RunID:              run.ID,
			TaskID:             run.TaskID,
			BotID:              run.BotID,
			ScopeRoot:          botSpec.ScopeRoot,
			RootID:             rootID,
			HopCount:           task.HopCount,
			MaxHops:            maxHops,
			CanEmit:            canEmit,
			AllowedEmits:       allowedEmits,
			CanNotify:          canNotify,
			WorkDir:            workDir,
			WorkspaceMode:      eff.WorkspaceMode,
			WorktreeInherited:  run.WorktreeInherited,
			VerifyCleanTree:    verifyCleanTree,
			BaselineGitHEAD:    baselineGitHEAD,
			BaselineGitStatus:  baselineGitStatus,
			ProjectRoot:        task.ProjectRoot,
			BranchName:         run.BranchName,
			CLI:                run.AgentType,
			SessionID:          run.SessionID,
			State:              runStateActive,
			GateCommands:       gateCommands,
			ApprovalOnComplete: approvalOnComplete,
			MaxRetries:         maxRetries,
			Attempt:            run.Attempt,
			ReminderSent:       cp.ReminderSent,
			DeadlineUnix:       deadlineUnix,
			TimeoutSec:         timeoutSec,
			WatchdogTask:       *task,
			WatchdogRun:        run,
			WatchdogBot:        botSpec,
			CancelTimeout:      cancelTimeout,
		}

		m.mu.Lock()
		collision := m.runsByID[run.ID] != nil ||
			m.tokens[rawToken] != nil ||
			m.runsBySession[sKey] != nil ||
			(canonWT != "" && m.activeWorktrees[canonWT] != "" && m.activeWorktrees[canonWT] != run.ID)
		if !collision {
			m.runsByID[run.ID] = rc
			m.runsBySession[sKey] = rc
			m.tokens[rawToken] = rc
			if canonWT != "" {
				m.activeWorktrees[canonWT] = run.ID
			}
		}
		m.mu.Unlock()
		if collision {
			cancelTimeout()
			closeOrphan()
			continue
		}

		if task.Status == TaskStatusGateChecking {
			_ = m.store.UpdateTaskStatus(ctx, task.ID, TaskStatusRunning)
			task.Status = TaskStatusRunning
			m.emitTaskUpdated(*task)
		}

		ev, evErr := m.store.AppendEvent(ctx, TaskEvent{
			TaskID:  task.ID,
			RunID:   run.ID,
			Kind:    "lifecycle",
			Summary: "Re-attached live Bot run after agent-server restart",
			Detail: map[string]any{
				"session_id": run.SessionID,
				"agent_type": run.AgentType,
			},
		})
		if evErr == nil && ev != nil {
			m.emitEvent(protocol.EventTaskEventAppended, ev)
		}

		keepRunIDs[run.ID] = true
		keepTaskIDs[run.TaskID] = true
		keepTokenFiles[tokBaseName] = true

		if armWatchdog {
			hasOpenRuntimeAsk := false
			if task.Status == TaskStatusNeedsYou {
				if openTaskAsks, aErr := m.store.ListAsksByTask(ctx, task.ID); aErr == nil {
					for _, oa := range openTaskAsks {
						if oa.Status == AskStatusOpen && oa.Kind == AskKindRuntimeInteraction {
							hasOpenRuntimeAsk = true
							break
						}
					}
				}
			}
			if hasOpenRuntimeAsk {
				rem := time.Duration(deadlineUnix-m.nowFunc().Unix()) * time.Second
				if rem <= 0 {
					rem = 30 * time.Second
				}
				waitTimeout := m.opts.HumanWaitTimeout
				if waitTimeout <= 0 {
					waitTimeout = defaultHumanWaitTimeout
				}
				var waitCtx context.Context
				m.mu.Lock()
				takenOver := rc.WatchdogGen > 0
				if !takenOver {
					var waitCancel context.CancelFunc
					waitCtx, waitCancel = context.WithTimeout(m.baseCtx, waitTimeout)
					rc.TimeoutSec = timeoutSec
					rc.WatchdogPaused = true
					rc.WatchdogRemaining = rem
					rc.CancelTimeout = waitCancel
				}
				m.mu.Unlock()
				if !takenOver {
					cancelTimeout()
					watchdogs = append(watchdogs, rehydratedWatchdog{
						runCtx:     waitCtx,
						task:       *task,
						run:        run,
						bot:        botSpec,
						rc:         rc,
						timeoutSec: int(waitTimeout.Seconds()),
					})
				}
			} else {
				watchdogs = append(watchdogs, rehydratedWatchdog{
					runCtx:     runCtx,
					task:       *task,
					run:        run,
					bot:        botSpec,
					rc:         rc,
					timeoutSec: timeoutSec,
				})
			}
		}
	}

	return keepRunIDs, keepTaskIDs, keepTokenFiles, watchdogs
}

// validateEphemeralDir verifies that raw resolves to a real, non-symlink
// "hydra-ws-*" (or legacy "actrl-ws-*") directory directly inside os.TempDir()
// so tampered checkpoint_json can never trigger os.RemoveAll on arbitrary
// filesystem paths.
func validateEphemeralDir(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !filepath.IsAbs(raw) || strings.ContainsRune(raw, '\x00') {
		return ""
	}
	for _, seg := range strings.Split(filepath.ToSlash(raw), "/") {
		if seg == ".." {
			return ""
		}
	}
	clean := filepath.Clean(raw)
	base := filepath.Base(clean)
	if !strings.HasPrefix(base, "hydra-ws-") && !strings.HasPrefix(base, "actrl-ws-") {
		return ""
	}
	fi, err := os.Lstat(clean)
	if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return ""
	}
	tmpRoot, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		tmpRoot = filepath.Clean(os.TempDir())
	} else {
		tmpRoot = filepath.Clean(tmpRoot)
	}
	parentEval, err := filepath.EvalSymlinks(filepath.Dir(clean))
	if err != nil {
		return ""
	}
	if filepath.Clean(parentEval) != tmpRoot {
		return ""
	}
	return clean
}
