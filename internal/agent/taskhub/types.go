package taskhub

import (
	"strings"

	"github.com/66Ronghua99/Hydra/internal/protocol"
)

const (
	TaskStatusStaged          = "staged"
	TaskStatusPendingApproval = "pending_approval"
	TaskStatusReady           = "ready"
	TaskStatusRunning         = "running"
	TaskStatusGateChecking    = "gate_checking"
	TaskStatusNeedsYou        = "needs_you"
	TaskStatusCompleted       = "completed"
	TaskStatusFailed          = "failed"
	TaskStatusCancelled       = "cancelled"

	RunStatusRunning     = "running"
	RunStatusCompleted   = "completed"
	RunStatusFailed      = "failed"
	RunStatusInterrupted = "interrupted"
	RunStatusCancelled   = "cancelled"

	AskKindApprovalStart      = "approval_start"
	AskKindApprovalComplete   = "approval_complete"
	AskKindBotQuestion        = "bot_question"
	AskKindGateExhausted      = "gate_exhausted"
	AskKindBotUntrusted       = "bot_untrusted"
	AskKindHumanFinish        = "human_finish"
	AskKindRuntimeInteraction = protocol.AskKindRuntimeInteraction

	AskStatusOpen     = "open"
	AskStatusResolved = "resolved"
	AskStatusExpired  = "expired"

	TrustStatusTrusted   = "trusted"
	TrustStatusUntrusted = "untrusted"
	TrustStatusModified  = "modified"

	WorkspaceNone            = "none"
	WorkspaceReadOnly        = "readonly"
	WorkspaceInheritWorktree = "inherit_worktree"
	WorkspaceWorktree        = "worktree"
	WorkspaceBranchWorktree  = "branch_worktree"
	WorkspaceDirect          = "direct"

	TaskGroupStatusDraft           = "draft"
	TaskGroupStatusPendingApproval = "pending_approval"
	TaskGroupStatusActive          = "active"
	TaskGroupStatusPaused          = "paused"
	TaskGroupStatusArchived        = "archived"

	RetryStrategyResume = "resume"
	RetryStrategyFresh  = "fresh"

	DependsModeTask  = "task"
	DependsModeChain = "chain"

	CLIPermDefault        = "default"
	CLIPermWorkspaceWrite = "workspace-write"
	CLIPermFullAccess     = "full-access"

	DefaultTaskTypeGeneral = "general.task"
	DefaultTaskTypeFinish  = "finish"
	HumanConsumerID        = "human"

	MaxEventDetailBytes = 4096
)

type TaskFieldSpec struct {
	Type        string   `yaml:"type" json:"type"`
	Required    bool     `yaml:"required,omitempty" json:"required,omitempty"`
	Default     any      `yaml:"default,omitempty" json:"default,omitempty"`
	Values      []string `yaml:"values,omitempty" json:"values,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
}

type TaskTypeSpec struct {
	Name        string                   `yaml:"-" json:"name"`
	ScopeRoot   string                   `yaml:"-" json:"scope_root"`
	Description string                   `yaml:"description,omitempty" json:"description,omitempty"`
	Fields      map[string]TaskFieldSpec `yaml:"fields,omitempty" json:"fields,omitempty"`
}

type TaskTypesFile struct {
	Version int                     `yaml:"version"`
	Types   map[string]TaskTypeSpec `yaml:"types"`
}

type BotRuntimeSpec struct {
	CLI        string `yaml:"cli" json:"cli"`
	Model      string `yaml:"model,omitempty" json:"model,omitempty"`
	Effort     string `yaml:"effort,omitempty" json:"effort,omitempty"`
	AgentMode  string `yaml:"agent_mode,omitempty" json:"agent_mode,omitempty"`
	TimeoutSec int    `yaml:"timeout_sec,omitempty" json:"timeout_sec,omitempty"`
}

type BotWorkspaceSpec struct {
	Mode            string   `yaml:"mode" json:"mode"`
	BranchField     string   `yaml:"branch_field,omitempty" json:"branch_field,omitempty"`
	CreateFromField string   `yaml:"create_from_field,omitempty" json:"create_from_field,omitempty"`
	SharedPaths     []string `yaml:"shared_paths,omitempty" json:"shared_paths,omitempty"`
	RetainHours     int      `yaml:"retain_hours,omitempty" json:"retain_hours,omitempty"`
}

type BotActionsSpec struct {
	EmitTasks   bool `yaml:"emit_tasks" json:"emit_tasks"`
	NotifyOwner bool `yaml:"notify_owner" json:"notify_owner"`
}

type BotApprovalSpec struct {
	OnStart    bool `yaml:"on_start" json:"on_start"`
	OnComplete bool `yaml:"on_complete" json:"on_complete"`
}

type BotPermissionsSpec struct {
	CLIPermission string          `yaml:"cli_permission" json:"cli_permission"`
	Actions       BotActionsSpec  `yaml:"actions" json:"actions"`
	Approval      BotApprovalSpec `yaml:"approval" json:"approval"`
}

type CommandGateSpec struct {
	Name       string `yaml:"name" json:"name"`
	Cmd        string `yaml:"cmd" json:"cmd"`
	TimeoutSec int    `yaml:"timeout_sec,omitempty" json:"timeout_sec,omitempty"`
}

type BotGatesSpec struct {
	Commands []CommandGateSpec `yaml:"commands,omitempty" json:"commands,omitempty"`
}

type CronTriggerSpec struct {
	ID            string         `yaml:"id" json:"id"`
	Schedule      string         `yaml:"schedule" json:"schedule"`
	Timezone      string         `yaml:"timezone,omitempty" json:"timezone,omitempty"`
	TaskType      string         `yaml:"task_type" json:"task_type"`
	Title         string         `yaml:"title" json:"title"`
	Fields        map[string]any `yaml:"fields,omitempty" json:"fields,omitempty"`
	BodyMD        string         `yaml:"body_md,omitempty" json:"body_md,omitempty"`
	SkipIfRunning *bool          `yaml:"skip_if_running,omitempty" json:"skip_if_running,omitempty"`
}

func (c CronTriggerSpec) EffectiveSkipIfRunning() bool {
	if c.SkipIfRunning == nil {
		return true
	}
	return *c.SkipIfRunning
}

type ResourceLockSpec struct {
	Key   string `yaml:"key" json:"key"`
	Limit int    `yaml:"limit,omitempty" json:"limit,omitempty"`
}

func (r ResourceLockSpec) EffectiveLimit() int {
	if r.Limit <= 0 {
		return 1
	}
	return r.Limit
}

type BotBudgetSpec struct {
	MaxConcurrency int                `yaml:"max_concurrency,omitempty" json:"max_concurrency,omitempty"`
	MaxRetries     int                `yaml:"max_retries,omitempty" json:"max_retries,omitempty"`
	RetryStrategy  string             `yaml:"retry_strategy,omitempty" json:"retry_strategy,omitempty"`
	MaxHops        int                `yaml:"max_hops,omitempty" json:"max_hops,omitempty"`
	MaxQueued      int                `yaml:"max_queued,omitempty" json:"max_queued,omitempty"`
	RateLimitPerHr int                `yaml:"rate_limit_per_hour,omitempty" json:"rate_limit_per_hour,omitempty"`
	Locks          []ResourceLockSpec `yaml:"locks,omitempty" json:"locks,omitempty"`
}

func (b BotBudgetSpec) EffectiveConcurrency() int {
	if b.MaxConcurrency <= 0 {
		return 1
	}
	return b.MaxConcurrency
}

func (b BotBudgetSpec) EffectiveRetryStrategy() string {
	if strings.EqualFold(strings.TrimSpace(b.RetryStrategy), RetryStrategyFresh) {
		return RetryStrategyFresh
	}
	return RetryStrategyResume
}

type BotSpec struct {
	ID          string             `yaml:"id" json:"id"`
	Name        string             `yaml:"name" json:"name"`
	Description string             `yaml:"description,omitempty" json:"description,omitempty"`
	Enabled     *bool              `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Accepts     []string           `yaml:"accepts" json:"accepts"`
	Emits       []string           `yaml:"emits,omitempty" json:"emits,omitempty"`
	Runtime     BotRuntimeSpec     `yaml:"runtime" json:"runtime"`
	Workspace   BotWorkspaceSpec   `yaml:"workspace" json:"workspace"`
	Permissions BotPermissionsSpec `yaml:"permissions" json:"permissions"`
	Gates       BotGatesSpec       `yaml:"gates,omitempty" json:"gates,omitempty"`
	Triggers    []CronTriggerSpec  `yaml:"triggers,omitempty" json:"triggers,omitempty"`
	Budget      BotBudgetSpec      `yaml:"budget,omitempty" json:"budget,omitempty"`

	// Loaded runtime metadata (not parsed from YAML)
	ScopeRoot  string `yaml:"-" json:"scope_root"`
	DirPath    string `yaml:"-" json:"-"`
	SoulMD     string `yaml:"-" json:"-"`
	MemoryPath string `yaml:"-" json:"-"`
	ConfigHash string `yaml:"-" json:"config_hash"`
}

func (b BotSpec) DefaultEnabled() bool {
	if b.Enabled == nil {
		return true
	}
	return *b.Enabled
}

type BotGroup struct {
	ID         string                  `json:"id"`
	ScopeRoot  string                  `json:"scope_root"`
	Name       string                  `json:"name"`
	EntryTypes []string                `json:"entry_types"`
	BotIDs     []string                `json:"bot_ids"`
	Edges      []protocol.BotGroupEdge `json:"edges"`
	HasCycle   bool                    `json:"has_cycle,omitempty"`
}

type ScopeRegistry struct {
	ScopeRoot string
	IsGitRepo bool
	TaskTypes map[string]TaskTypeSpec
	Bots      map[string]BotSpec
	Groups    []BotGroup
	BotGroup  map[string]string // botID -> groupID
}

type ValidationReport struct {
	Valid    bool
	Errors   []string
	Warnings []string
	BotErrs  map[string]string
}

type TaskGroup struct {
	ID          string         `json:"id"`
	ProjectRoot string         `json:"project_root"`
	Title       string         `json:"title"`
	Description string         `json:"description,omitempty"`
	Status      string         `json:"status"`
	Context     map[string]any `json:"context,omitempty"`
	BotLimits   map[string]int `json:"bot_limits,omitempty"`
	CreatedBy   string         `json:"created_by"`
	CreatedAt   int64          `json:"created_at"`
	UpdatedAt   int64          `json:"updated_at"`
}

type TaskGroupFilter struct {
	Scope           string // all | global | project
	ProjectRoot     string
	Status          string
	IncludeArchived bool
	Limit           int
}

type Task struct {
	ID              string                        `json:"id"`
	RootID          string                        `json:"root_id"`
	ParentID        string                        `json:"parent_id,omitempty"`
	HopCount        int                           `json:"hop_count"`
	ExtraHops       int                           `json:"extra_hops,omitempty"`
	Type            string                        `json:"type"`
	Title           string                        `json:"title"`
	ProjectRoot     string                        `json:"project_root"`
	GroupID         string                        `json:"group_id,omitempty"`
	TaskGroupID     string                        `json:"task_group_id,omitempty"`
	TargetBotID     string                        `json:"target_bot_id,omitempty"`
	AssignedBotID   string                        `json:"assigned_bot_id,omitempty"`
	AssignedCLI     string                        `json:"assigned_cli,omitempty"`
	Status          string                        `json:"status"`
	Fields          map[string]any                `json:"fields,omitempty"`
	BodyMD          string                        `json:"body_md"`
	PermissionGrant *protocol.TaskPermissionGrant `json:"permission_grant,omitempty"`
	RuntimeOverride *protocol.TaskRuntimeOverride `json:"runtime_override,omitempty"`
	DependsOn       []string                      `json:"depends_on,omitempty"`
	DependsMode     string                        `json:"depends_mode,omitempty"`
	NextAttemptMode string                        `json:"-"`
	ResumeNote      string                        `json:"-"`
	Superseded      bool                          `json:"-"`
	ResultSummary   string                        `json:"result_summary,omitempty"`
	Deliverables    map[string]string             `json:"deliverables,omitempty"`
	ActiveRunID     string                        `json:"active_run_id,omitempty"`
	ActiveSessionID string                        `json:"active_session_id,omitempty"`
	BranchName      string                        `json:"branch_name,omitempty"`
	CreatedBy       string                        `json:"created_by"`
	Archived        bool                          `json:"archived,omitempty"`
	CreatedAt       int64                         `json:"created_at"`
	UpdatedAt       int64                         `json:"updated_at"`
}

type TaskRun struct {
	ID                string `json:"id"`
	TaskID            string `json:"task_id"`
	BotID             string `json:"bot_id"`
	Attempt           int    `json:"attempt"`
	AgentType         string `json:"agent_type"`
	SessionID         string `json:"session_id,omitempty"`
	WorktreePath      string `json:"worktree_path,omitempty"`
	WorktreeInherited bool   `json:"worktree_inherited,omitempty"`
	BranchName        string `json:"branch_name,omitempty"`
	Status            string `json:"status"`
	ErrorMsg          string `json:"error_msg,omitempty"`
	CheckpointJSON    string `json:"-"`
	StartedAt         int64  `json:"started_at"`
	FinishedAt        int64  `json:"finished_at,omitempty"`
}

// RunCheckpoint persists non-secret runtime metadata for an active Bot run in
// task_runs.checkpoint_json so agent-server can selectively rehydrate surviving
// broker-backed Bot runs across restarts. Raw run tokens are NEVER persisted in
// SQLite; only TokenSHA256 and TokenFile are stored.
type RunCheckpoint struct {
	TokenSHA256        string            `json:"token_sha256"`
	TokenFile          string            `json:"token_file"`
	EphemeralDir       string            `json:"ephemeral_dir,omitempty"`
	ScopeRoot          string            `json:"scope_root,omitempty"`
	RootID             string            `json:"root_id,omitempty"`
	HopCount           int               `json:"hop_count,omitempty"`
	MaxHops            int               `json:"max_hops,omitempty"`
	CanEmit            bool              `json:"can_emit,omitempty"`
	AllowedEmits       []string          `json:"allowed_emits,omitempty"`
	CanNotify          bool              `json:"can_notify,omitempty"`
	WorkDir            string            `json:"work_dir,omitempty"`
	WorkspaceMode      string            `json:"workspace_mode,omitempty"`
	WorktreeInherited  bool              `json:"worktree_inherited,omitempty"`
	VerifyCleanTree    bool              `json:"verify_clean_tree,omitempty"`
	BaselineGitHEAD    string            `json:"baseline_git_head,omitempty"`
	BaselineGitStatus  string            `json:"baseline_git_status,omitempty"`
	ProjectRoot        string            `json:"project_root,omitempty"`
	BranchName         string            `json:"branch_name,omitempty"`
	GateCommands       []CommandGateSpec `json:"gate_commands,omitempty"`
	ApprovalOnComplete bool              `json:"approval_on_complete,omitempty"`
	MaxRetries         int               `json:"max_retries,omitempty"`
	ReminderSent       bool              `json:"reminder_sent,omitempty"`
	DeadlineUnix       int64             `json:"deadline_unix,omitempty"`
}

type TaskEvent struct {
	ID        int64          `json:"id"`
	TaskID    string         `json:"task_id"`
	RunID     string         `json:"run_id,omitempty"`
	Seq       int            `json:"seq"`
	Kind      string         `json:"kind"`
	Summary   string         `json:"summary"`
	Detail    map[string]any `json:"detail,omitempty"`
	CreatedAt int64          `json:"created_at"`
}

type TaskAsk struct {
	ID         string         `json:"id"`
	TaskID     string         `json:"task_id"`
	RunID      string         `json:"run_id,omitempty"`
	Kind       string         `json:"kind"`
	Prompt     string         `json:"prompt"`
	Options    []string       `json:"options,omitempty"`
	Context    map[string]any `json:"context,omitempty"`
	Status     string         `json:"status"`
	Resolution map[string]any `json:"resolution,omitempty"`
	ResolvedBy string         `json:"resolved_by,omitempty"`
	CreatedAt  int64          `json:"created_at"`
	ResolvedAt int64          `json:"resolved_at,omitempty"`
}

type BotTrustRecord struct {
	ScopeRoot   string
	BotID       string
	TrustedHash string
	Enabled     bool
	TrustedBy   string
	TrustedAt   int64
}

type CronCursor struct {
	ScopeRoot   string
	BotID       string
	TriggerID   string
	LastFiredAt int64
	LastTaskID  string
}

type TaskFilter struct {
	Scope           string // all | global | project
	ProjectRoot     string
	GroupID         string
	TaskGroupID     string
	BotID           string
	Status          string
	RootID          string
	IncludeArchived bool
	Limit           int
}

func IsTerminalTaskStatus(status string) bool {
	return status == TaskStatusCompleted || status == TaskStatusFailed || status == TaskStatusCancelled
}

func IsValidTaskGroupStatus(status string) bool {
	switch status {
	case TaskGroupStatusDraft,
		TaskGroupStatusPendingApproval,
		TaskGroupStatusActive,
		TaskGroupStatusPaused,
		TaskGroupStatusArchived:
		return true
	default:
		return false
	}
}
