package tmux

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cory/actrls/internal/agent/config"
)

// PaneInfo describes a single tmux pane and the minimum idle time of clients attached to its session.
type PaneInfo struct {
	PaneID         string
	PanePID        int
	SessionName    string
	CurrentCommand string
	CurrentPath    string
	Attached       bool
	ClientIdleSec  int64
	BoundSessionID string
}

var allowedQuickKeys = map[string]string{
	"y":     "y",
	"n":     "n",
	"Enter": "Enter",
	"C-c":   "C-c",
}

// Bridge interacts with a local tmux server to inspect panes and inject bounded control inputs.
type Bridge struct {
	bufSeq atomic.Uint64
}

// NewBridge returns a new tmux Bridge.
func NewBridge() *Bridge { return &Bridge{} }

// Available reports whether the tmux binary is available in PATH.
func (b *Bridge) Available() bool {
	_, err := exec.LookPath("tmux")
	return err == nil
}

// SanitizeWindowName normalizes a tmux window label to safe ASCII characters.
func SanitizeWindowName(name string) string {
	var sb strings.Builder
	for i := 0; i < len(name) && sb.Len() < 40; i++ {
		ch := name[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' {
			sb.WriteByte(ch)
		} else {
			sb.WriteByte('-')
		}
	}
	out := strings.Trim(sb.String(), "-")
	if out == "" {
		return "agent"
	}
	return out
}

// SpawnWindow creates a detached tmux window inside sessionName (creating the
// detached session on demand) executing bin directly with args (zero shell).
// Returns the newly allocated pane ID (e.g. "%12").
func (b *Bridge) SpawnWindow(ctx context.Context, sessionName, windowName, workDir, bin string, args []string) (string, error) {
	if err := config.ValidateTmuxSessionName(sessionName); err != nil {
		return "", err
	}
	workDir = strings.TrimSpace(workDir)
	if workDir == "" || !filepath.IsAbs(workDir) {
		return "", fmt.Errorf("workDir must be an absolute path")
	}
	bin = strings.TrimSpace(bin)
	if bin == "" || strings.ContainsAny(bin, "\x00\r\n") {
		return "", fmt.Errorf("invalid binary name")
	}
	for _, a := range args {
		if strings.ContainsRune(a, 0) {
			return "", fmt.Errorf("argument must not contain NUL byte")
		}
	}
	winName := SanitizeWindowName(windowName)

	// In tmux 3.x, passing a single command argument causes tmux to run it via `/bin/sh -c`.
	// Always pass >=2 command arguments (using `env -- <bin>` when args is empty) so tmux
	// invokes execvp directly with zero shell interpretation.
	cmdArgs := make([]string, 0, len(args)+3)
	if len(args) == 0 {
		cmdArgs = append(cmdArgs, "env", "--", bin)
	} else {
		cmdArgs = append(cmdArgs, bin)
		cmdArgs = append(cmdArgs, args...)
	}

	runNewWindow := func() (string, error) {
		argv := []string{"new-window", "-d", "-P", "-F", "#{pane_id}", "-t", "=" + sessionName, "-c", workDir, "-n", winName, "--"}
		argv = append(argv, cmdArgs...)
		out, err := exec.CommandContext(ctx, "tmux", argv...).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("tmux new-window: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		paneID := strings.TrimSpace(string(out))
		if err := ValidatePaneID(paneID); err != nil {
			return "", fmt.Errorf("tmux new-window returned invalid pane id %q: %w", paneID, err)
		}
		return paneID, nil
	}

	runNewSession := func() (string, error) {
		argv := []string{"new-session", "-d", "-P", "-F", "#{pane_id}", "-s", sessionName, "-c", workDir, "-n", winName, "--"}
		argv = append(argv, cmdArgs...)
		out, err := exec.CommandContext(ctx, "tmux", argv...).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("tmux new-session: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		paneID := strings.TrimSpace(string(out))
		if err := ValidatePaneID(paneID); err != nil {
			return "", fmt.Errorf("tmux new-session returned invalid pane id %q: %w", paneID, err)
		}
		return paneID, nil
	}

	if err := exec.CommandContext(ctx, "tmux", "has-session", "-t", "="+sessionName).Run(); err == nil {
		if paneID, winErr := runNewWindow(); winErr == nil {
			return paneID, nil
		}
	}
	paneID, err := runNewSession()
	if err == nil {
		return paneID, nil
	}
	if strings.Contains(strings.ToLower(err.Error()), "duplicate session") {
		return runNewWindow()
	}
	return "", err
}

// KillWindow closes paneID ONLY after verifying it belongs to expectedSession.
// Returns nil if the pane no longer exists.
func (b *Bridge) KillWindow(ctx context.Context, expectedSession, paneID string) error {
	if err := config.ValidateTmuxSessionName(expectedSession); err != nil {
		return err
	}
	if err := ValidatePaneID(paneID); err != nil {
		return err
	}
	out, err := exec.CommandContext(ctx, "tmux", "display-message", "-p", "-t", paneID, "#{session_name}").CombinedOutput()
	if err != nil {
		lower := strings.ToLower(string(out))
		if strings.Contains(lower, "can't find pane") || strings.Contains(lower, "no server running") || strings.Contains(lower, "no such file") {
			return nil
		}
		return fmt.Errorf("tmux inspect pane %s: %v (%s)", paneID, err, strings.TrimSpace(string(out)))
	}
	actualSession := strings.TrimSpace(string(out))
	if actualSession != expectedSession {
		return fmt.Errorf("refusing to kill pane %s in session %q (expected %q)", paneID, actualSession, expectedSession)
	}
	killOut, killErr := exec.CommandContext(ctx, "tmux", "kill-window", "-t", paneID).CombinedOutput()
	if killErr != nil {
		lower := strings.ToLower(string(killOut))
		if strings.Contains(lower, "can't find") || strings.Contains(lower, "no server running") {
			return nil
		}
		return fmt.Errorf("tmux kill-window %s: %v (%s)", paneID, killErr, strings.TrimSpace(string(killOut)))
	}
	return nil
}

// ListPanes lists all live tmux panes along with per-session attached client idle times.
// If tmux is not installed or no server is running, it returns (nil, nil).
func (b *Bridge) ListPanes(ctx context.Context) ([]PaneInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		return nil, nil
	}
	clientIdle := b.clientIdleBySession(ctx)
	out, err := exec.CommandContext(ctx, "tmux", "list-panes", "-a", "-F",
		"#{pane_id}\t#{session_name}\t#{pane_current_command}\t#{pane_current_path}\t#{session_attached}\t#{pane_pid}",
	).Output()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, nil
	}
	panes := parsePaneList(string(out), clientIdle)
	b.enrichBoundSessionIDs(ctx, panes)
	return panes, nil
}

func (b *Bridge) clientIdleBySession(ctx context.Context) map[string]int64 {
	res := make(map[string]int64)
	out, err := exec.CommandContext(ctx, "tmux", "list-clients", "-F", "#{session_name}\t#{client_activity}").Output()
	if err != nil {
		return res
	}
	now := time.Now().Unix()
	for _, line := range strings.Split(strings.TrimRight(string(out), "\r\n"), "\n") {
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) != 2 {
			continue
		}
		ts, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
		if err != nil {
			continue
		}
		idle := now - ts
		if idle < 0 {
			idle = 0
		}
		if prev, ok := res[parts[0]]; !ok || idle < prev {
			res[parts[0]] = idle
		}
	}
	return res
}

func parsePaneList(raw string, clientIdle map[string]int64) []PaneInfo {
	var panes []PaneInfo
	for _, line := range strings.Split(strings.TrimRight(raw, "\r\n"), "\n") {
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) != 5 && len(parts) != 6 {
			continue
		}
		if err := ValidatePaneID(parts[0]); err != nil {
			continue
		}
		attached := parts[4] != "0" && parts[4] != ""
		idle, ok := clientIdle[parts[1]]
		if !ok {
			idle = 999999
		}
		var panePID int
		if len(parts) == 6 {
			if parsed, err := strconv.Atoi(strings.TrimSpace(parts[5])); err == nil && parsed > 0 {
				panePID = parsed
			}
		}
		panes = append(panes, PaneInfo{
			PaneID:         parts[0],
			PanePID:        panePID,
			SessionName:    parts[1],
			CurrentCommand: parts[2],
			CurrentPath:    parts[3],
			Attached:       attached,
			ClientIdleSec:  idle,
		})
	}
	return panes
}

type procEntry struct {
	pid  int
	ppid int
	args string
}

func (b *Bridge) enrichBoundSessionIDs(ctx context.Context, panes []PaneInfo) {
	hasPID := false
	for _, p := range panes {
		if p.PanePID > 0 {
			hasPID = true
			break
		}
	}
	if !hasPID {
		return
	}
	out, err := exec.CommandContext(ctx, "ps", "-eo", "pid=,ppid=,args=").Output()
	if err != nil {
		return
	}
	resolvePaneSessionIDs(panes, parseProcessTable(string(out)))
}

func parseProcessTable(raw string) []procEntry {
	var entries []procEntry
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ppid, err2 := strconv.Atoi(fields[1])
		if err1 != nil || err2 != nil || pid <= 0 {
			continue
		}
		// Preserve remainder as args string.
		idx := strings.Index(line, fields[0])
		rest := strings.TrimSpace(line[idx+len(fields[0]):])
		idx2 := strings.Index(rest, fields[1])
		args := strings.TrimSpace(rest[idx2+len(fields[1]):])
		entries = append(entries, procEntry{pid: pid, ppid: ppid, args: args})
	}
	return entries
}

func resolvePaneSessionIDs(panes []PaneInfo, procs []procEntry) {
	byPID := make(map[int]procEntry, len(procs))
	children := make(map[int][]int, len(procs))
	for _, pr := range procs {
		byPID[pr.pid] = pr
		children[pr.ppid] = append(children[pr.ppid], pr.pid)
	}
	for i := range panes {
		p := &panes[i]
		if p.PanePID <= 0 || p.BoundSessionID != "" {
			continue
		}
		// BFS over pane process and its descendants.
		queue := []int{p.PanePID}
		visited := map[int]bool{p.PanePID: true}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			if pr, ok := byPID[cur]; ok && matchesPaneCommand(pr.args, p.CurrentCommand) {
				if sid := ExtractSessionIDFromArgs(pr.args); sid != "" {
					p.BoundSessionID = sid
					break
				}
			}
			for _, ch := range children[cur] {
				if !visited[ch] {
					visited[ch] = true
					queue = append(queue, ch)
				}
			}
		}
	}
}

func matchesPaneCommand(args, currentCommand string) bool {
	fields := strings.Fields(args)
	if len(fields) == 0 || currentCommand == "" {
		return false
	}
	base := strings.TrimPrefix(filepath.Base(fields[0]), "-")
	return base == currentCommand
}

// ExtractSessionIDFromArgs extracts an explicit CLI session/conversation ID from a process command line
// for supported CLIs (agy, codex, omp, kimi-code). Returns "" if none is explicitly passed.
// Stops parsing once prompt arguments begin (--, -i=, -p=, --prompt-interactive, --print, --prompt)
// so words inside a user prompt can never spoof a session binding.
func ExtractSessionIDFromArgs(args string) string {
	tokens := strings.Fields(args)
	if len(tokens) < 2 {
		return ""
	}
	for i := 1; i < len(tokens); i++ {
		tok := tokens[i]
		// Stop before positional/prompt text so prompt words cannot spoof session IDs.
		// Note: bare `-p` is a boolean flag in `omp -p --mode=json -r <id> -- <prompt>`,
		// so only inline `-p=`/`--print=`/`--prompt=` and `-i`/`--prompt-interactive` stop scanning.
		if tok == "--" ||
			tok == "-i" || tok == "--prompt-interactive" ||
			strings.HasPrefix(tok, "-i=") || strings.HasPrefix(tok, "--prompt-interactive=") ||
			strings.HasPrefix(tok, "-p=") || strings.HasPrefix(tok, "--print=") || strings.HasPrefix(tok, "--prompt=") {
			return ""
		}
		for _, prefix := range []string{"--conversation=", "--resume=", "-r=", "--session=", "-S="} {
			if strings.HasPrefix(tok, prefix) {
				val := strings.TrimSpace(strings.TrimPrefix(tok, prefix))
				if isLikelySessionID(val) {
					return val
				}
			}
		}
		switch tok {
		case "--conversation", "--resume", "-r", "--session", "-S":
			if i+1 < len(tokens) && isLikelySessionID(tokens[i+1]) {
				return tokens[i+1]
			}
		case "resume":
			// codex [opts] resume [--] <session_id> [prompt...]
			next := i + 1
			if next < len(tokens) && tokens[next] == "--" {
				next++
			}
			if next < len(tokens) && isLikelySessionID(tokens[next]) {
				return tokens[next]
			}
			return ""
		}
	}
	return ""
}

func isLikelySessionID(val string) bool {
	if val == "" || strings.HasPrefix(val, "-") || strings.ContainsAny(val, "/\\ \t\r\n") {
		return false
	}
	return len(val) >= 2 && len(val) <= 128
}

// ValidatePaneID strictly accepts "%" followed by non-negative ASCII digits only (e.g. "%0", "%42").
func ValidatePaneID(paneID string) error {
	if len(paneID) < 2 || len(paneID) > 20 || paneID[0] != '%' {
		return fmt.Errorf("invalid tmux pane id: %q", paneID)
	}
	for i := 1; i < len(paneID); i++ {
		if paneID[i] < '0' || paneID[i] > '9' {
			return fmt.Errorf("invalid tmux pane id: %q", paneID)
		}
	}
	return nil
}

// SendPrompt injects arbitrary multiline prompt text using a unique named tmux paste buffer + Enter.
func (b *Bridge) SendPrompt(ctx context.Context, paneID, text string) error {
	if err := ValidatePaneID(paneID); err != nil {
		return err
	}
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("prompt text must not be empty")
	}
	bufName := fmt.Sprintf("actrl_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), b.bufSeq.Add(1))
	defer func() {
		delCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = exec.CommandContext(delCtx, "tmux", "delete-buffer", "-b", bufName).Run()
	}()
	loadCmd := exec.CommandContext(ctx, "tmux", "load-buffer", "-b", bufName, "-")
	loadCmd.Stdin = bytes.NewBufferString(text)
	if out, err := loadCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("tmux load-buffer: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.CommandContext(ctx, "tmux", "paste-buffer", "-p", "-d", "-b", bufName, "-t", paneID).CombinedOutput(); err != nil {
		return fmt.Errorf("tmux paste-buffer: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.CommandContext(ctx, "tmux", "send-keys", "-t", paneID, "Enter").CombinedOutput(); err != nil {
		return fmt.Errorf("tmux send-keys Enter: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// SendQuickKey sends one strictly allowlisted key ("y", "n", "Enter", "C-c") to the target pane.
func (b *Bridge) SendQuickKey(ctx context.Context, paneID, key string) error {
	if err := ValidatePaneID(paneID); err != nil {
		return err
	}
	mapped, ok := allowedQuickKeys[key]
	if !ok {
		return fmt.Errorf("quick key %q is not allowed", key)
	}
	if out, err := exec.CommandContext(ctx, "tmux", "send-keys", "-t", paneID, mapped).CombinedOutput(); err != nil {
		return fmt.Errorf("tmux send-keys: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// CaptureTail captures the last N lines of a pane, clamping lines to [1, 100] (default 20).
func (b *Bridge) CaptureTail(ctx context.Context, paneID string, lines int) (string, error) {
	if err := ValidatePaneID(paneID); err != nil {
		return "", err
	}
	if lines <= 0 {
		lines = 20
	} else if lines > 100 {
		lines = 100
	}
	out, err := exec.CommandContext(ctx, "tmux", "capture-pane", "-p", "-t", paneID, "-S", fmt.Sprintf("-%d", lines)).Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}
