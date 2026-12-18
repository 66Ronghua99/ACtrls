package accounts

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/66Ronghua99/Hydra/internal/protocol"
)

const (
	CLICodex = "codex"
	CLIAgy   = "agy"

	StorageFormatUnified  = "unified"
	StorageFormatLegacy   = "legacy"
	StorageFormatFile     = "file"
	StorageFormatKeychain = "keychain"

	BackendLinuxFile     = "linux_file"
	BackendMacOSKeychain = "macos_keychain"
	BackendFile          = "file"
	BackendUnsupported   = "unsupported"

	StatusValid    = "valid"
	StatusExpiring = "expiring"
	StatusExpired  = "expired"
	StatusError    = "error"
	StatusUnknown  = "unknown"

	LoginModeDeviceAuth = "device_auth"
	LoginModeURLCode    = "url_code"

	LoginStateStarting     = "starting"
	LoginStateAwaitingUser = "awaiting_user"
	LoginStateVerifying    = "verifying"
	LoginStateSucceeded    = "succeeded"
	LoginStateFailed       = "failed"
	LoginStateCancelled    = "cancelled"
	LoginStateExpired      = "expired"

	// AgyLinuxSSHConnectionEnv forces Antigravity on headless Linux to use file-based
	// OAuth token storage instead of attempting gnome-keyring.
	AgyLinuxSSHConnectionEnv = "SSH_CONNECTION=127.0.0.1 0 127.0.0.1 22"

	DefaultLoginTTL        = 5 * time.Minute
	DefaultProbeTimeout    = 20 * time.Second
	DefaultKeychainTimeout = 10 * time.Second
	ExpiringThreshold      = 15 * time.Minute

	maxCredentialFileBytes = 2 << 20 // 2 MiB safety cap
	maxConfigFileBytes     = 256 << 10
	maxStatusMessageBytes  = 240
)

var (
	ErrDisabled            = errors.New("cli account management is disabled")
	ErrRemoteLoginDisabled = errors.New("remote cli login is disabled")
	ErrUnsupportedCLI      = errors.New("unsupported cli for account management")
	ErrInvalidInput        = errors.New("invalid account request")
	ErrNotFound            = errors.New("account or login flow not found")
	ErrConflict            = errors.New("account operation conflict")
	ErrActiveAccountDelete = errors.New("cannot delete active account without force=true")
)

// AccountMetadata holds non-secret metadata persisted per account in meta.json.
type AccountMetadata struct {
	AccountID        string                    `json:"account_id"`
	CLI              string                    `json:"cli"`
	Label            string                    `json:"label"`
	Email            string                    `json:"email,omitempty"`
	Tier             string                    `json:"tier,omitempty"`
	AuthMethod       string                    `json:"auth_method,omitempty"`
	StorageFormat    string                    `json:"storage_format"`
	KeepAliveEnabled bool                      `json:"keepalive_enabled"`
	Status           string                    `json:"status"`
	StatusMessage    string                    `json:"status_message,omitempty"`
	ExpiresAt        int64                     `json:"expires_at,omitempty"`
	LastCheckedAt    int64                     `json:"last_checked_at,omitempty"`
	LastRefreshedAt  int64                     `json:"last_refreshed_at,omitempty"`
	Quota            *protocol.CLIAccountQuota `json:"quota,omitempty"`
	Fingerprint      string                    `json:"fingerprint,omitempty"`
	CreatedAt        int64                     `json:"created_at"`
	UpdatedAt        int64                     `json:"updated_at"`
}

func (m AccountMetadata) ToSummary(active bool) protocol.CLIAccountSummary {
	status := m.Status
	if status == "" {
		status = StatusUnknown
	}
	var quotaCopy *protocol.CLIAccountQuota
	if m.Quota != nil {
		cp := protocol.CLIAccountQuota{
			UpdatedAt: m.Quota.UpdatedAt,
			Groups:    make([]protocol.CLIAccountQuotaGroup, len(m.Quota.Groups)),
		}
		for i, g := range m.Quota.Groups {
			buckets := make([]protocol.CLIAccountQuotaBucket, len(g.Buckets))
			copy(buckets, g.Buckets)
			cp.Groups[i] = protocol.CLIAccountQuotaGroup{
				Name:        g.Name,
				Description: g.Description,
				Buckets:     buckets,
			}
		}
		quotaCopy = &cp
	}
	return protocol.CLIAccountSummary{
		AccountID:        m.AccountID,
		CLI:              m.CLI,
		Label:            m.Label,
		Email:            m.Email,
		Tier:             m.Tier,
		AuthMethod:       m.AuthMethod,
		StorageFormat:    m.StorageFormat,
		Active:           active,
		KeepAliveEnabled: m.KeepAliveEnabled,
		Status:           status,
		StatusMessage:    RedactSecrets(m.StatusMessage),
		ExpiresAt:        m.ExpiresAt,
		LastCheckedAt:    m.LastCheckedAt,
		LastRefreshedAt:  m.LastRefreshedAt,
		Quota:            quotaCopy,
	}
}

// CLIState persists the active account ID for a single CLI in <vault>/<cli>/state.json.
type CLIState struct {
	ActiveAccountID string `json:"active_account_id,omitempty"`
	UpdatedAt       int64  `json:"updated_at"`
}

// CredentialPayload holds raw local CLI credential bytes. It must NEVER be logged
// or serialized into any wire protocol message.
type CredentialPayload struct {
	Format string
	Data   []byte
}

// ExtractedMeta holds non-secret metadata extracted locally from a credential payload.
type ExtractedMeta struct {
	Email      string
	Tier       string
	AuthMethod string
	ExpiresAt  int64
	Status     string
}

// ProbeResult is returned by CLIDriver.ProbeAndRefresh.
type ProbeResult struct {
	Status           string
	StatusMessage    string
	UpdatedPayload   *CredentialPayload
	Quota            *protocol.CLIAccountQuota
	Metadata         *ExtractedMeta
	RefreshedAt      int64
	CredentialsValid bool
}

// LoginUpdate reports incremental state transitions from a running headless login process.
type LoginUpdate struct {
	State          string
	AuthURL        string
	UserCode       string
	NeedsCodeInput bool
	Message        string
}

// LoginResult is sent once when a running headless login finishes.
type LoginResult struct {
	Payload *CredentialPayload
	Err     error
	State   string // succeeded | failed | cancelled | expired
	Message string
}

// LoginStartOptions configures a headless login subprocess.
type LoginStartOptions struct {
	Timeout  time.Duration
	OnUpdate func(LoginUpdate)
}

// RunningLogin represents an active headless login subprocess managed by a CLIDriver.
type RunningLogin struct {
	Mode           string
	NeedsCodeInput bool
	SubmitCode     func(code string) error
	Cancel         func()
	Done           <-chan LoginResult
}

// KeychainStore abstracts macOS Keychain generic-password operations for testability.
type KeychainStore interface {
	Read(ctx context.Context, service, account string) ([]byte, bool, error)
	Write(ctx context.Context, service, account string, data []byte) error
	Delete(ctx context.Context, service, account string) error
}

// AgyCredentialBackend abstracts OS-specific Antigravity credential storage.
type AgyCredentialBackend interface {
	BackendName() string
	Supported() bool
	SharedActiveStore() bool
	ReadActive(ctx context.Context) (*CredentialPayload, error)
	WriteActive(ctx context.Context, payload CredentialPayload) error
	ClearActive(ctx context.Context) error
}

// CLIDriver abstracts per-CLI credential storage, metadata parsing, probing, and headless login.
type CLIDriver interface {
	CLI() string
	Supported() bool
	StorageBackend() string
	SharedActiveStore() bool
	Warning(ctx context.Context) string
	ReadActive(ctx context.Context) (*CredentialPayload, error)
	WriteActive(ctx context.Context, payload CredentialPayload) error
	ClearActive(ctx context.Context) error
	ExtractMetadata(payload CredentialPayload) ExtractedMeta
	ProbeAndRefresh(ctx context.Context, payload CredentialPayload, isActive bool) (*ProbeResult, error)
	StartLogin(ctx context.Context, opts LoginStartOptions) (*RunningLogin, error)
}

var (
	reANSIOSC       = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	reANSICSI       = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	reJWT           = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*`)
	reJSONSecretKV  = regexp.MustCompile(`(?i)"(?:access_token|refresh_token|id_token|client_secret|api_key|openai_api_key|token)"\s*:\s*"[^"]*"`)
	reBearerToken   = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{8,}`)
	reQuerySecretKV = regexp.MustCompile(`(?i)([?&](?:code|token|access_token|refresh_token|id_token)=)[^&\s]+`)
)

// stripANSI removes ANSI CSI and OSC terminal escape sequences.
func stripANSI(s string) string {
	s = reANSIOSC.ReplaceAllString(s, "")
	s = reANSICSI.ReplaceAllString(s, "")
	return s
}

// RedactSecrets scrubs JWTs, OAuth token JSON fields, bearer tokens, OAuth query codes,
// and any explicit secret values from human-readable status/error text.
func RedactSecrets(text string, extraSecrets ...string) string {
	out := strings.TrimSpace(stripANSI(text))
	if out == "" {
		return ""
	}
	for _, sec := range extraSecrets {
		sec = strings.TrimSpace(sec)
		if len(sec) >= 4 {
			out = strings.ReplaceAll(out, sec, "[REDACTED]")
		}
	}
	out = reJWT.ReplaceAllString(out, "[REDACTED_JWT]")
	out = reJSONSecretKV.ReplaceAllString(out, `"[REDACTED_TOKEN]"`)
	out = reBearerToken.ReplaceAllString(out, "Bearer [REDACTED]")
	out = reQuerySecretKV.ReplaceAllString(out, "${1}[REDACTED]")
	if len(out) > maxStatusMessageBytes {
		out = out[:maxStatusMessageBytes] + "..."
	}
	return out
}

// statusFromExpiry classifies a Unix timestamp expiry against now.
func statusFromExpiry(exp int64, now time.Time) string {
	if exp <= 0 {
		return StatusUnknown
	}
	expTime := time.Unix(exp, 0)
	if !expTime.After(now) {
		return StatusExpired
	}
	if expTime.Sub(now) <= ExpiringThreshold {
		return StatusExpiring
	}
	return StatusValid
}

// mergeEnv overlays extra KEY=VALUE pairs onto base env, replacing matching keys.
func mergeEnv(base []string, extra ...string) []string {
	if len(base) == 0 {
		base = os.Environ()
	}
	out := make([]string, 0, len(base)+len(extra))
	index := make(map[string]int, len(base)+len(extra))
	add := func(kv string) {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			return
		}
		k := kv[:eq]
		if idx, ok := index[k]; ok {
			out[idx] = kv
			return
		}
		index[k] = len(out)
		out = append(out, kv)
	}
	for _, kv := range base {
		add(kv)
	}
	for _, kv := range extra {
		add(kv)
	}
	return out
}

// newGroupCommand creates an exec.Cmd isolated in its own process group so
// cancellation or timeout kills all child processes cleanly.
func newGroupCommand(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd
}

// killProcessGroup forcefully terminates the process group of cmd if running.
func killProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 0 {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
