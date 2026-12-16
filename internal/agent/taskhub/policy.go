package taskhub

import (
	"fmt"
	"strings"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

type EffectivePolicy struct {
	CLI                string
	Model              string
	Effort             string
	AgentMode          string
	CLIPermission      string
	WorkspaceMode      string
	EmitTasks          bool
	Network            bool
	NotifyOwner        bool
	ApprovalOnStart    bool
	ApprovalOnComplete bool
	TimeoutSec         int
}

func workspaceRank(mode string) (int, bool) {
	switch mode {
	case WorkspaceNone:
		return 0, true
	case WorkspaceReadOnly:
		return 1, true
	case WorkspaceInheritWorktree:
		return 2, true
	case WorkspaceWorktree:
		return 3, true
	case WorkspaceBranchWorktree:
		return 4, true
	case WorkspaceDirect:
		return 5, true
	default:
		return -1, false
	}
}

func cliPermRank(perm string) (int, bool) {
	switch perm {
	case CLIPermDefault:
		return 0, true
	case CLIPermReadOnlyAuto:
		return 1, true
	case CLIPermWorkspaceWrite:
		return 2, true
	case CLIPermFullAccess:
		return 3, true
	default:
		return -1, false
	}
}

func isValidEffort(effort string) bool {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "", "low", "medium", "high", "xhigh":
		return true
	default:
		return false
	}
}

// ResolveEffectivePolicy computes Machine ∩ Bot ∩ Task permissions.
// Any attempt by a Task grant to widen capabilities beyond the Bot ceiling or Machine policy
// fails explicitly with an error.
func ResolveEffectivePolicy(
	cfg *config.Config,
	bot BotSpec,
	grant *protocol.TaskPermissionGrant,
	override *protocol.TaskRuntimeOverride,
) (EffectivePolicy, error) {
	cli := strings.TrimSpace(bot.Runtime.CLI)
	if cli == "" {
		return EffectivePolicy{}, fmt.Errorf("bot %q has empty runtime.cli", bot.ID)
	}
	if cfg != nil && len(cfg.EnabledCLIs) > 0 {
		enabled := false
		for _, c := range cfg.EnabledCLIs {
			if strings.TrimSpace(c) == cli {
				enabled = true
				break
			}
		}
		if !enabled {
			return EffectivePolicy{}, fmt.Errorf("cli %q is not enabled on this machine", cli)
		}
	}

	eff := EffectivePolicy{
		CLI:                cli,
		Model:              strings.TrimSpace(bot.Runtime.Model),
		Effort:             strings.TrimSpace(bot.Runtime.Effort),
		AgentMode:          strings.TrimSpace(bot.Runtime.AgentMode),
		CLIPermission:      strings.TrimSpace(bot.Permissions.CLIPermission),
		WorkspaceMode:      strings.TrimSpace(bot.Workspace.Mode),
		EmitTasks:          bot.Permissions.Actions.EmitTasks,
		Network:            bot.Permissions.Actions.Network,
		NotifyOwner:        bot.Permissions.Actions.NotifyOwner,
		ApprovalOnStart:    bot.Permissions.Approval.OnStart,
		ApprovalOnComplete: bot.Permissions.Approval.OnComplete,
		TimeoutSec:         bot.Runtime.TimeoutSec,
	}
	if eff.TimeoutSec <= 0 {
		eff.TimeoutSec = 1800
	}
	if eff.CLIPermission == "" {
		eff.CLIPermission = "default"
	}
	if eff.WorkspaceMode == "" {
		eff.WorkspaceMode = WorkspaceReadOnly
	}

	botWSRank, ok := workspaceRank(eff.WorkspaceMode)
	if !ok {
		return EffectivePolicy{}, fmt.Errorf("invalid bot workspace mode %q", eff.WorkspaceMode)
	}
	botPermRank, ok := cliPermRank(eff.CLIPermission)
	if !ok {
		return EffectivePolicy{}, fmt.Errorf("invalid bot cli_permission %q", eff.CLIPermission)
	}

	if grant != nil {
		if grant.WorkspaceMode != "" {
			gr, ok := workspaceRank(grant.WorkspaceMode)
			if !ok {
				return EffectivePolicy{}, fmt.Errorf("invalid task workspace_mode %q", grant.WorkspaceMode)
			}
			if gr > botWSRank {
				return EffectivePolicy{}, fmt.Errorf("task workspace_mode %q exceeds bot ceiling %q", grant.WorkspaceMode, eff.WorkspaceMode)
			}
			eff.WorkspaceMode = grant.WorkspaceMode
		}
		if grant.CLIPermission != "" {
			pr, ok := cliPermRank(grant.CLIPermission)
			if !ok {
				return EffectivePolicy{}, fmt.Errorf("invalid task cli_permission %q", grant.CLIPermission)
			}
			if pr > botPermRank {
				return EffectivePolicy{}, fmt.Errorf("task cli_permission %q exceeds bot ceiling %q", grant.CLIPermission, eff.CLIPermission)
			}
			eff.CLIPermission = grant.CLIPermission
		}
		if grant.EmitTasks != nil {
			if *grant.EmitTasks && !eff.EmitTasks {
				return EffectivePolicy{}, fmt.Errorf("task grant cannot enable emit_tasks when bot disallows it")
			}
			eff.EmitTasks = *grant.EmitTasks
		}
		if grant.Network != nil {
			if *grant.Network && !eff.Network {
				return EffectivePolicy{}, fmt.Errorf("task grant cannot enable network when bot disallows it")
			}
			eff.Network = *grant.Network
		}
		if grant.ApprovalOnStart != nil {
			if !*grant.ApprovalOnStart && eff.ApprovalOnStart {
				return EffectivePolicy{}, fmt.Errorf("task grant cannot disable bot approval.on_start")
			}
			eff.ApprovalOnStart = *grant.ApprovalOnStart
		}
		if grant.ApprovalOnComplete != nil {
			if !*grant.ApprovalOnComplete && eff.ApprovalOnComplete {
				return EffectivePolicy{}, fmt.Errorf("task grant cannot disable bot approval.on_complete")
			}
			eff.ApprovalOnComplete = *grant.ApprovalOnComplete
		}
	}

	// Readonly / none / inherit_worktree workspaces never allow elevated write CLI permissions.
	// Only "default" and "readonly-auto" are permitted; write permissions fail-safe down to "default".
	if (eff.WorkspaceMode == WorkspaceNone || eff.WorkspaceMode == WorkspaceReadOnly || eff.WorkspaceMode == WorkspaceInheritWorktree) &&
		eff.CLIPermission != CLIPermDefault && eff.CLIPermission != CLIPermReadOnlyAuto {
		eff.CLIPermission = CLIPermDefault
	}

	if override != nil {
		if m := strings.TrimSpace(override.Model); m != "" {
			eff.Model = m
		}
		if e := strings.TrimSpace(override.Effort); e != "" {
			if !isValidEffort(e) {
				return EffectivePolicy{}, fmt.Errorf("invalid runtime override effort %q", e)
			}
			eff.Effort = strings.ToLower(e)
		}
	}

	if cfg != nil {
		pol := cfg.CLIPolicies[cli]
		if eff.CLIPermission == "full-access" && !pol.AllowFullAccess {
			return EffectivePolicy{}, fmt.Errorf("cli_permission=full-access forbidden by machine cli_policies[%q]", cli)
		}
		if eff.AgentMode != "" && guard.IsFullAccessAgentMode(eff.AgentMode) && !pol.AllowFullAccess {
			return EffectivePolicy{}, fmt.Errorf("agent_mode %q forbidden when allow_full_access=false", eff.AgentMode)
		}
		if eff.Model != "" && len(pol.AllowedModels) > 0 {
			allowed := false
			for _, am := range pol.AllowedModels {
				if am == eff.Model {
					allowed = true
					break
				}
			}
			if !allowed {
				return EffectivePolicy{}, fmt.Errorf("model %q forbidden by machine cli_policies[%q].allowed_models", eff.Model, cli)
			}
		}
	}

	return eff, nil
}
