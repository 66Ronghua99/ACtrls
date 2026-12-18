package guard

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/clidesc"
	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/fspolicy"
	"github.com/66Ronghua99/Hydra/internal/crypto"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

const (
	MaxClockSkew    = 60 * time.Second
	NonceTTL        = 2 * time.Minute
	MaxNonceEntries = 10000
)

type Guard struct {
	mu              sync.Mutex
	modeOpMu        sync.Mutex
	auditMu         sync.Mutex
	machineID       string
	ownerPub        ed25519.PublicKey
	mode            string
	onModeChange    func(mode string) error
	afterModeChange func(mode string)
	enabledCLIs     map[string]bool
	cliPolicies     map[string]config.CLIPolicy
	fsPolicy        *fspolicy.Policy
	nonces          map[string]int64
	maxNonces       int
	auditPath       string
}

func New(cfg *config.Config, auditPath string) (*Guard, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config must not be nil")
	}
	machineID := strings.TrimSpace(cfg.MachineID)
	if machineID == "" {
		return nil, fmt.Errorf("machine_id is required")
	}
	pub, err := crypto.DecodePublicKey(cfg.OwnerPubKey)
	if err != nil {
		return nil, fmt.Errorf("decode owner pubkey: %w", err)
	}
	mode := cfg.Mode
	if mode == "" {
		mode = config.ModeControl
	} else if mode != config.ModeControl && mode != config.ModeReadOnly {
		return nil, fmt.Errorf("invalid mode %q", cfg.Mode)
	}

	clis := make(map[string]bool, len(cfg.EnabledCLIs))
	for _, c := range cfg.EnabledCLIs {
		c = strings.TrimSpace(c)
		if c != "" {
			clis[c] = true
		}
	}

	policies := make(map[string]config.CLIPolicy, len(cfg.CLIPolicies))
	for k, v := range cfg.CLIPolicies {
		k = strings.TrimSpace(k)
		if k != "" {
			policies[k] = v
		}
	}

	homeDir, _ := os.UserHomeDir()
	var worktreeDir string
	if strings.TrimSpace(auditPath) != "" {
		worktreeDir = filepath.Join(filepath.Dir(auditPath), "worktrees")
	} else {
		worktreeDir = filepath.Join(config.DefaultConfigDir(), "worktrees")
	}
	policy := fspolicy.New(fspolicy.Options{
		AllowedRoots:    cfg.AllowedRoots,
		SecretDenyGlobs: cfg.SecretDenyGlobs,
		HomeDir:         homeDir,
		WorktreeDir:     worktreeDir,
	})

	return &Guard{
		machineID:   machineID,
		ownerPub:    pub,
		mode:        mode,
		enabledCLIs: clis,
		cliPolicies: policies,
		fsPolicy:    policy,
		nonces:      make(map[string]int64),
		maxNonces:   MaxNonceEntries,
		auditPath:   auditPath,
	}, nil
}

func (g *Guard) Mode() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.mode
}

// SetOnModeChange registers an optional persistence callback invoked by SetMode
// while updating the guard's mode so kill-switch changes persist across restarts.
func (g *Guard) SetOnModeChange(fn func(mode string) error) {
	g.mu.Lock()
	g.onModeChange = fn
	g.mu.Unlock()
}

// SetAfterModeChange registers an optional post-commit callback invoked
// synchronously by SetMode AFTER g.mode is updated and g.mu is released.
// Concurrent SetMode calls are serialized so post-commit notifications always
// execute in the exact order mode transitions were committed.
func (g *Guard) SetAfterModeChange(fn func(mode string)) {
	g.mu.Lock()
	g.afterModeChange = fn
	g.mu.Unlock()
}

func (g *Guard) SetMode(mode string) error {
	if mode != config.ModeControl && mode != config.ModeReadOnly {
		return fmt.Errorf("invalid mode %q", mode)
	}
	g.modeOpMu.Lock()
	defer g.modeOpMu.Unlock()

	g.mu.Lock()
	if g.onModeChange != nil {
		if err := g.onModeChange(mode); err != nil {
			g.mu.Unlock()
			g.RecordAudit("set_machine_mode", "failed", "mode="+mode)
			return fmt.Errorf("persist mode %q: %w", mode, err)
		}
	}
	g.mode = mode
	afterFn := g.afterModeChange
	g.mu.Unlock()
	g.RecordAudit("set_machine_mode", "ok", "mode="+mode)
	if afterFn != nil {
		afterFn(mode)
	}
	return nil
}

// FSPolicy returns the unified filesystem policy constructed for this Guard.
func (g *Guard) FSPolicy() *fspolicy.Policy {
	if g == nil {
		return nil
	}
	return g.fsPolicy
}

// AllowedRoots returns a defensive copy of the resolved workspace allowlist roots.
func (g *Guard) AllowedRoots() []string {
	if g == nil || g.fsPolicy == nil {
		return nil
	}
	return g.fsPolicy.AllowedRoots()
}

// AllowFullAccess reports whether the configured CLI policy explicitly permits
// full-access permission mode for agentType.
func (g *Guard) AllowFullAccess(agentType string) bool {
	p, ok := g.cliPolicies[agentType]
	return ok && p.AllowFullAccess
}

// ValidateModel verifies that model (when non-empty) satisfies the CLI's
// optional allowed_models allowlist in local config.yaml.
func (g *Guard) ValidateModel(agentType, model string) *protocol.RPCError {
	model = strings.TrimSpace(model)
	if model == "" {
		return nil
	}
	if strings.ContainsAny(model, "\x00\r\n") || len(model) > 256 {
		return &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid model identifier"}
	}
	p, ok := g.cliPolicies[agentType]
	if !ok || len(p.AllowedModels) == 0 {
		return nil
	}
	for _, allowed := range p.AllowedModels {
		if strings.TrimSpace(allowed) == model {
			return nil
		}
	}
	return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "model not in local allowed_models policy: " + model}
}

// ValidateAgentMode verifies that agentMode (when non-empty) is well-formed and does not
// bypass allow_full_access=false by selecting a privileged/auto-approval CLI mode.
func (g *Guard) ValidateAgentMode(agentType, mode string) *protocol.RPCError {
	mode = strings.TrimSpace(mode)
	if mode == "" {
		return nil
	}
	if strings.ContainsAny(mode, "\x00\r\n") || len(mode) > 128 {
		return &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid agent_mode identifier"}
	}
	if clidesc.IsPrivilegedAgentMode(agentType, mode) && !g.AllowFullAccess(agentType) {
		return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "auto-approval agent_mode is disabled by local machine policy"}
	}
	return nil
}

func (g *Guard) VerifyWrite(env protocol.SignedWriteEnvelope, now time.Time) *protocol.RPCError {
	if env.MachineID != g.machineID {
		g.RecordAudit(env.Action, "rejected", "machine_id_mismatch")
		return &protocol.RPCError{Code: protocol.ErrInvalidSignature, Message: "machine_id mismatch"}
	}
	skew := now.Sub(time.Unix(env.IssuedAt, 0))
	if skew < -MaxClockSkew || skew > MaxClockSkew {
		g.RecordAudit(env.Action, "rejected", "clock_skew")
		return &protocol.RPCError{Code: protocol.ErrClockSkew, Message: "signed command timestamp outside 60s window"}
	}
	canon, err := protocol.CanonicalWriteBytes(env)
	if err != nil {
		g.RecordAudit(env.Action, "rejected", "canonical_error")
		return &protocol.RPCError{Code: protocol.ErrBadRequest, Message: err.Error()}
	}
	if !crypto.VerifyBytes(g.ownerPub, canon, env.OwnerSig) {
		g.RecordAudit(env.Action, "rejected", "invalid_signature")
		return &protocol.RPCError{Code: protocol.ErrInvalidSignature, Message: "owner signature verification failed"}
	}

	nowUnix := now.Unix()
	g.mu.Lock()
	for k, expUnix := range g.nonces {
		if nowUnix > expUnix {
			delete(g.nonces, k)
		}
	}
	if _, replayed := g.nonces[env.Nonce]; replayed {
		g.mu.Unlock()
		g.RecordAudit(env.Action, "rejected", "replay_nonce")
		return &protocol.RPCError{Code: protocol.ErrReplayNonce, Message: "replayed command nonce"}
	}
	if len(g.nonces) >= g.maxNonces {
		g.mu.Unlock()
		g.RecordAudit(env.Action, "rejected", "nonce_cache_full")
		return &protocol.RPCError{Code: protocol.ErrInternal, Message: "replay protection cache saturated"}
	}
	expUnix := nowUnix + int64(NonceTTL.Seconds())
	if issuedExp := env.IssuedAt + int64(MaxClockSkew.Seconds()) + 5; issuedExp > expUnix {
		expUnix = issuedExp
	}
	g.nonces[env.Nonce] = expUnix
	curMode := g.mode
	g.mu.Unlock()

	if curMode == config.ModeReadOnly && env.Action != protocol.ActionSetMachineMode {
		g.RecordAudit(env.Action, "rejected", "machine_readonly")
		return &protocol.RPCError{Code: protocol.ErrMachineReadOnly, Message: "machine is in read-only kill-switch mode"}
	}
	// Keep audit detail strictly redacted by default (especially for sensitive
	// write actions such as submit_cli_login_code — never log raw payloads or codes).
	detail := "req_id=" + env.ReqID
	if env.Action == protocol.ActionSelfUpdate {
		var req protocol.SelfUpdateRequest
		if err := json.Unmarshal(env.Payload, &req); err == nil {
			detail = fmt.Sprintf("req_id=%s channel=%s version=%s commit=%s sha256=%s",
				env.ReqID,
				strings.TrimSpace(req.Channel),
				strings.TrimSpace(req.Version),
				strings.TrimSpace(req.Commit),
				strings.TrimSpace(req.SHA256),
			)
		}
	}
	g.RecordAudit(env.Action, "accepted", detail)
	return nil
}

func (g *Guard) ValidateCLIAndPath(agentType, projectPath string) *protocol.RPCError {
	if agentType != "" && !g.enabledCLIs[agentType] {
		return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "cli not in allowlist: " + agentType}
	}
	if projectPath == "" {
		return nil
	}
	if !g.IsPathAllowed(projectPath) {
		return &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project path outside allowed_roots"}
	}
	return nil
}

func (g *Guard) IsPathAllowed(target string) bool {
	if g == nil || g.fsPolicy == nil {
		return false
	}
	return g.fsPolicy.IsPathAllowed(target)
}

func (g *Guard) RecordAudit(action, status, detail string) {
	if g.auditPath == "" {
		return
	}
	entry := map[string]any{
		"ts":     time.Now().Unix(),
		"action": action,
		"status": status,
		"detail": detail,
	}
	b, err := json.Marshal(entry)
	if err != nil {
		return
	}
	line := append(b, '\n')

	g.auditMu.Lock()
	defer g.auditMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(g.auditPath), 0o700); err != nil {
		return
	}
	f, err := os.OpenFile(g.auditPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(line)
}
