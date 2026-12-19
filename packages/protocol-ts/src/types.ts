export type ErrorCode =
  | "ERR_INVALID_SIGNATURE"
  | "ERR_CLOCK_SKEW"
  | "ERR_REPLAY_NONCE"
  | "ERR_MACHINE_READONLY"
  | "ERR_MACHINE_OFFLINE"
  | "ERR_PATH_FORBIDDEN"
  | "ERR_SESSION_BUSY"
  | "ERR_UNAUTHORIZED"
  | "ERR_BAD_REQUEST"
  | "ERR_NOT_FOUND"
  | "ERR_INTERNAL"
  | "ERR_UPDATE_IN_PROGRESS"
  | "ERR_UPDATE_NOT_SUPPORTED";

export interface RPCError {
  code: ErrorCode;
  message: string;
}

export interface WireFrame<T = unknown> {
  type:
    | "rpc_request"
    | "rpc_response"
    | "event"
    | "auth_challenge"
    | "auth_response"
    | "auth_ok";
  id?: string;
  action?: string;
  machine_id?: string;
  payload?: T;
  error?: RPCError;
}

export interface SignedWriteEnvelope<P = unknown> {
  req_id: string;
  machine_id: string;
  action: string;
  issued_at: number;
  nonce: string;
  payload: P;
  owner_sig: string;
}

export interface MachineInfo {
  machine_id: string;
  name: string;
  os: string;
  arch?: string;
  mode?: "control" | "readonly";
  version?: string;
  channel?: string;
  commit?: string;
  online: boolean;
  last_seen_at: number;
  tmux_available?: boolean;
}

export interface SessionSummary {
  machine_id: string;
  agent_type: "agy" | "omp" | "kimi-code" | "codex" | string;
  project_id: string;
  project_name: string;
  project_path: string;
  is_git_repo: boolean;
  session_id: string;
  title: string;
  status: "idle" | "running" | "waiting_input" | "error";
  control_mode: "native" | "managed" | "local_tmux" | "local_readonly";
  external_source?: string;
  pane_id?: string;
  permission_mode?: "default" | "full-access" | string;
  model?: string;
  effort?: string;
  agent_mode?: string;
  pending_interaction_count?: number;
  queued_prompt_count?: number;
  last_content_seq: number;
  last_read_seq: number;
  last_user_seq?: number;
  content_hash?: string;
  has_unread: boolean;
  watched: boolean;
  pinned?: boolean;
  is_automated?: boolean;
  is_bot?: boolean;
  last_completed_at?: number;
  running_since?: number;
  last_activity_at?: number;
  last_error?: string;
  last_error_at?: number;
  preview?: string;
}

export interface ModelOption {
  id: string;
  name: string;
  supported_efforts?: string[];
  default_effort?: string;
  is_default?: boolean;
}

export interface ModeOption {
  id: string;
  name: string;
  description?: string;
}

export interface SlashCommand {
  name: string;
  description?: string;
  input_hint?: string;
  kind: "command" | "skill";
}

export interface PromptCapabilities {
  image: boolean;
  embedded_context: boolean;
}

export interface PromptImageAttachment {
  type: "image";
  mime_type: "image/png" | "image/jpeg" | "image/webp" | "image/gif";
  data_base64?: string;
  name?: string;
  size_bytes?: number;
}

export interface PromptProjectFileAttachment {
  type: "project_file";
  path: string;
  start_line?: number;
  end_line?: number;
}

export type PromptAttachment = PromptImageAttachment | PromptProjectFileAttachment;

export interface CLICatalog {
  agent_type: string;
  native_supported: boolean;
  allow_full_access: boolean;
  default_permission: "default" | "full-access" | string;
  default_model?: string;
  default_effort?: string;
  models: ModelOption[];
  efforts?: string[];
  modes?: ModeOption[];
  commands?: SlashCommand[];
  prompt_capabilities?: PromptCapabilities;
  diagnostic?: string;
}

export interface SessionConfigState {
  permission_mode: "default" | "full-access" | string;
  allow_full_access: boolean;
  current_model?: string;
  available_models: ModelOption[];
  current_effort?: string;
  available_efforts?: string[];
  current_agent_mode?: string;
  available_agent_modes?: ModeOption[];
  prompt_capabilities?: PromptCapabilities;
  runtime_active: boolean;
}

export type InteractionOptionScope = "once" | "session" | "reject";

export interface InteractionOption {
  id: string;
  label: string;
  description?: string;
  style?: "primary" | "secondary" | "danger";
  scope?: InteractionOptionScope;
}

export interface InteractionQuestion {
  id: string;
  header?: string;
  prompt: string;
  multi_select?: boolean;
  allow_custom_text?: boolean;
  options: InteractionOption[];
}

export interface PendingInteraction {
  interaction_id: string;
  machine_id: string;
  agent_type: string;
  session_id: string;
  kind: "approval" | "question";
  title: string;
  summary?: string;
  detail?: string;
  options?: InteractionOption[];
  questions?: InteractionQuestion[];
  created_at: number;
}

export interface LiveActivity {
  phase: "thinking" | "tool" | "streaming" | "waiting_input" | "retrying" | "error" | "idle";
  label: string;
  updated_at: number;
}

export interface LiveSegment {
  segment_id: string;
  status: "streaming" | "sealed";
  markdown: string;
  truncated?: boolean;
  updated_at: number;
}

export type TurnOutcomeState = "completed" | "cancelled" | "error" | "interrupted" | "truncated";

export interface TurnOutcome {
  turn_id?: string;
  state: TurnOutcomeState;
  stop_reason?: string;
  error?: string;
  occurred_at: number;
}

export interface SessionLiveState {
  agent_type: string;
  session_id: string;
  status: "idle" | "running" | "waiting_input" | "error" | "cancelling" | "background_running";
  config: SessionConfigState;
  activity?: LiveActivity;
  streaming_markdown?: string;
  pending_interactions: PendingInteraction[];
  available_commands?: SlashCommand[];
  pending_rewind_before_seq?: number;
  pending_rewind_prompt?: string;
  queued_prompts?: QueuedPromptView[];
  queue_paused?: boolean;
  queue_pause_reason?: string;
  last_error?: string;
  last_error_at?: number;
  live_revision?: number;
  turn_id?: string;
  turn_base_seq?: number;
  live_segments?: LiveSegment[];
  stream_truncated?: boolean;
  stream_degraded?: boolean;
  stream_degraded_reason?: string;
  last_outcome?: TurnOutcome;
  unpersisted_partial_segments?: LiveSegment[];
}

export interface InteractionRequestedEvent extends PendingInteraction {
  machine_name?: string;
  project_name?: string;
  session_title?: string;
  notify?: boolean;
  live_revision?: number;
  status?: string;
}

export interface InteractionResolvedEvent {
  machine_id: string;
  agent_type: string;
  session_id: string;
  interaction_id: string;
  live_revision?: number;
  status?: string;
}

export interface SessionLiveUpdateEvent {
  machine_id: string;
  agent_type: string;
  session_id: string;
  activity?: LiveActivity;
  streaming_markdown?: string;
  reset_stream?: boolean;
  available_commands?: SlashCommand[];
  live_revision?: number;
  status?: "idle" | "running" | "waiting_input" | "error" | "cancelling" | string;
  turn_id?: string;
  turn_base_seq?: number;
  live_segments?: LiveSegment[];
  stream_truncated?: boolean;
  stream_degraded?: boolean;
  stream_degraded_reason?: string;
  outcome?: TurnOutcome;
  unpersisted_partial_segments?: LiveSegment[];
}

export interface ContentMessage {
  seq: number;
  role: "user" | "assistant";
  markdown: string;
  timestamp: number;
  origin: "local" | "remote";
  turn_id?: string;
  has_checkpoint?: boolean;
  pending?: boolean;
}

export interface CheckpointFileChange {
  path: string;
  status: "added" | "modified" | "deleted";
}

export interface CheckpointDiffResponse {
  available: boolean;
  reason?: string;
  files: CheckpointFileChange[];
  diff: string;
  truncated?: boolean;
}

export interface RewindSessionPayload {
  agent: string;
  session_id: string;
  target_seq?: number;
  rewind_conversation?: boolean;
  restore_workspace?: boolean;
  cancel_pending_rewind?: boolean;
  restore_checkpoint_id?: string;
}

export interface RewindSessionResponse {
  ok: boolean;
  session_id: string;
  conversation_rewound: boolean;
  pending_rebind?: boolean;
  restored_prompt_text?: string;
  workspace_restored: boolean;
  pre_restore_checkpoint_id?: string;
  summary?: SessionSummary;
}

export interface ForkSessionPayload {
  agent: string;
  session_id: string;
  at_seq?: number;
}

export interface ForkSessionResponse {
  ok: boolean;
  native: boolean;
  summary: SessionSummary;
}

export const ActionDismissError = "dismiss_error" as const;

export interface DismissErrorPayload {
  agent: string;
  session_id: string;
}

export interface DismissErrorResponse {
  ok: boolean;
}

export const ActionCancelQueuedPrompt = "cancel_queued_prompt" as const;
export const ActionInsertQueuedPrompt = "insert_queued_prompt" as const;
export const EventSessionQueueUpdated = "session.queue_updated" as const;

export type QueuedPromptState = "queued" | "dispatching" | "paused";

export interface QueuedPromptView {
  queue_id: string;
  text: string;
  preview: string;
  attachment_count?: number;
  image_count?: number;
  file_paths?: string[];
  created_at: number;
  state: QueuedPromptState;
}

export interface QueuedPromptActionRequest {
  agent: string;
  session_id: string;
  queue_id: string;
}

export interface QueuedPromptActionResponse {
  ok: boolean;
  queued_prompts: QueuedPromptView[];
  queue_paused?: boolean;
  pause_reason?: string;
}

export interface SessionQueueUpdatedEvent {
  machine_id: string;
  agent_type: string;
  session_id: string;
  queued_prompts: QueuedPromptView[];
  queue_paused?: boolean;
  pause_reason?: string;
}

export interface SendPromptResponse {
  ok: boolean;
  rebound_session_id?: string;
  summary?: SessionSummary;
  queued?: boolean;
  queued_prompt?: QueuedPromptView;
  queued_prompts?: QueuedPromptView[];
  queue_paused?: boolean;
  pause_reason?: string;
}

export interface SessionReboundEvent {
  machine_id: string;
  agent_type: string;
  old_session_id: string;
  new_session_id: string;
  summary: SessionSummary;
}

export interface TurnCompletedEvent {
  machine_id: string;
  machine_name: string;
  agent_type: string;
  project_name: string;
  session_id: string;
  title: string;
  status: string;
  preview: string;
  completed_at: number;
  notify: boolean;
}

export interface FileTreeEntry {
  name: string;
  path: string;
  is_dir: boolean;
  size?: number;
}

export interface FileSearchResponse {
  entries: FileTreeEntry[];
  truncated?: boolean;
}

export interface DirEntry {
  name: string;
  path: string;
  is_git_repo: boolean;
}

export interface DirListResponse {
  current_path: string;
  parent_path: string;
  home_path: string;
  allowed_roots: string[];
  entries: DirEntry[];
  truncated?: boolean;
  unrestricted_root_warning?: boolean;
}

export interface FileContentResponse {
  path: string;
  content: string;
  encoding?: "utf-8" | "base64";
  mime_type?: string;
  truncated: boolean;
  size: number;
}

export interface GitDiffResponse {
  status_short: string;
  diff_stat: string;
  unified_diff: string;
}

export interface CachedSnapshot {
  updated_at: number;
  machines: MachineInfo[];
  sessions_by_machine: Record<string, SessionSummary[]>;
}

// ---- Autonomous Bots & Typed Task Hub ----

export type TaskStatus =
  | "staged"
  | "pending_approval"
  | "ready"
  | "running"
  | "gate_checking"
  | "needs_you"
  | "completed"
  | "failed"
  | "cancelled";

export interface TaskFieldSchema {
  type: "string" | "number" | "boolean" | "enum" | "path" | "string[]";
  required?: boolean;
  default?: unknown;
  values?: string[];
  description?: string;
}

export interface TaskTypeSummary {
  name: string;
  scope_root: string;
  description?: string;
  fields?: Record<string, TaskFieldSchema>;
}

export interface BotRuntimeSummary {
  cli: string;
  model?: string;
  effort?: string;
  agent_mode?: string;
  timeout_sec?: number;
}

export interface ResourceLockSummary {
  key: string;
  limit: number;
}

export type BotWorkspaceMode =
  | "none"
  | "readonly"
  | "inherit_worktree"
  | "worktree"
  | "branch_worktree"
  | "direct";

export interface BotWorkspaceSummary {
  mode: BotWorkspaceMode;
  branch_field?: string;
  create_from_field?: string;
  shared_paths?: string[];
  retain_hours?: number;
}

export type BotCLIPermission = "default" | "workspace-write" | "full-access";

export interface BotPermissionsSummary {
  cli_permission: BotCLIPermission;
  emit_tasks: boolean;
  notify_owner: boolean;
  approval_on_start: boolean;
  approval_on_complete: boolean;
}

export interface BotCronSummary {
  id: string;
  schedule: string;
  task_type: string;
  title: string;
  timezone?: string;
  skip_if_running: boolean;
  last_fired_at?: number;
}

export interface BotSummary {
  id: string;
  scope_root: string;
  project_name?: string;
  name: string;
  description?: string;
  enabled: boolean;
  trust_status: "trusted" | "untrusted" | "modified";
  config_hash: string;
  accepts: string[];
  emits: string[];
  group_id: string;
  runtime: BotRuntimeSummary;
  workspace: BotWorkspaceSummary;
  permissions: BotPermissionsSummary;
  locks?: ResourceLockSummary[];
  gate_commands?: string[];
  triggers?: BotCronSummary[];
  max_concurrency: number;
  max_retries: number;
  retry_strategy?: "resume" | "fresh";
  max_hops: number;
  active_runs: number;
  soul_preview?: string;
  validation_error?: string;
}

export interface BotGroupEdge {
  from_bot_id?: string;
  task_type: string;
  to_bot_id?: string;
}

export interface BotGroupSummary {
  id: string;
  scope_root: string;
  name: string;
  entry_types: string[];
  bot_ids: string[];
  edges: BotGroupEdge[];
  has_cycle?: boolean;
}

export interface ProjectScopeSummary {
  scope_root: string;
  name: string;
  is_git_repo: boolean;
  bot_count: number;
  running_tasks: number;
  needs_you_count: number;
}

export interface ListBotsResponse {
  machine_id: string;
  scopes: ProjectScopeSummary[];
  bots: BotSummary[];
  groups: BotGroupSummary[];
  task_types: TaskTypeSummary[];
  validation_issues?: string[];
}

export interface TaskPermissionGrant {
  workspace_mode?: BotWorkspaceMode;
  cli_permission?: BotCLIPermission;
  emit_tasks?: boolean;
  approval_on_start?: boolean;
  approval_on_complete?: boolean;
}

export interface TaskRuntimeOverride {
  model?: string;
  effort?: string;
}

export interface TaskSummary {
  id: string;
  root_id: string;
  parent_id?: string;
  hop_count: number;
  type: string;
  title: string;
  project_root: string;
  project_name?: string;
  group_id?: string;
  task_group_id?: string;
  target_bot_id?: string;
  assigned_bot_id?: string;
  assigned_cli?: string;
  status: TaskStatus;
  waiting_reason?: string;
  active_run_id?: string;
  active_session_id?: string;
  branch_name?: string;
  result_summary?: string;
  deliverables?: Record<string, string>;
  depends_on?: string[];
  depends_mode?: "task" | "chain";
  open_ask_count?: number;
  created_by: string;
  archived?: boolean;
  created_at: number;
  updated_at: number;
  runtime_override?: TaskRuntimeOverride;
}

export interface TaskRunSummary {
  id: string;
  task_id: string;
  bot_id: string;
  attempt: number;
  agent_type: string;
  session_id?: string;
  worktree_path?: string;
  branch_name?: string;
  status: string;
  error_msg?: string;
  started_at: number;
  finished_at?: number;
}

export interface TaskEventItem {
  id: number;
  task_id: string;
  run_id?: string;
  seq: number;
  kind: string;
  summary: string;
  detail?: Record<string, unknown>;
  created_at: number;
}

export const AskKindRuntimeInteraction = "runtime_interaction" as const;

export interface TaskAskItem {
  id: string;
  task_id: string;
  run_id?: string;
  kind:
    | "approval_start"
    | "approval_complete"
    | "bot_question"
    | "gate_exhausted"
    | "bot_untrusted"
    | "human_finish"
    | "runtime_interaction";
  prompt: string;
  options?: string[];
  context?: Record<string, unknown>;
  status: "open" | "resolved" | "expired";
  resolution?: Record<string, unknown>;
  resolved_by?: string;
  created_at: number;
  resolved_at?: number;
  interaction?: PendingInteraction;
}

export const EventTaskAskOpened = "task.ask" as const;

export interface TaskAskOpenedEvent {
  machine_id: string;
  machine_name?: string;
  project_name?: string;
  task_title: string;
  ask: TaskAskItem;
  notify?: boolean;
}

export interface ListTasksRequest {
  scope?: "all" | "global" | "project";
  project_root?: string;
  group_id?: string;
  task_group_id?: string;
  bot_id?: string;
  status?: string;
  root_id?: string;
  include_archived?: boolean;
  limit?: number;
}

export interface ListTasksResponse {
  machine_id: string;
  tasks: TaskSummary[];
  open_asks: TaskAskItem[];
}

export interface TaskDetailResponse {
  machine_id: string;
  task: TaskSummary;
  fields?: Record<string, unknown>;
  body_md: string;
  permission_grant?: TaskPermissionGrant;
  runs: TaskRunSummary[];
  events: TaskEventItem[];
  asks: TaskAskItem[];
  children?: TaskSummary[];
}

export interface CreateTaskRequest {
  type: string;
  title: string;
  project_root?: string;
  task_group_id?: string;
  target_bot_id?: string;
  fields?: Record<string, unknown>;
  body_md?: string;
  depends_on?: string[];
  depends_mode?: "task" | "chain";
  permission_grant?: TaskPermissionGrant;
  runtime_override?: TaskRuntimeOverride;
}

export interface ResumeTaskRequest {
  task_id: string;
  note?: string;
}

export interface ResolveTaskAskRequest {
  ask_id: string;
  decision:
    | "approve"
    | "reject"
    | "cancel"
    | "reply"
    | "retry"
    | "acknowledge"
    | "submit_answers"
    | (string & {});
  note?: string;
  option_id?: string;
  answers?: Record<string, string[]>;
  custom_texts?: Record<string, string>;
}

export interface TrustBotRequest {
  scope_root?: string;
  bot_id: string;
  config_hash?: string;
  enabled?: boolean;
}

export interface SetBotEnabledRequest {
  scope_root?: string;
  bot_id: string;
  enabled: boolean;
}

export interface InitBotPackRequest {
  scope_root?: string;
  pack: "solo" | "dev-pr-flow" | "cron-ops" | "pr-ci-hardened" | "feature-branch-flow";
  auto_trust?: boolean;
}

export interface WorktreeInfo {
  task_id: string;
  task_title?: string;
  task_status?: string;
  bot_id?: string;
  project_root: string;
  worktree_path: string;
  branch_name: string;
  exists_on_disk: boolean;
  created_at: number;
  retain_until?: number;
}

export interface ListWorktreesResponse {
  machine_id: string;
  worktrees: WorktreeInfo[];
}

export interface BotMemoryResponse {
  scope_root: string;
  bot_id: string;
  path: string;
  content: string;
  updated_at?: number;
}

export interface TaskMetricsResponse {
  machine_id: string;
  project_root?: string;
  total_tasks: number;
  completed_tasks: number;
  failed_tasks: number;
  cancelled_tasks: number;
  running_tasks: number;
  queued_tasks: number;
  needs_you_tasks: number;
  success_rate_pct: number;
  avg_duration_sec: number;
  gate_runs: number;
  gate_failures: number;
  gate_block_pct: number;
  by_bot?: Record<string, number>;
  by_status?: Record<string, number>;
  archived_count: number;
}

export interface ArchiveTasksResponse {
  archived: number;
  archived_groups?: number;
  purged: number;
}

// ---- Lightweight Task Groups & Bot Capability Schema ----

export const ActionListTaskGroups = "list_task_groups" as const;
export const ActionGetTaskGroupDetail = "get_task_group_detail" as const;
export const ActionGetBotSchema = "get_bot_schema" as const;
export const ActionCreateTaskGroup = "create_task_group" as const;
export const ActionApproveTaskGroup = "approve_task_group" as const;
export const ActionUpdateTaskGroup = "update_task_group" as const;
export const ActionCancelTaskGroup = "cancel_task_group" as const;
export const ActionArchiveTaskGroup = "archive_task_group" as const;
export const EventTaskGroupUpdated = "task_group.updated" as const;

export type TaskGroupStatus =
  | "draft"
  | "pending_approval"
  | "active"
  | "paused"
  | "archived";

export interface TaskGroupCounts {
  total: number;
  staged?: number;
  pending_approval?: number;
  ready?: number;
  running?: number;
  gate_checking?: number;
  needs_you?: number;
  completed?: number;
  failed?: number;
  cancelled?: number;
}

export interface TaskGroupSummary {
  id: string;
  machine_id?: string;
  machine_name?: string;
  project_root: string;
  project_name?: string;
  title: string;
  description?: string;
  status: TaskGroupStatus;
  derived_status?: string;
  context?: Record<string, unknown>;
  bot_limits?: Record<string, number>;
  counts: TaskGroupCounts;
  created_by: string;
  created_at: number;
  updated_at: number;
  notify?: boolean;
}

export interface ListTaskGroupsRequest {
  scope?: "all" | "global" | "project";
  project_root?: string;
  status?: string;
  include_archived?: boolean;
}

export interface ListTaskGroupsResponse {
  machine_id: string;
  groups: TaskGroupSummary[];
}

export interface GetTaskGroupDetailRequest {
  task_group_id: string;
}

export interface TaskGroupDetailResponse {
  machine_id: string;
  group: TaskGroupSummary;
  tasks: TaskSummary[];
}

export interface CreateTaskGroupRequest {
  project_root?: string;
  title: string;
  description?: string;
  context?: Record<string, unknown>;
  bot_limits?: Record<string, number>;
  draft?: boolean;
}

export interface ApproveTaskGroupRequest {
  task_group_id: string;
  decision: "approve" | "cancel";
  bot_limits?: Record<string, number>;
  note?: string;
}

export interface UpdateTaskGroupRequest {
  task_group_id: string;
  status?: "active" | "paused";
  title?: string;
  description?: string;
  bot_limits?: Record<string, number>;
}

export interface CancelTaskGroupRequest {
  task_group_id: string;
  reason?: string;
}

export interface ArchiveTaskGroupRequest {
  task_group_id: string;
}

export interface BotSchemaEntry {
  name: string;
  description: string;
  requires_git?: boolean;
  implicit_lock?: string;
}

export interface BotSchemaResponse {
  version: string;
  workspace_modes: BotSchemaEntry[];
  cli_permissions: BotSchemaEntry[];
  lock_placeholders: BotSchemaEntry[];
  depends_modes: BotSchemaEntry[];
  starter_packs: BotSchemaEntry[];
}

export interface BundledSkillStatus {
  name: string;
  description?: string;
  sha256: string;
  managed_status: "installed" | "outdated" | "missing" | string;
}

export interface AgentSkillLinkStatus {
  skill: string;
  status: "installed" | "outdated" | "missing" | "conflict" | string;
  link_path: string;
  existing_target?: string;
}

export interface AgentSkillsTargetStatus {
  agent: "agy" | "codex" | "omp" | "kimi-code" | string;
  label: string;
  enabled: boolean;
  skills_dir: string;
  dir_exists: boolean;
  is_symlink_dir: boolean;
  resolved_dir: string;
  shared_with?: string[];
  status: "installed" | "partial" | "outdated" | "conflict" | "not_installed" | string;
  skills: AgentSkillLinkStatus[];
}

export interface MachineSkillsStatusResponse {
  managed_dir: string;
  bundle_hash: string;
  manifest_updated_at?: number;
  actrl_cli_path?: string;
  actrl_cli_available: boolean;
  enabled_clis?: string[];
  skills: BundledSkillStatus[];
  targets: AgentSkillsTargetStatus[];
  needs_update: boolean;
  conflicts?: string[];
}

export interface SyncMachineSkillsRequest {
  agents?: string[];
}

export interface UninstallMachineSkillsRequest {
  agents?: string[];
}

// ---- System Updates & Fleet Rollout ----

export const ActionSelfUpdate = "self_update" as const;
export const ActionHubSelfUpdate = "hub_self_update" as const;
export const EventFleetUpdateProgress = "system.fleet_update" as const;
export const ErrUpdateInProgress: ErrorCode = "ERR_UPDATE_IN_PROGRESS";
export const ErrUpdateNotSupported: ErrorCode = "ERR_UPDATE_NOT_SUPPORTED";

export type UpdateChannel = "release" | "dev" | "local";

export interface ReleaseArtifact {
  filename: string;
  url: string;
  sha256: string;
  size: number;
}

export interface ReleaseCommit {
  sha: string;
  type: string;
  subject: string;
  date: string;
}

export interface UpdateManifest {
  schema_version: number;
  channel: UpdateChannel | string;
  version: string;
  tag: string;
  commit: string;
  short_commit?: string;
  built_at: string;
  release_url?: string;
  base_tag?: string;
  notes?: string;
  commits?: ReleaseCommit[];
  artifacts: Record<string, ReleaseArtifact>;
}

export interface SelfUpdateRequest {
  channel: UpdateChannel | string;
  version: string;
  commit?: string;
  asset_url: string;
  sha256: string;
}

export interface SelfUpdateResponse {
  status: string;
  previous_version: string;
  target_version: string;
  message?: string;
}

export interface SystemVersionResponse {
  version: string;
  channel: UpdateChannel | string;
  commit?: string;
  short_commit?: string;
  build_time?: string;
  os: string;
  arch: string;
  eligible: boolean;
  ineligible_reason?: string;
}

export interface UpdateNodeStatus {
  role: "hub" | "agent" | string;
  machine_id?: string;
  name: string;
  online: boolean;
  mode?: "control" | "readonly" | string;
  version?: string;
  channel?: UpdateChannel | string;
  commit?: string;
  os?: string;
  arch?: string;
  update_available: boolean;
  eligible: boolean;
  ineligible_reason?: string;
  artifact?: ReleaseArtifact;
}

export interface SystemUpdatesResponse {
  channel: UpdateChannel | string;
  available: boolean;
  checked_at: number;
  manifest?: UpdateManifest;
  commits_since_current?: ReleaseCommit[];
  hub: UpdateNodeStatus;
  machines: UpdateNodeStatus[];
  active_rollout?: FleetUpdateSnapshot;
}

export interface FleetMachineCommand {
  machine_id: string;
  command: SignedWriteEnvelope<SelfUpdateRequest>;
}

export interface FleetUpdateRequest {
  channel: UpdateChannel | string;
  version: string;
  commit?: string;
  continue_on_agent_error: boolean;
  hub_command?: SignedWriteEnvelope<SelfUpdateRequest>;
  machine_commands?: FleetMachineCommand[];
}

export interface FleetNodeProgress {
  role: "hub" | "agent" | string;
  machine_id?: string;
  name: string;
  status:
    | "pending"
    | "queued"
    | "updating"
    | "downloading"
    | "verifying"
    | "restarting"
    | "completed"
    | "failed"
    | "skipped"
    | string;
  previous_version?: string;
  target_version?: string;
  error?: string;
  updated_at: number;
}

export interface FleetUpdateSnapshot {
  rollout_id: string;
  channel: UpdateChannel | string;
  version: string;
  commit?: string;
  status: "running" | "restarting_hub" | "completed" | "failed" | "aborted" | string;
  continue_on_agent_error: boolean;
  started_at: number;
  updated_at: number;
  hub?: FleetNodeProgress;
  machines: FleetNodeProgress[];
}

// ---- Network Acceleration Config ----

export const ActionGetMachineNetworkConfig = "get_machine_network_config" as const;
export const ActionSetMachineNetworkConfig = "set_machine_network_config" as const;
export const ActionSetHubNetworkConfig = "set_hub_network_config" as const;

export type NetworkAccelMode = "direct" | "proxy" | "mirror";
export type NetworkAccelSource = "config" | "store" | "flag" | "env" | "default";

export interface NetworkAccelConfigView {
  mode: NetworkAccelMode;
  proxy_url?: string;
  has_proxy_credentials?: boolean;
  mirror_url?: string;
  no_proxy?: string;
  apply_to_runtimes?: boolean;
  effective_source?: NetworkAccelSource;
  updated_at?: number;
}

export interface SetMachineNetworkConfigPayload {
  mode: NetworkAccelMode;
  proxy_url?: string;
  preserve_proxy_credentials?: boolean;
  mirror_url?: string;
  no_proxy?: string;
  apply_to_runtimes: boolean;
}

export interface SetHubNetworkConfigPayload {
  mode: NetworkAccelMode;
  proxy_url?: string;
  preserve_proxy_credentials?: boolean;
  mirror_url?: string;
}

export * from "./accounts.js";
