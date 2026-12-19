package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/accounts"
	"github.com/66Ronghua99/Hydra/internal/agent/adapters"
	"github.com/66Ronghua99/Hydra/internal/agent/adapters/agy"
	"github.com/66Ronghua99/Hydra/internal/agent/adapters/codex"
	"github.com/66Ronghua99/Hydra/internal/agent/adapters/kimi"
	"github.com/66Ronghua99/Hydra/internal/agent/adapters/omp"
	"github.com/66Ronghua99/Hydra/internal/agent/checkpoint"
	"github.com/66Ronghua99/Hydra/internal/agent/client"
	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/coworker"
	"github.com/66Ronghua99/Hydra/internal/agent/files"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime/broker"
	"github.com/66Ronghua99/Hydra/internal/agent/skillsmgr"
	"github.com/66Ronghua99/Hydra/internal/agent/store"
	"github.com/66Ronghua99/Hydra/internal/agent/taskhub"
	"github.com/66Ronghua99/Hydra/internal/agent/tmux"
	"github.com/66Ronghua99/Hydra/internal/agent/watcher"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	"github.com/66Ronghua99/Hydra/internal/updater"
	"github.com/66Ronghua99/Hydra/internal/version"
)

func main() {
	if len(os.Args) < 2 {
		log.Fatalf("usage: agent-server <enroll|serve|mode|bot-trust|skills|runtime-broker|runtime|version> [flags]")
	}
	switch os.Args[1] {
	case "enroll":
		runEnroll(os.Args[2:])
	case "serve":
		runServe(os.Args[2:])
	case "mode":
		runMode(os.Args[2:])
	case "bot-trust":
		runBotTrust(os.Args[2:])
	case "skills":
		runSkills(os.Args[2:])
	case "runtime-broker":
		runRuntimeBroker(os.Args[2:])
	case "runtime":
		runRuntime(os.Args[2:])
	case "version", "--version", "-version":
		fmt.Println(version.Current().String())
	default:
		log.Fatalf("unknown subcommand %q (expected enroll, serve, mode, bot-trust, skills, runtime-broker, runtime, or version)", os.Args[1])
	}
}

func runSkills(args []string) {
	if len(args) < 1 {
		log.Fatalf("usage: agent-server skills <status|sync|uninstall> [--dir <config-dir>] [--agents agy,codex,omp,kimi-code]")
	}
	sub := args[0]
	fs := flag.NewFlagSet("skills "+sub, flag.ExitOnError)
	dir := fs.String("dir", config.DefaultConfigDir(), "Hydra agent data directory")
	agentsFlag := fs.String("agents", "", "Comma-separated target agents (agy,codex,omp,kimi-code)")
	_ = fs.Parse(args[1:])

	cfgPath := filepath.Join(*dir, "config.yaml")
	cfg, cfgErr := config.Load(cfgPath)
	if cfgErr != nil {
		fmt.Fprintf(os.Stderr, "warning: could not load %s (%v); defaulting to all known agents when --agents is omitted\n", cfgPath, cfgErr)
	}
	sm := skillsmgr.NewManager(cfg, skillsmgr.Options{
		ManagedDir: filepath.Join(*dir, "skills"),
	})
	var agents []string
	if strings.TrimSpace(*agentsFlag) != "" {
		for _, a := range strings.Split(*agentsFlag, ",") {
			if t := strings.TrimSpace(a); t != "" {
				agents = append(agents, t)
			}
		}
	}

	var (
		st  *protocol.MachineSkillsStatusResponse
		err error
	)
	switch sub {
	case "status":
		st, err = sm.Status()
	case "sync":
		st, err = sm.Sync(agents)
	case "uninstall":
		st, err = sm.Uninstall(agents)
	default:
		log.Fatalf("unknown skills subcommand %q (expected status, sync, or uninstall)", sub)
	}
	if err != nil {
		log.Fatalf("skills %s failed: %v", sub, err)
	}
	shortHash := st.BundleHash
	if len(shortHash) > 12 {
		shortHash = shortHash[:12]
	}
	fmt.Printf("Managed dir: %s (bundle=%s, needs_update=%v)\n", st.ManagedDir, shortHash, st.NeedsUpdate)
	if st.ActrlCLIAvailable {
		fmt.Printf("hydra CLI: %s\n", st.ActrlCLIPath)
	} else {
		fmt.Printf("hydra CLI: NOT FOUND in PATH\n")
	}
	for _, tg := range st.Targets {
		note := ""
		if tg.IsSymlinkDir {
			note = fmt.Sprintf(" -> %s", tg.ResolvedDir)
		}
		fmt.Printf("  %-10s enabled=%-5v status=%-13s dir=%s%s\n", tg.Agent, tg.Enabled, tg.Status, tg.SkillsDir, note)
	}
	for _, c := range st.Conflicts {
		fmt.Printf("  CONFLICT: %s\n", c)
	}
}

func runBotTrust(args []string) {
	fs := flag.NewFlagSet("bot-trust", flag.ExitOnError)
	dir := fs.String("dir", config.DefaultConfigDir(), "Hydra agent data directory")
	botID := fs.String("bot", "", "Bot ID to trust and activate")
	project := fs.String("project", "", "Project path (empty for Global scope)")
	_ = fs.Parse(args)
	if strings.TrimSpace(*botID) == "" {
		log.Fatalf("--bot is required")
	}
	cfg, err := config.Load(filepath.Join(*dir, "config.yaml"))
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	g, err := guard.New(cfg, filepath.Join(*dir, "audit.jsonl"))
	if err != nil {
		log.Fatalf("init control guard: %v", err)
	}
	st, err := taskhub.OpenStore(filepath.Join(*dir, "tasks.db"))
	if err != nil {
		log.Fatalf("open tasks db: %v", err)
	}
	defer st.Close()
	th := taskhub.NewManager(cfg, g, st, nil, taskhub.ManagerOptions{GlobalDir: *dir})
	summary, err := th.TrustBot(context.Background(), protocol.TrustBotRequest{
		ScopeRoot: strings.TrimSpace(*project),
		BotID:     strings.TrimSpace(*botID),
	}, "local-owner-cli")
	if err != nil {
		log.Fatalf("trust bot: %v", err)
	}
	fmt.Printf("Trusted bot %q (scope=%q, hash=%s)\n", summary.ID, summary.ScopeRoot, summary.ConfigHash[:12])
}

func runEnroll(args []string) {
	fs := flag.NewFlagSet("enroll", flag.ExitOnError)
	hubURL := fs.String("hub", "", "Hub base URL")
	token := fs.String("token", "", "One-time pairing token")
	ownerFP := fs.String("owner-pubkey", "", "Pinned owner public key fingerprint")
	name := fs.String("name", "", "Machine display name")
	roots := fs.String("allowed-roots", "", "Comma-separated allowed project roots")
	dir := fs.String("config-dir", config.DefaultConfigDir(), "Config directory")
	if err := fs.Parse(args); err != nil {
		log.Fatalf("parse flags: %v", err)
	}

	var allowedRoots []string
	if *roots != "" {
		for _, r := range strings.Split(*roots, ",") {
			if t := strings.TrimSpace(r); t != "" {
				allowedRoots = append(allowedRoots, t)
			}
		}
	}
	cfg, err := config.Enroll(context.Background(), config.EnrollOptions{
		HubURL:                   *hubURL,
		Token:                    *token,
		ExpectedOwnerFingerprint: *ownerFP,
		MachineName:              *name,
		AllowedRoots:             allowedRoots,
		ConfigDir:                *dir,
	})
	if err != nil {
		log.Fatalf("enroll failed: %v", err)
	}
	fmt.Printf("Enrolled successfully as machine_id=%s (%s)\nAllowed roots: %v\nConfig saved to %s\n", cfg.MachineID, cfg.MachineName, cfg.AllowedRoots, filepath.Join(*dir, "config.yaml"))
	if cfg.HasUnrestrictedRoot() {
		fmt.Fprintf(os.Stderr, "WARNING: allowed_roots includes unrestricted filesystem root (%v); restrict allowed_roots to explicit workspace directories\n", cfg.AllowedRoots)
	}
}

func runMode(args []string) {
	fs := flag.NewFlagSet("mode", flag.ExitOnError)
	dir := fs.String("config-dir", config.DefaultConfigDir(), "Config directory")
	if err := fs.Parse(args); err != nil {
		log.Fatalf("parse flags: %v", err)
	}
	if fs.NArg() != 1 {
		log.Fatalf("usage: agent-server mode [--config-dir <dir>] <control|readonly>")
	}
	mode := fs.Arg(0)
	if mode != config.ModeControl && mode != config.ModeReadOnly {
		log.Fatalf("invalid mode %q (must be control or readonly)", mode)
	}
	cfgPath := filepath.Join(*dir, "config.yaml")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	cfg.Mode = mode
	if err := config.Save(cfgPath, cfg); err != nil {
		log.Fatalf("save config: %v", err)
	}
	fmt.Printf("Machine mode updated to %s (restart agent-server or send signed RPC for live toggle)\n", mode)
}

func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	dir := fs.String("config-dir", config.DefaultConfigDir(), "Config directory")
	updateMode := fs.String("update-mode", "", "Update network acceleration mode (direct|proxy|mirror; env HYDRA_UPDATE_MODE)")
	updateProxy := fs.String("update-proxy", "", "Proxy URL for updates (http|https|socks5|socks5h; env HYDRA_UPDATE_PROXY)")
	updateMirror := fs.String("update-mirror", "", "HTTPS mirror base URL for GitHub releases (env HYDRA_UPDATE_MIRROR)")
	noProxy := fs.String("no-proxy", "", "Comma-separated NO_PROXY hosts (env HYDRA_NO_PROXY)")
	if err := fs.Parse(args); err != nil {
		log.Fatalf("parse flags: %v", err)
	}

	cfgPath := filepath.Join(*dir, "config.yaml")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	if cfg.HasUnrestrictedRoot() {
		log.Printf("WARNING: machine %s (%s) is running with an unrestricted filesystem root in allowed_roots (%v); update %s to explicit workspace roots", cfg.MachineID, cfg.MachineName, cfg.AllowedRoots, cfgPath)
	} else if len(cfg.AllowedRoots) == 0 {
		log.Printf("WARNING: machine %s (%s) has empty allowed_roots in %s; workspace and file access will fail closed until allowed_roots is configured", cfg.MachineID, cfg.MachineName, cfgPath)
	}
	var cliNetOverride *updater.NetworkConfig
	if strings.TrimSpace(*updateMode) != "" ||
		strings.TrimSpace(*updateProxy) != "" ||
		strings.TrimSpace(*updateMirror) != "" ||
		strings.TrimSpace(*noProxy) != "" {
		cliNetOverride = &updater.NetworkConfig{
			Mode:      updater.NetworkMode(*updateMode),
			ProxyURL:  *updateProxy,
			MirrorURL: *updateMirror,
			NoProxy:   *noProxy,
		}
		effMode := updater.NetworkMode(strings.TrimSpace(string(cliNetOverride.Mode)))
		if effMode == updater.NetworkModeProxy && strings.TrimSpace(cliNetOverride.ProxyURL) == "" {
			cliNetOverride.ProxyURL = getenvFallback("HYDRA_UPDATE_PROXY", "ACTRLS_UPDATE_PROXY")
		}
		if effMode == updater.NetworkModeMirror && strings.TrimSpace(cliNetOverride.MirrorURL) == "" {
			cliNetOverride.MirrorURL = getenvFallback("HYDRA_UPDATE_MIRROR", "ACTRLS_UPDATE_MIRROR")
		}
		if strings.TrimSpace(cliNetOverride.NoProxy) == "" {
			cliNetOverride.NoProxy = getenvFallback("HYDRA_NO_PROXY", "ACTRLS_NO_PROXY")
		}
	}
	effectiveNetCfg, netSource := cfg.EffectiveNetworkConfig(cliNetOverride)
	if err := updater.ValidateNetworkConfig(effectiveNetCfg, false); err != nil {
		log.Fatalf("invalid network config (%s): %v", netSource, err)
	}
	_, priv, err := config.LoadMachineKey(filepath.Join(*dir, "machine.key"))
	if err != nil {
		log.Fatalf("load machine key: %v", err)
	}
	g, err := guard.New(cfg, filepath.Join(*dir, "audit.jsonl"))
	if err != nil {
		log.Fatalf("init guard: %v", err)
	}
	var cfgMu sync.Mutex
	persistedCfg := *cfg
	g.SetOnModeChange(func(mode string) error {
		cfgMu.Lock()
		defer cfgMu.Unlock()
		next := persistedCfg
		next.Mode = mode
		if err := config.Save(cfgPath, &next); err != nil {
			return err
		}
		persistedCfg = next
		return nil
	})
	upd := updater.New(updater.Options{
		Role:          updater.RoleAgent,
		Repo:          cfg.UpdateRepo,
		ServiceLabel:  cfg.ServiceLabel,
		ServiceName:   cfg.ServiceName,
		LogPath:       filepath.Join(*dir, "logs", "self-update.log"),
		NetworkConfig: effectiveNetCfg,
	})
	netMgr := client.NewMachineNetworkManager(
		cfg.HubURL,
		effectiveNetCfg,
		netSource,
		func(nextNet updater.NetworkConfig) error {
			cfgMu.Lock()
			defer cfgMu.Unlock()
			next := persistedCfg
			next.Network = nextNet
			if err := config.Save(cfgPath, &next); err != nil {
				return err
			}
			persistedCfg = next
			return nil
		},
		upd.SetNetworkConfig,
	)
	st, err := store.Open(filepath.Join(*dir, "state.db"))
	if err != nil {
		log.Fatalf("open state db: %v", err)
	}
	defer st.Close()

	tb := tmux.NewBridge()
	fileSvc := files.NewService(g, cfg.SecretDenyGlobs)
	tc := client.NewTunnelClient(cfg, priv, g, st, tb, fileSvc, nil)

	adapterList := []adapters.AgentAdapter{
		codex.New(getenvFallback("HYDRA_CODEX_SESSIONS_DIR", "ACTRLS_CODEX_SESSIONS_DIR"), ""),
		omp.New(getenvFallback("HYDRA_OMP_SESSIONS_DIR", "ACTRLS_OMP_SESSIONS_DIR"), ""),
		kimi.New(getenvFallback("HYDRA_KIMI_DIR", "ACTRLS_KIMI_DIR"), ""),
		agy.New(getenvFallback("HYDRA_AGY_BRAIN_DIR", "ACTRLS_AGY_BRAIN_DIR"), "").WithOrcaSessionsRoot(getenvFallback("HYDRA_ORCA_AGY_SESSIONS_DIR", "ACTRLS_ORCA_AGY_SESSIONS_DIR")),
	}
	mgr := watcher.NewManager(cfg, st, tb, adapterList, tc.EmitEvent)
	mgr.SetAuditFunc(g.RecordAudit)
	mgr.SetPolicyChecker(g)
	mgr.SetFileResolver(fileSvc)
	cpMgr := checkpoint.NewManager(filepath.Join(*dir, "checkpoints"), cfg.EffectiveCheckpoints(), g, cfg.SecretDenyGlobs)
	mgr.SetCheckpoints(cpMgr)

	sockPath := filepath.Join(*dir, "run", "control.sock")
	runSockPath := filepath.Join(*dir, "run", "run.sock")
	driverExtraEnv := []string{"HYDRA_SOCK=" + sockPath, "ACTRL_SOCK=" + sockPath}
	agyExtraEnv := append([]string(nil), driverExtraEnv...)
	if goruntime.GOOS == "linux" {
		agyExtraEnv = append(agyExtraEnv, accounts.AgyLinuxSSHConnectionEnv)
	}
	rtDrivers := []runtime.Driver{
		runtime.NewCodexDriver(runtime.CodexDriverOptions{DefaultBinary: "codex", ExtraEnv: driverExtraEnv, EnvProvider: netMgr.RuntimeProxyEnv}),
		runtime.NewACPDriver(runtime.ACPDriverOptions{AgentType: "agy", DefaultBinary: "agy", ExtraEnv: agyExtraEnv, EnvProvider: netMgr.RuntimeProxyEnv}),
		runtime.NewACPDriver(runtime.ACPDriverOptions{AgentType: "omp", DefaultBinary: "omp", ExtraEnv: driverExtraEnv, EnvProvider: netMgr.RuntimeProxyEnv}),
		runtime.NewACPDriver(runtime.ACPDriverOptions{AgentType: "kimi-code", DefaultBinary: "kimi", ExtraEnv: driverExtraEnv, EnvProvider: netMgr.RuntimeProxyEnv}),
	}
	var rtMgr *runtime.Manager
	rtMgr = runtime.NewManager(cfg, st, rtDrivers, runtime.ManagerCallbacks{
		OnSessionUpdated: func(evCtx context.Context, agentType, sessionID string) {
			mgr.NotifySessionStateChanged(evCtx, agentType, sessionID)
		},
		OnInteractionRequested: func(evCtx context.Context, ev protocol.InteractionRequestedEvent) {
			_ = tc.EmitEvent(evCtx, "session.interaction_requested", ev)
		},
		OnInteractionResolved: func(evCtx context.Context, ev protocol.InteractionResolvedEvent) {
			_ = tc.EmitEvent(evCtx, "session.interaction_resolved", ev)
		},
		OnLiveUpdate: func(evCtx context.Context, ev protocol.SessionLiveUpdateEvent) {
			_ = tc.EmitEvent(evCtx, "session.live_update", ev)
		},
		OnTurnFinished: func(evCtx context.Context, agentType, sessionID string, turnErr error) {
			if turnErr != nil {
				mgr.MarkNativeTurnFailed(evCtx, agentType, sessionID, turnErr.Error())
			} else {
				mgr.ClearNativeTurnError(agentType, sessionID)
			}
			mgr.TriggerScan(evCtx)
			if rtMgr == nil || !rtMgr.IsSessionBusy(agentType, sessionID) {
				mgr.ClearPendingUserMessages(agentType, sessionID)
			}
			mgr.OnNativeTurnFinished(evCtx, agentType, sessionID, turnErr)
		},
		Audit:                     g.RecordAudit,
		LookupSessionMeta:         mgr.LookupSessionMeta,
		LookupSessionAppDataDir:   mgr.LookupSessionAppDataDir,
		LookupSessionSeqWatermark: mgr.LookupSessionSeqWatermark,
		ScanSessionNow:            mgr.ScanSessionNow,
		CheckAdapterStillRunning:  mgr.IsAdapterBackgroundRunning,
	})
	rtMgr.SetBrokerConfig(broker.SpawnOptions{
		ConfigDir:  *dir,
		SocketPath: broker.DefaultSocketPath(*dir),
		LockPath:   broker.DefaultLockPath(*dir),
	})
	mgr.SetRuntime(rtMgr)
	tc.SetSessionProvider(mgr)

	taskStore, err := taskhub.OpenStore(filepath.Join(*dir, "tasks.db"))
	if err != nil {
		log.Fatalf("open tasks db: %v", err)
	}
	defer taskStore.Close()

	thMgr := taskhub.NewManager(cfg, g, taskStore, rtMgr, taskhub.ManagerOptions{
		GlobalDir:                *dir,
		WorktreeDir:              filepath.Join(*dir, "worktrees"),
		SockPath:                 sockPath,
		RunSockPath:              runSockPath,
		TokenDir:                 filepath.Join(*dir, "run", "tokens"),
		CheckAdapterStillRunning: mgr.IsAdapterBackgroundRunning,
		OnEvent: func(action string, payload any) {
			_ = tc.EmitEvent(context.Background(), action, payload)
		},
	})
	mgr.AddBackgroundIdleListener(thMgr.OnAdapterBackgroundIdle)
	mgr.SetBotSessionLookup(thMgr.IsBotSession)
	mgr.SetBotSessionResolver(thMgr.WorktreeDir(), thMgr.LookupBotSession)
	tc.SetTaskHub(thMgr)
	tc.SetSkillsManager(skillsmgr.NewManager(cfg, skillsmgr.Options{
		ManagedDir: filepath.Join(*dir, "skills"),
	}))
	tc.SetUpdater(upd)
	tc.SetNetworkConfigHandlers(netMgr.View, netMgr.Update)
	accMgr := accounts.NewManager(accounts.ManagerOptions{
		MachineID:        cfg.MachineID,
		VaultDir:         filepath.Join(*dir, "accounts"),
		Config:           cfg.EffectiveAccounts(),
		CLIPolicies:      cfg.CLIPolicies,
		ProxyEnvProvider: netMgr.RuntimeProxyEnv,
		RecycleIdle:      rtMgr.RecycleIdleDriver,
		HasActiveTurns:   rtMgr.HasActiveTurns,
		IsCLIAllowed: func(cli string) bool {
			return g.ValidateCLIAndPath(cli, "") == nil
		},
		IsReadOnly: func() bool {
			return g.Mode() == config.ModeReadOnly
		},
		EmitEvent: tc.EmitEvent,
	})
	tc.SetAccountsManager(accMgr)

	cwStore, err := coworker.OpenStore(filepath.Join(*dir, "coworkers.db"))
	if err != nil {
		log.Fatalf("open coworkers db: %v", err)
	}
	defer cwStore.Close()
	cwRoster := coworker.NewRoster(*dir, cwStore, g.FSPolicy())
	cwSockPath := filepath.Join(*dir, "coworker.sock")
	var cwStallTimeout time.Duration
	if raw := strings.TrimSpace(os.Getenv("HYDRA_COWORKER_TURN_STALL_TIMEOUT_SEC")); raw != "" {
		if secs, parseErr := strconv.Atoi(raw); parseErr == nil && secs > 0 {
			cwStallTimeout = time.Duration(secs) * time.Second
		}
	}
	cwMgr, err := coworker.NewManager(coworker.ManagerConfig{
		MachineID:        cfg.MachineID,
		GlobalDir:        *dir,
		SockPath:         cwSockPath,
		TurnStallTimeout: cwStallTimeout,
		Store:            cwStore,
		Roster:           cwRoster,
		Runtime:          rtMgr,
		Files:            fileSvc,
		Guard:            g,
		OnEvent: func(action string, payload any) {
			_ = tc.EmitEvent(context.Background(), action, payload)
		},
		OnNotifyOwner: func(roomID, title, body string) {
			_ = tc.EmitEvent(context.Background(), protocol.EventWorkroomNeedsAttention, protocol.WorkroomNeedsAttentionEvent{
				MachineID:   cfg.MachineID,
				MachineName: cfg.MachineName,
				RoomID:      roomID,
				Title:       title,
				Body:        body,
				Notify:      true,
			})
		},
	})
	if err != nil {
		log.Fatalf("init coworker manager: %v", err)
	}
	g.SetAfterModeChange(cwMgr.OnModeChange)
	fileSvc.SetWorkroomRootResolver(cwMgr.ResolveAllowedWorkroomRoot)
	mgr.SetBotSessionLookup(func(agentType, sessionID string) bool {
		return thMgr.IsBotSession(agentType, sessionID) || cwMgr.IsCoworkerSession(agentType, sessionID)
	})
	mgr.SetBotSessionResolver(thMgr.WorktreeDir(), func(agentType, sessionID string) (string, string, bool) {
		if wd, pr, ok := thMgr.LookupBotSession(agentType, sessionID); ok {
			return wd, pr, true
		}
		return cwMgr.LookupCoworkerSession(agentType, sessionID)
	})
	mgr.AddManagedWorktreeDirs(cwMgr.ManagedWorkspaceDirs()...)
	mgr.SetInternalPathLookup(cwMgr.IsInternalPath)
	tc.SetCoworker(cwMgr)
	cwUdsSrv := coworker.NewUDSServer(cwSockPath, cwMgr)

	udsSrv := taskhub.NewUDSServer(sockPath, thMgr)
	runUdsSrv := taskhub.NewRunUDSServer(runSockPath, thMgr)

	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(sigCtx)
	defer cancel()

	// Strict race-free startup sequence:
	// 1. Baseline scan + register known projects on TaskHub.
	mgr.InitBaseline(ctx)
	if existing, err := mgr.ListSessions(ctx); err == nil {
		seenProj := make(map[string]struct{})
		for _, s := range existing {
			if s.IsBot {
				continue
			}
			p := strings.TrimSpace(s.ProjectPath)
			if p == "" {
				continue
			}
			if _, ok := seenProj[p]; ok {
				continue
			}
			seenProj[p] = struct{}{}
			thMgr.RegisterProject(p)
		}
	}
	// 2. Attach to any existing detached runtime broker WITHOUT spawning a new one
	//    and WITHOUT replaying buffered frames yet.
	if err := rtMgr.AttachExisting(ctx); err != nil {
		log.Printf("warning: runtime broker attach: %v", err)
	}
	// 3. Start runtime background idle-eviction loop and CLI account keep-alive loop.
	rtMgr.Start(ctx)
	accMgr.Start(ctx)
	// 4. Start TaskHub & Coworker Manager: rehydrates surviving Bot runs, tokens,
	//    active worktrees, and Workroom sessions (or aborts/freezes if ModeReadOnly).
	thMgr.Start(ctx)
	if err := cwMgr.Start(ctx); err != nil {
		log.Printf("warning: coworker manager start: %v", err)
	}
	// 5. Replay buffered broker frames & pending interactions now that TaskHub,
	//    Coworker Manager, and watcher listeners are active.
	rtMgr.ReplayBuffered(ctx)
	// 5b. Reconcile any open runtime_interaction asks whose runtime interactions
	//     no longer exist after broker attach & replay.
	thMgr.ReconcilePendingRuntimeAsks(ctx)
	// 6. Open UDS servers ONLY AFTER rehydration so retrying CLI calls never
	//    hit unhydrated run tokens.
	if err := udsSrv.Start(ctx); err != nil {
		log.Printf("warning: taskhub control UDS server failed to start (%s): %v", sockPath, err)
	}
	if err := runUdsSrv.Start(ctx); err != nil {
		log.Printf("warning: taskhub run UDS server failed to start (%s): %v", runSockPath, err)
	}
	if err := cwUdsSrv.Start(ctx); err != nil {
		log.Printf("warning: coworker UDS server failed to start (%s): %v", cwSockPath, err)
	}

	// 7. Start watcher & Hub tunnel client.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := mgr.Start(ctx); err != nil && ctx.Err() == nil {
			log.Printf("session watcher stopped: %v", err)
		}
	}()

	log.Printf("agent-server %s (%s) connecting to %s", cfg.MachineID, cfg.MachineName, cfg.HubURL)
	runErr := tc.Run(ctx)
	cancel()
	accMgr.Stop()
	_ = cwUdsSrv.Close()
	_ = runUdsSrv.Close()
	_ = udsSrv.Close()
	cwMgr.Shutdown()
	if g.Mode() == config.ModeReadOnly {
		thMgr.Shutdown()
		mgr.Stop()
		rtMgr.Shutdown(context.Background())
	} else {
		thMgr.DetachShutdown()
		mgr.Stop()
		rtMgr.Detach()
	}
	wg.Wait()
	if runErr != nil && sigCtx.Err() == nil {
		log.Fatalf("tunnel stopped: %v", runErr)
	}
}

func getenvFallback(primary, legacy string) string {
	if v := strings.TrimSpace(os.Getenv(primary)); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv(legacy))
}
