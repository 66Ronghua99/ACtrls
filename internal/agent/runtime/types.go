package runtime

import (
	"context"
	"strings"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime/broker"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

// ResolvedImage holds a locally validated image attachment ready for driver transmission.
type ResolvedImage struct {
	MIMEType   string
	DataBase64 string
	Name       string
	SizeBytes  int
}

// ResolvedFile holds a locally validated, read-only project file context item.
type ResolvedFile struct {
	RelPath   string
	AbsPath   string
	URI       string
	MIMEType  string
	StartLine int
	EndLine   int
	Mode      string // "embedded" | "link"
	Content   string
	SizeBytes int64
}

// PromptInput carries user prompt text along with optional validated multimodal attachments.
type PromptInput struct {
	Text   string
	Images []ResolvedImage
	Files  []ResolvedFile
}

func (p PromptInput) HasContent() bool {
	return strings.TrimSpace(p.Text) != "" || len(p.Images) > 0 || len(p.Files) > 0
}

// SessionKey uniquely identifies a session within an agent-server instance.
type SessionKey struct {
	AgentType string
	SessionID string
}

func (k SessionKey) String() string {
	return k.AgentType + ":" + k.SessionID
}

const (
	ToolApprovalNone = ""
	ToolApprovalAll  = "all"
)

// ConfigPatch represents an incremental update to a session's runtime configuration.
type ConfigPatch struct {
	PermissionMode   *string `json:"permission_mode,omitempty"`
	Model            *string `json:"model,omitempty"`
	Effort           *string `json:"effort,omitempty"`
	AgentMode        *string `json:"agent_mode,omitempty"`
	AutoApproveTools bool    `json:"-"`
	ToolApprovalMode string  `json:"-"`
	UseBotBroker     bool    `json:"-"`
}

func (p ConfigPatch) EffectiveToolApprovalMode() string {
	if strings.ToLower(strings.TrimSpace(p.ToolApprovalMode)) == ToolApprovalAll {
		return ToolApprovalAll
	}
	if p.AutoApproveTools {
		return ToolApprovalAll
	}
	return ToolApprovalNone
}

func (p ConfigPatch) IsEmpty() bool {
	return p.PermissionMode == nil && p.Model == nil && p.Effort == nil && p.AgentMode == nil && !p.AutoApproveTools && p.ToolApprovalMode == ""
}

// InteractionResponse delivers the owner's decision or answers for a PendingInteraction.
type InteractionResponse struct {
	InteractionID string              `json:"interaction_id"`
	Decision      string              `json:"decision,omitempty"`
	Answers       map[string][]string `json:"answers,omitempty"`
	CustomTexts   map[string]string   `json:"custom_texts,omitempty"`
}

// OpenSessionRequest opens (creates or resumes) an interactive native session.
type OpenSessionRequest struct {
	AgentType   string
	SessionID   string // empty when CreateNew is true
	ProjectPath string
	AppDataDir   string // optional isolated CLI app-data dir (e.g. Orca agy-sessions/<hash>)
	CreateNew    bool
	UseBotBroker bool
	Patch        ConfigPatch
	Policy       config.CLIPolicy
}

// ActiveSessionSnapshot captures the driver's live view immediately after OpenSession.
type ActiveSessionSnapshot struct {
	SessionID string
	Config    protocol.SessionConfigState
	Commands  []protocol.SlashCommand
	Running   bool
}

// PermissionDecision captures a structured permission/approval decision made by a runtime driver.
type PermissionDecision struct {
	ToolTitle string `json:"tool_title,omitempty"`
	ToolKind  string `json:"tool_kind,omitempty"`
	Verdict   string `json:"verdict"` // "auto_approved" | "escalated" | "cancelled"
	OptionID  string `json:"option_id,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// DriverCallbacks receives asynchronous real-time events from a Driver.
// All callbacks must be safe for concurrent invocation by drivers.
type DriverCallbacks struct {
	OnConfigChanged        func(key SessionKey, cfg protocol.SessionConfigState)
	OnCommandsChanged      func(key SessionKey, commands []protocol.SlashCommand)
	OnActivity             func(key SessionKey, act protocol.LiveActivity)
	OnContentDelta         func(key SessionKey, turnID, deltaMarkdown string)
	OnInteractionRequested func(key SessionKey, item protocol.PendingInteraction)
	OnInteractionResolved  func(key SessionKey, interactionID string)
	OnTurnFinished         func(key SessionKey, turnID string, err error)
	OnProcessExited        func(agentType string, sessionIDs []string, err error)
	OnAutoApproved         func(key SessionKey, title, optionID string)
	OnPermissionDecision   func(key SessionKey, dec PermissionDecision)
}

// Driver abstracts a native bidirectional CLI protocol backend (ACP or Codex app-server).
type Driver interface {
	AgentType() string
	Available(policy config.CLIPolicy) bool
	SetCallbacks(cb DriverCallbacks)
	ListCatalog(ctx context.Context, policy config.CLIPolicy, projectPath string) (*protocol.CLICatalog, error)
	OpenSession(ctx context.Context, req OpenSessionRequest) (*ActiveSessionSnapshot, error)
	UpdateConfig(ctx context.Context, sessionID string, patch ConfigPatch, policy config.CLIPolicy) (*protocol.SessionConfigState, error)
	SendPrompt(ctx context.Context, sessionID string, input PromptInput, patch *ConfigPatch, policy config.CLIPolicy) error
	RespondInteraction(ctx context.Context, sessionID string, resp InteractionResponse) error
	CancelTurn(ctx context.Context, sessionID string) error
	CloseSession(ctx context.Context, sessionID string) error
	EvictIdleProcess(ctx context.Context, idleTTL time.Duration)
	Shutdown(ctx context.Context) error
}

// RevertableDriver is optionally implemented by Drivers that support native in-place
// conversation history truncation (e.g. Codex `thread/revert`).
type RevertableDriver interface {
	RevertSession(ctx context.Context, sessionID, projectPath, beforeTurnID string, userTurnIndex int, policy config.CLIPolicy) error
}

// ForkableDriver is optionally implemented by Drivers that support native session forking
// (Codex `thread/fork` with optional historical `lastTurnId`, ACP `session/fork` at tail).
type ForkableDriver interface {
	SupportsMidHistoryFork() bool
	ForkSession(ctx context.Context, sessionID, projectPath, lastTurnID string, userTurnIndex int, policy config.CLIPolicy) (string, error)
}

// ReattachedSession describes a live session reconstructed from the detached runtime broker.
type ReattachedSession struct {
	SessionID    string
	ProjectPath  string
	AppDataDir   string
	UseBotBroker bool
	Config       protocol.SessionConfigState
	Commands     []protocol.SlashCommand
	Running      bool
	TurnID       string
}

// BrokerAttachableDriver is optionally implemented by Drivers that host CLI child processes
// through the detached runtime broker and support seamless attach, replay, and detach.
type BrokerAttachableDriver interface {
	SetBrokerProvider(ensureFn func(ctx context.Context) (*broker.Client, error), registerConnFn func(procID string, conn *jsonrpcConn), unregisterConnFn func(procID string, conn *jsonrpcConn))
	AttachFromBroker(client *broker.Client, procs []broker.ProcSnapshot, tombstones []broker.ExitedTombstone) []ReattachedSession
	ReplayFromBroker(ctx context.Context, client *broker.Client) error
	Detach()
}

// BotBrokerAwareDriver is optionally implemented by BrokerAttachableDrivers that
// route UseBotBroker sessions to a dedicated Bot runtime broker instance.
type BotBrokerAwareDriver interface {
	SetBotBrokerProvider(
		ensureBotFn func(ctx context.Context) (*broker.Client, error),
		registerBotConnFn func(procID string, conn *jsonrpcConn),
		unregisterBotConnFn func(procID string, conn *jsonrpcConn),
	)
	AttachFromBotBroker(client *broker.Client, procs []broker.ProcSnapshot, tombstones []broker.ExitedTombstone) []ReattachedSession
}
