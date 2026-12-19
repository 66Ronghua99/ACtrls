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
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	coworkerHeaderRoomToken  = "X-Hydra-Room-Token"
	coworkerHeaderRoomID     = "X-Hydra-Room-Id"
	coworkerHeaderCoworkerID = "X-Hydra-Coworker-Id"
)

type coworkerClient struct {
	sockPath   string
	roomID     string
	coworkerID string
	roomToken  string
	asJSON     bool
	stdout     io.Writer
	stdin      io.Reader
	hc         *http.Client
}

func defaultCoworkerSockPath() string {
	if env := strings.TrimSpace(os.Getenv("HYDRA_COWORKER_SOCK")); env != "" {
		return env
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".hydra", "coworker.sock")
}

func newCoworkerClient(sockPath, roomID, coworkerID, roomToken string, asJSON bool, stdout io.Writer, stdin io.Reader) *coworkerClient {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stdin == nil {
		stdin = os.Stdin
	}
	maxWait := dialRetryMaxWait()
	return &coworkerClient{
		sockPath:   sockPath,
		roomID:     roomID,
		coworkerID: coworkerID,
		roomToken:  roomToken,
		asJSON:     asJSON,
		stdout:     stdout,
		stdin:      stdin,
		hc: &http.Client{
			Timeout: 2 * time.Minute,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return dialUnixWithRetry(ctx, sockPath, maxWait)
				},
			},
		},
	}
}

func (c *coworkerClient) doPost(path string, body any) ([]byte, error) {
	if strings.TrimSpace(c.roomID) == "" {
		return nil, fmt.Errorf("workroom id is required (set --room or HYDRA_WORKROOM_ID)")
	}
	if strings.TrimSpace(c.coworkerID) == "" {
		return nil, fmt.Errorf("coworker id is required (set --coworker or HYDRA_COWORKER_ID)")
	}
	if strings.TrimSpace(c.roomToken) == "" {
		return nil, fmt.Errorf("room token is required (set --token-file, --token, HYDRA_ROOM_TOKEN_FILE, or HYDRA_ROOM_TOKEN)")
	}

	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(http.MethodPost, "http://unix"+path, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(coworkerHeaderRoomToken, c.roomToken)
	req.Header.Set(coworkerHeaderRoomID, c.roomID)
	req.Header.Set(coworkerHeaderCoworkerID, c.coworkerID)

	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("connect to coworker socket (%s): %w", c.sockPath, err)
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

func (c *coworkerClient) writeRawJSON(raw []byte) {
	var buf bytes.Buffer
	if json.Indent(&buf, raw, "", "  ") == nil {
		fmt.Fprintln(c.stdout, buf.String())
		return
	}
	fmt.Fprintln(c.stdout, string(raw))
}

type coworkerGlobalOverrides struct {
	sockSet      bool
	sock         string
	tokenFileSet bool
	tokenFile    string
	tokenSet     bool
	token        string
	asJSON       bool
	stdout       io.Writer
	stdin        io.Reader
}

func runCoworkerCmd(args []string, overrides coworkerGlobalOverrides) error {
	fs := flag.NewFlagSet("coworker", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	defaultSock := defaultCoworkerSockPath()
	if overrides.sockSet && strings.TrimSpace(overrides.sock) != "" {
		defaultSock = strings.TrimSpace(overrides.sock)
	}
	defaultTokenFile := strings.TrimSpace(os.Getenv("HYDRA_ROOM_TOKEN_FILE"))
	if overrides.tokenFileSet && strings.TrimSpace(overrides.tokenFile) != "" {
		defaultTokenFile = strings.TrimSpace(overrides.tokenFile)
	}
	defaultToken := strings.TrimSpace(os.Getenv("HYDRA_ROOM_TOKEN"))
	if overrides.tokenSet && strings.TrimSpace(overrides.token) != "" {
		defaultToken = strings.TrimSpace(overrides.token)
	}

	sock := fs.String("sock", defaultSock, "Path to coworker Unix socket")
	room := fs.String("room", strings.TrimSpace(os.Getenv("HYDRA_WORKROOM_ID")), "Workroom ID")
	coworkerID := fs.String("coworker", strings.TrimSpace(os.Getenv("HYDRA_COWORKER_ID")), "Coworker ID")
	tokenFile := fs.String("token-file", defaultTokenFile, "Path to 0600 room token file")
	token := fs.String("token", defaultToken, "Workroom auth token")
	asJSON := fs.Bool("json", overrides.asJSON, "JSON output")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	rem := fs.Args()
	if len(rem) < 1 {
		return fmt.Errorf("usage: hydra coworker <send|inbox|refresh|memory|idle|complete> [flags]")
	}

	resolvedToken := strings.TrimSpace(*token)
	if tf := strings.TrimSpace(*tokenFile); tf != "" {
		b, err := os.ReadFile(tf)
		if err != nil {
			return fmt.Errorf("read --token-file: %w", err)
		}
		resolvedToken = strings.TrimSpace(string(b))
	}

	cc := newCoworkerClient(
		strings.TrimSpace(*sock),
		strings.TrimSpace(*room),
		strings.TrimSpace(*coworkerID),
		resolvedToken,
		*asJSON,
		overrides.stdout,
		overrides.stdin,
	)

	sub := rem[0]
	subArgs := rem[1:]
	switch sub {
	case "send":
		return cc.cmdSend(subArgs)
	case "inbox":
		return cc.cmdInbox(subArgs)
	case "refresh":
		return cc.cmdRefresh(subArgs)
	case "memory":
		return cc.cmdMemory(subArgs)
	case "idle":
		return cc.cmdIdle(subArgs)
	case "complete":
		return cc.cmdComplete(subArgs)
	default:
		return fmt.Errorf("unknown coworker subcommand %q (expected send, inbox, refresh, memory, idle, or complete)", sub)
	}
}

func parseRecipientList(items []string) []string {
	var out []string
	seen := make(map[string]struct{})
	for _, item := range items {
		for _, part := range strings.Split(item, ",") {
			p := strings.TrimSpace(part)
			if p == "" {
				continue
			}
			if _, ok := seen[p]; ok {
				continue
			}
			seen[p] = struct{}{}
			out = append(out, p)
		}
	}
	return out
}

func isStdinPiped(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return true
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return (info.Mode() & os.ModeCharDevice) == 0
}

func (c *coworkerClient) cmdSend(args []string) error {
	fs := flag.NewFlagSet("coworker send", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var toItems kvList
	fs.Var(&toItems, "to", "Recipient(s): @id[,@id|@all|@lead|@owner]")
	refMsgID := fs.Int64("ref", 0, "Referenced message ID")
	kind := fs.String("kind", "message", "Message kind: message|handoff|escalation")
	body := fs.String("body", "", "Message body (Markdown)")
	bodyFile := fs.String("body-file", "", "Read message body from file ('-' for stdin)")
	jsonFlag := fs.Bool("json", c.asJSON, "JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}

	recipients := parseRecipientList(toItems)
	if len(recipients) == 0 {
		return fmt.Errorf("--to is required (e.g. --to @all or --to @owner)")
	}

	msgBody := *body
	if strings.TrimSpace(*bodyFile) != "" {
		var (
			b   []byte
			err error
		)
		if strings.TrimSpace(*bodyFile) == "-" {
			b, err = io.ReadAll(c.stdin)
		} else {
			b, err = os.ReadFile(strings.TrimSpace(*bodyFile))
		}
		if err != nil {
			return fmt.Errorf("read --body-file: %w", err)
		}
		msgBody = string(b)
	} else if strings.TrimSpace(msgBody) == "" && fs.NArg() > 0 {
		msgBody = strings.Join(fs.Args(), " ")
	} else if strings.TrimSpace(msgBody) == "" && isStdinPiped(c.stdin) {
		b, err := io.ReadAll(c.stdin)
		if err != nil {
			return fmt.Errorf("read stdin: %w", err)
		}
		msgBody = string(b)
	}

	msgBody = strings.TrimSpace(msgBody)
	if msgBody == "" {
		return fmt.Errorf("message body is required (pass positional text, --body, --body-file, or stdin)")
	}

	payload := map[string]any{
		"to":   recipients,
		"kind": strings.TrimSpace(*kind),
		"body": msgBody,
	}
	if *refMsgID > 0 {
		payload["ref_msg_id"] = *refMsgID
	}

	raw, err := c.doPost("/v1/coworker/send", payload)
	if err != nil {
		return err
	}
	if *jsonFlag {
		c.writeRawJSON(raw)
		return nil
	}

	var resp struct {
		OK            bool  `json:"ok"`
		MessageID     int64 `json:"message_id"`
		UnreadCount   int   `json:"unread_count"`
		UnreadPreview []struct {
			ID         int64  `json:"id"`
			SenderType string `json:"sender_type"`
			SenderID   string `json:"sender_id"`
			Kind       string `json:"kind"`
			Preview    string `json:"preview"`
		} `json:"unread_preview"`
	}
	_ = json.Unmarshal(raw, &resp)
	fmt.Fprintf(c.stdout, "Sent message #%d to %s\n", resp.MessageID, strings.Join(recipients, ", "))
	if resp.UnreadCount > 0 {
		fmt.Fprintf(c.stdout, "\n[Inbox Notice: %d unread message(s) waiting — run `hydra coworker inbox` to read]\n", resp.UnreadCount)
		for _, p := range resp.UnreadPreview {
			fmt.Fprintf(c.stdout, "  #%d [%s] %s:%s — %s\n", p.ID, p.Kind, p.SenderType, p.SenderID, p.Preview)
		}
	}
	return nil
}

func (c *coworkerClient) cmdInbox(args []string) error {
	fs := flag.NewFlagSet("coworker inbox", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	peek := fs.Bool("peek", false, "Read unread messages without advancing watermark")
	limit := fs.Int("limit", 0, "Maximum number of messages to return")
	jsonFlag := fs.Bool("json", c.asJSON, "JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}

	payload := map[string]any{
		"peek": *peek,
	}
	if *limit > 0 {
		payload["limit"] = *limit
	}
	raw, err := c.doPost("/v1/coworker/inbox", payload)
	if err != nil {
		return err
	}
	if *jsonFlag {
		c.writeRawJSON(raw)
		return nil
	}

	var resp struct {
		OK       bool `json:"ok"`
		Messages []struct {
			ID         int64    `json:"id"`
			SenderType string   `json:"sender_type"`
			SenderID   string   `json:"sender_id"`
			Recipients []string `json:"recipients"`
			Kind       string   `json:"kind"`
			BodyMD     string   `json:"body_md"`
			CreatedAt  int64    `json:"created_at"`
		} `json:"messages"`
		LastReadMsgID int64 `json:"last_read_msg_id"`
	}
	_ = json.Unmarshal(raw, &resp)
	if len(resp.Messages) == 0 {
		fmt.Fprintln(c.stdout, "Inbox is empty.")
		return nil
	}
	fmt.Fprintf(c.stdout, "Inbox (%d message(s), last_read_msg_id=%d):\n", len(resp.Messages), resp.LastReadMsgID)
	for _, m := range resp.Messages {
		fmt.Fprintf(c.stdout, "\n--- #%d [%s] from %s:%s -> [%s] ---\n%s\n",
			m.ID, m.Kind, m.SenderType, m.SenderID, strings.Join(m.Recipients, ", "), strings.TrimSpace(m.BodyMD))
	}
	return nil
}

func (c *coworkerClient) cmdRefresh(args []string) error {
	fs := flag.NewFlagSet("coworker refresh", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	summary := fs.String("summary", "", "Handoff summary for the refreshed session")
	summaryFile := fs.String("summary-file", "", "Read handoff summary from file ('-' for stdin)")
	continuePrompt := fs.String("continue", "", "Optional prompt to resume immediately after refresh")
	jsonFlag := fs.Bool("json", c.asJSON, "JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}

	sum := *summary
	if sf := strings.TrimSpace(*summaryFile); sf != "" {
		var (
			b   []byte
			err error
		)
		if sf == "-" {
			b, err = io.ReadAll(c.stdin)
		} else {
			b, err = os.ReadFile(sf)
		}
		if err != nil {
			return fmt.Errorf("read --summary-file: %w", err)
		}
		sum = string(b)
	} else if strings.TrimSpace(sum) == "" && isStdinPiped(c.stdin) {
		b, err := io.ReadAll(c.stdin)
		if err != nil {
			return fmt.Errorf("read stdin: %w", err)
		}
		sum = string(b)
	}
	sum = strings.TrimSpace(sum)
	if sum == "" {
		return fmt.Errorf("--summary is required")
	}
	payload := map[string]any{
		"summary": sum,
	}
	if cont := strings.TrimSpace(*continuePrompt); cont != "" {
		payload["continue_prompt"] = cont
	}
	raw, err := c.doPost("/v1/coworker/refresh", payload)
	if err != nil {
		return err
	}
	if *jsonFlag {
		c.writeRawJSON(raw)
		return nil
	}
	fmt.Fprintln(c.stdout, "Context refresh scheduled.")
	return nil
}

func (c *coworkerClient) cmdMemory(args []string) error {
	// Support both `hydra coworker memory show` / `append "<note>"` (preamble form)
	// and `hydra coworker memory --show` / `--append "<note>"` (flag form).
	action := ""
	entry := ""
	rest := args
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		switch strings.ToLower(strings.TrimSpace(rest[0])) {
		case "show":
			action = "show"
			rest = rest[1:]
		case "append":
			action = "append"
			rest = rest[1:]
		}
	}

	fs := flag.NewFlagSet("coworker memory", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	showFlag := fs.Bool("show", false, "Show current MEMORY.md")
	appendFlag := fs.String("append", "", "Append note to MEMORY.md")
	jsonFlag := fs.Bool("json", c.asJSON, "JSON output")
	if err := fs.Parse(rest); err != nil {
		return err
	}

	if *appendFlag != "" {
		action = "append"
		entry = *appendFlag
	} else if *showFlag {
		action = "show"
	}
	if action == "append" && strings.TrimSpace(entry) == "" && fs.NArg() > 0 {
		entry = strings.Join(fs.Args(), " ")
	}
	if action == "" {
		action = "show"
	}
	if action == "append" && strings.TrimSpace(entry) == "" {
		return fmt.Errorf("memory append requires a non-empty note")
	}

	payload := map[string]any{
		"action": action,
	}
	if action == "append" {
		payload["entry"] = entry
	}
	raw, err := c.doPost("/v1/coworker/memory", payload)
	if err != nil {
		return err
	}
	if *jsonFlag {
		c.writeRawJSON(raw)
		return nil
	}
	var resp struct {
		OK       bool   `json:"ok"`
		MemoryMD string `json:"memory_md"`
	}
	_ = json.Unmarshal(raw, &resp)
	if action == "append" {
		fmt.Fprintln(c.stdout, "Memory updated.")
		return nil
	}
	if resp.MemoryMD != "" {
		fmt.Fprint(c.stdout, resp.MemoryMD)
		if !strings.HasSuffix(resp.MemoryMD, "\n") {
			fmt.Fprintln(c.stdout)
		}
	} else {
		fmt.Fprintln(c.stdout, "(MEMORY.md is empty)")
	}
	return nil
}

func (c *coworkerClient) cmdIdle(args []string) error {
	fs := flag.NewFlagSet("coworker idle", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	note := fs.String("note", "", "Optional idle note")
	jsonFlag := fs.Bool("json", c.asJSON, "JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}

	payload := map[string]any{}
	if n := strings.TrimSpace(*note); n != "" {
		payload["note"] = n
	}
	raw, err := c.doPost("/v1/coworker/idle", payload)
	if err != nil {
		return err
	}
	if *jsonFlag {
		c.writeRawJSON(raw)
		return nil
	}
	fmt.Fprintln(c.stdout, "Marked idle.")
	return nil
}

func (c *coworkerClient) cmdComplete(args []string) error {
	fs := flag.NewFlagSet("coworker complete", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	summary := fs.String("summary", "", "Completion summary for the Workroom")
	summaryFile := fs.String("summary-file", "", "Read completion summary from file ('-' for stdin)")
	jsonFlag := fs.Bool("json", c.asJSON, "JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}

	sum := *summary
	if sf := strings.TrimSpace(*summaryFile); sf != "" {
		var (
			b   []byte
			err error
		)
		if sf == "-" {
			b, err = io.ReadAll(c.stdin)
		} else {
			b, err = os.ReadFile(sf)
		}
		if err != nil {
			return fmt.Errorf("read --summary-file: %w", err)
		}
		sum = string(b)
	} else if strings.TrimSpace(sum) == "" && fs.NArg() > 0 {
		sum = strings.Join(fs.Args(), " ")
	} else if strings.TrimSpace(sum) == "" && isStdinPiped(c.stdin) {
		b, err := io.ReadAll(c.stdin)
		if err != nil {
			return fmt.Errorf("read stdin: %w", err)
		}
		sum = string(b)
	}
	sum = strings.TrimSpace(sum)
	if sum == "" {
		return fmt.Errorf("--summary is required")
	}

	raw, err := c.doPost("/v1/coworker/complete", map[string]any{
		"summary": sum,
	})
	if err != nil {
		return err
	}
	if *jsonFlag {
		c.writeRawJSON(raw)
		return nil
	}
	fmt.Fprintf(c.stdout, "Workroom %s marked completed.\n", c.roomID)
	return nil
}
