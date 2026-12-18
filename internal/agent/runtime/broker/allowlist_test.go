package broker

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/version"
)

func TestAllowlistEnforcesEnabledCLIsFailClosed(t *testing.T) {
	root := makeShortTempDir(t)
	cfgDir := filepath.Join(root, "cfg")
	geminiDir := filepath.Join(root, ".gemini")
	for _, d := range []string{cfgDir, geminiDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	fakeBin := writeFakeCLIWrapper(t, root, "fake-cli.sh")

	// Empty EnabledCLIs must fail closed for every CLI.
	writeTestBrokerConfig(t, cfgDir, fakeBin, func(cfg *config.Config) {
		cfg.EnabledCLIs = nil
	})
	for _, cli := range []string{"agy", "codex", "omp", "kimi-code"} {
		if _, err := resolveSpawnSpec(cfgDir, geminiDir, EnsureProcRequest{AgentType: cli}); err == nil {
			t.Fatalf("expected empty enabled_clis to fail closed for %q", cli)
		}
	}

	// Only explicitly enabled CLIs may spawn; disabled ones must be rejected.
	writeTestBrokerConfig(t, cfgDir, fakeBin, func(cfg *config.Config) {
		cfg.EnabledCLIs = []string{"agy"}
	})
	if _, err := resolveSpawnSpec(cfgDir, geminiDir, EnsureProcRequest{AgentType: "agy"}); err != nil {
		t.Fatalf("expected enabled agy to succeed: %v", err)
	}
	for _, cli := range []string{"codex", "omp", "kimi-code"} {
		if _, err := resolveSpawnSpec(cfgDir, geminiDir, EnsureProcRequest{AgentType: cli}); err == nil {
			t.Fatalf("expected disabled CLI %q to be rejected", cli)
		}
	}
}

func TestResolveAndValidateArgsRejectsParentTraversal(t *testing.T) {
	root := makeShortTempDir(t)
	geminiDir := filepath.Join(root, ".gemini")
	insideDir := filepath.Join(geminiDir, "sessions", "s1")
	siblingDir := filepath.Join(root, "other", "sessions")
	for _, d := range []string{insideDir, siblingDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	// Subdirectory inside geminiDir succeeds.
	clean, args, err := resolveAndValidateArgs("agy", []string{"acp"}, insideDir, geminiDir)
	if err != nil {
		t.Fatalf("valid insideDir failed: %v", err)
	}
	if clean != insideDir || len(args) != 3 || args[1] != "--app-data-dir" || args[2] != filepath.Join("sessions", "s1") {
		t.Fatalf("unexpected args for insideDir: clean=%q args=%v", clean, args)
	}

	// Exact parent directory (rel == "..") must be rejected.
	if _, _, err := resolveAndValidateArgs("agy", []string{"acp"}, root, geminiDir); err == nil {
		t.Fatalf("expected parent dir (rel == '..') to be rejected")
	}

	// Sibling directory (rel == "../other/sessions") must be rejected.
	if _, _, err := resolveAndValidateArgs("agy", []string{"acp"}, siblingDir, geminiDir); err == nil {
		t.Fatalf("expected sibling dir (rel starting with '../') to be rejected")
	}

	// Same directory (rel == ".") must be rejected.
	if _, _, err := resolveAndValidateArgs("agy", []string{"acp"}, geminiDir, geminiDir); err == nil {
		t.Fatalf("expected geminiDir itself (rel == '.') to be rejected")
	}
}

func TestBotBrokerPathsWelcomeAndRunSockIsolation(t *testing.T) {
	root := makeShortTempDir(t)
	cfgDir := filepath.Join(root, "cfg")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatalf("mkdir cfg: %v", err)
	}

	if got, want := DefaultBotSocketPath(cfgDir), filepath.Join(cfgDir, "run", "runtime-broker-bot-v1.sock"); got != want {
		t.Fatalf("DefaultBotSocketPath = %q, want %q", got, want)
	}
	if got, want := DefaultBotLockPath(cfgDir), filepath.Join(cfgDir, "run", "runtime-broker-bot-v1.lock"); got != want {
		t.Fatalf("DefaultBotLockPath = %q, want %q", got, want)
	}
	if got, want := DefaultRunSocketPath(cfgDir), filepath.Join(cfgDir, "run", "run.sock"); got != want {
		t.Fatalf("DefaultRunSocketPath = %q, want %q", got, want)
	}

	fakeBin := writeFakeCLIWrapper(t, root, "fake-cli.sh")
	writeTestBrokerConfig(t, cfgDir, fakeBin, nil)

	botSrv, botSock, _, stopBot := startTestServer(t, Options{
		ConfigDir:  cfgDir,
		SocketPath: DefaultBotSocketPath(cfgDir),
		LockPath:   DefaultBotLockPath(cfgDir),
		BotMode:    true,
	})
	defer func() { _ = stopBot() }()
	_ = botSrv

	stdoutCh := make(chan []byte, 8)
	exitCh := make(chan string, 1)
	client, welcome, err := Dial(context.Background(), botSock, ClientHandlers{
		OnStdout: func(_ string, _ uint64, line []byte, _ bool) {
			stdoutCh <- append([]byte(nil), line...)
		},
		OnProcExited: func(_, _ string, _ []string, exitErr string) {
			select {
			case exitCh <- exitErr:
			default:
			}
		},
	})
	if err != nil {
		t.Fatalf("Dial bot broker: %v", err)
	}
	defer func() { _ = client.Close() }()

	if welcome.ProtocolVersion != ProtocolVersion {
		t.Fatalf("ProtocolVersion = %d, want %d", welcome.ProtocolVersion, ProtocolVersion)
	}
	if wantVer := version.Current().Version; welcome.BinaryVersion != wantVer {
		t.Fatalf("BinaryVersion = %q, want %q", welcome.BinaryVersion, wantVer)
	}
	if wantCommit := version.Current().Commit; welcome.BinaryCommit != wantCommit {
		t.Fatalf("BinaryCommit = %q, want %q", welcome.BinaryCommit, wantCommit)
	}

	// Even if a caller passes control.sock in EnvOverrides, the Bot Broker must enforce run.sock!
	snap, err := client.EnsureProc(context.Background(), EnsureProcRequest{
		AgentType:    "agy",
		EnvOverrides: []string{"HYDRA_SOCK=/tmp/control.sock", "ACTRL_SOCK=/tmp/control.sock"},
	})
	if err != nil {
		t.Fatalf("EnsureProc on bot broker: %v", err)
	}
	if snap.ProcID != "agy:" {
		t.Fatalf("ProcID = %q, want unchanged format %q", snap.ProcID, "agy:")
	}

	if err := client.SendStdin(snap.ProcID, []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`)); err != nil {
		t.Fatalf("SendStdin: %v", err)
	}

	select {
	case line := <-stdoutCh:
		var env struct {
			Result struct {
				HydraSock string `json:"hydra_sock"`
				ActrlSock string `json:"actrl_sock"`
			} `json:"result"`
		}
		if err := json.Unmarshal(line, &env); err != nil {
			t.Fatalf("unmarshal stdout %q: %v", string(line), err)
		}
		wantRunSock := DefaultRunSocketPath(cfgDir)
		if env.Result.HydraSock != wantRunSock || env.Result.ActrlSock != wantRunSock {
			t.Fatalf("bot broker child env = (HYDRA_SOCK=%q, ACTRL_SOCK=%q), want %q",
				env.Result.HydraSock, env.Result.ActrlSock, wantRunSock)
		}
		if !strings.HasSuffix(env.Result.HydraSock, "run.sock") {
			t.Fatalf("expected HYDRA_SOCK to end with run.sock, got %q", env.Result.HydraSock)
		}
	case exitErr := <-exitCh:
		t.Fatalf("fake CLI exited prematurely before initialize response: %s", exitErr)
	case <-time.After(15 * time.Second):
		t.Fatalf("timed out waiting for fake CLI initialize response")
	}
}

func TestAllowlistSSHConnectionOnlyForAgy(t *testing.T) {
	root := makeShortTempDir(t)
	cfgDir := filepath.Join(root, "cfg")
	geminiDir := filepath.Join(root, ".gemini")
	for _, d := range []string{cfgDir, geminiDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	fakeBin := writeFakeCLIWrapper(t, root, "fake-cli.sh")
	writeTestBrokerConfig(t, cfgDir, fakeBin, func(cfg *config.Config) {
		cfg.EnabledCLIs = []string{"agy", "codex", "omp", "kimi-code"}
	})

	// Valid SSH_CONNECTION is allowed for agy.
	validEnv := []string{"SSH_CONNECTION=127.0.0.1 1 127.0.0.1 22"}
	spec, err := resolveSpawnSpec(cfgDir, geminiDir, EnsureProcRequest{
		AgentType:    "agy",
		EnvOverrides: validEnv,
	})
	if err != nil {
		t.Fatalf("expected SSH_CONNECTION to be allowed for agy, got %v", err)
	}
	if len(spec.EnvOverrides) != 1 || spec.EnvOverrides[0] != validEnv[0] {
		t.Fatalf("unexpected EnvOverrides: %v", spec.EnvOverrides)
	}

	// SSH_CONNECTION must be rejected for all non-agy agent types.
	for _, cli := range []string{"codex", "omp", "kimi-code"} {
		if _, err := resolveSpawnSpec(cfgDir, geminiDir, EnsureProcRequest{
			AgentType:    cli,
			EnvOverrides: validEnv,
		}); err == nil {
			t.Fatalf("expected SSH_CONNECTION to be rejected for %q", cli)
		}
	}

	// Control characters and overlong values (> 128 bytes) must be rejected even for agy.
	badValues := []string{
		"SSH_CONNECTION=127.0.0.1\n127.0.0.1",
		"SSH_CONNECTION=127.0.0.1\r127.0.0.1",
		"SSH_CONNECTION=127.0.0.1\x1b[31m",
		"SSH_CONNECTION=127.0.0.1\x7f",
		"SSH_CONNECTION=" + strings.Repeat("a", 129),
	}
	for _, bad := range badValues {
		if _, err := resolveSpawnSpec(cfgDir, geminiDir, EnsureProcRequest{
			AgentType:    "agy",
			EnvOverrides: []string{bad},
		}); err == nil {
			t.Fatalf("expected invalid SSH_CONNECTION %q to be rejected", bad)
		}
	}

	// Exactly 128 bytes without control chars is permitted for agy.
	maxValid := "SSH_CONNECTION=" + strings.Repeat("a", 128)
	if _, err := resolveSpawnSpec(cfgDir, geminiDir, EnsureProcRequest{
		AgentType:    "agy",
		EnvOverrides: []string{maxValid},
	}); err != nil {
		t.Fatalf("expected 128-byte SSH_CONNECTION to be allowed for agy, got %v", err)
	}
}

func TestDefaultAgentEnvOverridesLinuxAgy(t *testing.T) {
	origGOOS := currentGOOS
	t.Cleanup(func() { currentGOOS = origGOOS })

	currentGOOS = "linux"
	got := defaultAgentEnvOverrides("agy", nil, nil)
	if len(got) != 1 || got[0] != DefaultAgyLinuxSSHConnectionEnv {
		t.Fatalf("linux agy default env = %v, want [%q]", got, DefaultAgyLinuxSSHConnectionEnv)
	}

	// Existing non-empty SSH_CONNECTION in base env or overrides must not be duplicated.
	if got := defaultAgentEnvOverrides("agy", []string{"SSH_CONNECTION=10.0.0.1 1 10.0.0.2 22"}, nil); len(got) != 0 {
		t.Fatalf("expected no default when baseEnv sets SSH_CONNECTION, got %v", got)
	}
	if got := defaultAgentEnvOverrides("agy", nil, []string{"SSH_CONNECTION=10.0.0.1 1 10.0.0.2 22"}); len(got) != 0 {
		t.Fatalf("expected no default when overrides set SSH_CONNECTION, got %v", got)
	}
	// Empty SSH_CONNECTION= in baseEnv still gets the safe default.
	if got := defaultAgentEnvOverrides("agy", []string{"SSH_CONNECTION="}, nil); len(got) != 1 || got[0] != DefaultAgyLinuxSSHConnectionEnv {
		t.Fatalf("expected default when baseEnv has empty SSH_CONNECTION, got %v", got)
	}

	// Non-agy CLIs never receive SSH_CONNECTION default.
	for _, cli := range []string{"codex", "omp", "kimi-code"} {
		if got := defaultAgentEnvOverrides(cli, nil, nil); len(got) != 0 {
			t.Fatalf("expected no SSH_CONNECTION default for %q on linux, got %v", cli, got)
		}
	}

	// macOS must not inject SSH_CONNECTION (macOS uses Keychain regardless).
	currentGOOS = "darwin"
	if got := defaultAgentEnvOverrides("agy", nil, nil); len(got) != 0 {
		t.Fatalf("expected no SSH_CONNECTION default for agy on darwin, got %v", got)
	}
}

func TestWelcomeCapabilitiesAndStaleBrokerDetection(t *testing.T) {
	root := makeShortTempDir(t)
	cfgDir := filepath.Join(root, "cfg")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatalf("mkdir cfg: %v", err)
	}
	fakeBin := writeFakeCLIWrapper(t, root, "fake-cli.sh")
	writeTestBrokerConfig(t, cfgDir, fakeBin, nil)

	_, sockPath, _, stopSrv := startTestServer(t, Options{
		ConfigDir:  cfgDir,
		SocketPath: DefaultSocketPath(cfgDir),
		LockPath:   DefaultLockPath(cfgDir),
	})
	defer func() { _ = stopSrv() }()

	client, welcome, err := Dial(context.Background(), sockPath, ClientHandlers{})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = client.Close() }()

	if !welcome.HasCapability(CapabilityAgySSHConnectionEnv) {
		t.Fatalf("expected welcome to advertise %q, got %v", CapabilityAgySSHConnectionEnv, welcome.Capabilities)
	}
	if !client.HasCapability(CapabilityAgySSHConnectionEnv) {
		t.Fatalf("expected client.HasCapability(%q) == true", CapabilityAgySSHConnectionEnv)
	}

	cur := version.Current()
	if IsStaleWelcome(welcome, cur.Version, cur.Commit) {
		t.Fatalf("expected current broker welcome not to be stale")
	}
	if client.IsStale(cur.Version, cur.Commit) {
		t.Fatalf("expected current broker client not to be stale")
	}

	status, err := QueryStatus(context.Background(), sockPath)
	if err != nil {
		t.Fatalf("QueryStatus: %v", err)
	}
	foundCap := false
	for _, c := range status.Capabilities {
		if c == CapabilityAgySSHConnectionEnv {
			foundCap = true
		}
	}
	if !foundCap {
		t.Fatalf("expected BrokerStatus to advertise %q, got %v", CapabilityAgySSHConnectionEnv, status.Capabilities)
	}

	// Unit matrix for IsStaleWelcome.
	legacyWelcome := &WelcomePayload{ProtocolVersion: ProtocolVersion, BinaryVersion: "v0.2.0", BinaryCommit: "aaaa111"}
	if !IsStaleWelcome(legacyWelcome, "dev-local", "") {
		t.Fatalf("expected welcome without %q to be stale even in dev-local", CapabilityAgySSHConnectionEnv)
	}
	sameCapsOldCommit := &WelcomePayload{
		ProtocolVersion: ProtocolVersion,
		BinaryVersion:   "v0.3.0",
		BinaryCommit:    "aaaa111",
		Capabilities:    CurrentCapabilities(),
	}
	if !IsStaleWelcome(sameCapsOldCommit, "v0.3.0", "bbbb222") {
		t.Fatalf("expected mismatched concrete commit to be stale")
	}
	if IsStaleWelcome(sameCapsOldCommit, "v0.3.0", "aaaa111") {
		t.Fatalf("expected matching concrete version+commit+capabilities not to be stale")
	}
	if !IsStaleWelcome(sameCapsOldCommit, "v0.3.1", "") {
		t.Fatalf("expected mismatched concrete version to be stale")
	}
	if IsStaleWelcome(sameCapsOldCommit, "dev-local", "") {
		t.Fatalf("expected dev-local build with empty commit not to mark capable broker stale")
	}
}
