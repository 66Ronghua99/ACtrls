package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime/broker"
	"github.com/66Ronghua99/Hydra/internal/agent/taskhub"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

// TestHelperHotReloadACP is an executable fake ACP v1 stdio CLI invoked by the
// detached runtime-broker during end-to-end hot-reload tests when
// GO_WANT_HOT_RELOAD_ACP_HELPER=1.
func TestHelperHotReloadACP(t *testing.T) {
	if os.Getenv("GO_WANT_HOT_RELOAD_ACP_HELPER") != "1" {
		return
	}

	pidFile := strings.TrimSpace(os.Getenv("HOT_RELOAD_ACP_PID_FILE"))
	turnStartedFile := strings.TrimSpace(os.Getenv("HOT_RELOAD_ACP_TURN_STARTED_FILE"))
	detachedEmitFile := strings.TrimSpace(os.Getenv("HOT_RELOAD_ACP_DETACHED_EMIT_FILE"))
	detachedEmittedFile := strings.TrimSpace(os.Getenv("HOT_RELOAD_ACP_DETACHED_EMITTED_FILE"))
	finishTurnFile := strings.TrimSpace(os.Getenv("HOT_RELOAD_ACP_FINISH_TURN_FILE"))

	if pidFile != "" {
		_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o600)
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

	waitForFile := func(path string, maxWait time.Duration) bool {
		if path == "" {
			return true
		}
		deadline := time.Now().Add(maxWait)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(path); err == nil {
				return true
			}
			time.Sleep(10 * time.Millisecond)
		}
		return false
	}

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	sessionCounter := 0

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var env struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal([]byte(line), &env) != nil || env.Method == "" {
			continue
		}

		switch env.Method {
		case "initialize":
			writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(env.ID),
				"result": map[string]any{
					"protocolVersion": 1,
					"agentCapabilities": map[string]any{
						"loadSession": true,
						"promptCapabilities": map[string]any{
							"image":           true,
							"embeddedContext": true,
						},
					},
				},
			})

		case "session/new":
			sessionCounter++
			sid := fmt.Sprintf("acp-hr-sess-%d", sessionCounter)
			writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(env.ID),
				"result": map[string]any{
					"sessionId": sid,
					"configOptions": []map[string]any{
						{
							"id": "model", "name": "Model", "category": "model", "type": "select", "currentValue": "gemini-4-neon",
							"options": []map[string]any{
								{"value": "gemini-4-neon", "name": "Gemini 4 Neon"},
							},
						},
					},
				},
			})

		case "session/resume", "session/load":
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(env.Params, &p)
			writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(env.ID),
				"result": map[string]any{
					"sessionId": p.SessionID,
				},
			})

		case "session/close":
			writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(env.ID),
				"result":  map[string]any{},
			})

		case "session/prompt":
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(env.Params, &p)
			reqID := append(json.RawMessage(nil), env.ID...)
			sid := p.SessionID

			go func() {
				writeJSON(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": sid,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "initial-chunk-"},
						},
					},
				})
				if turnStartedFile != "" {
					_ = os.WriteFile(turnStartedFile, []byte("started"), 0o600)
				}

				if detachedEmitFile != "" && waitForFile(detachedEmitFile, 30*time.Second) {
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sid,
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "detached-delta-1-"},
							},
						},
					})
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sid,
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "detached-delta-2"},
							},
						},
					})
					if detachedEmittedFile != "" {
						_ = os.WriteFile(detachedEmittedFile, []byte("emitted"), 0o600)
					}
				}

				if finishTurnFile != "" {
					waitForFile(finishTurnFile, 30*time.Second)
				}
				writeJSON(map[string]any{
					"jsonrpc": "2.0",
					"id":      reqID,
					"result":  map[string]any{"stopReason": "end_turn"},
				})
			}()
		}
	}
	os.Exit(0)
}

type hotReloadEnv struct {
	baseDir             string
	cfgDir              string
	repoDir             string
	acpBin              string
	pidFile             string
	turnStartedFile     string
	detachedEmitFile    string
	detachedEmittedFile string
	finishTurnFile      string
	cfg                 *config.Config
	guard               *guard.Guard
	brokerSock          string
	brokerLock          string
	botBrokerSock       string
	botBrokerLock       string
	runSock             string
	controlSock         string
	tokenDir            string
	worktreeDir         string
	tasksDB             string
}

func setupHotReloadEnv(t *testing.T) *hotReloadEnv {
	t.Helper()
	// Isolate tests from inherited Hydra Bot runtime environment variables.
	for _, k := range []string{
		"HYDRA_RUNTIME_BROKER_ROLE",
		"HYDRA_RUNTIME_BROKER_SOCK",
		"HYDRA_RUNTIME_BROKER_LOCK",
		"HYDRA_SOCK",
		"ACTRL_SOCK",
	} {
		t.Setenv(k, "")
	}

	// Keep Unix domain socket paths well below macOS's 104-byte sun_path limit.
	baseDir, err := os.MkdirTemp("/tmp", "actrl-hr-*")
	if err != nil {
		baseDir = t.TempDir()
	} else {
		t.Cleanup(func() {
			_ = os.RemoveAll(baseDir)
		})
	}
	if resolved, err := filepath.EvalSymlinks(baseDir); err == nil {
		baseDir = resolved
	}

	cfgDir := filepath.Join(baseDir, "cfg")
	repoDir := filepath.Join(baseDir, "repo")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatalf("MkdirAll cfgDir: %v", err)
	}
	initHotReloadGitRepo(t, repoDir)

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	pidFile := filepath.Join(baseDir, "acp.pid")
	turnStartedFile := filepath.Join(baseDir, "turn.started")
	detachedEmitFile := filepath.Join(baseDir, "detached.emit")
	detachedEmittedFile := filepath.Join(baseDir, "detached.emitted")
	finishTurnFile := filepath.Join(baseDir, "turn.finish")

	acpBin := filepath.Join(baseDir, "fake-acp")
	acpScript := fmt.Sprintf(
		"#!/bin/sh\nGO_WANT_HOT_RELOAD_ACP_HELPER=1 HOT_RELOAD_ACP_PID_FILE=%q HOT_RELOAD_ACP_TURN_STARTED_FILE=%q HOT_RELOAD_ACP_DETACHED_EMIT_FILE=%q HOT_RELOAD_ACP_DETACHED_EMITTED_FILE=%q HOT_RELOAD_ACP_FINISH_TURN_FILE=%q exec %q -test.run=^TestHelperHotReloadACP$ -- \"$@\"\n",
		pidFile, turnStartedFile, detachedEmitFile, detachedEmittedFile, finishTurnFile, exe,
	)
	if err := os.WriteFile(acpBin, []byte(acpScript), 0o700); err != nil {
		t.Fatalf("write fake-acp wrapper: %v", err)
	}

	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	cfg := &config.Config{
		MachineID:      "m-hr-e2e",
		MachineName:    "hr-e2e-host",
		HubURL:         "https://hub.example.test",
		Mode:           config.ModeControl,
		OwnerPubKey:    base64.StdEncoding.EncodeToString(pub),
		AllowedRoots:   []string{repoDir, cfgDir},
		EnabledCLIs:    []string{"agy"},
		CLIPolicies: map[string]config.CLIPolicy{
			"agy": {
				DefaultPermission: "default",
				AllowFullAccess:   true,
				BinaryPath:        acpBin,
			},
		},
	}
	if err := config.Save(filepath.Join(cfgDir, "config.yaml"), cfg); err != nil {
		t.Fatalf("config.Save: %v", err)
	}

	g, err := guard.New(cfg, filepath.Join(cfgDir, "audit.jsonl"))
	if err != nil {
		t.Fatalf("guard.New: %v", err)
	}

	return &hotReloadEnv{
		baseDir:             baseDir,
		cfgDir:              cfgDir,
		repoDir:             repoDir,
		acpBin:              acpBin,
		pidFile:             pidFile,
		turnStartedFile:     turnStartedFile,
		detachedEmitFile:    detachedEmitFile,
		detachedEmittedFile: detachedEmittedFile,
		finishTurnFile:      finishTurnFile,
		cfg:                 cfg,
		guard:               g,
		brokerSock:          broker.DefaultSocketPath(cfgDir),
		brokerLock:          broker.DefaultLockPath(cfgDir),
		botBrokerSock:       broker.DefaultBotSocketPath(cfgDir),
		botBrokerLock:       broker.DefaultBotLockPath(cfgDir),
		runSock:             filepath.Join(cfgDir, "run", "run.sock"),
		controlSock:         filepath.Join(cfgDir, "run", "control.sock"),
		tokenDir:            filepath.Join(cfgDir, "run", "tokens"),
		worktreeDir:         filepath.Join(cfgDir, "worktrees"),
		tasksDB:             filepath.Join(cfgDir, "tasks.db"),
	}
}

func initHotReloadGitRepo(t *testing.T, repoDir string) {
	t.Helper()
	if err := os.MkdirAll(repoDir, 0o700); err != nil {
		t.Fatalf("MkdirAll repoDir: %v", err)
	}

	runGit := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test Bot",
			"GIT_AUTHOR_EMAIL=bot@example.test",
			"GIT_COMMITTER_NAME=Test Bot",
			"GIT_COMMITTER_EMAIL=bot@example.test",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}

	runGit("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# Hot Reload Test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "initial commit")

	taskTypesYAML := `version: 1
types:
  work.item:
    description: Scoped work item with resource lock
    fields:
      slot:
        type: string
        required: true
`
	botYAML := `id: worker-bot
name: Worker Bot
accepts:
  - work.item
emits:
  - finish
runtime:
  cli: agy
  timeout_sec: 300
workspace:
  mode: worktree
permissions:
  cli_permission: workspace-write
  actions:
    emit_tasks: true
    notify_owner: true
  approval:
    on_start: false
    on_complete: false
budget:
  max_concurrency: 1
  max_retries: 2
  retry_strategy: resume
  locks:
    - key: "slot:{{fields.slot}}"
      limit: 1
`
	botDir := filepath.Join(repoDir, ".actrl", "bots", "worker-bot")
	if err := os.MkdirAll(botDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".actrl", "task-types.yaml"), []byte(taskTypesYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(botDir, "bot.yaml"), []byte(botYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(botDir, "SOUL.md"), []byte("Complete the task cleanly."), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (e *hotReloadEnv) startBroker(t *testing.T) (context.CancelFunc, <-chan error) {
	t.Helper()
	srv, err := broker.NewServer(broker.Options{
		ConfigDir:      e.cfgDir,
		SocketPath:     e.brokerSock,
		LockPath:       e.brokerLock,
		IdleExitTTL:    time.Minute,
		OrphanEvictTTL: time.Minute,
	})
	if err != nil {
		t.Fatalf("broker.NewServer (human): %v", err)
	}
	botSrv, err := broker.NewServer(broker.Options{
		ConfigDir:      e.cfgDir,
		SocketPath:     e.botBrokerSock,
		LockPath:       e.botBrokerLock,
		IdleExitTTL:    time.Minute,
		OrphanEvictTTL: time.Minute,
	})
	if err != nil {
		t.Fatalf("broker.NewServer (bot): %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	doneCh := make(chan error, 1)
	botDoneCh := make(chan error, 1)
	go func() {
		doneCh <- srv.Serve(ctx)
	}()
	go func() {
		botDoneCh <- botSrv.Serve(ctx)
	}()

	waitCondition(t, 5*time.Second, "human and bot broker sockets ready", func() bool {
		_, err1 := os.Stat(e.brokerSock)
		_, err2 := os.Stat(e.botBrokerSock)
		return err1 == nil && err2 == nil
	})
	t.Cleanup(func() {
		cancel()
		select {
		case <-doneCh:
		case <-time.After(5 * time.Second):
		}
		select {
		case <-botDoneCh:
		case <-time.After(5 * time.Second):
		}
	})
	return cancel, doneCh
}

func (e *hotReloadEnv) newRuntimeManager(cb runtime.ManagerCallbacks) *runtime.Manager {
	drv := runtime.NewACPDriver(runtime.ACPDriverOptions{
		AgentType:      "agy",
		DefaultBinary:  e.acpBin,
		InitTimeout:    15 * time.Second,
		RequestTimeout: 15 * time.Second,
	})
	rtMgr := runtime.NewManager(e.cfg, nil, []runtime.Driver{drv}, cb)
	rtMgr.SetBrokerConfig(broker.SpawnOptions{
		ConfigDir:  e.cfgDir,
		SocketPath: e.brokerSock,
		LockPath:   e.brokerLock,
	})
	return rtMgr
}

func (e *hotReloadEnv) newTaskHubManager(st *taskhub.Store, rtMgr *runtime.Manager) *taskhub.Manager {
	return taskhub.NewManager(e.cfg, e.guard, st, rtMgr, taskhub.ManagerOptions{
		GlobalDir:           e.cfgDir,
		WorktreeDir:         e.worktreeDir,
		SockPath:            e.controlSock,
		RunSockPath:         e.runSock,
		TokenDir:            e.tokenDir,
		SchedTick:           25 * time.Millisecond,
		SessionDrainTimeout: 5 * time.Second,
	})
}

func waitCondition(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func readPIDFile(t *testing.T, path string) int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read pid file %s: %v", path, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid pid in %s: %q (%v)", path, string(raw), err)
	}
	return pid
}

func processAlive(pid int) bool {
	return pid > 0 && syscall.Kill(pid, 0) == nil
}

// postRunCompleteWithRetry mirrors cmd/actrl's transient Unix socket dial-retry
// logic against run.sock (`POST /v1/run/complete`) across an agent-server restart window.
func postRunCompleteWithRetry(
	ctx context.Context,
	sockPath, token, summary string,
	deliverables map[string]string,
	dialRetries *atomic.Int32,
) (int, []byte, error) {
	isTransient := func(err error) bool {
		return errors.Is(err, os.ErrNotExist) ||
			errors.Is(err, syscall.ENOENT) ||
			errors.Is(err, syscall.ECONNREFUSED) ||
			errors.Is(err, syscall.EAGAIN)
	}

	var dialer net.Dialer
	hc := &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			DialContext: func(dCtx context.Context, _, _ string) (net.Conn, error) {
				backoff := 25 * time.Millisecond
				for {
					conn, err := dialer.DialContext(dCtx, "unix", sockPath)
					if err == nil {
						return conn, nil
					}
					if dCtx.Err() != nil || !isTransient(err) {
						return nil, err
					}
					if dialRetries != nil {
						dialRetries.Add(1)
					}
					timer := time.NewTimer(backoff)
					select {
					case <-dCtx.Done():
						timer.Stop()
						return nil, dCtx.Err()
					case <-timer.C:
					}
					if backoff < 100*time.Millisecond {
						backoff += 25 * time.Millisecond
					}
				}
			},
		},
	}

	payload, err := json.Marshal(map[string]any{
		"summary":      summary,
		"deliverables": deliverables,
	})
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/v1/run/complete", bytes.NewReader(payload))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := hc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	return resp.StatusCode, raw, err
}

func TestHotReloadRestartSurvivalE2E(t *testing.T) {
	env := setupHotReloadEnv(t)
	env.startBroker(t)

	// --- Instance #1 ---
	st1, err := taskhub.OpenStore(env.tasksDB)
	if err != nil {
		t.Fatalf("OpenStore #1: %v", err)
	}
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()

	rtMgr1 := env.newRuntimeManager(runtime.ManagerCallbacks{})
	thMgr1 := env.newTaskHubManager(st1, rtMgr1)
	runUdsSrv1 := taskhub.NewRunUDSServer(env.runSock, thMgr1)

	// Follow exact runServe startup order on Instance #1.
	if err := rtMgr1.AttachExisting(ctx1); err != nil {
		t.Fatalf("Instance #1 AttachExisting: %v", err)
	}
	rtMgr1.Start(ctx1)
	if _, err := thMgr1.TrustBot(ctx1, protocol.TrustBotRequest{ScopeRoot: env.repoDir, BotID: "worker-bot"}, "owner"); err != nil {
		t.Fatalf("TrustBot: %v", err)
	}
	thMgr1.Start(ctx1)
	rtMgr1.ReplayBuffered(ctx1)
	if err := runUdsSrv1.Start(ctx1); err != nil {
		t.Fatalf("runUdsSrv1.Start: %v", err)
	}

	// Enqueue Bot task with a scoped resource lock.
	task, err := thMgr1.CreateTask(ctx1, protocol.CreateTaskRequest{
		Type:        "work.item",
		Title:       "Survive hot reload E2E",
		ProjectRoot: env.repoDir,
		Fields:      map[string]any{"slot": "alpha"},
	}, "owner")
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	// Wait until fake ACP entered session/prompt and tasks.db recorded running + checkpoint + lock.
	waitCondition(t, 10*time.Second, "fake ACP session/prompt started", func() bool {
		_, err := os.Stat(env.turnStartedFile)
		return err == nil
	})

	var run1 taskhub.TaskRun
	waitCondition(t, 10*time.Second, "tasks.db running with checkpoint and lock", func() bool {
		gotTask, err := st1.GetTask(ctx1, task.ID)
		if err != nil || gotTask == nil || gotTask.Status != taskhub.TaskStatusRunning {
			return false
		}
		runs, err := st1.ListRuns(ctx1, task.ID)
		if err != nil || len(runs) == 0 {
			return false
		}
		r := runs[len(runs)-1]
		if r.SessionID == "" || r.CheckpointJSON == "" {
			return false
		}
		locks, err := st1.ActiveLockCounts(ctx1, env.repoDir)
		if err != nil || locks["slot:alpha"] != 1 {
			return false
		}
		run1 = r
		return true
	})

	pidBefore := readPIDFile(t, env.pidFile)
	if !processAlive(pidBefore) {
		t.Fatalf("fake ACP PID %d is not alive before restart", pidBefore)
	}

	tokPath := filepath.Join(env.tokenDir, run1.ID+".tok")
	rawTok, err := os.ReadFile(tokPath)
	if err != nil {
		t.Fatalf("read run token file %s: %v", tokPath, err)
	}
	runToken := strings.TrimSpace(string(rawTok))
	if runToken == "" {
		t.Fatalf("run token file %s is empty", tokPath)
	}

	// --- Simulate graceful hot-restart shutdown of Instance #1 ---
	cancel1()
	_ = runUdsSrv1.Close()
	thMgr1.DetachShutdown()
	rtMgr1.Detach()
	_ = st1.Close()

	// Verify detached survival invariants while Instance #1 is down.
	if !processAlive(pidBefore) {
		t.Fatalf("fake ACP PID %d died during Instance #1 Detach", pidBefore)
	}
	if _, err := os.Stat(tokPath); err != nil {
		t.Fatalf("run token file %s missing after DetachShutdown: %v", tokPath, err)
	}

	// --- While Instance #1 is down: launch retrying actrl complete + emit detached deltas ---
	var dialRetries atomic.Int32
	type completeOutcome struct {
		status int
		body   []byte
		err    error
	}
	completeCh := make(chan completeOutcome, 1)
	completeCtx, completeCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer completeCancel()
	go func() {
		status, body, err := postRunCompleteWithRetry(
			completeCtx,
			env.runSock,
			runToken,
			"Completed cleanly across agent-server hot reload",
			map[string]string{"result": "ok"},
			&dialRetries,
		)
		completeCh <- completeOutcome{status: status, body: body, err: err}
	}()

	// Trigger fake ACP to emit streaming deltas while completely detached from agent-server.
	if err := os.WriteFile(env.detachedEmitFile, []byte("go"), 0o600); err != nil {
		t.Fatalf("write detachedEmitFile: %v", err)
	}
	waitCondition(t, 5*time.Second, "fake ACP emitted detached deltas", func() bool {
		_, err := os.Stat(env.detachedEmittedFile)
		return err == nil
	})
	// Confirm the broker has actually buffered the detached frames AND the retrying actrl
	// goroutine hit at least one transient dial failure while run.sock is down.
	waitCondition(t, 5*time.Second, "broker buffered detached deltas and actrl retrying", func() bool {
		if dialRetries.Load() < 1 {
			return false
		}
		st, err := broker.QueryStatus(context.Background(), env.botBrokerSock)
		if err != nil || len(st.Procs) != 1 {
			return false
		}
		return st.Procs[0].BufferedFrames >= 2
	})

	// --- Instance #2: exact runServe startup sequence ---
	st2, err := taskhub.OpenStore(env.tasksDB)
	if err != nil {
		t.Fatalf("OpenStore #2: %v", err)
	}
	defer st2.Close()

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()

	var (
		liveMu      sync.Mutex
		liveContent string
		turnDoneCh  = make(chan error, 4)
	)
	rtMgr2 := env.newRuntimeManager(runtime.ManagerCallbacks{
		OnLiveUpdate: func(_ context.Context, ev protocol.SessionLiveUpdateEvent) {
			if ev.SessionID == run1.SessionID && ev.StreamingMarkdown != "" {
				liveMu.Lock()
				liveContent = ev.StreamingMarkdown
				liveMu.Unlock()
			}
		},
		OnTurnFinished: func(_ context.Context, agentType, sessionID string, turnErr error) {
			if agentType == "agy" && sessionID == run1.SessionID {
				select {
				case turnDoneCh <- turnErr:
				default:
				}
			}
		},
	})
	thMgr2 := env.newTaskHubManager(st2, rtMgr2)
	runUdsSrv2 := taskhub.NewRunUDSServer(env.runSock, thMgr2)
	defer func() {
		cancel2()
		_ = runUdsSrv2.Close()
		thMgr2.Shutdown()
		rtMgr2.Shutdown(context.Background())
	}()

	// Exact runServe order: AttachExisting -> rtMgr.Start -> thMgr.Start -> ReplayBuffered -> runUdsSrv.Start
	if err := rtMgr2.AttachExisting(ctx2); err != nil {
		t.Fatalf("Instance #2 AttachExisting: %v", err)
	}
	rtMgr2.Start(ctx2)
	thMgr2.Start(ctx2)
	rtMgr2.ReplayBuffered(ctx2)
	if err := runUdsSrv2.Start(ctx2); err != nil {
		t.Fatalf("runUdsSrv2.Start: %v", err)
	}

	// Verify retrying actrl task complete succeeded against Instance #2.
	select {
	case res := <-completeCh:
		if res.err != nil {
			t.Fatalf("retrying POST /v1/run/complete failed: %v", res.err)
		}
		if res.status != http.StatusOK {
			t.Fatalf("expected HTTP 200 from /v1/run/complete, got %d: %s", res.status, string(res.body))
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for retrying POST /v1/run/complete")
	}

	// Verify detached streaming deltas were replayed to Instance #2.
	waitCondition(t, 5*time.Second, "replayed detached streaming deltas on Instance #2", func() bool {
		liveMu.Lock()
		got := liveContent
		liveMu.Unlock()
		return strings.Contains(got, "detached-delta-1-") && strings.Contains(got, "detached-delta-2")
	})

	// Verify fake ACP PID never changed across the restart (and ran on dedicated Bot Broker, not human broker).
	stBroker, err := broker.QueryStatus(ctx2, env.botBrokerSock)
	if err != nil {
		t.Fatalf("broker.QueryStatus(bot) after Instance #2 attach: %v", err)
	}
	if len(stBroker.Procs) != 1 || stBroker.Procs[0].PID != pidBefore {
		t.Fatalf("expected unchanged fake ACP PID %d in bot broker status, got %+v", pidBefore, stBroker.Procs)
	}
	if humanSt, hErr := broker.QueryStatus(ctx2, env.brokerSock); hErr == nil && len(humanSt.Procs) != 0 {
		t.Fatalf("expected 0 procs on human broker for Bot run, got %+v", humanSt.Procs)
	}
	if pidNow := readPIDFile(t, env.pidFile); pidNow != pidBefore {
		t.Fatalf("fake ACP PID file changed: before=%d now=%d", pidBefore, pidNow)
	}

	// Release fake ACP turn and verify Instance #2 receives OnTurnFinished.
	if err := os.WriteFile(env.finishTurnFile, []byte("done"), 0o600); err != nil {
		t.Fatalf("write finishTurnFile: %v", err)
	}
	select {
	case turnErr := <-turnDoneCh:
		if turnErr != nil {
			t.Fatalf("Instance #2 OnTurnFinished reported error: %v", turnErr)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for Instance #2 OnTurnFinished")
	}

	// Verify tasks.db state: completed on attempt 1 with zero false RecoverInterruptedRuns retries and released locks.
	gotTask, err := st2.GetTask(ctx2, task.ID)
	if err != nil || gotTask == nil {
		t.Fatalf("GetTask after completion: %v", err)
	}
	if gotTask.Status != taskhub.TaskStatusCompleted {
		t.Fatalf("expected task status %q, got %q", taskhub.TaskStatusCompleted, gotTask.Status)
	}
	if gotTask.ResultSummary != "Completed cleanly across agent-server hot reload" {
		t.Fatalf("unexpected task summary: %q", gotTask.ResultSummary)
	}

	runs, err := st2.ListRuns(ctx2, task.ID)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if len(runs) != 1 {
		t.Fatalf("expected exactly 1 run (zero false retries), got %d: %+v", len(runs), runs)
	}
	if runs[0].Attempt != 1 || runs[0].Status != taskhub.RunStatusCompleted {
		t.Fatalf("expected attempt=1 status=completed, got attempt=%d status=%q", runs[0].Attempt, runs[0].Status)
	}

	locksAfter, err := st2.ActiveLockCounts(ctx2, env.repoDir)
	if err != nil {
		t.Fatalf("ActiveLockCounts: %v", err)
	}
	if len(locksAfter) != 0 {
		t.Fatalf("expected all resource locks released after completion, got %+v", locksAfter)
	}
}

func TestRuntimeCLISubcommands(t *testing.T) {
	env := setupHotReloadEnv(t)

	// 1. Not running: status & kill-all exit cleanly (nil error).
	var buf bytes.Buffer
	if err := execRuntimeStatus(context.Background(), []string{"--config-dir", env.cfgDir}, &buf); err != nil {
		t.Fatalf("execRuntimeStatus (not running): %v", err)
	}
	if !strings.Contains(buf.String(), "runtime-broker: not running") {
		t.Fatalf("unexpected not-running status output: %q", buf.String())
	}

	buf.Reset()
	if err := execRuntimeStatus(context.Background(), []string{"--config-dir", env.cfgDir, "--json"}, &buf); err != nil {
		t.Fatalf("execRuntimeStatus --json (not running): %v", err)
	}
	var notRunningJSON map[string]any
	if err := json.Unmarshal(buf.Bytes(), &notRunningJSON); err != nil || notRunningJSON["running"] != false {
		t.Fatalf("unexpected not-running --json output: %q (err=%v)", buf.String(), err)
	}

	buf.Reset()
	if err := execRuntimeKillAll(context.Background(), []string{"--config-dir", env.cfgDir}, &buf); err != nil {
		t.Fatalf("execRuntimeKillAll (not running): %v", err)
	}
	if !strings.Contains(buf.String(), "runtime-broker: not running") {
		t.Fatalf("unexpected not-running kill-all output: %q", buf.String())
	}

	// 2. Start broker via execRuntimeBroker.
	brokerCtx, brokerCancel := context.WithCancel(context.Background())
	brokerDone := make(chan struct{})
	var brokerErr error
	go func() {
		defer close(brokerDone)
		brokerErr = execRuntimeBroker(brokerCtx, []string{"--config-dir", env.cfgDir})
	}()
	t.Cleanup(func() {
		brokerCancel()
		select {
		case <-brokerDone:
		case <-time.After(5 * time.Second):
		}
	})
	waitCondition(t, 5*time.Second, "runtime-broker socket created", func() bool {
		_, err := os.Stat(env.brokerSock)
		return err == nil
	})

	// 3. Attach runtime.Manager and start an active fake ACP turn.
	rtMgr := env.newRuntimeManager(runtime.ManagerCallbacks{})
	defer rtMgr.Detach()

	sid, _, rpcErr := rtMgr.CreateSession(
		context.Background(),
		"agy",
		env.repoDir,
		runtime.PromptInput{Text: "hello"},
		runtime.ConfigPatch{},
	)
	if rpcErr != nil {
		t.Fatalf("CreateSession: %v", rpcErr)
	}
	waitCondition(t, 10*time.Second, "fake ACP active turn started", func() bool {
		_, err := os.Stat(env.turnStartedFile)
		return err == nil
	})
	childPID := readPIDFile(t, env.pidFile)

	// 4. runtime status (text & --json) shows live proc and does NOT disconnect rtMgr.
	buf.Reset()
	if err := execRuntimeStatus(context.Background(), []string{"--config-dir", env.cfgDir}, &buf); err != nil {
		t.Fatalf("execRuntimeStatus (running): %v", err)
	}
	textOut := buf.String()
	for _, want := range []string{"runtime-broker: running", "PROC_ID", "agy:", strconv.Itoa(childPID)} {
		if !strings.Contains(textOut, want) {
			t.Fatalf("expected %q in runtime status output:\n%s", want, textOut)
		}
	}

	buf.Reset()
	if err := execRuntimeStatus(context.Background(), []string{"--config-dir", env.cfgDir, "--json"}, &buf); err != nil {
		t.Fatalf("execRuntimeStatus --json (running): %v", err)
	}
	var statusObj broker.BrokerStatus
	if err := json.Unmarshal(buf.Bytes(), &statusObj); err != nil {
		t.Fatalf("unmarshal runtime status --json: %v\n%s", err, buf.String())
	}
	if len(statusObj.Procs) != 1 || statusObj.Procs[0].PID != childPID || len(statusObj.Procs[0].Sessions) != 1 {
		t.Fatalf("unexpected BrokerStatus JSON: %+v", statusObj)
	}
	if countActiveTurns(statusObj.Procs[0].Sessions) != 1 {
		t.Fatalf("expected 1 active turn in BrokerStatus, got %d", countActiveTurns(statusObj.Procs[0].Sessions))
	}
	if !rtMgr.HasLiveSession("agy", sid) {
		t.Fatalf("runtime status unexpectedly displaced active runtime.Manager session %s", sid)
	}

	// 5. runtime kill-all kills managed CLI proc AND stops the broker.
	buf.Reset()
	if err := execRuntimeKillAll(context.Background(), []string{"--config-dir", env.cfgDir}, &buf); err != nil {
		t.Fatalf("execRuntimeKillAll (running): %v", err)
	}
	select {
	case <-brokerDone:
		if brokerErr != nil {
			t.Fatalf("execRuntimeBroker returned error after kill-all: %v", brokerErr)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for runtime-broker to exit after kill-all")
	}
	waitCondition(t, 5*time.Second, "fake ACP child terminated after kill-all", func() bool {
		return !processAlive(childPID)
	})
}

func TestModeReadOnlyShutdownKillsManagedProcs(t *testing.T) {
	env := setupHotReloadEnv(t)
	env.startBroker(t)

	st, err := taskhub.OpenStore(env.tasksDB)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rtMgr := env.newRuntimeManager(runtime.ManagerCallbacks{})
	thMgr := env.newTaskHubManager(st, rtMgr)

	if err := rtMgr.AttachExisting(ctx); err != nil {
		t.Fatalf("AttachExisting: %v", err)
	}
	rtMgr.Start(ctx)
	if _, err := thMgr.TrustBot(ctx, protocol.TrustBotRequest{ScopeRoot: env.repoDir, BotID: "worker-bot"}, "owner"); err != nil {
		t.Fatalf("TrustBot: %v", err)
	}
	thMgr.Start(ctx)
	rtMgr.ReplayBuffered(ctx)

	if _, err := thMgr.CreateTask(ctx, protocol.CreateTaskRequest{
		Type:        "work.item",
		Title:       "ReadOnly teardown test",
		ProjectRoot: env.repoDir,
		Fields:      map[string]any{"slot": "beta"},
	}, "owner"); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	waitCondition(t, 10*time.Second, "fake ACP session/prompt started", func() bool {
		_, err := os.Stat(env.turnStartedFile)
		return err == nil
	})
	childPID := readPIDFile(t, env.pidFile)
	if !processAlive(childPID) {
		t.Fatalf("expected child PID %d alive", childPID)
	}

	// Switch machine to ModeReadOnly and execute the ModeReadOnly shutdown path from runServe.
	if err := env.guard.SetMode(config.ModeReadOnly); err != nil {
		t.Fatalf("SetMode(ModeReadOnly): %v", err)
	}
	cancel()
	if env.guard.Mode() == config.ModeReadOnly {
		thMgr.Shutdown()
		rtMgr.Shutdown(context.Background())
	} else {
		t.Fatalf("expected ModeReadOnly")
	}

	waitCondition(t, 5*time.Second, "fake ACP child terminated on ModeReadOnly shutdown", func() bool {
		return !processAlive(childPID)
	})
	brokerSt, err := broker.QueryStatus(context.Background(), env.botBrokerSock)
	if err != nil {
		t.Fatalf("QueryStatus after ModeReadOnly shutdown: %v", err)
	}
	if len(brokerSt.Procs) != 0 {
		t.Fatalf("expected 0 broker procs after ModeReadOnly full shutdown, got %+v", brokerSt.Procs)
	}
}
