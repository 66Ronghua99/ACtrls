package codex

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/adapters"
	"github.com/66Ronghua99/Hydra/internal/agent/config"
)

func TestCodexParserStripsReasoningAndToolsAndHandlesCorruptLines(t *testing.T) {
	dir := t.TempDir()
	fpath := filepath.Join(dir, "rollout-test.jsonl")
	fixture := strings.Join([]string{
		`{"type":"session_meta","timestamp":"2026-12-02T10:00:00Z","payload":{"session_id":"codex-s1","cwd":"/tmp/proj"}}`,
		`{"type":"response_item","timestamp":"2026-12-02T10:00:01Z","payload":{"type":"message","role":"developer","content":[{"type":"input_text","text":"DEVELOPER SECRET"}]}}`,
		`{"type":"response_item","timestamp":"2026-12-02T10:00:01Z","payload":{"type":"message","role":"system","content":[{"type":"input_text","text":"SYSTEM SECRET"}]}}`,
		`{"type":"response_item","timestamp":"2026-12-02T10:00:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix the bug"},{"type":"output_text","text":"wrong block type"}]}}`,
		`{"type":"event_msg","timestamp":"2026-12-02T10:00:03Z","payload":{"type":"task_started"}}`,
		`{"type":"response_item","timestamp":"2026-12-02T10:00:04Z","payload":{"type":"reasoning","summary":["thinking hard"]}}`,
		`{"type":"response_item","timestamp":"2026-12-02T10:00:05Z","payload":{"type":"function_call","name":"shell","arguments":"ls"}}`,
		`{"type":"response_item","timestamp":"2026-12-02T10:00:05Z","payload":{"type":"function_call_output","call_id":"c1","output":"file1.go"}}`,
		`{corrupt truncated json line`,
		`{"type":"response_item","timestamp":"2026-12-02T10:00:06Z","payload":{"type":"message","role":"assistant","content":[{"type":"reasoning","text":"hidden"},{"type":"output_text","text":"## Done\nBug fixed."}]}}`,
		`{"type":"event_msg","timestamp":"2026-12-02T10:00:07Z","payload":{"type":"task_complete"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(fpath, []byte(fixture), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	a := New(dir, "codex")
	rec, err := a.ParseSessionFile(fpath)
	if err != nil {
		t.Fatalf("ParseSessionFile: %v", err)
	}
	if rec.SessionID != "codex-s1" || rec.ProjectPath != "/tmp/proj" || rec.Status != "idle" {
		t.Fatalf("unexpected meta: %+v", rec)
	}
	if rec.Title != "Fix the bug" {
		t.Fatalf("unexpected title: %q", rec.Title)
	}
	if len(rec.Messages) != 2 {
		t.Fatalf("expected exactly 2 clean messages (user + assistant), got %d: %+v", len(rec.Messages), rec.Messages)
	}
	if rec.Messages[0].Role != "user" || rec.Messages[0].Markdown != "Fix the bug" {
		t.Fatalf("unexpected user message: %+v", rec.Messages[0])
	}
	if rec.Messages[1].Role != "assistant" || rec.Messages[1].Markdown != "## Done\nBug fixed." {
		t.Fatalf("unexpected assistant message: %+v", rec.Messages[1])
	}
	if rec.LatestUserSeq != 1 || rec.LatestAssistantSeq != 2 {
		t.Fatalf("unexpected seqs: user=%d assistant=%d", rec.LatestUserSeq, rec.LatestAssistantSeq)
	}
	seqBefore := rec.LatestAssistantSeq

	// Appending non-content lines must NOT advance LatestAssistantSeq.
	f, err := os.OpenFile(fpath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open append: %v", err)
	}
	_, _ = f.WriteString(`{"type":"token_usage_record","payload":{"usage":100}}` + "\n")
	_, _ = f.WriteString(`{"type":"response_item","payload":{"type":"reasoning","summary":["more thought"]}}` + "\n")
	_, _ = f.WriteString(`{"type":"response_item","payload":{"type":"function_call_output","output":"tool stdout"}}` + "\n")
	_, _ = f.WriteString(`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"   "}]}}` + "\n")
	_, _ = f.WriteString(`{"type":"event_msg","payload":{"type":"task_started"}}` + "\n")
	if err := f.Close(); err != nil {
		t.Fatalf("close append: %v", err)
	}

	rec2, err := a.ParseSessionFile(fpath)
	if err != nil {
		t.Fatalf("ParseSessionFile after append: %v", err)
	}
	if rec2.LatestAssistantSeq != seqBefore {
		t.Fatalf("LatestAssistantSeq must not change without new assistant content: before=%d after=%d", seqBefore, rec2.LatestAssistantSeq)
	}
	if len(rec2.Messages) != 2 {
		t.Fatalf("non-content lines must not add messages, got %d", len(rec2.Messages))
	}
	if rec2.Status != "running" {
		t.Fatalf("expected status running after task_started, got %q", rec2.Status)
	}
}

func TestCodexParserSkipsOversizedLineAndParsesSubsequentMessages(t *testing.T) {
	dir := t.TempDir()
	fpath := filepath.Join(dir, "huge-tool-output.jsonl")

	hugePayload := strings.Repeat("A", adapters.MaxJSONLLineBytes+1024*1024) // > 8 MiB
	f, err := os.Create(fpath)
	if err != nil {
		t.Fatalf("create fixture: %v", err)
	}
	lines := []string{
		`{"type":"session_meta","timestamp":"2026-12-02T10:00:00Z","payload":{"id":"codex-huge","cwd":"/tmp/proj"}}`,
		`{"type":"response_item","timestamp":"2026-12-02T10:00:01Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Run huge dump"}]}}`,
		`{"type":"response_item","timestamp":"2026-12-02T10:00:02Z","payload":{"type":"function_call_output","output":"` + hugePayload + `"}}`,
		`{"type":"response_item","timestamp":"2026-12-02T10:00:03Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Survived oversized line!"}]}}`,
		`{"type":"event_msg","timestamp":"2026-12-02T10:00:04Z","payload":{"type":"turn_aborted"}}`,
	}
	for _, l := range lines {
		if _, err := f.WriteString(l + "\n"); err != nil {
			_ = f.Close()
			t.Fatalf("write line: %v", err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close fixture: %v", err)
	}

	a := New(dir, "codex")
	rec, err := a.ParseSessionFile(fpath)
	if err != nil {
		t.Fatalf("ParseSessionFile failed on oversized line: %v", err)
	}
	if rec.SessionID != "codex-huge" {
		t.Fatalf("expected session id from payload.id fallback, got %q", rec.SessionID)
	}
	if rec.Status != "idle" {
		t.Fatalf("expected idle after turn_aborted, got %q", rec.Status)
	}
	if len(rec.Messages) != 2 {
		t.Fatalf("expected 2 messages across oversized line, got %d", len(rec.Messages))
	}
	if rec.Messages[1].Markdown != "Survived oversized line!" {
		t.Fatalf("subsequent message dropped or corrupted: %q", rec.Messages[1].Markdown)
	}
}

func TestCodexDiscoverFiltersAllowedRootsAndSkipsUnreadable(t *testing.T) {
	base := t.TempDir()
	allowedRoot := filepath.Join(base, "allowed")
	allowedProj := filepath.Join(allowedRoot, "repo-a")
	outsideProj := filepath.Join(base, "outside", "repo-b")
	sessionsRoot := filepath.Join(base, "sessions", "2026", "12")

	for _, d := range []string{allowedProj, outsideProj, sessionsRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	allowedFile := filepath.Join(sessionsRoot, "allowed.jsonl")
	outsideFile := filepath.Join(sessionsRoot, "outside.jsonl")
	emptyCWDFile := filepath.Join(sessionsRoot, "empty-cwd.jsonl")
	corruptFile := filepath.Join(sessionsRoot, "corrupt.jsonl")
	unreadableFile := filepath.Join(sessionsRoot, "unreadable.jsonl")
	outsideSessionTarget := filepath.Join(base, "outside", "escaped.jsonl")

	write := func(p, content string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	write(allowedFile, `{"type":"session_meta","payload":{"session_id":"s-allowed","cwd":"`+allowedProj+`"}}`+"\n"+
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}}`+"\n")
	write(outsideFile, `{"type":"session_meta","payload":{"session_id":"s-outside","cwd":"`+outsideProj+`"}}`+"\n"+
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"secret"}]}}`+"\n")
	write(emptyCWDFile, `{"type":"session_meta","payload":{"session_id":"s-empty-cwd","cwd":""}}`+"\n"+
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"no cwd"}]}}`+"\n")
	write(corruptFile, `{not valid json at all`+"\n")
	write(unreadableFile, `{"type":"session_meta","payload":{"session_id":"s-unreadable","cwd":"`+allowedProj+`"}}`+"\n")
	if err := os.Chmod(unreadableFile, 0o000); err != nil {
		t.Fatalf("chmod unreadable: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadableFile, 0o644) })

	// Symlink inside sessionsRoot pointing outside sessionsRoot must be blocked even if cwd is allowed.
	write(outsideSessionTarget, `{"type":"session_meta","payload":{"session_id":"s-symlink-escape","cwd":"`+allowedProj+`"}}`+"\n"+
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"escaped"}]}}`+"\n")
	if err := os.Symlink(outsideSessionTarget, filepath.Join(sessionsRoot, "escape.jsonl")); err != nil {
		t.Fatalf("symlink escape: %v", err)
	}

	a := New(filepath.Join(base, "sessions"), "codex")
	recs, err := a.Discover(context.Background(), []string{allowedRoot})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("expected exactly 1 allowed session, got %d: %+v", len(recs), recs)
	}
	if recs[0].SessionID != "s-allowed" {
		t.Fatalf("expected s-allowed, got %q", recs[0].SessionID)
	}

	// Empty allowedRoots must fail closed.
	recsNoRoots, err := a.Discover(context.Background(), nil)
	if err != nil || len(recsNoRoots) != 0 {
		t.Fatalf("expected 0 sessions when allowedRoots is empty, got %+v err=%v", recsNoRoots, err)
	}

	// Missing sessions root degrades cleanly.
	missing := New(filepath.Join(base, "does-not-exist"), "codex")
	recsMissing, err := missing.Discover(context.Background(), []string{allowedRoot})
	if err != nil || len(recsMissing) != 0 {
		t.Fatalf("expected empty result for missing root, got recs=%v err=%v", recsMissing, err)
	}
}

func TestCodexRunFollowUpAndNewSessionSecurityGuards(t *testing.T) {
	a := New(t.TempDir(), "codex")
	ctx := context.Background()

	badIDs := []string{
		"",
		"   ",
		"--yolo",
		"-c",
		"--dangerously-bypass-approvals-and-sandbox",
		".",
		"..",
		"foo/bar",
		`foo\bar`,
		"id\n--yolo",
		"id\rfoo",
		"id\x00bar",
		" leading-space",
	}
	for _, badID := range badIDs {
		_, err := a.RunFollowUp(ctx, adapters.SessionRecord{SessionID: badID, ProjectPath: "/tmp/proj"}, "hello", adapters.PromptOptions{})
		if err == nil {
			t.Fatalf("RunFollowUp must reject unsafe session id %q", badID)
		}
	}

	// RunFollowUp must reject empty/blank ProjectPath so CLI never runs in agent-server's CWD.
	for _, emptyPath := range []string{"", "   "} {
		if _, err := a.RunFollowUp(ctx, adapters.SessionRecord{SessionID: "codex-s1", ProjectPath: emptyPath}, "hello", adapters.PromptOptions{}); err == nil {
			t.Fatalf("RunFollowUp must reject empty ProjectPath %q", emptyPath)
		}
	}

	// AllowFullAccess=false must NEVER emit --dangerously-bypass-approvals-and-sandbox.
	cmdDenied, err := a.RunFollowUp(ctx, adapters.SessionRecord{SessionID: "codex-s1", ProjectPath: "/tmp/proj"}, "-flag-looking-prompt", adapters.PromptOptions{
		PermissionMode: "full-access",
		Policy: config.CLIPolicy{
			DefaultPermission: "full-access",
			AllowFullAccess:   false,
		},
	})
	if err != nil {
		t.Fatalf("RunFollowUp denied full-access: %v", err)
	}
	if slices.Contains(cmdDenied.Args, "--dangerously-bypass-approvals-and-sandbox") {
		t.Fatalf("AllowFullAccess=false must never pass bypass flag: %v", cmdDenied.Args)
	}
	wantDenied := []string{"codex", "exec", "--sandbox", "workspace-write", "resume", "--", "codex-s1", "-flag-looking-prompt"}
	if !slices.Equal(cmdDenied.Args, wantDenied) {
		t.Fatalf("unexpected args when AllowFullAccess=false: got %v want %v", cmdDenied.Args, wantDenied)
	}
	if cmdDenied.Dir != "/tmp/proj" {
		t.Fatalf("unexpected cmd.Dir: %q", cmdDenied.Dir)
	}

	// AllowFullAccess=true + PermissionMode="full-access" permits bypass flag and BinaryPath override.
	cmdAllowed, err := a.RunFollowUp(ctx, adapters.SessionRecord{SessionID: "codex-s1", ProjectPath: "/tmp/proj"}, "ship it", adapters.PromptOptions{
		PermissionMode: "full-access",
		Policy: config.CLIPolicy{
			AllowFullAccess: true,
			BinaryPath:      "/usr/local/bin/codex-custom",
		},
	})
	if err != nil {
		t.Fatalf("RunFollowUp allowed full-access: %v", err)
	}
	wantAllowed := []string{"/usr/local/bin/codex-custom", "exec", "--dangerously-bypass-approvals-and-sandbox", "resume", "--", "codex-s1", "ship it"}
	if !slices.Equal(cmdAllowed.Args, wantAllowed) {
		t.Fatalf("unexpected args when AllowFullAccess=true: got %v want %v", cmdAllowed.Args, wantAllowed)
	}

	// RunNewSession rejects empty projectPath and separates dash-prefixed prompts with --.
	if _, err := a.RunNewSession(ctx, "   ", "hello", adapters.PromptOptions{}); err == nil {
		t.Fatalf("RunNewSession must reject empty projectPath")
	}
	cmdNew, err := a.RunNewSession(ctx, "/tmp/proj", "--dangerously-bypass-approvals-and-sandbox", adapters.PromptOptions{
		PermissionMode: "full-access",
		Policy:         config.CLIPolicy{AllowFullAccess: false},
	})
	if err != nil {
		t.Fatalf("RunNewSession: %v", err)
	}
	wantNew := []string{"codex", "exec", "--sandbox", "workspace-write", "--", "--dangerously-bypass-approvals-and-sandbox"}
	if !slices.Equal(cmdNew.Args, wantNew) {
		t.Fatalf("unexpected RunNewSession args: got %v want %v", cmdNew.Args, wantNew)
	}
	if cmdNew.Dir != "/tmp/proj" {
		t.Fatalf("unexpected RunNewSession Dir: %q", cmdNew.Dir)
	}

	// Literal "-" prompt sets Stdin so codex does not block waiting on parent stdin.
	cmdDash, err := a.RunNewSession(ctx, "/tmp/proj", "-", adapters.PromptOptions{})
	if err != nil {
		t.Fatalf("RunNewSession literal dash: %v", err)
	}
	if cmdDash.Stdin == nil {
		t.Fatalf("expected non-nil Stdin when prompt is literal '-'")
	}
}

func TestCodexAutomatedClassificationStaleRunningAndSystemPromptStripping(t *testing.T) {
	dir := t.TempDir()

	// 1. Subagent review session with unclosed task_started and injected AGENTS.md/environment_context.
	reviewPath := filepath.Join(dir, "rollout-review.jsonl")
	reviewFixture := strings.Join([]string{
		`{"type":"session_meta","timestamp":"2026-12-03T02:33:12Z","payload":{"id":"rev-1","cwd":"/tmp/proj","originator":"codex_exec","source":{"subagent":"review"}}}`,
		`{"type":"event_msg","timestamp":"2026-12-03T02:33:12Z","payload":{"type":"task_started"}}`,
		`{"type":"response_item","timestamp":"2026-12-03T02:33:12Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"# AGENTS.md instructions for /tmp/proj\n\n<INSTRUCTIONS>huge prompt</INSTRUCTIONS>"},{"type":"input_text","text":"<environment_context>\n  <cwd>/tmp/proj</cwd>\n</environment_context>"}]}}`,
		`{"type":"response_item","timestamp":"2026-12-03T02:33:13Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Review the current diff"}]}}`,
		`{"type":"response_item","timestamp":"2026-12-03T02:33:20Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"LGTM with 1 minor note."}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(reviewPath, []byte(reviewFixture), 0o644); err != nil {
		t.Fatal(err)
	}

	a := New(dir, "codex")
	revRec, err := a.ParseSessionFile(reviewPath)
	if err != nil {
		t.Fatalf("ParseSessionFile review: %v", err)
	}
	if !revRec.IsAutomated {
		t.Fatalf("expected subagent review session to be IsAutomated=true")
	}
	if revRec.Status != "idle" {
		t.Fatalf("automated session with unclosed task_started must not stick in running, got %q", revRec.Status)
	}
	if revRec.Title != "Review the current diff" {
		t.Fatalf("expected clean title without AGENTS.md injection, got %q", revRec.Title)
	}
	if len(revRec.Messages) != 2 || revRec.Messages[0].Markdown != "Review the current diff" || revRec.Messages[1].Markdown != "LGTM with 1 minor note." {
		t.Fatalf("expected injected user blocks stripped, got %+v", revRec.Messages)
	}

	// 2. Interactive human session with unclosed task_started becomes idle once stale (>5m).
	humanPath := filepath.Join(dir, "rollout-human.jsonl")
	humanFixture := strings.Join([]string{
		`{"type":"session_meta","timestamp":"2026-12-07T10:52:37Z","payload":{"id":"human-1","cwd":"/tmp/proj","originator":"Codex Desktop","source":"vscode"}}`,
		`{"type":"event_msg","timestamp":"2026-12-07T10:52:38Z","payload":{"type":"task_started"}}`,
		`{"type":"response_item","timestamp":"2026-12-07T10:52:38Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<user_action>ignored</user_action>"},{"type":"input_text","text":"Build dashboard"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(humanPath, []byte(humanFixture), 0o644); err != nil {
		t.Fatal(err)
	}

	freshRec, err := a.ParseSessionFile(humanPath)
	if err != nil {
		t.Fatalf("ParseSessionFile human fresh: %v", err)
	}
	if freshRec.IsAutomated {
		t.Fatalf("expected Codex Desktop vscode session to be IsAutomated=false")
	}
	if freshRec.Status != "running" {
		t.Fatalf("expected fresh interactive session with open task_started to be running, got %q", freshRec.Status)
	}
	if len(freshRec.Messages) != 1 || freshRec.Messages[0].Markdown != "Build dashboard" || freshRec.Title != "Build dashboard" {
		t.Fatalf("unexpected human messages/title: %+v", freshRec)
	}

	// Advance clock by 6 minutes -> stale open task_started must normalize to idle.
	a.nowFunc = func() time.Time { return time.Now().Add(6 * time.Minute) }
	staleRec, err := a.ParseSessionFile(humanPath)
	if err != nil {
		t.Fatalf("ParseSessionFile human stale: %v", err)
	}
	if staleRec.Status != "idle" {
		t.Fatalf("expected stale unclosed task_started to normalize to idle, got %q", staleRec.Status)
	}
}

func TestCodexUserImageMarkerParsing(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "rollout-img.jsonl")
	fixture := strings.Join([]string{
		`{"type":"session_meta","payload":{"id":"img-1","cwd":"/tmp/proj"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,AAAA"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Check screenshots"},{"type":"input_image","image_url":"data:image/png;base64,BBBB"},{"type":"input_image","image_url":"data:image/png;base64,CCCC"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(p, []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}
	a := New(dir, "codex")
	rec, err := a.ParseSessionFile(p)
	if err != nil {
		t.Fatalf("ParseSessionFile: %v", err)
	}
	if len(rec.Messages) != 2 {
		t.Fatalf("expected 2 user messages, got %+v", rec.Messages)
	}
	if rec.Messages[0].Markdown != "[Image]" {
		t.Fatalf("expected [Image] marker, got %q", rec.Messages[0].Markdown)
	}
	if rec.Messages[1].Markdown != "Check screenshots\n\n[2 images]" {
		t.Fatalf("expected text + [2 images], got %q", rec.Messages[1].Markdown)
	}
}

func TestCodexParseCacheHitInvalidationEvictionAndRunningTransition(t *testing.T) {
	sessionsRoot := t.TempDir()
	projDir := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}

	p1 := filepath.Join(sessionsRoot, "rollout-1.jsonl")
	p2 := filepath.Join(sessionsRoot, "rollout-2.jsonl")
	line1 := strings.Join([]string{
		`{"type":"session_meta","timestamp":"2026-12-02T10:00:00Z","payload":{"session_id":"c1","cwd":"` + projDir + `"}}`,
		`{"type":"event_msg","timestamp":"2026-12-02T10:00:01Z","payload":{"type":"task_started"}}`,
		`{"type":"response_item","timestamp":"2026-12-02T10:00:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello A"}]}}`,
	}, "\n") + "\n"
	line2 := strings.Join([]string{
		`{"type":"session_meta","timestamp":"2026-12-02T10:00:00Z","payload":{"session_id":"c2","cwd":"` + projDir + `"}}`,
		`{"type":"response_item","timestamp":"2026-12-02T10:00:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"second"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(p1, []byte(line1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p2, []byte(line2), 0o644); err != nil {
		t.Fatal(err)
	}
	baseTime := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(p1, baseTime, baseTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p2, baseTime, baseTime); err != nil {
		t.Fatal(err)
	}

	currentNow := baseTime.Add(1 * time.Minute)
	a := New(sessionsRoot, "codex")
	a.nowFunc = func() time.Time { return currentNow }

	// Initial Discover parses both files once.
	recs, err := a.Discover(context.Background(), []string{projDir})
	if err != nil {
		t.Fatalf("Discover 1: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("expected 2 records, got %d", len(recs))
	}
	if got := a.parseCount.Load(); got != 2 {
		t.Fatalf("expected parseCount=2, got %d", got)
	}
	if a.cache.Len() != 2 {
		t.Fatalf("expected cache.Len()=2, got %d", a.cache.Len())
	}

	// Second Discover & direct ParseSessionFile hit cache without re-parsing.
	recs, err = a.Discover(context.Background(), []string{projDir})
	if err != nil {
		t.Fatalf("Discover 2: %v", err)
	}
	rec1, err := a.ParseSessionFile(p1)
	if err != nil {
		t.Fatalf("ParseSessionFile hit: %v", err)
	}
	if got := a.parseCount.Load(); got != 2 {
		t.Fatalf("expected parseCount to remain 2 on cache hits, got %d", got)
	}
	if rec1.Status != "running" {
		t.Fatalf("expected status=running within stale window, got %q", rec1.Status)
	}

	// Mutating returned record/Messages must not corrupt cache.
	rec1.Title = "TAMPERED"
	rec1.Messages[0].Markdown = "TAMPERED"
	rec1Again, err := a.ParseSessionFile(p1)
	if err != nil {
		t.Fatalf("ParseSessionFile after mutation: %v", err)
	}
	if rec1Again.Title != "hello A" || rec1Again.Messages[0].Markdown != "hello A" {
		t.Fatalf("cache was corrupted by caller mutation: %+v", rec1Again)
	}

	// Advancing nowFunc past runningStaleWindow transitions running -> idle on cache hit.
	currentNow = baseTime.Add(runningStaleWindow + time.Second)
	rec1Stale, err := a.ParseSessionFile(p1)
	if err != nil {
		t.Fatalf("ParseSessionFile stale: %v", err)
	}
	if rec1Stale.Status != "idle" {
		t.Fatalf("expected running->idle transition on cache hit, got %q", rec1Stale.Status)
	}
	if got := a.parseCount.Load(); got != 2 {
		t.Fatalf("expected no re-parse on running->idle transition, got %d", got)
	}
	recs, err = a.Discover(context.Background(), []string{projDir})
	if err != nil {
		t.Fatalf("Discover stale: %v", err)
	}
	for _, r := range recs {
		if r.SessionID == "c1" && r.Status != "idle" {
			t.Fatalf("expected Discover c1 status=idle after stale window, got %q", r.Status)
		}
	}
	if got := a.parseCount.Load(); got != 2 {
		t.Fatalf("expected parseCount=2 after Discover cache hit, got %d", got)
	}

	// Same-size modification with new mtime invalidates cache.
	sameSizeLine1 := strings.Replace(line1, "hello A", "hello B", 1)
	if len(sameSizeLine1) != len(line1) {
		t.Fatalf("test setup error: expected same byte size")
	}
	if err := os.WriteFile(p1, []byte(sameSizeLine1), 0o644); err != nil {
		t.Fatal(err)
	}
	mtime2 := baseTime.Add(2 * time.Second)
	if err := os.Chtimes(p1, mtime2, mtime2); err != nil {
		t.Fatal(err)
	}
	rec1Mod, err := a.ParseSessionFile(p1)
	if err != nil {
		t.Fatalf("ParseSessionFile same-size mod: %v", err)
	}
	if got := a.parseCount.Load(); got != 3 {
		t.Fatalf("expected parseCount=3 after mtime change, got %d", got)
	}
	if rec1Mod.Messages[0].Markdown != "hello B" {
		t.Fatalf("expected updated content 'hello B', got %q", rec1Mod.Messages[0].Markdown)
	}

	// Size change invalidates cache.
	appended := sameSizeLine1 + `{"type":"response_item","timestamp":"2026-12-02T10:00:05Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"reply"}]}}` + "\n"
	if err := os.WriteFile(p1, []byte(appended), 0o644); err != nil {
		t.Fatal(err)
	}
	rec1Appended, err := a.ParseSessionFile(p1)
	if err != nil {
		t.Fatalf("ParseSessionFile size mod: %v", err)
	}
	if got := a.parseCount.Load(); got != 4 {
		t.Fatalf("expected parseCount=4 after size change, got %d", got)
	}
	if len(rec1Appended.Messages) != 2 || rec1Appended.LatestAssistantMarkdown != "reply" {
		t.Fatalf("expected appended reply, got %+v", rec1Appended.Messages)
	}

	// Cancelled Discover must NOT evict cached entries even if a file is deleted.
	if err := os.Remove(p2); err != nil {
		t.Fatal(err)
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := a.Discover(canceledCtx, []string{projDir}); err == nil {
		t.Fatal("expected canceled Discover to return error")
	}
	if a.cache.Len() != 2 {
		t.Fatalf("canceled Discover must not evict cache entries, got len=%d", a.cache.Len())
	}

	// Completed Discover prunes deleted p2.
	recs, err = a.Discover(context.Background(), []string{projDir})
	if err != nil {
		t.Fatalf("Discover after delete: %v", err)
	}
	if len(recs) != 1 || a.cache.Len() != 1 {
		t.Fatalf("expected 1 remaining session and cache len=1, got recs=%d cache=%d", len(recs), a.cache.Len())
	}

	// Direct ParseSessionFile on missing file deletes its cache entry.
	if err := os.Remove(p1); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ParseSessionFile(p1); !os.IsNotExist(err) {
		t.Fatalf("expected ErrNotExist, got %v", err)
	}
	if a.cache.Len() != 0 {
		t.Fatalf("expected cache len=0 after ErrNotExist delete, got %d", a.cache.Len())
	}

	// Repopulate cache and remove sessionsRoot -> Discover clears all cached entries.
	if err := os.WriteFile(p1, []byte(appended), 0o644); err != nil {
		t.Fatal(err)
	}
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
		t.Fatalf("expected empty recs and cleared cache when root missing, got recs=%d cache=%d", len(recs), a.cache.Len())
	}
}

func TestCodexParseCacheConcurrency(t *testing.T) {
	sessionsRoot := t.TempDir()
	projDir := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sf := filepath.Join(sessionsRoot, "rollout-race.jsonl")
	base := strings.Join([]string{
		`{"type":"session_meta","timestamp":"2026-12-02T10:00:00Z","payload":{"session_id":"race-1","cwd":"` + projDir + `"}}`,
		`{"type":"response_item","timestamp":"2026-12-02T10:00:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(sf, []byte(base), 0o644); err != nil {
		t.Fatal(err)
	}

	a := New(sessionsRoot, "codex")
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
					rec, err := a.ParseSessionFile(sf)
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

func TestCodexRequestUserInputSurfacesRepliesWithTurnIDAndStripsOtherTools(t *testing.T) {
	dir := t.TempDir()
	fpath := filepath.Join(dir, "rollout-ask.jsonl")
	fixture := strings.Join([]string{
		`{"type":"session_meta","timestamp":"2026-12-15T10:00:00Z","payload":{"session_id":"codex-ask","cwd":"/tmp/proj"}}`,
		`{"type":"turn_context","timestamp":"2026-12-15T10:00:01Z","payload":{"turn_id":"turn-1"}}`,
		`{"type":"response_item","timestamp":"2026-12-15T10:00:01Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Create service"}]}}`,
		// Normal shell tool call + output must stay stripped.
		`{"type":"response_item","timestamp":"2026-12-15T10:00:02Z","payload":{"type":"function_call","name":"shell","call_id":"call-sh","arguments":"{\"cmd\":\"ls\"}"}}`,
		`{"type":"response_item","timestamp":"2026-12-15T10:00:02Z","payload":{"type":"function_call_output","call_id":"call-sh","output":"SECRET_SHELL_OUTPUT"}}`,
		// Single-question request_user_input
		`{"type":"response_item","timestamp":"2026-12-15T10:00:03Z","payload":{"type":"function_call","name":"request_user_input","call_id":"call-q1","arguments":"{\"questions\":[{\"id\":\"lang\",\"header\":\"Language\"}]}"}}`,
		`{"type":"response_item","timestamp":"2026-12-15T10:00:04Z","payload":{"type":"function_call_output","call_id":"call-q1","output":"{\"answers\":{\"lang\":{\"answers\":[\"Go\"]}}}"}}`,
		// Multi-question request_user_input preserves question order & headers
		`{"type":"response_item","timestamp":"2026-12-15T10:00:05Z","payload":{"type":"function_call","name":"request_user_input","call_id":"call-q2","arguments":"{\"questions\":[{\"id\":\"z_db\",\"header\":\"Database\"},{\"id\":\"a_auth\",\"header\":\"Auth\"}]}"}}`,
		`{"type":"response_item","timestamp":"2026-12-15T10:00:06Z","payload":{"type":"function_call_output","call_id":"call-q2","output":"{\"answers\":{\"a_auth\":{\"answers\":[\"Ed25519\",\"TOTP\"]},\"z_db\":{\"answers\":[\"SQLite\"]}}}"}}`,
		// Cancelled (empty answers) & errored request_user_input must be skipped
		`{"type":"response_item","timestamp":"2026-12-15T10:00:07Z","payload":{"type":"function_call","name":"request_user_input","call_id":"call-empty","arguments":"{}"}}`,
		`{"type":"response_item","timestamp":"2026-12-15T10:00:07Z","payload":{"type":"function_call_output","call_id":"call-empty","output":"{\"answers\":{}}"}}`,
		`{"type":"response_item","timestamp":"2026-12-15T10:00:08Z","payload":{"type":"function_call","name":"request_user_input","call_id":"call-err","arguments":"{}"}}`,
		`{"type":"response_item","timestamp":"2026-12-15T10:00:08Z","payload":{"type":"function_call_output","call_id":"call-err","output":"User cancelled"}}`,
		`{"type":"response_item","timestamp":"2026-12-15T10:00:09Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Service scaffolded."}]}}`,
		`{"type":"event_msg","timestamp":"2026-12-15T10:00:10Z","payload":{"type":"task_complete"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(fpath, []byte(fixture), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	a := New(dir, "codex")
	rec, err := a.ParseSessionFile(fpath)
	if err != nil {
		t.Fatalf("ParseSessionFile: %v", err)
	}
	if rec.Title != "Create service" {
		t.Fatalf("unexpected title: %q", rec.Title)
	}
	want := []struct {
		role   string
		md     string
		turnID string
	}{
		{"user", "Create service", "turn-1"},
		{"user", "Go", "turn-1"},
		{"user", "Database: SQLite\nAuth: Ed25519, TOTP", "turn-1"},
		{"assistant", "Service scaffolded.", "turn-1"},
	}
	if len(rec.Messages) != len(want) {
		t.Fatalf("expected %d messages, got %d: %+v", len(want), len(rec.Messages), rec.Messages)
	}
	for i, w := range want {
		got := rec.Messages[i]
		if got.Role != w.role || got.Markdown != w.md || got.TurnID != w.turnID {
			t.Fatalf("msg[%d] got=(role=%q md=%q turn=%q) want=(role=%q md=%q turn=%q)", i, got.Role, got.Markdown, got.TurnID, w.role, w.md, w.turnID)
		}
	}
	if rec.LatestUserSeq != 3 || rec.LatestAssistantSeq != 4 {
		t.Fatalf("unexpected seqs: user=%d assistant=%d", rec.LatestUserSeq, rec.LatestAssistantSeq)
	}
}

func TestCodexAdapterClearsTurnIDAtTurnEndAndHandlesTurnStarted(t *testing.T) {
	dir := t.TempDir()
	fpath := filepath.Join(dir, "rollout-turn-boundary.jsonl")
	fixture := strings.Join([]string{
		`{"type":"session_meta","timestamp":"2026-12-16T10:00:00Z","payload":{"session_id":"codex-turn-clear","cwd":"/tmp/proj"}}`,
		`{"type":"event_msg","timestamp":"2026-12-16T10:00:01Z","payload":{"type":"turn_started","turn_id":"turn-1"}}`,
		`{"type":"response_item","timestamp":"2026-12-16T10:00:01Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"First question"}]}}`,
		`{"type":"response_item","timestamp":"2026-12-16T10:00:02Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"First answer"}]}}`,
		`{"type":"event_msg","timestamp":"2026-12-16T10:00:03Z","payload":{"type":"task_complete"}}`,
		// Turn 2 user message written BEFORE turn_context must NOT inherit turn-1.
		`{"type":"response_item","timestamp":"2026-12-16T10:00:04Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Second question before turn_context"}]}}`,
		`{"type":"turn_context","timestamp":"2026-12-16T10:00:05Z","payload":{"turn_id":"turn-2"}}`,
		`{"type":"response_item","timestamp":"2026-12-16T10:00:06Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Second answer"}]}}`,
		`{"type":"event_msg","timestamp":"2026-12-16T10:00:07Z","payload":{"type":"turn_aborted"}}`,
		// Turn 3 user message after turn_aborted must NOT inherit turn-2.
		`{"type":"response_item","timestamp":"2026-12-16T10:00:08Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Third question after abort"}]}}`,
		`{"type":"event_msg","timestamp":"2026-12-16T10:00:09Z","payload":{"type":"turn_started","turn_id":"turn-3"}}`,
		`{"type":"event_msg","timestamp":"2026-12-16T10:00:10Z","payload":{"type":"turn_failed","message":"boom"}}`,
		// Turn 4 user message after turn_failed must NOT inherit turn-3.
		`{"type":"response_item","timestamp":"2026-12-16T10:00:11Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fourth question after failure"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(fpath, []byte(fixture), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	a := New(dir, "codex")
	rec, err := a.ParseSessionFile(fpath)
	if err != nil {
		t.Fatalf("ParseSessionFile: %v", err)
	}
	want := []struct {
		role   string
		md     string
		turnID string
	}{
		{"user", "First question", "turn-1"},
		{"assistant", "First answer", "turn-1"},
		{"user", "Second question before turn_context", ""},
		{"assistant", "Second answer", "turn-2"},
		{"user", "Third question after abort", ""},
		{"user", "Fourth question after failure", ""},
	}
	if len(rec.Messages) != len(want) {
		t.Fatalf("expected %d messages, got %d: %+v", len(want), len(rec.Messages), rec.Messages)
	}
	for i, w := range want {
		got := rec.Messages[i]
		if got.Role != w.role || got.Markdown != w.md || got.TurnID != w.turnID {
			t.Fatalf("msg[%d] got=(role=%q md=%q turn=%q) want=(role=%q md=%q turn=%q)", i, got.Role, got.Markdown, got.TurnID, w.role, w.md, w.turnID)
		}
	}
}

func TestCodexAdapterFiltersInjectedSkillAndAttributedXMLBlocks(t *testing.T) {
	dir := t.TempDir()
	fpath := filepath.Join(dir, "rollout-injected.jsonl")
	fixture := strings.Join([]string{
		`{"type":"session_meta","timestamp":"2026-12-16T10:00:00Z","payload":{"session_id":"codex-filter","cwd":"/tmp/proj"}}`,
		`{"type":"response_item","timestamp":"2026-12-16T10:00:01Z","payload":{"type":"message","role":"user","content":[` +
			`{"type":"input_text","text":"<skill>\nname: brainstorming\n</skill>"},` +
			`{"type":"input_text","text":"<skill name=\"hydra\">body</skill>"},` +
			`{"type":"input_text","text":"<subagent_notification id=\"sub-1\">done</subagent_notification>"},` +
			`{"type":"input_text","text":"<user_instructions>be concise</user_instructions>"},` +
			`{"type":"input_text","text":"<developer_instructions>internal</developer_instructions>"},` +
			`{"type":"input_text","text":"<ide_context version=\"2\">open files</ide_context>"},` +
			`{"type":"input_text","text":"<active_file path=\"main.go\"/>"},` +
			`{"type":"input_text","text":"<instructions>lowercase</instructions>"},` +
			`{"type":"input_text","text":"<apps_instructions>apps</apps_instructions>"},` +
			`{"type":"input_text","text":"<mcp_instructions>mcp</mcp_instructions>"},` +
			`{"type":"input_text","text":"Please explain how <skill> tags work"},` +
			`{"type":"input_text","text":"<skillset> list my skills"}` +
			`]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(fpath, []byte(fixture), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	a := New(dir, "codex")
	rec, err := a.ParseSessionFile(fpath)
	if err != nil {
		t.Fatalf("ParseSessionFile: %v", err)
	}
	if len(rec.Messages) != 1 {
		t.Fatalf("expected 1 filtered user message, got %d: %+v", len(rec.Messages), rec.Messages)
	}
	want := "Please explain how <skill> tags work\n\n<skillset> list my skills"
	if rec.Messages[0].Markdown != want {
		t.Fatalf("unexpected filtered markdown:\ngot:  %q\nwant: %q", rec.Messages[0].Markdown, want)
	}
}

func TestCodexSubagentForkedSessionMetaDoesNotCollideWithParent(t *testing.T) {
	base := t.TempDir()
	projDir := filepath.Join(base, "Sasiki")
	sessionsDir := filepath.Join(base, "sessions", "2026", "03", "29")
	for _, d := range []string{projDir, sessionsDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	write := func(name string, lines ...string) {
		t.Helper()
		p := filepath.Join(sessionsDir, name)
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	// Root human vscode session.
	write("rollout-2026-03-29T10-26-05-root-1.jsonl",
		`{"type":"session_meta","timestamp":"2026-03-29T10:26:05Z","payload":{"id":"root-1","cwd":"`+projDir+`","source":"vscode"}}`,
		`{"type":"response_item","timestamp":"2026-03-29T10:26:06Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Root prompt"}]}}`,
		`{"type":"response_item","timestamp":"2026-03-29T10:26:07Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Root answer"}]}}`,
	)
	// Depth-1 forked subagent carrying its own session_meta on line 1 and parent vscode session_meta on line 2.
	write("rollout-2026-03-29T23-50-30-child-1.jsonl",
		`{"type":"session_meta","timestamp":"2026-03-29T23:50:30Z","payload":{"id":"child-1","cwd":"`+projDir+`","source":{"subagent":{"thread_spawn":{"parent_thread_id":"root-1","depth":1}}}}}`,
		`{"type":"session_meta","timestamp":"2026-03-29T10:26:05Z","payload":{"id":"root-1","cwd":"`+projDir+`","source":"vscode"}}`,
		`{"type":"response_item","timestamp":"2026-03-29T23:50:31Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Child answer"}]}}`,
	)
	// Depth-2 forked subagent carrying child + parent + root session_meta chain.
	write("rollout-2026-03-29T23-51-03-grandchild-1.jsonl",
		`{"type":"session_meta","timestamp":"2026-03-29T23:51:03Z","payload":{"id":"grandchild-1","cwd":"`+projDir+`","source":{"subagent":{"thread_spawn":{"parent_thread_id":"child-1","depth":2}}}}}`,
		`{"type":"session_meta","timestamp":"2026-03-29T23:50:30Z","payload":{"id":"child-1","cwd":"`+projDir+`","source":{"subagent":{"thread_spawn":{"parent_thread_id":"root-1","depth":1}}}}}`,
		`{"type":"session_meta","timestamp":"2026-03-29T10:26:05Z","payload":{"id":"root-1","cwd":"`+projDir+`","source":"vscode"}}`,
		`{"type":"response_item","timestamp":"2026-03-29T23:51:04Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Grandchild answer"}]}}`,
	)
	// Newer Codex exec parent + review subagent where child payload.session_id == parent_thread_id.
	write("rollout-2026-12-11T11-34-40-parent-exec-1.jsonl",
		`{"type":"session_meta","timestamp":"2026-12-11T11:34:40Z","payload":{"id":"parent-exec-1","session_id":"parent-exec-1","cwd":"`+projDir+`","source":"exec"}}`,
		`{"type":"response_item","timestamp":"2026-12-11T11:34:41Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Exec answer"}]}}`,
	)
	write("rollout-2026-12-11T11-34-41-review-1.jsonl",
		`{"type":"session_meta","timestamp":"2026-12-11T11:34:41Z","payload":{"id":"review-1","session_id":"parent-exec-1","parent_thread_id":"parent-exec-1","cwd":"`+projDir+`","source":{"subagent":"review"}}}`,
		`{"type":"response_item","timestamp":"2026-12-11T11:34:42Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Review findings"}]}}`,
	)
	// Subagent identified solely via parent_thread_id even if source is a plain string.
	write("rollout-2026-12-11T11-35-00-parent-ref-1.jsonl",
		`{"type":"session_meta","timestamp":"2026-12-11T11:35:00Z","payload":{"id":"parent-ref-1","parent_thread_id":"root-1","cwd":"`+projDir+`","source":"cli"}}`,
		`{"type":"response_item","timestamp":"2026-12-11T11:35:01Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Child via parent_thread_id"}]}}`,
	)

	a := New(filepath.Join(base, "sessions"), "codex")
	recs, err := a.Discover(context.Background(), []string{projDir})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(recs) != 6 {
		t.Fatalf("expected 6 distinct sessions, got %d: %+v", len(recs), recs)
	}

	byID := make(map[string]adapters.SessionRecord, len(recs))
	for _, r := range recs {
		if _, dup := byID[r.SessionID]; dup {
			t.Fatalf("duplicate SessionID %q emitted by Discover", r.SessionID)
		}
		byID[r.SessionID] = r
	}

	wantExpected := map[string]struct {
		auto bool
		md   string
	}{
		"root-1":        {auto: false, md: "Root answer"},
		"child-1":       {auto: true, md: "Child answer"},
		"grandchild-1":  {auto: true, md: "Grandchild answer"},
		"parent-exec-1": {auto: true, md: "Exec answer"},
		"review-1":      {auto: true, md: "Review findings"},
		"parent-ref-1":  {auto: true, md: "Child via parent_thread_id"},
	}
	for id, want := range wantExpected {
		rec, ok := byID[id]
		if !ok {
			t.Fatalf("missing expected session %q in discovered set", id)
		}
		if rec.IsAutomated != want.auto {
			t.Fatalf("session %q: IsAutomated=%v, want %v", id, rec.IsAutomated, want.auto)
		}
		if rec.LatestAssistantMarkdown != want.md {
			t.Fatalf("session %q: LatestAssistantMarkdown=%q, want %q", id, rec.LatestAssistantMarkdown, want.md)
		}
	}
}

func TestCodexSubsequentSessionMetaBackfillsMissingFieldsWithoutOverwriting(t *testing.T) {
	dir := t.TempDir()
	fpath := filepath.Join(dir, "rollout-backfill.jsonl")
	fixture := strings.Join([]string{
		`{"type":"session_meta","timestamp":"2026-12-16T10:00:00Z","payload":null}`,
		`{"type":"session_meta","timestamp":"2026-12-16T10:00:00Z","payload":{"id":"s-primary","cwd":"","source":"vscode"}}`,
		`{"type":"session_meta","timestamp":"2026-12-16T10:00:01Z","payload":{"id":"s-ancestor","cwd":"/tmp/proj","source":"exec"}}`,
		`{"type":"response_item","timestamp":"2026-12-16T10:00:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(fpath, []byte(fixture), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	a := New(dir, "codex")
	rec, err := a.ParseSessionFile(fpath)
	if err != nil {
		t.Fatalf("ParseSessionFile: %v", err)
	}
	if rec.SessionID != "s-primary" {
		t.Fatalf("SessionID = %q, want %q", rec.SessionID, "s-primary")
	}
	if rec.ProjectPath != "/tmp/proj" {
		t.Fatalf("ProjectPath = %q, want %q", rec.ProjectPath, "/tmp/proj")
	}
	if rec.IsAutomated {
		t.Fatalf("expected IsAutomated=false from primary vscode session_meta")
	}
}
