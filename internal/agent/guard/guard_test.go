package guard

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/crypto"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func TestNewValidation(t *testing.T) {
	pub, _, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	pubB64 := crypto.EncodePublicKey(pub)

	if _, err := New(nil, ""); err == nil {
		t.Fatalf("expected error for nil config")
	}
	if _, err := New(&config.Config{
		MachineID:   "   ",
		OwnerPubKey: pubB64,
	}, ""); err == nil {
		t.Fatalf("expected error for empty machine_id")
	}
	if _, err := New(&config.Config{
		MachineID:   "m_01",
		OwnerPubKey: "not-valid-key",
	}, ""); err == nil {
		t.Fatalf("expected error for invalid owner_pubkey")
	}
	if _, err := New(&config.Config{
		MachineID:   "m_01",
		OwnerPubKey: pubB64,
		Mode:        "bogus",
	}, ""); err == nil {
		t.Fatalf("expected error for invalid mode")
	}
}

func TestControlGuardSecurityChecks(t *testing.T) {
	ownerPub, ownerPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	otherPub, otherPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair other: %v", err)
	}
	_ = otherPub

	base := t.TempDir()
	root := filepath.Join(base, "codes")
	allowedProj := filepath.Join(root, "myproj")
	if err := os.MkdirAll(allowedProj, 0o755); err != nil {
		t.Fatalf("mkdir allowedProj: %v", err)
	}
	siblingPrefix := filepath.Join(base, "codes-evil")
	if err := os.MkdirAll(siblingPrefix, 0o755); err != nil {
		t.Fatalf("mkdir siblingPrefix: %v", err)
	}
	outsideDir := t.TempDir()

	// Symlink inside allowed root pointing outside allowed root.
	escapeLink := filepath.Join(root, "escape-link")
	if err := os.Symlink(outsideDir, escapeLink); err != nil {
		t.Fatalf("symlink escape: %v", err)
	}
	// Symlink inside allowed root pointing to another allowed directory.
	internalLink := filepath.Join(root, "internal-link")
	if err := os.Symlink(allowedProj, internalLink); err != nil {
		t.Fatalf("symlink internal: %v", err)
	}

	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	cfg := &config.Config{
		MachineID:    "m_01",
		OwnerPubKey:  crypto.EncodePublicKey(ownerPub),
		Mode:         config.ModeControl,
		AllowedRoots: []string{root},
		EnabledCLIs:  []string{"codex"},
	}
	g, err := New(cfg, auditPath)
	if err != nil {
		t.Fatalf("New guard: %v", err)
	}

	now := time.Unix(1796220000, 0)
	makeSigned := func(nonce string, issuedAt int64, action string) protocol.SignedWriteEnvelope {
		env := protocol.SignedWriteEnvelope{
			ReqID:     "req-" + nonce,
			MachineID: "m_01",
			Action:    action,
			IssuedAt:  issuedAt,
			Nonce:     nonce,
			Payload:   json.RawMessage(`{"text":"run tests"}`),
		}
		canon, err := protocol.CanonicalWriteBytes(env)
		if err != nil {
			t.Fatalf("CanonicalWriteBytes: %v", err)
		}
		env.OwnerSig = crypto.SignBytes(ownerPriv, canon)
		return env
	}

	// 1. Valid signed write passes.
	env := makeSigned("nonce-1", now.Unix(), protocol.ActionSendPrompt)
	if rpcErr := g.VerifyWrite(env, now); rpcErr != nil {
		t.Fatalf("expected valid write to pass, got %v", rpcErr)
	}

	// 2. Replayed nonce fails.
	if rpcErr := g.VerifyWrite(env, now); rpcErr == nil || rpcErr.Code != protocol.ErrReplayNonce {
		t.Fatalf("expected ERR_REPLAY_NONCE, got %v", rpcErr)
	}

	// 3. Tampered payload fails signature check.
	tampered := makeSigned("nonce-2", now.Unix(), protocol.ActionSendPrompt)
	tampered.Payload = json.RawMessage(`{"text":"rm -rf /"}`)
	if rpcErr := g.VerifyWrite(tampered, now); rpcErr == nil || rpcErr.Code != protocol.ErrInvalidSignature {
		t.Fatalf("expected ERR_INVALID_SIGNATURE on tamper, got %v", rpcErr)
	}

	// 4. Wrong machine_id fails.
	wrongMachine := makeSigned("nonce-wrong-m", now.Unix(), protocol.ActionSendPrompt)
	wrongMachine.MachineID = "m_other"
	if rpcErr := g.VerifyWrite(wrongMachine, now); rpcErr == nil || rpcErr.Code != protocol.ErrInvalidSignature {
		t.Fatalf("expected ERR_INVALID_SIGNATURE on machine_id mismatch, got %v", rpcErr)
	}

	// 5. Clock skew checks: -61s and +61s fail; -60s and +60s pass.
	stale := makeSigned("nonce-stale", now.Add(-61*time.Second).Unix(), protocol.ActionSendPrompt)
	if rpcErr := g.VerifyWrite(stale, now); rpcErr == nil || rpcErr.Code != protocol.ErrClockSkew {
		t.Fatalf("expected ERR_CLOCK_SKEW for -61s, got %v", rpcErr)
	}
	future := makeSigned("nonce-future", now.Add(61*time.Second).Unix(), protocol.ActionSendPrompt)
	if rpcErr := g.VerifyWrite(future, now); rpcErr == nil || rpcErr.Code != protocol.ErrClockSkew {
		t.Fatalf("expected ERR_CLOCK_SKEW for +61s, got %v", rpcErr)
	}
	edgePast := makeSigned("nonce-edge-past", now.Add(-60*time.Second).Unix(), protocol.ActionSendPrompt)
	if rpcErr := g.VerifyWrite(edgePast, now); rpcErr != nil {
		t.Fatalf("expected -60s boundary to pass, got %v", rpcErr)
	}
	edgeFuture := makeSigned("nonce-edge-future", now.Add(60*time.Second).Unix(), protocol.ActionSendPrompt)
	if rpcErr := g.VerifyWrite(edgeFuture, now); rpcErr != nil {
		t.Fatalf("expected +60s boundary to pass, got %v", rpcErr)
	}

	// 6. Read-only mode blocks send_prompt but allows set_machine_mode,
	//    and verifies signature + replay BEFORE checking readonly mode.
	if err := g.SetMode(config.ModeReadOnly); err != nil {
		t.Fatalf("SetMode readonly: %v", err)
	}
	if g.Mode() != config.ModeReadOnly {
		t.Fatalf("expected Mode() == readonly, got %q", g.Mode())
	}

	// Unauthenticated probe in readonly mode must get ErrInvalidSignature (not ErrMachineReadOnly).
	badSigRO := protocol.SignedWriteEnvelope{
		ReqID:     "req-probe",
		MachineID: "m_01",
		Action:    protocol.ActionSendPrompt,
		IssuedAt:  now.Unix(),
		Nonce:     "nonce-probe",
		Payload:   json.RawMessage(`{"text":"probe"}`),
	}
	badCanon, _ := protocol.CanonicalWriteBytes(badSigRO)
	badSigRO.OwnerSig = crypto.SignBytes(otherPriv, badCanon)
	if rpcErr := g.VerifyWrite(badSigRO, now); rpcErr == nil || rpcErr.Code != protocol.ErrInvalidSignature {
		t.Fatalf("expected ERR_INVALID_SIGNATURE before readonly check, got %v", rpcErr)
	}

	// Validly signed send_prompt is blocked by readonly mode.
	roEnv := makeSigned("nonce-4", now.Unix(), protocol.ActionSendPrompt)
	if rpcErr := g.VerifyWrite(roEnv, now); rpcErr == nil || rpcErr.Code != protocol.ErrMachineReadOnly {
		t.Fatalf("expected ERR_MACHINE_READONLY, got %v", rpcErr)
	}
	// Replaying roEnv must be caught as replay (nonce was consumed before readonly check).
	if rpcErr := g.VerifyWrite(roEnv, now); rpcErr == nil || rpcErr.Code != protocol.ErrReplayNonce {
		t.Fatalf("expected ERR_REPLAY_NONCE on replayed readonly write, got %v", rpcErr)
	}

	// set_machine_mode is allowed in readonly mode.
	unblockEnv := makeSigned("nonce-5", now.Unix(), protocol.ActionSetMachineMode)
	if rpcErr := g.VerifyWrite(unblockEnv, now); rpcErr != nil {
		t.Fatalf("expected set_machine_mode allowed in readonly mode, got %v", rpcErr)
	}

	// 7. CLI & workspace path allowlist including symlink escape and prefix collision.
	if rpcErr := g.ValidateCLIAndPath("codex", allowedProj); rpcErr != nil {
		t.Fatalf("expected allowed project to pass: %v", rpcErr)
	}
	if !g.IsPathAllowed(internalLink) {
		t.Fatalf("expected internal symlink within allowed root to pass")
	}
	if g.IsPathAllowed(escapeLink) {
		t.Fatalf("expected symlink escape outside allowed root to be blocked")
	}
	if rpcErr := g.ValidateCLIAndPath("codex", escapeLink); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for symlink escape, got %v", rpcErr)
	}
	if g.IsPathAllowed(siblingPrefix) {
		t.Fatalf("expected sibling prefix directory %s to be blocked", siblingPrefix)
	}
	if rpcErr := g.ValidateCLIAndPath("codex", outsideDir); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected outside dir to fail, got %v", rpcErr)
	}
	if rpcErr := g.ValidateCLIAndPath("unknown-cli", allowedProj); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected unlisted CLI to fail, got %v", rpcErr)
	}

	// 8. Empty AllowedRoots fails closed.
	emptyRootsGuard, err := New(&config.Config{
		MachineID:   "m_01",
		OwnerPubKey: crypto.EncodePublicKey(ownerPub),
		Mode:        config.ModeControl,
		EnabledCLIs: []string{"codex"},
	}, "")
	if err != nil {
		t.Fatalf("New emptyRootsGuard: %v", err)
	}
	if emptyRootsGuard.IsPathAllowed(allowedProj) {
		t.Fatalf("expected empty AllowedRoots to fail closed")
	}
}

func TestNonceCacheCapAndExpiryPruning(t *testing.T) {
	ownerPub, ownerPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	g, err := New(&config.Config{
		MachineID:   "m_cap",
		OwnerPubKey: crypto.EncodePublicKey(ownerPub),
		Mode:        config.ModeControl,
	}, "")
	if err != nil {
		t.Fatalf("New guard: %v", err)
	}
	g.maxNonces = 3

	sign := func(nonce string, ts time.Time) protocol.SignedWriteEnvelope {
		env := protocol.SignedWriteEnvelope{
			ReqID:     "req-" + nonce,
			MachineID: "m_cap",
			Action:    protocol.ActionSendPrompt,
			IssuedAt:  ts.Unix(),
			Nonce:     nonce,
			Payload:   json.RawMessage(`{"text":"hi"}`),
		}
		canon, _ := protocol.CanonicalWriteBytes(env)
		env.OwnerSig = crypto.SignBytes(ownerPriv, canon)
		return env
	}

	t0 := time.Unix(1796220000, 0)
	for i := 0; i < 3; i++ {
		if rpcErr := g.VerifyWrite(sign(fmt.Sprintf("n-%d", i), t0), t0); rpcErr != nil {
			t.Fatalf("expected nonce %d to pass, got %v", i, rpcErr)
		}
	}
	// Cache is now at capacity; a 4th unique nonce within TTL must be rejected.
	if rpcErr := g.VerifyWrite(sign("n-overflow", t0), t0); rpcErr == nil || rpcErr.Code != protocol.ErrInternal {
		t.Fatalf("expected ERR_INTERNAL when nonce cache saturated, got %v", rpcErr)
	}

	// Advance past NonceTTL; pruning clears expired entries and new writes succeed.
	t1 := t0.Add(NonceTTL + time.Second)
	if rpcErr := g.VerifyWrite(sign("n-after-ttl", t1), t1); rpcErr != nil {
		t.Fatalf("expected write to succeed after TTL prune, got %v", rpcErr)
	}
}

func TestConcurrentVerifyWriteAndAuditSerialization(t *testing.T) {
	ownerPub, ownerPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	g, err := New(&config.Config{
		MachineID:   "m_conc",
		OwnerPubKey: crypto.EncodePublicKey(ownerPub),
		Mode:        config.ModeControl,
	}, auditPath)
	if err != nil {
		t.Fatalf("New guard: %v", err)
	}

	now := time.Unix(1796220000, 0)
	sign := func(nonce string) protocol.SignedWriteEnvelope {
		env := protocol.SignedWriteEnvelope{
			ReqID:     "req-" + nonce,
			MachineID: "m_conc",
			Action:    protocol.ActionSendPrompt,
			IssuedAt:  now.Unix(),
			Nonce:     nonce,
			Payload:   json.RawMessage(`{"text":"parallel"}`),
		}
		canon, _ := protocol.CanonicalWriteBytes(env)
		env.OwnerSig = crypto.SignBytes(ownerPriv, canon)
		return env
	}

	const uniqueWorkers = 40
	const duplicateWorkers = 20
	sharedEnv := sign("shared-race-nonce")

	var wg sync.WaitGroup
	var uniqueOK atomic.Int64
	var sharedOK atomic.Int64
	var sharedReplay atomic.Int64

	start := make(chan struct{})
	for i := 0; i < uniqueWorkers; i++ {
		env := sign(fmt.Sprintf("unique-%d", i))
		wg.Add(1)
		go func(e protocol.SignedWriteEnvelope) {
			defer wg.Done()
			<-start
			if rpcErr := g.VerifyWrite(e, now); rpcErr == nil {
				uniqueOK.Add(1)
			}
		}(env)
	}
	for i := 0; i < duplicateWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			rpcErr := g.VerifyWrite(sharedEnv, now)
			if rpcErr == nil {
				sharedOK.Add(1)
			} else if rpcErr.Code == protocol.ErrReplayNonce {
				sharedReplay.Add(1)
			}
		}()
	}

	close(start)
	wg.Wait()

	if uniqueOK.Load() != uniqueWorkers {
		t.Fatalf("expected %d unique writes accepted, got %d", uniqueWorkers, uniqueOK.Load())
	}
	if sharedOK.Load() != 1 || sharedReplay.Load() != duplicateWorkers-1 {
		t.Fatalf("expected exactly 1 shared write accepted and %d replays, got ok=%d replay=%d",
			duplicateWorkers-1, sharedOK.Load(), sharedReplay.Load())
	}

	if runtime.GOOS != "windows" {
		info, err := os.Stat(auditPath)
		if err != nil {
			t.Fatalf("stat audit.jsonl: %v", err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("expected 0600 on audit.jsonl, got %04o", got)
		}
	}

	// Every line in audit.jsonl must be valid, uncorrupted JSON.
	f, err := os.Open(auditPath)
	if err != nil {
		t.Fatalf("open audit.jsonl: %v", err)
	}
	defer f.Close()

	lineCount := 0
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		lineCount++
		var rec map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &rec); err != nil {
			t.Fatalf("corrupted/interleaved audit JSONL at line %d: %v (%q)", lineCount, err, scanner.Text())
		}
		if rec["action"] == "" || rec["status"] == "" {
			t.Fatalf("incomplete audit record at line %d: %+v", lineCount, rec)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan audit.jsonl: %v", err)
	}
	wantLines := uniqueWorkers + duplicateWorkers
	if lineCount != wantLines {
		t.Fatalf("expected %d audit lines, got %d", wantLines, lineCount)
	}
}

func TestGuardAllowedRootsAllowFullAccessAndModePersistence(t *testing.T) {
	ownerPub, _, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}

	rootDir := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		t.Fatalf("mkdir rootDir: %v", err)
	}
	resolvedRoot, err := filepath.EvalSymlinks(rootDir)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}

	cfg := &config.Config{
		MachineID:    "m_policy",
		OwnerPubKey:  crypto.EncodePublicKey(ownerPub),
		Mode:         config.ModeControl,
		AllowedRoots: []string{rootDir, rootDir},
		EnabledCLIs:  []string{"codex", "omp"},
		CLIPolicies: map[string]config.CLIPolicy{
			"codex": {DefaultPermission: "workspace-write", AllowFullAccess: true},
			"omp":   {DefaultPermission: "workspace-write", AllowFullAccess: false},
		},
	}
	g, err := New(cfg, "")
	if err != nil {
		t.Fatalf("New guard: %v", err)
	}

	// AllowedRoots returns resolved deduplicated roots as a defensive copy.
	roots := g.AllowedRoots()
	if len(roots) != 1 || roots[0] != resolvedRoot {
		t.Fatalf("AllowedRoots() = %v, want [%s]", roots, resolvedRoot)
	}
	roots[0] = "/tmp/mutated"
	if got := g.AllowedRoots(); len(got) != 1 || got[0] != resolvedRoot {
		t.Fatalf("mutating returned slice affected Guard.AllowedRoots(): %v", got)
	}

	// AllowFullAccess reflects configured CLIPolicies and resists external map mutation.
	if !g.AllowFullAccess("codex") {
		t.Fatalf("expected AllowFullAccess(codex) == true")
	}
	if g.AllowFullAccess("omp") {
		t.Fatalf("expected AllowFullAccess(omp) == false")
	}
	if g.AllowFullAccess("unknown") {
		t.Fatalf("expected AllowFullAccess(unknown) == false")
	}
	cfg.CLIPolicies["omp"] = config.CLIPolicy{AllowFullAccess: true}
	if g.AllowFullAccess("omp") {
		t.Fatalf("mutating source cfg.CLIPolicies must not affect Guard")
	}

	// SetOnModeChange persists readonly kill-switch across restarts and aborts mode change on error.
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatalf("config.Save: %v", err)
	}
	var persistedModes []string
	g.SetOnModeChange(func(mode string) error {
		persistedModes = append(persistedModes, mode)
		cfg.Mode = mode
		return config.Save(cfgPath, cfg)
	})
	if err := g.SetMode(config.ModeReadOnly); err != nil {
		t.Fatalf("SetMode(readonly): %v", err)
	}
	if g.Mode() != config.ModeReadOnly {
		t.Fatalf("expected guard mode readonly, got %q", g.Mode())
	}
	if len(persistedModes) != 1 || persistedModes[0] != config.ModeReadOnly {
		t.Fatalf("expected persistence callback called with readonly, got %v", persistedModes)
	}
	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if reloaded.Mode != config.ModeReadOnly {
		t.Fatalf("expected persisted mode readonly after reload, got %q", reloaded.Mode)
	}

	// Failing callback must reject SetMode and leave existing mode intact.
	g.SetOnModeChange(func(string) error {
		return errors.New("disk full")
	})
	if err := g.SetMode(config.ModeControl); err == nil {
		t.Fatalf("expected SetMode to fail when persistence callback errors")
	}
	if g.Mode() != config.ModeReadOnly {
		t.Fatalf("expected guard mode to remain readonly after failed persistence, got %q", g.Mode())
	}
}

func TestWallClockNonceExpiryWithFutureSkew(t *testing.T) {
	ownerPub, ownerPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	g, err := New(&config.Config{
		MachineID:   "m_wall",
		OwnerPubKey: crypto.EncodePublicKey(ownerPub),
		Mode:        config.ModeControl,
	}, "")
	if err != nil {
		t.Fatalf("New guard: %v", err)
	}
	g.maxNonces = 1

	sign := func(nonce string, issuedAt int64) protocol.SignedWriteEnvelope {
		env := protocol.SignedWriteEnvelope{
			ReqID:     "req-" + nonce,
			MachineID: "m_wall",
			Action:    protocol.ActionSendPrompt,
			IssuedAt:  issuedAt,
			Nonce:     nonce,
			Payload:   json.RawMessage(`{"text":"hi"}`),
		}
		canon, err := protocol.CanonicalWriteBytes(env)
		if err != nil {
			t.Fatalf("CanonicalWriteBytes: %v", err)
		}
		env.OwnerSig = crypto.SignBytes(ownerPriv, canon)
		return env
	}

	// Command issued at max allowed future skew (+60s).
	// Nonce must expire at max(t0 + 120, (t0 + 60) + 60 + 5) = t0 + 125.
	t0 := time.Unix(1796220000, 0)
	futureIssuedAt := t0.Unix() + int64(MaxClockSkew.Seconds())
	if rpcErr := g.VerifyWrite(sign("future-skew-nonce", futureIssuedAt), t0); rpcErr != nil {
		t.Fatalf("expected future-skewed command to pass, got %v", rpcErr)
	}

	// At t0 + 121s (past NonceTTL=120s, but <= IssuedAt+65s = t0+125s), the nonce must STILL be retained (cache full).
	t121 := t0.Add(NonceTTL + time.Second)
	if rpcErr := g.VerifyWrite(sign("other-121", t121.Unix()), t121); rpcErr == nil || rpcErr.Code != protocol.ErrInternal {
		t.Fatalf("expected future-skew nonce to remain retained at t0+121s (cache saturated), got %v", rpcErr)
	}

	// At exact expiry wall-clock second (t0 + 125s), pruning uses strict `now.Unix() > expUnix`, so still retained.
	t125 := time.Unix(futureIssuedAt+int64(MaxClockSkew.Seconds())+5, 0)
	if rpcErr := g.VerifyWrite(sign("other-125", t125.Unix()), t125); rpcErr == nil || rpcErr.Code != protocol.ErrInternal {
		t.Fatalf("expected nonce to remain retained at exact expUnix (t0+125s), got %v", rpcErr)
	}

	// At t0 + 126s (now.Unix() > expUnix), the nonce is pruned and a new command succeeds.
	t126 := t125.Add(time.Second)
	if rpcErr := g.VerifyWrite(sign("other-126", t126.Unix()), t126); rpcErr != nil {
		t.Fatalf("expected nonce pruned at t0+126s and new command accepted, got %v", rpcErr)
	}
}

func TestGuardRootFilesystemBlocksSensitiveDirectories(t *testing.T) {
	ownerPub, _, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}

	base := t.TempDir()
	t.Setenv("HOME", base)
	projDir := filepath.Join(base, "work", "repo")
	repoHydraBots := filepath.Join(projDir, ".hydra", "bots")
	sshDir := filepath.Join(base, ".ssh")
	hydraDir := filepath.Join(base, ".hydra")
	actrlDir := filepath.Join(base, ".actrl")
	for _, d := range []string{projDir, repoHydraBots, sshDir, hydraDir, actrlDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	linkToSSH := filepath.Join(base, "work", "ssh-link")
	if err := os.Symlink(sshDir, linkToSSH); err != nil {
		t.Fatalf("symlink to .ssh: %v", err)
	}

	g, err := New(&config.Config{
		MachineID:    "m_root",
		OwnerPubKey:  crypto.EncodePublicKey(ownerPub),
		Mode:         config.ModeControl,
		AllowedRoots: config.DefaultAllowedRoots(),
		EnabledCLIs:  []string{"codex"},
	}, "")
	if err != nil {
		t.Fatalf("New guard: %v", err)
	}

	if g.FSPolicy() == nil {
		t.Fatalf("expected Guard.FSPolicy() to be non-nil")
	}
	if !g.FSPolicy().HasUnrestrictedRoot() {
		t.Fatalf("expected FSPolicy().HasUnrestrictedRoot() == true under '/'")
	}

	if !g.IsPathAllowed(projDir) {
		t.Fatalf("expected normal directory %s allowed under '/'", projDir)
	}
	if !g.IsPathAllowed(repoHydraBots) {
		t.Fatalf("expected repo .hydra/bots directory %s allowed under '/'", repoHydraBots)
	}
	if rpcErr := g.ValidateCLIAndPath("codex", projDir); rpcErr != nil {
		t.Fatalf("expected ValidateCLIAndPath to allow %s, got %v", projDir, rpcErr)
	}

	for _, blocked := range []string{sshDir, hydraDir, actrlDir, linkToSSH, "/etc"} {
		if g.IsPathAllowed(blocked) {
			t.Fatalf("expected host sensitive path %q to be blocked under '/'", blocked)
		}
		if rpcErr := g.ValidateCLIAndPath("codex", blocked); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
			t.Fatalf("expected ERR_PATH_FORBIDDEN for %q, got %v", blocked, rpcErr)
		}
	}
}

func TestValidateModelPolicy(t *testing.T) {
	ownerPub, _, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	g, err := New(&config.Config{
		MachineID:    "m_model",
		OwnerPubKey:  crypto.EncodePublicKey(ownerPub),
		Mode:         config.ModeControl,
		AllowedRoots: config.DefaultAllowedRoots(),
		EnabledCLIs:  []string{"codex", "agy"},
		CLIPolicies: map[string]config.CLIPolicy{
			"codex": {AllowFullAccess: true, AllowedModels: []string{"gpt-6.2-sol"}},
			"agy":   {AllowFullAccess: false},
		},
	}, "")
	if err != nil {
		t.Fatalf("New guard: %v", err)
	}

	if rpcErr := g.ValidateModel("codex", ""); rpcErr != nil {
		t.Fatalf("empty model should be allowed, got %v", rpcErr)
	}
	if rpcErr := g.ValidateModel("codex", "gpt-6.2-sol"); rpcErr != nil {
		t.Fatalf("allowlisted model should be allowed, got %v", rpcErr)
	}
	if rpcErr := g.ValidateModel("codex", "forbidden-model"); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for unlisted model, got %v", rpcErr)
	}
	if rpcErr := g.ValidateModel("agy", "gemini-4-neon"); rpcErr != nil {
		t.Fatalf("empty allowlist should allow any valid model, got %v", rpcErr)
	}
	if rpcErr := g.ValidateModel("agy", "bad\nmodel"); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ERR_BAD_REQUEST for control chars in model, got %v", rpcErr)
	}
	if rpcErr := g.ValidateAgentMode("agy", "auto"); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected ERR_PATH_FORBIDDEN for agent_mode=auto when allow_full_access=false, got %v", rpcErr)
	}
	if rpcErr := g.ValidateAgentMode("agy", "plan"); rpcErr != nil {
		t.Fatalf("expected agent_mode=plan allowed, got %v", rpcErr)
	}
	if rpcErr := g.ValidateAgentMode("agy", "unknown_future_mode"); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected clidesc fail-closed ERR_PATH_FORBIDDEN for unknown agent_mode when allow_full_access=false, got %v", rpcErr)
	}
	if rpcErr := g.ValidateAgentMode("codex", "auto"); rpcErr != nil {
		t.Fatalf("expected agent_mode=auto allowed when allow_full_access=true, got %v", rpcErr)
	}

	// Empty enabled_clis must fail closed in ValidateCLIAndPath.
	emptyGuard, err := New(&config.Config{
		MachineID:   "m_empty_cli",
		OwnerPubKey: crypto.EncodePublicKey(ownerPub),
		Mode:        config.ModeControl,
		EnabledCLIs: nil,
	}, "")
	if err != nil {
		t.Fatalf("New emptyGuard: %v", err)
	}
	if rpcErr := emptyGuard.ValidateCLIAndPath("agy", ""); rpcErr == nil || rpcErr.Code != protocol.ErrPathForbidden {
		t.Fatalf("expected empty enabled_clis to fail closed with ERR_PATH_FORBIDDEN, got %v", rpcErr)
	}
}

func TestControlGuardSelfUpdateVerificationAndAudit(t *testing.T) {
	ownerPub, ownerPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	_, wrongPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair wrong: %v", err)
	}

	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	g, err := New(&config.Config{
		MachineID:   "m_upd",
		OwnerPubKey: crypto.EncodePublicKey(ownerPub),
		Mode:        config.ModeControl,
	}, auditPath)
	if err != nil {
		t.Fatalf("New guard: %v", err)
	}

	now := time.Unix(1796220000, 0)
	payload, _ := json.Marshal(protocol.SelfUpdateRequest{
		Channel:  "release",
		Version:  "v0.3.0",
		Commit:   "1234567abcdef",
		AssetURL: "https://github.com/66Ronghua99/Hydra/releases/download/v0.3.0/hydra-agent.tar.gz",
		SHA256:   "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	})
	sign := func(priv []byte, nonce string) protocol.SignedWriteEnvelope {
		env := protocol.SignedWriteEnvelope{
			ReqID:     "req-" + nonce,
			MachineID: "m_upd",
			Action:    protocol.ActionSelfUpdate,
			IssuedAt:  now.Unix(),
			Nonce:     nonce,
			Payload:   payload,
		}
		canon, err := protocol.CanonicalWriteBytes(env)
		if err != nil {
			t.Fatalf("CanonicalWriteBytes: %v", err)
		}
		env.OwnerSig = crypto.SignBytes(priv, canon)
		return env
	}

	if !protocol.IsControlWriteAction(protocol.ActionSelfUpdate) {
		t.Fatalf("expected ActionSelfUpdate to be a control write action")
	}

	// Wrong signature fails.
	if rpcErr := g.VerifyWrite(sign(wrongPriv, "n-wrong"), now); rpcErr == nil || rpcErr.Code != protocol.ErrInvalidSignature {
		t.Fatalf("expected ERR_INVALID_SIGNATURE, got %v", rpcErr)
	}

	// Valid signature succeeds in control mode.
	good := sign(ownerPriv, "n-ok")
	if rpcErr := g.VerifyWrite(good, now); rpcErr != nil {
		t.Fatalf("expected valid self_update accepted, got %v", rpcErr)
	}

	// Replay fails.
	if rpcErr := g.VerifyWrite(good, now); rpcErr == nil || rpcErr.Code != protocol.ErrReplayNonce {
		t.Fatalf("expected ERR_REPLAY_NONCE, got %v", rpcErr)
	}

	// Read-only mode blocks self_update.
	if err := g.SetMode(config.ModeReadOnly); err != nil {
		t.Fatalf("SetMode readonly: %v", err)
	}
	if rpcErr := g.VerifyWrite(sign(ownerPriv, "n-ro"), now); rpcErr == nil || rpcErr.Code != protocol.ErrMachineReadOnly {
		t.Fatalf("expected ERR_MACHINE_READONLY in readonly mode, got %v", rpcErr)
	}

	rawAudit, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit.jsonl: %v", err)
	}
	auditText := string(rawAudit)
	for _, want := range []string{
		`"action":"self_update"`,
		`version=v0.3.0`,
		`commit=1234567abcdef`,
		`sha256=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa`,
		`machine_readonly`,
		`replay_nonce`,
	} {
		if !strings.Contains(auditText, want) {
			t.Fatalf("expected audit log to contain %q, got:\n%s", want, auditText)
		}
	}
}

func TestCLIAccountWriteActionsVerifyAndRedactedAudit(t *testing.T) {
	ownerPub, ownerPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	_, wrongPriv, err := crypto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair wrong: %v", err)
	}

	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	g, err := New(&config.Config{
		MachineID:   "m_acc",
		OwnerPubKey: crypto.EncodePublicKey(ownerPub),
		Mode:        config.ModeControl,
	}, auditPath)
	if err != nil {
		t.Fatalf("New guard: %v", err)
	}

	now := time.Unix(1796220500, 0)
	secretCode := "4/0A-SUPER-SECRET-OAUTH-CODE-XYZ987654"
	cases := []struct {
		action  string
		payload any
	}{
		{protocol.ActionStartCLILogin, protocol.StartCLILoginRequest{CLI: "agy", Label: "work"}},
		{protocol.ActionSubmitCLILoginCode, protocol.SubmitCLILoginCodeRequest{FlowID: "flow-1", Code: secretCode}},
		{protocol.ActionCancelCLILogin, protocol.CancelCLILoginRequest{FlowID: "flow-1"}},
		{protocol.ActionSwitchCLIAccount, protocol.SwitchCLIAccountRequest{CLI: "codex", AccountID: "acc-1"}},
		{protocol.ActionRefreshCLIAccount, protocol.RefreshCLIAccountRequest{CLI: "codex", AccountID: "acc-1"}},
		{protocol.ActionUpdateCLIAccount, protocol.UpdateCLIAccountRequest{CLI: "codex", AccountID: "acc-1"}},
		{protocol.ActionDeleteCLIAccount, protocol.DeleteCLIAccountRequest{CLI: "codex", AccountID: "acc-1"}},
	}

	sign := func(priv []byte, action, nonce string, issuedAt int64, raw json.RawMessage) protocol.SignedWriteEnvelope {
		env := protocol.SignedWriteEnvelope{
			ReqID:     "req-" + nonce,
			MachineID: "m_acc",
			Action:    action,
			IssuedAt:  issuedAt,
			Nonce:     nonce,
			Payload:   raw,
		}
		canon, err := protocol.CanonicalWriteBytes(env)
		if err != nil {
			t.Fatalf("CanonicalWriteBytes(%s): %v", action, err)
		}
		env.OwnerSig = crypto.SignBytes(priv, canon)
		return env
	}

	for i, tc := range cases {
		if !protocol.IsControlWriteAction(tc.action) {
			t.Fatalf("expected %q to be a control write action", tc.action)
		}
		raw, err := json.Marshal(tc.payload)
		if err != nil {
			t.Fatalf("marshal %s: %v", tc.action, err)
		}

		// Wrong signature rejected.
		badSig := sign(wrongPriv, tc.action, fmt.Sprintf("bad-%d", i), now.Unix(), raw)
		if rpcErr := g.VerifyWrite(badSig, now); rpcErr == nil || rpcErr.Code != protocol.ErrInvalidSignature {
			t.Fatalf("%s: expected ERR_INVALID_SIGNATURE, got %v", tc.action, rpcErr)
		}

		// Clock skew rejected.
		stale := sign(ownerPriv, tc.action, fmt.Sprintf("stale-%d", i), now.Add(-65*time.Second).Unix(), raw)
		if rpcErr := g.VerifyWrite(stale, now); rpcErr == nil || rpcErr.Code != protocol.ErrClockSkew {
			t.Fatalf("%s: expected ERR_CLOCK_SKEW, got %v", tc.action, rpcErr)
		}

		// Valid signature accepted in control mode.
		good := sign(ownerPriv, tc.action, fmt.Sprintf("ok-%d", i), now.Unix(), raw)
		if rpcErr := g.VerifyWrite(good, now); rpcErr != nil {
			t.Fatalf("%s: expected valid write accepted, got %v", tc.action, rpcErr)
		}

		// Replay rejected.
		if rpcErr := g.VerifyWrite(good, now); rpcErr == nil || rpcErr.Code != protocol.ErrReplayNonce {
			t.Fatalf("%s: expected ERR_REPLAY_NONCE, got %v", tc.action, rpcErr)
		}
	}

	// Read-only kill switch blocks all 7 account write actions.
	if err := g.SetMode(config.ModeReadOnly); err != nil {
		t.Fatalf("SetMode readonly: %v", err)
	}
	for i, tc := range cases {
		raw, _ := json.Marshal(tc.payload)
		ro := sign(ownerPriv, tc.action, fmt.Sprintf("ro-%d", i), now.Unix(), raw)
		if rpcErr := g.VerifyWrite(ro, now); rpcErr == nil || rpcErr.Code != protocol.ErrMachineReadOnly {
			t.Fatalf("%s: expected ERR_MACHINE_READONLY in readonly mode, got %v", tc.action, rpcErr)
		}
	}

	// Audit log must record req_id for submit_cli_login_code and MUST NEVER leak the auth code.
	rawAudit, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit.jsonl: %v", err)
	}
	auditText := string(rawAudit)
	if strings.Contains(auditText, secretCode) {
		t.Fatalf("audit log leaked submit_cli_login_code secret code:\n%s", auditText)
	}
	if !strings.Contains(auditText, `"action":"submit_cli_login_code"`) || !strings.Contains(auditText, `"detail":"req_id=req-ok-1"`) {
		t.Fatalf("expected redacted req_id audit entry for submit_cli_login_code, got:\n%s", auditText)
	}
}
