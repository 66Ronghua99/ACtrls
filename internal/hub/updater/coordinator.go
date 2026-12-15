package updater

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/66Ronghua99/Hydra/internal/crypto"
	"github.com/66Ronghua99/Hydra/internal/hub/relay"
	"github.com/66Ronghua99/Hydra/internal/hub/store"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	selfupdater "github.com/66Ronghua99/Hydra/internal/updater"
	"github.com/66Ronghua99/Hydra/internal/version"
	"github.com/google/uuid"
)

const (
	MaxClockSkew      = 60 * time.Second
	NonceTTL          = 2 * time.Minute
	MaxNonceEntries   = 10000
	MaxFleetMachines  = 512
	PerMachineTimeout = 6 * time.Minute
	HubApplyTimeout   = 6 * time.Minute
	HubRestartHold    = 35 * time.Second
)

type nonceEntry struct {
	key      string
	issuedAt int64
}

// OwnerPubKeyStore provides read-only access to the Hub Owner's Ed25519 public key.
type OwnerPubKeyStore interface {
	GetOwner() (*store.OwnerAuth, error)
}

// OwnerWriteVerifier independently verifies Owner Ed25519 SignedWriteEnvelopes on Hub
// using OwnerPubKey from hub.db (read-only) and a bounded in-memory replay nonce cache.
type OwnerWriteVerifier struct {
	store     OwnerPubKeyStore
	maxNonces int

	mu     sync.Mutex
	nonces map[string]int64
}

// NewOwnerWriteVerifier constructs an in-memory Hub OwnerWriteVerifier.
func NewOwnerWriteVerifier(st OwnerPubKeyStore) *OwnerWriteVerifier {
	return &OwnerWriteVerifier{
		store:     st,
		maxNonces: MaxNonceEntries,
		nonces:    make(map[string]int64),
	}
}

func (v *OwnerWriteVerifier) loadOwnerPubKey() (ed25519.PublicKey, *protocol.RPCError) {
	if v == nil || v.store == nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "owner store not configured"}
	}
	owner, err := v.store.GetOwner()
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "failed to read owner public key"}
	}
	if owner == nil || strings.TrimSpace(owner.OwnerPubKey) == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrUnauthorized, Message: "hub owner not initialized"}
	}
	pub, err := crypto.DecodePublicKey(owner.OwnerPubKey)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "invalid owner public key"}
	}
	return pub, nil
}

func verifyEnvelopeStateless(
	pub ed25519.PublicKey,
	env protocol.SignedWriteEnvelope,
	expectedMachineID string,
	expectedAction string,
	now time.Time,
) *protocol.RPCError {
	if env.MachineID != expectedMachineID {
		return &protocol.RPCError{Code: protocol.ErrInvalidSignature, Message: "machine_id mismatch"}
	}
	if env.Action != expectedAction {
		return &protocol.RPCError{Code: protocol.ErrInvalidSignature, Message: "action mismatch"}
	}
	if strings.TrimSpace(env.OwnerSig) == "" {
		return &protocol.RPCError{Code: protocol.ErrInvalidSignature, Message: "missing owner signature"}
	}
	if env.IssuedAt == 0 {
		return &protocol.RPCError{Code: protocol.ErrClockSkew, Message: "missing signed command timestamp"}
	}
	skew := now.Sub(time.Unix(env.IssuedAt, 0))
	if skew < -MaxClockSkew || skew > MaxClockSkew {
		return &protocol.RPCError{Code: protocol.ErrClockSkew, Message: "signed command timestamp outside 60s window"}
	}
	canon, err := protocol.CanonicalWriteBytes(env)
	if err != nil {
		return &protocol.RPCError{Code: protocol.ErrInvalidSignature, Message: err.Error()}
	}
	if !crypto.VerifyBytes(pub, canon, env.OwnerSig) {
		return &protocol.RPCError{Code: protocol.ErrInvalidSignature, Message: "owner signature verification failed"}
	}
	return nil
}

// Verify checks a single SignedWriteEnvelope (signature, clock skew, expected machine/action,
// and replay protection) and records its nonce on success.
func (v *OwnerWriteVerifier) Verify(
	env protocol.SignedWriteEnvelope,
	expectedMachineID string,
	expectedAction string,
	now time.Time,
) *protocol.RPCError {
	pub, rpcErr := v.loadOwnerPubKey()
	if rpcErr != nil {
		return rpcErr
	}
	if rpcErr := verifyEnvelopeStateless(pub, env, expectedMachineID, expectedAction, now); rpcErr != nil {
		return rpcErr
	}
	entry := nonceEntry{
		key:      expectedMachineID + ":" + env.Nonce,
		issuedAt: env.IssuedAt,
	}
	return v.commitNonces([]nonceEntry{entry}, now)
}

func (v *OwnerWriteVerifier) checkReplay(entries []nonceEntry, now time.Time) *protocol.RPCError {
	nowUnix := now.Unix()
	v.mu.Lock()
	defer v.mu.Unlock()
	v.pruneLocked(nowUnix)
	for _, e := range entries {
		if _, exists := v.nonces[e.key]; exists {
			return &protocol.RPCError{Code: protocol.ErrReplayNonce, Message: "replayed command nonce"}
		}
	}
	if len(v.nonces)+len(entries) > v.maxNonces {
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: "replay protection cache saturated"}
	}
	return nil
}

func (v *OwnerWriteVerifier) commitNonces(entries []nonceEntry, now time.Time) *protocol.RPCError {
	nowUnix := now.Unix()
	v.mu.Lock()
	defer v.mu.Unlock()
	v.pruneLocked(nowUnix)
	for _, e := range entries {
		if _, exists := v.nonces[e.key]; exists {
			return &protocol.RPCError{Code: protocol.ErrReplayNonce, Message: "replayed command nonce"}
		}
	}
	if len(v.nonces)+len(entries) > v.maxNonces {
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: "replay protection cache saturated"}
	}
	for _, e := range entries {
		expUnix := nowUnix + int64(NonceTTL.Seconds())
		if issuedExp := e.issuedAt + int64(MaxClockSkew.Seconds()) + 5; issuedExp > expUnix {
			expUnix = issuedExp
		}
		v.nonces[e.key] = expUnix
	}
	return nil
}

func (v *OwnerWriteVerifier) pruneLocked(nowUnix int64) {
	for k, expUnix := range v.nonces {
		if nowUnix > expUnix {
			delete(v.nonces, k)
		}
	}
}

// CoordinatorOptions configures the in-memory fleet rollout Coordinator.
type CoordinatorOptions struct {
	Repo                    string
	Store                   Store
	Router                  MachineRouter
	HubUpdater              HubApplier
	AllowedAssetURLPrefixes []string
	PerMachineTimeout       time.Duration
	HubRestartHold          time.Duration // 0 uses HubRestartHold default; < 0 disables post-apply hold
	CurrentVersion          func() version.Info
	Now                     func() time.Time
}

// Coordinator orchestrates in-memory Agent-first -> Hub-last fleet rollouts with
// independent Owner Ed25519 verification and single-flight concurrency protection.
type Coordinator struct {
	store                 Store
	router                MachineRouter
	hubUpdater            HubApplier
	verifier              *OwnerWriteVerifier
	allowedAssetPrefixes  []string
	allowInsecureTestHTTP bool
	perMachineTimeout     time.Duration
	hubRestartHold        time.Duration
	currentVersion        func() version.Info
	now                   func() time.Time

	broadcastMu      sync.Mutex
	mu               sync.Mutex
	running          bool
	restartHoldUntil time.Time
	current          *protocol.FleetUpdateSnapshot
}

// NewCoordinator constructs an in-memory Coordinator.
func NewCoordinator(opts CoordinatorOptions) *Coordinator {
	repo := strings.TrimSpace(opts.Repo)
	if repo == "" {
		repo = selfupdater.DefaultRepo
	}

	var prefixes []string
	allowInsecureHTTP := false
	if len(opts.AllowedAssetURLPrefixes) > 0 {
		for _, p := range opts.AllowedAssetURLPrefixes {
			trimmed := strings.TrimSpace(p)
			if trimmed == "" {
				continue
			}
			prefixes = append(prefixes, trimmed)
			if strings.HasPrefix(strings.ToLower(trimmed), "http://") {
				allowInsecureHTTP = true
			}
		}
	} else if isValidRepoSlug(repo) {
		prefixes = []string{fmt.Sprintf("https://github.com/%s/releases/download/", repo)}
	}

	perMachineTimeout := opts.PerMachineTimeout
	if perMachineTimeout <= 0 {
		perMachineTimeout = PerMachineTimeout
	}

	restartHold := opts.HubRestartHold
	if restartHold == 0 {
		restartHold = HubRestartHold
	} else if restartHold < 0 {
		restartHold = 0
	}

	curVerFn := opts.CurrentVersion
	if curVerFn == nil {
		curVerFn = version.Current
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	return &Coordinator{
		store:                 opts.Store,
		router:                opts.Router,
		hubUpdater:            opts.HubUpdater,
		verifier:              NewOwnerWriteVerifier(opts.Store),
		allowedAssetPrefixes:  prefixes,
		allowInsecureTestHTTP: allowInsecureHTTP,
		perMachineTimeout:     perMachineTimeout,
		hubRestartHold:        restartHold,
		currentVersion:        curVerFn,
		now:                   nowFn,
	}
}

// Verifier returns the Coordinator's replay-protected OwnerWriteVerifier so sibling
// Hub handlers can share a single Ed25519 replay cache.
func (c *Coordinator) Verifier() *OwnerWriteVerifier {
	if c == nil {
		return nil
	}
	return c.verifier
}

type preparedMachineCmd struct {
	machineID      string
	name           string
	prevVersion    string
	signedEnvBytes json.RawMessage
}

type preparedRollout struct {
	continueOnAgentError bool
	hubPayload           *protocol.SelfUpdateRequest
	machines             []preparedMachineCmd
}

// StartRollout validates and verifies a fleet update request synchronously, acquires the
// single-flight rollout lock, and starts the detached Agent-first -> Hub-last execution goroutine.
func (c *Coordinator) StartRollout(req protocol.FleetUpdateRequest) (*protocol.FleetUpdateSnapshot, *protocol.RPCError) {
	channel := strings.TrimSpace(req.Channel)
	if channel != "release" && channel != "dev" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "channel must be release or dev"}
	}
	targetVersion := strings.TrimSpace(req.Version)
	if targetVersion == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "version is required"}
	}
	targetCommit := strings.TrimSpace(req.Commit)

	if req.HubCommand == nil && len(req.MachineCommands) == 0 {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "at least one target (hub_command or machine_commands) is required"}
	}
	if len(req.MachineCommands) > MaxFleetMachines {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("too many machine_commands (max %d)", MaxFleetMachines)}
	}
	if req.HubCommand != nil && c.hubUpdater == nil {
		return nil, &protocol.RPCError{Code: protocol.ErrUpdateNotSupported, Message: "hub self-updater is not configured"}
	}
	if len(req.MachineCommands) > 0 && c.router == nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: "machine relay router is not configured"}
	}

	now := c.now()
	ownerPub, rpcErr := c.verifier.loadOwnerPubKey()
	if rpcErr != nil {
		return nil, rpcErr
	}

	nonceEntries := make([]nonceEntry, 0, len(req.MachineCommands)+1)
	seenNonces := make(map[string]struct{}, len(req.MachineCommands)+1)

	// 1. Independently verify Hub command Ed25519 signature + payload BEFORE touching any agent.
	var hubPayload *protocol.SelfUpdateRequest
	if req.HubCommand != nil {
		if rpcErr := verifyEnvelopeStateless(ownerPub, *req.HubCommand, "hub", protocol.ActionHubSelfUpdate, now); rpcErr != nil {
			return nil, rpcErr
		}
		parsed, err := c.validateSelfUpdatePayload(req.HubCommand.Payload, channel, targetVersion, targetCommit)
		if err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid hub_command payload: " + err.Error()}
		}
		hubPayload = parsed
		nk := "hub:" + req.HubCommand.Nonce
		seenNonces[nk] = struct{}{}
		nonceEntries = append(nonceEntries, nonceEntry{key: nk, issuedAt: req.HubCommand.IssuedAt})
	}

	// 2. Validate and verify all machine_commands up front before dispatching any RPC.
	seenMachines := make(map[string]struct{}, len(req.MachineCommands))
	preparedMachines := make([]preparedMachineCmd, 0, len(req.MachineCommands))
	for _, mc := range req.MachineCommands {
		mid := strings.TrimSpace(mc.MachineID)
		if mid == "" || mid == "hub" {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid machine_id in machine_commands"}
		}
		if _, dup := seenMachines[mid]; dup {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("duplicate machine_id %q in machine_commands", mid)}
		}
		seenMachines[mid] = struct{}{}

		if mc.Command.Action != protocol.ActionSelfUpdate {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("machine %q command action must be %q", mid, protocol.ActionSelfUpdate)}
		}
		if mc.Command.MachineID != mid {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("machine_id mismatch for %q", mid)}
		}
		if rpcErr := verifyEnvelopeStateless(ownerPub, mc.Command, mid, protocol.ActionSelfUpdate, now); rpcErr != nil {
			return nil, rpcErr
		}
		if _, err := c.validateSelfUpdatePayload(mc.Command.Payload, channel, targetVersion, targetCommit); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("invalid machine %q payload: %v", mid, err)}
		}
		nk := mid + ":" + mc.Command.Nonce
		if _, dupNonce := seenNonces[nk]; dupNonce {
			return nil, &protocol.RPCError{Code: protocol.ErrReplayNonce, Message: "duplicate command nonce in batch"}
		}
		seenNonces[nk] = struct{}{}
		nonceEntries = append(nonceEntries, nonceEntry{key: nk, issuedAt: mc.Command.IssuedAt})

		signedBytes, err := marshalNoEscape(mc.Command)
		if err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: fmt.Sprintf("marshal signed envelope for %q: %v", mid, err)}
		}
		preparedMachines = append(preparedMachines, preparedMachineCmd{
			machineID:      mid,
			name:           mid,
			signedEnvBytes: signedBytes,
		})
	}

	// 3. Check replay nonces before single-flight lock so replayed commands always return 403.
	if rpcErr := c.verifier.checkReplay(nonceEntries, now); rpcErr != nil {
		return nil, rpcErr
	}

	// Enrich machine display names & current versions from in-memory metadata / store (read-only).
	c.enrichMachineLabels(preparedMachines)

	nowUnix := now.Unix()
	initial := &protocol.FleetUpdateSnapshot{
		RolloutID:            "rollout_" + uuid.NewString()[:12],
		Channel:              channel,
		Version:              targetVersion,
		Commit:               targetCommit,
		Status:               "running",
		ContinueOnAgentError: req.ContinueOnAgentError,
		StartedAt:            nowUnix,
		UpdatedAt:            nowUnix,
		Machines:             make([]protocol.FleetNodeProgress, len(preparedMachines)),
	}
	if hubPayload != nil {
		initial.Hub = &protocol.FleetNodeProgress{
			Role:            "hub",
			Name:            "Hub",
			Status:          "pending",
			PreviousVersion: c.currentVersion().Version,
			TargetVersion:   targetVersion,
			UpdatedAt:       nowUnix,
		}
	}
	for i, pm := range preparedMachines {
		initial.Machines[i] = protocol.FleetNodeProgress{
			Role:            "agent",
			MachineID:       pm.machineID,
			Name:            pm.name,
			Status:          "pending",
			PreviousVersion: pm.prevVersion,
			TargetVersion:   targetVersion,
			UpdatedAt:       nowUnix,
		}
	}

	// 4. Acquire single-flight lock and atomically commit nonces.
	c.mu.Lock()
	if c.running || (!c.restartHoldUntil.IsZero() && now.Before(c.restartHoldUntil)) {
		c.mu.Unlock()
		return nil, &protocol.RPCError{Code: protocol.ErrUpdateInProgress, Message: "a fleet update rollout is already in progress"}
	}
	if rpcErr := c.verifier.commitNonces(nonceEntries, now); rpcErr != nil {
		c.mu.Unlock()
		return nil, rpcErr
	}
	c.running = true
	c.restartHoldUntil = time.Time{}
	c.current = initial
	snapCopy := cloneSnapshot(initial)
	c.mu.Unlock()

	plan := preparedRollout{
		continueOnAgentError: req.ContinueOnAgentError,
		hubPayload:           hubPayload,
		machines:             preparedMachines,
	}

	// Detached from HTTP request context so browser/client disconnect never aborts an active rollout.
	go c.executeRollout(plan)

	return snapCopy, nil
}

// Snapshot returns a deep copy of the active or most recent in-memory fleet rollout snapshot,
// reconciling any restarting agents that have already reconnected on the target version.
func (c *Coordinator) Snapshot() *protocol.FleetUpdateSnapshot {
	var runtimeMeta map[string]relay.MachineRuntimeMeta
	if c.router != nil {
		runtimeMeta = c.router.ListMachineRuntimeMeta()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reconcileMachinesFromMetaLocked(runtimeMeta)
	return cloneSnapshot(c.current)
}

// ActiveSnapshot returns a deep copy of the rollout snapshot only while a rollout is actively
// executing or awaiting imminent Hub restart; returns nil otherwise.
func (c *Coordinator) ActiveSnapshot() *protocol.FleetUpdateSnapshot {
	var runtimeMeta map[string]relay.MachineRuntimeMeta
	if c.router != nil {
		runtimeMeta = c.router.ListMachineRuntimeMeta()
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.current == nil {
		return nil
	}
	c.reconcileMachinesFromMetaLocked(runtimeMeta)
	if c.running || (!c.restartHoldUntil.IsZero() && now.Before(c.restartHoldUntil)) {
		return cloneSnapshot(c.current)
	}
	return nil
}

// OnMachineConnected transitions a restarting agent node in the current rollout
// snapshot to "completed" once the restarted agent reconnects reporting the target
// version/commit, and broadcasts the updated snapshot to WebSocket clients.
func (c *Coordinator) OnMachineConnected(meta relay.MachineRuntimeMeta) {
	if !meta.Online || strings.TrimSpace(meta.MachineID) == "" {
		return
	}
	c.broadcastMu.Lock()
	defer c.broadcastMu.Unlock()

	c.mu.Lock()
	if c.current == nil {
		c.mu.Unlock()
		return
	}
	changed := false
	ts := c.now().Unix()
	for i := range c.current.Machines {
		m := &c.current.Machines[i]
		if m.MachineID != meta.MachineID || m.Status != "restarting" {
			continue
		}
		targetVer := strings.TrimSpace(m.TargetVersion)
		if targetVer == "" {
			targetVer = strings.TrimSpace(c.current.Version)
		}
		if machineVersionMatchesTarget(meta.Version, meta.Commit, targetVer, c.current.Commit, c.current.Channel) {
			m.Status = "completed"
			m.Error = ""
			m.UpdatedAt = ts
			c.current.UpdatedAt = ts
			changed = true
		}
	}
	var snap *protocol.FleetUpdateSnapshot
	if changed {
		snap = cloneSnapshot(c.current)
	}
	c.mu.Unlock()

	if changed && c.router != nil && snap != nil {
		c.router.BroadcastEvent(protocol.EventFleetUpdateProgress, snap)
	}
}

func (c *Coordinator) reconcileMachinesFromMetaLocked(runtimeMeta map[string]relay.MachineRuntimeMeta) {
	if c.current == nil || len(runtimeMeta) == 0 {
		return
	}
	ts := c.now().Unix()
	for i := range c.current.Machines {
		m := &c.current.Machines[i]
		if m.Status != "restarting" || strings.TrimSpace(m.MachineID) == "" {
			continue
		}
		meta, ok := runtimeMeta[m.MachineID]
		if !ok || !meta.Online {
			continue
		}
		targetVer := strings.TrimSpace(m.TargetVersion)
		if targetVer == "" {
			targetVer = strings.TrimSpace(c.current.Version)
		}
		// Skip fallback promotion when re-installing the identical version so a
		// pre-restart connection is not prematurely marked completed before OnMachineConnected.
		if strings.TrimSpace(m.PreviousVersion) != "" &&
			normalizeVersionTag(m.PreviousVersion) == normalizeVersionTag(targetVer) {
			continue
		}
		if machineVersionMatchesTarget(meta.Version, meta.Commit, targetVer, c.current.Commit, c.current.Channel) {
			m.Status = "completed"
			m.Error = ""
			m.UpdatedAt = ts
			c.current.UpdatedAt = ts
		}
	}
}

func normalizeVersionTag(v string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(v)), "v")
}

func machineVersionMatchesTarget(actualVersion, actualCommit, targetVersion, targetCommit, targetChannel string) bool {
	if strings.TrimSpace(targetChannel) == "dev" && strings.TrimSpace(targetCommit) != "" {
		return commitsMatch(actualCommit, targetCommit)
	}
	av := normalizeVersionTag(actualVersion)
	tv := normalizeVersionTag(targetVersion)
	if av != "" && tv != "" && av == tv {
		if strings.TrimSpace(targetCommit) != "" && strings.TrimSpace(actualCommit) != "" {
			return commitsMatch(actualCommit, targetCommit)
		}
		return true
	}
	return false
}

func (c *Coordinator) enrichMachineLabels(items []preparedMachineCmd) {
	if len(items) == 0 {
		return
	}
	storeNames := make(map[string]string)
	if c.store != nil {
		if recs, err := c.store.ListMachines(); err == nil {
			for _, rec := range recs {
				storeNames[rec.ID] = rec.Name
			}
		}
	}
	var runtimeMeta map[string]relay.MachineRuntimeMeta
	if c.router != nil {
		runtimeMeta = c.router.ListMachineRuntimeMeta()
	}
	for i := range items {
		id := items[i].machineID
		if name, ok := storeNames[id]; ok && strings.TrimSpace(name) != "" {
			items[i].name = name
		}
		if meta, ok := runtimeMeta[id]; ok {
			if strings.TrimSpace(meta.Name) != "" {
				items[i].name = meta.Name
			}
			items[i].prevVersion = strings.TrimSpace(meta.Version)
		}
	}
}

func (c *Coordinator) executeRollout(plan preparedRollout) {
	// Broadcast initial pending state to all connected WebSocket clients.
	c.updateAndBroadcast(func() {})

	// Phase 1: Update all targeted agent-servers concurrently first.
	failedAgents := 0
	if len(plan.machines) > 0 {
		var failMu sync.Mutex
		var wg sync.WaitGroup
		for idx, pm := range plan.machines {
			wg.Add(1)
			go func(i int, target preparedMachineCmd) {
				defer wg.Done()

				c.updateAndBroadcast(func() {
					ts := c.now().Unix()
					c.current.Machines[i].Status = "downloading"
					c.current.Machines[i].UpdatedAt = ts
					c.current.UpdatedAt = ts
				})

				rpcCtx, cancel := context.WithTimeout(context.Background(), c.perMachineTimeout)
				frame, err := c.router.CallMachineRPC(rpcCtx, target.machineID, protocol.ActionSelfUpdate, target.signedEnvBytes)
				cancel()

				if err != nil {
					failMu.Lock()
					failedAgents++
					failMu.Unlock()
					c.updateAndBroadcast(func() {
						ts := c.now().Unix()
						c.current.Machines[i].Status = "failed"
						c.current.Machines[i].Error = err.Error()
						c.current.Machines[i].UpdatedAt = ts
						c.current.UpdatedAt = ts
					})
					return
				}
				if frame.Error != nil {
					failMu.Lock()
					failedAgents++
					failMu.Unlock()
					c.updateAndBroadcast(func() {
						ts := c.now().Unix()
						c.current.Machines[i].Status = "failed"
						c.current.Machines[i].Error = frame.Error.Error()
						c.current.Machines[i].UpdatedAt = ts
						c.current.UpdatedAt = ts
					})
					return
				}

				var resp protocol.SelfUpdateResponse
				if len(bytes.TrimSpace(frame.Payload)) > 0 {
					_ = json.Unmarshal(frame.Payload, &resp)
				}
				c.updateAndBroadcast(func() {
					ts := c.now().Unix()
					if strings.TrimSpace(resp.PreviousVersion) != "" {
						c.current.Machines[i].PreviousVersion = strings.TrimSpace(resp.PreviousVersion)
					}
					if strings.TrimSpace(resp.TargetVersion) != "" {
						c.current.Machines[i].TargetVersion = strings.TrimSpace(resp.TargetVersion)
					}
					c.current.Machines[i].Status = "restarting"
					c.current.Machines[i].Error = ""
					c.current.Machines[i].UpdatedAt = ts
					c.current.UpdatedAt = ts
				})
			}(idx, pm)
		}
		wg.Wait()
	}

	// Phase 2: Hub Last.
	if plan.hubPayload == nil {
		c.updateAndBroadcast(func() {
			ts := c.now().Unix()
			if failedAgents > 0 {
				c.current.Status = "failed"
			} else {
				c.current.Status = "completed"
			}
			c.current.UpdatedAt = ts
			c.running = false
		})
		return
	}

	if failedAgents > 0 && !plan.continueOnAgentError {
		c.updateAndBroadcast(func() {
			ts := c.now().Unix()
			if c.current.Hub != nil {
				c.current.Hub.Status = "skipped"
				c.current.Hub.Error = fmt.Sprintf("skipped because %d agent update(s) failed", failedAgents)
				c.current.Hub.UpdatedAt = ts
			}
			c.current.Status = "aborted"
			c.current.UpdatedAt = ts
			c.running = false
		})
		return
	}

	c.updateAndBroadcast(func() {
		ts := c.now().Unix()
		if c.current.Hub != nil {
			c.current.Hub.Status = "downloading"
			c.current.Hub.UpdatedAt = ts
		}
		c.current.UpdatedAt = ts
	})

	applyCtx, applyCancel := context.WithTimeout(context.Background(), HubApplyTimeout)
	res, err := c.hubUpdater.Apply(applyCtx, selfupdater.ApplyParams{
		Channel:  plan.hubPayload.Channel,
		Version:  plan.hubPayload.Version,
		Commit:   plan.hubPayload.Commit,
		AssetURL: plan.hubPayload.AssetURL,
		SHA256:   plan.hubPayload.SHA256,
	})
	applyCancel()
	if err != nil {
		c.updateAndBroadcast(func() {
			ts := c.now().Unix()
			if c.current.Hub != nil {
				c.current.Hub.Status = "failed"
				c.current.Hub.Error = err.Error()
				c.current.Hub.UpdatedAt = ts
			}
			c.current.Status = "failed"
			c.current.UpdatedAt = ts
			c.running = false
		})
		return
	}

	c.updateAndBroadcast(func() {
		now := c.now()
		ts := now.Unix()
		if c.current.Hub != nil {
			if res != nil {
				if strings.TrimSpace(res.PreviousVersion) != "" {
					c.current.Hub.PreviousVersion = strings.TrimSpace(res.PreviousVersion)
				}
				if strings.TrimSpace(res.TargetVersion) != "" {
					c.current.Hub.TargetVersion = strings.TrimSpace(res.TargetVersion)
				}
			}
			c.current.Hub.Status = "restarting"
			c.current.Hub.Error = ""
			c.current.Hub.UpdatedAt = ts
		}
		c.current.Status = "restarting_hub"
		c.current.UpdatedAt = ts
		c.running = false
		if c.hubRestartHold > 0 {
			c.restartHoldUntil = now.Add(c.hubRestartHold)
		}
	})
}

func (c *Coordinator) updateAndBroadcast(mutate func()) {
	c.broadcastMu.Lock()
	defer c.broadcastMu.Unlock()

	c.mu.Lock()
	if c.current != nil {
		mutate()
	}
	snap := cloneSnapshot(c.current)
	c.mu.Unlock()

	if c.router != nil && snap != nil {
		c.router.BroadcastEvent(protocol.EventFleetUpdateProgress, snap)
	}
}

func (c *Coordinator) validateSelfUpdatePayload(
	raw json.RawMessage,
	targetChannel string,
	targetVersion string,
	targetCommit string,
) (*protocol.SelfUpdateRequest, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, fmt.Errorf("empty payload")
	}
	var payload protocol.SelfUpdateRequest
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("decode payload: %w", err)
	}
	payload.Channel = strings.TrimSpace(payload.Channel)
	payload.Version = strings.TrimSpace(payload.Version)
	payload.Commit = strings.TrimSpace(payload.Commit)
	payload.AssetURL = strings.TrimSpace(payload.AssetURL)
	payload.SHA256 = strings.TrimSpace(payload.SHA256)

	if payload.Channel != targetChannel {
		return nil, fmt.Errorf("payload channel %q does not match rollout target %q", payload.Channel, targetChannel)
	}
	if payload.Version != targetVersion {
		return nil, fmt.Errorf("payload version %q does not match rollout target %q", payload.Version, targetVersion)
	}
	if targetCommit != "" && payload.Commit != targetCommit {
		return nil, fmt.Errorf("payload commit %q does not match rollout target %q", payload.Commit, targetCommit)
	}
	if err := c.validateAssetURL(payload.AssetURL); err != nil {
		return nil, fmt.Errorf("invalid asset_url: %w", err)
	}
	if err := validateSHA256Hex(payload.SHA256); err != nil {
		return nil, fmt.Errorf("invalid sha256: %w", err)
	}
	return &payload, nil
}

func (c *Coordinator) validateAssetURL(raw string) error {
	if raw == "" {
		return fmt.Errorf("asset_url is required")
	}
	if strings.ContainsAny(raw, "\r\n\x00") {
		return fmt.Errorf("asset_url contains control characters")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("parse url: %w", err)
	}
	if parsed.Host == "" || parsed.User != nil {
		return fmt.Errorf("asset_url must have a valid host without userinfo")
	}
	if parsed.Fragment != "" {
		return fmt.Errorf("asset_url must not contain a fragment")
	}
	if hasPathTraversalSegment(parsed.Path) || hasPathTraversalSegment(parsed.RawPath) {
		return fmt.Errorf("asset_url contains path traversal")
	}
	if !c.allowInsecureTestHTTP && !strings.EqualFold(parsed.Scheme, "https") {
		return fmt.Errorf("asset_url scheme %q must be https", parsed.Scheme)
	}
	if len(c.allowedAssetPrefixes) == 0 {
		return fmt.Errorf("no trusted asset_url prefixes configured")
	}
	for _, pref := range c.allowedAssetPrefixes {
		prefURL, err := url.Parse(pref)
		if err != nil || prefURL.Host == "" {
			continue
		}
		if !strings.EqualFold(parsed.Scheme, prefURL.Scheme) || !strings.EqualFold(parsed.Host, prefURL.Host) {
			continue
		}
		prefPath := prefURL.EscapedPath()
		targetPath := parsed.EscapedPath()
		cleanPref := strings.TrimSuffix(path.Clean(prefURL.Path), "/") + "/"
		cleanTarget := path.Clean(parsed.Path)
		if strings.HasPrefix(targetPath, prefPath) && len(targetPath) > len(prefPath) &&
			strings.HasPrefix(cleanTarget, cleanPref) && len(cleanTarget) > len(cleanPref) {
			return nil
		}
	}
	return fmt.Errorf("asset_url does not match any allowed prefix")
}

func validateSHA256Hex(raw string) error {
	if len(raw) != 64 {
		return fmt.Errorf("expected 64 hex characters, got %d", len(raw))
	}
	decoded, err := hex.DecodeString(raw)
	if err != nil || len(decoded) != sha256.Size {
		return fmt.Errorf("sha256 must be valid hex")
	}
	return nil
}

func cloneSnapshot(s *protocol.FleetUpdateSnapshot) *protocol.FleetUpdateSnapshot {
	if s == nil {
		return nil
	}
	cp := *s
	if s.Hub != nil {
		hubCopy := *s.Hub
		cp.Hub = &hubCopy
	}
	if s.Machines != nil {
		cp.Machines = make([]protocol.FleetNodeProgress, len(s.Machines))
		copy(cp.Machines, s.Machines)
	}
	return &cp
}

func marshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	b := buf.Bytes()
	if len(b) > 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	return b, nil
}
