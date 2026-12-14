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
	"strings"
	"time"

	"github.com/cory/actrls/internal/version"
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

func defaultSockPath() string {
	if env := strings.TrimSpace(os.Getenv("ACTRL_SOCK")); env != "" {
		return env
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".actrl", "run", "control.sock")
}

func newCLIClient(sockPath, token string, asJSON bool) *cliClient {
	return &cliClient{
		sockPath: sockPath,
		token:    token,
		asJSON:   asJSON,
		hc: &http.Client{
			Timeout: 10 * time.Minute,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", sockPath)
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
	fmt.Fprintf(os.Stderr, `actrl — Local CLI for ACtrls Autonomous Bots & Typed Task Hub

Global flags (before subcommand):
  --sock <path>        Path to agent-server Unix socket (default: $ACTRL_SOCK or ~/.actrl/run/control.sock)
  --token-file <path>  Path to 0600 Bot run token file (recommended over --token)
  --token <token>      Bot run token (default: $ACTRL_RUN_TOKEN)
  --json               Emit raw JSON output

Commands:
  bot list [--project <path>]
  bot init --pack <solo|dev-pr-flow|cron-ops|pr-ci-hardened> [--project <path>]
  bot validate [--project <path>]
  bot memory <bot-id> [--project <path>]

  task-type list [--project <path>]

  task create --type <type> --title <title> [--project <path>] [--bot <id>]
              [--field k=v]... [--body <md> | --body-file <path>]
              [--depends-on <id>]... [--depends-mode <task|chain>] [--depends-on-chain <id>]...
              [--grant-workspace <mode>] [--grant-approval-complete]
              [--model <id>] [--effort <low|medium|high|xhigh>]
  task list [--project <path>] [--scope <all|global|project>] [--status <s>] [--root <id>]
  task status <task-id>
  task trace <task-id>
  task metrics [--project <path>]

  Bot run-control commands (require --token-file, --token, or $ACTRL_RUN_TOKEN):
  task progress --message <text>
  task emit --type <type> --title <title> [--field k=v]... [--body <md> | --body-file <path>]
  task ask --prompt <text> [--option <label>]...
  task complete --summary <text> [--deliverable k=v]...

  worktree list [--project <path>]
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

func main() {
	globalFS := flag.NewFlagSet("actrl", flag.ContinueOnError)
	sock := globalFS.String("sock", defaultSockPath(), "Unix socket path")
	tokenFile := globalFS.String("token-file", strings.TrimSpace(os.Getenv("ACTRL_RUN_TOKEN_FILE")), "Path to Bot run token file")
	token := globalFS.String("token", strings.TrimSpace(os.Getenv("ACTRL_RUN_TOKEN")), "Bot run token")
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
			fmt.Println("No bots registered. Run `actrl bot init --pack solo` or `actrl bot init --pack dev-pr-flow` to initialize.")
			return nil
		}
		for _, b := range resp.Bots {
			fmt.Printf("%-16s [%s] trust=%-9s enabled=%-5v cli=%s(%s/%s) accepts=%v emits=%v\n",
				b.ID, b.ProjectName, b.TrustStatus, b.Enabled, b.Runtime.CLI, b.Runtime.Model, b.Runtime.Effort, b.Accepts, b.Emits)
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
			return fmt.Errorf("usage: actrl bot memory <bot-id> [--project <path>]")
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

func runTaskCmd(c *cliClient, sub string, args []string) error {
	switch sub {
	case "create":
		fs := flag.NewFlagSet("task create", flag.ExitOnError)
		typ := fs.String("type", "", "Task type")
		title := fs.String("title", "", "Task title")
		proj := fs.String("project", "", "Project path")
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
				AssignedBotID string `json:"assigned_bot_id"`
				Title         string `json:"title"`
			} `json:"tasks"`
		}
		_ = json.Unmarshal(raw, &resp)
		for _, t := range resp.Tasks {
			fmt.Printf("%-12s %-14s %-12s %-14s %s\n", t.ID, t.Status, t.Type, t.AssignedBotID, t.Title)
		}
		return nil

	case "status":
		if len(args) < 1 {
			return fmt.Errorf("usage: actrl task status <task-id>")
		}
		raw, err := c.doJSON(http.MethodGet, "/v1/tasks/"+url.PathEscape(args[0]), nil)
		if err != nil {
			return err
		}
		printRawJSON(raw)
		return nil

	case "trace":
		if len(args) < 1 {
			return fmt.Errorf("usage: actrl task trace <task-id>")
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
				"Please use the Ed25519-signed controls in the ACtrls Web Tasks tab instead",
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
				"Please clean up managed worktrees via the Ed25519-signed Worktrees tab in the ACtrls Web Tasks UI",
		)
	default:
		return fmt.Errorf("unknown worktree subcommand %q", sub)
	}
}
