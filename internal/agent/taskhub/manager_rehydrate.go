package taskhub

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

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
