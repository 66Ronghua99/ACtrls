package taskhub

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/66Ronghua99/Hydra/internal/protocol"
)

const (
	maxBotMemoryBytes   = 256 * 1024
	maxSoulPreviewRunes = 1500
)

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
	if bot.ConfigHash == "" {
		return TrustStatusUntrusted, false
	}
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
