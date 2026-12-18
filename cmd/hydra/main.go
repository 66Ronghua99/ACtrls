package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/66Ronghua99/Hydra/internal/version"
)

const (
	defaultDialRetryMaxWait = 15 * time.Second
	maxDialRetryMaxWait     = 60 * time.Second
	initialDialRetryBackoff = 100 * time.Millisecond
	maxDialRetryBackoff     = 500 * time.Millisecond
)

type kvList []string

func (k *kvList) String() string { return strings.Join(*k, ",") }
func (k *kvList) Set(v string) error {
	*k = append(*k, v)
	return nil
}

type cliClient struct {
	sockPath string
	token    string
	asJSON   bool
	hc       *http.Client
}

func getenvFallback(primary, legacy string) string {
	if v := strings.TrimSpace(os.Getenv(primary)); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv(legacy))
}

func defaultSockPath() string {
	if env := getenvFallback("HYDRA_SOCK", "ACTRL_SOCK"); env != "" {
		return env
	}
	home, _ := os.UserHomeDir()
	hydraSock := filepath.Join(home, ".hydra", "run", "control.sock")
	if _, err := os.Stat(hydraSock); err == nil {
		return hydraSock
	}
	legacySock := filepath.Join(home, ".actrl", "run", "control.sock")
	if _, err := os.Stat(legacySock); err == nil {
		return legacySock
	}
	return hydraSock
}

func dialRetryMaxWait() time.Duration {
	raw := getenvFallback("HYDRA_DIAL_RETRY_MS", "ACTRL_DIAL_RETRY_MS")
	if raw == "" {
		return defaultDialRetryMaxWait
	}
	ms, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || ms < 0 {
		return defaultDialRetryMaxWait
	}
	if ms == 0 {
		return 0
	}
	maxMs := int64(maxDialRetryMaxWait / time.Millisecond)
	if ms > maxMs {
		ms = maxMs
	}
	return time.Duration(ms) * time.Millisecond
}

func isTransientUnixDialErr(err error) bool {
	return errors.Is(err, os.ErrNotExist) ||
		errors.Is(err, syscall.ENOENT) ||
		errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.EAGAIN)
}

func dialUnixWithRetry(ctx context.Context, sockPath string, maxWait time.Duration) (net.Conn, error) {
	var d net.Dialer
	deadline := time.Now().Add(maxWait)
	backoff := initialDialRetryBackoff

	for {
		conn, err := d.DialContext(ctx, "unix", sockPath)
		if err == nil {
			return conn, nil
		}
		if maxWait <= 0 || ctx.Err() != nil || !isTransientUnixDialErr(err) {
			return nil, err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, err
		}
		wait := backoff
		if wait > remaining {
			wait = remaining
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		backoff *= 2
		if backoff > maxDialRetryBackoff {
			backoff = maxDialRetryBackoff
		}
	}
}

func newCLIClient(sockPath, token string, asJSON bool) *cliClient {
	maxWait := dialRetryMaxWait()
	return &cliClient{
		sockPath: sockPath,
		token:    token,
		asJSON:   asJSON,
		hc: &http.Client{
			Timeout: 10 * time.Minute,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return dialUnixWithRetry(ctx, sockPath, maxWait)
				},
			},
		},
	}
}

func (c *cliClient) doJSON(method, path string, body any) ([]byte, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, "http://unix"+path, rdr)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("connect to agent-server socket (%s): %w", c.sockPath, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		var errObj struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errObj) == nil && errObj.Error != "" {
			if errObj.Code != "" {
				return nil, fmt.Errorf("%s: %s", errObj.Code, errObj.Error)
			}
			return nil, fmt.Errorf("%s", errObj.Error)
		}
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}

func printRawJSON(raw []byte) {
	var buf bytes.Buffer
	if json.Indent(&buf, raw, "", "  ") == nil {
		fmt.Println(buf.String())
		return
	}
	fmt.Println(string(raw))
}

func usage() {
	fmt.Fprintf(os.Stderr, `hydra — Local CLI for Hydra Autonomous Bots & Typed Task Hub

Global flags (before subcommand):
  --sock <path>        Path to agent-server Unix socket (default: $HYDRA_SOCK or ~/.hydra/run/control.sock; falls back to legacy $ACTRL_SOCK / ~/.actrl/run/control.sock)
  --token-file <path>  Path to 0600 Bot run token file (default: $HYDRA_RUN_TOKEN_FILE; recommended over --token)
  --token <token>      Bot run token (default: $HYDRA_RUN_TOKEN)
  --json               Emit raw JSON output

Commands:
  bot list [--project <path>]
  bot schema
  bot init --pack <solo|dev-pr-flow|feature-branch-flow|cron-ops|pr-ci-hardened> [--project <path>]
  bot validate [--project <path>]
  bot memory <bot-id> [--project <path>]

  task-type list [--project <path>]

  task-group create --title <title> [--project <path>] [--description <desc>]
                    [--context k=v]... [--limit bot=n]...
  task-group submit <tg-id>
  task-group list [--project <path>] [--scope <all|global|project>] [--status <s>] [--include-archived]
  task-group status <tg-id>

  task create --type <type> --title <title> [--project <path>] [--task-group <tg-id>] [--bot <id>]
              [--field k=v]... [--body <md> | --body-file <path>]
              [--depends-on <id>]... [--depends-mode <task|chain>] [--depends-on-chain <id>]...
              [--grant-workspace <mode>] [--grant-approval-complete]
              [--model <id>] [--effort <low|medium|high|xhigh>]
  task list [--project <path>] [--scope <all|global|project>] [--task-group <tg-id>] [--status <s>] [--root <id>]
  task status <task-id>
  task trace <task-id>
  task metrics [--project <path>]

  Bot run-control commands (require --token-file, --token, or $HYDRA_RUN_TOKEN):
  task progress --message <text>
  task emit --type <type> --title <title> [--field k=v]... [--body <md> | --body-file <path>]
  task ask --prompt <text> [--option <label>]...
  task complete --summary <text> [--deliverable k=v]...

  worktree list [--project <path>]

  Coworker Workroom commands (uses $HYDRA_COWORKER_SOCK, $HYDRA_WORKROOM_ID, $HYDRA_COWORKER_ID, $HYDRA_ROOM_TOKEN):
  coworker send --to <@id[,@id|@all|@lead|@owner]> [--ref <msg-id>] [--kind <message|handoff|escalation>] [--body <md> | --body-file <path> | <message>]
  coworker inbox [--peek] [--limit <n>]
  coworker refresh --summary <md> [--continue <prompt>]
  coworker memory [--show | --append <note> | show | append <note>]
  coworker idle [--note <reason>]
  coworker complete --summary <md>

  version

Note: Privileged admin operations (trusting bots, cancelling/retrying/purging tasks,
editing MEMORY.md, cleaning worktrees) require Owner Ed25519 sign-off in Web UI
or physical local 'agent-server bot-trust'.
`)
}

func parseKVFields(items []string) map[string]any {
	out := make(map[string]any, len(items))
	for _, kv := range items {
		idx := strings.IndexByte(kv, '=')
		if idx <= 0 {
			continue
		}
		k := strings.TrimSpace(kv[:idx])
		v := strings.TrimSpace(kv[idx+1:])
		if strings.HasPrefix(v, "[") || strings.HasPrefix(v, "{") || v == "true" || v == "false" {
			var parsed any
			if json.Unmarshal([]byte(v), &parsed) == nil {
				out[k] = parsed
				continue
			}
		}
		out[k] = v
	}
	return out
}

func parseKVStrings(items []string) map[string]string {
	out := make(map[string]string, len(items))
	for _, kv := range items {
		idx := strings.IndexByte(kv, '=')
		if idx <= 0 {
			continue
		}
		out[strings.TrimSpace(kv[:idx])] = strings.TrimSpace(kv[idx+1:])
	}
	return out
}

func parseKVLimits(items []string) (map[string]int, error) {
	if len(items) == 0 {
		return nil, nil
	}
	out := make(map[string]int, len(items))
	for _, kv := range items {
		idx := strings.IndexByte(kv, '=')
		if idx <= 0 {
			return nil, fmt.Errorf("invalid --limit %q (expected bot=n)", kv)
		}
		k := strings.TrimSpace(kv[:idx])
		v := strings.TrimSpace(kv[idx+1:])
		if k == "" {
			return nil, fmt.Errorf("invalid --limit %q: bot id must not be empty", kv)
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("invalid --limit %q: limit must be a non-negative integer", kv)
		}
		out[k] = n
	}
	return out, nil
}

func main() {
	globalFS := flag.NewFlagSet("hydra", flag.ContinueOnError)
	sock := globalFS.String("sock", defaultSockPath(), "Unix socket path")
	tokenFile := globalFS.String("token-file", getenvFallback("HYDRA_RUN_TOKEN_FILE", "ACTRL_RUN_TOKEN_FILE"), "Path to Bot run token file")
	token := globalFS.String("token", getenvFallback("HYDRA_RUN_TOKEN", "ACTRL_RUN_TOKEN"), "Bot run token")
	asJSON := globalFS.Bool("json", false, "JSON output")
	showVersion := globalFS.Bool("version", false, "Print version information")
	globalFS.Usage = usage

	if err := globalFS.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		os.Exit(2)
	}
	args := globalFS.Args()
	if *showVersion || (len(args) >= 1 && args[0] == "version") {
		if *asJSON {
			b, _ := json.MarshalIndent(version.Current(), "", "  ")
			fmt.Println(string(b))
		} else {
			fmt.Println(version.Current().String())
		}
		return
	}
	if len(args) < 2 {
		usage()
		os.Exit(2)
	}

	explicitFlags := make(map[string]bool)
	globalFS.Visit(func(f *flag.Flag) {
		explicitFlags[f.Name] = true
	})

	if args[0] == "coworker" {
		if err := runCoworkerCmd(args[1:], coworkerGlobalOverrides{
			sockSet:      explicitFlags["sock"],
			sock:         *sock,
			tokenFileSet: explicitFlags["token-file"],
			tokenFile:    *tokenFile,
			tokenSet:     explicitFlags["token"],
			token:        *token,
			asJSON:       *asJSON,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	resolvedToken := *token
	if strings.TrimSpace(*tokenFile) != "" {
		b, err := os.ReadFile(strings.TrimSpace(*tokenFile))
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: read --token-file: %v\n", err)
			os.Exit(1)
		}
		resolvedToken = strings.TrimSpace(string(b))
	}

	c := newCLIClient(*sock, resolvedToken, *asJSON)
	var err error

	switch args[0] {
	case "bot":
		err = runBotCmd(c, args[1], args[2:])
	case "task-type":
		err = runTaskTypeCmd(c, args[1], args[2:])
	case "task-group":
		err = runTaskGroupCmd(c, args[1], args[2:])
	case "task":
		err = runTaskCmd(c, args[1], args[2:])
	case "worktree":
		err = runWorktreeCmd(c, args[1], args[2:])
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func runBotCmd(c *cliClient, sub string, args []string) error {
	switch sub {
	case "list":
		fs := flag.NewFlagSet("bot list", flag.ExitOnError)
		proj := fs.String("project", "", "Project path")
		jsonFlag := fs.Bool("json", c.asJSON, "JSON output")
		_ = fs.Parse(args)
		q := ""
		if *proj != "" {
			q = "?project=" + url.QueryEscape(*proj)
		}
		raw, err := c.doJSON(http.MethodGet, "/v1/bots"+q, nil)
		if err != nil {
			return err
		}
		if *jsonFlag {
			printRawJSON(raw)
			return nil
		}
		var resp struct {
			Bots []struct {
				ID          string   `json:"id"`
				ProjectName string   `json:"project_name"`
				TrustStatus string   `json:"trust_status"`
				Enabled     bool     `json:"enabled"`
				Accepts     []string `json:"accepts"`
				Emits       []string `json:"emits"`
				Runtime     struct {
					CLI    string `json:"cli"`
					Model  string `json:"model"`
					Effort string `json:"effort"`
				} `json:"runtime"`
			} `json:"bots"`
		}
		_ = json.Unmarshal(raw, &resp)
		if len(resp.Bots) == 0 {
			fmt.Println("No bots registered. Run `hydra bot init --pack solo` or `hydra bot init --pack dev-pr-flow` to initialize.")
			return nil
		}
		for _, b := range resp.Bots {
			fmt.Printf("%-16s [%s] trust=%-9s enabled=%-5v cli=%s(%s/%s) accepts=%v emits=%v\n",
				b.ID, b.ProjectName, b.TrustStatus, b.Enabled, b.Runtime.CLI, b.Runtime.Model, b.Runtime.Effort, b.Accepts, b.Emits)
		}
		return nil

	case "schema":
		fs := flag.NewFlagSet("bot schema", flag.ExitOnError)
		jsonFlag := fs.Bool("json", c.asJSON, "JSON output")
		_ = fs.Parse(args)
		raw, err := c.doJSON(http.MethodGet, "/v1/bots/schema", nil)
		if err != nil {
			return err
		}
		if *jsonFlag {
			printRawJSON(raw)
			return nil
		}
		var schema struct {
			Version string `json:"version"`
			WorkspaceModes []struct {
				Name         string `json:"name"`
				Description  string `json:"description"`
				RequiresGit  bool   `json:"requires_git"`
				ImplicitLock string `json:"implicit_lock"`
			} `json:"workspace_modes"`
			CLIPermissions []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"cli_permissions"`
			LockPlaceholders []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"lock_placeholders"`
			DependsModes []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"depends_modes"`
			StarterPacks []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				RequiresGit bool   `json:"requires_git"`
			} `json:"starter_packs"`
		}
		_ = json.Unmarshal(raw, &schema)
		fmt.Printf("Bot Schema (version %s)\n\n", schema.Version)
		fmt.Println("Workspace Modes:")
		for _, item := range schema.WorkspaceModes {
			extra := ""
			if item.RequiresGit {
				extra += " [git]"
			}
			if item.ImplicitLock != "" {
				extra += " [lock=" + item.ImplicitLock + "]"
			}
			fmt.Printf("  %-18s %s%s\n", item.Name, item.Description, extra)
		}
		fmt.Println("\nCLI Permissions:")
		for _, item := range schema.CLIPermissions {
			fmt.Printf("  %-18s %s\n", item.Name, item.Description)
		}
		fmt.Println("\nLock Placeholders:")
		for _, item := range schema.LockPlaceholders {
			fmt.Printf("  %-24s %s\n", item.Name, item.Description)
		}
		fmt.Println("\nDepends Modes:")
		for _, item := range schema.DependsModes {
			fmt.Printf("  %-18s %s\n", item.Name, item.Description)
		}
		fmt.Println("\nStarter Packs:")
		for _, item := range schema.StarterPacks {
			extra := ""
			if item.RequiresGit {
				extra = " [git]"
			}
			fmt.Printf("  %-22s %s%s\n", item.Name, item.Description, extra)
		}
		return nil

	case "init":
		fs := flag.NewFlagSet("bot init", flag.ExitOnError)
		pack := fs.String("pack", "solo", "Starter pack name")
		proj := fs.String("project", "", "Project path (empty for Global)")
		jsonFlag := fs.Bool("json", c.asJSON, "JSON output")
		_ = fs.Parse(args)
		raw, err := c.doJSON(http.MethodPost, "/v1/bots/init", map[string]any{
			"scope_root": *proj,
			"pack":       *pack,
			"auto_trust": false,
		})
		if err != nil {
			return err
		}
		if *jsonFlag {
			printRawJSON(raw)
		} else {
			fmt.Printf("Initialized draft starter pack %q. Activate trust in Web Tasks tab or via `agent-server bot-trust`.\n", *pack)
		}
		return nil

	case "validate":
		fs := flag.NewFlagSet("bot validate", flag.ExitOnError)
		proj := fs.String("project", "", "Project path")
		jsonFlag := fs.Bool("json", c.asJSON, "JSON output")
		_ = fs.Parse(args)
		raw, err := c.doJSON(http.MethodPost, "/v1/bots/validate", map[string]any{"project_root": *proj})
		if err != nil {
			return err
		}
		if *jsonFlag {
			printRawJSON(raw)
			return nil
		}
		var rep struct {
			Valid    bool     `json:"valid"`
			Errors   []string `json:"errors"`
			Warnings []string `json:"warnings"`
			Groups   []struct {
				ID         string   `json:"id"`
				EntryTypes []string `json:"entry_types"`
				BotIDs     []string `json:"bot_ids"`
			} `json:"groups"`
		}
		_ = json.Unmarshal(raw, &rep)
		fmt.Printf("valid=%v groups=%d errors=%d warnings=%d\n", rep.Valid, len(rep.Groups), len(rep.Errors), len(rep.Warnings))
		for _, g := range rep.Groups {
			fmt.Printf("  group %-20s entries=%v bots=%v\n", g.ID, g.EntryTypes, g.BotIDs)
		}
		for _, w := range rep.Warnings {
			fmt.Printf("  WARN: %s\n", w)
		}
		for _, e := range rep.Errors {
			fmt.Printf("  ERR:  %s\n", e)
		}
		if !rep.Valid {
			return fmt.Errorf("validation failed")
		}
		return nil

	case "trust":
		return fmt.Errorf("bot trust requires Owner authorization: approve in Web Tasks tab (Ed25519) or run `agent-server bot-trust --bot <id> [--project <path>]` directly on this host")

	case "memory":
		if len(args) < 1 {
			return fmt.Errorf("usage: hydra bot memory <bot-id> [--project <path>]")
		}
		botID := args[0]
		fs := flag.NewFlagSet("bot memory", flag.ExitOnError)
		proj := fs.String("project", "", "Project path")
		jsonFlag := fs.Bool("json", c.asJSON, "JSON output")
		_ = fs.Parse(args[1:])
		q := fmt.Sprintf("?bot_id=%s&project=%s", url.QueryEscape(botID), url.QueryEscape(*proj))
		raw, err := c.doJSON(http.MethodGet, "/v1/bots/memory"+q, nil)
		if err != nil {
			return err
		}
		if *jsonFlag {
			printRawJSON(raw)
			return nil
		}
		var resp struct {
			Content string `json:"content"`
		}
		_ = json.Unmarshal(raw, &resp)
		fmt.Print(resp.Content)
		return nil

	default:
		return fmt.Errorf("unknown bot subcommand %q", sub)
	}
}

func runTaskTypeCmd(c *cliClient, sub string, args []string) error {
	if sub != "list" {
		return fmt.Errorf("unknown task-type subcommand %q", sub)
	}
	fs := flag.NewFlagSet("task-type list", flag.ExitOnError)
	proj := fs.String("project", "", "Project path")
	jsonFlag := fs.Bool("json", c.asJSON, "JSON output")
	_ = fs.Parse(args)
	q := ""
	if *proj != "" {
		q = "?project=" + url.QueryEscape(*proj)
	}
	raw, err := c.doJSON(http.MethodGet, "/v1/task-types"+q, nil)
	if err != nil {
		return err
	}
	if *jsonFlag {
		printRawJSON(raw)
		return nil
	}
	var resp struct {
		TaskTypes []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"task_types"`
	}
	_ = json.Unmarshal(raw, &resp)
	for _, tt := range resp.TaskTypes {
		fmt.Printf("%-18s %s\n", tt.Name, tt.Description)
	}
	return nil
}

func runTaskGroupCmd(c *cliClient, sub string, args []string) error {
	switch sub {
	case "create":
		fs := flag.NewFlagSet("task-group create", flag.ExitOnError)
		title := fs.String("title", "", "Task group title")
		proj := fs.String("project", "", "Project path (empty for Global)")
		desc := fs.String("description", "", "Optional description")
		jsonFlag := fs.Bool("json", c.asJSON, "JSON output")
		var ctxItems kvList
		var limitItems kvList
		fs.Var(&ctxItems, "context", "Shared context k=v (repeatable)")
		fs.Var(&limitItems, "limit", "Per-bot concurrency limit bot=n (repeatable)")
		_ = fs.Parse(args)

		limits, err := parseKVLimits(limitItems)
		if err != nil {
			return err
		}
		payload := map[string]any{
			"title":        *title,
			"project_root": *proj,
			"description":  *desc,
			"draft":        true,
		}
		if len(ctxItems) > 0 {
			payload["context"] = parseKVFields(ctxItems)
		}
		if len(limits) > 0 {
			payload["bot_limits"] = limits
		}
		raw, err := c.doJSON(http.MethodPost, "/v1/task-groups", payload)
		if err != nil {
			return err
		}
		if *jsonFlag {
			printRawJSON(raw)
			return nil
		}
		var tg struct {
			ID     string `json:"id"`
			Status string `json:"status"`
			Title  string `json:"title"`
		}
		_ = json.Unmarshal(raw, &tg)
		fmt.Printf("Created task group %s (status=%s): %s\n", tg.ID, tg.Status, tg.Title)
		return nil

	case "submit":
		fs := flag.NewFlagSet("task-group submit", flag.ExitOnError)
		jsonFlag := fs.Bool("json", c.asJSON, "JSON output")
		_ = fs.Parse(args)
		if fs.NArg() < 1 {
			return fmt.Errorf("usage: hydra task-group submit <tg-id>")
		}
		groupID := fs.Arg(0)
		if fs.NArg() > 1 {
			_ = fs.Parse(fs.Args()[1:])
		}
		raw, err := c.doJSON(http.MethodPost, "/v1/task-groups/"+url.PathEscape(groupID)+"/submit", nil)
		if err != nil {
			return err
		}
		if *jsonFlag {
			printRawJSON(raw)
			return nil
		}
		var tg struct {
			ID     string `json:"id"`
			Status string `json:"status"`
			Counts struct {
				Total int `json:"total"`
			} `json:"counts"`
		}
		_ = json.Unmarshal(raw, &tg)
		fmt.Printf("Submitted task group %s (status=%s tasks=%d)\n", tg.ID, tg.Status, tg.Counts.Total)
		if tg.Status == "pending_approval" {
			fmt.Println("Approve in the Hydra Web Tasks tab (Ed25519 sign-off) to start execution.")
		}
		return nil

	case "list":
		fs := flag.NewFlagSet("task-group list", flag.ExitOnError)
		proj := fs.String("project", "", "Project path")
		scope := fs.String("scope", "all", "Scope: all|global|project")
		status := fs.String("status", "", "Status filter")
		includeArchived := fs.Bool("include-archived", false, "Include archived task groups")
		jsonFlag := fs.Bool("json", c.asJSON, "JSON output")
		_ = fs.Parse(args)
		q := url.Values{}
		if *proj != "" {
			q.Set("project", *proj)
		}
		if *scope != "" {
			q.Set("scope", *scope)
		}
		if *status != "" {
			q.Set("status", *status)
		}
		if *includeArchived {
			q.Set("include_archived", "true")
		}
		raw, err := c.doJSON(http.MethodGet, "/v1/task-groups?"+q.Encode(), nil)
		if err != nil {
			return err
		}
		if *jsonFlag {
			printRawJSON(raw)
			return nil
		}
		var resp struct {
			Groups []struct {
				ID            string `json:"id"`
				ProjectName   string `json:"project_name"`
				Status        string `json:"status"`
				DerivedStatus string `json:"derived_status"`
				Title         string `json:"title"`
				Counts        struct {
					Total     int `json:"total"`
					Completed int `json:"completed"`
					Running   int `json:"running"`
				} `json:"counts"`
			} `json:"groups"`
		}
		_ = json.Unmarshal(raw, &resp)
		for _, g := range resp.Groups {
			fmt.Printf("%-12s %-16s %-10s [%s] %d/%d (run=%d) %s\n",
				g.ID, g.Status, g.DerivedStatus, g.ProjectName, g.Counts.Completed, g.Counts.Total, g.Counts.Running, g.Title)
		}
		return nil

	case "status":
		fs := flag.NewFlagSet("task-group status", flag.ExitOnError)
		jsonFlag := fs.Bool("json", c.asJSON, "JSON output")
		_ = fs.Parse(args)
		if fs.NArg() < 1 {
			return fmt.Errorf("usage: hydra task-group status <tg-id>")
		}
		groupID := fs.Arg(0)
		if fs.NArg() > 1 {
			_ = fs.Parse(fs.Args()[1:])
		}
		raw, err := c.doJSON(http.MethodGet, "/v1/task-groups/"+url.PathEscape(groupID), nil)
		if err != nil {
			return err
		}
		if *jsonFlag {
			printRawJSON(raw)
			return nil
		}
		var resp struct {
			Group struct {
				ID            string `json:"id"`
				Title         string `json:"title"`
				Status        string `json:"status"`
				DerivedStatus string `json:"derived_status"`
				ProjectName   string `json:"project_name"`
				Counts        struct {
					Total     int `json:"total"`
					Staged    int `json:"staged"`
					Ready     int `json:"ready"`
					Running   int `json:"running"`
					NeedsYou  int `json:"needs_you"`
					Completed int `json:"completed"`
					Failed    int `json:"failed"`
					Cancelled int `json:"cancelled"`
				} `json:"counts"`
			} `json:"group"`
			Tasks []struct {
				ID            string `json:"id"`
				Type          string `json:"type"`
				Status        string `json:"status"`
				WaitingReason string `json:"waiting_reason"`
				AssignedBotID string `json:"assigned_bot_id"`
				Title         string `json:"title"`
			} `json:"tasks"`
		}
		_ = json.Unmarshal(raw, &resp)
		g := resp.Group
		fmt.Printf("%s [%s] status=%s derived=%s total=%d (staged=%d ready=%d running=%d needs_you=%d done=%d failed=%d cancelled=%d)\n  %s\n",
			g.ID, g.ProjectName, g.Status, g.DerivedStatus,
			g.Counts.Total, g.Counts.Staged, g.Counts.Ready, g.Counts.Running, g.Counts.NeedsYou, g.Counts.Completed, g.Counts.Failed, g.Counts.Cancelled,
			g.Title)
		for _, t := range resp.Tasks {
			extra := ""
			if t.WaitingReason != "" {
				extra = " (" + t.WaitingReason + ")"
			}
			fmt.Printf("  %-12s %-16s %-12s %-14s %s%s\n", t.ID, t.Status, t.Type, t.AssignedBotID, t.Title, extra)
		}
		return nil

	case "approve", "update", "cancel", "archive":
		return fmt.Errorf(
			"task-group %s is a privileged Owner mutation and is intentionally disabled on the unauthenticated local socket.\n"+
				"Please use the Ed25519-signed controls in the Hydra Web Tasks tab instead",
			sub,
		)

	default:
		return fmt.Errorf("unknown task-group subcommand %q", sub)
	}
}

func runTaskCmd(c *cliClient, sub string, args []string) error {
	switch sub {
	case "create":
		fs := flag.NewFlagSet("task create", flag.ExitOnError)
		typ := fs.String("type", "", "Task type")
		title := fs.String("title", "", "Task title")
		proj := fs.String("project", "", "Project path")
		taskGroupID := fs.String("task-group", "", "Optional task group ID")
		botID := fs.String("bot", "", "Optional target bot ID")
		body := fs.String("body", "", "Markdown body")
		bodyFile := fs.String("body-file", "", "Read Markdown body from file")
		grantWS := fs.String("grant-workspace", "", "Narrow workspace mode")
		grantApproveComplete := fs.Bool("grant-approval-complete", false, "Require Owner approval on completion")
		model := fs.String("model", "", "Optional runtime model override")
		effort := fs.String("effort", "", "Optional runtime effort override")
		dependsMode := fs.String("depends-mode", "", "Dependency evaluation mode: task | chain")
		jsonFlag := fs.Bool("json", c.asJSON, "JSON output")
		var fields kvList
		var deps kvList
		var chainDeps kvList
		fs.Var(&fields, "field", "Typed field k=v (repeatable)")
		fs.Var(&deps, "depends-on", "Dependency task ID (repeatable)")
		fs.Var(&chainDeps, "depends-on-chain", "Chain-aware dependency task ID; holds task until full upstream causal subtree completes (repeatable)")
		_ = fs.Parse(args)

		if len(deps) > 0 && len(chainDeps) > 0 {
			return fmt.Errorf("--depends-on and --depends-on-chain cannot be combined; use --depends-on-chain only or --depends-on with --depends-mode=chain")
		}
		effDeps := []string(deps)
		effDependsMode := strings.TrimSpace(*dependsMode)
		if len(chainDeps) > 0 {
			if effDependsMode != "" && !strings.EqualFold(effDependsMode, "chain") {
				return fmt.Errorf("--depends-on-chain cannot be combined with --depends-mode=%s", effDependsMode)
			}
			effDeps = []string(chainDeps)
			effDependsMode = "chain"
		}

		bodyMD := *body
		if *bodyFile != "" {
			b, err := os.ReadFile(*bodyFile)
			if err != nil {
				return err
			}
			bodyMD = string(b)
		}
		payload := map[string]any{
			"type":          *typ,
			"title":         *title,
			"project_root":  *proj,
			"target_bot_id": *botID,
			"fields":        parseKVFields(fields),
			"body_md":       bodyMD,
			"depends_on":    effDeps,
		}
		if strings.TrimSpace(*taskGroupID) != "" {
			payload["task_group_id"] = strings.TrimSpace(*taskGroupID)
		}
		if effDependsMode != "" {
			payload["depends_mode"] = effDependsMode
		}
		if *grantWS != "" || *grantApproveComplete {
			grant := map[string]any{}
			if *grantWS != "" {
				grant["workspace_mode"] = *grantWS
			}
			if *grantApproveComplete {
				grant["approval_on_complete"] = true
			}
			payload["permission_grant"] = grant
		}
		if *model != "" || *effort != "" {
			payload["runtime_override"] = map[string]any{"model": *model, "effort": *effort}
		}
		raw, err := c.doJSON(http.MethodPost, "/v1/tasks", payload)
		if err != nil {
			return err
		}
		if *jsonFlag {
			printRawJSON(raw)
		} else {
			var t struct {
				ID     string `json:"id"`
				Status string `json:"status"`
				Type   string `json:"type"`
			}
			_ = json.Unmarshal(raw, &t)
			fmt.Printf("Created task %s (type=%s status=%s)\n", t.ID, t.Type, t.Status)
		}
		return nil

	case "list":
		fs := flag.NewFlagSet("task list", flag.ExitOnError)
		proj := fs.String("project", "", "Project path")
		scope := fs.String("scope", "all", "Scope: all|global|project")
		taskGroupID := fs.String("task-group", "", "Task group ID filter")
		status := fs.String("status", "", "Status filter")
		rootID := fs.String("root", "", "Root ID filter")
		jsonFlag := fs.Bool("json", c.asJSON, "JSON output")
		_ = fs.Parse(args)
		q := url.Values{}
		if *proj != "" {
			q.Set("project", *proj)
		}
		if *scope != "" {
			q.Set("scope", *scope)
		}
		if strings.TrimSpace(*taskGroupID) != "" {
			q.Set("task_group_id", strings.TrimSpace(*taskGroupID))
		}
		if *status != "" {
			q.Set("status", *status)
		}
		if *rootID != "" {
			q.Set("root_id", *rootID)
		}
		raw, err := c.doJSON(http.MethodGet, "/v1/tasks?"+q.Encode(), nil)
		if err != nil {
			return err
		}
		if *jsonFlag {
			printRawJSON(raw)
			return nil
		}
		var resp struct {
			Tasks []struct {
				ID            string `json:"id"`
				Type          string `json:"type"`
				Status        string `json:"status"`
				WaitingReason string `json:"waiting_reason"`
				AssignedBotID string `json:"assigned_bot_id"`
				Title         string `json:"title"`
			} `json:"tasks"`
		}
		_ = json.Unmarshal(raw, &resp)
		for _, t := range resp.Tasks {
			extra := ""
			if t.WaitingReason != "" {
				extra = " (" + t.WaitingReason + ")"
			}
			fmt.Printf("%-12s %-14s %-12s %-14s %s%s\n", t.ID, t.Status, t.Type, t.AssignedBotID, t.Title, extra)
		}
		return nil

	case "status":
		if len(args) < 1 {
			return fmt.Errorf("usage: hydra task status <task-id>")
		}
		raw, err := c.doJSON(http.MethodGet, "/v1/tasks/"+url.PathEscape(args[0]), nil)
		if err != nil {
			return err
		}
		printRawJSON(raw)
		return nil

	case "trace":
		if len(args) < 1 {
			return fmt.Errorf("usage: hydra task trace <task-id>")
		}
		raw, err := c.doJSON(http.MethodGet, "/v1/tasks/"+url.PathEscape(args[0])+"/trace", nil)
		if err != nil {
			return err
		}
		if c.asJSON {
			printRawJSON(raw)
			return nil
		}
		var resp struct {
			Events []struct {
				Seq     int    `json:"seq"`
				Kind    string `json:"kind"`
				Summary string `json:"summary"`
			} `json:"events"`
		}
		_ = json.Unmarshal(raw, &resp)
		for _, ev := range resp.Events {
			fmt.Printf("#%-3d [%-9s] %s\n", ev.Seq, ev.Kind, ev.Summary)
		}
		return nil

	case "cancel", "retry", "resume", "archive":
		return fmt.Errorf(
			"task %s is a privileged Owner mutation and is intentionally disabled on the unauthenticated local socket.\n"+
				"Please use the Ed25519-signed controls in the Hydra Web Tasks tab instead",
			sub,
		)

	case "metrics":
		fs := flag.NewFlagSet("task metrics", flag.ExitOnError)
		proj := fs.String("project", "", "Project path")
		_ = fs.Parse(args)
		q := ""
		if *proj != "" {
			q = "?project=" + url.QueryEscape(*proj)
		}
		raw, err := c.doJSON(http.MethodGet, "/v1/tasks/metrics"+q, nil)
		if err != nil {
			return err
		}
		printRawJSON(raw)
		return nil

	case "progress":
		fs := flag.NewFlagSet("task progress", flag.ExitOnError)
		msg := fs.String("message", "", "Progress message")
		_ = fs.Parse(args)
		raw, err := c.doJSON(http.MethodPost, "/v1/run/progress", map[string]any{"message": *msg})
		if err != nil {
			return err
		}
		if c.asJSON {
			printRawJSON(raw)
		}
		return nil

	case "emit":
		fs := flag.NewFlagSet("task emit", flag.ExitOnError)
		typ := fs.String("type", "", "Downstream task type")
		title := fs.String("title", "", "Title")
		body := fs.String("body", "", "Body markdown")
		bodyFile := fs.String("body-file", "", "Read body markdown from file")
		var fields kvList
		fs.Var(&fields, "field", "Typed field k=v (repeatable)")
		_ = fs.Parse(args)
		bodyMD := *body
		if *bodyFile != "" {
			b, err := os.ReadFile(*bodyFile)
			if err != nil {
				return err
			}
			bodyMD = string(b)
		}
		raw, err := c.doJSON(http.MethodPost, "/v1/run/emit", map[string]any{
			"type":    *typ,
			"title":   *title,
			"fields":  parseKVFields(fields),
			"body_md": bodyMD,
		})
		if err != nil {
			return err
		}
		printRawJSON(raw)
		return nil

	case "ask":
		fs := flag.NewFlagSet("task ask", flag.ExitOnError)
		prompt := fs.String("prompt", "", "Question or decision summary")
		var opts kvList
		fs.Var(&opts, "option", "Selectable option label (repeatable)")
		_ = fs.Parse(args)
		raw, err := c.doJSON(http.MethodPost, "/v1/run/ask", map[string]any{
			"prompt":  *prompt,
			"options": []string(opts),
		})
		if err != nil {
			return err
		}
		printRawJSON(raw)
		return nil

	case "complete":
		fs := flag.NewFlagSet("task complete", flag.ExitOnError)
		summary := fs.String("summary", "", "Completion summary")
		var delivs kvList
		fs.Var(&delivs, "deliverable", "Deliverable k=v (repeatable)")
		_ = fs.Parse(args)
		raw, err := c.doJSON(http.MethodPost, "/v1/run/complete", map[string]any{
			"summary":      *summary,
			"deliverables": parseKVStrings(delivs),
		})
		if err != nil {
			return err
		}
		printRawJSON(raw)
		return nil

	default:
		return fmt.Errorf("unknown task subcommand %q", sub)
	}
}

func runWorktreeCmd(c *cliClient, sub string, args []string) error {
	switch sub {
	case "list":
		fs := flag.NewFlagSet("worktree list", flag.ExitOnError)
		proj := fs.String("project", "", "Project path")
		_ = fs.Parse(args)
		q := ""
		if *proj != "" {
			q = "?project=" + url.QueryEscape(*proj)
		}
		raw, err := c.doJSON(http.MethodGet, "/v1/worktrees"+q, nil)
		if err != nil {
			return err
		}
		printRawJSON(raw)
		return nil
	case "cleanup":
		return fmt.Errorf(
			"worktree cleanup is a privileged Owner mutation and is intentionally disabled on the unauthenticated local socket.\n" +
				"Please clean up managed worktrees via the Ed25519-signed Worktrees tab in the Hydra Web Tasks UI",
		)
	default:
		return fmt.Errorf("unknown worktree subcommand %q", sub)
	}
}
