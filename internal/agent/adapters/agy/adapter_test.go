package agy

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cory/actrls/internal/agent/adapters"
	"github.com/cory/actrls/internal/agent/config"
	_ "modernc.org/sqlite"
)

func TestAgyParserStripsThinkingAndToolCallsAndHandlesCorruptLines(t *testing.T) {
	root := t.TempDir()
	logDir := filepath.Join(root, "conv-123", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	tp := filepath.Join(logDir, "transcript.jsonl")
	fixture := strings.Join([]string{
		`{"type":"SYSTEM_MESSAGE","content":"ignore me"}`,
		`{"type":"GENERIC","content":"tool stdout should never appear"}`,
		`{"type":"USER_INPUT","content":"Design ACtrls","created_at":"2026-12-02T10:00:00Z"}`,
		`{"type":"PLANNER_RESPONSE","thinking":"secret thoughts","tool_calls":[{"name":"read_file"}],"content":""}`,
		`{broken json`,
		`{"type":"PLANNER_RESPONSE","thinking":"more thoughts","tool_calls":[],"content":"Here is the **Markdown** spec.","created_at":"2026-12-02T10:00:05Z"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(tp, []byte(fixture), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	a := New(root, "agy")
	rec, err := a.ParseSessionFile(tp)
	if err != nil {
		t.Fatalf("ParseSessionFile: %v", err)
	}
	if rec.SessionID != "conv-123" || len(rec.Messages) != 2 {
		t.Fatalf("unexpected parse result: %+v", rec)
	}
	if rec.Title != "Design ACtrls" {
		t.Fatalf("unexpected title: %q", rec.Title)
	}
	if rec.Messages[0].Role != "user" || rec.Messages[0].Markdown != "Design ACtrls" {
		t.Fatalf("unexpected user message: %+v", rec.Messages[0])
	}
	if rec.Messages[1].Role != "assistant" || rec.Messages[1].Markdown != "Here is the **Markdown** spec." {
		t.Fatalf("unexpected assistant markdown: %q", rec.Messages[1].Markdown)
	}
	seqBefore := rec.LatestAssistantSeq

	// Appending thinking-only / tool_calls / SYSTEM_MESSAGE / GENERIC lines must NOT advance LatestAssistantSeq.
	f, err := os.OpenFile(tp, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open append: %v", err)
	}
	_, _ = f.WriteString(`{"type":"SYSTEM_MESSAGE","content":"system update"}` + "\n")
	_, _ = f.WriteString(`{"type":"GENERIC","content":"generic tool output"}` + "\n")
	_, _ = f.WriteString(`{"type":"PLANNER_RESPONSE","thinking":"still thinking","tool_calls":[{"name":"run_command"}],"content":"   "}` + "\n")
	if err := f.Close(); err != nil {
		t.Fatalf("close append: %v", err)
	}

	rec2, err := a.ParseSessionFile(tp)
	if err != nil {
		t.Fatalf("ParseSessionFile after append: %v", err)
	}
	if rec2.LatestAssistantSeq != seqBefore {
		t.Fatalf("LatestAssistantSeq must not change without new assistant content: before=%d after=%d", seqBefore, rec2.LatestAssistantSeq)
	}
	if len(rec2.Messages) != 2 {
		t.Fatalf("non-content entries must not add messages, got %d", len(rec2.Messages))
	}
}

func TestAgyParserSkipsOversizedLineAndParsesSubsequentMessages(t *testing.T) {
	root := t.TempDir()
	logDir := filepath.Join(root, "conv-huge", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	tp := filepath.Join(logDir, "transcript.jsonl")

	hugePayload := strings.Repeat("B", adapters.MaxJSONLLineBytes+1024*1024) // > 8 MiB
	f, err := os.Create(tp)
	if err != nil {
		t.Fatalf("create fixture: %v", err)
	}
	lines := []string{
		`{"type":"USER_INPUT","content":"Inspect huge file","created_at":"2026-12-02T10:00:00Z"}`,
		`{"type":"GENERIC","content":"` + hugePayload + `"}`,
		`{"type":"PLANNER_RESPONSE","thinking":"ok","content":"Parsed after huge line."}`,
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

	a := New(root, "agy")
	rec, err := a.ParseSessionFile(tp)
	if err != nil {
		t.Fatalf("ParseSessionFile failed on oversized line: %v", err)
	}
	if len(rec.Messages) != 2 {
		t.Fatalf("expected 2 messages across oversized line, got %d", len(rec.Messages))
	}
	if rec.Messages[1].Markdown != "Parsed after huge line." {
		t.Fatalf("subsequent message dropped or corrupted: %q", rec.Messages[1].Markdown)
	}
}

func TestAgyDiscoverFiltersAllowedRootsAndSkipsUnreadable(t *testing.T) {
	base := t.TempDir()
	allowedRoot := filepath.Join(base, "allowed")
	allowedProj := filepath.Join(allowedRoot, "app")
	outsideProj := filepath.Join(base, "outside", "secret-app")
	brainRoot := filepath.Join(base, "brain")

	for _, d := range []string{allowedProj, outsideProj, brainRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	mkTranscript := func(convID, content string) string {
		t.Helper()
		dir := filepath.Join(brainRoot, convID, ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
		tp := filepath.Join(dir, "transcript.jsonl")
		if err := os.WriteFile(tp, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", tp, err)
		}
		return tp
	}

	mkTranscript("conv-allowed", `{"type":"USER_INPUT","cwd":"`+allowedProj+`","content":"hello allowed"}`+"\n")
	mkTranscript("conv-outside", `{"type":"USER_INPUT","project_path":"`+outsideProj+`","content":"hello outside"}`+"\n")
	mkTranscript("conv-empty-cwd", `{"type":"USER_INPUT","content":"missing project path"}`+"\n")
	unreadableTP := mkTranscript("conv-unreadable", `{"type":"USER_INPUT","cwd":"`+allowedProj+`","content":"unreadable"}`+"\n")
	if err := os.Chmod(unreadableTP, 0o000); err != nil {
		t.Fatalf("chmod unreadable: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadableTP, 0o644) })

	// Symlink escape 1: transcript.jsonl points outside brainRoot.
	outsideTranscript := filepath.Join(base, "outside", "escaped-transcript.jsonl")
	if err := os.WriteFile(outsideTranscript, []byte(`{"type":"USER_INPUT","cwd":"`+allowedProj+`","content":"escaped file"}`+"\n"), 0o644); err != nil {
		t.Fatalf("write outsideTranscript: %v", err)
	}
	symFileDir := filepath.Join(brainRoot, "conv-symlink-file", ".system_generated", "logs")
	if err := os.MkdirAll(symFileDir, 0o755); err != nil {
		t.Fatalf("mkdir symFileDir: %v", err)
	}
	if err := os.Symlink(outsideTranscript, filepath.Join(symFileDir, "transcript.jsonl")); err != nil {
		t.Fatalf("symlink transcript: %v", err)
	}

	// Symlink escape 2: logs directory points outside brainRoot.
	outsideLogsDir := filepath.Join(base, "outside", "escaped-logs")
	if err := os.MkdirAll(outsideLogsDir, 0o755); err != nil {
		t.Fatalf("mkdir outsideLogsDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outsideLogsDir, "transcript.jsonl"), []byte(`{"type":"USER_INPUT","cwd":"`+allowedProj+`","content":"escaped logs"}`+"\n"), 0o644); err != nil {
		t.Fatalf("write outsideLogsDir transcript: %v", err)
	}
	symLogsParent := filepath.Join(brainRoot, "conv-symlink-logs", ".system_generated")
	if err := os.MkdirAll(symLogsParent, 0o755); err != nil {
		t.Fatalf("mkdir symLogsParent: %v", err)
	}
	if err := os.Symlink(outsideLogsDir, filepath.Join(symLogsParent, "logs")); err != nil {
		t.Fatalf("symlink logs: %v", err)
	}

	// Symlink escape 3: .system_generated directory points outside brainRoot.
	outsideSysGen := filepath.Join(base, "outside", "escaped-sysgen")
	if err := os.MkdirAll(filepath.Join(outsideSysGen, "logs"), 0o755); err != nil {
		t.Fatalf("mkdir outsideSysGen: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outsideSysGen, "logs", "transcript.jsonl"), []byte(`{"type":"USER_INPUT","cwd":"`+allowedProj+`","content":"escaped sysgen"}`+"\n"), 0o644); err != nil {
		t.Fatalf("write outsideSysGen transcript: %v", err)
	}
	symSysGenParent := filepath.Join(brainRoot, "conv-symlink-sysgen")
	if err := os.MkdirAll(symSysGenParent, 0o755); err != nil {
		t.Fatalf("mkdir symSysGenParent: %v", err)
	}
	if err := os.Symlink(outsideSysGen, filepath.Join(symSysGenParent, ".system_generated")); err != nil {
		t.Fatalf("symlink .system_generated: %v", err)
	}

	// Conversation directory with no transcript should be skipped cleanly.
	if err := os.MkdirAll(filepath.Join(brainRoot, "conv-empty"), 0o755); err != nil {
		t.Fatalf("mkdir conv-empty: %v", err)
	}

	a := New(brainRoot, "agy")
	recs, err := a.Discover(context.Background(), []string{allowedRoot})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("expected exactly 1 allowed session, got %d: %+v", len(recs), recs)
	}
	if recs[0].SessionID != "conv-allowed" {
		t.Fatalf("expected conv-allowed, got %q", recs[0].SessionID)
	}

	// Empty allowedRoots must fail closed.
	recsNoRoots, err := a.Discover(context.Background(), nil)
	if err != nil || len(recsNoRoots) != 0 {
		t.Fatalf("expected 0 sessions when allowedRoots is empty, got %+v err=%v", recsNoRoots, err)
	}

	// Missing brainRoot degrades cleanly.
	missing := New(filepath.Join(base, "nonexistent"), "agy")
	recsMissing, err := missing.Discover(context.Background(), []string{allowedRoot})
	if err != nil || len(recsMissing) != 0 {
		t.Fatalf("expected empty result for missing brainRoot, got recs=%v err=%v", recsMissing, err)
	}
}

func TestAgyRunFollowUpAndNewSessionSecurityGuards(t *testing.T) {
	a := New(t.TempDir(), "agy")
	ctx := context.Background()

	badIDs := []string{
		"",
		"  ",
		"--yolo",
		"--dangerously-skip-permissions",
		"-p",
		".",
		"..",
		"conv/123",
		`conv\123`,
		"conv\n--yolo",
		"conv\x00id",
	}
	for _, badID := range badIDs {
		_, err := a.RunFollowUp(ctx, adapters.SessionRecord{SessionID: badID, ProjectPath: "/tmp/proj"}, "hello", adapters.PromptOptions{})
		if err == nil {
			t.Fatalf("RunFollowUp must reject unsafe session id %q", badID)
		}
	}

	// RunFollowUp must reject empty/blank ProjectPath so CLI never runs in agent-server's CWD.
	for _, emptyPath := range []string{"", "   "} {
		if _, err := a.RunFollowUp(ctx, adapters.SessionRecord{SessionID: "conv-123", ProjectPath: emptyPath}, "hello", adapters.PromptOptions{}); err == nil {
			t.Fatalf("RunFollowUp must reject empty ProjectPath %q", emptyPath)
		}
	}

	// AllowFullAccess=false must NEVER emit --dangerously-skip-permissions, and dash-prefixed prompts
	// must be bound with -p=<prompt> so they cannot be parsed as standalone CLI flags.
	cmdDenied, err := a.RunFollowUp(ctx, adapters.SessionRecord{SessionID: "conv-123", ProjectPath: "/tmp/proj"}, "--dangerously-skip-permissions", adapters.PromptOptions{
		PermissionMode: "full-access",
		Policy: config.CLIPolicy{
			DefaultPermission: "full-access",
			AllowFullAccess:   false,
		},
	})
	if err != nil {
		t.Fatalf("RunFollowUp denied full-access: %v", err)
	}
	if slices.Contains(cmdDenied.Args, "--dangerously-skip-permissions") {
		t.Fatalf("AllowFullAccess=false must never pass standalone skip-permissions flag: %v", cmdDenied.Args)
	}
	wantDenied := []string{"agy", "--resume", "conv-123", "-p=--dangerously-skip-permissions"}
	if !slices.Equal(cmdDenied.Args, wantDenied) {
		t.Fatalf("unexpected RunFollowUp args: got %v want %v", cmdDenied.Args, wantDenied)
	}
	if cmdDenied.Dir != "/tmp/proj" {
		t.Fatalf("unexpected cmd.Dir: %q", cmdDenied.Dir)
	}

	// AllowFullAccess=true + PermissionMode="full-access" permits skip-permissions flag and BinaryPath override.
	cmdAllowed, err := a.RunFollowUp(ctx, adapters.SessionRecord{SessionID: "conv-123", ProjectPath: "/tmp/proj"}, "go ahead", adapters.PromptOptions{
		PermissionMode: "full-access",
		Policy: config.CLIPolicy{
			AllowFullAccess: true,
			BinaryPath:      "/opt/bin/agy",
		},
	})
	if err != nil {
		t.Fatalf("RunFollowUp allowed full-access: %v", err)
	}
	wantAllowed := []string{"/opt/bin/agy", "--dangerously-skip-permissions", "--resume", "conv-123", "-p=go ahead"}
	if !slices.Equal(cmdAllowed.Args, wantAllowed) {
		t.Fatalf("unexpected RunFollowUp args when full-access allowed: got %v want %v", cmdAllowed.Args, wantAllowed)
	}

	// RunNewSession rejects empty projectPath and binds dash-prefixed prompts safely.
	if _, err := a.RunNewSession(ctx, "", "hello", adapters.PromptOptions{}); err == nil {
		t.Fatalf("RunNewSession must reject empty projectPath")
	}
	if _, err := a.RunNewSession(ctx, "   ", "hello", adapters.PromptOptions{}); err == nil {
		t.Fatalf("RunNewSession must reject whitespace projectPath")
	}

	cmdNew, err := a.RunNewSession(ctx, "/tmp/proj", "--dangerously-skip-permissions", adapters.PromptOptions{
		PermissionMode: "full-access",
		Policy:         config.CLIPolicy{AllowFullAccess: false},
	})
	if err != nil {
		t.Fatalf("RunNewSession: %v", err)
	}
	if slices.Contains(cmdNew.Args, "--dangerously-skip-permissions") {
		t.Fatalf("AllowFullAccess=false must never pass standalone skip-permissions flag in RunNewSession: %v", cmdNew.Args)
	}
	wantNew := []string{"agy", "-p=--dangerously-skip-permissions"}
	if !slices.Equal(cmdNew.Args, wantNew) {
		t.Fatalf("unexpected RunNewSession args: got %v want %v", cmdNew.Args, wantNew)
	}
	if cmdNew.Dir != "/tmp/proj" {
		t.Fatalf("unexpected RunNewSession Dir: %q", cmdNew.Dir)
	}
}

func TestAgyConversationSummariesDBAndUserRequestUnwrapping(t *testing.T) {
	base := t.TempDir()
	allowedRoot := filepath.Join(base, "codes")
	projPath := filepath.Join(allowedRoot, "ACtrls")
	brainRoot := filepath.Join(base, "antigravity-cli", "brain")
	if err := os.MkdirAll(projPath, 0o755); err != nil {
		t.Fatal(err)
	}

	mkTranscript := func(convID, content string) {
		t.Helper()
		dir := filepath.Join(brainRoot, convID, ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mkTranscript("conv-human", strings.Join([]string{
		`{"type":"USER_INPUT","content":"<USER_REQUEST>\nRefactor dashboard\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nTime: now\n</ADDITIONAL_METADATA>","created_at":"2026-12-11T02:00:00Z"}`,
		`{"type":"PLANNER_RESPONSE","thinking":"internal","content":"Dashboard refactored.","created_at":"2026-12-11T02:01:00Z"}`,
	}, "\n")+"\n")
	mkTranscript("conv-subagent", `{"type":"USER_INPUT","content":"<USER_REQUEST>\nAudit file\n</USER_REQUEST>","created_at":"2026-12-11T02:02:00Z"}`+"\n")

	dbPath := filepath.Join(filepath.Dir(brainRoot), "conversation_summaries.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open summaries db: %v", err)
	}
	_, err = db.Exec(`
CREATE TABLE conversation_summaries (
	conversation_id TEXT PRIMARY KEY,
	title TEXT NOT NULL DEFAULT '',
	workspace_uris TEXT NOT NULL DEFAULT '[]',
	status TEXT NOT NULL DEFAULT '',
	parent_conversation_id TEXT NOT NULL DEFAULT '',
	nesting_depth INTEGER NOT NULL DEFAULT 0,
	last_modified_time TEXT NOT NULL DEFAULT ''
);
INSERT INTO conversation_summaries VALUES
	('conv-human', 'Refactor Dashboard UI', '["file://`+filepath.ToSlash(projPath)+`"]', 'CASCADE_RUN_STATUS_IDLE', '', 0, '2026-12-11 02:05:00+00:00'),
	('conv-subagent', 'Subagent Audit', '["file://`+filepath.ToSlash(projPath)+`"]', 'CASCADE_RUN_STATUS_RUNNING', 'conv-human', 1, '2026-12-11 02:06:00+00:00');
`)
	_ = db.Close()
	if err != nil {
		t.Fatalf("seed summaries db: %v", err)
	}

	a := New(brainRoot, "agy")
	recs, err := a.Discover(context.Background(), []string{allowedRoot})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("expected 2 discovered sessions via summaries db, got %d: %+v", len(recs), recs)
	}
	byID := make(map[string]adapters.SessionRecord, len(recs))
	for _, r := range recs {
		byID[r.SessionID] = r
	}

	human := byID["conv-human"]
	if human.ProjectPath != filepath.Clean(projPath) || human.Title != "Refactor Dashboard UI" || human.IsAutomated {
		t.Fatalf("unexpected human record: %+v", human)
	}
	if len(human.Messages) != 2 || human.Messages[0].Markdown != "Refactor dashboard" || human.Messages[1].Markdown != "Dashboard refactored." {
		t.Fatalf("expected unwrapped USER_REQUEST and clean assistant reply, got %+v", human.Messages)
	}

	sub := byID["conv-subagent"]
	if !sub.IsAutomated || sub.Status != "idle" {
		t.Fatalf("expected nested subagent to be IsAutomated=true and status=idle, got %+v", sub)
	}
}

func TestAgyWatchDirFilterAndExtraWatchFiles(t *testing.T) {
	base := t.TempDir()
	brainRoot := filepath.Join(base, "brain")
	a := New(brainRoot, "agy")

	allowed := []string{
		brainRoot,
		filepath.Join(brainRoot, "conv-1"),
		filepath.Join(brainRoot, "conv-1", ".system_generated"),
		filepath.Join(brainRoot, "conv-1", ".system_generated", "logs"),
	}
	for _, d := range allowed {
		if !a.ShouldWatchDir(brainRoot, d) {
			t.Fatalf("expected ShouldWatchDir(%q) = true", d)
		}
	}

	blocked := []string{
		filepath.Join(brainRoot, "conv-1", "scratch"),
		filepath.Join(brainRoot, "conv-1", ".system_generated", "steps"),
		filepath.Join(brainRoot, "conv-1", ".system_generated", "steps", "12"),
		filepath.Join(brainRoot, "conv-1", ".system_generated", "tasks"),
		filepath.Join(brainRoot, ".hidden"),
	}
	for _, d := range blocked {
		if a.ShouldWatchDir(brainRoot, d) {
			t.Fatalf("expected ShouldWatchDir(%q) = false", d)
		}
	}

	extra := a.ExtraWatchFiles()
	wantDB := filepath.Join(base, "conversation_summaries.db")
	wantWAL := wantDB + "-wal"
	if !slices.Contains(extra, wantDB) || !slices.Contains(extra, wantWAL) {
		t.Fatalf("expected ExtraWatchFiles to include %q and %q, got %v", wantDB, wantWAL, extra)
	}
}

func TestAgyUserImageMarkerParsing(t *testing.T) {
	base := t.TempDir()
	p := filepath.Join(base, "conv-img", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	fixture := strings.Join([]string{
		`{"type":"USER_INPUT","cwd":"/tmp/proj","content":"","images":[{"mime_type":"image/png"}]}`,
		`{"type":"USER_INPUT","cwd":"/tmp/proj","content":"<USER_REQUEST>\nFix layout\n</USER_REQUEST>","attachments":[{"type":"image","mimeType":"image/png"},{"type":"image","mimeType":"image/webp"}]}`,
	}, "\n") + "\n"
	if err := os.WriteFile(p, []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}
	a := New(base, "agy")
	rec, err := a.ParseSessionFile(p)
	if err != nil {
		t.Fatalf("ParseSessionFile: %v", err)
	}
	if len(rec.Messages) != 2 || rec.Messages[0].Markdown != "[Image]" || rec.Messages[1].Markdown != "Fix layout\n\n[2 images]" {
		t.Fatalf("unexpected agy image marker messages: %+v", rec.Messages)
	}
}
