package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime/broker"
)

const (
	defaultRuntimeStatusTimeout  = 5 * time.Second
	defaultRuntimeKillAllTimeout = 15 * time.Second
)

func runRuntimeBroker(args []string) {
	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := execRuntimeBroker(sigCtx, args); err != nil {
		log.Fatalf("runtime-broker failed: %v", err)
	}
}

func execRuntimeBroker(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("runtime-broker", flag.ContinueOnError)
	dir := fs.String("config-dir", config.DefaultConfigDir(), "Config directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("usage: agent-server runtime-broker [--config-dir <dir>]")
	}

	srv, err := broker.NewServer(broker.Options{
		ConfigDir: *dir,
	})
	if err != nil {
		return fmt.Errorf("init runtime broker: %w", err)
	}
	return srv.Serve(ctx)
}

func runRuntime(args []string) {
	if len(args) < 1 {
		log.Fatalf("usage: agent-server runtime <status|kill-all> [--config-dir <dir>] [--json]")
	}
	sub := args[0]
	var err error
	switch sub {
	case "status":
		err = execRuntimeStatus(context.Background(), args[1:], os.Stdout)
	case "kill-all":
		err = execRuntimeKillAll(context.Background(), args[1:], os.Stdout)
	default:
		log.Fatalf("unknown runtime subcommand %q (expected status or kill-all)", sub)
	}
	if err != nil {
		log.Fatalf("runtime %s failed: %v", sub, err)
	}
}

func execRuntimeStatus(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("runtime status", flag.ContinueOnError)
	dir := fs.String("config-dir", config.DefaultConfigDir(), "Config directory")
	asJSON := fs.Bool("json", false, "Emit raw JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("usage: agent-server runtime status [--config-dir <dir>] [--json]")
	}

	callCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(ctx, defaultRuntimeStatusTimeout)
		defer cancel()
	}

	sockPath := broker.DefaultSocketPath(*dir)
	st, err := broker.QueryStatus(callCtx, sockPath)
	if err != nil {
		if broker.IsUnavailableErr(err) {
			if *asJSON {
				_, _ = fmt.Fprintln(out, `{"running":false}`)
			} else {
				_, _ = fmt.Fprintln(out, "runtime-broker: not running")
			}
			return nil
		}
		return fmt.Errorf("query runtime broker (%s): %w", sockPath, err)
	}

	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		return enc.Encode(st)
	}

	var uptime time.Duration
	if st.StartedAt > 0 {
		uptime = time.Since(time.Unix(st.StartedAt, 0)).Truncate(time.Second)
		if uptime < 0 {
			uptime = 0
		}
	}
	_, _ = fmt.Fprintf(out, "runtime-broker: running (pid=%d, uptime=%s, procs=%d)\n", st.BrokerPID, uptime, len(st.Procs))
	if len(st.Procs) == 0 {
		_, _ = fmt.Fprintln(out, "  (no managed CLI processes)")
		return nil
	}

	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "PROC_ID\tPID\tSESSIONS\tACTIVE_TURNS\tBUFFERED_BYTES\tBUFFERED_FRAMES")
	for _, p := range st.Procs {
		_, _ = fmt.Fprintf(
			tw,
			"%s\t%d\t%d\t%d\t%d\t%d\n",
			p.ProcID,
			p.PID,
			len(p.Sessions),
			countActiveTurns(p.Sessions),
			p.BufferedBytes,
			p.BufferedFrames,
		)
	}
	return tw.Flush()
}

func execRuntimeKillAll(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("runtime kill-all", flag.ContinueOnError)
	dir := fs.String("config-dir", config.DefaultConfigDir(), "Config directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("usage: agent-server runtime kill-all [--config-dir <dir>]")
	}

	callCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(ctx, defaultRuntimeKillAllTimeout)
		defer cancel()
	}

	sockPath := broker.DefaultSocketPath(*dir)
	client, _, err := broker.Dial(callCtx, sockPath, broker.ClientHandlers{})
	if err != nil {
		if broker.IsUnavailableErr(err) {
			_, _ = fmt.Fprintln(out, "runtime-broker: not running")
			return nil
		}
		return fmt.Errorf("connect to runtime broker (%s): %w", sockPath, err)
	}
	defer client.Close()

	if err := client.KillAll(callCtx, true); err != nil {
		return fmt.Errorf("kill-all runtime broker: %w", err)
	}
	_, _ = fmt.Fprintln(out, "runtime-broker: terminated all managed CLI processes and stopped broker")
	return nil
}

type brokerSessionMetaLite struct {
	ActiveTurn   bool   `json:"active_turn"`
	TurnActive   bool   `json:"turn_active"`
	ActiveTurnID string `json:"active_turn_id"`
}

func countActiveTurns(sessions map[string]json.RawMessage) int {
	active := 0
	for _, raw := range sessions {
		if len(raw) == 0 {
			continue
		}
		var meta brokerSessionMetaLite
		if json.Unmarshal(raw, &meta) != nil {
			continue
		}
		if meta.ActiveTurn || meta.TurnActive || strings.TrimSpace(meta.ActiveTurnID) != "" {
			active++
		}
	}
	return active
}
