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
  allow_managed_tmux?: boolean;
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
  control_mode: "managed" | "local_tmux" | "managed_tmux" | "local_readonly";
  pane_id?: string;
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

export interface ContentMessage {
  seq: number;
  role: "user" | "assistant";
  markdown: string;
  timestamp: number;
  origin: "local" | "remote";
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
