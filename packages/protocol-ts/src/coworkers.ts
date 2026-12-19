// ---- Coworkers & Persistent Multi-Agent Workrooms ----

import type { PromptAttachment } from "./types.js";

// Read RPC actions
export const ActionListCoworkers = "list_coworkers" as const;
export const ActionGetCoworker = "get_coworker" as const;
export const ActionListWorkrooms = "list_workrooms" as const;
export const ActionGetWorkroom = "get_workroom" as const;

// Write RPC actions (Ed25519 signed via ControlGuard)
export const ActionCreateCoworker = "create_coworker" as const;
export const ActionUpdateCoworker = "update_coworker" as const;
export const ActionDeleteCoworker = "delete_coworker" as const;
export const ActionTrustCoworker = "trust_coworker" as const;
export const ActionAIDraftCoworker = "ai_draft_coworker" as const;
export const ActionCancelCoworkerDraft = "cancel_coworker_draft" as const;
export const ActionDismissCoworkerDraft = "dismiss_coworker_draft" as const;
export const ActionCreateWorkroom = "create_workroom" as const;
export const ActionUpdateWorkroom = "update_workroom" as const;
export const ActionPostWorkroomMessage = "post_workroom_message" as const;
export const ActionPauseWorkroom = "pause_workroom" as const;
export const ActionResumeWorkroom = "resume_workroom" as const;
export const ActionAcknowledgeWorkroom = "acknowledge_workroom" as const;
export const ActionArchiveWorkroom = "archive_workroom" as const;
export const ActionUnarchiveWorkroom = "unarchive_workroom" as const;
export const ActionInviteWorkroomMember = "invite_workroom_member" as const;
export const ActionRemoveWorkroomMember = "remove_workroom_member" as const;
export const ActionSetWorkroomLead = "set_workroom_lead" as const;
export const ActionRefreshWorkroomMember = "refresh_workroom_member" as const;
export const ActionAbortWorkroomMember = "abort_workroom_member" as const;

// WebSocket event constants
export const EventCoworkerRosterUpdated = "coworker.roster_updated" as const;
export const EventCoworkerDraftJobUpdated = "coworker.draft_job_updated" as const;
export const EventWorkroomUpdated = "workroom.updated" as const;
export const EventWorkroomMessage = "workroom.message" as const;
export const EventWorkroomMemberStatus = "workroom.member_status" as const;

// ---- Core Coworker & Workroom DTOs ----

export interface CoworkerRuntimeSpec {
  cli: string;
  model?: string;
  effort?: string;
  agent_mode?: string;
}

export interface CoworkerPermissionsSpec {
  cli_permission: "default" | "workspace-write" | "full-access" | (string & {});
}

export type CoworkerTrustStatus = "trusted" | "untrusted" | "modified";

export interface CoworkerSummary {
  id: string;
  scope_root: string;
  name: string;
  title: string;
  avatar?: string;
  color?: string;
  description?: string;
  runtime: CoworkerRuntimeSpec;
  permissions: CoworkerPermissionsSpec;
  skills?: string[];
  trust_status: CoworkerTrustStatus;
  config_hash: string;
  soul_preview?: string;
  validation_error?: string;
  updated_at: number;
}

export interface CoworkerDetail {
  summary: CoworkerSummary;
  soul_md: string;
  memory_md: string;
}

export interface CoworkerTemplate {
  id: string;
  category: string;
  name: string;
  title: string;
  avatar?: string;
  color?: string;
  description: string;
  runtime: CoworkerRuntimeSpec;
  permissions: CoworkerPermissionsSpec;
  skills?: string[];
  soul_md: string;
}

export interface WorkroomGitWorktree {
  enabled: boolean;
  branch?: string;
  base_ref?: string;
  worktree_path?: string;
}

export interface WorkroomWorkspaceMount {
  id: string;
  path: string;
  label: string;
  access: "rw" | "ro";
  is_primary: boolean;
  git_worktree?: WorkroomGitWorktree | null;
}

export interface WorkroomMemberSession {
  id: number;
  session_agent_type: string;
  session_id: string;
  handoff_summary?: string;
  started_at: number;
  ended_at?: number;
}

export type WorkroomMemberStatus = "idle" | "running" | "waiting_input" | "error";

export interface WorkroomMember {
  room_id: string;
  coworker_id: string;
  scope_root: string;
  display_name: string;
  title?: string;
  avatar?: string;
  color?: string;
  workspace_access?: Record<string, "rw" | "ro">;
  session_agent_type?: string;
  session_id?: string;
  status: WorkroomMemberStatus;
  last_error?: string;
  consecutive_failures: number;
  last_read_msg_id: number;
  unread_count?: number;
  pending_refresh_summary?: string;
  joined_at: number;
  last_active_at: number;
  sessions?: WorkroomMemberSession[];
}

export type WorkroomStatus = "active" | "paused" | "completed" | "archived";

export type WorkroomPauseReason =
  | ""
  | "owner_paused"
  | "hard_fuse"
  | "needs_owner"
  | "readonly_mode";

export interface WorkroomSummary {
  id: string;
  title: string;
  goal?: string;
  status: WorkroomStatus;
  pause_reason?: WorkroomPauseReason;
  lead_coworker_id?: string;
  workspaces: WorkroomWorkspaceMount[];
  max_autonomous_turns: number;
  soft_escalate_turns: number;
  autonomous_turns_since_owner: number;
  needs_owner_attention: boolean;
  completion_summary?: string;
  members: WorkroomMember[];
  message_count: number;
  created_at: number;
  updated_at: number;
  archived_at?: number;
}

export type WorkroomMessageKind =
  | "message"
  | "handoff"
  | "escalation"
  | "completion"
  | "context_refresh"
  | "system_notice"
  | "fallback_reply";

export interface WorkroomMessage {
  id: number;
  room_id: string;
  sender_type: "owner" | "coworker" | "system";
  sender_id: string;
  recipients: string[];
  kind: WorkroomMessageKind;
  ref_msg_id?: number;
  body_md: string;
  attachments?: PromptAttachment[];
  created_at: number;
}

// ---- RPC Request & Response Payloads ----

export interface ListCoworkersRequest {
  scope_root?: string;
  include_templates?: boolean;
}

export interface ListCoworkersResponse {
  machine_id: string;
  coworkers: CoworkerSummary[];
  templates?: CoworkerTemplate[];
  draft_jobs?: CoworkerDraftJob[];
}

export interface GetCoworkerRequest {
  id: string;
  scope_root?: string;
}

export interface GetCoworkerResponse {
  coworker: CoworkerDetail;
}

export interface CreateCoworkerRequest {
  id: string;
  scope_root?: string;
  name: string;
  title: string;
  avatar?: string;
  color?: string;
  description?: string;
  runtime: CoworkerRuntimeSpec;
  permissions: CoworkerPermissionsSpec;
  skills?: string[];
  soul_md: string;
  memory_md?: string;
}

export interface CreateCoworkerResponse {
  ok: boolean;
  coworker: CoworkerDetail;
}

export interface UpdateCoworkerRequest {
  id: string;
  scope_root?: string;
  name?: string;
  title?: string;
  avatar?: string;
  color?: string;
  description?: string;
  runtime?: CoworkerRuntimeSpec;
  permissions?: CoworkerPermissionsSpec;
  skills?: string[];
  soul_md?: string;
  memory_md?: string;
}

export interface UpdateCoworkerResponse {
  ok: boolean;
  coworker: CoworkerDetail;
}

export interface DeleteCoworkerRequest {
  id: string;
  scope_root?: string;
}

export interface DeleteCoworkerResponse {
  ok: boolean;
}

export interface TrustCoworkerRequest {
  id: string;
  scope_root: string;
  config_hash: string;
  trusted: boolean;
}

export interface TrustCoworkerResponse {
  ok: boolean;
  coworker: CoworkerSummary;
}

export type CoworkerDraftJobStatus =
  | "running"
  | "completed"
  | "failed"
  | "cancelled"
  | (string & {});

export interface CoworkerDraftJob {
  job_id: string;
  machine_id: string;
  status: CoworkerDraftJobStatus;
  prompt: string;
  cli: string;
  model?: string;
  scope_root?: string;
  started_at: number;
  updated_at: number;
  error?: string;
  coworker?: CoworkerSummary;
}

export interface AIDraftCoworkerRequest {
  prompt: string;
  cli?: string;
  model?: string;
  scope_root?: string;
}

export interface AIDraftCoworkerResponse {
  ok: boolean;
  job: CoworkerDraftJob;
}

export interface CancelCoworkerDraftRequest {
  job_id: string;
}

export interface CancelCoworkerDraftResponse {
  ok: boolean;
  job?: CoworkerDraftJob;
}

export interface DismissCoworkerDraftRequest {
  job_id: string;
}

export interface DismissCoworkerDraftResponse {
  ok: boolean;
}

export interface ListWorkroomsRequest {
  status?: WorkroomStatus | "all" | (string & {});
  include_archived?: boolean;
}

export interface ListWorkroomsResponse {
  machine_id: string;
  workrooms: WorkroomSummary[];
  needs_boss_count: number;
}

export interface GetWorkroomRequest {
  room_id: string;
  before_msg_id?: number;
  limit?: number;
}

export interface GetWorkroomResponse {
  machine_id: string;
  workroom: WorkroomSummary;
  messages: WorkroomMessage[];
  has_more: boolean;
}

export interface WorkroomMemberSpec {
  coworker_id: string;
  scope_root?: string;
  workspace_access?: Record<string, "rw" | "ro">;
}

export interface CreateWorkroomRequest {
  title: string;
  goal?: string;
  lead_coworker_id?: string;
  workspaces?: WorkroomWorkspaceMount[];
  members: WorkroomMemberSpec[];
  max_autonomous_turns?: number;
  soft_escalate_turns?: number;
}

export interface CreateWorkroomResponse {
  ok: boolean;
  workroom: WorkroomSummary;
  initial_message?: WorkroomMessage;
}

export interface UpdateWorkroomRequest {
  room_id: string;
  title?: string;
  goal?: string;
  workspaces?: WorkroomWorkspaceMount[];
  max_autonomous_turns?: number;
  soft_escalate_turns?: number;
}

export interface UpdateWorkroomResponse {
  ok: boolean;
  workroom: WorkroomSummary;
}

export interface PostWorkroomMessageRequest {
  room_id: string;
  recipients: string[];
  kind?: WorkroomMessageKind;
  body_md: string;
  ref_msg_id?: number;
  attachments?: PromptAttachment[];
}

export interface PostWorkroomMessageResponse {
  ok: boolean;
  message: WorkroomMessage;
  workroom?: WorkroomSummary;
}

export interface WorkroomActionRequest {
  room_id: string;
  reason?: string;
  prompt?: string;
  remove_worktrees?: boolean;
}

export interface WorkroomActionResponse {
  ok: boolean;
  workroom: WorkroomSummary;
}

export interface AcknowledgeWorkroomRequest {
  room_id: string;
}

export interface AcknowledgeWorkroomResponse {
  ok: boolean;
  workroom: WorkroomSummary;
}

export interface UnarchiveWorkroomRequest {
  room_id: string;
}

export interface UnarchiveWorkroomResponse {
  ok: boolean;
  workroom: WorkroomSummary;
}

export interface InviteWorkroomMemberRequest {
  room_id: string;
  coworker_id: string;
  scope_root?: string;
  workspace_access?: Record<string, "rw" | "ro">;
  set_as_lead?: boolean;
}

export interface RemoveWorkroomMemberRequest {
  room_id: string;
  coworker_id: string;
}

export interface SetWorkroomLeadRequest {
  room_id: string;
  lead_coworker_id: string;
}

export interface RefreshWorkroomMemberRequest {
  room_id: string;
  coworker_id: string;
  handoff_summary?: string;
}

export interface AbortWorkroomMemberRequest {
  room_id: string;
  coworker_id: string;
}

// ---- WebSocket Event Payloads ----

export interface CoworkerRosterUpdatedEvent {
  machine_id: string;
  coworkers: CoworkerSummary[];
}

export interface CoworkerDraftJobEvent {
  machine_id: string;
  job: CoworkerDraftJob;
  removed?: boolean;
}

export interface WorkroomUpdatedEvent {
  machine_id: string;
  workroom: WorkroomSummary;
}

export interface WorkroomMessageEvent {
  machine_id: string;
  room_id: string;
  message: WorkroomMessage;
}

export interface WorkroomMemberStatusEvent {
  machine_id: string;
  room_id: string;
  member: WorkroomMember;
}
