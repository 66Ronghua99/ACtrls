package tmux

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// PaneInfo describes a single tmux pane and the minimum idle time of clients attached to its session.
type PaneInfo struct {
	PaneID         string
	SessionName    string
	CurrentCommand string
	CurrentPath    string
	Attached       bool
	ClientIdleSec  int64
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
		"#{pane_id}\t#{session_name}\t#{pane_current_command}\t#{pane_current_path}\t#{session_attached}",
	).Output()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, nil
	}
	return parsePaneList(string(out), clientIdle), nil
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
		if len(parts) != 5 {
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
		panes = append(panes, PaneInfo{
			PaneID:         parts[0],
			SessionName:    parts[1],
			CurrentCommand: parts[2],
			CurrentPath:    parts[3],
			Attached:       attached,
			ClientIdleSec:  idle,
		})
	}
	return panes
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
