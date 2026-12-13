package codex

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cory/actrls/internal/agent/adapters"
	"github.com/cory/actrls/internal/agent/config"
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
