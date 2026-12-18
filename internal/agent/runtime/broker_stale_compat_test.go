package runtime

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime/broker"
)

type mockBrokerWireMsg struct {
	Type    string          `json:"type"`
	ReqID   uint64          `json:"req_id,omitempty"`
	Error   string          `json:"error,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

func mockReadFrame(r io.Reader) (mockBrokerWireMsg, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return mockBrokerWireMsg{}, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return mockBrokerWireMsg{}, err
	}
	var msg mockBrokerWireMsg
	if err := json.Unmarshal(buf, &msg); err != nil {
		return mockBrokerWireMsg{}, err
	}
	return msg, nil
}

func mockWriteFrame(w io.Writer, msg mockBrokerWireMsg) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(data)))
	bufs := net.Buffers{hdr[:], data}
	_, err = bufs.WriteTo(w)
	return err
}

type mockLegacyBroker struct {
	sockPath string
	ln       net.Listener

	mu                 sync.Mutex
	capabilities       []string
	binaryVersion      string
	binaryCommit       string
	rejectSSHConn      bool
	procs              map[string]broker.ProcSnapshot
	ensureCalls        []broker.EnsureProcRequest
	killAllStopCalled  bool
	killProcCalled     []string
	stopped            bool
	stopOnce           sync.Once
	wg                 sync.WaitGroup
}

func startMockLegacyBroker(t *testing.T, sockPath string, opts func(*mockLegacyBroker)) *mockLegacyBroker {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
		t.Fatalf("mkdir sock dir: %v", err)
	}
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix %s: %v", sockPath, err)
	}
	m := &mockLegacyBroker{
		sockPath:      sockPath,
		ln:            ln,
		binaryVersion: "v0.2.0",
		binaryCommit:  "legacy01",
		rejectSSHConn: true,
		procs:         make(map[string]broker.ProcSnapshot),
	}
	if opts != nil {
		opts(m)
	}
	m.wg.Add(1)
	go m.acceptLoop()
	t.Cleanup(func() { m.stop() })
	return m
}

func (m *mockLegacyBroker) stop() {
	m.stopOnce.Do(func() {
		m.mu.Lock()
		m.stopped = true
		m.mu.Unlock()
		_ = m.ln.Close()
		_ = os.Remove(m.sockPath)
		m.wg.Wait()
	})
}

func (m *mockLegacyBroker) acceptLoop() {
	defer m.wg.Done()
	for {
		conn, err := m.ln.Accept()
		if err != nil {
			return
		}
		m.wg.Add(1)
		go func(c net.Conn) {
			defer m.wg.Done()
			defer c.Close()
			m.serveConn(c)
		}(conn)
	}
}

func (m *mockLegacyBroker) snapshotProcsLocked() []broker.ProcSnapshot {
	out := make([]broker.ProcSnapshot, 0, len(m.procs))
	for _, p := range m.procs {
		out = append(out, p)
	}
	return out
}

func (m *mockLegacyBroker) serveConn(c net.Conn) {
	first, err := mockReadFrame(c)
	if err != nil || first.Type != "hello" {
		return
	}
	var hello struct {
		ReadOnly bool `json:"read_only"`
	}
	_ = json.Unmarshal(first.Payload, &hello)

	m.mu.Lock()
	procs := m.snapshotProcsLocked()
	caps := append([]string(nil), m.capabilities...)
	ver := m.binaryVersion
	commit := m.binaryCommit
	m.mu.Unlock()

	if hello.ReadOnly {
		b, _ := json.Marshal(broker.BrokerStatus{
			ProtocolVersion: broker.ProtocolVersion,
			BrokerPID:       os.Getpid(),
			StartedAt:       time.Now().Unix(),
			BinaryVersion:   ver,
			BinaryCommit:    commit,
			Capabilities:    caps,
			Procs:           procs,
		})
		_ = mockWriteFrame(c, mockBrokerWireMsg{Type: "resp", ReqID: first.ReqID, Payload: b})
		return
	}

	wb, _ := json.Marshal(broker.WelcomePayload{
		ProtocolVersion: broker.ProtocolVersion,
		BrokerPID:       os.Getpid(),
		StartedAt:       time.Now().Unix(),
		BinaryVersion:   ver,
		BinaryCommit:    commit,
		Capabilities:    caps,
		Procs:           procs,
	})
	if err := mockWriteFrame(c, mockBrokerWireMsg{Type: "resp", ReqID: first.ReqID, Payload: wb}); err != nil {
		return
	}

	var writeMu sync.Mutex
	sendFrame := func(msg mockBrokerWireMsg) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return mockWriteFrame(c, msg)
	}

	for {
		msg, err := mockReadFrame(c)
		if err != nil {
			return
		}
		switch msg.Type {
		case "proc.ensure":
			var req broker.EnsureProcRequest
			_ = json.Unmarshal(msg.Payload, &req)
			m.mu.Lock()
			m.ensureCalls = append(m.ensureCalls, req)
			rejectSSH := m.rejectSSHConn
			m.mu.Unlock()

			if rejectSSH {
				rejected := false
				for _, kv := range req.EnvOverrides {
					if strings.HasPrefix(kv, "SSH_CONNECTION=") {
						_ = sendFrame(mockBrokerWireMsg{
							Type:  "resp",
							ReqID: msg.ReqID,
							Error: `disallowed env_override key "SSH_CONNECTION"`,
						})
						rejected = true
						break
					}
				}
				if rejected {
					continue
				}
			}

			procID := req.ProcID
			if procID == "" {
				procID = broker.ProcID(req.AgentType, req.AppDataDir)
			}
			snap := broker.ProcSnapshot{
				ProcID:         procID,
				AgentType:      req.AgentType,
				AppDataDir:     req.AppDataDir,
				Binary:         req.AgentType,
				PID:            99999,
				StartedAt:      time.Now().Unix(),
				InitResult:     json.RawMessage(`{"protocolVersion":1}`),
				NextRPCIDFloor: 1,
			}
			m.mu.Lock()
			m.procs[procID] = snap
			m.mu.Unlock()
			b, _ := json.Marshal(snap)
			_ = sendFrame(mockBrokerWireMsg{Type: "resp", ReqID: msg.ReqID, Payload: b})

		case "proc.kill":
			var req struct {
				ProcID string `json:"proc_id"`
			}
			_ = json.Unmarshal(msg.Payload, &req)
			m.mu.Lock()
			m.killProcCalled = append(m.killProcCalled, req.ProcID)
			delete(m.procs, req.ProcID)
			m.mu.Unlock()
			_ = sendFrame(mockBrokerWireMsg{Type: "resp", ReqID: msg.ReqID, Payload: json.RawMessage(`{"ok":true}`)})

		case "broker.status":
			m.mu.Lock()
			st := broker.BrokerStatus{
				ProtocolVersion: broker.ProtocolVersion,
				BrokerPID:       os.Getpid(),
				StartedAt:       time.Now().Unix(),
				BinaryVersion:   m.binaryVersion,
				BinaryCommit:    m.binaryCommit,
				Capabilities:    append([]string(nil), m.capabilities...),
				Procs:           m.snapshotProcsLocked(),
			}
			m.mu.Unlock()
			b, _ := json.Marshal(st)
			_ = sendFrame(mockBrokerWireMsg{Type: "resp", ReqID: msg.ReqID, Payload: b})

		case "broker.kill_all":
			var req struct {
				StopBroker bool `json:"stop_broker"`
			}
			_ = json.Unmarshal(msg.Payload, &req)
			m.mu.Lock()
			m.procs = make(map[string]broker.ProcSnapshot)
			if req.StopBroker {
				m.killAllStopCalled = true
			}
			m.mu.Unlock()
			_ = sendFrame(mockBrokerWireMsg{Type: "resp", ReqID: msg.ReqID, Payload: json.RawMessage(`{"ok":true}`)})
			if req.StopBroker {
				go m.stop()
				return
			}
		}
	}
}

func makeShortBrokerTestSock(t *testing.T, name string) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "hb-")
	if err != nil {
		t.Fatalf("mkdtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, name)
}

func TestLegacyBrokerWithoutCapabilityStripsSSHConnectionOnEnsureProc(t *testing.T) {
	sock := makeShortBrokerTestSock(t, "legacy.sock")
	srv := startMockLegacyBroker(t, sock, nil)

	client, welcome, err := broker.Dial(context.Background(), sock, broker.ClientHandlers{})
	if err != nil {
		t.Fatalf("Dial legacy broker: %v", err)
	}
	defer func() { _ = client.Close() }()
	if welcome.HasCapability(broker.CapabilityAgySSHConnectionEnv) {
		t.Fatalf("legacy broker must not advertise %q", broker.CapabilityAgySSHConnectionEnv)
	}

	drv := NewACPDriver(ACPDriverOptions{
		AgentType:     "agy",
		DefaultBinary: "agy",
		ExtraEnv: []string{
			"HYDRA_SOCK=/tmp/control.sock",
			broker.DefaultAgyLinuxSSHConnectionEnv,
		},
	})
	drv.SetBrokerProvider(
		func(ctx context.Context) (*broker.Client, error) { return client, nil },
		func(string, *jsonrpcConn) {},
		func(string, *jsonrpcConn) {},
	)

	conn, release, err := drv.acquireConnForDir(context.Background(), config.CLIPolicy{}, "", false)
	if err != nil {
		t.Fatalf("acquireConnForDir against legacy broker failed: %v", err)
	}
	release()
	_ = conn.Close(context.Background())

	srv.mu.Lock()
	calls := append([]broker.EnsureProcRequest(nil), srv.ensureCalls...)
	srv.mu.Unlock()
	if len(calls) != 1 {
		t.Fatalf("expected 1 EnsureProc call (proactively stripped), got %d", len(calls))
	}
	for _, kv := range calls[0].EnvOverrides {
		if strings.HasPrefix(kv, "SSH_CONNECTION=") {
			t.Fatalf("expected SSH_CONNECTION to be stripped proactively for legacy broker, got %v", calls[0].EnvOverrides)
		}
	}
	if len(calls[0].EnvOverrides) != 1 || calls[0].EnvOverrides[0] != "HYDRA_SOCK=/tmp/control.sock" {
		t.Fatalf("expected HYDRA_SOCK preserved, got %v", calls[0].EnvOverrides)
	}
}

func TestEnsureProcFallbackRetryWhenBrokerRejectsSSHConnection(t *testing.T) {
	sock := makeShortBrokerTestSock(t, "fallback.sock")
	// Simulate a broker that advertises the capability yet rejects SSH_CONNECTION,
	// exercising the defense-in-depth fallback retry.
	srv := startMockLegacyBroker(t, sock, func(m *mockLegacyBroker) {
		m.capabilities = []string{broker.CapabilityAgySSHConnectionEnv}
		m.rejectSSHConn = true
	})

	client, _, err := broker.Dial(context.Background(), sock, broker.ClientHandlers{})
	if err != nil {
		t.Fatalf("Dial broker: %v", err)
	}
	defer func() { _ = client.Close() }()

	drv := NewACPDriver(ACPDriverOptions{
		AgentType:     "agy",
		DefaultBinary: "agy",
		ExtraEnv: []string{
			"HYDRA_SOCK=/tmp/control.sock",
			broker.DefaultAgyLinuxSSHConnectionEnv,
		},
	})
	drv.SetBrokerProvider(
		func(ctx context.Context) (*broker.Client, error) { return client, nil },
		func(string, *jsonrpcConn) {},
		func(string, *jsonrpcConn) {},
	)

	conn, release, err := drv.acquireConnForDir(context.Background(), config.CLIPolicy{}, "", false)
	if err != nil {
		t.Fatalf("expected fallback retry to succeed, got: %v", err)
	}
	release()
	_ = conn.Close(context.Background())

	srv.mu.Lock()
	calls := append([]broker.EnsureProcRequest(nil), srv.ensureCalls...)
	srv.mu.Unlock()
	if len(calls) != 2 {
		t.Fatalf("expected 2 EnsureProc calls (initial + fallback retry), got %d", len(calls))
	}
	for _, kv := range calls[1].EnvOverrides {
		if strings.HasPrefix(kv, "SSH_CONNECTION=") {
			t.Fatalf("expected retry to omit SSH_CONNECTION, got %v", calls[1].EnvOverrides)
		}
	}
}

func TestAttachExistingRollsOverIdleStaleBrokerAndPreservesActiveStaleBroker(t *testing.T) {
	t.Run("idle stale broker is stopped during AttachExisting", func(t *testing.T) {
		sock := makeShortBrokerTestSock(t, "stale-idle.sock")
		botSock := makeShortBrokerTestSock(t, "stale-bot-absent.sock")
		srv := startMockLegacyBroker(t, sock, nil)

		cfg := &config.Config{
			EnabledCLIs: []string{"agy"},
			CLIPolicies: map[string]config.CLIPolicy{"agy": {}},
		}
		drv := NewACPDriver(ACPDriverOptions{AgentType: "agy", DefaultBinary: "agy"})
		mgr := NewManager(cfg, nil, []Driver{drv}, ManagerCallbacks{})
		mgr.SetBrokerConfig(broker.SpawnOptions{SocketPath: sock})
		mgr.SetBotBrokerConfig(broker.SpawnOptions{SocketPath: botSock, BotMode: true})

		if err := mgr.AttachExisting(context.Background()); err != nil {
			t.Fatalf("AttachExisting: %v", err)
		}

		srv.mu.Lock()
		stopped := srv.killAllStopCalled
		srv.mu.Unlock()
		if !stopped {
			t.Fatalf("expected idle stale broker to receive broker.kill_all(stop_broker=true)")
		}
		mgr.brokerMu.Lock()
		bc := mgr.brokerClient
		mgr.brokerMu.Unlock()
		if bc != nil {
			t.Fatalf("expected mgr.brokerClient to remain nil after stopping idle stale broker")
		}
	})

	t.Run("active stale broker is preserved during AttachExisting and rolled over on RecycleIdleDriver", func(t *testing.T) {
		sock := makeShortBrokerTestSock(t, "stale-active.sock")
		botSock := makeShortBrokerTestSock(t, "stale-bot-absent2.sock")
		srv := startMockLegacyBroker(t, sock, func(m *mockLegacyBroker) {
			m.procs["agy:"] = broker.ProcSnapshot{
				ProcID:         "agy:",
				AgentType:      "agy",
				Binary:         "agy",
				PID:            88888,
				StartedAt:      time.Now().Unix(),
				InitResult:     json.RawMessage(`{"protocolVersion":1}`),
				NextRPCIDFloor: 1,
			}
		})

		cfg := &config.Config{
			EnabledCLIs: []string{"agy"},
			CLIPolicies: map[string]config.CLIPolicy{"agy": {}},
		}
		drv := NewACPDriver(ACPDriverOptions{AgentType: "agy", DefaultBinary: "agy"})
		mgr := NewManager(cfg, nil, []Driver{drv}, ManagerCallbacks{})
		mgr.SetBrokerConfig(broker.SpawnOptions{SocketPath: sock})
		mgr.SetBotBrokerConfig(broker.SpawnOptions{SocketPath: botSock, BotMode: true})

		if err := mgr.AttachExisting(context.Background()); err != nil {
			t.Fatalf("AttachExisting: %v", err)
		}

		srv.mu.Lock()
		stoppedAfterAttach := srv.killAllStopCalled
		srv.mu.Unlock()
		if stoppedAfterAttach {
			t.Fatalf("must NOT stop stale broker that still has live procs during AttachExisting")
		}
		mgr.brokerMu.Lock()
		attachedClient := mgr.brokerClient
		mgr.brokerMu.Unlock()
		if attachedClient == nil {
			t.Fatalf("expected mgr.brokerClient to stay attached to active stale broker")
		}

		// Once the user switches accounts / recycles the idle driver, the idle proc is closed
		// and the now-empty stale broker is rolled over cleanly.
		recycled, activeTurns := mgr.RecycleIdleDriver(context.Background(), "agy")
		if !recycled || activeTurns != 0 {
			t.Fatalf("RecycleIdleDriver = (%v, %d), want (true, 0)", recycled, activeTurns)
		}

		srv.mu.Lock()
		stoppedAfterRecycle := srv.killAllStopCalled
		srv.mu.Unlock()
		if !stoppedAfterRecycle {
			t.Fatalf("expected now-idle stale broker to roll over after RecycleIdleDriver")
		}
		mgr.brokerMu.Lock()
		bcAfterRecycle := mgr.brokerClient
		mgr.brokerMu.Unlock()
		if bcAfterRecycle != nil {
			t.Fatalf("expected mgr.brokerClient to be cleared after stale broker rollover")
		}
	})
}
