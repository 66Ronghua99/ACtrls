package protocol

// CoworkerRuntimeSpec configures the coding CLI runtime backing a Coworker.
type CoworkerRuntimeSpec struct {
	CLI       string `json:"cli"`
	Model     string `json:"model,omitempty"`
	Effort    string `json:"effort,omitempty"`
	AgentMode string `json:"agent_mode,omitempty"`
}

// CoworkerPermissionsSpec configures CLI permission policy for a Coworker.
type CoworkerPermissionsSpec struct {
	CLIPermission string `json:"cli_permission"` // "default" | "workspace-write" | "full-access"
}

// CoworkerSummary describes a Coworker blueprint in the global or repo-local roster.
type CoworkerSummary struct {
	ID              string                  `json:"id"`
	ScopeRoot       string                  `json:"scope_root"` // "" for global, or project root path for repo-local
	Name            string                  `json:"name"`
	Title           string                  `json:"title,omitempty"`
	Avatar          string                  `json:"avatar,omitempty"`
	Color           string                  `json:"color,omitempty"`
	Description     string                  `json:"description,omitempty"`
	Runtime         CoworkerRuntimeSpec     `json:"runtime"`
	Permissions     CoworkerPermissionsSpec `json:"permissions"`
	Skills          []string                `json:"skills,omitempty"`
	TrustStatus     string                  `json:"trust_status"` // "trusted" | "untrusted" | "modified"
	ConfigHash      string                  `json:"config_hash"`
	SoulPreview     string                  `json:"soul_preview,omitempty"`
	ValidationError string                  `json:"validation_error,omitempty"`
	UpdatedAt       int64                   `json:"updated_at"`
}

// CoworkerDetail returns the full blueprint including SOUL.md and MEMORY.md contents.
type CoworkerDetail struct {
	Summary  CoworkerSummary `json:"summary"`
	SoulMD   string          `json:"soul_md"`
	MemoryMD string          `json:"memory_md"`
}

// CoworkerTemplate is a built-in starter blueprint or AI-generated draft for creating a Coworker.
type CoworkerTemplate struct {
	ID          string                  `json:"id"`
	Category    string                  `json:"category"`
	Name        string                  `json:"name"`
	Title       string                  `json:"title,omitempty"`
	Avatar      string                  `json:"avatar,omitempty"`
	Color       string                  `json:"color,omitempty"`
	Description string                  `json:"description,omitempty"`
	Runtime     CoworkerRuntimeSpec     `json:"runtime"`
	Permissions CoworkerPermissionsSpec `json:"permissions"`
	Skills      []string                `json:"skills,omitempty"`
	SoulMD      string                  `json:"soul_md"`
}

// WorkroomGitWorktree describes optional Git worktree isolation for a workspace mount.
type WorkroomGitWorktree struct {
	Enabled      bool   `json:"enabled"`
	Branch       string `json:"branch,omitempty"`
	BaseRef      string `json:"base_ref,omitempty"`
	WorktreePath string `json:"worktree_path,omitempty"`
}

// WorkroomWorkspaceMount describes one workspace directory mounted into a Workroom.
type WorkroomWorkspaceMount struct {
	ID          string               `json:"id"`
	Path        string               `json:"path"`
	Label       string               `json:"label,omitempty"`
	Access      string               `json:"access"` // "rw" | "ro"
	IsPrimary   bool                 `json:"is_primary,omitempty"`
	GitWorktree *WorkroomGitWorktree `json:"git_worktree,omitempty"`
}

// WorkroomMemberSession records a historical or active CLI session bound to a Workroom member.
type WorkroomMemberSession struct {
	ID               string `json:"id"`
	SessionAgentType string `json:"session_agent_type"`
	SessionID        string `json:"session_id"`
	HandoffSummary   string `json:"handoff_summary,omitempty"`
	StartedAt        int64  `json:"started_at"`
	EndedAt          int64  `json:"ended_at,omitempty"`
}

// WorkroomMember represents a Coworker participating in a Workroom.
type WorkroomMember struct {
	RoomID                string                  `json:"room_id"`
	CoworkerID            string                  `json:"coworker_id"`
	ScopeRoot             string                  `json:"scope_root"`
	DisplayName           string                  `json:"display_name"`
	Title                 string                  `json:"title,omitempty"`
	Avatar                string                  `json:"avatar,omitempty"`
	Color                 string                  `json:"color,omitempty"`
	WorkspaceAccess       map[string]string       `json:"workspace_access,omitempty"`
	SessionAgentType      string                  `json:"session_agent_type,omitempty"`
	SessionID             string                  `json:"session_id,omitempty"`
	Status                string                  `json:"status"` // "idle" | "running" | "waiting_input" | "error"
	LastError             string                  `json:"last_error,omitempty"`
	ConsecutiveFailures   int                     `json:"consecutive_failures,omitempty"`
	LastReadMsgID         int64                   `json:"last_read_msg_id"`
	UnreadCount           int                     `json:"unread_count"`
	PendingRefreshSummary string                  `json:"pending_refresh_summary,omitempty"`
	JoinedAt              int64                   `json:"joined_at"`
	LastActiveAt          int64                   `json:"last_active_at,omitempty"`
	Sessions              []WorkroomMemberSession `json:"sessions,omitempty"`
}

// WorkroomSummary is the wire DTO for a Workroom. It MUST NEVER include room_token.
type WorkroomSummary struct {
	ID                        string                   `json:"id"`
	Title                     string                   `json:"title"`
	Goal                      string                   `json:"goal,omitempty"`
	Status                    string                   `json:"status"`       // "active" | "paused" | "completed" | "archived"
	PauseReason               string                   `json:"pause_reason"` // "" | "owner_paused" | "hard_fuse" | "needs_owner" | "readonly_mode"
	LeadCoworkerID            string                   `json:"lead_coworker_id,omitempty"`
	Workspaces                []WorkroomWorkspaceMount `json:"workspaces"`
	MaxAutonomousTurns        int                      `json:"max_autonomous_turns"`
	SoftEscalateTurns         int                      `json:"soft_escalate_turns"`
	AutonomousTurnsSinceOwner int                      `json:"autonomous_turns_since_owner"`
	NeedsOwnerAttention       bool                     `json:"needs_owner_attention"`
	CompletionSummary         string                   `json:"completion_summary,omitempty"`
	Members                   []WorkroomMember         `json:"members"`
	MessageCount              int                      `json:"message_count"`
	CreatedAt                 int64                    `json:"created_at"`
	UpdatedAt                 int64                    `json:"updated_at"`
	ArchivedAt                int64                    `json:"archived_at,omitempty"`
}

// WorkroomMessage represents a message posted in a Workroom timeline.
type WorkroomMessage struct {
	ID          int64              `json:"id"`
	RoomID      string             `json:"room_id"`
	SenderType  string             `json:"sender_type"` // "owner" | "coworker" | "system"
	SenderID    string             `json:"sender_id"`
	Recipients  []string           `json:"recipients"`
	Kind        string             `json:"kind"` // "message" | "handoff" | "escalation" | "completion" | "context_refresh" | "system_notice" | "fallback_reply"
	RefMsgID    int64              `json:"ref_msg_id,omitempty"`
	BodyMD      string             `json:"body_md"`
	Attachments []PromptAttachment `json:"attachments,omitempty"`
	CreatedAt   int64              `json:"created_at"`
}

// --- Read RPC Request/Response pairs ---

// ListCoworkersRequest lists global and optional repo-local Coworkers plus starter templates.
type ListCoworkersRequest struct {
	ScopeRoot        string `json:"scope_root,omitempty"`
	IncludeTemplates bool   `json:"include_templates,omitempty"`
}

// ListCoworkersResponse returns discovered Coworkers, starter templates, and active/failed draft jobs for a machine.
type ListCoworkersResponse struct {
	MachineID string             `json:"machine_id"`
	Coworkers []CoworkerSummary  `json:"coworkers"`
	Templates []CoworkerTemplate `json:"templates,omitempty"`
	DraftJobs []CoworkerDraftJob `json:"draft_jobs,omitempty"`
}

// GetCoworkerRequest fetches a single Coworker blueprint including SOUL.md and MEMORY.md.
type GetCoworkerRequest struct {
	ID        string `json:"id"`
	ScopeRoot string `json:"scope_root,omitempty"`
}

// GetCoworkerResponse returns the full Coworker detail.
type GetCoworkerResponse struct {
	Coworker CoworkerDetail `json:"coworker"`
}

// ListWorkroomsRequest lists Workrooms on a machine.
type ListWorkroomsRequest struct {
	Status          string `json:"status,omitempty"`
	IncludeArchived bool   `json:"include_archived,omitempty"`
}

// ListWorkroomsResponse returns Workrooms and the count requiring Owner attention.
type ListWorkroomsResponse struct {
	MachineID      string            `json:"machine_id"`
	Workrooms      []WorkroomSummary `json:"workrooms"`
	NeedsBossCount int               `json:"needs_boss_count"`
}

// GetWorkroomRequest fetches a Workroom and a paginated slice of its messages.
type GetWorkroomRequest struct {
	RoomID      string `json:"room_id"`
	BeforeMsgID int64  `json:"before_msg_id,omitempty"`
	AfterMsgID  int64  `json:"after_msg_id,omitempty"`
	Limit       int    `json:"limit,omitempty"`
}

// GetWorkroomResponse returns a Workroom summary along with its messages and pagination flag.
type GetWorkroomResponse struct {
	Workroom WorkroomSummary   `json:"workroom"`
	Messages []WorkroomMessage `json:"messages"`
	HasMore  bool              `json:"has_more"`
}

// --- Write RPC Request/Response pairs ---

// CreateCoworkerRequest creates a new Coworker blueprint in global or repo-local scope.
type CreateCoworkerRequest struct {
	ID          string                  `json:"id"`
	ScopeRoot   string                  `json:"scope_root,omitempty"`
	Name        string                  `json:"name"`
	Title       string                  `json:"title,omitempty"`
	Avatar      string                  `json:"avatar,omitempty"`
	Color       string                  `json:"color,omitempty"`
	Description string                  `json:"description,omitempty"`
	Runtime     CoworkerRuntimeSpec     `json:"runtime"`
	Permissions CoworkerPermissionsSpec `json:"permissions"`
	Skills      []string                `json:"skills,omitempty"`
	SoulMD      string                  `json:"soul_md"`
	MemoryMD    string                  `json:"memory_md,omitempty"`
	TemplateID  string                  `json:"template_id,omitempty"`
}

// CreateCoworkerResponse returns the newly created Coworker detail.
type CreateCoworkerResponse struct {
	OK       bool           `json:"ok"`
	Coworker CoworkerDetail `json:"coworker"`
}

// UpdateCoworkerRequest updates mutable fields of an existing Coworker blueprint.
type UpdateCoworkerRequest struct {
	ID          string                   `json:"id"`
	ScopeRoot   string                   `json:"scope_root,omitempty"`
	Name        *string                  `json:"name,omitempty"`
	Title       *string                  `json:"title,omitempty"`
	Avatar      *string                  `json:"avatar,omitempty"`
	Color       *string                  `json:"color,omitempty"`
	Description *string                  `json:"description,omitempty"`
	Runtime     *CoworkerRuntimeSpec     `json:"runtime,omitempty"`
	Permissions *CoworkerPermissionsSpec `json:"permissions,omitempty"`
	Skills      *[]string                `json:"skills,omitempty"`
	SoulMD      *string                  `json:"soul_md,omitempty"`
	MemoryMD    *string                  `json:"memory_md,omitempty"`
}

// UpdateCoworkerResponse returns the updated Coworker detail.
type UpdateCoworkerResponse struct {
	OK       bool           `json:"ok"`
	Coworker CoworkerDetail `json:"coworker"`
}

// DeleteCoworkerRequest removes a Coworker blueprint from disk.
type DeleteCoworkerRequest struct {
	ID        string `json:"id"`
	ScopeRoot string `json:"scope_root,omitempty"`
}

// DeleteCoworkerResponse confirms deletion of a Coworker blueprint.
type DeleteCoworkerResponse struct {
	OK bool `json:"ok"`
}

// TrustCoworkerRequest grants or revokes Owner trust for a repo-local Coworker blueprint hash.
type TrustCoworkerRequest struct {
	ID         string `json:"id"`
	ScopeRoot  string `json:"scope_root"`
	ConfigHash string `json:"config_hash"`
	Trusted    bool   `json:"trusted"`
}

// TrustCoworkerResponse returns the updated Coworker summary after trust evaluation.
type TrustCoworkerResponse struct {
	OK       bool            `json:"ok"`
	Coworker CoworkerSummary `json:"coworker"`
}

// CoworkerDraftJob tracks an asynchronous background AI Coworker generation job.
type CoworkerDraftJob struct {
	JobID     string           `json:"job_id"`
	MachineID string           `json:"machine_id"`
	Status    string           `json:"status"` // "running" | "completed" | "failed" | "cancelled"
	Prompt    string           `json:"prompt"`
	CLI       string           `json:"cli"`
	Model     string           `json:"model,omitempty"`
	ScopeRoot string           `json:"scope_root,omitempty"`
	StartedAt int64            `json:"started_at"`
	UpdatedAt int64            `json:"updated_at"`
	Error     string           `json:"error,omitempty"`
	Coworker  *CoworkerSummary `json:"coworker,omitempty"`
}

// AIDraftCoworkerRequest asks the agent-server to asynchronously draft and create a Coworker from a natural-language prompt.
type AIDraftCoworkerRequest struct {
	Prompt    string `json:"prompt"`
	CLI       string `json:"cli,omitempty"`
	Model     string `json:"model,omitempty"`
	ScopeRoot string `json:"scope_root,omitempty"`
}

// AIDraftCoworkerResponse returns the newly started asynchronous AI Coworker draft job.
type AIDraftCoworkerResponse struct {
	OK  bool             `json:"ok"`
	Job CoworkerDraftJob `json:"job"`
}

// CancelCoworkerDraftRequest cancels an in-flight asynchronous AI Coworker generation job.
type CancelCoworkerDraftRequest struct {
	JobID string `json:"job_id"`
}

// CancelCoworkerDraftResponse returns the updated draft job after cancellation.
type CancelCoworkerDraftResponse struct {
	OK  bool              `json:"ok"`
	Job *CoworkerDraftJob `json:"job,omitempty"`
}

// DismissCoworkerDraftRequest dismisses a finished/failed AI Coworker draft job card.
type DismissCoworkerDraftRequest struct {
	JobID string `json:"job_id"`
}

// DismissCoworkerDraftResponse confirms dismissal of a draft job.
type DismissCoworkerDraftResponse struct {
	OK bool `json:"ok"`
}

// WorkroomMemberInviteSpec specifies a Coworker to add when creating a Workroom.
type WorkroomMemberInviteSpec struct {
	CoworkerID      string            `json:"coworker_id"`
	ScopeRoot       string            `json:"scope_root,omitempty"`
	WorkspaceAccess map[string]string `json:"workspace_access,omitempty"`
}

// CreateWorkroomRequest creates a new Workroom with initial workspaces and members.
type CreateWorkroomRequest struct {
	Title              string                     `json:"title"`
	Goal               string                     `json:"goal,omitempty"`
	LeadCoworkerID     string                     `json:"lead_coworker_id,omitempty"`
	Workspaces         []WorkroomWorkspaceMount   `json:"workspaces"`
	Members            []WorkroomMemberInviteSpec `json:"members,omitempty"`
	MaxAutonomousTurns int                        `json:"max_autonomous_turns,omitempty"`
	SoftEscalateTurns  int                        `json:"soft_escalate_turns,omitempty"`
}

// CreateWorkroomResponse returns the newly created Workroom summary.
type CreateWorkroomResponse struct {
	OK       bool            `json:"ok"`
	Workroom WorkroomSummary `json:"workroom"`
}

// UpdateWorkroomRequest updates mutable settings on an existing Workroom.
type UpdateWorkroomRequest struct {
	RoomID             string                    `json:"room_id"`
	Title              *string                   `json:"title,omitempty"`
	Goal               *string                   `json:"goal,omitempty"`
	Workspaces         *[]WorkroomWorkspaceMount `json:"workspaces,omitempty"`
	MaxAutonomousTurns *int                      `json:"max_autonomous_turns,omitempty"`
	SoftEscalateTurns  *int                      `json:"soft_escalate_turns,omitempty"`
}

// UpdateWorkroomResponse returns the updated Workroom summary.
type UpdateWorkroomResponse struct {
	OK       bool            `json:"ok"`
	Workroom WorkroomSummary `json:"workroom"`
}

// PostWorkroomMessageRequest posts a message from the Owner into a Workroom.
type PostWorkroomMessageRequest struct {
	RoomID      string             `json:"room_id"`
	Recipients  []string           `json:"recipients,omitempty"`
	Kind        string             `json:"kind,omitempty"`
	RefMsgID    int64              `json:"ref_msg_id,omitempty"`
	BodyMD      string             `json:"body_md"`
	Attachments []PromptAttachment `json:"attachments,omitempty"`
}

// PostWorkroomMessageResponse returns the persisted message and updated Workroom summary.
type PostWorkroomMessageResponse struct {
	OK       bool             `json:"ok"`
	Message  WorkroomMessage  `json:"message"`
	Workroom *WorkroomSummary `json:"workroom,omitempty"`
}

// PauseWorkroomRequest pauses autonomous execution in a Workroom.
type PauseWorkroomRequest struct {
	RoomID string `json:"room_id"`
	Reason string `json:"reason,omitempty"`
}

// PauseWorkroomResponse returns the paused Workroom summary.
type PauseWorkroomResponse struct {
	OK       bool            `json:"ok"`
	Workroom WorkroomSummary `json:"workroom"`
}

// ResumeWorkroomRequest resumes a paused or completed Workroom, optionally with a new Owner prompt.
type ResumeWorkroomRequest struct {
	RoomID string `json:"room_id"`
	Prompt string `json:"prompt,omitempty"`
}

// ResumeWorkroomResponse returns the resumed Workroom summary.
type ResumeWorkroomResponse struct {
	OK       bool            `json:"ok"`
	Workroom WorkroomSummary `json:"workroom"`
}

// ArchiveWorkroomRequest archives a Workroom and optionally cleans up its managed Git worktrees.
type ArchiveWorkroomRequest struct {
	RoomID          string `json:"room_id"`
	RemoveWorktrees bool   `json:"remove_worktrees,omitempty"`
}

// ArchiveWorkroomResponse returns the archived Workroom summary.
type ArchiveWorkroomResponse struct {
	OK       bool            `json:"ok"`
	Workroom WorkroomSummary `json:"workroom"`
}

// AcknowledgeWorkroomRequest dismisses a Workroom's Owner-attention flag without
// altering its status, turn-fuse counters, or scheduling member deliveries.
type AcknowledgeWorkroomRequest struct {
	RoomID string `json:"room_id"`
}

// AcknowledgeWorkroomResponse returns the updated Workroom summary after acknowledging attention.
type AcknowledgeWorkroomResponse struct {
	OK       bool            `json:"ok"`
	Workroom WorkroomSummary `json:"workroom"`
}

// UnarchiveWorkroomRequest restores an archived Workroom back into paused state.
type UnarchiveWorkroomRequest struct {
	RoomID string `json:"room_id"`
}

// UnarchiveWorkroomResponse returns the restored Workroom summary in paused state.
type UnarchiveWorkroomResponse struct {
	OK       bool            `json:"ok"`
	Workroom WorkroomSummary `json:"workroom"`
}

// InviteWorkroomMemberRequest adds a Coworker to an existing Workroom.
type InviteWorkroomMemberRequest struct {
	RoomID          string            `json:"room_id"`
	CoworkerID      string            `json:"coworker_id"`
	ScopeRoot       string            `json:"scope_root,omitempty"`
	WorkspaceAccess map[string]string `json:"workspace_access,omitempty"`
	SetAsLead       bool              `json:"set_as_lead,omitempty"`
}

// InviteWorkroomMemberResponse returns the added member and updated Workroom summary.
type InviteWorkroomMemberResponse struct {
	OK       bool            `json:"ok"`
	Member   WorkroomMember  `json:"member"`
	Workroom WorkroomSummary `json:"workroom"`
}

// RemoveWorkroomMemberRequest removes a Coworker from a Workroom.
type RemoveWorkroomMemberRequest struct {
	RoomID     string `json:"room_id"`
	CoworkerID string `json:"coworker_id"`
}

// RemoveWorkroomMemberResponse returns the updated Workroom summary.
type RemoveWorkroomMemberResponse struct {
	OK       bool            `json:"ok"`
	Workroom WorkroomSummary `json:"workroom"`
}

// SetWorkroomLeadRequest assigns or clears the Room Lead Coworker for a Workroom.
type SetWorkroomLeadRequest struct {
	RoomID         string `json:"room_id"`
	LeadCoworkerID string `json:"lead_coworker_id"`
}

// SetWorkroomLeadResponse returns the updated Workroom summary.
type SetWorkroomLeadResponse struct {
	OK       bool            `json:"ok"`
	Workroom WorkroomSummary `json:"workroom"`
}

// RefreshWorkroomMemberRequest rotates a Workroom member's underlying CLI session with a handoff summary.
type RefreshWorkroomMemberRequest struct {
	RoomID         string `json:"room_id"`
	CoworkerID     string `json:"coworker_id"`
	HandoffSummary string `json:"handoff_summary,omitempty"`
}

// RefreshWorkroomMemberResponse returns the refreshed member state.
type RefreshWorkroomMemberResponse struct {
	OK     bool           `json:"ok"`
	Member WorkroomMember `json:"member"`
}

// AbortWorkroomMemberRequest aborts an in-flight turn for a Workroom member.
type AbortWorkroomMemberRequest struct {
	RoomID     string `json:"room_id"`
	CoworkerID string `json:"coworker_id"`
}

// AbortWorkroomMemberResponse returns the member state after aborting.
type AbortWorkroomMemberResponse struct {
	OK     bool           `json:"ok"`
	Member WorkroomMember `json:"member"`
}

// --- Ephemeral WS Event Payloads ---

// CoworkerRosterUpdatedEvent notifies clients when a machine's Coworker roster changes.
type CoworkerRosterUpdatedEvent struct {
	MachineID string            `json:"machine_id"`
	ScopeRoot string            `json:"scope_root,omitempty"`
	Coworkers []CoworkerSummary `json:"coworkers"`
}

// CoworkerDraftJobEvent notifies clients when a background AI Coworker draft job changes state.
type CoworkerDraftJobEvent struct {
	MachineID string           `json:"machine_id"`
	Job       CoworkerDraftJob `json:"job"`
	Removed   bool             `json:"removed,omitempty"`
}

// WorkroomUpdatedEvent notifies clients when a Workroom's metadata, status, or membership changes.
type WorkroomUpdatedEvent struct {
	MachineID      string          `json:"machine_id"`
	Workroom       WorkroomSummary `json:"workroom"`
	NeedsBossCount int             `json:"needs_boss_count"`
}

// WorkroomMessageEvent notifies clients when a new message is posted to a Workroom.
type WorkroomMessageEvent struct {
	MachineID string          `json:"machine_id"`
	RoomID    string          `json:"room_id"`
	Message   WorkroomMessage `json:"message"`
}

// WorkroomMemberStatusEvent notifies clients when a Workroom member's execution status changes.
type WorkroomMemberStatusEvent struct {
	MachineID string         `json:"machine_id"`
	RoomID    string         `json:"room_id"`
	Member    WorkroomMember `json:"member"`
}

// WorkroomNeedsAttentionEvent is a transient in-memory notification event emitted when
// a Workroom requires Owner attention (escalation, fuse pause, completion, member error, or interaction).
type WorkroomNeedsAttentionEvent struct {
	MachineID   string `json:"machine_id"`
	MachineName string `json:"machine_name,omitempty"`
	RoomID      string `json:"room_id"`
	Title       string `json:"title"`
	Body        string `json:"body"`
	Notify      bool   `json:"notify"`
}
