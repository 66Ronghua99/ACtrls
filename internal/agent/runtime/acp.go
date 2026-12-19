package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/66Ronghua99/Hydra/internal/agent/clidesc"
	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime/broker"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	"github.com/google/uuid"
)

// ACPDriverOptions configures an ACPDriver for a specific CLI (agy, omp, kimi-code).
type ACPDriverOptions struct {
	AgentType      string
	DefaultBinary  string
	ACPArgs        []string // defaults to []string{"acp"}
	ExtraEnv       []string
	EnvProvider    func() []string
	GeminiDir      string // optional override for ~/.gemini base when computing relative --app-data-dir (primarily for tests)
	InitTimeout    time.Duration
	RequestTimeout time.Duration
}

type acpPendingReqKind string

const (
	acpPendingPermission  acpPendingReqKind = "permission"
	acpPendingElicitation acpPendingReqKind = "elicitation"
)

type acpPendingReq struct {
	sessionID string
	kind      acpPendingReqKind
	elicit    *acpParsedElicitation
	ch        chan InteractionResponse
	replaced  bool
}

type acpConnEntry struct {
	conn       *jsonrpcConn
	appDataDir string
	lastUsedAt time.Time
	inUse      int
}

type acpPersistedSession struct {
	SessionID          string                      `json:"session_id"`
	ProjectPath        string                      `json:"project_path"`
	AppDataDir         string                      `json:"app_data_dir,omitempty"`
	PermissionMode     string                      `json:"permission_mode,omitempty"`
	AllowFull          bool                        `json:"allow_full,omitempty"`
	AutoApproveTools   bool                        `json:"auto_approve_tools,omitempty"`
	ToolApprovalMode   string                      `json:"tool_approval_mode,omitempty"`
	Config             protocol.SessionConfigState `json:"config"`
	ConfigIDs          map[string]string           `json:"config_ids,omitempty"`
	HasConfigOpts      bool                        `json:"has_config_opts,omitempty"`
	Commands           []protocol.SlashCommand     `json:"commands,omitempty"`
	ActiveTurn         bool                        `json:"active_turn"`
	TurnID             string                      `json:"turn_id,omitempty"`
	PromptRPCID        int64                       `json:"prompt_rpc_id,omitempty"`
	CancelledTurnID    string                      `json:"cancelled_turn_id,omitempty"`
	ForkUnowned        bool                        `json:"fork_unowned,omitempty"`
	ForkedAt           int64                       `json:"forked_at,omitempty"`
	ActiveTurnSnapshot *ActiveTurnSnapshot         `json:"active_turn_snapshot,omitempty"`
}

type acpConnKey struct {
	dirKey    string
	botBroker bool
}

type acpAttachedState struct {
	procs      []broker.ProcSnapshot
	tombstones []broker.ExitedTombstone
	cursors    map[string]procReplayCursor
	botBroker  bool
}

type acpSessionMeta struct {
	sessionID          string
	projectPath        string
	appDataDir         string
	botBroker          bool
	conn               *jsonrpcConn
	permissionMode     string
	allowFull          bool
	autoApproveTools   bool
	toolApprovalMode   string
	config             protocol.SessionConfigState
	configIDs          map[string]string // category -> configOption ID
	hasConfigOpts      bool
	commands           []protocol.SlashCommand
	activeTurn         bool
	turnID             string
	promptRPCID        int64
	turnCancel         context.CancelFunc
	cancelledTurnID    string
	lastToolCallID     string
	forkUnowned        bool
	forkedAt           time.Time
	lastRetryEmit      time.Time
	lastRetryLabel      string
	activeTurnSnapshot  *ActiveTurnSnapshot
	lastSnapshotLiveRev uint64
}

const (
	acpCatalogTTL                 = 5 * time.Minute
	maxProjectCommandCacheEntries = 64
	maxACPToolContentSummaryRunes = 300
	maxACPToolContentDetailRunes  = 1200
)

func (m *acpSessionMeta) turnUpdateSuppressed() bool {
	return m == nil || !m.activeTurn || (m.cancelledTurnID != "" && m.cancelledTurnID == m.turnID)
}

// ACPDriver implements Driver for any ACP v1 stdio JSON-RPC CLI (agy, omp, kimi-code).
type ACPDriver struct {
	opts ACPDriverOptions

	connStartMu           sync.Mutex
	detachMu              sync.RWMutex
	upsertMu              sync.Mutex
	mu                    sync.Mutex
	cb                    DriverCallbacks
	conns                 map[acpConnKey]*acpConnEntry // keyed by (clean app-data-dir, botBroker)
	connBin               string
	sessions              map[string]*acpSessionMeta
	sessionCommands       map[string][]protocol.SlashCommand
	projectCommands       map[string][]protocol.SlashCommand
	pending               map[string]*acpPendingReq
	catalog               *protocol.CLICatalog
	catalogFetchedAt      time.Time
	promptCaps            *protocol.PromptCapabilities
	supportsFork          bool
	brokerEnsureFn        func(ctx context.Context) (*broker.Client, error)
	brokerBotEnsureFn     func(ctx context.Context) (*broker.Client, error)
	brokerRegisterFn      func(procID string, conn *jsonrpcConn)
	brokerUnregisterFn    func(procID string, conn *jsonrpcConn)
	brokerBotRegisterFn   func(procID string, conn *jsonrpcConn)
	brokerBotUnregisterFn func(procID string, conn *jsonrpcConn)
	attachedByClient      map[*broker.Client]acpAttachedState
	detached              bool
	baseCtx               context.Context
	cancel                context.CancelFunc
}

func NewACPDriver(opts ACPDriverOptions) *ACPDriver {
	if len(opts.ACPArgs) == 0 {
		opts.ACPArgs = []string{"acp"}
	}
	if opts.InitTimeout <= 0 {
		opts.InitTimeout = 10 * time.Second
	}
	if opts.RequestTimeout <= 0 {
		opts.RequestTimeout = 30 * time.Second
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &ACPDriver{
		opts:             opts,
		conns:            make(map[acpConnKey]*acpConnEntry),
		sessions:         make(map[string]*acpSessionMeta),
		sessionCommands:  make(map[string][]protocol.SlashCommand),
		projectCommands:  make(map[string][]protocol.SlashCommand),
		pending:          make(map[string]*acpPendingReq),
		attachedByClient: make(map[*broker.Client]acpAttachedState),
		baseCtx:          ctx,
		cancel:           cancel,
	}
}

func (d *ACPDriver) AgentType() string { return d.opts.AgentType }

func (d *ACPDriver) spawnEnv() []string {
	var extra []string
	if len(d.opts.ExtraEnv) > 0 {
		extra = append(extra, d.opts.ExtraEnv...)
	}
	if d.opts.EnvProvider != nil {
		if dyn := d.opts.EnvProvider(); len(dyn) > 0 {
			extra = append(extra, dyn...)
		}
	}
	return extra
}

func stripEnvOverrideKey(entries []string, dropKey string) ([]string, bool) {
	if len(entries) == 0 || dropKey == "" {
		return entries, false
	}
	prefix := dropKey + "="
	stripped := false
	out := make([]string, 0, len(entries))
	for _, kv := range entries {
		if strings.HasPrefix(kv, prefix) {
			stripped = true
			continue
		}
		out = append(out, kv)
	}
	if !stripped {
		return entries, false
	}
	return out, true
}

func isLegacyBrokerDisallowedSSHConnectionErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, `disallowed env_override key "SSH_CONNECTION"`)
}

func (d *ACPDriver) resolveBinary(policy config.CLIPolicy) string {
	if p := strings.TrimSpace(policy.BinaryPath); p != "" {
		return p
	}
	return d.opts.DefaultBinary
}

func binaryAvailable(bin string) bool {
	bin = strings.TrimSpace(bin)
	if bin == "" {
		return false
	}
	if filepath.IsAbs(bin) || strings.ContainsRune(bin, filepath.Separator) {
		info, err := os.Stat(bin)
		return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
	}
	_, err := exec.LookPath(bin)
	return err == nil
}

func (d *ACPDriver) Available(policy config.CLIPolicy) bool {
	return binaryAvailable(d.resolveBinary(policy))
}

func (d *ACPDriver) SetCallbacks(cb DriverCallbacks) {
	d.mu.Lock()
	d.cb = cb
	d.mu.Unlock()
}

func (d *ACPDriver) SetBrokerProvider(
	ensureFn func(ctx context.Context) (*broker.Client, error),
	registerConnFn func(procID string, conn *jsonrpcConn),
	unregisterConnFn func(procID string, conn *jsonrpcConn),
) {
	d.mu.Lock()
	d.brokerEnsureFn = ensureFn
	d.brokerRegisterFn = registerConnFn
	d.brokerUnregisterFn = unregisterConnFn
	d.mu.Unlock()
}

func (d *ACPDriver) SetBotBrokerProvider(
	ensureBotFn func(ctx context.Context) (*broker.Client, error),
	registerBotConnFn func(procID string, conn *jsonrpcConn),
	unregisterBotConnFn func(procID string, conn *jsonrpcConn),
) {
	d.mu.Lock()
	d.brokerBotEnsureFn = ensureBotFn
	d.brokerBotRegisterFn = registerBotConnFn
	d.brokerBotUnregisterFn = unregisterBotConnFn
	d.mu.Unlock()
}

func (d *ACPDriver) isDetached() bool {
	d.mu.Lock()
	det := d.detached
	d.mu.Unlock()
	return det
}

func (d *ACPDriver) snapshotPersistedSessionLocked(meta *acpSessionMeta) (*broker.Client, string, string, json.RawMessage) {
	if meta == nil || meta.conn == nil || !meta.conn.IsBrokerBacked() {
		return nil, "", "", nil
	}
	client := meta.conn.BrokerClient()
	procID := meta.conn.BrokerProcID()
	if client == nil || procID == "" {
		return nil, "", "", nil
	}
	var cfgIDs map[string]string
	if len(meta.configIDs) > 0 {
		cfgIDs = make(map[string]string, len(meta.configIDs))
		for k, v := range meta.configIDs {
			cfgIDs[k] = v
		}
	}
	var forkedAtUnix int64
	if !meta.forkedAt.IsZero() {
		forkedAtUnix = meta.forkedAt.Unix()
	}
	var turnSnap *ActiveTurnSnapshot
	if meta.activeTurn && meta.activeTurnSnapshot != nil {
		turnSnap = cloneActiveTurnSnapshot(meta.activeTurnSnapshot)
	}
	persisted := acpPersistedSession{
		SessionID:          meta.sessionID,
		ProjectPath:        meta.projectPath,
		AppDataDir:         meta.appDataDir,
		PermissionMode:     meta.permissionMode,
		AllowFull:          meta.allowFull,
		AutoApproveTools:   meta.autoApproveTools,
		ToolApprovalMode:   meta.toolApprovalMode,
		Config:             meta.config,
		ConfigIDs:          cfgIDs,
		HasConfigOpts:      meta.hasConfigOpts,
		Commands:           cloneSlashCommands(meta.commands),
		ActiveTurn:         meta.activeTurn,
		TurnID:             meta.turnID,
		PromptRPCID:        meta.promptRPCID,
		CancelledTurnID:    meta.cancelledTurnID,
		ForkUnowned:        meta.forkUnowned,
		ForkedAt:           forkedAtUnix,
		ActiveTurnSnapshot: turnSnap,
	}
	raw, err := json.Marshal(persisted)
	if err != nil {
		return nil, "", "", nil
	}
	return client, procID, meta.sessionID, raw
}

// CurrentBrokerSeq returns the completed-dispatch broker sequence number for sessionID.
func (d *ACPDriver) CurrentBrokerSeq(sessionID string) uint64 {
	if strings.TrimSpace(sessionID) == "" {
		return 0
	}
	d.mu.Lock()
	var seq uint64
	if !d.detached {
		if meta, ok := d.sessions[sessionID]; ok && meta != nil && meta.conn != nil && meta.conn.IsBrokerBacked() {
			seq = meta.conn.AckedSeq()
		}
	}
	d.mu.Unlock()
	return seq
}

// CurrentDispatchBrokerSeq returns the broker sequence number of the frame currently
// being synchronously dispatched for sessionID, or 0 when idle.
func (d *ACPDriver) CurrentDispatchBrokerSeq(sessionID string) uint64 {
	if strings.TrimSpace(sessionID) == "" {
		return 0
	}
	d.mu.Lock()
	var seq uint64
	if !d.detached {
		if meta, ok := d.sessions[sessionID]; ok && meta != nil && meta.conn != nil && meta.conn.IsBrokerBacked() {
			seq = meta.conn.DispatchingSeq()
		}
	}
	d.mu.Unlock()
	return seq
}

func (d *ACPDriver) syncLatestSessionMeta(sessionID string) {
	if strings.TrimSpace(sessionID) == "" {
		return
	}
	d.upsertMu.Lock()
	defer d.upsertMu.Unlock()
	var bClient *broker.Client
	var bProcID, bSID string
	var bMeta json.RawMessage
	d.mu.Lock()
	if !d.detached {
		if meta, ok := d.sessions[sessionID]; ok && meta != nil {
			bClient, bProcID, bSID, bMeta = d.snapshotPersistedSessionLocked(meta)
		}
	}
	d.mu.Unlock()
	syncBrokerUpsert(bClient, bProcID, bSID, bMeta)
}

// SyncActiveTurnSnapshot persists an active turn's live projection and broker replay cursor
// into the broker's in-memory session metadata for hot-reload recovery.
func (d *ACPDriver) SyncActiveTurnSnapshot(sessionID string, snap *ActiveTurnSnapshot) {
	if strings.TrimSpace(sessionID) == "" || snap == nil {
		return
	}
	d.upsertMu.Lock()
	defer d.upsertMu.Unlock()
	var bClient *broker.Client
	var bProcID, bSID string
	var bMeta json.RawMessage
	d.mu.Lock()
	if !d.detached {
		if meta, ok := d.sessions[sessionID]; ok && meta != nil && meta.activeTurn && meta.conn != nil && meta.conn.IsBrokerBacked() && !meta.conn.IsDetached() {
			if meta.cancelledTurnID != "" && meta.cancelledTurnID == meta.turnID {
				d.mu.Unlock()
				return
			}
			if snap.TurnID != "" {
				if meta.cancelledTurnID != "" && snap.TurnID == meta.cancelledTurnID {
					d.mu.Unlock()
					return
				}
				if meta.turnID != "" && snap.TurnID != meta.turnID {
					d.mu.Unlock()
					return
				}
			}
			if meta.activeTurnSnapshot == nil {
				if meta.lastSnapshotLiveRev > 0 && snap.LiveRevision <= meta.lastSnapshotLiveRev {
					d.mu.Unlock()
					return
				}
			} else {
				if snap.LiveRevision < meta.lastSnapshotLiveRev || snap.LiveRevision < meta.activeTurnSnapshot.LiveRevision {
					d.mu.Unlock()
					return
				}
				if snap.LiveRevision == meta.activeTurnSnapshot.LiveRevision && snap.LastAckedBrokerSeq < meta.activeTurnSnapshot.LastAckedBrokerSeq {
					d.mu.Unlock()
					return
				}
			}
			cloned := cloneActiveTurnSnapshot(snap)
			cloned.SnapshotDroppedFrames = meta.conn.LastDroppedFrames()
			meta.activeTurnSnapshot = cloned
			if cloned.LiveRevision > meta.lastSnapshotLiveRev {
				meta.lastSnapshotLiveRev = cloned.LiveRevision
			}
			bClient, bProcID, bSID, bMeta = d.snapshotPersistedSessionLocked(meta)
		}
	}
	d.mu.Unlock()
	syncBrokerUpsert(bClient, bProcID, bSID, bMeta)
}

func syncBrokerUpsert(client *broker.Client, procID, sessionID string, raw json.RawMessage) {
	if client == nil || procID == "" || sessionID == "" || len(raw) == 0 {
		return
	}
	_ = client.UpsertSession(procID, sessionID, raw)
}

func (d *ACPDriver) acquireConn(ctx context.Context, policy config.CLIPolicy) (*jsonrpcConn, func(), error) {
	return d.acquireConnForDir(ctx, policy, "", false)
}

func normalizeAppDataDirKey(appDataDir string) (string, error) {
	trimmed := strings.TrimSpace(appDataDir)
	if trimmed == "" {
		return "", nil
	}
	clean := filepath.Clean(trimmed)
	if !filepath.IsAbs(clean) {
		return "", fmt.Errorf("app_data_dir must be absolute: %q", appDataDir)
	}
	info, err := os.Lstat(clean)
	if err != nil {
		return "", fmt.Errorf("app_data_dir unavailable: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("app_data_dir must be a real directory: %q", clean)
	}
	return clean, nil
}

func (d *ACPDriver) buildACPArgsForDir(appDataDir string) ([]string, error) {
	args := append([]string(nil), d.opts.ACPArgs...)
	if appDataDir == "" {
		return args, nil
	}
	if d.opts.AgentType != "agy" {
		return nil, fmt.Errorf("%s acp does not support isolated app_data_dir", d.opts.AgentType)
	}
	geminiDir := strings.TrimSpace(d.opts.GeminiDir)
	if geminiDir == "" {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return nil, fmt.Errorf("resolve home directory for agy app_data_dir: %w", err)
		}
		geminiDir = filepath.Join(home, ".gemini")
	}
	rel, err := filepath.Rel(filepath.Clean(geminiDir), filepath.Clean(appDataDir))
	if err != nil || strings.TrimSpace(rel) == "" || rel == "." || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) ||
		strings.HasPrefix(rel, "-") || filepath.IsAbs(rel) || strings.ContainsRune(rel, 0) {
		return nil, fmt.Errorf("compute relative agy --app-data-dir for %q: %v", appDataDir, err)
	}
	return append(args, "--app-data-dir", rel), nil
}

func (d *ACPDriver) makeReleaseConnFn(entry *acpConnEntry) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			d.mu.Lock()
			if entry.inUse > 0 {
				entry.inUse--
			}
			entry.lastUsedAt = time.Now()
			d.mu.Unlock()
		})
	}
}

func (d *ACPDriver) acquireConnForDir(ctx context.Context, policy config.CLIPolicy, appDataDir string, useBotBroker bool) (*jsonrpcConn, func(), error) {
	dirKey, err := normalizeAppDataDirKey(appDataDir)
	if err != nil {
		return nil, nil, err
	}
	connKey := acpConnKey{dirKey: dirKey, botBroker: useBotBroker}
	bin := d.resolveBinary(policy)
	d.mu.Lock()
	if d.detached {
		d.mu.Unlock()
		return nil, nil, fmt.Errorf("acp driver detached")
	}
	if d.baseCtx.Err() != nil {
		d.mu.Unlock()
		return nil, nil, d.baseCtx.Err()
	}
	if entry := d.conns[connKey]; entry != nil && entry.conn != nil {
		select {
		case <-entry.conn.Done():
			delete(d.conns, connKey)
		default:
			entry.inUse++
			entry.lastUsedAt = time.Now()
			c := entry.conn
			d.mu.Unlock()
			return c, d.makeReleaseConnFn(entry), nil
		}
	}
	d.mu.Unlock()

	d.connStartMu.Lock()
	defer d.connStartMu.Unlock()

	d.mu.Lock()
	if d.detached {
		d.mu.Unlock()
		return nil, nil, fmt.Errorf("acp driver detached")
	}
	if d.baseCtx.Err() != nil {
		d.mu.Unlock()
		return nil, nil, d.baseCtx.Err()
	}
	if entry := d.conns[connKey]; entry != nil && entry.conn != nil {
		select {
		case <-entry.conn.Done():
			delete(d.conns, connKey)
		default:
			entry.inUse++
			entry.lastUsedAt = time.Now()
			c := entry.conn
			d.mu.Unlock()
			return c, d.makeReleaseConnFn(entry), nil
		}
	}
	var ensureFn func(ctx context.Context) (*broker.Client, error)
	var registerFn func(procID string, conn *jsonrpcConn)
	var unregisterFn func(procID string, conn *jsonrpcConn)
	if useBotBroker {
		if d.brokerBotEnsureFn != nil {
			ensureFn = d.brokerBotEnsureFn
			registerFn = d.brokerBotRegisterFn
			unregisterFn = d.brokerBotUnregisterFn
		} else if d.brokerEnsureFn != nil {
			d.mu.Unlock()
			return nil, nil, fmt.Errorf("%s bot runtime broker is not configured", d.opts.AgentType)
		}
	} else {
		ensureFn = d.brokerEnsureFn
		registerFn = d.brokerRegisterFn
		unregisterFn = d.brokerUnregisterFn
	}
	d.mu.Unlock()

	connDirKey := dirKey
	connBotBroker := useBotBroker
	handlers := rpcHandlers{
		OnRequest:      d.handleServerRequest,
		OnNotification: d.handleNotification,
		OnStderrLine:   func(line string) { d.handleStderrLineForDir(connDirKey, connBotBroker, line) },
		OnExit:         d.handleConnExit,
	}

	var conn *jsonrpcConn
	initParams := map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": map[string]any{
			"elicitation": map[string]any{
				"form": map[string]any{},
			},
		},
		"clientInfo": map[string]any{
			"name":    "hydra",
			"version": "0.2.0",
		},
	}
	var initRes json.RawMessage
	if ensureFn != nil {
		client, err := ensureFn(ctx)
		if err != nil {
			return nil, nil, err
		}
		procID := broker.ProcID(d.opts.AgentType, dirKey)
		envOverrides := d.spawnEnv()
		droppedSSH := false
		if d.opts.AgentType == "agy" && !client.HasCapability(broker.CapabilityAgySSHConnectionEnv) {
			envOverrides, droppedSSH = stripEnvOverrideKey(envOverrides, "SSH_CONNECTION")
		}
		snap, err := client.EnsureProc(ctx, broker.EnsureProcRequest{
			ProcID:       procID,
			AgentType:    d.opts.AgentType,
			AppDataDir:   dirKey,
			EnvOverrides: envOverrides,
		})
		if err != nil && !droppedSSH && d.opts.AgentType == "agy" && isLegacyBrokerDisallowedSSHConnectionErr(err) {
			if retryEnv, stripped := stripEnvOverrideKey(envOverrides, "SSH_CONNECTION"); stripped {
				snap, err = client.EnsureProc(ctx, broker.EnsureProcRequest{
					ProcID:       procID,
					AgentType:    d.opts.AgentType,
					AppDataDir:   dirKey,
					EnvOverrides: retryEnv,
				})
			}
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%s broker ensure proc: %w", d.opts.AgentType, err)
		}
		conn = newBrokerJSONRPCConn(d.baseCtx, client, snap.ProcID, snap.StderrTail, snap.NextRPCIDFloor, handlers)
		conn.brokerBot = useBotBroker
		if registerFn != nil {
			registerFn(snap.ProcID, conn)
		}
		if len(bytes.TrimSpace(snap.InitResult)) == 0 {
			initCtx, cancel := context.WithTimeout(ctx, d.opts.InitTimeout)
			defer cancel()
			if err := conn.Call(initCtx, "initialize", initParams, &initRes); err != nil {
				if unregisterFn != nil {
					unregisterFn(snap.ProcID, conn)
				}
				_ = conn.Close(context.Background())
				return nil, nil, fmt.Errorf("%s acp initialize: %w", d.opts.AgentType, err)
			}
			if len(bytes.TrimSpace(initRes)) == 0 {
				initRes = json.RawMessage("{}")
			}
			_ = client.SetInitResult(snap.ProcID, initRes)
		} else {
			initRes = snap.InitResult
		}
	} else {
		args, err := d.buildACPArgsForDir(dirKey)
		if err != nil {
			return nil, nil, err
		}

		conn, err = startJSONRPCProcess(d.baseCtx, bin, args, "", d.spawnEnv(), handlers)
		if err != nil {
			return nil, nil, err
		}

		initCtx, cancel := context.WithTimeout(ctx, d.opts.InitTimeout)
		defer cancel()
		if err := conn.Call(initCtx, "initialize", initParams, &initRes); err != nil {
			_ = conn.Close(context.Background())
			return nil, nil, fmt.Errorf("%s acp initialize: %w", d.opts.AgentType, err)
		}
	}
	if conn.isDone() {
		return nil, nil, fmt.Errorf("%s broker connection closed during attach", d.opts.AgentType)
	}
	parsedCaps := parseACPInitPromptCapabilities(initRes)
	supportsFork := parseACPInitSupportsFork(initRes)

	d.mu.Lock()
	if d.detached || d.baseCtx.Err() != nil {
		det := d.detached
		err := d.baseCtx.Err()
		if err == nil {
			err = fmt.Errorf("acp driver detached")
		}
		d.mu.Unlock()
		if unregisterFn != nil && conn.IsBrokerBacked() {
			unregisterFn(conn.BrokerProcID(), conn)
		}
		if det && conn.IsBrokerBacked() {
			conn.Detach()
		} else {
			closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = conn.Close(closeCtx)
			cancel()
		}
		return nil, nil, err
	}
	if d.conns == nil {
		d.conns = make(map[acpConnKey]*acpConnEntry)
	}
	entry := &acpConnEntry{
		conn:       conn,
		appDataDir: dirKey,
		lastUsedAt: time.Now(),
		inUse:      1,
	}
	d.conns[connKey] = entry
	d.connBin = bin
	if parsedCaps != nil || d.promptCaps == nil {
		d.promptCaps = parsedCaps
	}
	if supportsFork {
		d.supportsFork = true
	} else if dirKey == "" && !useBotBroker {
		d.supportsFork = false
	}
	d.mu.Unlock()
	return conn, d.makeReleaseConnFn(entry), nil
}

func parseACPInitSupportsFork(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var res struct {
		AgentCapabilities *struct {
			SessionCapabilities *struct {
				Fork json.RawMessage `json:"fork"`
			} `json:"sessionCapabilities"`
			SessionCapabilitiesSnake *struct {
				Fork json.RawMessage `json:"fork"`
			} `json:"session_capabilities"`
		} `json:"agentCapabilities"`
		AgentCapabilitiesSnake *struct {
			SessionCapabilities *struct {
				Fork json.RawMessage `json:"fork"`
			} `json:"sessionCapabilities"`
			SessionCapabilitiesSnake *struct {
				Fork json.RawMessage `json:"fork"`
			} `json:"session_capabilities"`
		} `json:"agent_capabilities"`
	}
	if json.Unmarshal(raw, &res) != nil {
		return false
	}
	ac := res.AgentCapabilities
	if ac == nil {
		ac = res.AgentCapabilitiesSnake
	}
	if ac == nil {
		return false
	}
	sc := ac.SessionCapabilities
	if sc == nil {
		sc = ac.SessionCapabilitiesSnake
	}
	if sc == nil {
		return false
	}
	trimmed := strings.TrimSpace(string(sc.Fork))
	return trimmed != "" && trimmed != "null" && trimmed != "false"
}

func parseACPInitPromptCapabilities(raw json.RawMessage) *protocol.PromptCapabilities {
	if len(raw) == 0 {
		return nil
	}
	var res struct {
		AgentCapabilities *struct {
			PromptCapabilities *struct {
				Image                bool `json:"image"`
				EmbeddedContext      bool `json:"embeddedContext"`
				EmbeddedContextSnake bool `json:"embedded_context"`
			} `json:"promptCapabilities"`
			PromptCapabilitiesSnake *struct {
				Image                bool `json:"image"`
				EmbeddedContext      bool `json:"embeddedContext"`
				EmbeddedContextSnake bool `json:"embedded_context"`
			} `json:"prompt_capabilities"`
		} `json:"agentCapabilities"`
		AgentCapabilitiesSnake *struct {
			PromptCapabilities *struct {
				Image                bool `json:"image"`
				EmbeddedContext      bool `json:"embeddedContext"`
				EmbeddedContextSnake bool `json:"embedded_context"`
			} `json:"promptCapabilities"`
			PromptCapabilitiesSnake *struct {
				Image                bool `json:"image"`
				EmbeddedContext      bool `json:"embeddedContext"`
				EmbeddedContextSnake bool `json:"embedded_context"`
			} `json:"prompt_capabilities"`
		} `json:"agent_capabilities"`
	}
	if json.Unmarshal(raw, &res) != nil {
		return nil
	}
	ac := res.AgentCapabilities
	if ac == nil {
		ac = res.AgentCapabilitiesSnake
	}
	if ac == nil {
		return nil
	}
	pc := ac.PromptCapabilities
	if pc == nil {
		pc = ac.PromptCapabilitiesSnake
	}
	if pc == nil {
		return &protocol.PromptCapabilities{}
	}
	return &protocol.PromptCapabilities{
		Image:           pc.Image,
		EmbeddedContext: pc.EmbeddedContext || pc.EmbeddedContextSnake,
	}
}

func (d *ACPDriver) promptCapabilitiesCopy() *protocol.PromptCapabilities {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.promptCaps == nil {
		return nil
	}
	cp := *d.promptCaps
	return &cp
}

// CachedImageSupport reports whether the ACP driver's cached initialize handshake
// declared image support. It never spawns a subprocess; unknown capabilities return (false, false).
func (d *ACPDriver) CachedImageSupport() (bool, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.promptCaps == nil {
		return false, false
	}
	return d.promptCaps.Image, true
}

func (d *ACPDriver) countSessionsForConnLocked(target *jsonrpcConn) int {
	if target == nil {
		return 0
	}
	n := 0
	for _, meta := range d.sessions {
		if meta != nil && meta.conn == target {
			n++
		}
	}
	return n
}

func (d *ACPDriver) handleConnExit(exited *jsonrpcConn, err error) {
	d.mu.Lock()
	for k, entry := range d.conns {
		if entry != nil && entry.conn == exited {
			delete(d.conns, k)
			break
		}
	}

	// Always clean up any sessions/pending requests bound to exited, even if d.conns
	// already dropped the entry concurrently (e.g. during CloseSession/EvictIdleProcess).
	var sids []string
	var turnCancels []context.CancelFunc
	exitedSet := make(map[string]struct{})
	for sid, meta := range d.sessions {
		if meta != nil && meta.conn == exited {
			sids = append(sids, sid)
			exitedSet[sid] = struct{}{}
			if meta.turnCancel != nil {
				turnCancels = append(turnCancels, meta.turnCancel)
				meta.turnCancel = nil
			}
			delete(d.sessions, sid)
			delete(d.sessionCommands, sid)
		}
	}
	for id, pr := range d.pending {
		if _, affected := exitedSet[pr.sessionID]; affected {
			close(pr.ch)
			delete(d.pending, id)
		}
	}
	cb := d.cb
	humanUnreg := d.brokerUnregisterFn
	botUnreg := d.brokerBotUnregisterFn
	d.mu.Unlock()

	for _, cancel := range turnCancels {
		cancel()
	}

	unregisterBrokerConn(exited, humanUnreg, botUnreg)

	if cb.OnProcessExited != nil && len(sids) > 0 {
		cb.OnProcessExited(d.opts.AgentType, sids, err)
	}
}

func (d *ACPDriver) EvictIdleProcess(ctx context.Context, idleTTL time.Duration) {
	type evictedFork struct {
		conn *jsonrpcConn
		sid  string
	}
	var evictedForks []evictedFork
	var toClose []*jsonrpcConn
	now := time.Now()
	d.mu.Lock()
	humanUnreg := d.brokerUnregisterFn
	botUnreg := d.brokerBotUnregisterFn
	for sid, meta := range d.sessions {
		if meta != nil && meta.forkUnowned && !meta.activeTurn && now.Sub(meta.forkedAt) >= idleTTL {
			evictedForks = append(evictedForks, evictedFork{conn: meta.conn, sid: sid})
			delete(d.sessions, sid)
			delete(d.sessionCommands, sid)
		}
	}
	for k, entry := range d.conns {
		if entry == nil || entry.conn == nil {
			delete(d.conns, k)
			continue
		}
		if entry.inUse > 0 || d.countSessionsForConnLocked(entry.conn) > 0 {
			continue
		}
		if now.Sub(entry.lastUsedAt) < idleTTL {
			continue
		}
		toClose = append(toClose, entry.conn)
		delete(d.conns, k)
	}
	d.mu.Unlock()
	for _, ef := range evictedForks {
		if ef.conn != nil && ef.conn.IsBrokerBacked() {
			if bc := ef.conn.BrokerClient(); bc != nil {
				_ = bc.DeleteSession(ef.conn.BrokerProcID(), ef.sid)
			}
		}
	}
	for _, conn := range toClose {
		unregisterBrokerConn(conn, humanUnreg, botUnreg)
		_ = conn.Close(ctx)
	}
}

func (d *ACPDriver) invalidateCatalogLocked() {
	d.catalog = nil
	d.catalogFetchedAt = time.Time{}
}

func (d *ACPDriver) invalidateCatalogCache() {
	d.mu.Lock()
	d.invalidateCatalogLocked()
	d.mu.Unlock()
}

func (d *ACPDriver) countActiveSessionsLocked() int {
	activeSessions := make(map[string]struct{})
	for sid, meta := range d.sessions {
		if meta != nil && meta.activeTurn {
			activeSessions[sid] = struct{}{}
		}
	}
	for _, pr := range d.pending {
		if pr != nil {
			if pr.sessionID != "" {
				activeSessions[pr.sessionID] = struct{}{}
			} else {
				activeSessions["__pending__"] = struct{}{}
			}
		}
	}
	return len(activeSessions)
}

// RecycleIdle invalidates cached model catalogs and, when no active turns,
// pending interactions, or in-flight RPCs exist, gracefully closes all idle
// ACP connections so the next operation spawns a fresh CLI process.
func (d *ACPDriver) RecycleIdle(ctx context.Context) (bool, int) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !d.connStartMu.TryLock() {
		d.mu.Lock()
		d.invalidateCatalogLocked()
		activeCount := d.countActiveSessionsLocked()
		d.mu.Unlock()
		return false, activeCount
	}

	var toClose []*jsonrpcConn
	d.mu.Lock()
	d.invalidateCatalogLocked()
	if d.detached {
		d.mu.Unlock()
		d.connStartMu.Unlock()
		return false, 0
	}

	if activeCount := d.countActiveSessionsLocked(); activeCount > 0 {
		d.mu.Unlock()
		d.connStartMu.Unlock()
		return false, activeCount
	}
	for _, entry := range d.conns {
		if entry != nil && entry.inUse > 0 {
			d.mu.Unlock()
			d.connStartMu.Unlock()
			return false, 0
		}
	}

	humanUnreg := d.brokerUnregisterFn
	botUnreg := d.brokerBotUnregisterFn
	for _, entry := range d.conns {
		if entry != nil && entry.conn != nil {
			toClose = append(toClose, entry.conn)
		}
	}
	d.conns = make(map[acpConnKey]*acpConnEntry)
	d.sessions = make(map[string]*acpSessionMeta)
	d.sessionCommands = make(map[string][]protocol.SlashCommand)
	d.projectCommands = make(map[string][]protocol.SlashCommand)
	d.mu.Unlock()
	d.connStartMu.Unlock()

	for _, conn := range toClose {
		unregisterBrokerConn(conn, humanUnreg, botUnreg)
		_ = conn.Close(ctx)
	}
	return true, 0
}

// ListCatalog discovers available models/efforts/modes for this ACP CLI without creating stray sessions.
func (d *ACPDriver) ListCatalog(ctx context.Context, policy config.CLIPolicy, projectPath string) (*protocol.CLICatalog, error) {
	now := time.Now()
	d.mu.Lock()
	cachedCmds := d.projectCommandsLocked(projectPath)
	if d.catalog != nil && len(d.catalog.Models) > 0 && !d.catalogFetchedAt.IsZero() && now.Sub(d.catalogFetchedAt) < acpCatalogTTL {
		cp := *d.catalog
		cp.Commands = cachedCmds
		d.mu.Unlock()
		return &cp, nil
	}
	if d.catalog == nil {
		for _, meta := range d.sessions {
			if len(meta.config.AvailableModels) > 0 {
				cat := catalogFromSessionConfig(d.opts.AgentType, meta.config)
				d.catalog = cat
				d.catalogFetchedAt = now
				cp := *cat
				cp.Commands = cachedCmds
				d.mu.Unlock()
				return &cp, nil
			}
		}
	}
	var staleCatalog *protocol.CLICatalog
	if d.catalog != nil && len(d.catalog.Models) > 0 {
		cp := *d.catalog
		staleCatalog = &cp
	}
	d.mu.Unlock()

	// Fast non-invasive CLI model probe for agy (`agy models`).
	if d.opts.AgentType == "agy" {
		if cat, err := d.probeAgyModelsCLI(ctx, policy); err == nil && len(cat.Models) > 0 {
			d.mu.Lock()
			d.catalog = cat
			d.catalogFetchedAt = time.Now()
			cp := *cat
			cp.Commands = d.projectCommandsLocked(projectPath)
			d.mu.Unlock()
			return &cp, nil
		}
	}

	// Probe an existing session via session/list + read-only session/resume + immediate session/close.
	conn, releaseConn, err := d.acquireConn(ctx, policy)
	if err != nil {
		if staleCatalog != nil {
			d.mu.Lock()
			staleCatalog.Commands = d.projectCommandsLocked(projectPath)
			d.mu.Unlock()
			return staleCatalog, nil
		}
		return nil, err
	}
	defer releaseConn()
	listCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var listRes struct {
		Sessions []struct {
			SessionID string `json:"sessionId"`
			CWD       string `json:"cwd"`
		} `json:"sessions"`
	}
	if err := conn.Call(listCtx, "session/list", map[string]any{}, &listRes); err == nil && len(listRes.Sessions) > 0 {
		var candSessionID, candCWD string
		d.mu.Lock()
		for _, s := range listRes.Sessions {
			sid := strings.TrimSpace(s.SessionID)
			cwd := strings.TrimSpace(s.CWD)
			if sid == "" || cwd == "" {
				continue
			}
			if _, isOpen := d.sessions[sid]; isOpen {
				continue
			}
			candSessionID = sid
			candCWD = cwd
			break
		}
		d.mu.Unlock()
		if candSessionID != "" {
			var res acpSessionResponse
			if rErr := conn.Call(listCtx, "session/resume", map[string]any{
				"sessionId":  candSessionID,
				"cwd":        candCWD,
				"mcpServers": []any{},
			}, &res); rErr == nil {
				d.mu.Lock()
				_, openedConcurrently := d.sessions[candSessionID]
				d.mu.Unlock()
				if !openedConcurrently {
					_ = conn.Call(listCtx, "session/close", map[string]any{"sessionId": candSessionID}, nil)
				}
				cfg, _, _ := parseACPSessionConfig(res, "default", policy.AllowFullAccess)
				cfg.PromptCapabilities = d.promptCapabilitiesCopy()
				cat := catalogFromSessionConfig(d.opts.AgentType, cfg)
				d.mu.Lock()
				if _, nowOpen := d.sessions[candSessionID]; !nowOpen {
					delete(d.sessionCommands, candSessionID)
				}
				d.catalog = cat
				d.catalogFetchedAt = time.Now()
				cp := *cat
				cp.Commands = d.projectCommandsLocked(projectPath)
				d.mu.Unlock()
				return &cp, nil
			}
		}
	}

	d.mu.Lock()
	fallbackCmds := d.projectCommandsLocked(projectPath)
	for _, meta := range d.sessions {
		if meta != nil && len(meta.config.AvailableModels) > 0 {
			cat := catalogFromSessionConfig(d.opts.AgentType, meta.config)
			d.catalog = cat
			d.catalogFetchedAt = time.Now()
			cp := *cat
			cp.Commands = fallbackCmds
			d.mu.Unlock()
			return &cp, nil
		}
	}
	d.mu.Unlock()
	if staleCatalog != nil {
		staleCatalog.Commands = fallbackCmds
		return staleCatalog, nil
	}
	return &protocol.CLICatalog{
		AgentType:          d.opts.AgentType,
		NativeSupported:    true,
		Models:             []protocol.ModelOption{},
		Commands:           fallbackCmds,
		PromptCapabilities: d.promptCapabilitiesCopy(),
	}, nil
}

func (d *ACPDriver) probeAgyModelsCLI(ctx context.Context, policy config.CLIPolicy) (*protocol.CLICatalog, error) {
	pCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	bin := d.resolveBinary(policy)
	cmd := exec.CommandContext(pCtx, bin, "models")
	if env := d.spawnEnv(); len(env) > 0 {
		cmd.Env = mergeEnv(os.Environ(), env)
	}
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var models []protocol.ModelOption
	seen := make(map[string]bool)
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "Fetching") {
			continue
		}
		parts := strings.SplitN(line, "\t", 2)
		if len(parts) < 2 {
			continue
		}
		id := strings.TrimSpace(parts[0])
		name := strings.TrimSpace(parts[1])
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		models = append(models, protocol.ModelOption{ID: id, Name: name})
	}
	return &protocol.CLICatalog{
		AgentType:          d.opts.AgentType,
		NativeSupported:    true,
		Models:             models,
		Efforts:            []string{"low", "medium", "high", "xhigh"},
		PromptCapabilities: &protocol.PromptCapabilities{Image: true, EmbeddedContext: true},
	}, nil
}

func catalogFromSessionConfig(agentType string, cfg protocol.SessionConfigState) *protocol.CLICatalog {
	var pc *protocol.PromptCapabilities
	if cfg.PromptCapabilities != nil {
		cp := *cfg.PromptCapabilities
		pc = &cp
	}
	return &protocol.CLICatalog{
		AgentType:          agentType,
		NativeSupported:    true,
		DefaultModel:       cfg.CurrentModel,
		DefaultEffort:      cfg.CurrentEffort,
		Models:             append([]protocol.ModelOption(nil), cfg.AvailableModels...),
		Efforts:            append([]string(nil), cfg.AvailableEfforts...),
		Modes:              append([]protocol.ModeOption(nil), cfg.AvailableAgentModes...),
		PromptCapabilities: pc,
	}
}

type acpConfigOption struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Category     string `json:"category"`
	Type         string `json:"type"`
	CurrentValue string `json:"currentValue"`
	Options      []struct {
		Value       string `json:"value"`
		Name        string `json:"name"`
		Description string `json:"description"`
	} `json:"options"`
}

type acpSessionResponse struct {
	SessionID     string            `json:"sessionId"`
	ConfigOptions []acpConfigOption `json:"configOptions"`
	Models        *struct {
		CurrentModelID  string `json:"currentModelId"`
		AvailableModels []struct {
			ModelID string `json:"modelId"`
			Name    string `json:"name"`
		} `json:"availableModels"`
	} `json:"models"`
	Modes *struct {
		CurrentModeID  string `json:"currentModeId"`
		AvailableModes []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"availableModes"`
	} `json:"modes"`
}

func parseACPSessionConfig(res acpSessionResponse, permMode string, allowFull bool) (protocol.SessionConfigState, map[string]string, bool) {
	cfg := protocol.SessionConfigState{
		PermissionMode:  permMode,
		AllowFullAccess: allowFull,
		AvailableModels: []protocol.ModelOption{},
		RuntimeActive:   true,
	}
	configIDs := make(map[string]string)
	hasConfigOpts := len(res.ConfigOptions) > 0

	for _, opt := range res.ConfigOptions {
		cat := strings.ToLower(strings.TrimSpace(opt.Category))
		if cat == "" {
			cat = strings.ToLower(strings.TrimSpace(opt.ID))
		}
		configIDs[cat] = opt.ID
		switch cat {
		case "model":
			cfg.CurrentModel = opt.CurrentValue
			models := make([]protocol.ModelOption, 0, len(opt.Options))
			for _, o := range opt.Options {
				name := strings.TrimSpace(o.Name)
				if name == "" {
					name = o.Value
				}
				models = append(models, protocol.ModelOption{ID: o.Value, Name: name})
			}
			cfg.AvailableModels = models
		case "thought_level", "thinking", "effort", "reasoning_effort":
			configIDs["thought_level"] = opt.ID
			cfg.CurrentEffort = opt.CurrentValue
			efforts := make([]string, 0, len(opt.Options))
			for _, o := range opt.Options {
				efforts = append(efforts, o.Value)
			}
			cfg.AvailableEfforts = efforts
		case "mode":
			cfg.CurrentAgentMode = opt.CurrentValue
			modes := make([]protocol.ModeOption, 0, len(opt.Options))
			for _, o := range opt.Options {
				modes = append(modes, protocol.ModeOption{
					ID:          o.Value,
					Name:        o.Name,
					Description: o.Description,
				})
			}
			cfg.AvailableAgentModes = modes
		}
	}

	// Fallback to legacy models/modes fields if configOptions omitted them.
	if len(cfg.AvailableModels) == 0 && res.Models != nil {
		cfg.CurrentModel = res.Models.CurrentModelID
		for _, m := range res.Models.AvailableModels {
			name := strings.TrimSpace(m.Name)
			if name == "" {
				name = m.ModelID
			}
			cfg.AvailableModels = append(cfg.AvailableModels, protocol.ModelOption{ID: m.ModelID, Name: name})
		}
	}
	if len(cfg.AvailableAgentModes) == 0 && res.Modes != nil {
		cfg.CurrentAgentMode = res.Modes.CurrentModeID
		for _, m := range res.Modes.AvailableModes {
			cfg.AvailableAgentModes = append(cfg.AvailableAgentModes, protocol.ModeOption{
				ID:          m.ID,
				Name:        m.Name,
				Description: m.Description,
			})
		}
	}

	return cfg, configIDs, hasConfigOpts
}

func (d *ACPDriver) OpenSession(ctx context.Context, req OpenSessionRequest) (*ActiveSessionSnapshot, error) {
	dirKey, err := normalizeAppDataDirKey(req.AppDataDir)
	if err != nil {
		return nil, err
	}
	conn, releaseConn, err := d.acquireConnForDir(ctx, req.Policy, dirKey, req.UseBotBroker)
	if err != nil {
		return nil, err
	}
	defer releaseConn()

	callCtx, cancel := context.WithTimeout(ctx, d.opts.RequestTimeout)
	defer cancel()

	var res acpSessionResponse
	if req.CreateNew || strings.TrimSpace(req.SessionID) == "" {
		if err := conn.Call(callCtx, "session/new", map[string]any{
			"cwd":        req.ProjectPath,
			"mcpServers": []any{},
		}, &res); err != nil {
			return nil, fmt.Errorf("%s session/new: %w", d.opts.AgentType, err)
		}
	} else {
		params := map[string]any{
			"sessionId":  req.SessionID,
			"cwd":        req.ProjectPath,
			"mcpServers": []any{},
		}
		if err := conn.Call(callCtx, "session/resume", params, &res); err != nil {
			// Fallback to session/load for ACP servers preferring load over resume.
			if loadErr := conn.Call(callCtx, "session/load", params, &res); loadErr != nil {
				return nil, fmt.Errorf("%s session/resume: %w (load fallback: %v)", d.opts.AgentType, err, loadErr)
			}
		}
		if res.SessionID == "" {
			res.SessionID = req.SessionID
		}
	}

	sid := strings.TrimSpace(res.SessionID)
	if sid == "" {
		return nil, fmt.Errorf("%s acp returned empty sessionId", d.opts.AgentType)
	}

	permMode := normalizePermissionMode("", req.Policy)
	if req.Patch.PermissionMode != nil {
		permMode = normalizePermissionMode(*req.Patch.PermissionMode, req.Policy)
	}
	cfg, configIDs, hasConfigOpts := parseACPSessionConfig(res, permMode, req.Policy.AllowFullAccess)
	cfg.PromptCapabilities = d.promptCapabilitiesCopy()

	autoApproveTools := req.Patch.AutoApproveTools
	toolApprovalMode := req.Patch.EffectiveToolApprovalMode()
	if permMode == "read-only" {
		autoApproveTools = false
		toolApprovalMode = ToolApprovalNone
	}

	meta := &acpSessionMeta{
		sessionID:        sid,
		projectPath:      req.ProjectPath,
		appDataDir:       dirKey,
		botBroker:        req.UseBotBroker,
		conn:             conn,
		permissionMode:   permMode,
		allowFull:        req.Policy.AllowFullAccess,
		autoApproveTools: autoApproveTools,
		toolApprovalMode: toolApprovalMode,
		config:           cfg,
		configIDs:        configIDs,
		hasConfigOpts:    hasConfigOpts,
	}

	d.mu.Lock()
	initialCmds := cloneSlashCommands(d.sessionCommands[sid])
	if len(initialCmds) == 0 {
		initialCmds = d.projectCommandsLocked(req.ProjectPath)
	} else {
		d.setProjectCommandsLocked(req.ProjectPath, initialCmds)
	}
	meta.commands = initialCmds
	d.sessions[sid] = meta
	if len(cfg.AvailableModels) > 0 {
		d.catalog = catalogFromSessionConfig(d.opts.AgentType, cfg)
		d.catalogFetchedAt = time.Now()
	}
	d.mu.Unlock()
	d.syncLatestSessionMeta(sid)

	if !req.Patch.IsEmpty() {
		updated, err := d.UpdateConfig(ctx, sid, req.Patch, req.Policy)
		if err == nil && updated != nil {
			cfg = *updated
		}
	}

	d.mu.Lock()
	if cur, ok := d.sessions[sid]; ok && len(cur.commands) > 0 {
		initialCmds = cloneSlashCommands(cur.commands)
	}
	d.mu.Unlock()

	return &ActiveSessionSnapshot{
		SessionID: sid,
		Config:    cfg,
		Commands:  initialCmds,
		Running:   false,
	}, nil
}

func (d *ACPDriver) SupportsMidHistoryFork() bool { return false }

// ForkSession invokes native ACP v1 `session/fork` at the current end of sessionID.
func (d *ACPDriver) ForkSession(ctx context.Context, sessionID, projectPath, _ string, _ int, policy config.CLIPolicy) (string, error) {
	d.mu.Lock()
	var srcAppDataDir string
	var srcBotBroker bool
	if src, ok := d.sessions[sessionID]; ok && src != nil {
		srcAppDataDir = src.appDataDir
		srcBotBroker = src.botBroker
	}
	d.mu.Unlock()

	conn, releaseConn, err := d.acquireConnForDir(ctx, policy, srcAppDataDir, srcBotBroker)
	if err != nil {
		return "", err
	}
	defer releaseConn()

	d.mu.Lock()
	canFork := d.supportsFork
	srcPerm := normalizePermissionMode("", policy)
	if src, ok := d.sessions[sessionID]; ok && src != nil {
		srcPerm = src.permissionMode
	}
	d.mu.Unlock()
	if !canFork {
		return "", fmt.Errorf("%s acp server does not advertise sessionCapabilities.fork", d.opts.AgentType)
	}

	callCtx, cancel := context.WithTimeout(ctx, d.opts.RequestTimeout)
	defer cancel()

	var res acpSessionResponse
	if err := conn.Call(callCtx, "session/fork", map[string]any{
		"sessionId":  sessionID,
		"cwd":        projectPath,
		"mcpServers": []any{},
	}, &res); err != nil {
		return "", fmt.Errorf("%s session/fork: %w", d.opts.AgentType, err)
	}
	newID := strings.TrimSpace(res.SessionID)
	if newID == "" {
		return "", fmt.Errorf("%s session/fork returned empty sessionId", d.opts.AgentType)
	}

	cfg, configIDs, hasConfigOpts := parseACPSessionConfig(res, srcPerm, policy.AllowFullAccess)
	cfg.PromptCapabilities = d.promptCapabilitiesCopy()
	d.mu.Lock()
	forkCmds := cloneSlashCommands(d.sessionCommands[newID])
	if len(forkCmds) == 0 {
		forkCmds = d.projectCommandsLocked(projectPath)
	} else {
		d.setProjectCommandsLocked(projectPath, forkCmds)
	}
	forkMeta := &acpSessionMeta{
		sessionID:      newID,
		projectPath:    projectPath,
		appDataDir:     srcAppDataDir,
		botBroker:      srcBotBroker,
		conn:           conn,
		permissionMode: srcPerm,
		allowFull:      policy.AllowFullAccess,
		config:         cfg,
		configIDs:      configIDs,
		hasConfigOpts:  hasConfigOpts,
		commands:       forkCmds,
		forkUnowned:    true,
		forkedAt:       time.Now(),
	}
	d.sessions[newID] = forkMeta
	d.mu.Unlock()
	d.syncLatestSessionMeta(newID)
	return newID, nil
}

func (d *ACPDriver) UpdateConfig(ctx context.Context, sessionID string, patch ConfigPatch, policy config.CLIPolicy) (*protocol.SessionConfigState, error) {
	d.mu.Lock()
	meta, ok := d.sessions[sessionID]
	if !ok {
		d.mu.Unlock()
		return nil, fmt.Errorf("acp session %q not open", sessionID)
	}
	conn := meta.conn
	configIDs := make(map[string]string, len(meta.configIDs))
	for k, v := range meta.configIDs {
		configIDs[k] = v
	}
	hasConfigOpts := meta.hasConfigOpts
	currentPermMode := meta.permissionMode
	currentAgentMode := meta.config.CurrentAgentMode
	availableModes := append([]protocol.ModeOption(nil), meta.config.AvailableAgentModes...)
	d.mu.Unlock()
	if conn == nil {
		return nil, fmt.Errorf("acp session %q has no active connection", sessionID)
	}
	select {
	case <-conn.Done():
		return nil, fmt.Errorf("acp connection for session %q exited", sessionID)
	default:
	}

	callCtx, cancel := context.WithTimeout(ctx, d.opts.RequestTimeout)
	defer cancel()

	setOpt := func(category, fallbackMethod, fallbackField, val string) error {
		val = strings.TrimSpace(val)
		if val == "" {
			return nil
		}
		if hasConfigOpts {
			if cfgID := configIDs[category]; cfgID != "" {
				var out struct {
					ConfigOptions []acpConfigOption `json:"configOptions"`
				}
				if err := conn.Call(callCtx, "session/set_config_option", map[string]any{
					"sessionId": sessionID,
					"configId":  cfgID,
					"value":     val,
				}, &out); err == nil {
					if len(out.ConfigOptions) > 0 {
						d.applyConfigOptionsUpdate(sessionID, out.ConfigOptions)
					}
					return nil
				}
			}
		}
		if fallbackMethod != "" {
			return conn.Call(callCtx, fallbackMethod, map[string]any{
				"sessionId":   sessionID,
				fallbackField: val,
			}, nil)
		}
		return nil
	}

	if patch.Model != nil && strings.TrimSpace(*patch.Model) != "" {
		if err := setOpt("model", "session/set_model", "modelId", *patch.Model); err != nil {
			return nil, fmt.Errorf("%s set model: %w", d.opts.AgentType, err)
		}
	}
	if patch.Effort != nil && strings.TrimSpace(*patch.Effort) != "" {
		if err := setOpt("thought_level", "", "", *patch.Effort); err != nil {
			return nil, fmt.Errorf("%s set effort: %w", d.opts.AgentType, err)
		}
	}

	effectivePermMode := currentPermMode
	if patch.PermissionMode != nil {
		effectivePermMode = normalizePermissionMode(*patch.PermissionMode, policy)
	}

	desiredAgentMode := ""
	if patch.AgentMode != nil && strings.TrimSpace(*patch.AgentMode) != "" {
		desiredAgentMode = strings.TrimSpace(*patch.AgentMode)
	}
	if effectivePermMode == "read-only" {
		// Never allow CLI-native "auto" mode when permissionMode is read-only.
		if strings.EqualFold(desiredAgentMode, "auto") {
			desiredAgentMode = ""
		}
		if desiredAgentMode == "" && (patch.PermissionMode != nil || strings.EqualFold(strings.TrimSpace(currentAgentMode), "auto")) {
			if hasModeID(availableModes, "read-only") {
				desiredAgentMode = "read-only"
			} else if hasModeID(availableModes, "default") {
				desiredAgentMode = "default"
			}
		}
	} else if desiredAgentMode == "" && patch.PermissionMode != nil {
		// Sync CLI-native mode cleanly when switching default <-> full-access if supported by CLI.
		if effectivePermMode == "full-access" {
			if hasModeID(availableModes, "auto") {
				desiredAgentMode = "auto"
			}
		} else if effectivePermMode == "default" {
			if hasModeID(availableModes, "default") {
				desiredAgentMode = "default"
			}
		}
	}
	if desiredAgentMode != "" {
		if err := setOpt("mode", "session/set_mode", "modeId", desiredAgentMode); err != nil {
			return nil, fmt.Errorf("%s set mode: %w", d.opts.AgentType, err)
		}
	}

	d.mu.Lock()
	meta, ok = d.sessions[sessionID]
	if !ok {
		d.mu.Unlock()
		return nil, fmt.Errorf("acp session %q closed during config update", sessionID)
	}
	meta.forkUnowned = false
	meta.allowFull = policy.AllowFullAccess
	if patch.PermissionMode != nil {
		meta.permissionMode = normalizePermissionMode(*patch.PermissionMode, policy)
		meta.config.PermissionMode = meta.permissionMode
	}
	if meta.permissionMode == "read-only" {
		meta.autoApproveTools = false
		meta.toolApprovalMode = ToolApprovalNone
	} else {
		if patch.AutoApproveTools {
			meta.autoApproveTools = true
		}
		if mode := patch.EffectiveToolApprovalMode(); mode != ToolApprovalNone {
			meta.toolApprovalMode = mode
		}
	}
	meta.config.AllowFullAccess = policy.AllowFullAccess
	if patch.Model != nil && strings.TrimSpace(*patch.Model) != "" {
		meta.config.CurrentModel = strings.TrimSpace(*patch.Model)
	}
	if patch.Effort != nil && strings.TrimSpace(*patch.Effort) != "" {
		meta.config.CurrentEffort = strings.TrimSpace(*patch.Effort)
	}
	if desiredAgentMode != "" {
		meta.config.CurrentAgentMode = desiredAgentMode
	}
	outCfg := meta.config
	d.mu.Unlock()
	d.syncLatestSessionMeta(sessionID)
	return &outCfg, nil
}

func hasModeID(modes []protocol.ModeOption, id string) bool {
	for _, m := range modes {
		if m.ID == id {
			return true
		}
	}
	return false
}

func (d *ACPDriver) applyConfigOptionsUpdate(sessionID string, opts []acpConfigOption) {
	d.mu.Lock()
	meta, ok := d.sessions[sessionID]
	if !ok {
		d.mu.Unlock()
		return
	}
	cfg, ids, has := parseACPSessionConfig(acpSessionResponse{ConfigOptions: opts}, meta.permissionMode, meta.allowFull)
	if d.promptCaps != nil {
		cp := *d.promptCaps
		cfg.PromptCapabilities = &cp
	}
	meta.config = cfg
	meta.configIDs = ids
	meta.hasConfigOpts = has
	cb := d.cb
	d.mu.Unlock()
	d.syncLatestSessionMeta(sessionID)

	if cb.OnConfigChanged != nil {
		cb.OnConfigChanged(SessionKey{AgentType: d.opts.AgentType, SessionID: sessionID}, cfg)
	}
}

func (d *ACPDriver) SendPrompt(ctx context.Context, sessionID string, input PromptInput, _ *ConfigPatch, policy config.CLIPolicy) error {
	if !input.HasContent() {
		return fmt.Errorf("prompt text or attachments required")
	}

	// Serialize UpsertSession + session/prompt write against Detach() so we never
	// persist a phantom ActiveTurn=true without writing session/prompt to stdin.
	d.detachMu.RLock()
	defer d.detachMu.RUnlock()

	turnID := uuid.NewString()
	d.mu.Lock()
	if d.detached {
		d.mu.Unlock()
		return fmt.Errorf("acp driver detached")
	}
	meta, ok := d.sessions[sessionID]
	if !ok {
		d.mu.Unlock()
		return fmt.Errorf("acp session %q not open", sessionID)
	}
	conn := meta.conn
	if conn == nil {
		d.mu.Unlock()
		return fmt.Errorf("acp session %q has no active connection", sessionID)
	}
	if conn.IsDetached() {
		d.mu.Unlock()
		return fmt.Errorf("acp connection for session %q detached", sessionID)
	}
	select {
	case <-conn.Done():
		d.mu.Unlock()
		return fmt.Errorf("acp connection for session %q exited", sessionID)
	default:
	}
	if entry := d.conns[acpConnKey{dirKey: meta.appDataDir, botBroker: meta.botBroker}]; entry != nil && entry.conn == conn {
		entry.lastUsedAt = time.Now()
	}
	var caps *protocol.PromptCapabilities
	if d.promptCaps != nil {
		cp := *d.promptCaps
		caps = &cp
	}
	if len(input.Images) > 0 && caps != nil && !caps.Image {
		d.mu.Unlock()
		return fmt.Errorf("%s acp does not support image attachments", d.opts.AgentType)
	}
	rpcID := conn.NextID()
	if meta.turnCancel != nil {
		meta.turnCancel()
	}
	turnCtx, turnCancel := context.WithCancel(d.baseCtx)
	meta.forkUnowned = false
	meta.activeTurn = true
	meta.turnID = turnID
	meta.promptRPCID = rpcID
	meta.turnCancel = turnCancel
	meta.cancelledTurnID = ""
	meta.lastToolCallID = ""
	meta.lastRetryLabel = ""
	meta.activeTurnSnapshot = nil
	cb := d.cb
	d.mu.Unlock()

	// Persist activeTurn + promptRPCID BEFORE writing session/prompt to broker stdin so
	// a mid-turn restart can always re-register the pending JSON-RPC call.
	d.syncLatestSessionMeta(sessionID)

	promptBlocks := buildACPPromptBlocks(input, caps)
	params := map[string]any{
		"sessionId": sessionID,
		"prompt":    promptBlocks,
	}
	ch, cleanup, err := conn.sendRequestWithID(rpcID, "session/prompt", params)
	if err != nil {
		turnCancel()
		d.mu.Lock()
		if cur, exists := d.sessions[sessionID]; exists && cur.turnID == turnID {
			cur.activeTurn = false
			cur.promptRPCID = 0
			cur.turnCancel = nil
			cur.activeTurnSnapshot = nil
		}
		d.mu.Unlock()
		if !conn.IsDetached() && !d.isDetached() {
			d.syncLatestSessionMeta(sessionID)
		}
		return err
	}

	if cb.OnTurnStarted != nil {
		cb.OnTurnStarted(SessionKey{AgentType: d.opts.AgentType, SessionID: sessionID}, turnID)
	}

	// ACP session/prompt blocks until the turn finishes; wait asynchronously so SendPrompt RPC returns immediately.
	go d.waitPromptResponse(turnCtx, conn, sessionID, turnID, ch, cleanup)
	return nil
}

func (d *ACPDriver) finishACPTurn(sessionID, turnID string, promptRes json.RawMessage, callErr error) {
	d.mu.Lock()
	if d.detached {
		d.mu.Unlock()
		return
	}
	isCurrent := false
	wasCancelled := false
	if cur, exists := d.sessions[sessionID]; exists && cur.turnID == turnID {
		cur.activeTurn = false
		cur.promptRPCID = 0
		cur.lastToolCallID = ""
		cur.activeTurnSnapshot = nil
		if cur.turnCancel != nil {
			cur.turnCancel()
			cur.turnCancel = nil
		}
		isCurrent = true
		wasCancelled = cur.cancelledTurnID == turnID
	}
	cb := d.cb
	d.mu.Unlock()

	if isCurrent {
		d.syncLatestSessionMeta(sessionID)
	}

	if isCurrent && cb.OnTurnFinished != nil {
		outcome := classifyACPPromptOutcome(turnID, promptRes, callErr, wasCancelled)
		cb.OnTurnFinished(SessionKey{AgentType: d.opts.AgentType, SessionID: sessionID}, outcome)
	}
}

func (d *ACPDriver) waitPromptResponse(turnCtx context.Context, conn *jsonrpcConn, sessionID, turnID string, ch <-chan rpcEnvelope, cleanup func()) {
	defer cleanup()
	var promptRes json.RawMessage
	var callErr error
	select {
	case env, ok := <-ch:
		if !ok {
			if conn.IsDetached() || d.isDetached() {
				return
			}
			if tail := conn.StderrTail(); tail != "" {
				callErr = fmt.Errorf("session/prompt failed: process exited (%s)", tail)
			} else {
				callErr = fmt.Errorf("session/prompt failed: process exited")
			}
		} else if env.Error != nil {
			callErr = env.Error
		} else {
			promptRes = env.Result
		}
	case <-conn.Done():
		if conn.IsDetached() || d.isDetached() {
			return
		}
		if tail := conn.StderrTail(); tail != "" {
			callErr = fmt.Errorf("session/prompt failed: process exited (%s)", tail)
		} else {
			callErr = fmt.Errorf("session/prompt failed: process exited")
		}
	case <-turnCtx.Done():
		return
	case <-d.baseCtx.Done():
		return
	}
	if conn.IsDetached() || d.isDetached() {
		return
	}
	d.finishACPTurn(sessionID, turnID, promptRes, callErr)
}

func buildACPPromptBlocks(input PromptInput, caps *protocol.PromptCapabilities) []map[string]any {
	blocks := make([]map[string]any, 0, 1+len(input.Images)+len(input.Files))
	if strings.TrimSpace(input.Text) != "" {
		blocks = append(blocks, map[string]any{
			"type": "text",
			"text": input.Text,
		})
	}
	for _, img := range input.Images {
		blocks = append(blocks, map[string]any{
			"type":     "image",
			"mimeType": img.MIMEType,
			"data":     img.DataBase64,
		})
	}
	allowEmbed := caps == nil || caps.EmbeddedContext
	for _, f := range input.Files {
		if f.Mode == "embedded" && allowEmbed {
			blocks = append(blocks, map[string]any{
				"type": "resource",
				"resource": map[string]any{
					"uri":      f.URI,
					"mimeType": f.MIMEType,
					"text":     f.Content,
				},
			})
		} else {
			blocks = append(blocks, map[string]any{
				"type":     "resource_link",
				"uri":      f.URI,
				"name":     f.RelPath,
				"mimeType": f.MIMEType,
			})
		}
	}
	return blocks
}

func (d *ACPDriver) RespondInteraction(_ context.Context, _ string, resp InteractionResponse) error {
	d.mu.Lock()
	pr, ok := d.pending[resp.InteractionID]
	if ok {
		delete(d.pending, resp.InteractionID)
	}
	d.mu.Unlock()
	if !ok {
		return fmt.Errorf("interaction %q not pending", resp.InteractionID)
	}
	select {
	case pr.ch <- resp:
		return nil
	default:
		return fmt.Errorf("interaction %q already answered", resp.InteractionID)
	}
}

func (d *ACPDriver) CancelTurn(ctx context.Context, sessionID string) error {
	d.mu.Lock()
	meta := d.sessions[sessionID]
	var conn *jsonrpcConn
	if meta != nil {
		conn = meta.conn
	}
	if conn == nil {
		if def := d.conns[acpConnKey{}]; def != nil {
			conn = def.conn
		}
	}
	hasActiveTurn := meta != nil && meta.activeTurn
	if hasActiveTurn {
		meta.cancelledTurnID = meta.turnID
	}
	for id, pr := range d.pending {
		if pr.sessionID == sessionID {
			delete(d.pending, id)
			close(pr.ch)
		}
	}
	cb := d.cb
	d.mu.Unlock()
	if hasActiveTurn {
		d.syncLatestSessionMeta(sessionID)
	}
	if conn == nil || !hasActiveTurn {
		if cb.OnTurnFinished != nil {
			cb.OnTurnFinished(SessionKey{AgentType: d.opts.AgentType, SessionID: sessionID}, protocol.TurnOutcome{
				State:      "cancelled",
				StopReason: "cancelled",
			})
		}
		return nil
	}
	// ACP session/cancel is a notification.
	return conn.Notify("session/cancel", map[string]any{"sessionId": sessionID})
}

func (d *ACPDriver) CloseSession(ctx context.Context, sessionID string) error {
	d.mu.Lock()
	meta := d.sessions[sessionID]
	var conn *jsonrpcConn
	var connKey acpConnKey
	var turnCancel context.CancelFunc
	if meta != nil {
		conn = meta.conn
		connKey = acpConnKey{dirKey: meta.appDataDir, botBroker: meta.botBroker}
		turnCancel = meta.turnCancel
	}
	delete(d.sessions, sessionID)
	delete(d.sessionCommands, sessionID)
	for id, pr := range d.pending {
		if pr.sessionID == sessionID {
			delete(d.pending, id)
			close(pr.ch)
		}
	}
	humanUnreg := d.brokerUnregisterFn
	botUnreg := d.brokerBotUnregisterFn
	d.mu.Unlock()
	if turnCancel != nil {
		turnCancel()
	}

	if conn != nil {
		if conn.IsBrokerBacked() {
			if bc := conn.BrokerClient(); bc != nil {
				_ = bc.DeleteSession(conn.BrokerProcID(), sessionID)
			}
		}
		cCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_ = conn.Call(cCtx, "session/close", map[string]any{"sessionId": sessionID}, nil)
		cancel()

		d.mu.Lock()
		entry := d.conns[connKey]
		shouldClose := entry != nil && entry.conn == conn && entry.inUse == 0 && d.countSessionsForConnLocked(conn) == 0
		if shouldClose {
			delete(d.conns, connKey)
		}
		d.mu.Unlock()
		if shouldClose {
			unregisterBrokerConn(conn, humanUnreg, botUnreg)
			_ = conn.Close(ctx)
		}
	}
	return nil
}

func (d *ACPDriver) Shutdown(ctx context.Context) error {
	d.cancel()
	d.mu.Lock()
	var conns []*jsonrpcConn
	for _, entry := range d.conns {
		if entry != nil && entry.conn != nil {
			conns = append(conns, entry.conn)
		}
	}
	d.conns = make(map[acpConnKey]*acpConnEntry)
	for id, pr := range d.pending {
		delete(d.pending, id)
		close(pr.ch)
	}
	var turnCancels []context.CancelFunc
	for _, meta := range d.sessions {
		if meta != nil && meta.turnCancel != nil {
			turnCancels = append(turnCancels, meta.turnCancel)
			meta.turnCancel = nil
		}
	}
	d.sessions = make(map[string]*acpSessionMeta)
	d.sessionCommands = make(map[string][]protocol.SlashCommand)
	d.projectCommands = make(map[string][]protocol.SlashCommand)
	d.attachedByClient = make(map[*broker.Client]acpAttachedState)
	humanUnreg := d.brokerUnregisterFn
	botUnreg := d.brokerBotUnregisterFn
	d.mu.Unlock()
	for _, cancel := range turnCancels {
		cancel()
	}
	var firstErr error
	for _, conn := range conns {
		unregisterBrokerConn(conn, humanUnreg, botUnreg)
		if err := conn.Close(ctx); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// AttachFromBroker reconstructs live ACP connections and session metadata from a running human broker
// without replaying buffered frames yet.
func (d *ACPDriver) AttachFromBroker(client *broker.Client, procs []broker.ProcSnapshot, tombstones []broker.ExitedTombstone) []ReattachedSession {
	return d.attachFromBroker(client, procs, tombstones, false)
}

// AttachFromBotBroker reconstructs live ACP connections and session metadata from the dedicated
// Bot runtime broker without replaying buffered frames yet.
func (d *ACPDriver) AttachFromBotBroker(client *broker.Client, procs []broker.ProcSnapshot, tombstones []broker.ExitedTombstone) []ReattachedSession {
	return d.attachFromBroker(client, procs, tombstones, true)
}

func (d *ACPDriver) attachFromBroker(client *broker.Client, procs []broker.ProcSnapshot, tombstones []broker.ExitedTombstone, botBroker bool) []ReattachedSession {
	if client == nil {
		return nil
	}

	var matchedProcs []broker.ProcSnapshot
	for _, p := range procs {
		if p.AgentType != d.opts.AgentType {
			continue
		}
		if len(bytes.TrimSpace(p.InitResult)) == 0 && len(p.Sessions) == 0 {
			continue
		}
		matchedProcs = append(matchedProcs, p)
	}
	var matchedTombstones []broker.ExitedTombstone
	for _, ts := range tombstones {
		if ts.AgentType == d.opts.AgentType {
			matchedTombstones = append(matchedTombstones, ts)
		}
	}

	type connReg struct {
		procID string
		conn   *jsonrpcConn
	}
	type pendingPromptWait struct {
		turnCtx   context.Context
		conn      *jsonrpcConn
		sessionID string
		turnID    string
		ch        <-chan rpcEnvelope
		cleanup   func()
	}

	var regs []connReg
	var oldConns []*jsonrpcConn
	var waits []pendingPromptWait
	var reattached []ReattachedSession

	d.mu.Lock()
	if d.detached || d.baseCtx.Err() != nil {
		d.mu.Unlock()
		return nil
	}
	registerFn := d.brokerRegisterFn
	if botBroker {
		registerFn = d.brokerBotRegisterFn
	}
	humanUnreg := d.brokerUnregisterFn
	botUnreg := d.brokerBotUnregisterFn
	if d.conns == nil {
		d.conns = make(map[acpConnKey]*acpConnEntry)
	}
	if d.attachedByClient == nil {
		d.attachedByClient = make(map[*broker.Client]acpAttachedState)
	}
	for c, st := range d.attachedByClient {
		if st.botBroker == botBroker {
			delete(d.attachedByClient, c)
		}
	}
	cursors := make(map[string]procReplayCursor, len(matchedProcs))
	now := time.Now()
	for _, snap := range matchedProcs {
		dirKey := strings.TrimSpace(snap.AppDataDir)
		if dirKey != "" {
			dirKey = filepath.Clean(dirKey)
		}
		connKey := acpConnKey{dirKey: dirKey, botBroker: botBroker}
		connDirKey := dirKey
		connBotBroker := botBroker
		conn := newBrokerJSONRPCConn(d.baseCtx, client, snap.ProcID, snap.StderrTail, snap.NextRPCIDFloor, rpcHandlers{
			OnRequest:      d.handleServerRequest,
			OnNotification: d.handleNotification,
			OnStderrLine:   func(line string) { d.handleStderrLineForDir(connDirKey, connBotBroker, line) },
			OnExit:         d.handleConnExit,
		})
		conn.brokerBot = botBroker
		conn.SetLastDroppedFrames(snap.DroppedFrames)
		if prev := d.conns[connKey]; prev != nil && prev.conn != nil {
			oldConns = append(oldConns, prev.conn)
		}
		d.conns[connKey] = &acpConnEntry{
			conn:       conn,
			appDataDir: dirKey,
			lastUsedAt: now,
		}
		regs = append(regs, connReg{procID: snap.ProcID, conn: conn})

		if len(bytes.TrimSpace(snap.InitResult)) > 0 {
			parsedCaps := parseACPInitPromptCapabilities(snap.InitResult)
			supportsFork := parseACPInitSupportsFork(snap.InitResult)
			if parsedCaps != nil || d.promptCaps == nil {
				d.promptCaps = parsedCaps
			}
			if supportsFork {
				d.supportsFork = true
			} else if dirKey == "" && !botBroker {
				d.supportsFork = false
			}
		}

		var procActiveSessionIDs []string
		var procActiveSnapshots []*ActiveTurnSnapshot
		for sid, rawMeta := range snap.Sessions {
			var ps acpPersistedSession
			if len(rawMeta) > 0 && json.Unmarshal(rawMeta, &ps) != nil {
				continue
			}
			if strings.TrimSpace(ps.SessionID) == "" {
				ps.SessionID = sid
			}
			if strings.TrimSpace(ps.SessionID) == "" {
				continue
			}
			cfg := ps.Config
			cfg.RuntimeActive = true
			if cfg.PromptCapabilities == nil && d.promptCaps != nil {
				cp := *d.promptCaps
				cfg.PromptCapabilities = &cp
			}
			cfgIDs := ps.ConfigIDs
			if cfgIDs == nil {
				cfgIDs = make(map[string]string)
			}
			cmds := cloneSlashCommands(ps.Commands)
			var forkedAt time.Time
			if ps.ForkedAt > 0 {
				forkedAt = time.Unix(ps.ForkedAt, 0)
			}
			var restoredTurnSnap *ActiveTurnSnapshot
			var restoredLiveRev uint64
			if ps.ActiveTurn && ps.ActiveTurnSnapshot != nil {
				restoredTurnSnap = cloneActiveTurnSnapshot(ps.ActiveTurnSnapshot)
				restoredLiveRev = restoredTurnSnap.LiveRevision
			}
			meta := &acpSessionMeta{
				sessionID:           ps.SessionID,
				projectPath:         ps.ProjectPath,
				appDataDir:          dirKey,
				botBroker:           botBroker,
				conn:                conn,
				permissionMode:      ps.PermissionMode,
				allowFull:           ps.AllowFull,
				autoApproveTools:    ps.AutoApproveTools,
				toolApprovalMode:    ps.ToolApprovalMode,
				config:              cfg,
				configIDs:           cfgIDs,
				hasConfigOpts:       ps.HasConfigOpts,
				commands:            cmds,
				activeTurn:          ps.ActiveTurn,
				turnID:              ps.TurnID,
				promptRPCID:         ps.PromptRPCID,
				cancelledTurnID:     ps.CancelledTurnID,
				forkUnowned:         ps.ForkUnowned,
				forkedAt:            forkedAt,
				activeTurnSnapshot:  restoredTurnSnap,
				lastSnapshotLiveRev: restoredLiveRev,
			}
			d.sessions[meta.sessionID] = meta
			if len(cmds) > 0 {
				d.sessionCommands[meta.sessionID] = cloneSlashCommands(cmds)
				d.setProjectCommandsLocked(meta.projectPath, cmds)
			}
			if len(cfg.AvailableModels) > 0 {
				d.catalog = catalogFromSessionConfig(d.opts.AgentType, cfg)
				d.catalogFetchedAt = time.Now()
			}
			if meta.activeTurn {
				procActiveSessionIDs = append(procActiveSessionIDs, meta.sessionID)
				procActiveSnapshots = append(procActiveSnapshots, restoredTurnSnap)
			}
			if meta.activeTurn && meta.promptRPCID > 0 {
				turnCtx, turnCancel := context.WithCancel(d.baseCtx)
				meta.turnCancel = turnCancel
				ch, cleanup := conn.RegisterPendingCall(meta.promptRPCID)
				waits = append(waits, pendingPromptWait{
					turnCtx:   turnCtx,
					conn:      conn,
					sessionID: meta.sessionID,
					turnID:    meta.turnID,
					ch:        ch,
					cleanup:   cleanup,
				})
			}
			if !(meta.forkUnowned && !meta.activeTurn) {
				meta.forkUnowned = false
				reattached = append(reattached, ReattachedSession{
					SessionID:    meta.sessionID,
					ProjectPath:  meta.projectPath,
					AppDataDir:   meta.appDataDir,
					UseBotBroker: botBroker,
					Config:       meta.config,
					Commands:     cloneSlashCommands(meta.commands),
					Running:      meta.activeTurn,
					TurnID:       meta.turnID,
					ActiveTurn:   cloneActiveTurnSnapshot(restoredTurnSnap),
				})
			}
		}
		cursor := buildProcReplayCursor(procActiveSessionIDs, procActiveSnapshots)
		if cursor.afterSeq > 0 {
			conn.noteSeq(cursor.afterSeq)
			conn.noteAckedSeq(cursor.afterSeq)
		}
		cursors[snap.ProcID] = cursor
	}
	d.attachedByClient[client] = acpAttachedState{
		procs:      append([]broker.ProcSnapshot(nil), matchedProcs...),
		tombstones: append([]broker.ExitedTombstone(nil), matchedTombstones...),
		cursors:    cursors,
		botBroker:  botBroker,
	}
	d.mu.Unlock()

	for _, oldConn := range oldConns {
		if oldConn.IsBrokerBacked() {
			unregisterBrokerConn(oldConn, humanUnreg, botUnreg)
			oldConn.Detach()
		} else {
			closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = oldConn.Close(closeCtx)
			cancel()
		}
	}
	for _, w := range waits {
		go d.waitPromptResponse(w.turnCtx, w.conn, w.sessionID, w.turnID, w.ch, w.cleanup)
	}
	if registerFn != nil {
		for _, r := range regs {
			registerFn(r.procID, r.conn)
		}
	}
	return reattached
}

// ReplayFromBroker replays buffered stdout frames, unanswered server requests, and exited
// process tombstones after all runtime Manager / TaskHub listeners are registered.
func (d *ACPDriver) ReplayFromBroker(ctx context.Context, client *broker.Client) error {
	if client == nil {
		return nil
	}
	d.mu.Lock()
	state := d.attachedByClient[client]
	delete(d.attachedByClient, client)
	procs := state.procs
	tombstones := state.tombstones
	botBroker := state.botBroker
	cb := d.cb
	d.mu.Unlock()

	var firstErr error
	for _, snap := range procs {
		if d.isDetached() {
			break
		}
		dirKey := strings.TrimSpace(snap.AppDataDir)
		if dirKey != "" {
			dirKey = filepath.Clean(dirKey)
		}
		d.mu.Lock()
		var conn *jsonrpcConn
		if entry := d.conns[acpConnKey{dirKey: dirKey, botBroker: botBroker}]; entry != nil && entry.conn != nil && entry.conn.BrokerProcID() == snap.ProcID && entry.conn.BrokerClient() == client {
			conn = entry.conn
		}
		d.mu.Unlock()
		if conn == nil || conn.IsDetached() || d.isDetached() || conn.isDone() {
			continue
		}

		cursor := state.cursors[snap.ProcID]
		res, err := client.Replay(ctx, snap.ProcID, cursor.afterSeq)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if conn.IsDetached() || d.isDetached() || conn.isDone() {
			break
		}
		conn.SetLastDroppedFrames(res.DroppedFrames)

		if deltaDropped, reason := detectReplayDegradation(cursor, res); deltaDropped > 0 && cb.OnReplayDegraded != nil {
			for _, sid := range cursor.activeSessionIDs {
				if conn.IsDetached() || d.isDetached() || conn.isDone() {
					break
				}
				cb.OnReplayDegraded(SessionKey{AgentType: d.opts.AgentType, SessionID: sid}, deltaDropped, reason)
			}
		}

		pendingReqIDs := make(map[string]struct{}, len(res.PendingServerRequests))
		for _, req := range res.PendingServerRequests {
			if key := canonicalJSONID(req.RawID); key != "" {
				pendingReqIDs[key] = struct{}{}
			}
		}

		seenReqIDs := make(map[string]struct{})
		var ackedSeq uint64
		for _, f := range res.Frames {
			if conn.IsDetached() || d.isDetached() || conn.isDone() {
				break
			}
			if key := serverRequestIDKeyFromLine(f.Line); key != "" {
				if _, stillPending := pendingReqIDs[key]; !stillPending {
					if !conn.IsDetached() && !d.isDetached() && !conn.isDone() && conn.noteSeq(f.Seq) {
						conn.noteAckedSeq(f.Seq)
						if f.Seq > ackedSeq {
							ackedSeq = f.Seq
						}
					}
					continue
				}
				seenReqIDs[key] = struct{}{}
			}
			if sid := notificationSessionIDFromLine(f.Line); sid != "" {
				if floor := cursor.sessionReplayFloor[sid]; floor > 0 && f.Seq > 0 && f.Seq <= floor {
					if !conn.IsDetached() && !d.isDetached() && !conn.isDone() && conn.noteSeq(f.Seq) {
						conn.noteAckedSeq(f.Seq)
						if f.Seq > ackedSeq {
							ackedSeq = f.Seq
						}
					}
					continue
				}
			}
			if conn.InjectIncomingLineWithSeqWaitReady(f.Seq, f.Line) && !conn.IsDetached() && !d.isDetached() && !conn.isDone() {
				if f.Seq > ackedSeq {
					ackedSeq = f.Seq
				}
			}
		}
		for _, req := range res.PendingServerRequests {
			if conn.IsDetached() || d.isDetached() || conn.isDone() {
				break
			}
			key := canonicalJSONID(req.RawID)
			if key != "" {
				if _, seen := seenReqIDs[key]; seen {
					continue
				}
			}
			rawLine := pendingServerRequestRawLine(req)
			if len(rawLine) > 0 {
				conn.InjectIncomingLineWaitReady(rawLine)
			}
		}
		if ackedSeq > 0 && !conn.IsDetached() && !d.isDetached() && !conn.isDone() {
			_ = client.Ack(snap.ProcID, ackedSeq)
		}
	}

	if !d.isDetached() && cb.OnProcessExited != nil {
		for _, ts := range tombstones {
			if d.isDetached() {
				break
			}
			if len(ts.SessionIDs) == 0 {
				continue
			}
			var exitErr error = io.EOF
			if msg := strings.TrimSpace(ts.ExitErr); msg != "" {
				exitErr = errors.New(msg)
			}
			cb.OnProcessExited(d.opts.AgentType, ts.SessionIDs, exitErr)
		}
	}
	return firstErr
}

// Detach disconnects all broker-backed ACP connections without terminating the detached CLI processes.
func (d *ACPDriver) Detach() {
	// Wait for any in-flight SendPrompt (UpsertSession + stdin write) to complete
	// before flipping detached so no phantom active turn can be persisted.
	d.detachMu.Lock()
	d.mu.Lock()
	d.detached = true
	var conns []*jsonrpcConn
	for _, entry := range d.conns {
		if entry != nil && entry.conn != nil {
			if entry.conn.IsBrokerBacked() {
				entry.conn.detached.Store(true)
			}
			conns = append(conns, entry.conn)
		}
	}
	d.conns = make(map[acpConnKey]*acpConnEntry)
	var turnCancels []context.CancelFunc
	for _, meta := range d.sessions {
		if meta != nil && meta.turnCancel != nil {
			turnCancels = append(turnCancels, meta.turnCancel)
			meta.turnCancel = nil
		}
	}
	d.sessions = make(map[string]*acpSessionMeta)
	d.sessionCommands = make(map[string][]protocol.SlashCommand)
	d.projectCommands = make(map[string][]protocol.SlashCommand)
	d.attachedByClient = make(map[*broker.Client]acpAttachedState)
	humanUnreg := d.brokerUnregisterFn
	botUnreg := d.brokerBotUnregisterFn
	d.mu.Unlock()
	d.detachMu.Unlock()

	// Detach broker-backed connections FIRST so blocked OnRequest goroutines see conn.IsDetached()==true
	// and exit without sending a spurious cancellation response to broker stdin. Non-broker local child
	// processes must still be closed so they are never leaked on Detach.
	for _, conn := range conns {
		if conn.IsBrokerBacked() {
			unregisterBrokerConn(conn, humanUnreg, botUnreg)
			conn.Detach()
		} else {
			closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = conn.Close(closeCtx)
			cancel()
		}
	}
	for _, cancel := range turnCancels {
		cancel()
	}
	d.cancel()

	d.mu.Lock()
	for id, pr := range d.pending {
		delete(d.pending, id)
		close(pr.ch)
	}
	d.mu.Unlock()
}

func serverRequestIDKeyFromLine(line []byte) string {
	var hdr struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if json.Unmarshal(line, &hdr) != nil {
		return ""
	}
	if !hasNonNullID(hdr.ID) || strings.TrimSpace(hdr.Method) == "" {
		return ""
	}
	return canonicalJSONID(hdr.ID)
}

func pendingServerRequestRawLine(req broker.PendingServerRequest) []byte {
	trimmed := bytes.TrimSpace(req.RawLine)
	if len(trimmed) > 0 {
		return trimmed
	}
	if !hasNonNullID(req.RawID) || strings.TrimSpace(req.Method) == "" {
		return nil
	}
	b, err := json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params,omitempty"`
	}{
		JSONRPC: "2.0",
		ID:      req.RawID,
		Method:  req.Method,
		Params:  req.Params,
	})
	if err != nil {
		return nil
	}
	return b
}

type acpAvailableCommand struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Input       *struct {
		Hint string `json:"hint"`
	} `json:"input"`
}

const (
	maxSlashCommands  = 256
	maxSlashDescRunes = 240
	maxSlashHintRunes = 120
	maxSlashNameRunes = 128
)

var agyBuiltinCommands = map[string]bool{
	"goal":     true,
	"compact":  true,
	"schedule": true,
	"browser":  true,
	"plan":     true,
	"grill-me": true,
	"teamwork": true,
	"learn":    true,
	"boost":    true,
	"swarm":    true,
	"help":     true,
	"status":   true,
	"usage":    true,
	"context":  true,
	"clear":    true,
	"mcp":      true,
	"tasks":    true,
	"tools":    true,
	"review":   true,
	"init":     true,
}

func cloneSlashCommands(cmds []protocol.SlashCommand) []protocol.SlashCommand {
	if len(cmds) == 0 {
		return nil
	}
	out := make([]protocol.SlashCommand, len(cmds))
	copy(out, cmds)
	return out
}

func truncateRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 || s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes])
}

func isValidSlashCommandName(name string) bool {
	if name == "" || len([]rune(name)) > maxSlashNameRunes {
		return false
	}
	for _, r := range name {
		if unicode.IsSpace(r) || r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func classifyACPSlashCommandKind(agentType, name string) string {
	if strings.HasPrefix(name, "skill:") {
		return "skill"
	}
	if agentType == "agy" {
		if agyBuiltinCommands[strings.ToLower(name)] {
			return "command"
		}
		return "skill"
	}
	return "command"
}

func parseACPAvailableCommands(agentType string, raw []acpAvailableCommand) []protocol.SlashCommand {
	if len(raw) == 0 {
		return []protocol.SlashCommand{}
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]protocol.SlashCommand, 0, min(len(raw), maxSlashCommands))
	for _, item := range raw {
		if len(out) >= maxSlashCommands {
			break
		}
		name := strings.TrimPrefix(strings.TrimSpace(item.Name), "/")
		if !isValidSlashCommandName(name) {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		hint := ""
		if item.Input != nil {
			hint = truncateRunes(item.Input.Hint, maxSlashHintRunes)
		}
		out = append(out, protocol.SlashCommand{
			Name:        name,
			Description: truncateRunes(item.Description, maxSlashDescRunes),
			InputHint:   hint,
			Kind:        classifyACPSlashCommandKind(agentType, name),
		})
	}
	return out
}

func normalizeProjectCommandKey(projectPath string) string {
	trimmed := strings.TrimSpace(projectPath)
	if trimmed == "" {
		return ""
	}
	return filepath.Clean(trimmed)
}

func (d *ACPDriver) setProjectCommandsLocked(projectPath string, cmds []protocol.SlashCommand) {
	key := normalizeProjectCommandKey(projectPath)
	if key == "" {
		return
	}
	if len(cmds) == 0 {
		delete(d.projectCommands, key)
		return
	}
	if d.projectCommands == nil {
		d.projectCommands = make(map[string][]protocol.SlashCommand)
	}
	if _, exists := d.projectCommands[key]; !exists && len(d.projectCommands) >= maxProjectCommandCacheEntries {
		activeProjects := make(map[string]struct{}, len(d.sessions))
		for _, m := range d.sessions {
			if m != nil {
				if pk := normalizeProjectCommandKey(m.projectPath); pk != "" {
					activeProjects[pk] = struct{}{}
				}
			}
		}
		evicted := false
		for k := range d.projectCommands {
			if _, active := activeProjects[k]; !active {
				delete(d.projectCommands, k)
				evicted = true
				break
			}
		}
		if !evicted {
			for k := range d.projectCommands {
				delete(d.projectCommands, k)
				break
			}
		}
	}
	d.projectCommands[key] = cloneSlashCommands(cmds)
}

func (d *ACPDriver) projectCommandsLocked(projectPath string) []protocol.SlashCommand {
	key := normalizeProjectCommandKey(projectPath)
	if key == "" {
		return nil
	}
	if cmds := d.projectCommands[key]; len(cmds) > 0 {
		return cloneSlashCommands(cmds)
	}
	for _, meta := range d.sessions {
		if meta != nil && normalizeProjectCommandKey(meta.projectPath) == key && len(meta.commands) > 0 {
			return cloneSlashCommands(meta.commands)
		}
	}
	return nil
}

// --- Incoming ACP Notifications & Server Requests ---

func (d *ACPDriver) handleNotification(method string, params json.RawMessage) {
	if method == "session/error" || method == "error" {
		var p struct {
			SessionID      string          `json:"sessionId"`
			SessionIDSnake string          `json:"session_id"`
			WillRetry      *bool           `json:"willRetry"`
			WillRetrySnake *bool           `json:"will_retry"`
			Message        string          `json:"message"`
			Reason         string          `json:"reason"`
			Error          json.RawMessage `json:"error"`
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		sid := strings.TrimSpace(firstNonEmpty(p.SessionID, p.SessionIDSnake))
		if sid == "" {
			return
		}
		d.mu.Lock()
		meta := d.sessions[sid]
		suppress := meta.turnUpdateSuppressed()
		cb := d.cb
		d.mu.Unlock()
		if suppress || cb.OnActivity == nil {
			return
		}
		willRetry := false
		if p.WillRetry != nil {
			willRetry = *p.WillRetry
		} else if p.WillRetrySnake != nil {
			willRetry = *p.WillRetrySnake
		}
		detail := protocol.ExtractSanitizedError(p.Error, p.Message, p.Reason)
		phase := "error"
		label := detail
		if willRetry {
			phase = "retrying"
			label = formatRetryActivityLabel(detail)
		} else if label == "" {
			label = "Agent encountered an error"
		}
		cb.OnActivity(SessionKey{AgentType: d.opts.AgentType, SessionID: sid}, protocol.LiveActivity{
			Phase: phase,
			Label: label,
		})
		return
	}
	if method != "session/update" {
		return
	}
	var payload struct {
		SessionID string `json:"sessionId"`
		Update    struct {
			SessionUpdate string `json:"sessionUpdate"`
			ToolCallID    string `json:"toolCallId"`
			ToolCallIDSnk string `json:"tool_call_id"`
			Content       *struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			Title             string                `json:"title"`
			Kind              string                `json:"kind"`
			Status            string                `json:"status"`
			Message           string                `json:"message"`
			Reason            string                `json:"reason"`
			Error             json.RawMessage       `json:"error"`
			Attempt           int                   `json:"attempt"`
			MaxAttempts       int                   `json:"maxAttempts"`
			WillRetry         *bool                 `json:"willRetry"`
			WillRetrySnake    *bool                 `json:"will_retry"`
			CurrentModeID     string                `json:"currentModeId"`
			ConfigOptions     []acpConfigOption     `json:"configOptions"`
			AvailableCommands []acpAvailableCommand `json:"availableCommands"`
		} `json:"update"`
	}
	if json.Unmarshal(params, &payload) != nil || payload.SessionID == "" {
		return
	}

	d.mu.Lock()
	meta, ok := d.sessions[payload.SessionID]
	turnID := ""
	suppressTurnUpdates := meta.turnUpdateSuppressed()
	canTryBgWakeup := false
	if ok && meta != nil {
		if meta.activeTurn {
			turnID = meta.turnID
		} else if clidesc.HasBackgroundRunState(d.opts.AgentType) &&
			(meta.cancelledTurnID == "" || meta.cancelledTurnID != meta.turnID) {
			canTryBgWakeup = true
		}
	}
	cb := d.cb
	d.mu.Unlock()

	key := SessionKey{AgentType: d.opts.AgentType, SessionID: payload.SessionID}
	if suppressTurnUpdates && canTryBgWakeup && cb.CheckAdapterStillRunning != nil && cb.CheckAdapterStillRunning(key) {
		suppressTurnUpdates = false
		turnID = ""
	}

	switch payload.Update.SessionUpdate {
	case "agent_message_chunk":
		if suppressTurnUpdates {
			return
		}
		if payload.Update.Content != nil && payload.Update.Content.Type == "text" && payload.Update.Content.Text != "" {
			if cb.OnContentDelta != nil {
				cb.OnContentDelta(key, turnID, "", payload.Update.Content.Text)
			}
		}
	case "agent_thought_chunk":
		if suppressTurnUpdates {
			return
		}
		// Strictly omit reasoning text (Content-Only Sync); emit lightweight status only.
		if cb.OnActivity != nil {
			cb.OnActivity(key, protocol.LiveActivity{Phase: "thinking", Label: "Thinking..."})
		}
	case "tool_call", "tool_call_update":
		if suppressTurnUpdates {
			return
		}
		toolCallID := strings.TrimSpace(firstNonEmpty(payload.Update.ToolCallID, payload.Update.ToolCallIDSnk))
		emitBoundary := payload.Update.SessionUpdate == "tool_call"
		d.mu.Lock()
		if cur, exists := d.sessions[payload.SessionID]; exists && cur != nil {
			if payload.Update.SessionUpdate == "tool_call" {
				cur.lastToolCallID = toolCallID
			} else if toolCallID != "" && toolCallID != cur.lastToolCallID {
				emitBoundary = true
				cur.lastToolCallID = toolCallID
			}
		}
		d.mu.Unlock()
		if emitBoundary && cb.OnSegmentBoundary != nil {
			cb.OnSegmentBoundary(key, turnID, "", "tool_call")
		}
		if cb.OnActivity != nil {
			label := strings.TrimSpace(payload.Update.Title)
			if label == "" {
				label = "Running tool..."
			} else if len([]rune(label)) > 72 {
				label = string([]rune(label)[:72]) + "..."
			}
			cb.OnActivity(key, protocol.LiveActivity{Phase: "tool", Label: label})
		}
	case "retry", "retrying":
		if suppressTurnUpdates {
			return
		}
		if cb.OnActivity != nil {
			detail := protocol.ExtractSanitizedError(payload.Update.Error, payload.Update.Message, payload.Update.Reason, payload.Update.Title)
			if payload.Update.Attempt > 0 {
				attemptTag := fmt.Sprintf("attempt %d", payload.Update.Attempt)
				if payload.Update.MaxAttempts > 0 {
					attemptTag = fmt.Sprintf("attempt %d/%d", payload.Update.Attempt, payload.Update.MaxAttempts)
				}
				if detail != "" {
					detail = fmt.Sprintf("Retrying (%s): %s", attemptTag, detail)
				} else {
					detail = fmt.Sprintf("Network error, retrying (%s)...", attemptTag)
				}
			}
			cb.OnActivity(key, protocol.LiveActivity{
				Phase: "retrying",
				Label: formatRetryActivityLabel(detail),
			})
		}
	case "error", "turn_error", "agent_error", "status_update":
		if suppressTurnUpdates {
			return
		}
		if cb.OnActivity != nil {
			willRetry := false
			if payload.Update.WillRetry != nil {
				willRetry = *payload.Update.WillRetry
			} else if payload.Update.WillRetrySnake != nil {
				willRetry = *payload.Update.WillRetrySnake
			}
			statusLower := strings.ToLower(strings.TrimSpace(payload.Update.Status))
			if statusLower == "retry" || statusLower == "retrying" {
				willRetry = true
			}
			detail := protocol.ExtractSanitizedError(payload.Update.Error, payload.Update.Message, payload.Update.Reason, payload.Update.Title)
			if willRetry {
				cb.OnActivity(key, protocol.LiveActivity{
					Phase: "retrying",
					Label: formatRetryActivityLabel(detail),
				})
			} else if payload.Update.SessionUpdate != "status_update" || statusLower == "error" || statusLower == "failed" {
				if detail == "" {
					detail = "Agent encountered an error"
				}
				cb.OnActivity(key, protocol.LiveActivity{
					Phase: "error",
					Label: detail,
				})
			}
		}
	case "config_option_update":
		if len(payload.Update.ConfigOptions) > 0 {
			d.applyConfigOptionsUpdate(payload.SessionID, payload.Update.ConfigOptions)
		}
	case "current_mode_update":
		if payload.Update.CurrentModeID != "" {
			d.mu.Lock()
			if m, exists := d.sessions[payload.SessionID]; exists {
				m.config.CurrentAgentMode = payload.Update.CurrentModeID
				cfgCopy := m.config
				d.mu.Unlock()
				d.syncLatestSessionMeta(payload.SessionID)
				if cb.OnConfigChanged != nil {
					cb.OnConfigChanged(key, cfgCopy)
				}
				return
			}
			d.mu.Unlock()
		}
	case "available_commands_update":
		cmds := parseACPAvailableCommands(d.opts.AgentType, payload.Update.AvailableCommands)
		d.mu.Lock()
		if len(d.sessionCommands) >= 64 {
			for sid := range d.sessionCommands {
				if _, active := d.sessions[sid]; !active {
					delete(d.sessionCommands, sid)
				}
			}
		}
		d.sessionCommands[payload.SessionID] = cloneSlashCommands(cmds)
		shouldEmit := false
		if m, exists := d.sessions[payload.SessionID]; exists {
			m.commands = cloneSlashCommands(cmds)
			d.setProjectCommandsLocked(m.projectPath, cmds)
			shouldEmit = true
		}
		d.mu.Unlock()
		if shouldEmit {
			d.syncLatestSessionMeta(payload.SessionID)
		}
		if shouldEmit && cb.OnCommandsChanged != nil {
			cb.OnCommandsChanged(key, cloneSlashCommands(cmds))
		}
	}
}

func (d *ACPDriver) handleServerRequest(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case "session/request_permission":
		return d.handlePermissionRequest(ctx, params)
	case "elicitation/create":
		return d.handleElicitationRequest(ctx, params)
	default:
		return nil, ErrRPCMethodNotFound
	}
}

type acpToolCallLocation struct {
	Path string `json:"path"`
	Line int    `json:"line"`
}

func (d *ACPDriver) handlePermissionRequest(ctx context.Context, params json.RawMessage) (any, error) {

	var req struct {
		SessionID string `json:"sessionId"`
		ToolCall  struct {
			ToolCallID string                `json:"toolCallId"`
			Title      string                `json:"title"`
			Kind       string                `json:"kind"`
			RawInput   json.RawMessage       `json:"rawInput"`
			Content    json.RawMessage       `json:"content"`
			Locations  []acpToolCallLocation `json:"locations"`
		} `json:"toolCall"`
		Options []struct {
			OptionID string `json:"optionId"`
			Name     string `json:"name"`
			Kind     string `json:"kind"` // allow_once, allow_always, reject_once, reject_always
		} `json:"options"`
	}
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, fmt.Errorf("invalid session/request_permission params: %w", err)
	}

	// Detect if this is an interactive user question (never auto-answered even in full-access).
	isQuestion := clidesc.IsInteractiveQuestion(d.opts.AgentType, req.ToolCall.Title, req.ToolCall.Kind, req.ToolCall.RawInput)
	sessionKey := SessionKey{AgentType: d.opts.AgentType, SessionID: req.SessionID}
	toolTitle := strings.TrimSpace(req.ToolCall.Title)
	toolKind := strings.TrimSpace(req.ToolCall.Kind)
	emitDecision := func(cb DriverCallbacks, verdict, optionID, reason string) {
		if cb.OnPermissionDecision != nil {
			cb.OnPermissionDecision(sessionKey, PermissionDecision{
				ToolTitle: toolTitle,
				ToolKind:  toolKind,
				Verdict:   verdict,
				OptionID:  optionID,
				Reason:    reason,
			})
		}
	}

	d.mu.Lock()
	meta := d.sessions[req.SessionID]
	cb := d.cb
	if meta != nil && meta.cancelledTurnID != "" && meta.cancelledTurnID == meta.turnID {
		d.mu.Unlock()
		emitDecision(cb, "cancelled", "", "turn_cancelled")
		return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}, nil
	}
	isReadOnly := meta != nil && meta.permissionMode == "read-only"
	isFullAccess := meta != nil && meta.permissionMode == "full-access" && meta.allowFull
	autoApproveAll := !isQuestion && !isReadOnly && meta != nil && (meta.autoApproveTools || meta.toolApprovalMode == ToolApprovalAll || isFullAccess)
	d.mu.Unlock()

	if autoApproveAll {
		if optID := pickAutoApproveOption(d.opts.AgentType, req.Options); optID != "" {
			if cb.OnAutoApproved != nil {
				cb.OnAutoApproved(sessionKey, toolTitle, optID)
			}
			reason := "auto_approve_tools"
			if isFullAccess {
				reason = "full_access"
			}
			emitDecision(cb, "auto_approved", optID, reason)
			return map[string]any{
				"outcome": map[string]any{
					"outcome":  "selected",
					"optionId": optID,
				},
			}, nil
		}
	}

	interactionID := DeterministicInteractionID(d.opts.AgentType, req.SessionID, serverRequestIDFromContext(ctx))
	ch := make(chan InteractionResponse, 1)

	d.mu.Lock()
	if cur := d.sessions[req.SessionID]; cur == nil || (cur.cancelledTurnID != "" && cur.cancelledTurnID == cur.turnID) || (!cur.activeTurn && cur.turnID != "") {
		d.mu.Unlock()
		emitDecision(cb, "cancelled", "", "session_inactive")
		return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}, nil
	}
	pendingReq := &acpPendingReq{
		sessionID: req.SessionID,
		kind:      acpPendingPermission,
		ch:        ch,
	}
	if prev := d.pending[interactionID]; prev != nil {
		prev.replaced = true
		close(prev.ch)
	}
	d.pending[interactionID] = pendingReq
	d.mu.Unlock()

	answered := false
	defer func() {
		d.mu.Lock()
		cur, stillPresent := d.pending[interactionID]
		replaced := pendingReq.replaced || (stillPresent && cur != pendingReq)
		if cur == pendingReq {
			delete(d.pending, interactionID)
		}
		resolveCB := d.cb.OnInteractionResolved
		detached := d.detached
		d.mu.Unlock()
		if !answered && !detached && !replaced && resolveCB != nil {
			resolveCB(sessionKey, interactionID)
		}
	}()

	title := toolTitle
	if title == "" {
		title = "Tool approval required"
	}
	summary := summarizeACPRawInput(req.ToolCall.RawInput)
	contentDetail := summarizeACPToolCallContent(req.ToolCall.Content, req.ToolCall.Locations)
	detail := ""
	if summary == "" && contentDetail != "" {
		summary = truncateACPDisplay(contentDetail, maxACPToolContentSummaryRunes)
		detail = contentDetail
	} else if summary != "" && contentDetail != "" && contentDetail != summary {
		detail = contentDetail
	}
	opts := make([]protocol.InteractionOption, 0, len(req.Options))
	for _, o := range req.Options {
		scope := clidesc.ClassifyOptionScope(d.opts.AgentType, o.OptionID, o.Kind)
		style := "secondary"
		switch scope {
		case clidesc.OptionScopeOnce, clidesc.OptionScopeSession:
			style = "primary"
		case clidesc.OptionScopeReject:
			style = "danger"
		}
		label := strings.TrimSpace(o.Name)
		if label == "" {
			label = o.OptionID
		}
		opts = append(opts, protocol.InteractionOption{
			ID:    o.OptionID,
			Label: label,
			Style: style,
			Scope: scope,
		})
	}

	pendingItem := protocol.PendingInteraction{
		InteractionID: interactionID,
		AgentType:     d.opts.AgentType,
		SessionID:     req.SessionID,
		Kind:          "approval",
		Title:         title,
		Summary:       summary,
		Detail:        detail,
		Options:       opts,
		CreatedAt:     time.Now().Unix(),
	}
	if isQuestion {
		// ACP session/request_permission returns a single optionId, so preserve real ACP
		// option IDs when rendering a single interactive question prompt.
		promptText := summarizeACPQuestionPrompt(req.ToolCall.RawInput, title)
		if len(opts) > 0 {
			pendingItem.Kind = "question"
			pendingItem.Questions = []protocol.InteractionQuestion{
				{
					ID:              "q1",
					Header:          title,
					Prompt:          promptText,
					AllowCustomText: false,
					Options:         opts,
				},
			}
		}
	}

	escalateReason := "user_approval_required"
	if isQuestion {
		escalateReason = "interactive_question"
	} else if autoApproveAll {
		escalateReason = "no_auto_approve_option"
	}
	emitDecision(cb, "escalated", "", escalateReason)

	if cb.OnInteractionRequested != nil {
		cb.OnInteractionRequested(sessionKey, pendingItem)
	}
	signalServerRequestReady(ctx)

	validOpts := make(map[string]bool, len(req.Options))
	for _, o := range req.Options {
		validOpts[o.OptionID] = true
	}

	select {
	case resp, ok := <-ch:
		if !ok {
			emitDecision(cb, "cancelled", "", "interaction_cancelled")
			return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}, nil
		}
		answered = true
		chosen := strings.TrimSpace(resp.Decision)
		lowerChosen := strings.ToLower(chosen)
		if (lowerChosen == "cancel" || lowerChosen == "cancelled" || lowerChosen == "canceled") && !validOpts[chosen] {
			emitDecision(cb, "cancelled", "", "interaction_cancelled")
			return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}, nil
		}
		if chosen == "" {
			if vals, exists := resp.Answers["q1"]; exists && len(vals) > 0 {
				chosen = strings.TrimSpace(vals[0])
			} else if custom := strings.TrimSpace(resp.CustomTexts["q1"]); custom != "" {
				chosen = custom
			}
		}
		if chosen == "" || (len(validOpts) > 0 && !validOpts[chosen]) {
			emitDecision(cb, "cancelled", "", "invalid_option")
			return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}, nil
		}
		return map[string]any{
			"outcome": map[string]any{
				"outcome":  "selected",
				"optionId": chosen,
			},
		}, nil
	case <-ctx.Done():
		emitDecision(cb, "cancelled", "", "context_cancelled")
		return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}, nil
	}
}

func pickAutoApproveOption(agentType string, opts []struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}) string {
	// Prefer single-use approval ("once") so switching back from full-access to default never leaves
	// persistent CLI-side auto-allow rules behind.
	for _, o := range opts {
		if clidesc.ClassifyOptionScope(agentType, o.OptionID, o.Kind) == clidesc.OptionScopeOnce {
			return o.OptionID
		}
	}
	for _, o := range opts {
		if clidesc.ClassifyOptionScope(agentType, o.OptionID, o.Kind) == clidesc.OptionScopeSession {
			return o.OptionID
		}
	}
	return ""
}

func summarizeACPQuestionPrompt(rawInput json.RawMessage, fallbackTitle string) string {
	var parsed struct {
		Questions []struct {
			Question string `json:"question"`
			Prompt   string `json:"prompt"`
		} `json:"questions"`
		Question string `json:"question"`
	}
	if len(rawInput) > 0 && json.Unmarshal(rawInput, &parsed) == nil {
		var parts []string
		for _, q := range parsed.Questions {
			t := strings.TrimSpace(firstNonEmpty(q.Question, q.Prompt))
			if t != "" {
				parts = append(parts, t)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "\n")
		}
		if q := strings.TrimSpace(parsed.Question); q != "" {
			return q
		}
	}
	return fallbackTitle
}

func truncateACPDisplay(s string, maxRunes int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\x00", ""))
	if maxRunes <= 0 || s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

func summarizeACPRawInput(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("{}")) || bytes.Equal(trimmed, []byte("[]")) || bytes.Equal(trimmed, []byte(`""`)) {
		return ""
	}
	var obj map[string]any
	if json.Unmarshal(trimmed, &obj) == nil {
		if len(obj) == 0 {
			return ""
		}
		for _, k := range []string{"command", "CommandLine", "cmd", "path", "Path", "file_path"} {
			if v, ok := obj[k]; ok {
				if s, okStr := v.(string); okStr && strings.TrimSpace(s) != "" {
					if cleaned := truncateACPDisplay(s, maxACPToolContentSummaryRunes); cleaned != "" {
						return cleaned
					}
				}
			}
		}
	}
	var rawStr string
	if json.Unmarshal(trimmed, &rawStr) == nil {
		return truncateACPDisplay(rawStr, maxACPToolContentSummaryRunes)
	}
	return truncateACPDisplay(string(trimmed), maxACPToolContentSummaryRunes)
}

func summarizeACPToolCallContent(content json.RawMessage, locations []acpToolCallLocation) string {
	var parts []string
	usedRunes := 0
	truncated := false
	appendPart := func(s string) {
		if truncated {
			return
		}
		clean := strings.TrimSpace(strings.ReplaceAll(s, "\x00", ""))
		if clean == "" {
			return
		}
		for _, existing := range parts {
			if existing == clean {
				return
			}
		}
		sepCost := 0
		if len(parts) > 0 {
			sepCost = 1
		}
		remaining := maxACPToolContentDetailRunes - usedRunes - sepCost
		if remaining <= 0 {
			truncated = true
			return
		}
		runes := []rune(clean)
		if len(runes) > remaining {
			parts = append(parts, string(runes[:remaining]))
			usedRunes = maxACPToolContentDetailRunes
			truncated = true
			return
		}
		parts = append(parts, clean)
		usedRunes += sepCost + len(runes)
	}

	type acpContentItem struct {
		Type       string          `json:"type"`
		Text       string          `json:"text"`
		Command    string          `json:"command"`
		Output     string          `json:"output"`
		Path       string          `json:"path"`
		OldText    string          `json:"oldText"`
		NewText    string          `json:"newText"`
		TerminalID string          `json:"terminalId"`
		Content    json.RawMessage `json:"content"`
	}

	var extractItem func(raw json.RawMessage, depth int)
	extractItem = func(raw json.RawMessage, depth int) {
		if depth > 8 {
			return
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			return
		}
		if trimmed[0] == '"' {
			var s string
			if json.Unmarshal(trimmed, &s) == nil {
				appendPart(s)
			}
			return
		}
		if trimmed[0] == '[' {
			var items []json.RawMessage
			if json.Unmarshal(trimmed, &items) == nil {
				for _, item := range items {
					extractItem(item, depth+1)
				}
			}
			return
		}
		var item acpContentItem
		if json.Unmarshal(trimmed, &item) != nil {
			return
		}
		switch strings.ToLower(strings.TrimSpace(item.Type)) {
		case "content":
			if len(item.Content) > 0 {
				extractItem(item.Content, depth+1)
			} else if item.Text != "" {
				appendPart(item.Text)
			}
		case "text":
			appendPart(item.Text)
		case "diff":
			var lines []string
			if p := strings.TrimSpace(strings.ReplaceAll(item.Path, "\x00", "")); p != "" {
				lines = append(lines, "diff "+p)
			}
			if oldTxt := strings.TrimSpace(strings.ReplaceAll(item.OldText, "\x00", "")); oldTxt != "" {
				lines = append(lines, "- "+truncateACPDisplay(oldTxt, 300))
			}
			if newTxt := strings.TrimSpace(strings.ReplaceAll(item.NewText, "\x00", "")); newTxt != "" {
				lines = append(lines, "+ "+truncateACPDisplay(newTxt, 300))
			}
			if len(lines) > 0 {
				appendPart(strings.Join(lines, "\n"))
			}
		case "terminal":
			if item.Command != "" {
				appendPart(item.Command)
			} else if item.Text != "" {
				appendPart(item.Text)
			} else if item.Output != "" {
				appendPart(item.Output)
			} else if tid := strings.TrimSpace(item.TerminalID); tid != "" {
				appendPart("terminal:" + tid)
			}
		default:
			if item.Text != "" {
				appendPart(item.Text)
			} else if item.Command != "" {
				appendPart(item.Command)
			} else if len(item.Content) > 0 {
				extractItem(item.Content, depth+1)
			}
		}
	}

	extractItem(content, 0)

	if len(locations) > 0 {
		var locParts []string
		for _, loc := range locations {
			p := strings.TrimSpace(strings.ReplaceAll(loc.Path, "\x00", ""))
			if p == "" {
				continue
			}
			entry := p
			if loc.Line > 0 {
				entry = fmt.Sprintf("%s:%d", p, loc.Line)
			}
			locParts = append(locParts, entry)
		}
		if len(locParts) > 0 {
			if len(parts) == 0 {
				appendPart(strings.Join(locParts, ", "))
			} else {
				joinedSoFar := strings.Join(parts, "\n")
				var missingLocs []string
				for _, lp := range locParts {
					if !strings.Contains(joinedSoFar, lp) {
						missingLocs = append(missingLocs, lp)
					}
				}
				if len(missingLocs) > 0 {
					appendPart("Locations: " + strings.Join(missingLocs, ", "))
				}
			}
		}
	}

	if len(parts) == 0 {
		return ""
	}
	res := strings.Join(parts, "\n")
	if truncated {
		return res + "..."
	}
	return res
}

// --- ACP Elicitation (mode="form") ---

type acpElicitationParams struct {
	SessionID       string                `json:"sessionId"`
	SessionIDSnake  string                `json:"session_id"`
	ToolCallID      string                `json:"toolCallId"`
	Mode            string                `json:"mode"`
	Message         string                `json:"message"`
	RequestedSchema *acpElicitationSchema `json:"requestedSchema"`
}

type acpElicitationSchema struct {
	Type             string                       `json:"type"`
	Properties       map[string]acpElicitProperty `json:"properties"`
	Required         []string                     `json:"required"`
	PropertyOrdering []string                     `json:"propertyOrdering"`
}

type acpElicitEnumOption struct {
	Const       string `json:"const"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

type acpElicitItemsSchema struct {
	Type      string                `json:"type"`
	Enum      []string              `json:"enum"`
	EnumNames []string              `json:"enumNames"`
	OneOf     []acpElicitEnumOption `json:"oneOf"`
	AnyOf     []acpElicitEnumOption `json:"anyOf"`
}

type acpElicitProperty struct {
	Type        string                `json:"type"`
	Title       string                `json:"title"`
	Description string                `json:"description"`
	Enum        []string              `json:"enum"`
	EnumNames   []string              `json:"enumNames"`
	OneOf       []acpElicitEnumOption `json:"oneOf"`
	AnyOf       []acpElicitEnumOption `json:"anyOf"`
	Items       *acpElicitItemsSchema `json:"items"`
	Default     any                   `json:"default"`
}

type acpElicitFieldKind int

const (
	acpElicitFieldFreeText acpElicitFieldKind = iota
	acpElicitFieldSingleSelect
	acpElicitFieldMultiSelect
	acpElicitFieldBoolean
	acpElicitFieldInteger
	acpElicitFieldNumber
	acpElicitFieldStringArray
)

type acpElicitField struct {
	questionID      string
	kind            acpElicitFieldKind
	selectKey       string
	writeInKey      string
	selectRequired  bool
	writeInRequired bool
	validOptions    map[string]struct{}
	otherSentinel   string
}

type acpParsedElicitation struct {
	questions []protocol.InteractionQuestion
	fields    []acpElicitField
}

func (d *ACPDriver) handleElicitationRequest(ctx context.Context, params json.RawMessage) (any, error) {
	var req acpElicitationParams
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, &JSONRPCError{
			Code:    -32602,
			Message: fmt.Sprintf("invalid elicitation/create params: %v", err),
		}
	}

	// Only form mode is advertised and supported; reject url or unknown modes cleanly without blocking.
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "" && mode != "form" {
		return map[string]any{"action": "decline"}, nil
	}
	if req.RequestedSchema != nil {
		if st := strings.ToLower(strings.TrimSpace(req.RequestedSchema.Type)); st != "" && st != "object" {
			return nil, &JSONRPCError{
				Code:    -32602,
				Message: fmt.Sprintf("unsupported elicitation requestedSchema.type %q", req.RequestedSchema.Type),
			}
		}
	}

	sessionID := strings.TrimSpace(firstNonEmpty(req.SessionID, req.SessionIDSnake))
	parsed := parseACPElicitationForm(req.Message, req.RequestedSchema)

	interactionID := DeterministicInteractionID(d.opts.AgentType, sessionID, serverRequestIDFromContext(ctx))
	ch := make(chan InteractionResponse, 1)

	// Never auto-answer elicitation/create under any permission or tool-approval mode.
	d.mu.Lock()
	cur := d.sessions[sessionID]
	if cur == nil || (cur.cancelledTurnID != "" && cur.cancelledTurnID == cur.turnID) || (!cur.activeTurn && cur.turnID != "") {
		d.mu.Unlock()
		return map[string]any{"action": "cancel"}, nil
	}
	pendingReq := &acpPendingReq{
		sessionID: sessionID,
		kind:      acpPendingElicitation,
		elicit:    parsed,
		ch:        ch,
	}
	if prev := d.pending[interactionID]; prev != nil {
		prev.replaced = true
		close(prev.ch)
	}
	d.pending[interactionID] = pendingReq
	cb := d.cb
	d.mu.Unlock()

	answered := false
	defer func() {
		d.mu.Lock()
		cur, stillPresent := d.pending[interactionID]
		replaced := pendingReq.replaced || (stillPresent && cur != pendingReq)
		if cur == pendingReq {
			delete(d.pending, interactionID)
		}
		resolveCB := d.cb.OnInteractionResolved
		detached := d.detached
		d.mu.Unlock()
		if !answered && !detached && !replaced && resolveCB != nil {
			resolveCB(SessionKey{AgentType: d.opts.AgentType, SessionID: sessionID}, interactionID)
		}
	}()

	title, summary := deriveElicitationTitleAndSummary(req.Message, parsed.questions)
	pendingItem := protocol.PendingInteraction{
		InteractionID: interactionID,
		AgentType:     d.opts.AgentType,
		SessionID:     sessionID,
		Kind:          "question",
		Title:         title,
		Summary:       summary,
		Questions:     parsed.questions,
		CreatedAt:     time.Now().Unix(),
	}
	if len(parsed.questions) == 0 {
		pendingItem.Options = []protocol.InteractionOption{
			{ID: "accept", Label: "Accept", Style: "primary"},
			{ID: "decline", Label: "Decline", Style: "danger"},
			{ID: "cancel", Label: "Cancel", Style: "secondary"},
		}
	}

	if cb.OnInteractionRequested != nil {
		cb.OnInteractionRequested(SessionKey{AgentType: d.opts.AgentType, SessionID: sessionID}, pendingItem)
	}
	signalServerRequestReady(ctx)

	select {
	case resp, ok := <-ch:
		if !ok {
			return map[string]any{"action": "cancel"}, nil
		}
		answered = true
		return encodeACPElicitationResponse(pendingReq.elicit, resp), nil
	case <-ctx.Done():
		return map[string]any{"action": "cancel"}, nil
	}
}

type classifiedElicitProp struct {
	key             string
	prop            acpElicitProperty
	kind            acpElicitFieldKind
	options         []protocol.InteractionOption
	fullBase        string
	strippedBase    string
	hasSelectMarker bool
}

func parseACPElicitationForm(message string, schema *acpElicitationSchema) *acpParsedElicitation {
	if schema == nil || len(schema.Properties) == 0 {
		return &acpParsedElicitation{}
	}

	orderedKeys := orderedElicitationKeys(schema)
	requiredSet := make(map[string]bool, len(schema.Required))
	for _, r := range schema.Required {
		requiredSet[r] = true
	}

	classified := make(map[string]classifiedElicitProp, len(orderedKeys))
	var selectProps []classifiedElicitProp
	for _, k := range orderedKeys {
		prop := schema.Properties[k]
		kind, opts := classifyElicitProperty(prop)
		tokens := splitKeyTokens(k)
		fullBase, strippedBase, hasSelMarker := extractSelectKeyBases(tokens)
		cp := classifiedElicitProp{
			key:             k,
			prop:            prop,
			kind:            kind,
			options:         opts,
			fullBase:        fullBase,
			strippedBase:    strippedBase,
			hasSelectMarker: hasSelMarker,
		}
		classified[k] = cp
		if kind == acpElicitFieldSingleSelect || kind == acpElicitFieldMultiSelect {
			selectProps = append(selectProps, cp)
		}
	}

	// Fold paired select + write-in/other free-text fields into a single InteractionQuestion.
	pairedWriteIn := make(map[string]string) // selectKey -> writeInKey
	consumedWriteIn := make(map[string]bool)
	for _, k := range orderedKeys {
		cp := classified[k]
		if cp.kind != acpElicitFieldFreeText {
			continue
		}
		wBase, isStrict, isWeak := extractWriteInKeyBase(splitKeyTokens(k))
		if !isStrict && !isWeak {
			continue
		}

		matchedSelectKey := ""
		if wBase != "" {
			var matches []string
			for _, sp := range selectProps {
				if _, already := pairedWriteIn[sp.key]; already {
					continue
				}
				if isStrict && (sp.fullBase == wBase || (sp.hasSelectMarker && sp.strippedBase == wBase)) {
					matches = append(matches, sp.key)
				} else if isWeak && sp.hasSelectMarker && sp.strippedBase == wBase {
					matches = append(matches, sp.key)
				}
			}
			if len(matches) == 1 {
				matchedSelectKey = matches[0]
			}
		} else if isStrict && len(selectProps) == 1 {
			if _, already := pairedWriteIn[selectProps[0].key]; !already {
				matchedSelectKey = selectProps[0].key
			}
		}

		if matchedSelectKey != "" {
			pairedWriteIn[matchedSelectKey] = k
			consumedWriteIn[k] = true
		}
	}

	remainingCount := 0
	for _, k := range orderedKeys {
		if !consumedWriteIn[k] {
			remainingCount++
		}
	}
	singleQuestion := remainingCount == 1

	questions := make([]protocol.InteractionQuestion, 0, remainingCount)
	fields := make([]acpElicitField, 0, remainingCount)

	for _, k := range orderedKeys {
		if consumedWriteIn[k] {
			continue
		}
		cp := classified[k]
		header, prompt := buildElicitQuestionHeaderPrompt(k, cp.prop.Title, cp.prop.Description, message, singleQuestion)

		opts := cp.options
		if opts == nil {
			opts = []protocol.InteractionOption{}
		}
		validOpts := make(map[string]struct{}, len(opts))
		for _, o := range opts {
			validOpts[o.ID] = struct{}{}
		}

		q := protocol.InteractionQuestion{
			ID:      k,
			Header:  header,
			Prompt:  prompt,
			Options: opts,
		}
		f := acpElicitField{
			questionID:   k,
			kind:         cp.kind,
			validOptions: validOpts,
		}

		switch cp.kind {
		case acpElicitFieldSingleSelect:
			f.selectKey = k
			f.selectRequired = requiredSet[k]
			if wKey, ok := pairedWriteIn[k]; ok {
				q.AllowCustomText = true
				f.writeInKey = wKey
				f.writeInRequired = requiredSet[wKey]
				f.otherSentinel = findOtherSentinelOption(opts)
			}
		case acpElicitFieldMultiSelect:
			q.MultiSelect = true
			f.selectKey = k
			f.selectRequired = requiredSet[k]
			if wKey, ok := pairedWriteIn[k]; ok {
				q.AllowCustomText = true
				f.writeInKey = wKey
				f.writeInRequired = requiredSet[wKey]
				f.otherSentinel = findOtherSentinelOption(opts)
			}
		case acpElicitFieldBoolean:
			f.selectKey = k
			f.selectRequired = requiredSet[k]
		case acpElicitFieldStringArray:
			q.AllowCustomText = true
			f.selectKey = k
			f.selectRequired = requiredSet[k]
		default: // FreeText, Integer, Number
			q.AllowCustomText = true
			f.writeInKey = k
			f.writeInRequired = requiredSet[k]
		}

		questions = append(questions, q)
		fields = append(fields, f)
	}

	return &acpParsedElicitation{
		questions: questions,
		fields:    fields,
	}
}

func encodeACPElicitationResponse(parsed *acpParsedElicitation, resp InteractionResponse) map[string]any {
	switch strings.ToLower(strings.TrimSpace(resp.Decision)) {
	case "cancel", "cancelled", "canceled":
		return map[string]any{"action": "cancel"}
	case "decline", "declined", "reject", "rejected":
		return map[string]any{"action": "decline"}
	}

	content := make(map[string]any)
	if parsed != nil {
		for _, f := range parsed.fields {
			customText := strings.TrimSpace(resp.CustomTexts[f.questionID])
			switch f.kind {
			case acpElicitFieldSingleSelect:
				validVals := filterValidSelectValues(resp.Answers[f.questionID], f.validOptions)
				if len(validVals) > 0 {
					content[f.selectKey] = validVals[0]
				} else if customText != "" && f.writeInKey == "" {
					if _, ok := f.validOptions[customText]; ok {
						content[f.selectKey] = customText
					}
				} else if customText != "" && f.selectRequired && f.otherSentinel != "" {
					content[f.selectKey] = f.otherSentinel
				}
				if f.writeInKey != "" && customText != "" {
					content[f.writeInKey] = customText
				}

			case acpElicitFieldMultiSelect:
				validVals := filterValidSelectValues(resp.Answers[f.questionID], f.validOptions)
				if len(validVals) > 0 {
					content[f.selectKey] = validVals
				} else if customText != "" && f.selectRequired && f.otherSentinel != "" {
					content[f.selectKey] = []string{f.otherSentinel}
				} else if f.selectRequired {
					content[f.selectKey] = []string{}
				}
				if f.writeInKey != "" && customText != "" {
					content[f.writeInKey] = customText
				}

			case acpElicitFieldFreeText:
				val := customText
				if val == "" {
					if raw := filterValidSelectValues(resp.Answers[f.questionID], nil); len(raw) > 0 {
						val = strings.Join(raw, ", ")
					}
				}
				if val != "" {
					content[f.writeInKey] = val
				}

			case acpElicitFieldBoolean:
				raw := ""
				if ans := filterValidSelectValues(resp.Answers[f.questionID], nil); len(ans) > 0 {
					raw = strings.ToLower(ans[0])
				} else if customText != "" {
					raw = strings.ToLower(customText)
				}
				switch raw {
				case "true", "yes", "1":
					content[f.selectKey] = true
				case "false", "no", "0":
					content[f.selectKey] = false
				}

			case acpElicitFieldInteger:
				raw := customText
				if raw == "" {
					if ans := filterValidSelectValues(resp.Answers[f.questionID], nil); len(ans) > 0 {
						raw = ans[0]
					}
				}
				if raw != "" {
					if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
						content[f.writeInKey] = n
					}
				}

			case acpElicitFieldNumber:
				raw := customText
				if raw == "" {
					if ans := filterValidSelectValues(resp.Answers[f.questionID], nil); len(ans) > 0 {
						raw = ans[0]
					}
				}
				if raw != "" {
					if n, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) {
						content[f.writeInKey] = n
					}
				}

			case acpElicitFieldStringArray:
				if ans := filterValidSelectValues(resp.Answers[f.questionID], nil); len(ans) > 0 {
					content[f.selectKey] = ans
				} else if customText != "" {
					content[f.selectKey] = []string{customText}
				} else if f.selectRequired {
					content[f.selectKey] = []string{}
				}
			}
		}
	}

	return map[string]any{
		"action":  "accept",
		"content": content,
	}
}

func classifyElicitProperty(prop acpElicitProperty) (acpElicitFieldKind, []protocol.InteractionOption) {
	switch strings.ToLower(strings.TrimSpace(prop.Type)) {
	case "array":
		if prop.Items != nil {
			if opts := extractElicitOptions(prop.Items.OneOf, prop.Items.AnyOf, prop.Items.Enum, prop.Items.EnumNames); len(opts) > 0 {
				return acpElicitFieldMultiSelect, opts
			}
		}
		return acpElicitFieldStringArray, []protocol.InteractionOption{}
	case "boolean":
		return acpElicitFieldBoolean, []protocol.InteractionOption{
			{ID: "true", Label: "Yes"},
			{ID: "false", Label: "No"},
		}
	case "integer":
		return acpElicitFieldInteger, []protocol.InteractionOption{}
	case "number":
		return acpElicitFieldNumber, []protocol.InteractionOption{}
	default:
		if opts := extractElicitOptions(prop.OneOf, prop.AnyOf, prop.Enum, prop.EnumNames); len(opts) > 0 {
			return acpElicitFieldSingleSelect, opts
		}
		return acpElicitFieldFreeText, []protocol.InteractionOption{}
	}
}

func extractElicitOptions(oneOf, anyOf []acpElicitEnumOption, enum, enumNames []string) []protocol.InteractionOption {
	titled := oneOf
	if len(titled) == 0 {
		titled = anyOf
	}
	if len(titled) > 0 {
		opts := make([]protocol.InteractionOption, 0, len(titled))
		seen := make(map[string]struct{}, len(titled))
		for _, o := range titled {
			if o.Const == "" {
				continue
			}
			if _, dup := seen[o.Const]; dup {
				continue
			}
			seen[o.Const] = struct{}{}
			label := strings.TrimSpace(o.Title)
			if label == "" {
				label = o.Const
			}
			opts = append(opts, protocol.InteractionOption{
				ID:          o.Const,
				Label:       label,
				Description: strings.TrimSpace(o.Description),
			})
		}
		return opts
	}
	if len(enum) > 0 {
		opts := make([]protocol.InteractionOption, 0, len(enum))
		seen := make(map[string]struct{}, len(enum))
		for i, val := range enum {
			if val == "" {
				continue
			}
			if _, dup := seen[val]; dup {
				continue
			}
			seen[val] = struct{}{}
			label := val
			if i < len(enumNames) {
				if name := strings.TrimSpace(enumNames[i]); name != "" {
					label = name
				}
			}
			opts = append(opts, protocol.InteractionOption{
				ID:    val,
				Label: label,
			})
		}
		return opts
	}
	return []protocol.InteractionOption{}
}

func orderedElicitationKeys(schema *acpElicitationSchema) []string {
	if schema == nil || len(schema.Properties) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(schema.Properties))
	ordered := make([]string, 0, len(schema.Properties))
	for _, k := range schema.PropertyOrdering {
		if _, exists := schema.Properties[k]; !exists {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		ordered = append(ordered, k)
	}
	var remaining []string
	for k := range schema.Properties {
		if _, already := seen[k]; !already {
			remaining = append(remaining, k)
		}
	}
	sort.Slice(remaining, func(i, j int) bool {
		return compareNaturalKeys(remaining[i], remaining[j]) < 0
	})
	return append(ordered, remaining...)
}

func compareNaturalKeys(a, b string) int {
	ia, ib := 0, 0
	for ia < len(a) && ib < len(b) {
		da := a[ia] >= '0' && a[ia] <= '9'
		db := b[ib] >= '0' && b[ib] <= '9'
		if da && db {
			ea := ia
			for ea < len(a) && a[ea] >= '0' && a[ea] <= '9' {
				ea++
			}
			eb := ib
			for eb < len(b) && b[eb] >= '0' && b[eb] <= '9' {
				eb++
			}
			na := strings.TrimLeft(a[ia:ea], "0")
			nb := strings.TrimLeft(b[ib:eb], "0")
			if len(na) != len(nb) {
				if len(na) < len(nb) {
					return -1
				}
				return 1
			}
			if na != nb {
				if na < nb {
					return -1
				}
				return 1
			}
			ia, ib = ea, eb
			continue
		}
		if a[ia] != b[ib] {
			if a[ia] < b[ib] {
				return -1
			}
			return 1
		}
		ia++
		ib++
	}
	if len(a)-ia != len(b)-ib {
		if len(a)-ia < len(b)-ib {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

func splitKeyTokens(key string) []string {
	var tokens []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			tokens = append(tokens, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	runes := []rune(key)
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if len(cur) > 0 {
			prev := cur[len(cur)-1]
			prevDigit := unicode.IsDigit(prev)
			curDigit := unicode.IsDigit(r)
			if prevDigit != curDigit {
				flush()
			} else if unicode.IsLower(prev) && unicode.IsUpper(r) {
				flush()
			} else if unicode.IsUpper(prev) && unicode.IsUpper(r) && i+1 < len(runes) && unicode.IsLower(runes[i+1]) {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return tokens
}

func isSelectKeyMarker(tok string) bool {
	switch tok {
	case "select", "selected", "selection", "choice", "choices", "option", "options", "answer", "answers":
		return true
	default:
		return false
	}
}

func extractSelectKeyBases(tokens []string) (fullBase, strippedBase string, hasMarker bool) {
	fullBase = strings.Join(tokens, "_")
	if len(tokens) == 0 {
		return "", "", false
	}
	end := len(tokens)
	for end > 0 && isSelectKeyMarker(tokens[end-1]) {
		end--
	}
	if end < len(tokens) {
		return fullBase, strings.Join(tokens[:end], "_"), true
	}
	start := 0
	for start < len(tokens) && isSelectKeyMarker(tokens[start]) {
		start++
	}
	if start > 0 {
		return fullBase, strings.Join(tokens[start:], "_"), true
	}
	return fullBase, "", false
}

func extractWriteInKeyBase(tokens []string) (base string, isStrict bool, isWeak bool) {
	n := len(tokens)
	if n == 0 {
		return "", false, false
	}
	if n >= 3 && tokens[n-3] == "write" && tokens[n-2] == "in" && (tokens[n-1] == "text" || tokens[n-1] == "answer" || tokens[n-1] == "input") {
		return strings.Join(tokens[:n-3], "_"), true, false
	}
	if n >= 2 {
		t1, t2 := tokens[n-2], tokens[n-1]
		if (t1 == "write" && t2 == "in") ||
			(t1 == "free" && (t2 == "text" || t2 == "form")) ||
			((t1 == "other" || t1 == "custom") && (t2 == "text" || t2 == "answer" || t2 == "input" || t2 == "option" || t2 == "value" || t2 == "response")) {
			return strings.Join(tokens[:n-2], "_"), true, false
		}
	}
	switch tokens[n-1] {
	case "writein", "other", "custom", "freetext", "freeform":
		return strings.Join(tokens[:n-1], "_"), true, false
	}
	if n >= 2 {
		t1, t2 := tokens[0], tokens[1]
		if (t1 == "write" && t2 == "in") ||
			(t1 == "free" && (t2 == "text" || t2 == "form")) ||
			((t1 == "other" || t1 == "custom") && (t2 == "text" || t2 == "answer" || t2 == "input")) {
			return strings.Join(tokens[2:], "_"), true, false
		}
	}
	switch tokens[0] {
	case "writein", "other", "custom", "freetext", "freeform":
		return strings.Join(tokens[1:], "_"), true, false
	}
	if tokens[n-1] == "text" || tokens[n-1] == "input" {
		return strings.Join(tokens[:n-1], "_"), false, true
	}
	return "", false, false
}

func findOtherSentinelOption(opts []protocol.InteractionOption) string {
	for _, o := range opts {
		switch strings.ToLower(strings.TrimSpace(o.ID)) {
		case "__other__", "other", "__custom__", "custom", "__write_in__", "write_in", "writein":
			return o.ID
		}
	}
	return ""
}

func buildElicitQuestionHeaderPrompt(key, title, desc, fallbackMsg string, singleQuestion bool) (string, string) {
	title = strings.TrimSpace(title)
	desc = strings.TrimSpace(desc)
	if title != "" && desc != "" && title != desc {
		if len([]rune(title)) <= 48 && !strings.HasSuffix(title, "?") && !strings.HasSuffix(title, "？") {
			return title, desc
		}
		return "", title + " — " + desc
	}
	if title != "" {
		return "", title
	}
	if desc != "" {
		return "", desc
	}
	if singleQuestion {
		if msg := strings.TrimSpace(fallbackMsg); msg != "" {
			return "", msg
		}
	}
	return "", key
}

func deriveElicitationTitleAndSummary(message string, questions []protocol.InteractionQuestion) (string, string) {
	summary := strings.TrimSpace(message)
	title := ""
	if summary != "" {
		for _, line := range strings.Split(summary, "\n") {
			if l := strings.TrimSpace(line); l != "" {
				title = truncateRunes(l, 140)
				break
			}
		}
	}
	if title == "" {
		if len(questions) > 0 && strings.TrimSpace(questions[0].Header) != "" {
			title = truncateRunes(questions[0].Header, 140)
		} else {
			title = "Agent question"
		}
	}
	if summary == "" && len(questions) > 0 {
		summary = strings.TrimSpace(questions[0].Prompt)
	}
	return title, summary
}

func filterValidSelectValues(vals []string, valid map[string]struct{}) []string {
	if len(vals) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(vals))
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		chosen := v
		if len(valid) > 0 {
			if _, ok := valid[chosen]; !ok {
				trimmed := strings.TrimSpace(v)
				if _, okTrim := valid[trimmed]; okTrim {
					chosen = trimmed
				} else {
					continue
				}
			}
		} else {
			chosen = strings.TrimSpace(v)
			if chosen == "" {
				continue
			}
		}
		if _, dup := seen[chosen]; dup {
			continue
		}
		seen[chosen] = struct{}{}
		out = append(out, chosen)
	}
	return out
}
