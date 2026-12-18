package protocol

// CLIAccountQuotaBucket represents a single rate-limit or usage bucket (e.g. 5h or weekly).
type CLIAccountQuotaBucket struct {
	ID                string  `json:"id"`
	Name              string  `json:"name"`
	Window            string  `json:"window"` // "5h" | "weekly" | string
	RemainingFraction float64 `json:"remaining_fraction"`
	ResetTime         string  `json:"reset_time,omitempty"`
	Description       string  `json:"description,omitempty"`
}

// CLIAccountQuotaGroup groups related quota buckets (e.g. by model family or tier).
type CLIAccountQuotaGroup struct {
	Name        string                  `json:"name"`
	Description string                  `json:"description,omitempty"`
	Buckets     []CLIAccountQuotaBucket `json:"buckets"`
}

// CLIAccountQuota holds the latest quota snapshot for a CLI account.
type CLIAccountQuota struct {
	UpdatedAt int64                  `json:"updated_at"`
	Groups    []CLIAccountQuotaGroup `json:"groups"`
}

// CLIAccountSummary is a strictly redacted view of a managed CLI OAuth account.
// It must NEVER contain access tokens, refresh tokens, or raw auth JSON.
type CLIAccountSummary struct {
	AccountID        string           `json:"account_id"`
	CLI              string           `json:"cli"` // "codex" | "agy"
	Label            string           `json:"label"`
	Email            string           `json:"email,omitempty"`
	Tier             string           `json:"tier,omitempty"`
	AuthMethod       string           `json:"auth_method,omitempty"`
	StorageFormat    string           `json:"storage_format"` // "unified" | "legacy" | "file" | "keychain"
	Active           bool             `json:"active"`
	KeepAliveEnabled bool             `json:"keepalive_enabled"`
	Status           string           `json:"status"` // "valid" | "expiring" | "expired" | "error" | "unknown"
	StatusMessage    string           `json:"status_message,omitempty"`
	ExpiresAt        int64            `json:"expires_at,omitempty"`
	LastCheckedAt    int64            `json:"last_checked_at,omitempty"`
	LastRefreshedAt  int64            `json:"last_refreshed_at,omitempty"`
	Quota            *CLIAccountQuota `json:"quota,omitempty"`
}

// CLILoginFlowView describes the state of an in-progress or recently completed remote CLI login flow.
type CLILoginFlowView struct {
	FlowID         string `json:"flow_id"`
	CLI            string `json:"cli"`
	Label          string `json:"label"`
	Mode           string `json:"mode"`  // "device_auth" | "url_code"
	State          string `json:"state"` // "starting" | "awaiting_user" | "verifying" | "succeeded" | "failed" | "cancelled" | "expired"
	AuthURL        string `json:"auth_url,omitempty"`
	UserCode       string `json:"user_code,omitempty"`
	NeedsCodeInput bool   `json:"needs_code_input,omitempty"`
	Message        string `json:"message,omitempty"`
	AccountID      string `json:"account_id,omitempty"`
	CreatedAt      int64  `json:"created_at"`
	ExpiresAt      int64  `json:"expires_at"`
	UpdatedAt      int64  `json:"updated_at"`
}

// CLIAccountCLIStatus reports account management capability and current accounts for one CLI.
type CLIAccountCLIStatus struct {
	CLI             string              `json:"cli"`
	Supported       bool                `json:"supported"`
	StorageBackend  string              `json:"storage_backend"` // "linux_file" | "macos_keychain" | "file" | "unsupported"
	Warning         string              `json:"warning,omitempty"`
	ActiveAccountID string              `json:"active_account_id,omitempty"`
	Accounts        []CLIAccountSummary `json:"accounts"`
	ActiveLoginFlow *CLILoginFlowView   `json:"active_login_flow,omitempty"`
}

// ListCLIAccountsRequest queries managed CLI accounts for a machine (optionally filtered by CLI).
type ListCLIAccountsRequest struct {
	CLI string `json:"cli,omitempty"`
}

// ListCLIAccountsResponse returns redacted account inventory and config summary for a machine.
type ListCLIAccountsResponse struct {
	MachineID            string                `json:"machine_id"`
	Enabled              bool                  `json:"enabled"`
	AllowRemoteLogin     bool                  `json:"allow_remote_login"`
	KeepAliveIntervalSec int                   `json:"keepalive_interval_sec"`
	CLIs                 []CLIAccountCLIStatus `json:"clis"`
}

// StartCLILoginRequest initiates a remote headless login flow for a CLI account.
type StartCLILoginRequest struct {
	CLI               string `json:"cli"`
	Label             string `json:"label,omitempty"`
	AccountID         string `json:"account_id,omitempty"`
	ActivateOnSuccess bool   `json:"activate_on_success,omitempty"`
}

// StartCLILoginResponse returns the newly started login flow view.
type StartCLILoginResponse struct {
	Flow CLILoginFlowView `json:"flow"`
}

// SubmitCLILoginCodeRequest submits a user-provided authorization code or callback URL for a login flow.
type SubmitCLILoginCodeRequest struct {
	FlowID string `json:"flow_id"`
	Code   string `json:"code"`
}

// SubmitCLILoginCodeResponse returns the updated login flow view after submitting the code.
type SubmitCLILoginCodeResponse struct {
	Flow CLILoginFlowView `json:"flow"`
}

// CancelCLILoginRequest cancels an active remote CLI login flow.
type CancelCLILoginRequest struct {
	FlowID string `json:"flow_id"`
}

// CancelCLILoginResponse returns the cancelled login flow view.
type CancelCLILoginResponse struct {
	Flow CLILoginFlowView `json:"flow"`
}

// GetCLILoginStatusRequest polls the state of a remote CLI login flow.
type GetCLILoginStatusRequest struct {
	FlowID string `json:"flow_id"`
}

// GetCLILoginStatusResponse returns the current login flow view.
type GetCLILoginStatusResponse struct {
	Flow CLILoginFlowView `json:"flow"`
}

// SwitchCLIAccountRequest switches the active OAuth account for a CLI on the machine.
type SwitchCLIAccountRequest struct {
	CLI       string `json:"cli"`
	AccountID string `json:"account_id"`
}

// SwitchCLIAccountResponse reports the result of switching accounts and whether idle runtimes were recycled.
type SwitchCLIAccountResponse struct {
	OK                bool              `json:"ok"`
	Account           CLIAccountSummary `json:"account"`
	RuntimeRecycled   bool              `json:"runtime_recycled"`
	DeferredUntilIdle bool              `json:"deferred_until_idle,omitempty"`
	ActiveTurns       int               `json:"active_turns,omitempty"`
	Notice            string            `json:"notice,omitempty"`
}

// RefreshCLIAccountRequest triggers a token/quota refresh for one account or all accounts of a CLI.
type RefreshCLIAccountRequest struct {
	CLI       string `json:"cli"`
	AccountID string `json:"account_id,omitempty"`
}

// RefreshCLIAccountResponse returns the refreshed account summaries for the CLI.
type RefreshCLIAccountResponse struct {
	OK       bool                `json:"ok"`
	Accounts []CLIAccountSummary `json:"accounts"`
}

// UpdateCLIAccountRequest updates mutable metadata (label, keepalive_enabled) on a managed CLI account.
type UpdateCLIAccountRequest struct {
	CLI              string  `json:"cli"`
	AccountID        string  `json:"account_id"`
	Label            *string `json:"label,omitempty"`
	KeepAliveEnabled *bool   `json:"keepalive_enabled,omitempty"`
}

// UpdateCLIAccountResponse returns the updated account summary.
type UpdateCLIAccountResponse struct {
	OK      bool              `json:"ok"`
	Account CLIAccountSummary `json:"account"`
}

// DeleteCLIAccountRequest removes a managed CLI account from local storage.
type DeleteCLIAccountRequest struct {
	CLI       string `json:"cli"`
	AccountID string `json:"account_id"`
	Force     bool   `json:"force,omitempty"`
}

// DeleteCLIAccountResponse confirms deletion of a managed CLI account.
type DeleteCLIAccountResponse struct {
	OK bool `json:"ok"`
}

// CLIAccountUpdatedEvent is an ephemeral real-time event broadcast when a CLI's account list or active account changes.
type CLIAccountUpdatedEvent struct {
	MachineID       string              `json:"machine_id"`
	CLI             string              `json:"cli"`
	ActiveAccountID string              `json:"active_account_id,omitempty"`
	Accounts        []CLIAccountSummary `json:"accounts"`
}

// CLILoginUpdatedEvent is an ephemeral real-time event broadcast when a remote CLI login flow transitions state.
type CLILoginUpdatedEvent struct {
	MachineID string           `json:"machine_id"`
	Flow      CLILoginFlowView `json:"flow"`
}
