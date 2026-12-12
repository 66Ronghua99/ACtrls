package tmux

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParsePaneListAndValidation(t *testing.T) {
	raw := "%12\tdev\tcodex\t/Users/cory/codes/ACtrls\t1\n%15\tbg\tomp\t/tmp/demo\t0\n"
	panes := parsePaneList(raw, map[string]int64{"dev": 14})
	if len(panes) != 2 {
		t.Fatalf("expected 2 panes, got %d", len(panes))
	}
	if panes[0].PaneID != "%12" || !panes[0].Attached || panes[0].ClientIdleSec != 14 {
		t.Fatalf("unexpected pane[0]: %+v", panes[0])
	}
	if panes[1].Attached {
		t.Fatalf("expected pane[1] detached")
	}

	validIDs := []string{"%0", "%1", "%42", "%123456"}
	for _, id := range validIDs {
		if err := ValidatePaneID(id); err != nil {
			t.Fatalf("expected valid pane id %q: %v", id, err)
		}
	}

	invalidIDs := []string{
		"",
		"%",
		"42",
		"%-1",
		"%+1",
		"%1 ",
		"% 1",
		"%1\n",
		"%1;id",
		"; rm -rf /",
		"%١",
		"%123456789012345678901",
	}
	for _, id := range invalidIDs {
		if err := ValidatePaneID(id); err == nil {
			t.Fatalf("expected invalid pane id %q to be rejected", id)
		}
	}

	b := NewBridge()
	if err := b.SendQuickKey(context.Background(), "%1", "rm -rf /"); err == nil {
		t.Fatalf("expected disallowed quick key to fail")
	}
	if err := b.SendQuickKey(context.Background(), "%-1", "y"); err == nil {
		t.Fatalf("expected invalid pane id in SendQuickKey to fail")
	}
	if err := b.SendPrompt(context.Background(), "%-1", "hello"); err == nil {
		t.Fatalf("expected invalid pane id in SendPrompt to fail")
	}
	if err := b.SendPrompt(context.Background(), "%1", "   "); err == nil {
		t.Fatalf("expected empty prompt in SendPrompt to fail")
	}
	if _, err := b.CaptureTail(context.Background(), "%+1", 20); err == nil {
		t.Fatalf("expected invalid pane id in CaptureTail to fail")
	}
}

func installFakeTmux(t *testing.T, scriptBody string) string {
	t.Helper()
	binDir := t.TempDir()
	logPath := filepath.Join(binDir, "tmux.log")
	scriptPath := filepath.Join(binDir, "tmux")
	content := "#!/bin/sh\nLOG=" + logPath + "\n" + scriptBody + "\n"
	if err := os.WriteFile(scriptPath, []byte(content), 0o755); err != nil {
		t.Fatalf("write fake tmux: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath
}

func TestBridgeSendPromptQuickKeyCaptureTailAndListPanes(t *testing.T) {
	stdinDump := filepath.Join(t.TempDir(), "stdin.txt")
	logPath := installFakeTmux(t, fmt.Sprintf(`
echo "$*" >> "$LOG"
case "$1" in
  load-buffer)
    cat > %q
    ;;
  capture-pane)
    printf 'line1\nline2\n'
    ;;
  list-clients)
    printf 'dev\t9999999999\n'
    ;;
  list-panes)
    printf '%%%%7\tdev\tcodex\t/tmp/proj\t1\n'
    ;;
esac
`, stdinDump))

	b := NewBridge()
	ctx := context.Background()

	// 1. SendPrompt multiline text -> load-buffer, paste-buffer, send-keys Enter, delete-buffer.
	prompt := "first line\nsecond line with $VAR and `backticks`"
	if err := b.SendPrompt(ctx, "%7", prompt); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	gotStdin, err := os.ReadFile(stdinDump)
	if err != nil {
		t.Fatalf("read stdin dump: %v", err)
	}
	if string(gotStdin) != prompt {
		t.Fatalf("stdin mismatch: got %q want %q", string(gotStdin), prompt)
	}

	// 2. SendQuickKey allows strictly y, n, Enter, C-c.
	for _, k := range []string{"y", "n", "Enter", "C-c"} {
		if err := b.SendQuickKey(ctx, "%7", k); err != nil {
			t.Fatalf("SendQuickKey(%q): %v", k, err)
		}
	}
	for _, bad := range []string{"q", "C-d", "Enter; id", "Space", ""} {
		if err := b.SendQuickKey(ctx, "%7", bad); err == nil {
			t.Fatalf("SendQuickKey(%q) should have failed", bad)
		}
	}

	// 3. CaptureTail clamps lines: <=0 -> 20, >100 -> 100, in-range preserved.
	if out, err := b.CaptureTail(ctx, "%7", 0); err != nil || !strings.Contains(out, "line1") {
		t.Fatalf("CaptureTail(0): out=%q err=%v", out, err)
	}
	if _, err := b.CaptureTail(ctx, "%7", 500); err != nil {
		t.Fatalf("CaptureTail(500): %v", err)
	}
	if _, err := b.CaptureTail(ctx, "%7", 35); err != nil {
		t.Fatalf("CaptureTail(35): %v", err)
	}

	// 4. ListPanes parses fake tmux output.
	panes, err := b.ListPanes(ctx)
	if err != nil || len(panes) != 1 || panes[0].PaneID != "%7" || !panes[0].Attached || panes[0].ClientIdleSec != 0 {
		t.Fatalf("ListPanes unexpected: panes=%+v err=%v", panes, err)
	}

	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(logBytes)), "\n")
	if len(lines) < 4 {
		t.Fatalf("expected at least 4 tmux calls, got %v", lines)
	}
	// Verify SendPrompt call sequence and matching unique buffer name.
	if !strings.HasPrefix(lines[0], "load-buffer -b actrl_") || !strings.HasSuffix(lines[0], " -") {
		t.Fatalf("unexpected load-buffer call: %q", lines[0])
	}
	fields := strings.Fields(lines[0])
	bufName := fields[2]
	if lines[1] != fmt.Sprintf("paste-buffer -p -d -b %s -t %%7", bufName) {
		t.Fatalf("unexpected paste-buffer call: %q", lines[1])
	}
	if lines[2] != "send-keys -t %7 Enter" {
		t.Fatalf("unexpected send-keys Enter call: %q", lines[2])
	}
	if lines[3] != fmt.Sprintf("delete-buffer -b %s", bufName) {
		t.Fatalf("unexpected delete-buffer call: %q", lines[3])
	}

	logStr := string(logBytes)
	for _, want := range []string{
		"capture-pane -p -t %7 -S -20",
		"capture-pane -p -t %7 -S -100",
		"capture-pane -p -t %7 -S -35",
		"send-keys -t %7 y",
		"send-keys -t %7 n",
		"send-keys -t %7 C-c",
	} {
		if !strings.Contains(logStr, want) {
			t.Fatalf("expected tmux log to contain %q, got:\n%s", want, logStr)
		}
	}
}

func TestSendPromptDeletesBufferOnPasteFailure(t *testing.T) {
	logPath := installFakeTmux(t, `
echo "$*" >> "$LOG"
case "$1" in
  load-buffer)
    cat > /dev/null
    ;;
  paste-buffer)
    echo "no such pane" >&2
    exit 1
    ;;
esac
`)

	b := NewBridge()
	err := b.SendPrompt(context.Background(), "%99", "hello")
	if err == nil || !strings.Contains(err.Error(), "paste-buffer") {
		t.Fatalf("expected paste-buffer error, got %v", err)
	}

	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(logBytes)), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected load-buffer, paste-buffer, delete-buffer; got %v", lines)
	}
	bufName := strings.Fields(lines[0])[2]
	if lines[2] != fmt.Sprintf("delete-buffer -b %s", bufName) {
		t.Fatalf("expected delete-buffer cleanup for %s, got %q", bufName, lines[2])
	}
}

func TestSendPromptDeletesBufferOnLoadFailure(t *testing.T) {
	logPath := installFakeTmux(t, `
echo "$*" >> "$LOG"
case "$1" in
  load-buffer)
    echo "load interrupted" >&2
    exit 1
    ;;
esac
`)

	b := NewBridge()
	err := b.SendPrompt(context.Background(), "%7", "hello")
	if err == nil || !strings.Contains(err.Error(), "load-buffer") {
		t.Fatalf("expected load-buffer error, got %v", err)
	}

	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(logBytes)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected load-buffer and delete-buffer; got %v", lines)
	}
	bufName := strings.Fields(lines[0])[2]
	if lines[1] != fmt.Sprintf("delete-buffer -b %s", bufName) {
		t.Fatalf("expected delete-buffer cleanup for %s, got %q", bufName, lines[1])
	}
}

func TestExtractSessionIDFromArgsAndResolvePaneSessionIDs(t *testing.T) {
	cases := []struct {
		args string
		want string
	}{
		{"agy --dangerously-skip-permissions --conversation=c5e92523-2a88-4ff8-aefd-65641b3350ea", "c5e92523-2a88-4ff8-aefd-65641b3350ea"},
		{"/usr/local/bin/agy --resume conv-42 -p=hello", "conv-42"},
		{"omp -p --mode=json -r omp-sess-1 -- hello", "omp-sess-1"},
		{"kimi -S kimi-abc -p=hi", "kimi-abc"},
		{"codex exec --sandbox workspace-write resume -- codex-s99 fix", "codex-s99"},
		{"codex --sandbox workspace-write -- resume codex-spoofed", ""},
		{"agy -i=please --conversation=c5e92523-2a88-4ff8-aefd-65641b3350ea", ""},
		{"agy --conversation=c5e92523-2a88-4ff8-aefd-65641b3350ea -i=resume other-id", "c5e92523-2a88-4ff8-aefd-65641b3350ea"},
		{"agy --dangerously-skip-permissions", ""},
		{"cp -r src dst", "src"}, // Note: filtered out by matchesPaneCommand in resolvePaneSessionIDs!
	}
	for _, tc := range cases {
		if got := ExtractSessionIDFromArgs(tc.args); got != tc.want {
			t.Fatalf("ExtractSessionIDFromArgs(%q) = %q, want %q", tc.args, got, tc.want)
		}
	}

	rawPanes := "%2\tac\tagy\t/Users/cory/codes/ACtrls\t1\t63142\n%0\tresearch\tagy\t/Users/cory/codes/ResearchNoter\t1\t77936\n"
	panes := parsePaneList(rawPanes, map[string]int64{"ac": 1, "research": 2})
	if len(panes) != 2 || panes[0].PanePID != 63142 || panes[1].PanePID != 77936 {
		t.Fatalf("unexpected parsed panes: %+v", panes)
	}

	procs := parseProcessTable(`
63142 1 -zsh
20431 63142 agy --dangerously-skip-permissions --conversation=c5e92523-2a88-4ff8-aefd-65641b3350ea
77936 1 -zsh
78222 77936 agy --dangerously-skip-permissions
79999 78222 cp -r src dst
`)
	resolvePaneSessionIDs(panes, procs)
	if panes[0].BoundSessionID != "c5e92523-2a88-4ff8-aefd-65641b3350ea" {
		t.Fatalf("pane %%2 expected bound session c5e92523..., got %q", panes[0].BoundSessionID)
	}
	if panes[1].BoundSessionID != "" {
		t.Fatalf("pane %%0 must ignore child cp -r and remain unbound, got %q", panes[1].BoundSessionID)
	}
}

func TestSpawnWindowAndKillWindowOwnershipGuards(t *testing.T) {
	logPath := installFakeTmux(t, `
echo "$*" >> "$LOG"
case "$1" in
  has-session)
    exit 1
    ;;
  new-session)
    echo "%14"
    ;;
  display-message)
    if [ "$4" = "%14" ]; then
      echo "actrls-managed"
    else
      echo "user-personal"
    fi
    ;;
  kill-window)
    exit 0
    ;;
esac
`)

	b := NewBridge()
	ctx := context.Background()

	// Rejects unsafe session names, relative workDir, and NUL bytes.
	if _, err := b.SpawnWindow(ctx, "bad:name", "win", "/tmp", "codex", nil); err == nil {
		t.Fatalf("expected SpawnWindow to reject bad session name")
	}
	if _, err := b.SpawnWindow(ctx, "actrls-managed", "win", "relative/dir", "codex", nil); err == nil {
		t.Fatalf("expected SpawnWindow to reject relative workDir")
	}
	if _, err := b.SpawnWindow(ctx, "actrls-managed", "win", "/tmp", "codex", []string{"bad\x00arg"}); err == nil {
		t.Fatalf("expected SpawnWindow to reject NUL byte arg")
	}

	// Valid spawn creates detached session and returns pane ID.
	paneID, err := b.SpawnWindow(ctx, "actrls-managed", "agy/my repo", "/tmp/repo", "agy", []string{"-i=hello"})
	if err != nil || paneID != "%14" {
		t.Fatalf("SpawnWindow unexpected: paneID=%q err=%v", paneID, err)
	}
	// Empty args uses `env -- <bin>` so tmux never falls back to `/bin/sh -c`.
	if _, err := b.SpawnWindow(ctx, "actrls-managed", "kimi-repo", "/tmp/repo", "/opt/my path/kimi", nil); err != nil {
		t.Fatalf("SpawnWindow empty args failed: %v", err)
	}

	// KillWindow REFUSES to kill pane %9 belonging to user-personal session!
	if err := b.KillWindow(ctx, "actrls-managed", "%9"); err == nil || !strings.Contains(err.Error(), "refusing to kill") {
		t.Fatalf("expected KillWindow refusal for user-personal pane, got %v", err)
	}

	// KillWindow succeeds for pane %14 belonging to actrls-managed session.
	if err := b.KillWindow(ctx, "actrls-managed", "%14"); err != nil {
		t.Fatalf("KillWindow(%s) failed: %v", paneID, err)
	}

	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read tmux log: %v", err)
	}
	logStr := string(logBytes)
	if !strings.Contains(logStr, "new-session -d -P -F #{pane_id} -s actrls-managed -c /tmp/repo -n agy-my-repo -- agy -i=hello") {
		t.Fatalf("unexpected new-session argv in log:\n%s", logStr)
	}
	if !strings.Contains(logStr, "-- env -- /opt/my path/kimi") {
		t.Fatalf("expected empty-args SpawnWindow to wrap binary with env --, got:\n%s", logStr)
	}
	if strings.Contains(logStr, "kill-window -t %9") {
		t.Fatalf("kill-window must NEVER be invoked on personal pane %%9:\n%s", logStr)
	}
	if !strings.Contains(logStr, "kill-window -t %14") {
		t.Fatalf("expected kill-window -t %%14 in log:\n%s", logStr)
	}
}
