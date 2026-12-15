package adapters

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func waitForFileContent(t *testing.T, path string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(path)
		if err == nil {
			s := strings.TrimSpace(string(raw))
			if s != "" {
				return s
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for non-empty file %s", path)
	return ""
}

func waitForProcessGone(t *testing.T, pid int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("process %d still alive after %v", pid, timeout)
}

func TestRunManagerBusyAndAbort(t *testing.T) {
	rm := NewRunManager()
	key := rm.Key("codex", "s1")
	if key != "codex:s1" {
		t.Fatalf("unexpected key %q", key)
	}

	if rpcErr := rm.Start("", exec.Command("sleep", "1"), nil); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ErrBadRequest for empty key, got %v", rpcErr)
	}
	if rpcErr := rm.Start(key, nil, nil); rpcErr == nil || rpcErr.Code != protocol.ErrBadRequest {
		t.Fatalf("expected ErrBadRequest for nil cmd, got %v", rpcErr)
	}
	if rpcErr := rm.Start(key, exec.Command("/nonexistent-actrls-binary-xyz"), nil); rpcErr == nil || rpcErr.Code != protocol.ErrInternal {
		t.Fatalf("expected ErrInternal for missing binary, got %v", rpcErr)
	}
	if rm.IsRunning(key) {
		t.Fatalf("failed start must not mark key as running")
	}

	done := make(chan error, 1)
	cmd1 := exec.Command("sleep", "10")
	if rpcErr := rm.Start(key, cmd1, func(err error) { done <- err }); rpcErr != nil {
		t.Fatalf("Start failed: %v", rpcErr)
	}
	if !rm.IsRunning(key) {
		t.Fatalf("expected session running")
	}

	// Second concurrent start on same key must fail with ERR_SESSION_BUSY.
	cmd2 := exec.Command("sleep", "1")
	if rpcErr := rm.Start(key, cmd2, nil); rpcErr == nil || rpcErr.Code != protocol.ErrSessionBusy {
		t.Fatalf("expected ERR_SESSION_BUSY, got %v", rpcErr)
	}

	// Abort terminates running process cleanly.
	if rpcErr := rm.Abort(key); rpcErr != nil {
		t.Fatalf("Abort failed: %v", rpcErr)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("process did not exit after abort")
	}
	if rm.IsRunning(key) {
		t.Fatalf("expected session not running after exit")
	}

	// Key can be reused immediately after previous run exited.
	done2 := make(chan error, 1)
	if rpcErr := rm.Start(key, exec.Command("true"), func(err error) { done2 <- err }); rpcErr != nil {
		t.Fatalf("restart after exit failed: %v", rpcErr)
	}
	select {
	case err := <-done2:
		if err != nil {
			t.Fatalf("expected clean exit for true, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("restarted command did not exit")
	}
}

func TestRunManagerAbortUnknownKey(t *testing.T) {
	rm := NewRunManager()
	rpcErr := rm.Abort("codex:does-not-exist")
	if rpcErr == nil || rpcErr.Code != protocol.ErrNotFound {
		t.Fatalf("expected ErrNotFound, got %v", rpcErr)
	}
}

func TestRunManagerAbortKillsProcessGroupChild(t *testing.T) {
	rm := NewRunManager()
	key := rm.Key("omp", "pgid-test")
	pidFile := filepath.Join(t.TempDir(), "child.pid")

	done := make(chan error, 1)
	cmd := exec.Command("sh", "-c", `sleep 30 & echo $! > "$1"; wait`, "--", pidFile)
	if rpcErr := rm.Start(key, cmd, func(err error) { done <- err }); rpcErr != nil {
		t.Fatalf("Start failed: %v", rpcErr)
	}

	childPIDStr := waitForFileContent(t, pidFile, 3*time.Second)
	childPID, err := strconv.Atoi(childPIDStr)
	if err != nil || childPID <= 0 {
		t.Fatalf("invalid child pid %q: %v", childPIDStr, err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(childPID, syscall.SIGKILL)
	})

	if err := syscall.Kill(childPID, 0); err != nil {
		t.Fatalf("expected child process %d to be alive before abort: %v", childPID, err)
	}

	if rpcErr := rm.Abort(key); rpcErr != nil {
		t.Fatalf("Abort failed: %v", rpcErr)
	}

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("parent shell did not exit after abort")
	}
	waitForProcessGone(t, childPID, 2*time.Second)
}

func TestRunManagerContextCancelKillsProcessGroup(t *testing.T) {
	rm := NewRunManager()
	rm.sigtermGrace = 150 * time.Millisecond
	key := rm.Key("codex", "ctx-cancel-pgid")
	pidFile := filepath.Join(t.TempDir(), "child.pid")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	cmd := exec.CommandContext(ctx, "sh", "-c", `sleep 30 & echo $! > "$1"; wait`, "--", pidFile)
	if rpcErr := rm.Start(key, cmd, func(err error) { done <- err }); rpcErr != nil {
		t.Fatalf("Start failed: %v", rpcErr)
	}

	childPIDStr := waitForFileContent(t, pidFile, 3*time.Second)
	childPID, err := strconv.Atoi(childPIDStr)
	if err != nil || childPID <= 0 {
		t.Fatalf("invalid child pid %q: %v", childPIDStr, err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(childPID, syscall.SIGKILL)
	})

	if err := syscall.Kill(childPID, 0); err != nil {
		t.Fatalf("expected child process %d to be alive before cancel: %v", childPID, err)
	}

	cancel()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("parent shell did not exit after context cancel")
	}
	waitForProcessGone(t, childPID, 2*time.Second)
}

func TestRunManagerAbortCleansUpSurvivingGrandchildAfterDone(t *testing.T) {
	rm := NewRunManager()
	rm.sigintGrace = 80 * time.Millisecond
	rm.sigtermGrace = 100 * time.Millisecond
	key := rm.Key("agy", "orphan-grandchild")
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")

	// Parent spawns a grandchild that ignores INT & TERM, records its PID, and exits immediately
	// so run.done closes while the grandchild is still alive in the same process group.
	done := make(chan error, 1)
	cmd := exec.Command("sh", "-c", `(trap "" INT TERM; exec sleep 30) & echo $! > "$1"`, "--", pidFile)
	if rpcErr := rm.Start(key, cmd, func(err error) { done <- err }); rpcErr != nil {
		t.Fatalf("Start failed: %v", rpcErr)
	}

	// Capture run handle before parent exits.
	rm.mu.Lock()
	run := rm.runs[key]
	rm.mu.Unlock()
	if run == nil {
		t.Fatalf("expected active run handle")
	}

	grandchildPIDStr := waitForFileContent(t, pidFile, 3*time.Second)
	grandchildPID, err := strconv.Atoi(grandchildPIDStr)
	if err != nil || grandchildPID <= 0 {
		t.Fatalf("invalid grandchild pid %q: %v", grandchildPIDStr, err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(grandchildPID, syscall.SIGKILL)
	})

	// Wait for parent leader to finish so run.done is already closed.
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("parent shell did not exit")
	}
	<-run.done

	if err := syscall.Kill(grandchildPID, 0); err != nil {
		t.Fatalf("expected grandchild %d to survive parent exit before abortRun: %v", grandchildPID, err)
	}

	// abortRun must still detect the live PGID and escalate SIGTERM -> SIGKILL.
	rm.abortRun(run)
	select {
	case <-run.abortDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("abortRun did not finish orphan cleanup")
	}
	waitForProcessGone(t, grandchildPID, 2*time.Second)
}

func TestRunManagerAbortEscalatesToSIGTERMAndSIGKILL(t *testing.T) {
	t.Run("ignores SIGINT escalates to SIGTERM", func(t *testing.T) {
		rm := NewRunManager()
		rm.sigintGrace = 100 * time.Millisecond
		rm.sigtermGrace = 2 * time.Second

		readyFile := filepath.Join(t.TempDir(), "ready")
		done := make(chan error, 1)
		cmd := exec.Command("sh", "-c", `trap "" INT; echo ready > "$1"; exec sleep 30`, "--", readyFile)
		key := rm.Key("codex", "sigterm-escalation")
		if rpcErr := rm.Start(key, cmd, func(err error) { done <- err }); rpcErr != nil {
			t.Fatalf("Start failed: %v", rpcErr)
		}
		waitForFileContent(t, readyFile, 3*time.Second)

		if rpcErr := rm.Abort(key); rpcErr != nil {
			t.Fatalf("Abort failed: %v", rpcErr)
		}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatalf("process ignoring SIGINT did not terminate via SIGTERM")
		}
	})

	t.Run("ignores SIGINT and SIGTERM escalates to SIGKILL", func(t *testing.T) {
		rm := NewRunManager()
		rm.sigintGrace = 80 * time.Millisecond
		rm.sigtermGrace = 80 * time.Millisecond

		readyFile := filepath.Join(t.TempDir(), "ready")
		done := make(chan error, 1)
		cmd := exec.Command("sh", "-c", `trap "" INT TERM; echo ready > "$1"; exec sleep 30`, "--", readyFile)
		key := rm.Key("codex", "sigkill-escalation")
		if rpcErr := rm.Start(key, cmd, func(err error) { done <- err }); rpcErr != nil {
			t.Fatalf("Start failed: %v", rpcErr)
		}
		waitForFileContent(t, readyFile, 3*time.Second)

		if rpcErr := rm.Abort(key); rpcErr != nil {
			t.Fatalf("Abort failed: %v", rpcErr)
		}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatalf("process ignoring SIGINT and SIGTERM did not terminate via SIGKILL")
		}
	})
}

func TestRunManagerAbortAllAndConcurrentAbort(t *testing.T) {
	rm := NewRunManager()
	// AbortAll with no active runs returns immediately.
	rm.AbortAll()

	keys := []string{
		rm.Key("codex", "s1"),
		rm.Key("omp", "s2"),
		rm.Key("kimi-code", "s3"),
	}
	var exited sync.Map
	for _, key := range keys {
		k := key
		if rpcErr := rm.Start(k, exec.Command("sleep", "30"), func(error) {
			exited.Store(k, true)
		}); rpcErr != nil {
			t.Fatalf("Start(%s) failed: %v", k, rpcErr)
		}
	}

	// Stress concurrent Abort + IsRunning alongside AbortAll under -race.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = rm.IsRunning(keys[0])
			_ = rm.Abort(keys[0])
		}()
	}
	rm.AbortAll()
	wg.Wait()

	for _, key := range keys {
		if rm.IsRunning(key) {
			t.Fatalf("expected %s not running after AbortAll", key)
		}
	}
}

func TestProjectID(t *testing.T) {
	id1 := ProjectID("/Users/dev/codes/actrls")
	id2 := ProjectID("/Users/dev/codes/./actrls/")
	id3 := ProjectID("/Users/dev/codes/other/../actrls")
	idOther := ProjectID("/Users/dev/codes/actrls2")

	if len(id1) != 16 {
		t.Fatalf("expected 16-char hex ProjectID, got %q (len %d)", id1, len(id1))
	}
	if id1 != id2 || id1 != id3 {
		t.Fatalf("equivalent paths produced different IDs: %q, %q, %q", id1, id2, id3)
	}
	if id1 == idOther {
		t.Fatalf("distinct paths produced identical ProjectID %q", id1)
	}
}

func TestTruncatePreview(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		maxRunes int
		want     string
	}{
		{name: "short ascii", input: "hello world", maxRunes: 20, want: "hello world"},
		{name: "exact boundary", input: "abcde", maxRunes: 5, want: "abcde"},
		{name: "truncated ascii", input: "abcdef", maxRunes: 5, want: "abcde..."},
		{name: "normalizes newlines and trims", input: "  line1\nline2\r\nline3\r  ", maxRunes: 50, want: "line1 line2 line3"},
		{name: "cjk multi-byte runes", input: "你好世界测试文本", maxRunes: 4, want: "你好世界..."},
		{name: "mixed utf8 and emoji", input: "Go语言🚀🔥ok", maxRunes: 5, want: "Go语言🚀..."},
		{name: "zero max runes", input: "hello", maxRunes: 0, want: ""},
		{name: "negative max runes", input: "hello", maxRunes: -3, want: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := TruncatePreview(tc.input, tc.maxRunes)
			if got != tc.want {
				t.Fatalf("TruncatePreview(%q, %d) = %q, want %q", tc.input, tc.maxRunes, got, tc.want)
			}
			if !utf8.ValidString(got) {
				t.Fatalf("TruncatePreview produced invalid UTF-8: %q", got)
			}
		})
	}
}

func TestIsUnderAnyRoot(t *testing.T) {
	base := t.TempDir()
	allowedRoot := filepath.Join(base, "root")
	siblingRoot := filepath.Join(base, "root2")
	outsideDir := filepath.Join(base, "outside")
	nestedProject := filepath.Join(allowedRoot, "team", "project")

	for _, dir := range []string{nestedProject, siblingRoot, outsideDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	// Symlink inside allowed root escaping to outside directory.
	escapeLink := filepath.Join(allowedRoot, "escape")
	if err := os.Symlink(outsideDir, escapeLink); err != nil {
		t.Fatalf("symlink escape: %v", err)
	}

	// Symlink outside allowed root pointing into allowed root.
	inboundLink := filepath.Join(outsideDir, "into-allowed")
	if err := os.Symlink(nestedProject, inboundLink); err != nil {
		t.Fatalf("symlink inbound: %v", err)
	}

	roots := []string{allowedRoot}

	// Fail-closed: empty roots or empty/blank paths must always be rejected.
	if IsUnderAnyRoot("/any/path/at/all", nil) {
		t.Fatalf("nil roots must fail closed")
	}
	if IsUnderAnyRoot("/any/path/at/all", []string{}) {
		t.Fatalf("empty roots must fail closed")
	}
	if IsUnderAnyRoot(allowedRoot, []string{"", "   "}) {
		t.Fatalf("blank-only roots must fail closed")
	}
	if IsUnderAnyRoot("", nil) || IsUnderAnyRoot("   ", nil) {
		t.Fatalf("empty path with nil roots must fail closed")
	}
	if IsUnderAnyRoot("", roots) || IsUnderAnyRoot("   ", roots) {
		t.Fatalf("empty path must not match non-empty roots")
	}
	if !IsUnderAnyRoot(allowedRoot, roots) {
		t.Fatalf("exact root path must be allowed")
	}
	if !IsUnderAnyRoot(nestedProject, roots) {
		t.Fatalf("nested path under root must be allowed")
	}
	if !IsUnderAnyRoot(filepath.Join(allowedRoot, "future-project", "sub"), roots) {
		t.Fatalf("non-existent path under existing root must be allowed")
	}

	// Prefix-boundary checks: /root vs /root2.
	if IsUnderAnyRoot(siblingRoot, roots) {
		t.Fatalf("sibling prefix directory %s must not match %s", siblingRoot, allowedRoot)
	}
	if IsUnderAnyRoot(filepath.Join(siblingRoot, "project"), roots) {
		t.Fatalf("child under sibling prefix directory must not match %s", allowedRoot)
	}
	if IsUnderAnyRoot(filepath.Join(allowedRoot, "..", "root2", "project"), roots) {
		t.Fatalf("dot-dot traversal into sibling prefix must not be allowed")
	}

	// Symlink checks.
	if IsUnderAnyRoot(escapeLink, roots) {
		t.Fatalf("symlink escaping allowed root must be rejected")
	}
	if IsUnderAnyRoot(filepath.Join(escapeLink, "nonexistent-child"), roots) {
		t.Fatalf("non-existent child under escaping symlink must be rejected")
	}
	if !IsUnderAnyRoot(inboundLink, roots) {
		t.Fatalf("symlink resolving inside allowed root must be allowed")
	}

	// Filesystem root "/".
	if !IsUnderAnyRoot(outsideDir, []string{"/"}) {
		t.Fatalf("filesystem root '/' must allow paths beneath it")
	}
}

func TestIsProjectPathAllowed(t *testing.T) {
	base := t.TempDir()
	proj := filepath.Join(base, "my-project")
	sshDir := filepath.Join(base, ".ssh")
	gcloudDir := filepath.Join(base, ".config", "gcloud")
	for _, d := range []string{proj, sshDir, gcloudDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	linkToSSH := filepath.Join(base, "link-ssh")
	if err := os.Symlink(sshDir, linkToSSH); err != nil {
		t.Fatalf("symlink ssh: %v", err)
	}
	danglingEtc := filepath.Join(base, "dangling-etc")
	if err := os.Symlink("/etc/does-not-exist", danglingEtc); err != nil {
		t.Fatalf("symlink dangling etc: %v", err)
	}

	roots := []string{"/"}
	if !IsProjectPathAllowed(proj, roots) {
		t.Fatalf("expected %s allowed under '/'", proj)
	}
	for _, blocked := range []string{
		".",
		"relative/proj",
		sshDir,
		filepath.Join(base, ".SSH"),
		gcloudDir,
		filepath.Join(base, ".codex"),
		filepath.Join(base, ".claude"),
		linkToSSH,
		danglingEtc,
		"/etc",
		"/root",
	} {
		if IsProjectPathAllowed(blocked, roots) {
			t.Fatalf("expected IsProjectPathAllowed(%q, ['/']) == false", blocked)
		}
	}
}

func TestIsManagedWorktreePath(t *testing.T) {
	base := t.TempDir()
	actrlDir := filepath.Join(base, ".actrl")
	wtBase := filepath.Join(actrlDir, "worktrees")
	validWT := filepath.Join(wtBase, "01ec7cc1466c", "tsk-abc123")
	validSub := filepath.Join(validWT, "web")
	nestedActrl := filepath.Join(validWT, ".actrl")
	nestedSSH := filepath.Join(validWT, ".ssh")
	nestedGCloud := filepath.Join(validWT, ".config", "gcloud")
	siblingKeyDir := filepath.Join(actrlDir, "run", "tokens")
	sshDir := filepath.Join(base, ".ssh")
	for _, d := range []string{validSub, nestedActrl, nestedSSH, nestedGCloud, siblingKeyDir, sshDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	escapeLink := filepath.Join(wtBase, "01ec7cc1466c", "escape-etc")
	if err := os.Symlink("/etc", escapeLink); err != nil {
		t.Fatalf("symlink escape: %v", err)
	}
	danglingLink := filepath.Join(wtBase, "01ec7cc1466c", "dangling-etc")
	if err := os.Symlink("/etc/does-not-exist", danglingLink); err != nil {
		t.Fatalf("symlink dangling: %v", err)
	}
	ingressFromSSH := filepath.Join(sshDir, "wt-link")
	if err := os.Symlink(validWT, ingressFromSSH); err != nil {
		t.Fatalf("symlink ingress: %v", err)
	}
	ingressBaseFromSSH := filepath.Join(sshDir, "worktrees")
	if err := os.Symlink(wtBase, ingressBaseFromSSH); err != nil {
		t.Fatalf("symlink ingress base: %v", err)
	}

	// Global IsProjectPathAllowed must still reject ~/.actrl/worktrees paths.
	if IsProjectPathAllowed(validWT, []string{"/"}) {
		t.Fatalf("IsProjectPathAllowed must keep blocking .actrl paths without managed worktree context")
	}

	// Valid existing worktree, valid subdir, and pruned (non-existent) historical worktree must pass
	// even when worktreeDir has already been EvalSymlinks-resolved (e.g. /private/var vs /var on macOS).
	resolvedWTBase, err := filepath.EvalSymlinks(wtBase)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", wtBase, err)
	}
	prunedWT := filepath.Join(wtBase, "01ec7cc1466c", "tsk-pruned")
	for _, allowed := range []string{validWT, validSub, prunedWT} {
		if !IsManagedWorktreePath(allowed, wtBase) {
			t.Fatalf("expected IsManagedWorktreePath(%q, %q) == true", allowed, wtBase)
		}
		if !IsManagedWorktreePath(allowed, resolvedWTBase) {
			t.Fatalf("expected IsManagedWorktreePath(%q, %q) == true", allowed, resolvedWTBase)
		}
		ctx := WithManagedWorktreeDir(context.Background(), resolvedWTBase)
		if !IsProjectPathAllowedInContext(ctx, allowed, []string{filepath.Join(base, "other")}) {
			t.Fatalf("expected IsProjectPathAllowedInContext(%q) == true", allowed)
		}
	}

	// Reject sibling ~/.actrl files/dirs, shallow worktree paths, nested sensitive dirs, and symlink escapes.
	for _, blocked := range []string{
		"",
		"relative/path",
		actrlDir,
		filepath.Join(actrlDir, "machine.key"),
		siblingKeyDir,
		wtBase,
		filepath.Join(wtBase, "01ec7cc1466c"),
		nestedActrl,
		nestedSSH,
		nestedGCloud,
		escapeLink,
		filepath.Join(escapeLink, "hosts"),
		danglingLink,
		filepath.Join(danglingLink, "sub"),
		ingressFromSSH,
		filepath.Join(ingressBaseFromSSH, "01ec7cc1466c", "tsk-abc123"),
		filepath.Join(wtBase, "01ec7cc1466c", "..", "..", "machine.key"),
	} {
		if IsManagedWorktreePath(blocked, wtBase) {
			t.Fatalf("expected IsManagedWorktreePath(%q, %q) == false", blocked, wtBase)
		}
	}
}

func TestReadLineCapped(t *testing.T) {
	input := "short1\n" +
		strings.Repeat("x", 100) + "\n" +
		"exact10\n" +
		"last-no-newline"

	r := bufio.NewReaderSize(strings.NewReader(input), 16)

	line1, oversized, err := ReadLineCapped(r, 32)
	if err != nil || oversized || string(line1) != "short1\n" {
		t.Fatalf("line1: got (%q, %v, %v)", string(line1), oversized, err)
	}

	line2, oversized, err := ReadLineCapped(r, 32)
	if err != nil || !oversized || len(line2) != 0 {
		t.Fatalf("line2 oversized: got (%q, %v, %v)", string(line2), oversized, err)
	}

	line3, oversized, err := ReadLineCapped(r, 32)
	if err != nil || oversized || string(line3) != "exact10\n" {
		t.Fatalf("line3: got (%q, %v, %v)", string(line3), oversized, err)
	}

	line4, oversized, err := ReadLineCapped(r, 32)
	if !errors.Is(err, io.EOF) || oversized || string(line4) != "last-no-newline" {
		t.Fatalf("line4 no-newline EOF: got (%q, %v, %v)", string(line4), oversized, err)
	}

	line5, oversized, err := ReadLineCapped(r, 32)
	if !errors.Is(err, io.EOF) || oversized || len(line5) != 0 {
		t.Fatalf("line5 clean EOF: got (%q, %v, %v)", string(line5), oversized, err)
	}

	// Oversized final line without trailing newline drains cleanly and returns oversized=true + io.EOF.
	r2 := bufio.NewReaderSize(strings.NewReader(strings.Repeat("z", 64)), 16)
	tail, oversized, err := ReadLineCapped(r2, 20)
	if !errors.Is(err, io.EOF) || !oversized || len(tail) != 0 {
		t.Fatalf("oversized trailing EOF: got (%q, %v, %v)", string(tail), oversized, err)
	}
}
