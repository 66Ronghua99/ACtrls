package taskhub

import "github.com/66Ronghua99/Hydra/internal/protocol"

// BotSchema returns the single Go source of truth describing Hydra Bot configuration capabilities:
// workspace modes, CLI permission levels, resource lock placeholders, dependency modes, and starter packs.
func BotSchema() protocol.BotSchemaResponse {
	return protocol.BotSchemaResponse{
		Version: "1",
		WorkspaceModes: []protocol.BotSchemaEntry{
			{
				Name:        WorkspaceNone,
				Description: "Isolated empty ephemeral directory with no repository access.",
				RequiresGit: false,
			},
			{
				Name:        WorkspaceReadOnly,
				Description: "Read-only access to the project root; verified clean-tree on completion.",
				RequiresGit: false,
			},
			{
				Name:        WorkspaceWorktree,
				Description: "Isolated managed Git worktree on a new per-task branch (hydra/<bot>/<task>), cut remote-first from origin/<base_branch> without mutating the main checkout; local-only branches fall back via ls-remote, and transport/auth fetch failures raise a Needs You choice (Retry Remote, Use Local Branch once, or Cancel).",
				RequiresGit: true,
			},
			{
				Name:        WorkspaceInheritWorktree,
				Description: "Read-only attachment to the parent task's worktree (falls back to a remote-first detached worktree at branch or origin/<base_branch>).",
				RequiresGit: true,
			},
			{
				Name:         WorkspaceBranchWorktree,
				Description:  "Managed Git worktree checking out a target branch remote-first from origin (tracking remote, fast-forwarding stale local branches, preserving unpushed local commits, and refusing diverged branches), or created with --no-track from freshly fetched create_from_field; serialized per branch and released immediately when clean on completion.",
				RequiresGit:  true,
				ImplicitLock: "git-branch:<target_branch>",
			},
			{
				Name:         WorkspaceDirect,
				Description:  "Direct write access in the project root directory, serialized per project root.",
				RequiresGit:  false,
				ImplicitLock: "workspace-direct:<project_root>",
			},
		},
		CLIPermissions: []protocol.BotSchemaEntry{
			{
				Name:        CLIPermDefault,
				Description: "Default interactive permission mode; safest baseline with no automatic write approval.",
			},
			{
				Name:        CLIPermReadOnlyAuto,
				Description: "Automatically approves read-only inspection tools while rejecting write tool calls.",
			},
			{
				Name:        CLIPermWorkspaceWrite,
				Description: "Automatically approves file edits and commands scoped to the assigned workspace.",
			},
			{
				Name:        CLIPermFullAccess,
				Description: "Unrestricted CLI execution; requires machine cli_policies.<cli>.allow_full_access=true.",
			},
		},
		LockPlaceholders: []protocol.BotSchemaEntry{
			{
				Name:        "{{task.task_group_id}}",
				Description: "ID of the Task Group owning the candidate task.",
			},
			{
				Name:        "{{task.project_root}}",
				Description: "Canonical project root path of the candidate task.",
			},
			{
				Name:        "{{task.type}}",
				Description: "Task type identifier (for example dev.code or pr.merge).",
			},
			{
				Name:        "{{task.id}}",
				Description: "Unique task ID.",
			},
			{
				Name:        "{{fields.<name>}}",
				Description: "Primitive (string, number, or boolean) value from task fields with fallback to Task Group context.",
			},
		},
		DependsModes: []protocol.BotSchemaEntry{
			{
				Name:        DependsModeTask,
				Description: "Unblock once each task listed in depends_on reaches completed.",
			},
			{
				Name:        DependsModeChain,
				Description: "Hold until the entire causal subtree rooted at each depends_on task completes.",
			},
		},
		StarterPacks: []protocol.BotSchemaEntry{
			{
				Name:        PackSolo,
				Description: "Single general-purpose assistant bot (general.task -> finish).",
				RequiresGit: false,
			},
			{
				Name:        PackDevPRFlow,
				Description: "Multi-bot PR workflow: isolated worktree developer, inherited-worktree reviewer, and serial merge bot.",
				RequiresGit: true,
			},
			{
				Name:        PackFeatureBranchFlow,
				Description: "Parallel task development with serialized integration onto a shared feature branch via branch_worktree.",
				RequiresGit: true,
			},
			{
				Name:        PackCronOps,
				Description: "Scheduled read-only operations watcher with periodic cron triggers.",
				RequiresGit: false,
			},
			{
				Name:        PackPRCIHardened,
				Description: "Hardened dev-pr-flow with a periodic read-only CI and PR queue monitoring bot.",
				RequiresGit: true,
			},
		},
	}
}
