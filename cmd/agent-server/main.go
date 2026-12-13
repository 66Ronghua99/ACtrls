package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/cory/actrls/internal/agent/adapters"
	"github.com/cory/actrls/internal/agent/adapters/agy"
	"github.com/cory/actrls/internal/agent/adapters/codex"
	"github.com/cory/actrls/internal/agent/adapters/kimi"
	"github.com/cory/actrls/internal/agent/adapters/omp"
	"github.com/cory/actrls/internal/agent/checkpoint"
	"github.com/cory/actrls/internal/agent/client"
	"github.com/cory/actrls/internal/agent/config"
	"github.com/cory/actrls/internal/agent/files"
	"github.com/cory/actrls/internal/agent/guard"
	"github.com/cory/actrls/internal/agent/runtime"
	"github.com/cory/actrls/internal/agent/store"
	"github.com/cory/actrls/internal/agent/tmux"
	"github.com/cory/actrls/internal/agent/watcher"
	"github.com/cory/actrls/internal/protocol"
)

func main() {
	if len(os.Args) < 2 {
		log.Fatalf("usage: agent-server <enroll|serve|mode> [flags]")
	}
	switch os.Args[1] {
	case "enroll":
		runEnroll(os.Args[2:])
	case "serve":
		runServe(os.Args[2:])
	case "mode":
		runMode(os.Args[2:])
	default:
		log.Fatalf("unknown subcommand %q (expected enroll, serve, or mode)", os.Args[1])
	}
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
	fmt.Printf("Enrolled successfully as machine_id=%s (%s)\nConfig saved to %s\n", cfg.MachineID, cfg.MachineName, filepath.Join(*dir, "config.yaml"))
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
	if err := fs.Parse(args); err != nil {
		log.Fatalf("parse flags: %v", err)
	}

	cfgPath := filepath.Join(*dir, "config.yaml")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		log.Fatalf("load config: %v", err)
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
	st, err := store.Open(filepath.Join(*dir, "state.db"))
	if err != nil {
		log.Fatalf("open state db: %v", err)
	}
	defer st.Close()

	tb := tmux.NewBridge()
	fileSvc := files.NewService(g, cfg.SecretDenyGlobs)
	tc := client.NewTunnelClient(cfg, priv, g, st, tb, fileSvc, nil)

	adapterList := []adapters.AgentAdapter{
		codex.New(os.Getenv("ACTRLS_CODEX_SESSIONS_DIR"), ""),
		omp.New(os.Getenv("ACTRLS_OMP_SESSIONS_DIR"), ""),
		kimi.New(os.Getenv("ACTRLS_KIMI_DIR"), ""),
		agy.New(os.Getenv("ACTRLS_AGY_BRAIN_DIR"), ""),
	}
	mgr := watcher.NewManager(cfg, st, tb, adapterList, tc.EmitEvent)
	mgr.SetAuditFunc(g.RecordAudit)
	mgr.SetFileResolver(fileSvc)
	cpMgr := checkpoint.NewManager(filepath.Join(*dir, "checkpoints"), cfg.EffectiveCheckpoints(), g, cfg.SecretDenyGlobs)
	mgr.SetCheckpoints(cpMgr)

	rtDrivers := []runtime.Driver{
		runtime.NewCodexDriver(runtime.CodexDriverOptions{DefaultBinary: "codex"}),
		runtime.NewACPDriver(runtime.ACPDriverOptions{AgentType: "agy", DefaultBinary: "agy"}),
		runtime.NewACPDriver(runtime.ACPDriverOptions{AgentType: "omp", DefaultBinary: "omp"}),
		runtime.NewACPDriver(runtime.ACPDriverOptions{AgentType: "kimi-code", DefaultBinary: "kimi"}),
	}
	rtMgr := runtime.NewManager(cfg, st, rtDrivers, runtime.ManagerCallbacks{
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
				mgr.MarkNativeTurnFailed(evCtx, agentType, sessionID)
			}
			mgr.TriggerScan(evCtx)
		},
		Audit:             g.RecordAudit,
		LookupSessionMeta: mgr.LookupSessionMeta,
	})
	mgr.SetRuntime(rtMgr)
	tc.SetSessionProvider(mgr)

	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(sigCtx)
	defer cancel()

	// Complete initial baseline scan before accepting RPCs over the tunnel.
	mgr.InitBaseline(ctx)
	rtMgr.Start(ctx)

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
	rtMgr.Shutdown(context.Background())
	wg.Wait()
	if runErr != nil && sigCtx.Err() == nil {
		log.Fatalf("tunnel stopped: %v", runErr)
	}
}
