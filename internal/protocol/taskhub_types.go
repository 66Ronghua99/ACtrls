package protocol

type TaskFieldSchema struct {
	Type        string   `json:"type"` // string | number | boolean | enum | path | string[]
	Required    bool     `json:"required,omitempty"`
	Default     any      `json:"default,omitempty"`
	Values      []string `json:"values,omitempty"`
	Description string   `json:"description,omitempty"`
}

type TaskTypeSummary struct {
	Name        string                     `json:"name"`
	ScopeRoot   string                     `json:"scope_root"` // "" for global, canonical repo root for project
	Description string                     `json:"description,omitempty"`
	Fields      map[string]TaskFieldSchema `json:"fields,omitempty"`
}

type BotRuntimeSummary struct {
	CLI        string `json:"cli"`
	Model      string `json:"model,omitempty"`
	Effort     string `json:"effort,omitempty"`
	AgentMode  string `json:"agent_mode,omitempty"`
	TimeoutSec int    `json:"timeout_sec,omitempty"`
}

type ResourceLockSummary struct {
	Key   string `json:"key"`
	Limit int    `json:"limit"`
}

type BotWorkspaceSummary struct {
	Mode            string   `json:"mode"` // none | readonly | inherit_worktree | worktree | branch_worktree | direct
	BranchField     string   `json:"branch_field,omitempty"`
	CreateFromField string   `json:"create_from_field,omitempty"`
	SharedPaths     []string `json:"shared_paths,omitempty"`
	RetainHours     int      `json:"retain_hours,omitempty"`
}

type BotPermissionsSummary struct {
	CLIPermission      string `json:"cli_permission"`
	EmitTasks          bool   `json:"emit_tasks"`
	NotifyOwner        bool   `json:"notify_owner"`
	ApprovalOnStart    bool   `json:"approval_on_start"`
	ApprovalOnComplete bool   `json:"approval_on_complete"`
}

type BotCronSummary struct {
	ID            string `json:"id"`
	Schedule      string `json:"schedule"`
	TaskType      string `json:"task_type"`
	Title         string `json:"title"`
	Timezone      string `json:"timezone,omitempty"`
	SkipIfRunning bool   `json:"skip_if_running"`
	LastFiredAt   int64  `json:"last_fired_at,omitempty"`
}

type BotSummary struct {
	ID              string                `json:"id"`
	ScopeRoot       string                `json:"scope_root"` // "" for global
	ProjectName     string                `json:"project_name,omitempty"`
	Name            string                `json:"name"`
	Description     string                `json:"description,omitempty"`
	Enabled         bool                  `json:"enabled"`
	TrustStatus     string                `json:"trust_status"` // trusted | untrusted | modified
	ConfigHash      string                `json:"config_hash"`
	Accepts         []string              `json:"accepts"`
	Emits           []string              `json:"emits"`
	GroupID         string                `json:"group_id"`
	Runtime         BotRuntimeSummary     `json:"runtime"`
	Workspace       BotWorkspaceSummary   `json:"workspace"`
	Permissions     BotPermissionsSummary `json:"permissions"`
	Locks           []ResourceLockSummary `json:"locks,omitempty"`
	GateCommands    []string              `json:"gate_commands,omitempty"`
	Triggers        []BotCronSummary      `json:"triggers,omitempty"`
	MaxConcurrency  int                   `json:"max_concurrency"`
	MaxRetries      int                   `json:"max_retries"`
	RetryStrategy   string                `json:"retry_strategy,omitempty"`
	MaxHops         int                   `json:"max_hops"`
	ActiveRuns      int                   `json:"active_runs"`
	SoulPreview     string                `json:"soul_preview,omitempty"`
	ValidationError string                `json:"validation_error,omitempty"`
}

type BotGroupEdge struct {
	FromBotID string `json:"from_bot_id,omitempty"`
	TaskType  string `json:"task_type"`
	ToBotID   string `json:"to_bot_id,omitempty"`
}

type BotGroupSummary struct {
	ID         string         `json:"id"`
	ScopeRoot  string         `json:"scope_root"`
	Name       string         `json:"name"`
	EntryTypes []string       `json:"entry_types"`
	BotIDs     []string       `json:"bot_ids"`
	Edges      []BotGroupEdge `json:"edges"`
	HasCycle   bool           `json:"has_cycle,omitempty"`
}

type ProjectScopeSummary struct {
	ScopeRoot     string `json:"scope_root"` // "" for Global
	Name          string `json:"name"`
	IsGitRepo     bool   `json:"is_git_repo"`
	BotCount      int    `json:"bot_count"`
	RunningTasks  int    `json:"running_tasks"`
	NeedsYouCount int    `json:"needs_you_count"`
}

type ListBotsResponse struct {
	MachineID        string                `json:"machine_id"`
	Scopes           []ProjectScopeSummary `json:"scopes"`
	Bots             []BotSummary          `json:"bots"`
	Groups           []BotGroupSummary     `json:"groups"`
	TaskTypes        []TaskTypeSummary     `json:"task_types"`
	ValidationIssues []string              `json:"validation_issues,omitempty"`
}

type TaskPermissionGrant struct {
	WorkspaceMode      string `json:"workspace_mode,omitempty"`
	CLIPermission      string `json:"cli_permission,omitempty"`
	EmitTasks          *bool  `json:"emit_tasks,omitempty"`
	ApprovalOnStart    *bool  `json:"approval_on_start,omitempty"`
	ApprovalOnComplete *bool  `json:"approval_on_complete,omitempty"`
}

type TaskRuntimeOverride struct {
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
}

type TaskSummary struct {
	ID              string               `json:"id"`
	RootID          string               `json:"root_id"`
	ParentID        string               `json:"parent_id,omitempty"`
	HopCount        int                  `json:"hop_count"`
	Type            string               `json:"type"`
	Title           string               `json:"title"`
	ProjectRoot     string               `json:"project_root"`
	ProjectName     string               `json:"project_name,omitempty"`
	GroupID         string               `json:"group_id,omitempty"`
	TaskGroupID     string               `json:"task_group_id,omitempty"`
	TargetBotID     string               `json:"target_bot_id,omitempty"`
	AssignedBotID   string               `json:"assigned_bot_id,omitempty"`
	AssignedCLI     string               `json:"assigned_cli,omitempty"`
	Status          string               `json:"status"`
	WaitingReason   string               `json:"waiting_reason,omitempty"`
	ActiveRunID     string               `json:"active_run_id,omitempty"`
	ActiveSessionID string               `json:"active_session_id,omitempty"`
	BranchName      string               `json:"branch_name,omitempty"`
	ResultSummary   string               `json:"result_summary,omitempty"`
	Deliverables    map[string]string    `json:"deliverables,omitempty"`
	DependsOn       []string             `json:"depends_on,omitempty"`
	DependsMode     string               `json:"depends_mode,omitempty"`
	OpenAskCount    int                  `json:"open_ask_count,omitempty"`
	CreatedBy       string               `json:"created_by"`
	Archived        bool                 `json:"archived,omitempty"`
	CreatedAt       int64                `json:"created_at"`
	UpdatedAt       int64                `json:"updated_at"`
	RuntimeOverride *TaskRuntimeOverride `json:"runtime_override,omitempty"`
}

type TaskRunSummary struct {
	ID           string `json:"id"`
	TaskID       string `json:"task_id"`
	BotID        string `json:"bot_id"`
	Attempt      int    `json:"attempt"`
	AgentType    string `json:"agent_type"`
	SessionID    string `json:"session_id,omitempty"`
	WorktreePath string `json:"worktree_path,omitempty"`
	BranchName   string `json:"branch_name,omitempty"`
	Status       string `json:"status"`
	ErrorMsg     string `json:"error_msg,omitempty"`
	StartedAt    int64  `json:"started_at"`
	FinishedAt   int64  `json:"finished_at,omitempty"`
}

type TaskEventItem struct {
	ID        int64          `json:"id"`
	TaskID    string         `json:"task_id"`
	RunID     string         `json:"run_id,omitempty"`
	Seq       int            `json:"seq"`
	Kind      string         `json:"kind"`
	Summary   string         `json:"summary"`
	Detail    map[string]any `json:"detail,omitempty"`
	CreatedAt int64          `json:"created_at"`
}

const (
	// AskKindRuntimeInteraction marks a TaskAskItem bridged from a live runtime PendingInteraction.
	AskKindRuntimeInteraction = "runtime_interaction"
)

type TaskAskItem struct {
	ID          string              `json:"id"`
	TaskID      string              `json:"task_id"`
	RunID       string              `json:"run_id,omitempty"`
	Kind        string              `json:"kind"` // approval_start | approval_complete | bot_question | gate_exhausted | bot_untrusted | human_finish | runtime_interaction
	Prompt      string              `json:"prompt"`
	Options     []string            `json:"options,omitempty"`
	Context     map[string]any      `json:"context,omitempty"`
	Status      string              `json:"status"` // open | resolved | expired
	Resolution  map[string]any      `json:"resolution,omitempty"`
	ResolvedBy  string              `json:"resolved_by,omitempty"`
	CreatedAt   int64               `json:"created_at"`
	ResolvedAt  int64               `json:"resolved_at,omitempty"`
	Interaction *PendingInteraction `json:"interaction,omitempty"`
}

type ListTasksRequest struct {
	Scope           string `json:"scope,omitempty"` // all | global | project
	ProjectRoot     string `json:"project_root,omitempty"`
	GroupID         string `json:"group_id,omitempty"`
	TaskGroupID     string `json:"task_group_id,omitempty"`
	BotID           string `json:"bot_id,omitempty"`
	Status          string `json:"status,omitempty"`
	RootID          string `json:"root_id,omitempty"`
	IncludeArchived bool   `json:"include_archived,omitempty"`
	Limit           int    `json:"limit,omitempty"`
}

type ListTasksResponse struct {
	MachineID string        `json:"machine_id"`
	Tasks     []TaskSummary `json:"tasks"`
	OpenAsks  []TaskAskItem `json:"open_asks"`
}

type GetTaskDetailRequest struct {
	TaskID string `json:"task_id"`
}

type TaskDetailResponse struct {
	MachineID       string               `json:"machine_id"`
	Task            TaskSummary          `json:"task"`
	Fields          map[string]any       `json:"fields,omitempty"`
	BodyMD          string               `json:"body_md"`
	PermissionGrant *TaskPermissionGrant `json:"permission_grant,omitempty"`
	Runs            []TaskRunSummary     `json:"runs"`
	Events          []TaskEventItem      `json:"events"`
	Asks            []TaskAskItem        `json:"asks"`
	Children        []TaskSummary        `json:"children,omitempty"`
}

type CreateTaskRequest struct {
	Type            string               `json:"type"`
	Title           string               `json:"title"`
	ProjectRoot     string               `json:"project_root,omitempty"`
	TaskGroupID     string               `json:"task_group_id,omitempty"`
	TargetBotID     string               `json:"target_bot_id,omitempty"`
	Fields          map[string]any       `json:"fields,omitempty"`
	BodyMD          string               `json:"body_md,omitempty"`
	DependsOn       []string             `json:"depends_on,omitempty"`
	DependsMode     string               `json:"depends_mode,omitempty"`
	PermissionGrant *TaskPermissionGrant `json:"permission_grant,omitempty"`
	RuntimeOverride *TaskRuntimeOverride `json:"runtime_override,omitempty"`
}

type CancelTaskRequest struct {
	TaskID string `json:"task_id"`
	Reason string `json:"reason,omitempty"`
}

type RetryTaskRequest struct {
	TaskID string `json:"task_id"`
}

type ResumeTaskRequest struct {
	TaskID string `json:"task_id"`
	Note   string `json:"note,omitempty"`
}

type ResolveTaskAskRequest struct {
	AskID       string              `json:"ask_id"`
	Decision    string              `json:"decision"` // approve | reject | cancel | reply
	Note        string              `json:"note,omitempty"`
	OptionID    string              `json:"option_id,omitempty"`
	Answers     map[string][]string `json:"answers,omitempty"`
	CustomTexts map[string]string   `json:"custom_texts,omitempty"`
}

type TrustBotRequest struct {
	ScopeRoot  string `json:"scope_root,omitempty"`
	BotID      string `json:"bot_id"`
	ConfigHash string `json:"config_hash,omitempty"`
	Enabled    *bool  `json:"enabled,omitempty"`
}

type SetBotEnabledRequest struct {
	ScopeRoot string `json:"scope_root,omitempty"`
	BotID     string `json:"bot_id"`
	Enabled   bool   `json:"enabled"`
}

type InitBotPackRequest struct {
	ScopeRoot string `json:"scope_root,omitempty"`
	Pack      string `json:"pack"` // solo | dev-pr-flow | cron-ops | pr-ci-hardened | feature-branch-flow
	AutoTrust bool   `json:"auto_trust,omitempty"`
}

type WorktreeInfo struct {
	TaskID       string `json:"task_id"`
	TaskTitle    string `json:"task_title,omitempty"`
	TaskStatus   string `json:"task_status,omitempty"`
	BotID        string `json:"bot_id,omitempty"`
	ProjectRoot  string `json:"project_root"`
	WorktreePath string `json:"worktree_path"`
	BranchName   string `json:"branch_name"`
	ExistsOnDisk bool   `json:"exists_on_disk"`
	CreatedAt    int64  `json:"created_at"`
	RetainUntil  int64  `json:"retain_until,omitempty"`
}

type ListWorktreesRequest struct {
	ProjectRoot string `json:"project_root,omitempty"`
}

type ListWorktreesResponse struct {
	MachineID string         `json:"machine_id"`
	Worktrees []WorktreeInfo `json:"worktrees"`
}

type CleanupWorktreeRequest struct {
	WorktreePath string `json:"worktree_path"`
	ProjectRoot  string `json:"project_root,omitempty"`
	Force        bool   `json:"force,omitempty"`
}

type GetBotMemoryRequest struct {
	ScopeRoot string `json:"scope_root,omitempty"`
	BotID     string `json:"bot_id"`
}

type BotMemoryResponse struct {
	ScopeRoot string `json:"scope_root"`
	BotID     string `json:"bot_id"`
	Path      string `json:"path"`
	Content   string `json:"content"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
}

type SaveBotMemoryRequest struct {
	ScopeRoot string `json:"scope_root,omitempty"`
	BotID     string `json:"bot_id"`
	Content   string `json:"content"`
}

type GetTaskMetricsRequest struct {
	ProjectRoot string `json:"project_root,omitempty"`
	WindowHours int    `json:"window_hours,omitempty"`
}

type TaskMetricsResponse struct {
	MachineID       string         `json:"machine_id"`
	ProjectRoot     string         `json:"project_root,omitempty"`
	TotalTasks      int            `json:"total_tasks"`
	CompletedTasks  int            `json:"completed_tasks"`
	FailedTasks     int            `json:"failed_tasks"`
	CancelledTasks  int            `json:"cancelled_tasks"`
	RunningTasks    int            `json:"running_tasks"`
	QueuedTasks     int            `json:"queued_tasks"`
	NeedsYouTasks   int            `json:"needs_you_tasks"`
	SuccessRatePct  float64        `json:"success_rate_pct"`
	AvgDurationSec  float64        `json:"avg_duration_sec"`
	GateRuns        int            `json:"gate_runs"`
	GateFailures    int            `json:"gate_failures"`
	GateBlockPct    float64        `json:"gate_block_pct"`
	ByBot           map[string]int `json:"by_bot,omitempty"`
	ByStatus        map[string]int `json:"by_status,omitempty"`
	ArchivedCount   int            `json:"archived_count"`
}

type ArchiveTasksRequest struct {
	ProjectRoot    string `json:"project_root,omitempty"`
	OlderThanHours int    `json:"older_than_hours,omitempty"`
	PurgeArchived  bool   `json:"purge_archived,omitempty"`
}

type ArchiveTasksResponse struct {
	Archived       int `json:"archived"`
	ArchivedGroups int `json:"archived_groups,omitempty"`
	Purged         int `json:"purged"`
}

// TaskAskOpenedEvent is emitted ephemerally over WSS (and optionally pushed offline via Hub notifier).
type TaskAskOpenedEvent struct {
	MachineID   string      `json:"machine_id"`
	MachineName string      `json:"machine_name,omitempty"`
	ProjectName string      `json:"project_name,omitempty"`
	TaskTitle   string      `json:"task_title"`
	Ask         TaskAskItem `json:"ask"`
	Notify      bool        `json:"notify,omitempty"`
}

// TaskChainCompletedEvent is emitted when all tasks under a root_id reach terminal states.
type TaskChainCompletedEvent struct {
	MachineID   string `json:"machine_id"`
	MachineName string `json:"machine_name,omitempty"`
	ProjectName string `json:"project_name,omitempty"`
	RootID      string `json:"root_id"`
	Title       string `json:"title"`
	Status      string `json:"status"` // completed | failed
	TaskCount   int    `json:"task_count"`
	Notify      bool   `json:"notify,omitempty"`
}

// ---- Lightweight Task Groups & Bot Capability Schema ----

type TaskGroupCounts struct {
	Total           int `json:"total"`
	Staged          int `json:"staged,omitempty"`
	PendingApproval int `json:"pending_approval,omitempty"`
	Ready           int `json:"ready,omitempty"`
	Running         int `json:"running,omitempty"`
	GateChecking    int `json:"gate_checking,omitempty"`
	NeedsYou        int `json:"needs_you,omitempty"`
	Completed       int `json:"completed,omitempty"`
	Failed          int `json:"failed,omitempty"`
	Cancelled       int `json:"cancelled,omitempty"`
}

type TaskGroupSummary struct {
	ID            string          `json:"id"`
	MachineID     string          `json:"machine_id,omitempty"`
	MachineName   string          `json:"machine_name,omitempty"`
	ProjectRoot   string          `json:"project_root"`
	ProjectName   string          `json:"project_name,omitempty"`
	Title         string          `json:"title"`
	Description   string          `json:"description,omitempty"`
	Status        string          `json:"status"` // draft | pending_approval | active | paused | archived
	DerivedStatus string          `json:"derived_status,omitempty"`
	Context       map[string]any  `json:"context,omitempty"`
	BotLimits     map[string]int  `json:"bot_limits,omitempty"`
	Counts        TaskGroupCounts `json:"counts"`
	CreatedBy     string          `json:"created_by"`
	CreatedAt     int64           `json:"created_at"`
	UpdatedAt     int64           `json:"updated_at"`
	Notify        bool            `json:"notify,omitempty"`
}

type ListTaskGroupsRequest struct {
	Scope           string `json:"scope,omitempty"` // all | global | project
	ProjectRoot     string `json:"project_root,omitempty"`
	Status          string `json:"status,omitempty"`
	IncludeArchived bool   `json:"include_archived,omitempty"`
}

type ListTaskGroupsResponse struct {
	MachineID string             `json:"machine_id"`
	Groups    []TaskGroupSummary `json:"groups"`
}

type GetTaskGroupDetailRequest struct {
	TaskGroupID string `json:"task_group_id"`
}

type TaskGroupDetailResponse struct {
	MachineID string           `json:"machine_id"`
	Group     TaskGroupSummary `json:"group"`
	Tasks     []TaskSummary    `json:"tasks"`
}

type CreateTaskGroupRequest struct {
	ProjectRoot string         `json:"project_root,omitempty"`
	Title       string         `json:"title"`
	Description string         `json:"description,omitempty"`
	Context     map[string]any `json:"context,omitempty"`
	BotLimits   map[string]int `json:"bot_limits,omitempty"`
	Draft       bool           `json:"draft,omitempty"`
}

type ApproveTaskGroupRequest struct {
	TaskGroupID string         `json:"task_group_id"`
	Decision    string         `json:"decision"` // approve | cancel
	BotLimits   map[string]int `json:"bot_limits,omitempty"`
	Note        string         `json:"note,omitempty"`
}

type UpdateTaskGroupRequest struct {
	TaskGroupID string         `json:"task_group_id"`
	Status      string         `json:"status,omitempty"` // active | paused
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description,omitempty"`
	BotLimits   map[string]int `json:"bot_limits,omitempty"`
}

type CancelTaskGroupRequest struct {
	TaskGroupID string `json:"task_group_id"`
	Reason      string `json:"reason,omitempty"`
}

type ArchiveTaskGroupRequest struct {
	TaskGroupID string `json:"task_group_id"`
}

type BotSchemaEntry struct {
	Name         string `json:"name"`
	Description  string `json:"description"`
	RequiresGit  bool   `json:"requires_git,omitempty"`
	ImplicitLock string `json:"implicit_lock,omitempty"`
}

type BotSchemaResponse struct {
	Version          string           `json:"version"`
	WorkspaceModes   []BotSchemaEntry `json:"workspace_modes"`
	CLIPermissions   []BotSchemaEntry `json:"cli_permissions"`
	LockPlaceholders []BotSchemaEntry `json:"lock_placeholders"`
	DependsModes     []BotSchemaEntry `json:"depends_modes"`
	StarterPacks     []BotSchemaEntry `json:"starter_packs"`
}
