package protocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
)

type ErrorCode string

const (
	ErrInvalidSignature ErrorCode = "ERR_INVALID_SIGNATURE"
	ErrClockSkew        ErrorCode = "ERR_CLOCK_SKEW"
	ErrReplayNonce      ErrorCode = "ERR_REPLAY_NONCE"
	ErrMachineReadOnly  ErrorCode = "ERR_MACHINE_READONLY"
	ErrMachineOffline   ErrorCode = "ERR_MACHINE_OFFLINE"
	ErrPathForbidden    ErrorCode = "ERR_PATH_FORBIDDEN"
	ErrSessionBusy      ErrorCode = "ERR_SESSION_BUSY"
	ErrUnauthorized     ErrorCode = "ERR_UNAUTHORIZED"
	ErrBadRequest         ErrorCode = "ERR_BAD_REQUEST"
	ErrNotFound           ErrorCode = "ERR_NOT_FOUND"
	ErrInternal           ErrorCode = "ERR_INTERNAL"
	ErrUpdateInProgress   ErrorCode = "ERR_UPDATE_IN_PROGRESS"
	ErrUpdateNotSupported ErrorCode = "ERR_UPDATE_NOT_SUPPORTED"
)

const (
	FrameTypeRPCRequest    = "rpc_request"
	FrameTypeRPCResponse   = "rpc_response"
	FrameTypeEvent         = "event"
	FrameTypeAuthChallenge = "auth_challenge"
	FrameTypeAuthResponse  = "auth_response"
	FrameTypeAuthOK        = "auth_ok"
)

const (
	ActionSendPrompt         = "send_prompt"
	ActionCreateSession      = "create_session"
	ActionAbortSession       = "abort_session"
	ActionTmuxSendKeys       = "tmux_send_keys"
	ActionSetMachineMode     = "set_machine_mode"
	ActionSetSessionConfig   = "set_session_config"
	ActionRespondInteraction = "respond_interaction"
	ActionTakeoverNative     = "takeover_native"
	ActionRewindSession        = "rewind_session"
	ActionForkSession          = "fork_session"
	ActionCancelQueuedPrompt   = "cancel_queued_prompt"
	ActionInsertQueuedPrompt   = "insert_queued_prompt"

	EventSessionQueueUpdated = "session.queue_updated"

	ActionListSessions        = "list_sessions_summary"
	ActionReadMessages        = "read_messages"
	ActionMarkRead            = "mark_read"
	ActionSetWatch            = "set_watch"
	ActionSetPin              = "set_pin"
	ActionDismissError        = "dismiss_error"
	ActionGitDiff             = "git_diff"
	ActionCheckpointDiff      = "checkpoint_diff"
	ActionFileTree            = "file_tree"
	ActionFileRead            = "file_read"
	ActionFileSearch          = "file_search"
	ActionListDirs            = "list_dirs"
	ActionTmuxTail            = "tmux_tail"
	ActionGetCLICatalog       = "get_cli_catalog"
	ActionGetSessionLiveState = "get_session_live_state"

	// Task Hub read actions
	ActionListBots               = "list_bots"
	ActionListTasks              = "list_tasks"
	ActionGetTaskDetail          = "get_task_detail"
	ActionListWorktrees          = "list_worktrees"
	ActionGetBotMemory           = "get_bot_memory"
	ActionGetTaskMetrics         = "get_task_metrics"
	ActionGetMachineSkillsStatus = "get_machine_skills_status"
	ActionListTaskGroups         = "list_task_groups"
	ActionGetTaskGroupDetail     = "get_task_group_detail"
	ActionGetBotSchema           = "get_bot_schema"

	// Task Hub signed write actions
	ActionCreateTask             = "create_task"
	ActionCancelTask             = "cancel_task"
	ActionRetryTask              = "retry_task"
	ActionResumeTask             = "resume_task"
	ActionResolveTaskAsk         = "resolve_task_ask"
	ActionTrustBot               = "trust_bot"
	ActionSetBotEnabled          = "set_bot_enabled"
	ActionInitBotPack            = "init_bot_pack"
	ActionCleanupWorktree        = "cleanup_worktree"
	ActionSaveBotMemory          = "save_bot_memory"
	ActionArchiveTasks           = "archive_tasks"
	ActionSyncMachineSkills      = "sync_machine_skills"
	ActionUninstallMachineSkills = "uninstall_machine_skills"
	ActionCreateTaskGroup        = "create_task_group"
	ActionApproveTaskGroup       = "approve_task_group"
	ActionUpdateTaskGroup        = "update_task_group"
	ActionCancelTaskGroup        = "cancel_task_group"
	ActionArchiveTaskGroup       = "archive_task_group"

	// Task Hub ephemeral live events
	EventTaskUpdated        = "task.updated"
	EventTaskEventAppended  = "task.event"
	EventTaskAskOpened      = "task.ask"
	EventTaskChainCompleted = "task.chain_completed"
	EventBotRegistryUpdated = "bot.registry"
	EventTaskGroupUpdated   = "task_group.updated"

	// Self-update & fleet rollout actions and events
	ActionSelfUpdate         = "self_update"
	ActionHubSelfUpdate      = "hub_self_update"
	EventFleetUpdateProgress = "system.fleet_update"

	// Network acceleration config actions
	ActionGetMachineNetworkConfig = "get_machine_network_config"
	ActionSetMachineNetworkConfig = "set_machine_network_config"
	ActionSetHubNetworkConfig     = "set_hub_network_config"

	// CLI Account Manager read actions
	ActionListCLIAccounts   = "list_cli_accounts"
	ActionGetCLILoginStatus = "get_cli_login_status"

	// CLI Account Manager signed write actions
	ActionStartCLILogin      = "start_cli_login"
	ActionSubmitCLILoginCode = "submit_cli_login_code"
	ActionCancelCLILogin     = "cancel_cli_login"
	ActionSwitchCLIAccount   = "switch_cli_account"
	ActionRefreshCLIAccount  = "refresh_cli_account"
	ActionUpdateCLIAccount   = "update_cli_account"
	ActionDeleteCLIAccount   = "delete_cli_account"

	// CLI Account Manager ephemeral live events
	EventCLIAccountUpdated = "cli_account.updated"
	EventCLILoginUpdated   = "cli_account.login_updated"

	// Coworkers & Workrooms read actions
	ActionListCoworkers = "list_coworkers"
	ActionGetCoworker   = "get_coworker"
	ActionListWorkrooms = "list_workrooms"
	ActionGetWorkroom   = "get_workroom"

	// Coworkers & Workrooms signed write actions
	ActionCreateCoworker        = "create_coworker"
	ActionUpdateCoworker        = "update_coworker"
	ActionDeleteCoworker        = "delete_coworker"
	ActionTrustCoworker         = "trust_coworker"
	ActionAIDraftCoworker       = "ai_draft_coworker"
	ActionCancelCoworkerDraft   = "cancel_coworker_draft"
	ActionDismissCoworkerDraft  = "dismiss_coworker_draft"
	ActionCreateWorkroom        = "create_workroom"
	ActionUpdateWorkroom        = "update_workroom"
	ActionPostWorkroomMessage   = "post_workroom_message"
	ActionPauseWorkroom         = "pause_workroom"
	ActionResumeWorkroom        = "resume_workroom"
	ActionAcknowledgeWorkroom   = "acknowledge_workroom"
	ActionArchiveWorkroom       = "archive_workroom"
	ActionUnarchiveWorkroom     = "unarchive_workroom"
	ActionInviteWorkroomMember  = "invite_workroom_member"
	ActionRemoveWorkroomMember  = "remove_workroom_member"
	ActionSetWorkroomLead       = "set_workroom_lead"
	ActionRefreshWorkroomMember = "refresh_workroom_member"
	ActionAbortWorkroomMember   = "abort_workroom_member"

	// Coworkers & Workrooms ephemeral live events
	EventCoworkerRosterUpdated   = "coworker.roster_updated"
	EventCoworkerDraftJobUpdated = "coworker.draft_job_updated"
	EventWorkroomUpdated         = "workroom.updated"
	EventWorkroomMessage        = "workroom.message"
	EventWorkroomMemberStatus   = "workroom.member_status"
	EventWorkroomNeedsAttention = "workroom.needs_attention"
)

type RPCError struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"`
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

type WireFrame struct {
	Type      string          `json:"type"`
	ID        string          `json:"id,omitempty"`
	Action    string          `json:"action,omitempty"`
	MachineID string          `json:"machine_id,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	Error     *RPCError       `json:"error,omitempty"`
}

type AuthChallenge struct {
	Nonce     string `json:"nonce"`
	Timestamp int64  `json:"timestamp"`
}

type AuthResponse struct {
	MachineID string `json:"machine_id"`
	Nonce     string `json:"nonce"`
	Timestamp int64  `json:"timestamp"`
	Signature string `json:"signature"`
	Version   string `json:"version,omitempty"`
	Channel   string `json:"channel,omitempty"`
	Commit    string `json:"commit,omitempty"`
	OS        string `json:"os,omitempty"`
	Arch      string `json:"arch,omitempty"`
	Mode      string `json:"mode,omitempty"`
}

type SignedWriteEnvelope struct {
	ReqID     string          `json:"req_id"`
	MachineID string          `json:"machine_id"`
	Action    string          `json:"action"`
	IssuedAt  int64           `json:"issued_at"`
	Nonce     string          `json:"nonce"`
	Payload   json.RawMessage `json:"payload"`
	OwnerSig  string          `json:"owner_sig,omitempty"`
}

type MachineInfo struct {
	ID         string `json:"machine_id"`
	Name       string `json:"name"`
	OS         string `json:"os"`
	Arch       string `json:"arch,omitempty"`
	Mode       string `json:"mode,omitempty"`
	Version    string `json:"version,omitempty"`
	Channel    string `json:"channel,omitempty"`
	Commit     string `json:"commit,omitempty"`
	Online     bool   `json:"online"`
	LastSeenAt int64  `json:"last_seen_at"`
}

type SessionSummary struct {
	MachineID               string `json:"machine_id"`
	AgentType               string `json:"agent_type"`
	ProjectID               string `json:"project_id"`
	ProjectName             string `json:"project_name"`
	ProjectPath             string `json:"project_path"`
	IsGitRepo               bool   `json:"is_git_repo"`
	SessionID               string `json:"session_id"`
	Title                   string `json:"title"`
	Status                  string `json:"status"`
	ControlMode             string `json:"control_mode"`
	ExternalSource          string `json:"external_source,omitempty"`
	PaneID                  string `json:"pane_id,omitempty"`
	PermissionMode          string `json:"permission_mode,omitempty"`
	Model                   string `json:"model,omitempty"`
	Effort                  string `json:"effort,omitempty"`
	AgentMode               string `json:"agent_mode,omitempty"`
	PendingInteractionCount int    `json:"pending_interaction_count,omitempty"`
	QueuedPromptCount       int    `json:"queued_prompt_count,omitempty"`
	LastContentSeq          int64  `json:"last_content_seq"`
	LastReadSeq             int64  `json:"last_read_seq"`
	LastUserSeq             int64  `json:"last_user_seq,omitempty"`
	ContentHash             string `json:"content_hash,omitempty"`
	HasUnread               bool   `json:"has_unread"`
	Watched                 bool   `json:"watched"`
	Pinned                  bool   `json:"pinned,omitempty"`
	IsAutomated             bool   `json:"is_automated,omitempty"`
	IsBot                   bool   `json:"is_bot,omitempty"`
	LastCompletedAt         int64  `json:"last_completed_at,omitempty"`
	RunningSince            int64  `json:"running_since,omitempty"`
	LastActivityAt          int64  `json:"last_activity_at,omitempty"`
	LastError               string `json:"last_error,omitempty"`
	LastErrorAt             int64  `json:"last_error_at,omitempty"`
	Preview                 string `json:"preview,omitempty"`
}

type ModelOption struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	SupportedEfforts []string `json:"supported_efforts,omitempty"`
	DefaultEffort    string   `json:"default_effort,omitempty"`
	IsDefault        bool     `json:"is_default,omitempty"`
}

type ModeOption struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type SlashCommand struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	InputHint   string `json:"input_hint,omitempty"`
	Kind        string `json:"kind"` // "command" | "skill"
}

type PromptCapabilities struct {
	Image           bool `json:"image"`
	EmbeddedContext bool `json:"embedded_context"`
}

type PromptAttachment struct {
	Type       string `json:"type"` // "image" | "project_file"
	MIMEType   string `json:"mime_type,omitempty"`
	DataBase64 string `json:"data_base64,omitempty"`
	Name       string `json:"name,omitempty"`
	SizeBytes  int    `json:"size_bytes,omitempty"`
	Path       string `json:"path,omitempty"`
	StartLine  int    `json:"start_line,omitempty"`
	EndLine    int    `json:"end_line,omitempty"`
}

type CLICatalog struct {
	AgentType          string              `json:"agent_type"`
	NativeSupported    bool                `json:"native_supported"`
	AllowFullAccess    bool                `json:"allow_full_access"`
	DefaultPermission  string              `json:"default_permission"`
	DefaultModel       string              `json:"default_model,omitempty"`
	DefaultEffort      string              `json:"default_effort,omitempty"`
	Models             []ModelOption       `json:"models"`
	Efforts            []string            `json:"efforts,omitempty"`
	Modes              []ModeOption        `json:"modes,omitempty"`
	Commands           []SlashCommand      `json:"commands,omitempty"`
	PromptCapabilities *PromptCapabilities `json:"prompt_capabilities,omitempty"`
	Diagnostic         string              `json:"diagnostic,omitempty"`
}

type SessionConfigState struct {
	PermissionMode      string              `json:"permission_mode"`
	AllowFullAccess     bool                `json:"allow_full_access"`
	CurrentModel        string              `json:"current_model,omitempty"`
	AvailableModels     []ModelOption       `json:"available_models"`
	CurrentEffort       string              `json:"current_effort,omitempty"`
	AvailableEfforts    []string            `json:"available_efforts,omitempty"`
	CurrentAgentMode    string              `json:"current_agent_mode,omitempty"`
	AvailableAgentModes []ModeOption        `json:"available_agent_modes,omitempty"`
	PromptCapabilities  *PromptCapabilities `json:"prompt_capabilities,omitempty"`
	RuntimeActive       bool                `json:"runtime_active"`
}

type InteractionOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Style       string `json:"style,omitempty"` // "primary" | "secondary" | "danger"
	Scope       string `json:"scope,omitempty"` // "once" | "session" | "reject"
}

type InteractionQuestion struct {
	ID              string              `json:"id"`
	Header          string              `json:"header,omitempty"`
	Prompt          string              `json:"prompt"`
	MultiSelect     bool                `json:"multi_select,omitempty"`
	AllowCustomText bool                `json:"allow_custom_text,omitempty"`
	Options         []InteractionOption `json:"options"`
}

type PendingInteraction struct {
	InteractionID string                `json:"interaction_id"`
	MachineID     string                `json:"machine_id"`
	AgentType     string                `json:"agent_type"`
	SessionID     string                `json:"session_id"`
	Kind          string                `json:"kind"` // "approval" | "question"
	Title         string                `json:"title"`
	Summary       string                `json:"summary,omitempty"`
	Detail        string                `json:"detail,omitempty"`
	Options       []InteractionOption   `json:"options,omitempty"`
	Questions     []InteractionQuestion `json:"questions,omitempty"`
	CreatedAt     int64                 `json:"created_at"`
}

type LiveActivity struct {
	Phase     string `json:"phase"` // "thinking" | "tool" | "streaming" | "waiting_input" | "retrying" | "error" | "idle"
	Label     string `json:"label"`
	UpdatedAt int64  `json:"updated_at"`
}

type LiveSegment struct {
	SegmentID string `json:"segment_id"`
	Status    string `json:"status"` // "streaming" | "sealed"
	Markdown  string `json:"markdown"`
	Truncated bool   `json:"truncated,omitempty"`
	UpdatedAt int64  `json:"updated_at"`
}

type TurnOutcome struct {
	TurnID     string `json:"turn_id,omitempty"`
	State      string `json:"state"` // "completed" | "cancelled" | "error" | "interrupted" | "truncated"
	StopReason string `json:"stop_reason,omitempty"`
	Error      string `json:"error,omitempty"`
	OccurredAt int64  `json:"occurred_at"`
}

type SessionLiveState struct {
	AgentType                  string               `json:"agent_type"`
	SessionID                  string               `json:"session_id"`
	Status                     string               `json:"status"`
	Config                     SessionConfigState   `json:"config"`
	Activity                   *LiveActivity        `json:"activity,omitempty"`
	StreamingMarkdown          string               `json:"streaming_markdown,omitempty"`
	PendingInteractions        []PendingInteraction `json:"pending_interactions"`
	AvailableCommands          []SlashCommand       `json:"available_commands,omitempty"`
	PendingRewindBeforeSeq     int64                `json:"pending_rewind_before_seq,omitempty"`
	PendingRewindPrompt        string               `json:"pending_rewind_prompt,omitempty"`
	QueuedPrompts              []QueuedPromptView   `json:"queued_prompts,omitempty"`
	QueuePaused                bool                 `json:"queue_paused,omitempty"`
	QueuePauseReason           string               `json:"queue_pause_reason,omitempty"`
	LastError                  string               `json:"last_error,omitempty"`
	LastErrorAt                int64                `json:"last_error_at,omitempty"`
	LiveRevision               uint64               `json:"live_revision,omitempty"`
	TurnID                     string               `json:"turn_id,omitempty"`
	TurnBaseSeq                int64                `json:"turn_base_seq,omitempty"`
	LiveSegments               []LiveSegment        `json:"live_segments,omitempty"`
	StreamTruncated            bool                 `json:"stream_truncated,omitempty"`
	StreamDegraded             bool                 `json:"stream_degraded,omitempty"`
	StreamDegradedReason       string               `json:"stream_degraded_reason,omitempty"`
	LastOutcome                *TurnOutcome         `json:"last_outcome,omitempty"`
	UnpersistedPartialSegments []LiveSegment        `json:"unpersisted_partial_segments,omitempty"`
}

type InteractionRequestedEvent struct {
	PendingInteraction
	MachineName  string `json:"machine_name,omitempty"`
	ProjectName  string `json:"project_name,omitempty"`
	SessionTitle string `json:"session_title,omitempty"`
	Notify       bool   `json:"notify,omitempty"`
	LiveRevision uint64 `json:"live_revision,omitempty"`
	Status       string `json:"status,omitempty"`
}

type InteractionResolvedEvent struct {
	MachineID     string `json:"machine_id"`
	AgentType     string `json:"agent_type"`
	SessionID     string `json:"session_id"`
	InteractionID string `json:"interaction_id"`
	LiveRevision  uint64 `json:"live_revision,omitempty"`
	Status        string `json:"status,omitempty"`
}

type SessionLiveUpdateEvent struct {
	MachineID                  string         `json:"machine_id"`
	AgentType                  string         `json:"agent_type"`
	SessionID                  string         `json:"session_id"`
	Activity                   *LiveActivity  `json:"activity,omitempty"`
	StreamingMarkdown          string         `json:"streaming_markdown,omitempty"`
	ResetStream                bool           `json:"reset_stream,omitempty"`
	AvailableCommands          []SlashCommand `json:"available_commands,omitempty"`
	LiveRevision               uint64         `json:"live_revision,omitempty"`
	Status                     string         `json:"status,omitempty"`
	TurnID                     string         `json:"turn_id,omitempty"`
	TurnBaseSeq                int64          `json:"turn_base_seq,omitempty"`
	LiveSegments               []LiveSegment  `json:"live_segments,omitempty"`
	StreamTruncated            bool           `json:"stream_truncated,omitempty"`
	StreamDegraded             bool           `json:"stream_degraded,omitempty"`
	StreamDegradedReason       string         `json:"stream_degraded_reason,omitempty"`
	Outcome                    *TurnOutcome   `json:"outcome,omitempty"`
	UnpersistedPartialSegments []LiveSegment  `json:"unpersisted_partial_segments,omitempty"`
}

type ContentMessage struct {
	Seq           int64  `json:"seq"`
	Role          string `json:"role"`
	Markdown      string `json:"markdown"`
	Timestamp     int64  `json:"timestamp"`
	Origin        string `json:"origin"`
	TurnID        string `json:"turn_id,omitempty"`
	HasCheckpoint bool   `json:"has_checkpoint,omitempty"`
	Pending       bool   `json:"pending,omitempty"`
}

type CheckpointFileChange struct {
	Path   string `json:"path"`
	Status string `json:"status"` // "added" | "modified" | "deleted"
}

type CheckpointDiffResponse struct {
	Available bool                   `json:"available"`
	Reason    string                 `json:"reason,omitempty"`
	Files     []CheckpointFileChange `json:"files"`
	Diff      string                 `json:"diff"`
	Truncated bool                   `json:"truncated,omitempty"`
}

type RewindSessionPayload struct {
	Agent               string `json:"agent"`
	SessionID           string `json:"session_id"`
	TargetSeq           int64  `json:"target_seq,omitempty"`
	RewindConversation  bool   `json:"rewind_conversation,omitempty"`
	RestoreWorkspace    bool   `json:"restore_workspace,omitempty"`
	CancelPendingRewind bool   `json:"cancel_pending_rewind,omitempty"`
	RestoreCheckpointID string `json:"restore_checkpoint_id,omitempty"`
}

type RewindSessionResponse struct {
	OK                     bool            `json:"ok"`
	SessionID              string          `json:"session_id"`
	ConversationRewound    bool            `json:"conversation_rewound"`
	PendingRebind          bool            `json:"pending_rebind,omitempty"`
	RestoredPromptText     string          `json:"restored_prompt_text,omitempty"`
	WorkspaceRestored      bool            `json:"workspace_restored"`
	PreRestoreCheckpointID string          `json:"pre_restore_checkpoint_id,omitempty"`
	Summary                *SessionSummary `json:"summary,omitempty"`
}

type ForkSessionPayload struct {
	Agent     string `json:"agent"`
	SessionID string `json:"session_id"`
	AtSeq     int64  `json:"at_seq,omitempty"`
}

type ForkSessionResponse struct {
	OK      bool           `json:"ok"`
	Native  bool           `json:"native"`
	Summary SessionSummary `json:"summary"`
}

type QueuedPromptView struct {
	QueueID         string   `json:"queue_id"`
	Text            string   `json:"text"`
	Preview         string   `json:"preview"`
	AttachmentCount int      `json:"attachment_count,omitempty"`
	ImageCount      int      `json:"image_count,omitempty"`
	FilePaths       []string `json:"file_paths,omitempty"`
	CreatedAt       int64    `json:"created_at"`
	State           string   `json:"state"` // "queued" | "dispatching" | "paused"
}

type QueuedPromptActionRequest struct {
	Agent     string `json:"agent"`
	SessionID string `json:"session_id"`
	QueueID   string `json:"queue_id"`
}

type QueuedPromptActionResponse struct {
	OK            bool               `json:"ok"`
	QueuedPrompts []QueuedPromptView `json:"queued_prompts"`
	QueuePaused   bool               `json:"queue_paused,omitempty"`
	PauseReason   string             `json:"pause_reason,omitempty"`
}

type SessionQueueUpdatedEvent struct {
	MachineID     string             `json:"machine_id"`
	AgentType     string             `json:"agent_type"`
	SessionID     string             `json:"session_id"`
	QueuedPrompts []QueuedPromptView `json:"queued_prompts"`
	QueuePaused   bool               `json:"queue_paused,omitempty"`
	PauseReason   string             `json:"pause_reason,omitempty"`
}

type SendPromptResponse struct {
	OK               bool               `json:"ok"`
	ReboundSessionID string             `json:"rebound_session_id,omitempty"`
	Summary          *SessionSummary    `json:"summary,omitempty"`
	Queued           bool               `json:"queued,omitempty"`
	QueuedPrompt     *QueuedPromptView  `json:"queued_prompt,omitempty"`
	QueuedPrompts    []QueuedPromptView `json:"queued_prompts,omitempty"`
	QueuePaused      bool               `json:"queue_paused,omitempty"`
	PauseReason      string             `json:"pause_reason,omitempty"`
}

type SessionReboundEvent struct {
	MachineID    string         `json:"machine_id"`
	AgentType    string         `json:"agent_type"`
	OldSessionID string         `json:"old_session_id"`
	NewSessionID string         `json:"new_session_id"`
	Summary      SessionSummary `json:"summary"`
}

type TurnCompletedEvent struct {
	MachineID   string `json:"machine_id"`
	MachineName string `json:"machine_name"`
	AgentType   string `json:"agent_type"`
	ProjectName string `json:"project_name"`
	SessionID   string `json:"session_id"`
	Title       string `json:"title"`
	Status      string `json:"status"`
	Preview     string `json:"preview"`
	CompletedAt int64  `json:"completed_at"`
	Notify      bool   `json:"notify"`
}

type FileTreeEntry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"is_dir"`
	Size  int64  `json:"size,omitempty"`
}

type FileSearchResponse struct {
	Entries   []FileTreeEntry `json:"entries"`
	Truncated bool            `json:"truncated,omitempty"`
}

type DirEntry struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	IsGitRepo bool   `json:"is_git_repo"`
}

type DirListResponse struct {
	CurrentPath             string     `json:"current_path"`
	ParentPath              string     `json:"parent_path"`
	HomePath                string     `json:"home_path"`
	AllowedRoots            []string   `json:"allowed_roots"`
	Entries                 []DirEntry `json:"entries"`
	Truncated               bool       `json:"truncated,omitempty"`
	UnrestrictedRootWarning bool       `json:"unrestricted_root_warning,omitempty"`
}

type FileContentResponse struct {
	Path      string `json:"path"`
	Content   string `json:"content"`
	Encoding  string `json:"encoding,omitempty"`  // "" / "utf-8" for text; "base64" for allowlisted binary media
	MIMEType  string `json:"mime_type,omitempty"` // canonical MIME type (e.g. "image/png", "application/pdf", "image/svg+xml")
	Truncated bool   `json:"truncated"`
	Size      int64  `json:"size"`
}

type GitDiffResponse struct {
	StatusShort string `json:"status_short"`
	DiffStat    string `json:"diff_stat"`
	UnifiedDiff string `json:"unified_diff"`
}

// IsControlWriteAction returns true if the action mutates machine execution state
// and therefore requires an Owner Ed25519 signature verified by agent-server.
func IsControlWriteAction(action string) bool {
	switch action {
	case ActionSendPrompt,
		ActionCreateSession,
		ActionAbortSession,
		ActionTmuxSendKeys,
		ActionSetMachineMode,
		ActionSetSessionConfig,
		ActionRespondInteraction,
		ActionTakeoverNative,
		ActionRewindSession,
		ActionForkSession,
		ActionCancelQueuedPrompt,
		ActionInsertQueuedPrompt,
		ActionCreateTask,
		ActionCancelTask,
		ActionRetryTask,
		ActionResumeTask,
		ActionResolveTaskAsk,
		ActionTrustBot,
		ActionSetBotEnabled,
		ActionInitBotPack,
		ActionCleanupWorktree,
		ActionSaveBotMemory,
		ActionArchiveTasks,
		ActionSyncMachineSkills,
		ActionUninstallMachineSkills,
		ActionCreateTaskGroup,
		ActionApproveTaskGroup,
		ActionUpdateTaskGroup,
		ActionCancelTaskGroup,
		ActionArchiveTaskGroup,
		ActionSelfUpdate,
		ActionSetMachineNetworkConfig,
		ActionStartCLILogin,
		ActionSubmitCLILoginCode,
		ActionCancelCLILogin,
		ActionSwitchCLIAccount,
		ActionRefreshCLIAccount,
		ActionUpdateCLIAccount,
		ActionDeleteCLIAccount,
		ActionCreateCoworker,
		ActionUpdateCoworker,
		ActionDeleteCoworker,
		ActionTrustCoworker,
		ActionAIDraftCoworker,
		ActionCancelCoworkerDraft,
		ActionDismissCoworkerDraft,
		ActionCreateWorkroom,
		ActionUpdateWorkroom,
		ActionPostWorkroomMessage,
		ActionPauseWorkroom,
		ActionResumeWorkroom,
		ActionAcknowledgeWorkroom,
		ActionArchiveWorkroom,
		ActionUnarchiveWorkroom,
		ActionInviteWorkroomMember,
		ActionRemoveWorkroomMember,
		ActionSetWorkroomLead,
		ActionRefreshWorkroomMember,
		ActionAbortWorkroomMember:
		return true
	default:
		return false
	}
}

const maxCanonicalJSONDepth = 64

// CanonicalPayloadBytes parses raw JSON using a strict decoder that rejects
// duplicate object keys at any nesting depth and returns deterministic UTF-8
// canonical JSON bytes (or "null" when empty/whitespace-only).
func CanonicalPayloadBytes(raw json.RawMessage) ([]byte, error) {
	payloadVal, err := parseStrictJSONPayload(raw)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := writeCanonicalJSON(&buf, payloadVal); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// CanonicalWriteBytes produces deterministic UTF-8 JSON bytes over a SignedWriteEnvelope
// excluding OwnerSig, with all nested JSON object keys sorted lexicographically.
func CanonicalWriteBytes(env SignedWriteEnvelope) ([]byte, error) {
	if env.ReqID == "" || env.MachineID == "" || env.Action == "" || env.Nonce == "" || env.IssuedAt == 0 {
		return nil, fmt.Errorf("missing required fields in signed write envelope")
	}
	payloadVal, err := parseStrictJSONPayload(env.Payload)
	if err != nil {
		return nil, err
	}
	obj := map[string]any{
		"action":     env.Action,
		"issued_at":  env.IssuedAt,
		"machine_id": env.MachineID,
		"nonce":      env.Nonce,
		"payload":    payloadVal,
		"req_id":     env.ReqID,
	}
	var buf bytes.Buffer
	if err := writeCanonicalJSON(&buf, obj); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func parseStrictJSONPayload(raw json.RawMessage) (any, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	val, err := decodeStrictJSON(dec, 0)
	if err != nil {
		return nil, fmt.Errorf("decode payload: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		if err != nil {
			return nil, fmt.Errorf("decode payload: trailing token: %w", err)
		}
		return nil, fmt.Errorf("decode payload: unexpected trailing token")
	}
	return val, nil
}

func decodeStrictJSON(dec *json.Decoder, depth int) (any, error) {
	if depth > maxCanonicalJSONDepth {
		return nil, fmt.Errorf("maximum JSON nesting depth (%d) exceeded", maxCanonicalJSONDepth)
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			obj := make(map[string]any)
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, ok := keyTok.(string)
				if !ok {
					return nil, fmt.Errorf("expected object key string, got %T", keyTok)
				}
				if _, dup := obj[key]; dup {
					return nil, fmt.Errorf("duplicate JSON object key %q", key)
				}
				val, err := decodeStrictJSON(dec, depth+1)
				if err != nil {
					return nil, err
				}
				obj[key] = val
			}
			endTok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			if endDelim, ok := endTok.(json.Delim); !ok || endDelim != '}' {
				return nil, fmt.Errorf("expected closing object delimiter '}', got %v", endTok)
			}
			return obj, nil
		case '[':
			arr := make([]any, 0)
			for dec.More() {
				elem, err := decodeStrictJSON(dec, depth+1)
				if err != nil {
					return nil, err
				}
				arr = append(arr, elem)
			}
			endTok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			if endDelim, ok := endTok.(json.Delim); !ok || endDelim != ']' {
				return nil, fmt.Errorf("expected closing array delimiter ']', got %v", endTok)
			}
			return arr, nil
		default:
			return nil, fmt.Errorf("unexpected JSON delimiter %q", t)
		}
	case nil, bool, string, json.Number, float64:
		return t, nil
	default:
		return nil, fmt.Errorf("unexpected JSON token type %T", tok)
	}
}

func writeCanonicalJSON(buf *bytes.Buffer, v any) error {
	switch val := v.(type) {
	case nil:
		buf.WriteString("null")
		return nil
	case bool:
		if val {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
		return nil
	case string:
		writeCanonicalString(buf, val)
		return nil
	case int64:
		buf.WriteString(strconv.FormatInt(val, 10))
		return nil
	case json.Number:
		return writeCanonicalNumber(buf, val)
	case float64:
		return writeCanonicalFloat(buf, val)
	case map[string]any:
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			return lessUTF16(keys[i], keys[j])
		})
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			writeCanonicalString(buf, k)
			buf.WriteByte(':')
			if err := writeCanonicalJSON(buf, val[k]); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
		return nil
	case []any:
		buf.WriteByte('[')
		for i, elem := range val {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeCanonicalJSON(buf, elem); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
		return nil
	default:
		return fmt.Errorf("unsupported canonical JSON value type %T", v)
	}
}

const hexDigits = "0123456789abcdef"

// writeCanonicalString encodes s as a JSON string matching JavaScript's
// JSON.stringify / RFC 8785 Section 3.2.2.2 byte-for-byte.
func writeCanonicalString(buf *bytes.Buffer, s string) {
	buf.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			buf.WriteString(`\"`)
		case '\\':
			buf.WriteString(`\\`)
		case '\b':
			buf.WriteString(`\b`)
		case '\f':
			buf.WriteString(`\f`)
		case '\n':
			buf.WriteString(`\n`)
		case '\r':
			buf.WriteString(`\r`)
		case '\t':
			buf.WriteString(`\t`)
		default:
			if r < 0x20 {
				buf.WriteString(`\u00`)
				buf.WriteByte(hexDigits[r>>4])
				buf.WriteByte(hexDigits[r&0x0f])
			} else {
				buf.WriteRune(r)
			}
		}
	}
	buf.WriteByte('"')
}

// writeCanonicalNumber parses a json.Number as IEEE 754 binary64 and writes it
// using ES6 Number::toString / RFC 8785 Section 3.2.2.3 canonical formatting.
func writeCanonicalNumber(buf *bytes.Buffer, n json.Number) error {
	f, err := strconv.ParseFloat(n.String(), 64)
	if err != nil {
		return fmt.Errorf("invalid canonical JSON number %q: %w", n.String(), err)
	}
	return writeCanonicalFloat(buf, f)
}

func writeCanonicalFloat(buf *bytes.Buffer, f float64) error {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return fmt.Errorf("non-finite canonical JSON number: %v", f)
	}
	if f == 0 {
		buf.WriteByte('0')
		return nil
	}
	if f < 0 {
		buf.WriteByte('-')
		f = -f
	}

	// FormatFloat('e', -1, 64) produces shortest round-trip significant digits
	// (matching ECMA-262 6.1.6.1.20 Number::toString / RFC 8785 Section 3.2.2.3).
	s := strconv.FormatFloat(f, 'e', -1, 64)
	eIdx := strings.IndexByte(s, 'e')
	if eIdx < 0 {
		return fmt.Errorf("unexpected formatted float %q", s)
	}
	mantissa := s[:eIdx]
	exp, err := strconv.Atoi(s[eIdx+1:])
	if err != nil {
		return fmt.Errorf("parse formatted float exponent %q: %w", s, err)
	}

	digits := mantissa
	if len(mantissa) > 1 && mantissa[1] == '.' {
		digits = mantissa[:1] + mantissa[2:]
	}

	k := len(digits)
	n := exp + 1 // Number of digits before the decimal point.

	switch {
	case k <= n && n <= 21:
		buf.WriteString(digits)
		for i := 0; i < n-k; i++ {
			buf.WriteByte('0')
		}
	case 0 < n && n <= 21:
		buf.WriteString(digits[:n])
		buf.WriteByte('.')
		buf.WriteString(digits[n:])
	case -6 < n && n <= 0:
		buf.WriteString("0.")
		for i := 0; i < -n; i++ {
			buf.WriteByte('0')
		}
		buf.WriteString(digits)
	default:
		buf.WriteByte(digits[0])
		if k > 1 {
			buf.WriteByte('.')
			buf.WriteString(digits[1:])
		}
		buf.WriteByte('e')
		if exp >= 0 {
			buf.WriteByte('+')
		}
		buf.WriteString(strconv.Itoa(exp))
	}
	return nil
}

// lessUTF16 compares two strings in UTF-16 code unit order (RFC 8785 / JS Array.prototype.sort).
func lessUTF16(a, b string) bool {
	ua := utf16.Encode([]rune(a))
	ub := utf16.Encode([]rune(b))
	n := len(ua)
	if len(ub) < n {
		n = len(ub)
	}
	for i := 0; i < n; i++ {
		if ua[i] != ub[i] {
			return ua[i] < ub[i]
		}
	}
	return len(ua) < len(ub)
}
