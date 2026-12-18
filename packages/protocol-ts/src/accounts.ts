// ---- CLI Account Manager ----

export const ActionListCLIAccounts = "list_cli_accounts" as const;
export const ActionGetCLILoginStatus = "get_cli_login_status" as const;

export const ActionStartCLILogin = "start_cli_login" as const;
export const ActionSubmitCLILoginCode = "submit_cli_login_code" as const;
export const ActionCancelCLILogin = "cancel_cli_login" as const;
export const ActionSwitchCLIAccount = "switch_cli_account" as const;
export const ActionRefreshCLIAccount = "refresh_cli_account" as const;
export const ActionUpdateCLIAccount = "update_cli_account" as const;
export const ActionDeleteCLIAccount = "delete_cli_account" as const;

export const EventCLIAccountUpdated = "cli_account.updated" as const;
export const EventCLILoginUpdated = "cli_account.login_updated" as const;

export type CLIAccountCLI = "codex" | "agy" | (string & {});

export type CLIAccountStorageFormat =
  | "unified"
  | "legacy"
  | "file"
  | "keychain"
  | (string & {});

export type CLIAccountStorageBackend =
  | "linux_file"
  | "macos_keychain"
  | "file"
  | "unsupported"
  | (string & {});

export type CLIAccountStatus =
  | "valid"
  | "expiring"
  | "expired"
  | "error"
  | "unknown"
  | (string & {});

export type CLILoginMode = "device_auth" | "url_code" | (string & {});

export type CLILoginState =
  | "starting"
  | "awaiting_user"
  | "verifying"
  | "succeeded"
  | "failed"
  | "cancelled"
  | "expired"
  | (string & {});

export interface CLIAccountQuotaBucket {
  id: string;
  name: string;
  window: "5h" | "weekly" | (string & {});
  remaining_fraction: number;
  reset_time?: string;
  description?: string;
}

export interface CLIAccountQuotaGroup {
  name: string;
  description?: string;
  buckets: CLIAccountQuotaBucket[];
}

export interface CLIAccountQuota {
  updated_at: number;
  groups: CLIAccountQuotaGroup[];
}

export interface CLIAccountSummary {
  account_id: string;
  cli: CLIAccountCLI;
  label: string;
  email?: string;
  tier?: string;
  auth_method?: string;
  storage_format: CLIAccountStorageFormat;
  active: boolean;
  keepalive_enabled: boolean;
  status: CLIAccountStatus;
  status_message?: string;
  expires_at?: number;
  last_checked_at?: number;
  last_refreshed_at?: number;
  quota?: CLIAccountQuota;
}

export interface CLILoginFlowView {
  flow_id: string;
  cli: CLIAccountCLI;
  label: string;
  mode: CLILoginMode;
  state: CLILoginState;
  auth_url?: string;
  user_code?: string;
  needs_code_input?: boolean;
  message?: string;
  account_id?: string;
  created_at: number;
  expires_at: number;
  updated_at: number;
}

export interface CLIAccountCLIStatus {
  cli: CLIAccountCLI;
  supported: boolean;
  storage_backend: CLIAccountStorageBackend;
  warning?: string;
  active_account_id?: string;
  accounts: CLIAccountSummary[];
  active_login_flow?: CLILoginFlowView;
}

export interface ListCLIAccountsRequest {
  cli?: CLIAccountCLI;
}

export interface ListCLIAccountsResponse {
  machine_id: string;
  enabled: boolean;
  allow_remote_login: boolean;
  keepalive_interval_sec: number;
  clis: CLIAccountCLIStatus[];
}

export interface StartCLILoginRequest {
  cli: CLIAccountCLI;
  label?: string;
  account_id?: string;
  activate_on_success?: boolean;
}

export interface StartCLILoginResponse {
  flow: CLILoginFlowView;
}

export interface SubmitCLILoginCodeRequest {
  flow_id: string;
  code: string;
}

export interface SubmitCLILoginCodeResponse {
  flow: CLILoginFlowView;
}

export interface CancelCLILoginRequest {
  flow_id: string;
}

export interface CancelCLILoginResponse {
  flow: CLILoginFlowView;
}

export interface GetCLILoginStatusRequest {
  flow_id: string;
}

export interface GetCLILoginStatusResponse {
  flow: CLILoginFlowView;
}

export interface SwitchCLIAccountRequest {
  cli: CLIAccountCLI;
  account_id: string;
}

export interface SwitchCLIAccountResponse {
  ok: boolean;
  account: CLIAccountSummary;
  runtime_recycled: boolean;
  deferred_until_idle?: boolean;
  active_turns?: number;
  notice?: string;
}

export interface RefreshCLIAccountRequest {
  cli: CLIAccountCLI;
  account_id?: string;
}

export interface RefreshCLIAccountResponse {
  ok: boolean;
  accounts: CLIAccountSummary[];
}

export interface UpdateCLIAccountRequest {
  cli: CLIAccountCLI;
  account_id: string;
  label?: string;
  keepalive_enabled?: boolean;
}

export interface UpdateCLIAccountResponse {
  ok: boolean;
  account: CLIAccountSummary;
}

export interface DeleteCLIAccountRequest {
  cli: CLIAccountCLI;
  account_id: string;
  force?: boolean;
}

export interface DeleteCLIAccountResponse {
  ok: boolean;
}

export interface CLIAccountUpdatedEvent {
  machine_id: string;
  cli: CLIAccountCLI;
  active_account_id?: string;
  accounts: CLIAccountSummary[];
}

export interface CLILoginUpdatedEvent {
  machine_id: string;
  flow: CLILoginFlowView;
}
