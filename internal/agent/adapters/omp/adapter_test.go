package omp

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/adapters"
	"github.com/66Ronghua99/Hydra/internal/agent/config"
)

func TestOMPStripsThinkingToolCallAndBash(t *testing.T) {
	dir := t.TempDir()
	fpath := filepath.Join(dir, "s1.jsonl")
	fixture := strings.Join([]string{
		`{"type":"session","id":"omp-1","cwd":"/tmp/app"}`,
		`{"type":"title","title":"Refactor DB"}`,
		`{"type":"message","timestamp":"2026-12-02T10:00:00Z","message":{"role":"system","content":[{"type":"text","text":"system secret"}]}}`,
		`{"type":"message","timestamp":"2026-12-02T10:00:01Z","message":{"role":"user","content":[{"type":"text","text":"Check schema"}]}}`,
		`{"type":"message","timestamp":"2026-12-02T10:00:02Z","message":{"role":"assistant","content":[{"type":"thinking","text":"hidden"},{"type":"toolCall","name":"read"}]}}`,
		`{"type":"message","timestamp":"2026-12-02T10:00:03Z","message":{"role":"toolResult","content":[{"type":"text","text":"raw file"}]}}`,
		`{"type":"message","timestamp":"2026-12-02T10:00:04Z","message":{"role":"bashExecution","command":"ls","content":"stdout"}}`,
		`{"type":"message","timestamp":"2026-12-02T10:00:05Z","message":{"role":"assistant","content":[{"type":"thinking","text":"hidden2"},{"type":"text","text":"Schema looks clean."},{"type":"toolCall","name":"grep"},{"type":"text","text":"No migrations needed."}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(fpath, []byte(fixture), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	a := New(dir, "omp")
	rec, err := a.ParseSessionFile(fpath)
	if err != nil {
		t.Fatalf("ParseSessionFile: %v", err)
	}
	if rec.SessionID != "omp-1" || rec.ProjectPath != "/tmp/app" || rec.Title != "Refactor DB" {
		t.Fatalf("unexpected session metadata: %+v", rec)
	}
	if len(rec.Messages) != 2 {
		t.Fatalf("expected 2 content messages, got %d: %+v", len(rec.Messages), rec.Messages)
	}
	if rec.Messages[0].Role != "user" || rec.Messages[0].Markdown != "Check schema" || rec.Messages[0].Seq != 1 {
		t.Fatalf("unexpected user message: %+v", rec.Messages[0])
	}
	wantAssistant := "Schema looks clean.\n\nNo migrations needed."
	if rec.Messages[1].Role != "assistant" || rec.Messages[1].Markdown != wantAssistant || rec.Messages[1].Seq != 2 {
		t.Fatalf("expected stripped text only %q, got %+v", wantAssistant, rec.Messages[1])
	}
	if rec.LatestUserSeq != 1 || rec.LatestAssistantSeq != 2 || rec.LatestAssistantMarkdown != wantAssistant {
		t.Fatalf("unexpected seq tracking: user=%d assistant=%d md=%q", rec.LatestUserSeq, rec.LatestAssistantSeq, rec.LatestAssistantMarkdown)
	}
}

func TestOMPNonContentLinesDoNotAdvanceAssistantSeq(t *testing.T) {
	dir := t.TempDir()
	fpath := filepath.Join(dir, "s2.jsonl")
	initial := strings.Join([]string{
		`{"type":"session","id":"omp-2","cwd":"/tmp/app"}`,
		`{"type":"message","message":{"role":"user","content":"Hello"}}`,
		`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"First reply"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(fpath, []byte(initial), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	a := New(dir, "omp")
	rec1, err := a.ParseSessionFile(fpath)
	if err != nil {
		t.Fatalf("ParseSessionFile initial: %v", err)
	}
	if rec1.LatestAssistantSeq != 2 || rec1.Title != "Hello" {
		t.Fatalf("unexpected initial record: seq=%d title=%q", rec1.LatestAssistantSeq, rec1.Title)
	}

	nonContent := strings.Join([]string{
		`{"type":"message","message":{"role":"assistant","content":[{"type":"thinking","text":"pondering"}]}}`,
		`{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","name":"bash"}]}}`,
		`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"   \n\t  "}]}}`,
		`{"type":"message","message":{"role":"toolResult","content":[{"type":"text","text":"output"}]}}`,
		`{"type":"message","message":{"role":"bashExecution","command":"pwd"}}`,
		`{"type":"message","message":{"role":"system","content":"notice"}}`,
	}, "\n") + "\n"
	f, err := os.OpenFile(fpath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	if _, err := f.WriteString(nonContent); err != nil {
		_ = f.Close()
		t.Fatalf("append non-content: %v", err)
	}
	_ = f.Close()

	rec2, err := a.ParseSessionFile(fpath)
	if err != nil {
		t.Fatalf("ParseSessionFile after non-content: %v", err)
	}
	if rec2.LatestAssistantSeq != rec1.LatestAssistantSeq {
		t.Fatalf("LatestAssistantSeq advanced on non-content lines: before=%d after=%d", rec1.LatestAssistantSeq, rec2.LatestAssistantSeq)
	}
	if rec2.LatestAssistantMarkdown != "First reply" {
		t.Fatalf("LatestAssistantMarkdown changed unexpectedly: %q", rec2.LatestAssistantMarkdown)
	}

	f, err = os.OpenFile(fpath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("OpenFile second append: %v", err)
	}
	if _, err := f.WriteString(`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"Second reply"}]}}` + "\n"); err != nil {
		_ = f.Close()
		t.Fatalf("append assistant content: %v", err)
	}
	_ = f.Close()

	rec3, err := a.ParseSessionFile(fpath)
	if err != nil {
		t.Fatalf("ParseSessionFile after new content: %v", err)
	}
	if rec3.LatestAssistantSeq != 3 || rec3.LatestAssistantMarkdown != "Second reply" {
		t.Fatalf("expected LatestAssistantSeq=3 and Second reply, got seq=%d md=%q", rec3.LatestAssistantSeq, rec3.LatestAssistantMarkdown)
	}
}

func TestOMPCorruptAndOversizedLinesDegradeCleanly(t *testing.T) {
	dir := t.TempDir()
	fpath := filepath.Join(dir, "huge.jsonl")

	// Exceeds adapters.MaxJSONLLineBytes (8 MiB) so ReadLineCapped drains and skips it in constant memory.
	oversizedPayload := strings.Repeat("x", adapters.MaxJSONLLineBytes+1024*1024)
	oversizedToolLine := `{"type":"message","message":{"role":"toolResult","content":"` + oversizedPayload + `"}}`
	oversizedAssistantLine := `{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"` + oversizedPayload + `"}]}}`

	content := strings.Join([]string{
		`{"type":"session","id":"omp-huge","cwd":"/tmp/app"}`,
		`{"type":"message","message":{"role":"user","content":"Start"}}`,
		`{"type":"message","message":TRUNCATED_JSON`,
		oversizedToolLine,
		oversizedAssistantLine,
		`not json at all`,
		`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"Survived oversized and corrupt lines"}]}}`,
	}, "\n") // intentionally omit trailing newline to test EOF handling
	if err := os.WriteFile(fpath, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	a := New(dir, "omp")
	rec, err := a.ParseSessionFile(fpath)
	if err != nil {
		t.Fatalf("ParseSessionFile: %v", err)
	}
	if len(rec.Messages) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(rec.Messages))
	}
	if rec.LatestAssistantMarkdown != "Survived oversized and corrupt lines" {
		t.Fatalf("unexpected final assistant message: %q", rec.LatestAssistantMarkdown)
	}
}

func TestOMPDiscoverFiltersAllowedRootsAndSymlinkEscape(t *testing.T) {
	sessionsRoot := t.TempDir()
	allowedProj := t.TempDir()
	disallowedProj := t.TempDir()
	outsideDir := t.TempDir()

	allowedSub := filepath.Join(sessionsRoot, "proj-a")
	if err := os.MkdirAll(allowedSub, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	writeFile(t, filepath.Join(allowedSub, "ok.jsonl"),
		`{"type":"session","id":"ok-1","cwd":"`+allowedProj+`"}`+"\n"+
			`{"type":"message","message":{"role":"user","content":"in root"}}`+"\n")
	writeFile(t, filepath.Join(allowedSub, "blocked.jsonl"),
		`{"type":"session","id":"blocked-1","cwd":"`+disallowedProj+`"}`+"\n"+
			`{"type":"message","message":{"role":"user","content":"outside root"}}`+"\n")
	writeFile(t, filepath.Join(allowedSub, "empty-cwd.jsonl"),
		`{"type":"session","id":"empty-1","cwd":""}`+"\n"+
			`{"type":"message","message":{"role":"user","content":"missing cwd"}}`+"\n")

	outsideSession := filepath.Join(outsideDir, "escape.jsonl")
	writeFile(t, outsideSession,
		`{"type":"session","id":"escape-1","cwd":"`+allowedProj+`"}`+"\n"+
			`{"type":"message","message":{"role":"user","content":"via symlink"}}`+"\n")
	if err := os.Symlink(outsideSession, filepath.Join(allowedSub, "escape.jsonl")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	a := New(sessionsRoot, "omp")
	recs, err := a.Discover(context.Background(), []string{allowedProj})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(recs) != 1 || recs[0].SessionID != "ok-1" {
		t.Fatalf("expected only ok-1, got %+v", recs)
	}

	// Empty allowedRoots must fail closed.
	noRootRecs, err := a.Discover(context.Background(), nil)
	if err != nil || len(noRootRecs) != 0 {
		t.Fatalf("expected 0 sessions when allowedRoots is empty, got %+v err=%v", noRootRecs, err)
	}

	missing := New(filepath.Join(t.TempDir(), "does-not-exist"), "omp")
	emptyRecs, err := missing.Discover(context.Background(), []string{allowedProj})
	if err != nil || len(emptyRecs) != 0 {
		t.Fatalf("expected nil/empty for missing root, got len=%d err=%v", len(emptyRecs), err)
	}
}

func TestOMPRunFollowUpAndNewSessionSecurity(t *testing.T) {
	a := New(t.TempDir(), "omp")

	badIDs := []string{
		"",
		"   ",
		" leading",
		"trailing ",
		"-r",
		"--approval-mode=yolo",
		"abc\x00def",
		"abc\ndef",
		"abc\rdef",
		"../etc/passwd",
		"a/b",
		`a\b`,
		".",
		"..",
	}
	for _, id := range badIDs {
		_, err := a.RunFollowUp(context.Background(), adapters.SessionRecord{
			SessionID:   id,
			ProjectPath: "/tmp/proj",
		}, "hello", adapters.PromptOptions{})
		if err == nil {
			t.Fatalf("expected RunFollowUp to reject invalid session id %q", id)
		}
	}

	// RunFollowUp must reject empty/blank ProjectPath so CLI never runs in agent-server's CWD.
	for _, emptyPath := range []string{"", "   "} {
		_, err := a.RunFollowUp(context.Background(), adapters.SessionRecord{
			SessionID:   "omp-123",
			ProjectPath: emptyPath,
		}, "hello", adapters.PromptOptions{})
		if err == nil {
			t.Fatalf("expected RunFollowUp to reject empty ProjectPath %q", emptyPath)
		}
	}

	// AllowFullAccess=false must NEVER emit --approval-mode=yolo.
	cmd, err := a.RunFollowUp(context.Background(), adapters.SessionRecord{
		SessionID:   "omp-123",
		ProjectPath: "/tmp/proj",
	}, "--not-a-flag", adapters.PromptOptions{
		PermissionMode: "full-access",
		Policy: config.CLIPolicy{
			DefaultPermission: "full-access",
			AllowFullAccess:   false,
			BinaryPath:        "/usr/local/bin/omp-custom",
		},
	})
	if err != nil {
		t.Fatalf("RunFollowUp: %v", err)
	}
	wantArgs := []string{
		"/usr/local/bin/omp-custom",
		"-p",
		"--mode=json",
		"--approval-mode=write",
		"-r",
		"omp-123",
		"--cwd=/tmp/proj",
		"--",
		"--not-a-flag",
	}
	if !reflect.DeepEqual(cmd.Args, wantArgs) {
		t.Fatalf("unexpected args:\ngot:  %#v\nwant: %#v", cmd.Args, wantArgs)
	}
	if cmd.Dir != "/tmp/proj" {
		t.Fatalf("expected cmd.Dir=/tmp/proj, got %q", cmd.Dir)
	}

	// AllowFullAccess=true with perm=="full-access" enables yolo.
	cmdYolo, err := a.RunFollowUp(context.Background(), adapters.SessionRecord{
		SessionID:   "omp-123",
		ProjectPath: "/tmp/proj",
	}, "run tests", adapters.PromptOptions{
		PermissionMode: "full-access",
		Policy: config.CLIPolicy{
			AllowFullAccess: true,
		},
	})
	if err != nil {
		t.Fatalf("RunFollowUp yolo: %v", err)
	}
	if !containsArg(cmdYolo.Args, "--approval-mode=yolo") {
		t.Fatalf("expected --approval-mode=yolo, got %#v", cmdYolo.Args)
	}

	// RunNewSession validates projectPath and places -- before prompt.
	if _, err := a.RunNewSession(context.Background(), "   ", "hi", adapters.PromptOptions{}); err == nil {
		t.Fatalf("expected RunNewSession to reject empty projectPath")
	}
	newCmd, err := a.RunNewSession(context.Background(), "/tmp/proj", "-prompt", adapters.PromptOptions{
		PermissionMode: "full-access",
		Policy: config.CLIPolicy{
			AllowFullAccess: false,
		},
	})
	if err != nil {
		t.Fatalf("RunNewSession: %v", err)
	}
	wantNewArgs := []string{
		"omp",
		"-p",
		"--mode=json",
		"--approval-mode=write",
		"--cwd=/tmp/proj",
		"--",
		"-prompt",
	}
	if !reflect.DeepEqual(newCmd.Args, wantNewArgs) {
		t.Fatalf("unexpected RunNewSession args:\ngot:  %#v\nwant: %#v", newCmd.Args, wantNewArgs)
	}
}

func containsArg(args []string, target string) bool {
	for _, a := range args {
		if a == target {
			return true
		}
	}
	return false
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile(%s): %v", path, err)
	}
}

func TestOMPRunningAndIdleStatusDetection(t *testing.T) {
	dir := t.TempDir()
	fpath := filepath.Join(dir, "s-status.jsonl")
	writeFile(t, fpath, strings.Join([]string{
		`{"type":"session","id":"omp-run","cwd":"/tmp/app"}`,
		`{"type":"message","message":{"role":"user","content":"Run checks"}}`,
		`{"type":"message","message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"text","text":"Checking files..."},{"type":"toolCall","name":"bash"}]}}`,
	}, "\n")+"\n")

	a := New(dir, "omp")
	recRunning, err := a.ParseSessionFile(fpath)
	if err != nil {
		t.Fatalf("ParseSessionFile running: %v", err)
	}
	if recRunning.Status != "running" {
		t.Fatalf("expected status=running during toolUse, got %q", recRunning.Status)
	}

	// Append final assistant reply without tool calls -> immediately idle.
	f, err := os.OpenFile(fpath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	_, _ = f.WriteString(`{"type":"message","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"All checks passed."}]}}` + "\n")
	_ = f.Close()

	recIdle, err := a.ParseSessionFile(fpath)
	if err != nil {
		t.Fatalf("ParseSessionFile idle: %v", err)
	}
	if recIdle.Status != "idle" {
		t.Fatalf("expected status=idle after final assistant reply, got %q", recIdle.Status)
	}
}

func TestOMPUserImageMarkerParsing(t *testing.T) {
	dir := t.TempDir()
	fpath := filepath.Join(dir, "s-img.jsonl")
	writeFile(t, fpath, strings.Join([]string{
		`{"type":"session","id":"omp-img","cwd":"/tmp/app"}`,
		`{"type":"message","message":{"role":"user","content":[{"type":"image","data":"AAAA"}]}}`,
		`{"type":"message","message":{"role":"user","content":[{"type":"text","text":"See attached"},{"type":"image","data":"BBBB"},{"type":"image","data":"CCCC"}]}}`,
	}, "\n")+"\n")
	a := New(dir, "omp")
	rec, err := a.ParseSessionFile(fpath)
	if err != nil {
		t.Fatalf("ParseSessionFile: %v", err)
	}
	if len(rec.Messages) != 2 || rec.Messages[0].Markdown != "[Image]" || rec.Messages[1].Markdown != "See attached\n\n[2 images]" {
		t.Fatalf("unexpected OMP image marker messages: %+v", rec.Messages)
	}
}

func TestOMPParseCacheHitInvalidationEvictionAndRunningTransition(t *testing.T) {
	sessionsRoot := t.TempDir()
	projDir := filepath.Join(t.TempDir(), "app")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}

	p1 := filepath.Join(sessionsRoot, "s1.jsonl")
	p2 := filepath.Join(sessionsRoot, "s2.jsonl")
	line1 := strings.Join([]string{
		`{"type":"session","id":"omp-1","cwd":"` + projDir + `"}`,
		`{"type":"message","timestamp":"2026-12-02T10:00:01Z","message":{"role":"user","content":"hello A"}}`,
	}, "\n") + "\n"
	line2 := strings.Join([]string{
		`{"type":"session","id":"omp-2","cwd":"` + projDir + `"}`,
		`{"type":"message","timestamp":"2026-12-02T10:00:01Z","message":{"role":"user","content":"second"}}`,
		`{"type":"message","timestamp":"2026-12-02T10:00:02Z","message":{"role":"assistant","stopReason":"stop","content":"done"}}`,
	}, "\n") + "\n"
	writeFile(t, p1, line1)
	writeFile(t, p2, line2)
	baseTime := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(p1, baseTime, baseTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p2, baseTime, baseTime); err != nil {
		t.Fatal(err)
	}

	currentNow := baseTime.Add(1 * time.Minute)
	a := New(sessionsRoot, "omp")
	a.nowFunc = func() time.Time { return currentNow }

	// Initial Discover parses both files once.
	recs, err := a.Discover(context.Background(), []string{projDir})
	if err != nil {
		t.Fatalf("Discover 1: %v", err)
	}
	if len(recs) != 2 || a.parseCount.Load() != 2 || a.cache.Len() != 2 {
		t.Fatalf("expected 2 recs, parseCount=2, cache=2; got recs=%d parse=%d cache=%d", len(recs), a.parseCount.Load(), a.cache.Len())
	}

	// Second Discover + direct ParseSessionFile hit cache.
	if _, err := a.Discover(context.Background(), []string{projDir}); err != nil {
		t.Fatalf("Discover 2: %v", err)
	}
	rec1, err := a.ParseSessionFile(p1)
	if err != nil {
		t.Fatalf("ParseSessionFile hit: %v", err)
	}
	if a.parseCount.Load() != 2 {
		t.Fatalf("expected parseCount=2 on cache hit, got %d", a.parseCount.Load())
	}
	if rec1.Status != "running" {
		t.Fatalf("expected running within stale window, got %q", rec1.Status)
	}

	// Mutating returned record/Messages must not corrupt cache.
	rec1.Title = "TAMPERED"
	rec1.Messages[0].Markdown = "TAMPERED"
	rec1Check, err := a.ParseSessionFile(p1)
	if err != nil {
		t.Fatalf("ParseSessionFile check: %v", err)
	}
	if rec1Check.Title != "hello A" || rec1Check.Messages[0].Markdown != "hello A" {
		t.Fatalf("cache corrupted by mutation: %+v", rec1Check)
	}

	// Advance nowFunc past runningStaleWindow -> running transitions to idle on cache hit.
	currentNow = baseTime.Add(runningStaleWindow + time.Second)
	rec1Stale, err := a.ParseSessionFile(p1)
	if err != nil {
		t.Fatalf("ParseSessionFile stale: %v", err)
	}
	if rec1Stale.Status != "idle" {
		t.Fatalf("expected running->idle transition on cache hit, got %q", rec1Stale.Status)
	}
	if a.parseCount.Load() != 2 {
		t.Fatalf("expected no re-parse on running->idle transition, got %d", a.parseCount.Load())
	}

	// Same-size modification with new mtime invalidates cache.
	sameSizeLine1 := strings.Replace(line1, "hello A", "hello B", 1)
	writeFile(t, p1, sameSizeLine1)
	mtime2 := baseTime.Add(2 * time.Second)
	if err := os.Chtimes(p1, mtime2, mtime2); err != nil {
		t.Fatal(err)
	}
	rec1Mod, err := a.ParseSessionFile(p1)
	if err != nil {
		t.Fatalf("ParseSessionFile same-size mod: %v", err)
	}
	if a.parseCount.Load() != 3 || rec1Mod.Messages[0].Markdown != "hello B" {
		t.Fatalf("expected re-parse on mtime change, parse=%d msg=%q", a.parseCount.Load(), rec1Mod.Messages[0].Markdown)
	}

	// Size change invalidates cache.
	appended := sameSizeLine1 + `{"type":"message","timestamp":"2026-12-02T10:00:05Z","message":{"role":"assistant","stopReason":"stop","content":"reply"}}` + "\n"
	writeFile(t, p1, appended)
	rec1App, err := a.ParseSessionFile(p1)
	if err != nil {
		t.Fatalf("ParseSessionFile size mod: %v", err)
	}
	if a.parseCount.Load() != 4 || len(rec1App.Messages) != 2 {
		t.Fatalf("expected re-parse on size change, parse=%d msgs=%d", a.parseCount.Load(), len(rec1App.Messages))
	}

	// Cancelled Discover must NOT evict cache entries.
	if err := os.Remove(p2); err != nil {
		t.Fatal(err)
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := a.Discover(canceledCtx, []string{projDir}); err == nil {
		t.Fatal("expected canceled Discover to return error")
	}
	if a.cache.Len() != 2 {
		t.Fatalf("canceled Discover must not evict cache, got len=%d", a.cache.Len())
	}

	// Completed Discover prunes deleted p2.
	recs, err = a.Discover(context.Background(), []string{projDir})
	if err != nil {
		t.Fatalf("Discover after delete: %v", err)
	}
	if len(recs) != 1 || a.cache.Len() != 1 {
		t.Fatalf("expected 1 session and cache len=1, got recs=%d cache=%d", len(recs), a.cache.Len())
	}

	// Direct ParseSessionFile on deleted file evicts from cache.
	if err := os.Remove(p1); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ParseSessionFile(p1); !os.IsNotExist(err) {
		t.Fatalf("expected ErrNotExist, got %v", err)
	}
	if a.cache.Len() != 0 {
		t.Fatalf("expected cache len=0 after ErrNotExist, got %d", a.cache.Len())
	}

	// Missing sessionsRoot clears all cached entries.
	writeFile(t, p1, appended)
	if _, err := a.ParseSessionFile(p1); err != nil {
		t.Fatal(err)
	}
	if a.cache.Len() != 1 {
		t.Fatalf("expected cache len=1, got %d", a.cache.Len())
	}
	if err := os.RemoveAll(sessionsRoot); err != nil {
		t.Fatal(err)
	}
	recs, err = a.Discover(context.Background(), []string{projDir})
	if err != nil {
		t.Fatalf("Discover missing root: %v", err)
	}
	if len(recs) != 0 || a.cache.Len() != 0 {
		t.Fatalf("expected cleared cache when sessionsRoot missing, recs=%d cache=%d", len(recs), a.cache.Len())
	}
}

func TestOMPParseCacheConcurrency(t *testing.T) {
	sessionsRoot := t.TempDir()
	projDir := filepath.Join(t.TempDir(), "app")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	p1 := filepath.Join(sessionsRoot, "s1.jsonl")
	writeFile(t, p1, strings.Join([]string{
		`{"type":"session","id":"omp-race","cwd":"` + projDir + `"}`,
		`{"type":"message","timestamp":"2026-12-02T10:00:01Z","message":{"role":"user","content":"hi"}}`,
	}, "\n")+"\n")

	a := New(sessionsRoot, "omp")
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for range 25 {
				if id%2 == 0 {
					recs, err := a.Discover(context.Background(), []string{projDir})
					if err != nil {
						t.Errorf("Discover error: %v", err)
						return
					}
					for i := range recs {
						recs[i].Title = "mutated"
						if len(recs[i].Messages) > 0 {
							recs[i].Messages[0].Markdown = "mutated"
						}
					}
				} else {
					rec, err := a.ParseSessionFile(p1)
					if err != nil {
						t.Errorf("ParseSessionFile error: %v", err)
						return
					}
					rec.Title = "mutated"
					if len(rec.Messages) > 0 {
						rec.Messages[0].Markdown = "mutated"
					}
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestOMPAskToolResultSurfacesUserRepliesAndStripsOtherTools(t *testing.T) {
	dir := t.TempDir()
	fpath := filepath.Join(dir, "s-ask.jsonl")
	fixture := strings.Join([]string{
		`{"type":"session","id":"omp-ask","cwd":"/tmp/app"}`,
		`{"type":"message","timestamp":"2026-12-15T10:00:00Z","message":{"role":"user","content":"Configure storage"}}`,
		`{"type":"message","timestamp":"2026-12-15T10:00:01Z","message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"toolCall","name":"ask"}]}}`,
		`{"type":"message","timestamp":"2026-12-15T10:00:02Z","message":{"role":"toolResult","toolName":"ask","isError":false,"content":[{"type":"text","text":"User selected: SQLite"}]}}`,
		`{"type":"message","timestamp":"2026-12-15T10:00:03Z","message":{"role":"toolResult","toolName":"read","isError":false,"content":[{"type":"text","text":"SECRET_FILE_BYTES"}]}}`,
		`{"type":"message","timestamp":"2026-12-15T10:00:04Z","message":{"role":"toolResult","toolName":"ask","isError":false,"content":[{"type":"text","text":"User provided custom input: Store in ~/.actrl/state.db"}]}}`,
		`{"type":"message","timestamp":"2026-12-15T10:00:05Z","message":{"role":"toolResult","toolName":"ask","isError":false,"content":[{"type":"text","text":"User answers:\n1. Mode: WAL\n2. Backup: Daily"}]}}`,
		`{"type":"message","timestamp":"2026-12-15T10:00:06Z","message":{"role":"toolResult","toolName":"ask","isError":false,"content":[],"details":{"selectedOptions":["Yes"]}}}`,
		// Error and cancelled ask results must be skipped.
		`{"type":"message","timestamp":"2026-12-15T10:00:07Z","message":{"role":"toolResult","toolName":"ask","isError":true,"content":[{"type":"text","text":"User selected: Should not appear"}]}}`,
		`{"type":"message","timestamp":"2026-12-15T10:00:08Z","message":{"role":"toolResult","toolName":"ask","isError":false,"content":[{"type":"text","text":"User cancelled"}]}}`,
		`{"type":"message","timestamp":"2026-12-15T10:00:09Z","message":{"role":"toolResult","toolName":"ask","isError":false,"content":[{"type":"text","text":"User selected: Cancelled by details"}],"details":{"cancelled":true}}}`,
		`{"type":"message","timestamp":"2026-12-15T10:00:10Z","message":{"role":"bashExecution","command":"ls","content":"SECRET_BASH"}}`,
	}, "\n") + "\n"
	writeFile(t, fpath, fixture)

	a := New(dir, "omp")
	rec, err := a.ParseSessionFile(fpath)
	if err != nil {
		t.Fatalf("ParseSessionFile: %v", err)
	}
	if rec.Status != "running" {
		t.Fatalf("expected status=running while waiting for assistant after toolResult, got %q", rec.Status)
	}
	if rec.Title != "Configure storage" {
		t.Fatalf("unexpected title: %q", rec.Title)
	}
	if rec.LatestAssistantSeq != 0 {
		t.Fatalf("ask toolResult must never advance LatestAssistantSeq, got %d", rec.LatestAssistantSeq)
	}
	want := []string{
		"Configure storage",
		"SQLite",
		"Store in ~/.actrl/state.db",
		"1. Mode: WAL\n2. Backup: Daily",
		"Yes",
	}
	if len(rec.Messages) != len(want) {
		t.Fatalf("expected %d user messages, got %d: %+v", len(want), len(rec.Messages), rec.Messages)
	}
	for i, w := range want {
		if rec.Messages[i].Role != "user" || rec.Messages[i].Markdown != w {
			t.Fatalf("msg[%d] got=(role=%q md=%q) want=(role=user md=%q)", i, rec.Messages[i].Role, rec.Messages[i].Markdown, w)
		}
	}
	if rec.LatestUserSeq != int64(len(want)) {
		t.Fatalf("expected LatestUserSeq=%d, got %d", len(want), rec.LatestUserSeq)
	}
}
