package broker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
)

// TestHelperFakeCLI acts as a deterministic fake ACP / Codex JSON-RPC stdio CLI
// when invoked with GO_WANT_BROKER_FAKE_CLI=1.
func TestHelperFakeCLI(t *testing.T) {
	if os.Getenv("GO_WANT_BROKER_FAKE_CLI") != "1" {
		return
	}

	var cliArgs []string
	for i, a := range os.Args {
		if a == "--" {
			cliArgs = os.Args[i+1:]
			break
		}
	}

	var writeMu sync.Mutex
	writeJSON := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		writeMu.Lock()
		_, _ = os.Stdout.Write(append(b, '\n'))
		writeMu.Unlock()
	}

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue
		}
		if req.Method == "" {
			// Client response to a server-initiated request; ignore.
			continue
		}
		switch req.Method {
		case "initialize":
			writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"pid":        os.Getpid(),
					"args":       cliArgs,
					"hydra_sock": os.Getenv("HYDRA_SOCK"),
					"actrl_sock": os.Getenv("ACTRL_SOCK"),
					"http_proxy": os.Getenv("HTTP_PROXY"),
				},
			})

		case "echo":
			writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  json.RawMessage(req.Params),
			})

		case "emit_stderr":
			var p struct {
				Line string `json:"line"`
			}
			_ = json.Unmarshal(req.Params, &p)
			_, _ = fmt.Fprintln(os.Stderr, p.Line)
			writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]bool{"ok": true},
			})

		case "delayed_burst":
			var p struct {
				DelayMS   int    `json:"delay_ms"`
				Count     int    `json:"count"`
				PadBytes  int    `json:"pad_bytes"`
				ServerReq string `json:"server_req_id"`
			}
			_ = json.Unmarshal(req.Params, &p)
			idCopy := append(json.RawMessage(nil), req.ID...)
			go func() {
				if p.DelayMS > 0 {
					time.Sleep(time.Duration(p.DelayMS) * time.Millisecond)
				}
				pad := strings.Repeat("x", p.PadBytes)
				if p.ServerReq != "" {
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      p.ServerReq,
						"method":  "approval/request",
						"params":  map[string]string{"tool": "shell"},
					})
				}
				for i := 0; i < p.Count; i++ {
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"method":  "item/delta",
						"params":  map[string]any{"i": i, "pad": pad},
					})
				}
				writeJSON(map[string]any{
					"jsonrpc": "2.0",
					"method":  "turn/completed",
					"params":  map[string]string{"turn_id": "t-1"},
				})
				writeJSON(map[string]any{
					"jsonrpc": "2.0",
					"id":      idCopy,
					"result":  map[string]any{"burst_done": true, "count": p.Count},
				})
			}()

		case "delayed_crash":
			var p struct {
				DelayMS int `json:"delay_ms"`
			}
			_ = json.Unmarshal(req.Params, &p)
			writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]bool{"scheduled": true},
			})
			go func() {
				if p.DelayMS > 0 {
					time.Sleep(time.Duration(p.DelayMS) * time.Millisecond)
				}
				_, _ = fmt.Fprintln(os.Stderr, "simulated fatal crash")
				os.Exit(1)
			}()

		case "burst_and_exit":
			var p struct {
				Count int `json:"count"`
			}
			_ = json.Unmarshal(req.Params, &p)
			for i := 0; i < p.Count; i++ {
				writeJSON(map[string]any{
					"jsonrpc": "2.0",
					"method":  "item/delta",
					"params":  map[string]int{"i": i},
				})
			}
			writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"final_marker": true, "count": p.Count},
			})
			_, _ = fmt.Fprintln(os.Stderr, "final-stderr-before-exit")
			os.Exit(1)
		}
	}
	os.Exit(0)
}

// TestHelperBrokerServer acts as the detached `agent-server runtime-broker --config-dir <dir>`
// process when invoked by TestDialOrSpawnAndConcurrentSerialization.
func TestHelperBrokerServer(t *testing.T) {
	if os.Getenv("GO_WANT_BROKER_SERVER") != "1" {
		return
	}
	var args []string
	for i, a := range os.Args {
		if a == "--" {
			args = os.Args[i+1:]
			break
		}
	}
	if len(args) != 3 || args[0] != "runtime-broker" || args[1] != "--config-dir" {
		_, _ = fmt.Fprintf(os.Stderr, "unexpected broker args: %q\n", args)
		os.Exit(2)
	}
	cfgDir := args[2]
	srv, err := NewServer(Options{
		ConfigDir:      cfgDir,
		IdleExitTTL:    10 * time.Second,
		OrphanEvictTTL: 10 * time.Second,
	})
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "NewServer: %v\n", err)
		os.Exit(3)
	}
	_, _ = fmt.Fprintln(os.Stdout, "helper runtime-broker starting")
	if err := srv.Serve(context.Background()); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "Serve: %v\n", err)
		os.Exit(4)
	}
	os.Exit(0)
}

func makeShortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "actrl-b-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() {
		_ = os.RemoveAll(dir)
	})
	return dir
}

func writeFakeCLIWrapper(t *testing.T, dir, name string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	scriptPath := filepath.Join(dir, name)
	script := fmt.Sprintf("#!/bin/sh\nGO_WANT_BROKER_FAKE_CLI=1 exec %q -test.run=^TestHelperFakeCLI$ -- \"$@\"\n", exe)
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake CLI wrapper: %v", err)
	}
	return scriptPath
}

func writeTestBrokerConfig(t *testing.T, cfgDir, fakeBin string, mutate func(cfg *config.Config)) {
	t.Helper()
	cfg := &config.Config{
		Mode:        config.ModeControl,
		EnabledCLIs: []string{"agy", "omp", "kimi-code", "codex"},
		CLIPolicies: map[string]config.CLIPolicy{
			"agy":       {DefaultPermission: "default", AllowFullAccess: true, BinaryPath: fakeBin},
			"omp":       {DefaultPermission: "workspace-write", AllowFullAccess: true, BinaryPath: fakeBin},
			"kimi-code": {DefaultPermission: "workspace-write", AllowFullAccess: true, BinaryPath: fakeBin},
			"codex":     {DefaultPermission: "workspace-write", AllowFullAccess: true, BinaryPath: fakeBin},
		},
	}
	if mutate != nil {
		mutate(cfg)
	}
	if err := config.Save(filepath.Join(cfgDir, "config.yaml"), cfg); err != nil {
		t.Fatalf("config.Save: %v", err)
	}
}

func isolateBrokerTestEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		envBrokerRole,
		envBrokerSocket,
		envBrokerLock,
		"HYDRA_SOCK",
		"ACTRL_SOCK",
	} {
		t.Setenv(k, "")
	}
}

func startTestServer(t *testing.T, opts Options) (*Server, string, <-chan struct{}, func() error) {
	t.Helper()
	isolateBrokerTestEnv(t)
	srv, err := NewServer(opts)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	doneCh := make(chan struct{})
	var serveErrMu sync.Mutex
	var serveErr error
	go func() {
		err := srv.Serve(ctx)
		serveErrMu.Lock()
		serveErr = err
		serveErrMu.Unlock()
		close(doneCh)
	}()
	getServeErr := func() error {
		serveErrMu.Lock()
		defer serveErrMu.Unlock()
		return serveErr
	}

	sockPath := opts.SocketPath
	if sockPath == "" {
		sockPath = DefaultSocketPath(opts.ConfigDir)
	}

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, statErr := os.Lstat(sockPath); statErr == nil {
			break
		}
		select {
		case <-doneCh:
			t.Fatalf("server exited prematurely before socket ready: %v", getServeErr())
		default:
		}
		time.Sleep(15 * time.Millisecond)
	}

	t.Cleanup(func() {
		cancel()
		_ = srv.Close()
		select {
		case <-doneCh:
		case <-time.After(5 * time.Second):
		}
	})
	return srv, sockPath, doneCh, getServeErr
}

func TestHelpersAndPaths(t *testing.T) {
	if got, want := DefaultSocketPath("/tmp/actrl-cfg"), "/tmp/actrl-cfg/run/runtime-broker-v1.sock"; got != want {
		t.Fatalf("DefaultSocketPath = %q, want %q", got, want)
	}
	if got, want := DefaultLockPath("/tmp/actrl-cfg"), "/tmp/actrl-cfg/run/runtime-broker-v1.lock"; got != want {
		t.Fatalf("DefaultLockPath = %q, want %q", got, want)
	}
	if got, want := ProcID("agy", ""), "agy:"; got != want {
		t.Fatalf("ProcID default agy = %q, want %q", got, want)
	}
	if got, want := ProcID("agy", "/abs/path/"), "agy:/abs/path"; got != want {
		t.Fatalf("ProcID isolated agy = %q, want %q", got, want)
	}
	if got, want := ProcID("codex", ""), "codex:"; got != want {
		t.Fatalf("ProcID codex = %q, want %q", got, want)
	}
}

func TestTieredBufferOverflowCriticalAndPendingRequests(t *testing.T) {
	buf := newTieredBuffer(
		DefaultRingMaxBytes,
		DefaultRingMaxFrames,
		DefaultMaxSingleRingBytes,
		DefaultCriticalMaxFrames,
		DefaultPendingMaxReqs,
	)

	// 1. Critical JSON-RPC response (seq 1).
	respFrame := buf.AppendStdout([]byte(`{"jsonrpc":"2.0","id":1,"result":{"status":"ok"}}`))
	if !respFrame.Critical || respFrame.Seq != 1 {
		t.Fatalf("expected critical seq=1, got %+v", respFrame)
	}

	// 2. Server-initiated request (seq 2).
	srvReqFrame := buf.AppendStdout([]byte(`{"jsonrpc":"2.0","id":"srv-1","method":"approval/request","params":{"cmd":"ls"}}`))
	if srvReqFrame.Seq != 2 {
		t.Fatalf("expected seq=2, got %d", srvReqFrame.Seq)
	}

	// 3. Turn-lifecycle critical notifications (seq 3, 4).
	turnStartedFrame := buf.AppendStdout([]byte(`{"jsonrpc":"2.0","method":"turn/started","params":{"turn":{"id":"t1"}}}`))
	if !turnStartedFrame.Critical || turnStartedFrame.Seq != 3 {
		t.Fatalf("expected critical turn/started seq=3, got %+v", turnStartedFrame)
	}
	turnFrame := buf.AppendStdout([]byte(`{"jsonrpc":"2.0","method":"turn/completed","params":{"turn_id":"t1"}}`))
	if !turnFrame.Critical || turnFrame.Seq != 4 {
		t.Fatalf("expected critical turn/completed seq=4, got %+v", turnFrame)
	}

	// 4. Oversized (>128 KiB) non-critical notification -> must NOT enter ring, increments droppedFrames.
	bigDelta := fmt.Sprintf(`{"jsonrpc":"2.0","method":"item/delta","params":{"text":"%s"}}`, strings.Repeat("a", DefaultMaxSingleRingBytes+1024))
	buf.AppendStdout([]byte(bigDelta))

	// 5. Oversized (>128 KiB) critical JSON-RPC response -> must still be preserved in critical queue!
	bigResp := fmt.Sprintf(`{"jsonrpc":"2.0","id":99,"result":{"blob":"%s"}}`, strings.Repeat("b", DefaultMaxSingleRingBytes+1024))
	bigRespFrame := buf.AppendStdout([]byte(bigResp))
	if !bigRespFrame.Critical {
		t.Fatalf("expected oversized response to be marked critical")
	}

	// 6. Flood 1200 streaming notifications of ~1 KiB each (> 512 KiB and > 1000 frames).
	pad := strings.Repeat("z", 960)
	for i := 0; i < 1200; i++ {
		line := fmt.Sprintf(`{"jsonrpc":"2.0","method":"item/delta","params":{"i":%d,"p":"%s"}}`, i, pad)
		buf.AppendStdout([]byte(line))
	}

	st := buf.stats()
	if st.bufferedBytes > DefaultRingMaxBytes {
		t.Fatalf("ring bytes %d exceeded DefaultRingMaxBytes %d", st.bufferedBytes, DefaultRingMaxBytes)
	}
	if st.droppedFrames == 0 {
		t.Fatalf("expected droppedFrames > 0 after ring overflow")
	}

	// ReplaySince(0) must preserve critical responses, turn/completed, and pending server requests!
	replay := buf.ReplaySince(0)
	if replay.DroppedFrames != st.droppedFrames {
		t.Fatalf("replay droppedFrames=%d != stats %d", replay.DroppedFrames, st.droppedFrames)
	}
	if replay.BufferStartSeq != st.startSeq {
		t.Fatalf("replay BufferStartSeq=%d != stats %d", replay.BufferStartSeq, st.startSeq)
	}
	if len(replay.PendingServerRequests) != 1 || replay.PendingServerRequests[0].Method != "approval/request" {
		t.Fatalf("expected 1 preserved pending server request, got %+v", replay.PendingServerRequests)
	}

	foundSeqs := make(map[uint64]bool, len(replay.Frames))
	var prevSeq uint64
	for _, f := range replay.Frames {
		if f.Seq <= prevSeq {
			t.Fatalf("replay frames not strictly increasing: prev=%d cur=%d", prevSeq, f.Seq)
		}
		prevSeq = f.Seq
		foundSeqs[f.Seq] = true
	}
	for _, wantSeq := range []uint64{respFrame.Seq, turnStartedFrame.Seq, turnFrame.Seq, bigRespFrame.Seq} {
		if !foundSeqs[wantSeq] {
			t.Fatalf("critical frame seq=%d was lost during ring overflow", wantSeq)
		}
	}

	// Ack through bigRespFrame.Seq evicts ring/critical <= seq, but MUST NOT evict unanswered server requests!
	buf.Ack(bigRespFrame.Seq)
	afterAck := buf.ReplaySince(0)
	for _, f := range afterAck.Frames {
		if f.Seq <= bigRespFrame.Seq {
			t.Fatalf("frame seq=%d should have been evicted by Ack(%d)", f.Seq, bigRespFrame.Seq)
		}
	}
	if len(afterAck.PendingServerRequests) != 1 {
		t.Fatalf("Ack must not clear unanswered pending server requests, got %d", len(afterAck.PendingServerRequests))
	}

	// NoteClientStdin tracks numeric client request ID floor and clears answered server requests.
	buf.NoteClientStdin([]byte(`{"jsonrpc":"2.0","id":7,"method":"session/prompt","params":{}}`))
	buf.NoteClientStdin([]byte(`{"jsonrpc":"2.0","id":42,"method":"session/cancel","params":{}}`))
	buf.NoteClientStdin([]byte(`{"jsonrpc":"2.0","id":"str-id","method":"ping"}`))
	if got := buf.stats().nextRPCIDFloor; got != 43 {
		t.Fatalf("nextRPCIDFloor = %d, want 43", got)
	}

	// Answer server-initiated request with whitespace around JSON ID.
	buf.NoteClientStdin([]byte(`{"jsonrpc":"2.0","id": "srv-1" ,"result":{"approved":true}}`))
	if pending := buf.stats().pending; len(pending) != 0 {
		t.Fatalf("expected pending server request cleared after client response, got %+v", pending)
	}

	// Verify critical queue byte cap prevents multi-GB retention and keeps ReplayResult bounded.
	chunk := strings.Repeat("c", 512*1024) // 512 KiB per critical response
	for i := 100; i < 120; i++ {           // 20 * 512 KiB = 10 MiB > 4 MiB defaultCriticalMaxBytes
		big := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"data":"%s"}}`, i, chunk)
		buf.AppendStdout([]byte(big))
	}
	boundedReplay := buf.ReplaySince(0)
	encoded, err := json.Marshal(boundedReplay)
	if err != nil {
		t.Fatalf("marshal bounded replay: %v", err)
	}
	if len(encoded) >= MaxFrameBytes {
		t.Fatalf("bounded replay size %d exceeded MaxFrameBytes %d", len(encoded), MaxFrameBytes)
	}
	if buf.criticalBytes > buf.criticalMaxBytes {
		t.Fatalf("criticalBytes %d exceeded criticalMaxBytes %d", buf.criticalBytes, buf.criticalMaxBytes)
	}
}

func TestAllowlistValidation(t *testing.T) {
	root := makeShortTempDir(t)
	cfgDir := filepath.Join(root, "cfg")
	geminiDir := filepath.Join(root, ".gemini")
	orcaDir := filepath.Join(geminiDir, "orca", "hash-1")
	outsideDir := filepath.Join(root, "Library", "Application Support", "orca", "hash-1")
	flagLikeDir := filepath.Join(geminiDir, "-evil")
	nestedReal := filepath.Join(root, "real-parent", "child")
	symParent := filepath.Join(root, "sym-parent")
	symLeaf := filepath.Join(root, "sym-leaf")
	regularFile := filepath.Join(root, "not-a-dir")

	for _, d := range []string{cfgDir, geminiDir, orcaDir, outsideDir, flagLikeDir, nestedReal} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.Symlink(filepath.Join(root, "real-parent"), symParent); err != nil {
		t.Fatalf("symlink parent: %v", err)
	}
	if err := os.Symlink(orcaDir, symLeaf); err != nil {
		t.Fatalf("symlink leaf: %v", err)
	}
	if err := os.WriteFile(regularFile, []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}

	fakeBin := writeFakeCLIWrapper(t, root, "fake-cli.sh")

	// Missing config.yaml must fail closed.
	if _, err := resolveSpawnSpec(cfgDir, geminiDir, EnsureProcRequest{AgentType: "agy"}); err == nil {
		t.Fatalf("expected missing config.yaml to fail closed")
	}

	writeTestBrokerConfig(t, cfgDir, fakeBin, func(cfg *config.Config) {
		p := cfg.CLIPolicies["omp"]
		p.DisableNativeRuntime = true
		cfg.CLIPolicies["omp"] = p
	})

	// Valid agy default.
	spec, err := resolveSpawnSpec(cfgDir, geminiDir, EnsureProcRequest{
		AgentType:    "agy",
		EnvOverrides: []string{"HYDRA_SOCK=/tmp/hydra-run.sock", "ACTRL_SOCK=/tmp/run.sock", "HTTP_PROXY=http://127.0.0.1:8080", "no_proxy=localhost"},
	})
	if err != nil {
		t.Fatalf("valid agy failed: %v", err)
	}
	if spec.ProcID != "agy:" || len(spec.Args) != 1 || spec.Args[0] != "acp" || spec.Binary != fakeBin {
		t.Fatalf("unexpected agy spec: %+v", spec)
	}

	// Valid codex default.
	codexSpec, err := resolveSpawnSpec(cfgDir, geminiDir, EnsureProcRequest{AgentType: "codex"})
	if err != nil {
		t.Fatalf("valid codex failed: %v", err)
	}
	if codexSpec.ProcID != "codex:" || len(codexSpec.Args) != 2 || codexSpec.Args[0] != "app-server" || codexSpec.Args[1] != "--stdio" {
		t.Fatalf("unexpected codex spec: %+v", codexSpec)
	}

	// Valid agy isolated app_data_dir inside geminiDir.
	isoSpec, err := resolveSpawnSpec(cfgDir, geminiDir, EnsureProcRequest{
		AgentType:  "agy",
		AppDataDir: orcaDir,
	})
	if err != nil {
		t.Fatalf("valid isolated agy failed: %v", err)
	}
	wantRel, _ := filepath.Rel(geminiDir, orcaDir)
	if isoSpec.ProcID != "agy:"+orcaDir || len(isoSpec.Args) != 3 || isoSpec.Args[1] != "--app-data-dir" || isoSpec.Args[2] != wantRel {
		t.Fatalf("unexpected isolated agy spec: %+v (want rel %q)", isoSpec, wantRel)
	}

	// Negative security cases.
	badCases := []struct {
		name string
		req  EnsureProcRequest
	}{
		{"arbitrary_binary_agent", EnsureProcRequest{AgentType: "/bin/sh"}},
		{"unknown_agent", EnsureProcRequest{AgentType: "bash"}},
		{"disabled_runtime", EnsureProcRequest{AgentType: "omp"}},
		{"outside_gemini_traversal", EnsureProcRequest{AgentType: "agy", AppDataDir: outsideDir}},
		{"parent_gemini_traversal", EnsureProcRequest{AgentType: "agy", AppDataDir: root}},
		{"disallowed_env_PATH", EnsureProcRequest{AgentType: "agy", EnvOverrides: []string{"PATH=/evil"}}},
		{"disallowed_env_LD_PRELOAD", EnsureProcRequest{AgentType: "agy", EnvOverrides: []string{"LD_PRELOAD=/evil.so"}}},
		{"disallowed_env_DYLD", EnsureProcRequest{AgentType: "agy", EnvOverrides: []string{"DYLD_INSERT_LIBRARIES=/evil.dylib"}}},
		{"malformed_env", EnsureProcRequest{AgentType: "agy", EnvOverrides: []string{"NO_EQUALS_SIGN"}}},
		{"app_data_dir_non_agy", EnsureProcRequest{AgentType: "codex", AppDataDir: orcaDir}},
		{"relative_app_data_dir", EnsureProcRequest{AgentType: "agy", AppDataDir: "relative/dir"}},
		{"symlink_leaf_app_data_dir", EnsureProcRequest{AgentType: "agy", AppDataDir: symLeaf}},
		{"symlink_parent_app_data_dir", EnsureProcRequest{AgentType: "agy", AppDataDir: filepath.Join(symParent, "child")}},
		{"non_dir_app_data_dir", EnsureProcRequest{AgentType: "agy", AppDataDir: regularFile}},
		{"flag_like_rel_app_data_dir", EnsureProcRequest{AgentType: "agy", AppDataDir: flagLikeDir}},
		{"mismatched_proc_id", EnsureProcRequest{ProcID: "codex:", AgentType: "agy"}},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := resolveSpawnSpec(cfgDir, geminiDir, tc.req); err == nil {
				t.Fatalf("case %s unexpectedly succeeded: %+v", tc.name, got)
			}
		})
	}
}

func TestSocketPermissionsLockAndPeerUID(t *testing.T) {
	root := makeShortTempDir(t)
	cfgDir := filepath.Join(root, "cfg")
	fakeBin := writeFakeCLIWrapper(t, root, "fake.sh")
	writeTestBrokerConfig(t, cfgDir, fakeBin, nil)

	_, sockPath, _, _ := startTestServer(t, Options{ConfigDir: cfgDir})
	runDir := filepath.Dir(sockPath)
	lockPath := DefaultLockPath(cfgDir)

	dirInfo, err := os.Stat(runDir)
	if err != nil {
		t.Fatalf("stat runDir: %v", err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("run dir mode = %o, want 0700", perm)
	}

	sockInfo, err := os.Lstat(sockPath)
	if err != nil {
		t.Fatalf("lstat sock: %v", err)
	}
	if perm := sockInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("socket mode = %o, want 0600", perm)
	}

	lockInfo, err := os.Lstat(lockPath)
	if err != nil {
		t.Fatalf("lstat lock: %v", err)
	}
	if perm := lockInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("lock mode = %o, want 0600", perm)
	}

	// Second Server on same LockPath must fail immediately due to exclusive flock.
	dupSrv, err := NewServer(Options{ConfigDir: cfgDir})
	if err != nil {
		t.Fatalf("NewServer dup: %v", err)
	}
	if err := dupSrv.Serve(context.Background()); err == nil {
		t.Fatalf("expected second broker on same lock file to fail")
	}

	// verifyPeerUID passes for local Unix socket and rejects non-UnixConn.
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	if err := verifyPeerUID(c1); err == nil {
		t.Fatalf("expected verifyPeerUID to reject non-UnixConn")
	}

	// ensureDir0700 must safely handle shared /tmp without attempting chmod.
	if err := ensureDir0700("/tmp"); err != nil {
		t.Fatalf("ensureDir0700(/tmp) failed: %v", err)
	}

	// Unsupported protocol version must be rejected cleanly during hello.
	rawConn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatalf("raw dial: %v", err)
	}
	defer rawConn.Close()
	if err := verifyPeerUID(rawConn); err != nil {
		t.Fatalf("verifyPeerUID on valid unix conn failed: %v", err)
	}
	badHello, _ := json.Marshal(helloPayload{ProtocolVersion: 999, ClientPID: os.Getpid()})
	if err := writeWireFrame(rawConn, wireMessage{Type: msgTypeHello, ReqID: 1, Payload: badHello}); err != nil {
		t.Fatalf("write bad hello: %v", err)
	}
	resp, err := readWireFrame(rawConn)
	if err != nil {
		t.Fatalf("read bad hello resp: %v", err)
	}
	if resp.Error == "" {
		t.Fatalf("expected error for unsupported protocol version, got %+v", resp)
	}
}

func TestClientReconnectReplayAndControllerHandoff(t *testing.T) {
	root := makeShortTempDir(t)
	cfgDir := filepath.Join(root, "cfg")
	fakeBin := writeFakeCLIWrapper(t, root, "fake.sh")
	writeTestBrokerConfig(t, cfgDir, fakeBin, nil)

	_, sockPath, _, _ := startTestServer(t, Options{ConfigDir: cfgDir})

	stdoutCh := make(chan struct {
		seq  uint64
		line string
	}, 64)
	stderrCh := make(chan string, 16)

	client1, welcome1, err := Dial(context.Background(), sockPath, ClientHandlers{
		OnStdout: func(procID string, seq uint64, line []byte, replayed bool) {
			stdoutCh <- struct {
				seq  uint64
				line string
			}{seq: seq, line: string(line)}
		},
		OnStderr: func(procID, line string) {
			stderrCh <- line
		},
	})
	if err != nil {
		t.Fatalf("Dial client1: %v", err)
	}
	if welcome1.ProtocolVersion != ProtocolVersion || len(welcome1.Procs) != 0 {
		t.Fatalf("unexpected welcome1: %+v", welcome1)
	}

	snap, err := client1.EnsureProc(context.Background(), EnsureProcRequest{
		AgentType:    "agy",
		EnvOverrides: []string{"HYDRA_SOCK=/tmp/test-hydra.sock", "ACTRL_SOCK=/tmp/test-run.sock", "HTTP_PROXY=http://127.0.0.1:9999"},
	})
	if err != nil {
		t.Fatalf("EnsureProc: %v", err)
	}
	if snap.ProcID != "agy:" || snap.PID <= 0 {
		t.Fatalf("unexpected EnsureProc snapshot: %+v", snap)
	}

	// Send initialize request with ID 7 and verify response + env overrides + args.
	if err := client1.SendStdin(snap.ProcID, []byte(`{"jsonrpc":"2.0","id":7,"method":"initialize"}`)); err != nil {
		t.Fatalf("SendStdin initialize: %v", err)
	}
	var lastSeq uint64
	select {
	case ev := <-stdoutCh:
		lastSeq = ev.seq
		if !strings.Contains(ev.line, `"hydra_sock":"/tmp/test-hydra.sock"`) || !strings.Contains(ev.line, `"actrl_sock":"/tmp/test-run.sock"`) || !strings.Contains(ev.line, `"args":["acp"]`) {
			t.Fatalf("unexpected initialize response: %s", ev.line)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for initialize stdout")
	}

	// Persist initResult & session metadata.
	if err := client1.SetInitResult(snap.ProcID, json.RawMessage(`{"protocolVersion":1}`)); err != nil {
		t.Fatalf("SetInitResult: %v", err)
	}
	if err := client1.UpsertSession(snap.ProcID, "sess-1", json.RawMessage(`{"active_turn":true,"cwd":"/tmp"}`)); err != nil {
		t.Fatalf("UpsertSession: %v", err)
	}

	// Verify stderr forwarding + tail capture.
	if err := client1.SendStdin(snap.ProcID, []byte(`{"jsonrpc":"2.0","id":8,"method":"emit_stderr","params":{"line":"hello-stderr-tail"}}`)); err != nil {
		t.Fatalf("SendStdin emit_stderr: %v", err)
	}
	select {
	case ev := <-stdoutCh:
		lastSeq = ev.seq
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for emit_stderr response")
	}
	select {
	case line := <-stderrCh:
		if line != "hello-stderr-tail" {
			t.Fatalf("stderr = %q, want hello-stderr-tail", line)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for stderr line")
	}
	if err := client1.Ack(snap.ProcID, lastSeq); err != nil {
		t.Fatalf("Ack: %v", err)
	}

	// Trigger a delayed burst (streaming deltas + server request + turn/completed + response),
	// then immediately detach client1 BEFORE the burst arrives!
	if err := client1.SendStdin(snap.ProcID, []byte(`{"jsonrpc":"2.0","id":10,"method":"delayed_burst","params":{"delay_ms":120,"count":50,"pad_bytes":32,"server_req_id":"srv-approve-1"}}`)); err != nil {
		t.Fatalf("SendStdin delayed_burst: %v", err)
	}
	// Sync flush via Status before closing client1 so delayed_burst is guaranteed dispatched to child.
	if _, err := client1.Status(context.Background()); err != nil {
		t.Fatalf("Status before disconnect: %v", err)
	}
	if err := client1.Close(); err != nil {
		t.Fatalf("client1.Close: %v", err)
	}

	// Wait for burst to emit while disconnected, and verify child CLI is still alive!
	time.Sleep(500 * time.Millisecond)
	if err := syscall.Kill(snap.PID, 0); err != nil {
		t.Fatalf("child CLI PID %d died when client1 disconnected: %v", snap.PID, err)
	}

	// Reconnect as client2 and verify full state preservation + replay!
	client2Disconnected := make(chan error, 1)
	client2, welcome2, err := Dial(context.Background(), sockPath, ClientHandlers{
		OnDisconnected: func(err error) {
			client2Disconnected <- err
		},
	})
	if err != nil {
		t.Fatalf("Dial client2: %v", err)
	}
	defer client2.Close()

	if len(welcome2.Procs) != 1 {
		t.Fatalf("expected 1 live proc in welcome2, got %d", len(welcome2.Procs))
	}
	p2 := welcome2.Procs[0]
	if p2.PID != snap.PID {
		t.Fatalf("reconnected PID = %d, want %d", p2.PID, snap.PID)
	}
	if p2.NextRPCIDFloor < 11 {
		t.Fatalf("NextRPCIDFloor = %d, want >= 11", p2.NextRPCIDFloor)
	}
	if string(p2.InitResult) != `{"protocolVersion":1}` {
		t.Fatalf("InitResult = %s, want preserved", string(p2.InitResult))
	}
	if _, ok := p2.Sessions["sess-1"]; !ok {
		t.Fatalf("expected sess-1 preserved in welcome2: %+v", p2.Sessions)
	}
	if !strings.Contains(p2.StderrTail, "hello-stderr-tail") {
		t.Fatalf("StderrTail = %q, want hello-stderr-tail", p2.StderrTail)
	}

	replay, err := client2.Replay(context.Background(), snap.ProcID, lastSeq)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	// Expected frames: 1 server req + 50 deltas + 1 turn/completed + 1 response = 53 frames.
	if len(replay.Frames) != 53 {
		t.Fatalf("expected 53 replayed frames, got %d (dropped=%d)", len(replay.Frames), replay.DroppedFrames)
	}
	if len(replay.PendingServerRequests) != 1 || replay.PendingServerRequests[0].Method != "approval/request" {
		t.Fatalf("expected 1 pending server request in replay, got %+v", replay.PendingServerRequests)
	}

	// Answer the pending server request and verify it clears from broker status.
	if err := client2.SendStdin(snap.ProcID, []byte(`{"jsonrpc":"2.0","id":"srv-approve-1","result":{"decision":"allow"}}`)); err != nil {
		t.Fatalf("SendStdin approval response: %v", err)
	}
	stAfter, err := client2.Status(context.Background())
	if err != nil {
		t.Fatalf("Status after answer: %v", err)
	}
	if len(stAfter.Procs) != 1 || len(stAfter.Procs[0].PendingServerRequests) != 0 {
		t.Fatalf("expected pending server request cleared, got %+v", stAfter.Procs)
	}

	// DeleteSession works and reflects in Status.
	if err := client2.DeleteSession(snap.ProcID, "sess-1"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	stDel, err := client2.Status(context.Background())
	if err != nil {
		t.Fatalf("Status after DeleteSession: %v", err)
	}
	if len(stDel.Procs[0].Sessions) != 0 {
		t.Fatalf("expected sessions empty after DeleteSession, got %+v", stDel.Procs[0].Sessions)
	}

	// Single active controller handoff: client3 displaces client2 without harming child CLI.
	client3, welcome3, err := Dial(context.Background(), sockPath, ClientHandlers{})
	if err != nil {
		t.Fatalf("Dial client3: %v", err)
	}
	defer client3.Close()

	select {
	case <-client2Disconnected:
	case <-time.After(10 * time.Second):
		t.Fatalf("expected client2 OnDisconnected when displaced by client3")
	}
	if len(welcome3.Procs) != 1 || welcome3.Procs[0].PID != snap.PID {
		t.Fatalf("expected child CLI untouched across handoff, got %+v", welcome3.Procs)
	}
}

func TestExitedTombstoneDelivery(t *testing.T) {
	root := makeShortTempDir(t)
	cfgDir := filepath.Join(root, "cfg")
	fakeBin := writeFakeCLIWrapper(t, root, "fake.sh")
	writeTestBrokerConfig(t, cfgDir, fakeBin, nil)

	_, sockPath, _, _ := startTestServer(t, Options{ConfigDir: cfgDir})

	scheduledCh := make(chan struct{}, 1)
	c1, _, err := Dial(context.Background(), sockPath, ClientHandlers{
		OnStdout: func(procID string, seq uint64, line []byte, replayed bool) {
			if strings.Contains(string(line), `"scheduled":true`) {
				select {
				case scheduledCh <- struct{}{}:
				default:
				}
			}
		},
	})
	if err != nil {
		t.Fatalf("Dial c1: %v", err)
	}
	snap, err := c1.EnsureProc(context.Background(), EnsureProcRequest{AgentType: "codex"})
	if err != nil {
		t.Fatalf("EnsureProc: %v", err)
	}
	if err := c1.UpsertSession(snap.ProcID, "thr-1", json.RawMessage(`{"active_turn":true}`)); err != nil {
		t.Fatalf("UpsertSession: %v", err)
	}
	if err := c1.SendStdin(snap.ProcID, []byte(`{"jsonrpc":"2.0","id":1,"method":"delayed_crash","params":{"delay_ms":150}}`)); err != nil {
		t.Fatalf("SendStdin delayed_crash: %v", err)
	}
	select {
	case <-scheduledCh:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for delayed_crash acknowledgement")
	}
	_ = c1.Close()

	// Wait for child to crash while disconnected and broker to record the tombstone.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if syscall.Kill(snap.PID, 0) != nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)

	c2, welcome2, err := Dial(context.Background(), sockPath, ClientHandlers{})
	if err != nil {
		t.Fatalf("Dial c2: %v", err)
	}
	defer c2.Close()

	if len(welcome2.Procs) != 0 {
		t.Fatalf("expected 0 live procs after crash, got %d", len(welcome2.Procs))
	}
	if len(welcome2.ExitedTombstones) != 1 {
		t.Fatalf("expected 1 exited tombstone, got %+v", welcome2.ExitedTombstones)
	}
	ts := welcome2.ExitedTombstones[0]
	if ts.ProcID != "codex:" || ts.AgentType != "codex" || len(ts.SessionIDs) != 1 || ts.SessionIDs[0] != "thr-1" || ts.ExitErr == "" {
		t.Fatalf("unexpected tombstone: %+v", ts)
	}

	// Next reconnect must see tombstones cleared after delivery.
	c3, welcome3, err := Dial(context.Background(), sockPath, ClientHandlers{})
	if err != nil {
		t.Fatalf("Dial c3: %v", err)
	}
	defer c3.Close()
	if len(welcome3.ExitedTombstones) != 0 {
		t.Fatalf("expected tombstones cleared after first delivery, got %+v", welcome3.ExitedTombstones)
	}
}

func TestIdleAutoExitAndOrphanEviction(t *testing.T) {
	t.Run("idle_auto_exit", func(t *testing.T) {
		root := makeShortTempDir(t)
		cfgDir := filepath.Join(root, "cfg")
		fakeBin := writeFakeCLIWrapper(t, root, "fake.sh")
		writeTestBrokerConfig(t, cfgDir, fakeBin, nil)

		_, sockPath, doneCh, getErr := startTestServer(t, Options{
			ConfigDir:      cfgDir,
			IdleExitTTL:    120 * time.Millisecond,
			OrphanEvictTTL: 5 * time.Second,
		})

		// While a controller is attached, broker must stay alive past IdleExitTTL.
		c, _, err := Dial(context.Background(), sockPath, ClientHandlers{})
		if err != nil {
			t.Fatalf("Dial: %v", err)
		}
		time.Sleep(220 * time.Millisecond)
		if _, err := c.Status(context.Background()); err != nil {
			t.Fatalf("broker exited prematurely while controller attached: %v", err)
		}
		_ = c.Close()

		// Once disconnected with 0 live procs, broker must auto-exit after IdleExitTTL.
		select {
		case <-doneCh:
			if err := getErr(); err != nil {
				t.Fatalf("idle auto-exit returned error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("expected broker to auto-exit after IdleExitTTL with 0 live procs")
		}
	})

	t.Run("orphan_eviction_preserves_active_turn", func(t *testing.T) {
		root := makeShortTempDir(t)
		cfgDir := filepath.Join(root, "cfg")
		fakeBin := writeFakeCLIWrapper(t, root, "fake.sh")
		writeTestBrokerConfig(t, cfgDir, fakeBin, nil)

		_, sockPath, _, _ := startTestServer(t, Options{
			ConfigDir:      cfgDir,
			IdleExitTTL:    10 * time.Second,
			OrphanEvictTTL: 150 * time.Millisecond,
		})

		c1, _, err := Dial(context.Background(), sockPath, ClientHandlers{})
		if err != nil {
			t.Fatalf("Dial c1: %v", err)
		}
		agySnap, err := c1.EnsureProc(context.Background(), EnsureProcRequest{AgentType: "agy"})
		if err != nil {
			t.Fatalf("EnsureProc agy: %v", err)
		}
		codexSnap, err := c1.EnsureProc(context.Background(), EnsureProcRequest{AgentType: "codex"})
		if err != nil {
			t.Fatalf("EnsureProc codex: %v", err)
		}
		if err := c1.UpsertSession(agySnap.ProcID, "s-active", json.RawMessage(`{"active_turn":true}`)); err != nil {
			t.Fatalf("UpsertSession agy: %v", err)
		}
		if err := c1.UpsertSession(codexSnap.ProcID, "s-idle", json.RawMessage(`{"active_turn":false}`)); err != nil {
			t.Fatalf("UpsertSession codex: %v", err)
		}
		if _, err := c1.Status(context.Background()); err != nil {
			t.Fatalf("Status: %v", err)
		}
		_ = c1.Close()

		// Wait past OrphanEvictTTL for idle codex proc to be evicted.
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if syscall.Kill(codexSnap.PID, 0) != nil {
				break
			}
			time.Sleep(30 * time.Millisecond)
		}

		c2, welcome2, err := Dial(context.Background(), sockPath, ClientHandlers{})
		if err != nil {
			t.Fatalf("Dial c2: %v", err)
		}
		defer c2.Close()

		if len(welcome2.Procs) != 1 || welcome2.Procs[0].ProcID != "agy:" || welcome2.Procs[0].PID != agySnap.PID {
			t.Fatalf("expected active-turn agy proc preserved and idle codex evicted, got %+v", welcome2.Procs)
		}
		if len(welcome2.ExitedTombstones) != 1 || welcome2.ExitedTombstones[0].ProcID != "codex:" {
			t.Fatalf("expected evicted codex tombstone, got %+v", welcome2.ExitedTombstones)
		}
	})
}

func TestKillProcAndKillAll(t *testing.T) {
	root := makeShortTempDir(t)
	cfgDir := filepath.Join(root, "cfg")
	fakeBin := writeFakeCLIWrapper(t, root, "fake.sh")
	writeTestBrokerConfig(t, cfgDir, fakeBin, nil)

	_, sockPath, doneCh, getErr := startTestServer(t, Options{ConfigDir: cfgDir})

	c, _, err := Dial(context.Background(), sockPath, ClientHandlers{})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.Close()

	agySnap, err := c.EnsureProc(context.Background(), EnsureProcRequest{AgentType: "agy"})
	if err != nil {
		t.Fatalf("EnsureProc agy: %v", err)
	}
	codexSnap, err := c.EnsureProc(context.Background(), EnsureProcRequest{AgentType: "codex"})
	if err != nil {
		t.Fatalf("EnsureProc codex: %v", err)
	}

	if err := c.KillProc(context.Background(), codexSnap.ProcID); err != nil {
		t.Fatalf("KillProc codex: %v", err)
	}
	st, err := c.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if len(st.Procs) != 1 || st.Procs[0].ProcID != "agy:" {
		t.Fatalf("expected only agy remaining, got %+v", st.Procs)
	}
	if err := syscall.Kill(codexSnap.PID, 0); err == nil {
		t.Fatalf("expected codex PID %d terminated", codexSnap.PID)
	}

	if err := c.KillAll(context.Background(), true); err != nil {
		t.Fatalf("KillAll(stopBroker=true): %v", err)
	}
	select {
	case <-doneCh:
		if err := getErr(); err != nil {
			t.Fatalf("broker Serve returned error after KillAll: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("expected broker to stop after KillAll(stopBroker=true)")
	}
	if err := syscall.Kill(agySnap.PID, 0); err == nil {
		t.Fatalf("expected agy PID %d terminated after KillAll", agySnap.PID)
	}
}

func TestDialOrSpawnAndConcurrentSerialization(t *testing.T) {
	root := makeShortTempDir(t)
	cfgDir := filepath.Join(root, "cfg")
	fakeBin := writeFakeCLIWrapper(t, root, "fake.sh")
	writeTestBrokerConfig(t, cfgDir, fakeBin, nil)

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	brokerLauncher := filepath.Join(root, "launch-broker.sh")
	launcherScript := fmt.Sprintf("#!/bin/sh\nGO_WANT_BROKER_SERVER=1 exec %q -test.run=^TestHelperBrokerServer$ -- \"$@\"\n", exe)
	if err := os.WriteFile(brokerLauncher, []byte(launcherScript), 0o700); err != nil {
		t.Fatalf("write broker launcher: %v", err)
	}

	const concurrency = 3
	type dialRes struct {
		client  *Client
		welcome *WelcomePayload
		err     error
	}
	results := make([]dialRes, concurrency)
	var wg sync.WaitGroup
	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			c, w, dialErr := DialOrSpawn(ctx, SpawnOptions{
				ConfigDir:  cfgDir,
				Executable: brokerLauncher,
			}, ClientHandlers{})
			results[idx] = dialRes{client: c, welcome: w, err: dialErr}
		}(i)
	}
	wg.Wait()

	var brokerPID int
	for i, r := range results {
		if r.err != nil {
			t.Fatalf("DialOrSpawn[%d] failed: %v", i, r.err)
		}
		if r.welcome == nil || r.welcome.BrokerPID <= 0 {
			t.Fatalf("DialOrSpawn[%d] returned invalid welcome: %+v", i, r.welcome)
		}
		if brokerPID == 0 {
			brokerPID = r.welcome.BrokerPID
		} else if r.welcome.BrokerPID != brokerPID {
			t.Fatalf("concurrent DialOrSpawn launched multiple brokers: got PID %d and %d", brokerPID, r.welcome.BrokerPID)
		}
		_ = r.client.Close()
	}

	// Verify broker log file was created with 0600 permissions.
	logPath := filepath.Join(cfgDir, "logs", "runtime-broker.log")
	logInfo, err := os.Lstat(logPath)
	if err != nil {
		t.Fatalf("stat broker log: %v", err)
	}
	if perm := logInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("broker log mode = %o, want 0600", perm)
	}

	// Re-dial cleanly and shut down the detached broker so no orphan process leaks.
	c, _, err := Dial(context.Background(), DefaultSocketPath(cfgDir), ClientHandlers{})
	if err != nil {
		t.Fatalf("final Dial: %v", err)
	}
	defer c.Close()
	if err := c.KillAll(context.Background(), true); err != nil {
		t.Fatalf("KillAll spawned broker: %v", err)
	}
}

type failingWriteConn struct {
	net.Conn
	writeErr      error
	partialBytes  int
	writeCalls    atomic.Int32
	closeCalls    atomic.Int32
	writtenMu     sync.Mutex
	writtenBuffer bytes.Buffer
}

func (c *failingWriteConn) Write(p []byte) (int, error) {
	c.writeCalls.Add(1)
	if c.writeErr != nil {
		n := c.partialBytes
		if n > len(p) {
			n = len(p)
		}
		if n > 0 {
			c.writtenMu.Lock()
			c.writtenBuffer.Write(p[:n])
			c.writtenMu.Unlock()
		}
		return n, c.writeErr
	}
	return c.Conn.Write(p)
}

func (c *failingWriteConn) Close() error {
	c.closeCalls.Add(1)
	if c.Conn != nil {
		return c.Conn.Close()
	}
	return nil
}

func TestStdoutBeforeExitedOrderingAndWelcomeHandshakeSerialization(t *testing.T) {
	t.Run("end_to_end_stdout_before_exited", func(t *testing.T) {
		root := makeShortTempDir(t)
		cfgDir := filepath.Join(root, "cfg")
		fakeBin := writeFakeCLIWrapper(t, root, "fake.sh")
		writeTestBrokerConfig(t, cfgDir, fakeBin, nil)

		_, sockPath, _, _ := startTestServer(t, Options{ConfigDir: cfgDir})

		const burstCount = 40
		var mu sync.Mutex
		stdoutCount := 0
		sawFinalMarker := false
		sawStdoutAfterExit := false
		exited := false
		exitedCh := make(chan struct{}, 1)

		c, _, err := Dial(context.Background(), sockPath, ClientHandlers{
			OnStdout: func(procID string, seq uint64, line []byte, replayed bool) {
				mu.Lock()
				if exited {
					sawStdoutAfterExit = true
				}
				stdoutCount++
				if strings.Contains(string(line), `"final_marker":true`) {
					sawFinalMarker = true
				}
				mu.Unlock()
			},
			OnProcExited: func(procID, agentType string, sessionIDs []string, exitErr string) {
				mu.Lock()
				exited = true
				mu.Unlock()
				select {
				case exitedCh <- struct{}{}:
				default:
				}
			},
		})
		if err != nil {
			t.Fatalf("Dial: %v", err)
		}
		defer c.Close()

		snap, err := c.EnsureProc(context.Background(), EnsureProcRequest{AgentType: "agy"})
		if err != nil {
			t.Fatalf("EnsureProc: %v", err)
		}
		cmd := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"burst_and_exit","params":{"count":%d}}`, burstCount)
		if err := c.SendStdin(snap.ProcID, []byte(cmd)); err != nil {
			t.Fatalf("SendStdin burst_and_exit: %v", err)
		}

		select {
		case <-exitedCh:
		case <-time.After(10 * time.Second):
			t.Fatalf("timed out waiting for proc.exited")
		}

		mu.Lock()
		defer mu.Unlock()
		if sawStdoutAfterExit {
			t.Fatalf("proc.stdout arrived AFTER proc.exited")
		}
		if !sawFinalMarker {
			t.Fatalf("expected final_marker stdout frame before proc.exited (got %d stdout frames)", stdoutCount)
		}
		if stdoutCount != burstCount+1 {
			t.Fatalf("expected %d stdout frames before proc.exited, got %d", burstCount+1, stdoutCount)
		}
	})

	t.Run("welcome_precedes_queued_stdout_and_exited", func(t *testing.T) {
		srvConn, cliConn := net.Pipe()
		defer cliConn.Close()

		sc := newServerConn(srvConn)
		defer sc.Close()

		// Queue stdout and exited BEFORE writeResp(welcome) and BEFORE startEventWriter().
		stdoutPayload, _ := json.Marshal(stdoutEventPayload{
			ProcID: "agy:",
			Seq:    1,
			Line:   json.RawMessage(`{"jsonrpc":"2.0","method":"item/delta"}`),
		})
		exitedPayload, _ := json.Marshal(procExitedEventPayload{
			ProcID:    "agy:",
			AgentType: "agy",
			ExitErr:   "exit status 1",
		})
		if !sc.enqueueEvent(wireMessage{Type: msgTypeEventStdout, Payload: stdoutPayload}) {
			t.Fatalf("enqueue stdout failed")
		}
		if !sc.enqueueEventWithCallback(wireMessage{Type: msgTypeEventProcExited, Payload: exitedPayload}, func() {
			t.Errorf("unexpected onUndelivered for delivered proc.exited")
		}) {
			t.Fatalf("enqueue proc.exited failed")
		}

		framesCh := make(chan []string, 1)
		errCh := make(chan error, 1)
		go func() {
			var got []string
			for i := 0; i < 3; i++ {
				msg, err := readWireFrame(cliConn)
				if err != nil {
					errCh <- err
					return
				}
				got = append(got, msg.Type)
			}
			framesCh <- got
		}()

		if err := sc.writeResp(1, WelcomePayload{ProtocolVersion: ProtocolVersion}, nil); err != nil {
			t.Fatalf("writeResp welcome: %v", err)
		}
		sc.startEventWriter()

		select {
		case err := <-errCh:
			t.Fatalf("readWireFrame failed: %v", err)
		case got := <-framesCh:
			want := []string{msgTypeResp, msgTypeEventStdout, msgTypeEventProcExited}
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("frame order = %v, want %v", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out reading ordered frames")
		}

		sc.Close()
		<-sc.writerDone
	})
}

func TestUndeliveredProcExitedTombstoneFallback(t *testing.T) {
	newDummyProc := func(procID, agentType, sessID string) *managedProc {
		return &managedProc{
			procID:    procID,
			agentType: agentType,
			sessions: map[string]json.RawMessage{
				sessID: json.RawMessage(`{"active_turn":true}`),
			},
		}
	}

	t.Run("drained_when_closed_before_event_writer_starts", func(t *testing.T) {
		srv, err := NewServer(Options{ConfigDir: makeShortTempDir(t)})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		c1, c2 := net.Pipe()
		defer c2.Close()
		sc := newServerConn(c1)

		p := newDummyProc("agy:", "agy", "sess-welcome-fail")
		srv.mu.Lock()
		srv.activeConn = sc
		srv.procs[p.procID] = p
		srv.mu.Unlock()

		// Simulate proc exiting while welcome write is still in flight (startEventWriter not started).
		srv.onProcExited(p, "crashed-during-welcome")

		// Simulate failed welcome closing sc and draining eventCh.
		sc.Close()

		srv.mu.Lock()
		tombstones := append([]ExitedTombstone(nil), srv.tombstones...)
		srv.mu.Unlock()
		if len(tombstones) != 1 {
			t.Fatalf("expected 1 tombstone after drain, got %+v", tombstones)
		}
		if tombstones[0].ProcID != "agy:" || tombstones[0].ExitErr != "crashed-during-welcome" || len(tombstones[0].SessionIDs) != 1 || tombstones[0].SessionIDs[0] != "sess-welcome-fail" {
			t.Fatalf("unexpected tombstone: %+v", tombstones[0])
		}
	})

	t.Run("enqueue_on_closed_conn_records_tombstone_immediately", func(t *testing.T) {
		srv, err := NewServer(Options{ConfigDir: makeShortTempDir(t)})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		c1, c2 := net.Pipe()
		defer c2.Close()
		sc := newServerConn(c1)
		sc.Close()

		p := newDummyProc("codex:", "codex", "thr-closed")
		srv.mu.Lock()
		srv.activeConn = sc
		srv.procs[p.procID] = p
		srv.mu.Unlock()

		srv.onProcExited(p, "crashed-after-close")

		srv.mu.Lock()
		tombstones := append([]ExitedTombstone(nil), srv.tombstones...)
		srv.mu.Unlock()
		if len(tombstones) != 1 || tombstones[0].ExitErr != "crashed-after-close" {
			t.Fatalf("expected immediate tombstone fallback, got %+v", tombstones)
		}
	})

	t.Run("writeSync_io_failure_records_tombstone", func(t *testing.T) {
		srv, err := NewServer(Options{ConfigDir: makeShortTempDir(t)})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		c1, c2 := net.Pipe()
		defer c2.Close()
		fc := &failingWriteConn{Conn: c1, writeErr: syscall.EPIPE, partialBytes: 2}
		sc := newServerConn(fc)
		sc.startEventWriter()

		p := newDummyProc("omp:", "omp", "sess-write-fail")
		srv.mu.Lock()
		srv.activeConn = sc
		srv.procs[p.procID] = p
		srv.mu.Unlock()

		srv.onProcExited(p, "crashed-on-broken-pipe")

		select {
		case <-sc.writerDone:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for event writer exit after write error")
		}
		select {
		case <-sc.done:
		default:
			t.Fatalf("expected sc to be closed after writeSync I/O error")
		}

		srv.mu.Lock()
		tombstones := append([]ExitedTombstone(nil), srv.tombstones...)
		srv.mu.Unlock()
		if len(tombstones) != 1 || tombstones[0].ProcID != "omp:" || tombstones[0].ExitErr != "crashed-on-broken-pipe" {
			t.Fatalf("expected tombstone after writeSync failure, got %+v", tombstones)
		}
	})
}

func TestWriteErrorsCloseConnWithoutFallbackFrame(t *testing.T) {
	t.Run("serverConn_writeResp_closes_on_partial_write_without_second_write", func(t *testing.T) {
		c1, c2 := net.Pipe()
		defer c2.Close()
		fc := &failingWriteConn{Conn: c1, writeErr: syscall.EPIPE, partialBytes: 2}
		sc := newServerConn(fc)

		err := sc.writeResp(42, map[string]string{"hello": "world"}, nil)
		if err == nil {
			t.Fatalf("expected writeResp error on failing conn")
		}
		if got := fc.writeCalls.Load(); got != 1 {
			t.Fatalf("writeCalls = %d, want 1 (must not write fallback frame on partial write)", got)
		}
		if fc.closeCalls.Load() == 0 {
			t.Fatalf("expected underlying conn to be closed on socket I/O write error")
		}
		select {
		case <-sc.done:
		default:
			t.Fatalf("expected sc.done to be closed on socket I/O write error")
		}
	})

	t.Run("client_writeFrameWithTimeout_closes_on_io_error_not_encode_error", func(t *testing.T) {
		c1, c2 := net.Pipe()
		defer c2.Close()
		fc := &failingWriteConn{Conn: c1, writeErr: syscall.EPIPE, partialBytes: 1}
		cli := &Client{
			conn:        fc,
			pending:     make(map[uint64]chan wireMessage),
			pendingAcks: make(map[string]uint64),
			ackWakeCh:   make(chan struct{}, 1),
			ackStopCh:   make(chan struct{}),
			ackDoneCh:   make(chan struct{}),
			done:        make(chan struct{}),
		}

		// Pre-write size error must NOT close the connection or write any bytes.
		oversized := make([]byte, MaxFrameBytes+10)
		for i := range oversized {
			oversized[i] = 'a'
		}
		encErr := cli.writeFrameWithTimeout(wireMessage{
			Type:    msgTypeProcStdin,
			Payload: json.RawMessage(`"` + string(oversized) + `"`),
		}, time.Second)
		if encErr == nil || !isWireEncodeError(encErr) {
			t.Fatalf("expected wireEncodeError for oversized frame, got %v", encErr)
		}
		if fc.writeCalls.Load() != 0 {
			t.Fatalf("expected 0 writes on pre-write encode error, got %d", fc.writeCalls.Load())
		}
		if fc.closeCalls.Load() != 0 {
			t.Fatalf("pre-write encode error must not close client conn, got %d closes", fc.closeCalls.Load())
		}

		// Actual socket I/O write error MUST close the connection.
		ioErr := cli.writeFrameWithTimeout(wireMessage{
			Type:    msgTypeBrokerStatus,
			ReqID:   2,
			Payload: json.RawMessage(`{}`),
		}, time.Second)
		if ioErr == nil || isWireEncodeError(ioErr) {
			t.Fatalf("expected socket I/O write error, got %v", ioErr)
		}
		if fc.closeCalls.Load() != 1 {
			t.Fatalf("expected client conn closed on I/O write error, closeCalls=%d", fc.closeCalls.Load())
		}
	})
}

func TestReadWireFrameRejectsOversizedUint32Length(t *testing.T) {
	lengths := []uint32{
		0,
		uint32(MaxFrameBytes + 1),
		0x80000000,
		0xffffffff,
	}
	for _, n := range lengths {
		t.Run(fmt.Sprintf("len_0x%x", n), func(t *testing.T) {
			var hdr [4]byte
			binary.BigEndian.PutUint32(hdr[:], n)
			_, err := readWireFrame(bytes.NewReader(hdr[:]))
			if err == nil {
				t.Fatalf("expected error for frame length 0x%x (%d)", n, n)
			}
			if !strings.Contains(err.Error(), "invalid wire frame length") {
				t.Fatalf("unexpected error for frame length 0x%x: %v", n, err)
			}
		})
	}
}

func TestDialOrSpawnSymlinkLockPathFailsFast(t *testing.T) {
	t.Run("symlink_lock_path", func(t *testing.T) {
		root := makeShortTempDir(t)
		cfgDir := filepath.Join(root, "cfg")
		runDir := filepath.Join(cfgDir, "run")
		if err := os.MkdirAll(runDir, 0o700); err != nil {
			t.Fatalf("mkdir runDir: %v", err)
		}
		target := filepath.Join(root, "victim.txt")
		if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
			t.Fatalf("write target: %v", err)
		}
		lockPath := filepath.Join(runDir, "runtime-broker-v1.lock")
		if err := os.Symlink(target, lockPath); err != nil {
			t.Fatalf("symlink lockPath: %v", err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		start := time.Now()
		_, _, err := DialOrSpawn(ctx, SpawnOptions{
			ConfigDir:  cfgDir,
			SocketPath: filepath.Join(runDir, "nonexistent.sock"),
			LockPath:   lockPath,
			Executable: "/nonexistent/broker",
		}, ClientHandlers{})
		elapsed := time.Since(start)
		if err == nil {
			t.Fatalf("expected DialOrSpawn to reject symlink lockPath")
		}
		if errors.Is(err, context.DeadlineExceeded) || elapsed > time.Second {
			t.Fatalf("DialOrSpawn stalled instead of failing fast on symlink lockPath (elapsed=%v, err=%v)", elapsed, err)
		}
	})

	t.Run("non_regular_dir_lock_path", func(t *testing.T) {
		root := makeShortTempDir(t)
		cfgDir := filepath.Join(root, "cfg")
		runDir := filepath.Join(cfgDir, "run")
		lockPath := filepath.Join(runDir, "runtime-broker-v1.lock")
		if err := os.MkdirAll(lockPath, 0o700); err != nil {
			t.Fatalf("mkdir lockPath dir: %v", err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		start := time.Now()
		_, _, err := DialOrSpawn(ctx, SpawnOptions{
			ConfigDir:  cfgDir,
			SocketPath: filepath.Join(runDir, "nonexistent.sock"),
			LockPath:   lockPath,
			Executable: "/nonexistent/broker",
		}, ClientHandlers{})
		elapsed := time.Since(start)
		if err == nil {
			t.Fatalf("expected DialOrSpawn to reject directory lockPath")
		}
		if errors.Is(err, context.DeadlineExceeded) || elapsed > time.Second {
			t.Fatalf("DialOrSpawn stalled instead of failing fast on directory lockPath (elapsed=%v, err=%v)", elapsed, err)
		}
	})
}

func TestWriteStdinNoteClientStdinOnlyAfterEnqueueAndFailedWelcomeZeroProcsSince(t *testing.T) {
	t.Run("writeStdin_only_notes_after_successful_enqueue", func(t *testing.T) {
		buf := newTieredBuffer(
			DefaultRingMaxBytes,
			DefaultRingMaxFrames,
			DefaultMaxSingleRingBytes,
			DefaultCriticalMaxFrames,
			DefaultPendingMaxReqs,
		)
		buf.AppendStdout([]byte(`{"jsonrpc":"2.0","id":"srv-99","method":"approval/request","params":{}}`))

		doneCh := make(chan struct{})
		close(doneCh)
		pExited := &managedProc{
			procID:      "agy:",
			buf:         buf,
			stdinCh:     make(chan []byte, 1),
			stdinStopCh: make(chan struct{}),
			done:        doneCh,
		}
		cancelCh := make(chan struct{})

		// Failed enqueue on exited proc must NOT advance nextRPCIDFloor or clear pending server request.
		if err := pExited.writeStdin(cancelCh, []byte(`{"jsonrpc":"2.0","id":77,"method":"ping"}`)); err == nil {
			t.Fatalf("expected error writing to exited proc")
		}
		if err := pExited.writeStdin(cancelCh, []byte(`{"jsonrpc":"2.0","id":"srv-99","result":{"ok":true}}`)); err == nil {
			t.Fatalf("expected error writing response to exited proc")
		}
		st := buf.stats()
		if st.nextRPCIDFloor != 0 {
			t.Fatalf("nextRPCIDFloor mutated on failed enqueue: got %d, want 0", st.nextRPCIDFloor)
		}
		if len(st.pending) != 1 {
			t.Fatalf("pending server request cleared on failed enqueue: got %+v", st.pending)
		}

		// Live proc with space in stdinCh MUST update both after enqueue succeeds.
		pLive := &managedProc{
			procID:      "agy:",
			buf:         buf,
			stdinCh:     make(chan []byte, 2),
			stdinStopCh: make(chan struct{}),
			done:        make(chan struct{}),
		}
		if err := pLive.writeStdin(cancelCh, []byte(`{"jsonrpc":"2.0","id":77,"method":"ping"}`)); err != nil {
			t.Fatalf("live writeStdin request failed: %v", err)
		}
		if err := pLive.writeStdin(cancelCh, []byte(`{"jsonrpc":"2.0","id":"srv-99","result":{"ok":true}}`)); err != nil {
			t.Fatalf("live writeStdin response failed: %v", err)
		}
		stAfter := buf.stats()
		if stAfter.nextRPCIDFloor != 78 {
			t.Fatalf("nextRPCIDFloor = %d, want 78", stAfter.nextRPCIDFloor)
		}
		if len(stAfter.pending) != 0 {
			t.Fatalf("expected pending server request cleared after successful enqueue, got %+v", stAfter.pending)
		}
	})

	t.Run("failed_welcome_refreshes_zeroProcsSince_and_restores_tombstones", func(t *testing.T) {
		root := makeShortTempDir(t)
		cfgDir := filepath.Join(root, "cfg")
		fakeBin := writeFakeCLIWrapper(t, root, "fake.sh")
		writeTestBrokerConfig(t, cfgDir, fakeBin, nil)

		srv, sockPath, _, _ := startTestServer(t, Options{
			ConfigDir:      cfgDir,
			IdleExitTTL:    time.Minute,
			OrphanEvictTTL: time.Minute,
		})

		// Hold srv.mu while client sends hello and closes its end so handleConn's
		// writeResp(welcome) deterministically fails with EPIPE.
		srv.mu.Lock()
		srv.zeroProcsSince = time.Time{}
		srv.tombstones = []ExitedTombstone{{
			ProcID:    "agy:",
			AgentType: "agy",
			ExitErr:   "prior-tombstone",
			ExitedAt:  time.Now().Unix(),
		}}

		rawConn, err := net.Dial("unix", sockPath)
		if err != nil {
			srv.mu.Unlock()
			t.Fatalf("raw dial: %v", err)
		}
		helloRaw, _ := json.Marshal(helloPayload{ProtocolVersion: ProtocolVersion, ClientPID: os.Getpid()})
		if err := writeWireFrame(rawConn, wireMessage{Type: msgTypeHello, ReqID: 1, Payload: helloRaw}); err != nil {
			_ = rawConn.Close()
			srv.mu.Unlock()
			t.Fatalf("write hello: %v", err)
		}
		if err := rawConn.Close(); err != nil {
			srv.mu.Unlock()
			t.Fatalf("close rawConn: %v", err)
		}
		// Release srv.mu so handleConn runs welcome write against the already-closed peer socket.
		srv.mu.Unlock()

		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			srv.mu.Lock()
			active := srv.activeConn
			zps := srv.zeroProcsSince
			tombCount := len(srv.tombstones)
			srv.mu.Unlock()
			if active == nil && !zps.IsZero() && tombCount == 1 {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		srv.mu.Lock()
		t.Fatalf("expected failed welcome to clear activeConn, refresh zeroProcsSince, and restore tombstones (active=%v zeroProcsSince=%v tombstones=%+v)",
			srv.activeConn != nil, srv.zeroProcsSince, srv.tombstones)
		srv.mu.Unlock()
	})
}

func TestClientManualAckDefersEvictionUntilRecordAck(t *testing.T) {
	root := makeShortTempDir(t)
	cfgDir := filepath.Join(root, "cfg")
	fakeBin := writeFakeCLIWrapper(t, root, "fake.sh")
	writeTestBrokerConfig(t, cfgDir, fakeBin, nil)

	_, sockPath, _, _ := startTestServer(t, Options{
		ConfigDir:      cfgDir,
		IdleExitTTL:    time.Minute,
		OrphanEvictTTL: time.Minute,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	stdoutCh := make(chan uint64, 128)
	client, _, err := Dial(ctx, sockPath, ClientHandlers{
		ManualAck: true,
		OnStdout: func(_ string, seq uint64, _ []byte, _ bool) {
			stdoutCh <- seq
		},
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = client.Close() }()

	snap, err := client.EnsureProc(ctx, EnsureProcRequest{AgentType: "agy"})
	if err != nil {
		t.Fatalf("EnsureProc: %v", err)
	}

	// Emit more than ackFlushBatchCount (32) stdout frames and wait longer than
	// ackFlushInterval (50ms) without calling RecordAck.
	const burstCount = ackFlushBatchCount + 8
	const expectedFrames = burstCount + 2 // burstCount deltas + turn/completed + RPC response
	if err := client.SendStdin(snap.ProcID, []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"delayed_burst","params":{"count":%d}}`, burstCount))); err != nil {
		t.Fatalf("SendStdin delayed_burst: %v", err)
	}

	var maxSeq uint64
	received := 0
	deadline := time.After(5 * time.Second)
	for received < expectedFrames {
		select {
		case seq := <-stdoutCh:
			if seq > maxSeq {
				maxSeq = seq
			}
			received++
		case <-deadline:
			t.Fatalf("timed out waiting for burst stdout (got %d/%d)", received, expectedFrames)
		}
	}

	// Sleep well past ackFlushInterval to prove ackLoop does not auto-ack.
	time.Sleep(150 * time.Millisecond)

	resBefore, err := client.Replay(ctx, snap.ProcID, 0)
	if err != nil {
		t.Fatalf("Replay before RecordAck: %v", err)
	}
	if len(resBefore.Frames) != expectedFrames {
		t.Fatalf("expected all %d unacked frames retained under ManualAck, got %d", expectedFrames, len(resBefore.Frames))
	}

	// Now explicitly record ack and wait for ackLoop to flush.
	client.RecordAck(snap.ProcID, maxSeq)
	flushDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(flushDeadline) {
		resAfter, err := client.Replay(ctx, snap.ProcID, 0)
		if err != nil {
			t.Fatalf("Replay after RecordAck: %v", err)
		}
		if len(resAfter.Frames) == 0 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("expected RecordAck(%d) to flush and evict buffered frames", maxSeq)
}

func TestQueryStatusDoesNotDisplaceActiveController(t *testing.T) {
	root := makeShortTempDir(t)
	cfgDir := filepath.Join(root, "cfg")
	fakeBin := writeFakeCLIWrapper(t, root, "fake.sh")
	writeTestBrokerConfig(t, cfgDir, fakeBin, nil)

	srv, sockPath, _, _ := startTestServer(t, Options{
		ConfigDir:      cfgDir,
		IdleExitTTL:    time.Minute,
		OrphanEvictTTL: time.Minute,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	disconnected := make(chan error, 1)
	client, _, err := Dial(ctx, sockPath, ClientHandlers{
		ManualAck: true,
		OnDisconnected: func(err error) {
			select {
			case disconnected <- err:
			default:
			}
		},
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = client.Close() }()

	snap, err := client.EnsureProc(ctx, EnsureProcRequest{AgentType: "agy"})
	if err != nil {
		t.Fatalf("EnsureProc: %v", err)
	}
	if err := client.UpsertSession(snap.ProcID, "sess-1", json.RawMessage(`{"active_turn":true}`)); err != nil {
		t.Fatalf("UpsertSession: %v", err)
	}
	if err := client.SendStdin(snap.ProcID, []byte(`{"jsonrpc":"2.0","id":1,"method":"echo","params":{"msg":"hi"}}`)); err != nil {
		t.Fatalf("SendStdin: %v", err)
	}

	// Inject a tombstone to verify QueryStatus never drains queued tombstones.
	srv.mu.Lock()
	srv.tombstones = append(srv.tombstones, ExitedTombstone{
		ProcID:    "codex:",
		AgentType: "codex",
		ExitErr:   "exited",
		ExitedAt:  time.Now().Unix(),
	})
	srv.mu.Unlock()

	var st *BrokerStatus
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st, err = QueryStatus(ctx, sockPath)
		if err != nil {
			t.Fatalf("QueryStatus: %v", err)
		}
		if len(st.Procs) == 1 && st.Procs[0].BufferedFrames >= 1 && len(st.Procs[0].Sessions) == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st == nil || len(st.Procs) != 1 {
		t.Fatalf("expected 1 proc in QueryStatus, got %+v", st)
	}
	if st.Procs[0].PID != snap.PID {
		t.Fatalf("expected PID %d, got %d", snap.PID, st.Procs[0].PID)
	}
	if st.Procs[0].BufferedFrames < 1 {
		t.Fatalf("expected BufferedFrames >= 1, got %d", st.Procs[0].BufferedFrames)
	}

	// Active controller must remain connected and healthy.
	select {
	case err := <-disconnected:
		t.Fatalf("QueryStatus displaced active controller: %v", err)
	default:
	}
	if _, err := client.Status(ctx); err != nil {
		t.Fatalf("active controller Status failed after QueryStatus: %v", err)
	}

	// Queued tombstones must remain intact.
	srv.mu.Lock()
	tombCount := len(srv.tombstones)
	srv.mu.Unlock()
	if tombCount != 1 {
		t.Fatalf("expected tombstone preserved across QueryStatus, got %d", tombCount)
	}
}

type waitAfterWriteClearConn struct {
	net.Conn
	waitCh <-chan struct{}
}

func (c *waitAfterWriteClearConn) SetWriteDeadline(t time.Time) error {
	err := c.Conn.SetWriteDeadline(t)
	if t.IsZero() && c.waitCh != nil {
		select {
		case <-c.waitCh:
		case <-time.After(5 * time.Second):
		}
	}
	return err
}

func TestKillAllResponseBeforeDisconnectRace(t *testing.T) {
	t.Run("response_delivered_before_eof_must_succeed", func(t *testing.T) {
		for i := 0; i < 32; i++ {
			c1, c2 := net.Pipe()
			doneCh := make(chan struct{})
			wrapped := &waitAfterWriteClearConn{
				Conn:   c1,
				waitCh: doneCh,
			}
			cli := &Client{
				conn:        wrapped,
				pending:     make(map[uint64]chan wireMessage),
				pendingAcks: make(map[string]uint64),
				ackWakeCh:   make(chan struct{}, 1),
				ackStopCh:   make(chan struct{}),
				ackDoneCh:   make(chan struct{}),
				done:        doneCh,
			}
			cli.nextReq.Store(1)
			go cli.ackLoop()
			go cli.readLoop()

			srvErrCh := make(chan error, 1)
			go func() {
				defer c2.Close()
				req, err := readWireFrame(c2)
				if err != nil {
					srvErrCh <- err
					return
				}
				if err := writeWireFrame(c2, wireMessage{
					Type:    msgTypeResp,
					ReqID:   req.ReqID,
					Payload: json.RawMessage(`{"ok":true}`),
				}); err != nil {
					srvErrCh <- err
					return
				}
				// Immediately close the peer connection right after sending the response
				// (mirroring broker.kill_all with stop_broker=true).
				srvErrCh <- nil
			}()

			if err := cli.KillAll(context.Background(), true); err != nil {
				_ = cli.Close()
				t.Fatalf("iter %d: KillAll failed despite valid response before EOF: %v", i, err)
			}
			if err := <-srvErrCh; err != nil {
				_ = cli.Close()
				t.Fatalf("iter %d: mock server error: %v", i, err)
			}
			_ = cli.Close()
		}
	})

	t.Run("disconnect_without_response_still_errors", func(t *testing.T) {
		c1, c2 := net.Pipe()
		cli := &Client{
			conn:        c1,
			pending:     make(map[uint64]chan wireMessage),
			pendingAcks: make(map[string]uint64),
			ackWakeCh:   make(chan struct{}, 1),
			ackStopCh:   make(chan struct{}),
			ackDoneCh:   make(chan struct{}),
			done:        make(chan struct{}),
		}
		cli.nextReq.Store(1)
		go cli.ackLoop()
		go cli.readLoop()

		go func() {
			_, _ = readWireFrame(c2)
			_ = c2.Close()
		}()

		err := cli.KillAll(context.Background(), true)
		_ = cli.Close()
		if err == nil || !strings.Contains(err.Error(), "broker connection closed during broker.kill_all") {
			t.Fatalf("expected connection-closed error when server drops before replying, got %v", err)
		}
	})

	t.Run("uds_server_kill_all_stop_broker_repeated", func(t *testing.T) {
		for i := 0; i < 16; i++ {
			root := makeShortTempDir(t)
			cfgDir := filepath.Join(root, "cfg")
			_, sockPath, doneCh, getErr := startTestServer(t, Options{ConfigDir: cfgDir})

			c, _, err := Dial(context.Background(), sockPath, ClientHandlers{})
			if err != nil {
				t.Fatalf("iter %d: Dial: %v", i, err)
			}
			if err := c.KillAll(context.Background(), true); err != nil {
				_ = c.Close()
				t.Fatalf("iter %d: KillAll(stopBroker=true): %v", i, err)
			}
			select {
			case <-doneCh:
				if err := getErr(); err != nil {
					_ = c.Close()
					t.Fatalf("iter %d: broker Serve error: %v", i, err)
				}
			case <-time.After(5 * time.Second):
				_ = c.Close()
				t.Fatalf("iter %d: timed out waiting for broker shutdown", i)
			}
			_ = c.Close()
		}
	})
}

func TestNewServerDetectsBotModeFromEnvSocket(t *testing.T) {
	root := makeShortTempDir(t)
	cfgDir := filepath.Join(root, "cfg")
	botSock := DefaultBotSocketPath(cfgDir)
	t.Setenv(envBrokerRole, "")
	t.Setenv(envBrokerSocket, botSock)
	t.Setenv(envBrokerLock, "")

	srv, err := NewServer(Options{ConfigDir: cfgDir})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if !srv.opts.BotMode {
		t.Fatalf("expected BotMode=true when %s points to DefaultBotSocketPath (%s)", envBrokerSocket, botSock)
	}
	if srv.opts.SocketPath != botSock {
		t.Fatalf("SocketPath = %q, want %q", srv.opts.SocketPath, botSock)
	}
	if wantLock := DefaultBotLockPath(cfgDir); srv.opts.LockPath != wantLock {
		t.Fatalf("LockPath = %q, want %q", srv.opts.LockPath, wantLock)
	}
}

func TestNewServerExplicitHumanSocketIgnoresBotRoleEnv(t *testing.T) {
	root := makeShortTempDir(t)
	cfgDir := filepath.Join(root, "cfg")
	humanSock := DefaultSocketPath(cfgDir)
	humanLock := DefaultLockPath(cfgDir)
	t.Setenv(envBrokerRole, "bot")
	t.Setenv(envBrokerSocket, "")
	t.Setenv(envBrokerLock, "")

	srv, err := NewServer(Options{
		ConfigDir:  cfgDir,
		SocketPath: humanSock,
		LockPath:   humanLock,
	})
	if err != nil {
		t.Fatalf("NewServer(explicit human socket): %v", err)
	}
	if srv.opts.BotMode {
		t.Fatalf("expected BotMode=false when explicit human SocketPath %q is provided", humanSock)
	}
	if srv.opts.SocketPath != humanSock {
		t.Fatalf("SocketPath = %q, want %q", srv.opts.SocketPath, humanSock)
	}

	// Empty SocketPath still honors HYDRA_RUNTIME_BROKER_ROLE=bot (used by `agent-server runtime-broker`).
	botSrv, err := NewServer(Options{ConfigDir: cfgDir})
	if err != nil {
		t.Fatalf("NewServer(empty socket with bot role env): %v", err)
	}
	if !botSrv.opts.BotMode {
		t.Fatalf("expected BotMode=true when SocketPath is empty and %s=bot", envBrokerRole)
	}
	if wantSock := DefaultBotSocketPath(cfgDir); botSrv.opts.SocketPath != wantSock {
		t.Fatalf("SocketPath = %q, want %q", botSrv.opts.SocketPath, wantSock)
	}
}

func TestTieredBufferReplaySinceReportsBufferEndSeqAfterAckEviction(t *testing.T) {
	b := newTieredBuffer(1024*1024, 64, 64*1024, 64, 16)
	for i := 1; i <= 11; i++ {
		b.AppendStdout([]byte(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk"}}}`))
	}
	// Ack(11) evicts all frames from both ring and critical queues.
	b.Ack(11)

	res := b.ReplaySince(10)
	if len(res.Frames) != 0 {
		t.Fatalf("expected 0 buffered frames after Ack(11), got %d", len(res.Frames))
	}
	if res.BufferStartSeq != 0 {
		t.Fatalf("expected BufferStartSeq=0 when buffer is empty, got %d", res.BufferStartSeq)
	}
	if res.BufferEndSeq != 11 {
		t.Fatalf("expected BufferEndSeq=11 (b.nextSeq) after Ack(11) eviction, got %d", res.BufferEndSeq)
	}
	if res.DroppedFrames != 0 {
		t.Fatalf("expected DroppedFrames=0, got %d", res.DroppedFrames)
	}
}
