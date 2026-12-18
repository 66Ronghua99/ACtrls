package broker

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
)

const (
	ProtocolVersion           = 1
	MaxFrameBytes             = 16*1024*1024 + 64*1024
	DefaultRingMaxBytes       = 512 * 1024
	DefaultRingMaxFrames      = 1000
	DefaultMaxSingleRingBytes = 128 * 1024
	DefaultCriticalMaxFrames  = 64
	DefaultPendingMaxReqs     = 64
	DefaultIdleExitTTL        = 5 * time.Minute
	DefaultOrphanEvictTTL     = 30 * time.Minute

	maxChildRPCLineBytes = 16 * 1024 * 1024
	maxStderrTailBytes   = 4096
	maxStderrLineBytes   = 2048
	maxTombstones        = 128

	envBrokerRole   = "HYDRA_RUNTIME_BROKER_ROLE"
	envBrokerSocket = "HYDRA_RUNTIME_BROKER_SOCK"
	envBrokerLock   = "HYDRA_RUNTIME_BROKER_LOCK"

	// CapabilityAgySSHConnectionEnv advertises that the broker accepts controlled
	// SSH_CONNECTION env overrides for `agy` and defaults Linux `agy` child processes
	// to file-backed OAuth storage without requiring systemd service edits.
	CapabilityAgySSHConnectionEnv = "agy_ssh_connection_env"

	// DefaultAgyLinuxSSHConnectionEnv forces Linux `agy` processes to select pure
	// file-based OAuth storage via composite_token_storage rather than failing
	// against a locked headless gnome-keyring.
	DefaultAgyLinuxSSHConnectionEnv = "SSH_CONNECTION=127.0.0.1 0 127.0.0.1 22"
)

// CurrentCapabilities returns the capability tokens advertised by this broker binary.
func CurrentCapabilities() []string {
	return []string{CapabilityAgySSHConnectionEnv}
}

// DefaultSocketPath returns the canonical Unix domain socket path for the runtime broker.
func DefaultSocketPath(configDir string) string {
	dir := strings.TrimSpace(configDir)
	if dir == "" {
		dir = config.DefaultConfigDir()
	}
	return filepath.Join(dir, "run", "runtime-broker-v1.sock")
}

// DefaultLockPath returns the canonical advisory lock file path for the runtime broker.
func DefaultLockPath(configDir string) string {
	dir := strings.TrimSpace(configDir)
	if dir == "" {
		dir = config.DefaultConfigDir()
	}
	return filepath.Join(dir, "run", "runtime-broker-v1.lock")
}

// DefaultBotSocketPath returns the canonical Unix domain socket path for the dedicated Bot runtime broker.
func DefaultBotSocketPath(configDir string) string {
	dir := strings.TrimSpace(configDir)
	if dir == "" {
		dir = config.DefaultConfigDir()
	}
	return filepath.Join(dir, "run", "runtime-broker-bot-v1.sock")
}

// DefaultBotLockPath returns the canonical advisory lock file path for the dedicated Bot runtime broker.
func DefaultBotLockPath(configDir string) string {
	dir := strings.TrimSpace(configDir)
	if dir == "" {
		dir = config.DefaultConfigDir()
	}
	return filepath.Join(dir, "run", "runtime-broker-bot-v1.lock")
}

// DefaultRunSocketPath returns the canonical scoped Bot Task Hub run socket path.
func DefaultRunSocketPath(configDir string) string {
	dir := strings.TrimSpace(configDir)
	if dir == "" {
		dir = config.DefaultConfigDir()
	}
	return filepath.Join(dir, "run", "run.sock")
}

// ProcID returns the canonical broker process identifier `<agentType>:<cleanAppDataDir>`.
func ProcID(agentType, appDataDir string) string {
	agent := strings.TrimSpace(agentType)
	dir := strings.TrimSpace(appDataDir)
	if dir != "" {
		dir = filepath.Clean(dir)
	}
	return agent + ":" + dir
}

// Options configures a standalone runtime broker Server.
type Options struct {
	ConfigDir      string
	SocketPath     string
	LockPath       string
	GeminiDir      string
	BotMode        bool
	IdleExitTTL    time.Duration
	OrphanEvictTTL time.Duration
}

// SpawnOptions configures DialOrSpawn for connecting to or lazily launching the broker.
type SpawnOptions struct {
	ConfigDir  string
	SocketPath string
	LockPath   string
	Executable string
	BotMode    bool
}

// EnsureProcRequest asks the broker to ensure a managed CLI child process is running.
type EnsureProcRequest struct {
	ProcID       string   `json:"proc_id,omitempty"`
	AgentType    string   `json:"agent_type"`
	AppDataDir   string   `json:"app_data_dir,omitempty"`
	EnvOverrides []string `json:"env_overrides,omitempty"`
}

// PendingServerRequest captures a server-initiated JSON-RPC request awaiting a client response.
type PendingServerRequest struct {
	RawID      json.RawMessage `json:"raw_id"`
	Method     string          `json:"method"`
	Params     json.RawMessage `json:"params,omitempty"`
	RawLine    json.RawMessage `json:"raw_line"`
	ReceivedAt int64           `json:"received_at"`
}

// BufferedFrame represents a sequenced JSON-RPC stdout line retained in the broker buffer.
type BufferedFrame struct {
	Seq      uint64          `json:"seq"`
	Line     json.RawMessage `json:"line"`
	Critical bool            `json:"critical,omitempty"`
}

// ProcSnapshot describes the live state of a broker-managed CLI process.
type ProcSnapshot struct {
	ProcID                string                     `json:"proc_id"`
	AgentType             string                     `json:"agent_type"`
	AppDataDir            string                     `json:"app_data_dir,omitempty"`
	Binary                string                     `json:"binary"`
	PID                   int                        `json:"pid"`
	StartedAt             int64                      `json:"started_at"`
	InitResult            json.RawMessage            `json:"init_result,omitempty"`
	NextRPCIDFloor        int64                      `json:"next_rpc_id_floor"`
	Sessions              map[string]json.RawMessage `json:"sessions,omitempty"`
	PendingServerRequests []PendingServerRequest     `json:"pending_server_requests,omitempty"`
	StderrTail            string                     `json:"stderr_tail,omitempty"`
	BufferStartSeq        uint64                     `json:"buffer_start_seq"`
	BufferEndSeq          uint64                     `json:"buffer_end_seq"`
	DroppedFrames         uint64                     `json:"dropped_frames"`
	BufferedBytes         int                        `json:"buffered_bytes"`
	BufferedFrames        int                        `json:"buffered_frames"`
}

// ExitedTombstone records a CLI process that exited while no controller was attached.
type ExitedTombstone struct {
	ProcID     string   `json:"proc_id"`
	AgentType  string   `json:"agent_type"`
	SessionIDs []string `json:"session_ids,omitempty"`
	ExitErr    string   `json:"exit_err,omitempty"`
	ExitedAt   int64    `json:"exited_at"`
}

// WelcomePayload is returned by the broker in response to the initial hello handshake.
type WelcomePayload struct {
	ProtocolVersion  int               `json:"protocol_version"`
	BrokerPID        int               `json:"broker_pid"`
	StartedAt        int64             `json:"started_at"`
	BinaryVersion    string            `json:"binary_version,omitempty"`
	BinaryCommit     string            `json:"binary_commit,omitempty"`
	Capabilities     []string          `json:"capabilities,omitempty"`
	Procs            []ProcSnapshot    `json:"procs"`
	ExitedTombstones []ExitedTombstone `json:"exited_tombstones,omitempty"`
}

// HasCapability reports whether the broker advertised capability cap in its handshake.
func (w *WelcomePayload) HasCapability(cap string) bool {
	if w == nil || cap == "" {
		return false
	}
	for _, c := range w.Capabilities {
		if c == cap {
			return true
		}
	}
	return false
}

// IsStaleWelcome reports whether a running broker's welcome payload indicates an
// older binary that should roll over once idle (missing current capabilities or
// running a different released version/commit than the current agent-server).
func IsStaleWelcome(w *WelcomePayload, curVersion, curCommit string) bool {
	if w == nil {
		return false
	}
	return isStaleBrokerIdentity(w.BinaryVersion, w.BinaryCommit, w.HasCapability, curVersion, curCommit)
}

func isStaleBrokerIdentity(brokerVersion, brokerCommit string, hasCap func(string) bool, curVersion, curCommit string) bool {
	for _, required := range CurrentCapabilities() {
		if hasCap == nil || !hasCap(required) {
			return true
		}
	}
	curCommit = strings.TrimSpace(curCommit)
	brokerCommit = strings.TrimSpace(brokerCommit)
	if isConcreteBuildToken(curCommit) && brokerCommit != curCommit {
		return true
	}
	curVersion = strings.TrimSpace(curVersion)
	brokerVersion = strings.TrimSpace(brokerVersion)
	if isConcreteVersionToken(curVersion) && brokerVersion != curVersion {
		return true
	}
	return false
}

func isConcreteBuildToken(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "none", "unknown", "dev", "dev-local":
		return false
	default:
		return true
	}
}

func isConcreteVersionToken(v string) bool {
	return isConcreteBuildToken(v)
}

// ReplayResult returns buffered frames and unanswered server requests after a sequence cursor.
type ReplayResult struct {
	Frames                []BufferedFrame        `json:"frames"`
	PendingServerRequests []PendingServerRequest `json:"pending_server_requests,omitempty"`
	DroppedFrames         uint64                 `json:"dropped_frames"`
	BufferStartSeq        uint64                 `json:"buffer_start_seq,omitempty"`
	BufferEndSeq          uint64                 `json:"buffer_end_seq,omitempty"`
}

// BrokerStatus summarizes the running broker and all managed child processes.
type BrokerStatus struct {
	ProtocolVersion int            `json:"protocol_version"`
	BrokerPID       int            `json:"broker_pid"`
	StartedAt       int64          `json:"started_at"`
	BinaryVersion   string         `json:"binary_version,omitempty"`
	BinaryCommit    string         `json:"binary_commit,omitempty"`
	Capabilities    []string       `json:"capabilities,omitempty"`
	Procs           []ProcSnapshot `json:"procs"`
}

// ClientHandlers receives asynchronous push events from the broker.
type ClientHandlers struct {
	// ManualAck disables automatic batched acknowledgement in Client.readLoop so the
	// caller can call Client.RecordAck (or Client.Ack) only after dispatching a frame.
	ManualAck      bool
	OnStdout       func(procID string, seq uint64, line []byte, replayed bool)
	OnStderr       func(procID, line string)
	OnProcExited   func(procID, agentType string, sessionIDs []string, exitErr string)
	OnDisconnected func(err error)
}

// Wire protocol message types.
const (
	msgTypeHello          = "hello"
	msgTypeResp           = "resp"
	msgTypeProcEnsure     = "proc.ensure"
	msgTypeProcSetInit    = "proc.set_init_result"
	msgTypeProcStdin      = "proc.stdin"
	msgTypeProcReplay     = "proc.replay"
	msgTypeProcAck        = "proc.ack"
	msgTypeProcUpsertSess = "proc.upsert_session"
	msgTypeProcDeleteSess = "proc.delete_session"
	msgTypeProcKill       = "proc.kill"
	msgTypeBrokerStatus   = "broker.status"
	msgTypeBrokerKillAll  = "broker.kill_all"

	msgTypeEventStdout     = "proc.stdout"
	msgTypeEventStderr     = "proc.stderr"
	msgTypeEventProcExited = "proc.exited"
)

type wireMessage struct {
	Type    string          `json:"type"`
	ReqID   uint64          `json:"req_id,omitempty"`
	Error   string          `json:"error,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type helloPayload struct {
	ProtocolVersion int  `json:"protocol_version"`
	ClientPID       int  `json:"client_pid"`
	ReadOnly        bool `json:"read_only,omitempty"`
}

type setInitResultPayload struct {
	ProcID     string          `json:"proc_id"`
	InitResult json.RawMessage `json:"init_result,omitempty"`
}

type stdinPayload struct {
	ProcID  string          `json:"proc_id"`
	Line    json.RawMessage `json:"line,omitempty"`
	RawLine []byte          `json:"raw_line,omitempty"`
}

type replayRequestPayload struct {
	ProcID   string `json:"proc_id"`
	AfterSeq uint64 `json:"after_seq"`
}

type ackPayload struct {
	ProcID string `json:"proc_id"`
	Seq    uint64 `json:"seq"`
}

type upsertSessionPayload struct {
	ProcID    string          `json:"proc_id"`
	SessionID string          `json:"session_id"`
	Meta      json.RawMessage `json:"meta,omitempty"`
}

type deleteSessionPayload struct {
	ProcID    string `json:"proc_id"`
	SessionID string `json:"session_id"`
}

type procIDPayload struct {
	ProcID string `json:"proc_id"`
}

type killAllPayload struct {
	StopBroker bool `json:"stop_broker"`
}

type stdoutEventPayload struct {
	ProcID   string          `json:"proc_id"`
	Seq      uint64          `json:"seq"`
	Line     json.RawMessage `json:"line"`
	Replayed bool            `json:"replayed,omitempty"`
}

type stderrEventPayload struct {
	ProcID string `json:"proc_id"`
	Line   string `json:"line"`
}

type procExitedEventPayload struct {
	ProcID     string   `json:"proc_id"`
	AgentType  string   `json:"agent_type"`
	SessionIDs []string `json:"session_ids,omitempty"`
	ExitErr    string   `json:"exit_err,omitempty"`
}

// wireEncodeError marks a pre-write framing error (marshal or frame-size check)
// where zero bytes were written to the underlying io.Writer.
type wireEncodeError struct {
	err error
}

func (e *wireEncodeError) Error() string { return e.err.Error() }
func (e *wireEncodeError) Unwrap() error { return e.err }

func isWireEncodeError(err error) bool {
	var encErr *wireEncodeError
	return errors.As(err, &encErr)
}

func writeWireFrame(w io.Writer, msg wireMessage) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return &wireEncodeError{err: fmt.Errorf("marshal wire frame: %w", err)}
	}
	if len(data) == 0 || len(data) > MaxFrameBytes {
		return &wireEncodeError{err: fmt.Errorf("wire frame size %d exceeds limit %d", len(data), MaxFrameBytes)}
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(data)))
	bufs := net.Buffers{hdr[:], data}
	if _, err := bufs.WriteTo(w); err != nil {
		return err
	}
	return nil
}

func readWireFrame(r io.Reader) (wireMessage, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return wireMessage{}, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n == 0 || n > uint32(MaxFrameBytes) {
		return wireMessage{}, fmt.Errorf("invalid wire frame length %d (max %d)", n, MaxFrameBytes)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return wireMessage{}, err
	}
	var msg wireMessage
	if err := json.Unmarshal(buf, &msg); err != nil {
		return wireMessage{}, fmt.Errorf("decode wire frame: %w", err)
	}
	return msg, nil
}

func cloneRaw(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	out := make(json.RawMessage, len(raw))
	copy(out, raw)
	return out
}
