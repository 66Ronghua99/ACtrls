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
  | "ERR_INTERNAL";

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
  mode?: "control" | "readonly";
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
  pane_id?: string;
  permission_mode?: "default" | "full-access" | string;
  model?: string;
  effort?: string;
  agent_mode?: string;
  pending_interaction_count?: number;
  last_content_seq: number;
  last_read_seq: number;
  last_user_seq?: number;
  content_hash?: string;
  has_unread: boolean;
  watched: boolean;
  pinned?: boolean;
  is_automated?: boolean;
  last_completed_at?: number;
  running_since?: number;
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
  data_base64: string;
  name?: string;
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

export interface InteractionOption {
  id: string;
  label: string;
  description?: string;
  style?: "primary" | "secondary" | "danger";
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
  phase: "thinking" | "tool" | "streaming" | "waiting_input" | "idle";
  label: string;
  updated_at: number;
}

export interface SessionLiveState {
  agent_type: string;
  session_id: string;
  status: "idle" | "running" | "waiting_input" | "error";
  config: SessionConfigState;
  activity?: LiveActivity;
  streaming_markdown?: string;
  pending_interactions: PendingInteraction[];
  available_commands?: SlashCommand[];
  pending_rewind_before_seq?: number;
  pending_rewind_prompt?: string;
}

export interface InteractionRequestedEvent extends PendingInteraction {
  machine_name?: string;
  project_name?: string;
  session_title?: string;
  notify?: boolean;
}

export interface InteractionResolvedEvent {
  machine_id: string;
  agent_type: string;
  session_id: string;
  interaction_id: string;
}

export interface SessionLiveUpdateEvent {
  machine_id: string;
  agent_type: string;
  session_id: string;
  activity?: LiveActivity;
  streaming_markdown?: string;
  reset_stream?: boolean;
  available_commands?: SlashCommand[];
}

export interface ContentMessage {
  seq: number;
  role: "user" | "assistant";
  markdown: string;
  timestamp: number;
  origin: "local" | "remote";
  turn_id?: string;
  has_checkpoint?: boolean;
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

export interface SendPromptResponse {
  ok: boolean;
  rebound_session_id?: string;
  summary?: SessionSummary;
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
}

export interface FileContentResponse {
  path: string;
  content: string;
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
