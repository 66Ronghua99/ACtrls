package agy

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/adapters"
	"github.com/66Ronghua99/Hydra/internal/agent/config"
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

func TestAgyHydratesTruncatedEntriesFromFullTranscript(t *testing.T) {
	root := t.TempDir()
	logDir := filepath.Join(root, "conv-trunc", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	compactPath := filepath.Join(logDir, "transcript.jsonl")
	fullPath := filepath.Join(logDir, "transcript_full.jsonl")

	fullUserBody := "Intro prompt: " + strings.Repeat("u", 5000) + " :end prompt"
	fullAssistantBody := "Detailed analysis: " + strings.Repeat("a", 6000) + " :conclusion"
	fullMarkerOnlyBody := "Second answer without truncated_fields: " + strings.Repeat("b", 4500) + " :done"
	hugeGeneric := strings.Repeat("G", adapters.MaxJSONLLineBytes+512*1024)

	compactLines := []string{
		`{"step_index":0,"type":"USER_INPUT","cwd":"/tmp/proj","content":"<USER_REQUEST>\nIntro prompt:\n<truncated 4900 bytes>\n:end prompt","truncated_fields":["content"],"created_at":"2026-12-13T10:00:00Z"}`,
		`{"step_index":1,"type":"GENERIC","content":"short tool out\n<truncated 17000000 bytes>\ntail","truncated_fields":["content"]}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","thinking":"hidden","content":"Detailed analysis:\n<truncated 1827 bytes>\n:conclusion","truncated_fields":["content"],"created_at":"2026-12-13T10:00:05Z"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","content":"Second answer without truncated_fields:\n<truncated 4200 bytes>\n:done","created_at":"2026-12-13T10:00:10Z"}`,
	}
	if err := os.WriteFile(compactPath, []byte(strings.Join(compactLines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write compact: %v", err)
	}

	ff, err := os.Create(fullPath)
	if err != nil {
		t.Fatalf("create full: %v", err)
	}
	fullLines := []string{
		`{"step_index":0,"type":"USER_INPUT","cwd":"/tmp/proj","content":"<USER_REQUEST>\n` + fullUserBody + `\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nmeta\n</ADDITIONAL_METADATA>","created_at":"2026-12-13T10:00:00Z"}`,
		`{"step_index":1,"type":"GENERIC","content":"` + hugeGeneric + `"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","thinking":"hidden","content":"` + fullAssistantBody + `","created_at":"2026-12-13T10:00:05Z"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","content":"` + fullMarkerOnlyBody + `","created_at":"2026-12-13T10:00:10Z"}`,
	}
	for _, l := range fullLines {
		if _, err := ff.WriteString(l + "\n"); err != nil {
			_ = ff.Close()
			t.Fatalf("write full line: %v", err)
		}
	}
	if err := ff.Close(); err != nil {
		t.Fatalf("close full: %v", err)
	}

	a := New(root, "agy")
	rec, err := a.ParseSessionFile(compactPath)
	if err != nil {
		t.Fatalf("ParseSessionFile: %v", err)
	}
	if len(rec.Messages) != 3 {
		t.Fatalf("expected 3 messages, got %d: %+v", len(rec.Messages), rec.Messages)
	}
	if rec.Messages[0].Markdown != fullUserBody {
		t.Fatalf("user message not hydrated: len=%d want=%d", len(rec.Messages[0].Markdown), len(fullUserBody))
	}
	if rec.Messages[1].Markdown != fullAssistantBody {
		t.Fatalf("first assistant message not hydrated: len=%d want=%d", len(rec.Messages[1].Markdown), len(fullAssistantBody))
	}
	if rec.Messages[2].Markdown != fullMarkerOnlyBody {
		t.Fatalf("marker-only assistant message not hydrated: len=%d want=%d", len(rec.Messages[2].Markdown), len(fullMarkerOnlyBody))
	}
	if rec.LatestAssistantMarkdown != fullMarkerOnlyBody {
		t.Fatalf("LatestAssistantMarkdown was not updated from hydrated full content")
	}
}

func TestAgyHydratesTruncatedEntriesWhenLineNumbersDrift(t *testing.T) {
	root := t.TempDir()
	logDir := filepath.Join(root, "conv-drift", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	compactPath := filepath.Join(logDir, "transcript.jsonl")
	fullPath := filepath.Join(logDir, "transcript_full.jsonl")

	fullReply1 := "Recovered reply one " + strings.Repeat("x", 4500)
	fullReply2 := "Recovered reply two " + strings.Repeat("y", 4500)

	// Compact has an extra blank line and a dropped GENERIC line compared to full.
	compactLines := []string{
		`{"step_index":0,"type":"USER_INPUT","content":"hello"}`,
		``,
		`{"step_index":2,"type":"PLANNER_RESPONSE","content":"Recovered\n<truncated 4400 bytes>","truncated_fields":["content"]}`,
		`{"step_index":5,"type":"PLANNER_RESPONSE","content":"Recovered\n<truncated 4400 bytes>","truncated_fields":["content"]}`,
	}
	fullLines := []string{
		`{"step_index":0,"type":"USER_INPUT","content":"hello"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","content":"` + fullReply1 + `"}`,
		`{"step_index":3,"type":"GENERIC","content":"extra tool line"}`,
		`{"step_index":4,"type":"GENERIC","content":"another tool line"}`,
		`{"step_index":5,"type":"PLANNER_RESPONSE","content":"` + fullReply2 + `"}`,
	}
	if err := os.WriteFile(compactPath, []byte(strings.Join(compactLines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write compact: %v", err)
	}
	if err := os.WriteFile(fullPath, []byte(strings.Join(fullLines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write full: %v", err)
	}

	a := New(root, "agy")
	rec, err := a.ParseSessionFile(compactPath)
	if err != nil {
		t.Fatalf("ParseSessionFile: %v", err)
	}
	if len(rec.Messages) != 3 {
		t.Fatalf("expected 3 messages, got %d", len(rec.Messages))
	}
	if rec.Messages[1].Markdown != fullReply1 || rec.Messages[2].Markdown != fullReply2 {
		t.Fatalf("failed step_index fallback hydration: msg1=%d msg2=%d", len(rec.Messages[1].Markdown), len(rec.Messages[2].Markdown))
	}
}

func TestAgyHydrationRejectsSymlinkEscapeAndFallsBackWhenMissing(t *testing.T) {
	base := t.TempDir()
	brainRoot := filepath.Join(base, "brain")
	outsideDir := filepath.Join(base, "outside")
	logDir := filepath.Join(brainRoot, "conv-sym", ".system_generated", "logs")
	for _, d := range []string{logDir, outsideDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	outsideFull := filepath.Join(outsideDir, "secret-full.jsonl")
	if err := os.WriteFile(outsideFull, []byte(`{"step_index":0,"type":"PLANNER_RESPONSE","content":"SECRET_FROM_OUTSIDE"}`+"\n"), 0o644); err != nil {
		t.Fatalf("write outsideFull: %v", err)
	}

	compactPath := filepath.Join(logDir, "transcript.jsonl")
	compactContent := `{"step_index":0,"type":"PLANNER_RESPONSE","content":"safe compact\n<truncated 100 bytes>\ntail","truncated_fields":["content"]}` + "\n"
	if err := os.WriteFile(compactPath, []byte(compactContent), 0o644); err != nil {
		t.Fatalf("write compact: %v", err)
	}
	if err := os.Symlink(outsideFull, filepath.Join(logDir, "transcript_full.jsonl")); err != nil {
		t.Fatalf("symlink full: %v", err)
	}

	a := New(brainRoot, "agy")
	rec, err := a.ParseSessionFile(compactPath)
	if err != nil {
		t.Fatalf("ParseSessionFile: %v", err)
	}
	if len(rec.Messages) != 1 || strings.Contains(rec.Messages[0].Markdown, "SECRET_FROM_OUTSIDE") {
		t.Fatalf("symlinked transcript_full.jsonl outside brainRoot must never be read, got: %+v", rec.Messages)
	}
	if !strings.Contains(rec.Messages[0].Markdown, "safe compact") {
		t.Fatalf("expected fallback to compact content, got: %q", rec.Messages[0].Markdown)
	}

	// Remove transcript_full.jsonl completely: should still return compact content cleanly.
	if err := os.Remove(filepath.Join(logDir, "transcript_full.jsonl")); err != nil {
		t.Fatalf("remove symlink: %v", err)
	}
	rec2, err := a.ParseSessionFile(compactPath)
	if err != nil || len(rec2.Messages) != 1 || !strings.Contains(rec2.Messages[0].Markdown, "safe compact") {
		t.Fatalf("expected clean fallback when transcript_full.jsonl is missing, got rec=%+v err=%v", rec2, err)
	}
}

func TestAgyDiscoverFallsBackToFullTranscriptWhenCompactMissing(t *testing.T) {
	base := t.TempDir()
	allowedRoot := filepath.Join(base, "codes")
	proj := filepath.Join(allowedRoot, "app")
	brainRoot := filepath.Join(base, "brain")
	logDir := filepath.Join(brainRoot, "conv-only-full", ".system_generated", "logs")
	for _, d := range []string{proj, logDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	fullPath := filepath.Join(logDir, "transcript_full.jsonl")
	if err := os.WriteFile(fullPath, []byte(`{"step_index":0,"type":"USER_INPUT","cwd":"`+proj+`","content":"only full transcript"}`+"\n"), 0o644); err != nil {
		t.Fatalf("write full: %v", err)
	}

	a := New(brainRoot, "agy")
	recs, err := a.Discover(context.Background(), []string{allowedRoot})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(recs) != 1 || recs[0].SessionID != "conv-only-full" || len(recs[0].Messages) != 1 || recs[0].Messages[0].Markdown != "only full transcript" {
		t.Fatalf("expected fallback discovery of transcript_full.jsonl, got %+v", recs)
	}
}

func TestAgyHydrationDoesNotCrossWireMismatchedFullContent(t *testing.T) {
	root := t.TempDir()
	logDir := filepath.Join(root, "conv-mismatch", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	compactPath := filepath.Join(logDir, "transcript.jsonl")
	fullPath := filepath.Join(logDir, "transcript_full.jsonl")

	compactLines := []string{
		`{"step_index":0,"type":"PLANNER_RESPONSE","content":"Expected answer prefix\n<truncated 1000 bytes>\nend","truncated_fields":["content"]}`,
	}
	fullLines := []string{
		`{"step_index":0,"type":"PLANNER_RESPONSE","content":"Completely unrelated stale turn content"}`,
	}
	if err := os.WriteFile(compactPath, []byte(strings.Join(compactLines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write compact: %v", err)
	}
	if err := os.WriteFile(fullPath, []byte(strings.Join(fullLines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write full: %v", err)
	}

	a := New(root, "agy")
	rec, err := a.ParseSessionFile(compactPath)
	if err != nil {
		t.Fatalf("ParseSessionFile: %v", err)
	}
	if len(rec.Messages) != 1 || !strings.HasPrefix(rec.Messages[0].Markdown, "Expected answer prefix") {
		t.Fatalf("mismatched full transcript must not overwrite compact preview, got: %+v", rec.Messages)
	}
}

func writeSummaryDBForTest(t *testing.T, dbPath string, rows []struct {
	id, title, uris, status, parent string
	depth                           int
	mod                             string
}) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite %s: %v", dbPath, err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE conversation_summaries (
		conversation_id TEXT PRIMARY KEY,
		title TEXT,
		workspace_uris TEXT,
		status TEXT,
		parent_conversation_id TEXT,
		nesting_depth INTEGER,
		last_modified_time TEXT
	)`)
	if err != nil {
		t.Fatalf("create table: %v", err)
	}
	for _, r := range rows {
		if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES (?, ?, ?, ?, ?, ?, ?)`,
			r.id, r.title, r.uris, r.status, r.parent, r.depth, r.mod); err != nil {
			t.Fatalf("insert row %s: %v", r.id, err)
		}
	}
}

func TestAgyDiscoverOrcaSessionsReadOnlyDedupAndWatchPruning(t *testing.T) {
	base := t.TempDir()
	allowedRoot := filepath.Join(base, "codes")
	proj := filepath.Join(allowedRoot, "CoResidentAgents")
	scratchDir := filepath.Join(base, "orca-scratch")
	primaryApp := filepath.Join(base, "primary")
	primaryBrain := filepath.Join(primaryApp, "brain")
	orcaRoot := filepath.Join(base, "orca", "agy-sessions")
	orcaHash1 := filepath.Join(orcaRoot, "hash-1")
	orcaHash2 := filepath.Join(orcaRoot, "hash-2")
	for _, d := range []string{
		proj,
		scratchDir,
		filepath.Join(primaryBrain, "conv-shared", ".system_generated", "logs"),
		filepath.Join(orcaHash1, "brain", "conv-shared", ".system_generated", "logs"),
		filepath.Join(orcaHash1, "brain", "conv-orca-1", ".system_generated", "logs"),
		filepath.Join(orcaHash2, "brain", "conv-orca-2", ".system_generated", "logs"),
		filepath.Join(orcaHash1, "cache"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	// Primary session
	if err := os.WriteFile(
		filepath.Join(primaryBrain, "conv-shared", ".system_generated", "logs", "transcript.jsonl"),
		[]byte(`{"step_index":0,"type":"USER_INPUT","content":"from primary"}`+"\n"),
		0o644,
	); err != nil {
		t.Fatalf("write primary: %v", err)
	}
	writeSummaryDBForTest(t, filepath.Join(primaryApp, "conversation_summaries.db"), []struct {
		id, title, uris, status, parent string
		depth                           int
		mod                             string
	}{
		{id: "conv-shared", title: "Primary Shared", uris: `["file://` + proj + `"]`, status: "IDLE", mod: "2026-12-14T10:00:00Z"},
	})

	// Orca hash-1 has a duplicate conv-shared (must lose to primary) + conv-orca-1 (with scratch URI first, allowed project second!)
	if err := os.WriteFile(
		filepath.Join(orcaHash1, "brain", "conv-shared", ".system_generated", "logs", "transcript.jsonl"),
		[]byte(`{"step_index":0,"type":"USER_INPUT","content":"from orca dup"}`+"\n"),
		0o644,
	); err != nil {
		t.Fatalf("write orca dup: %v", err)
	}
	if err := os.WriteFile(
		filepath.Join(orcaHash1, "brain", "conv-orca-1", ".system_generated", "logs", "transcript.jsonl"),
		[]byte(`{"step_index":0,"type":"USER_INPUT","content":"hello from orca"}`+"\n"+`{"step_index":1,"type":"PLANNER_RESPONSE","content":"hi <truncated 50 bytes>","truncated_fields":["content"]}`+"\n"),
		0o644,
	); err != nil {
		t.Fatalf("write orca-1 compact: %v", err)
	}
	if err := os.WriteFile(
		filepath.Join(orcaHash1, "brain", "conv-orca-1", ".system_generated", "logs", "transcript_full.jsonl"),
		[]byte(`{"step_index":0,"type":"USER_INPUT","content":"hello from orca"}`+"\n"+`{"step_index":1,"type":"PLANNER_RESPONSE","content":"hi full hydrated response from orca"}`+"\n"),
		0o644,
	); err != nil {
		t.Fatalf("write orca-1 full: %v", err)
	}
	writeSummaryDBForTest(t, filepath.Join(orcaHash1, "conversation_summaries.db"), []struct {
		id, title, uris, status, parent string
		depth                           int
		mod                             string
	}{
		{id: "conv-shared", title: "Orca Dup", uris: `["file://` + proj + `"]`, status: "IDLE", mod: "2026-12-14T12:00:00Z"},
		{id: "conv-orca-1", title: "Benchmark Planning", uris: `["file://` + scratchDir + `","file://` + proj + `"]`, status: "IDLE", mod: "2026-12-14T11:00:00Z"},
	})

	// Orca hash-2 has conv-orca-2
	if err := os.WriteFile(
		filepath.Join(orcaHash2, "brain", "conv-orca-2", ".system_generated", "logs", "transcript.jsonl"),
		[]byte(`{"step_index":0,"type":"USER_INPUT","content":"second orca session"}`+"\n"),
		0o644,
	); err != nil {
		t.Fatalf("write orca-2: %v", err)
	}
	writeSummaryDBForTest(t, filepath.Join(orcaHash2, "conversation_summaries.db"), []struct {
		id, title, uris, status, parent string
		depth                           int
		mod                             string
	}{
		{id: "conv-orca-2", title: "Second Orca", uris: `["file://` + proj + `"]`, status: "IDLE", mod: "2026-12-14T11:30:00Z"},
	})

	// Symlink escape inside orca root must be ignored.
	outside := filepath.Join(base, "outside-orca")
	if err := os.MkdirAll(filepath.Join(outside, "brain", "conv-evil", ".system_generated", "logs"), 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}
	if err := os.WriteFile(
		filepath.Join(outside, "brain", "conv-evil", ".system_generated", "logs", "transcript.jsonl"),
		[]byte(`{"step_index":0,"type":"USER_INPUT","cwd":"`+proj+`","content":"escape"}`+"\n"),
		0o644,
	); err != nil {
		t.Fatalf("write evil: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(orcaRoot, "hash-symlink")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	a := New(primaryBrain, "agy").WithOrcaSessionsRoot(orcaRoot)
	roots := a.WatchRoots()
	if len(roots) != 2 || roots[0] != primaryBrain || roots[1] != orcaRoot {
		t.Fatalf("unexpected WatchRoots: %+v", roots)
	}

	// Verify ShouldWatchDir pruning under Orca root.
	if !a.ShouldWatchDir(orcaRoot, orcaRoot) ||
		!a.ShouldWatchDir(orcaRoot, orcaHash1) ||
		!a.ShouldWatchDir(orcaRoot, filepath.Join(orcaHash1, "brain")) ||
		!a.ShouldWatchDir(orcaRoot, filepath.Join(orcaHash1, "brain", "conv-orca-1")) ||
		!a.ShouldWatchDir(orcaRoot, filepath.Join(orcaHash1, "brain", "conv-orca-1", ".system_generated")) ||
		!a.ShouldWatchDir(orcaRoot, filepath.Join(orcaHash1, "brain", "conv-orca-1", ".system_generated", "logs")) {
		t.Fatalf("expected valid Orca transcript path hierarchy to be watched")
	}
	if a.ShouldWatchDir(orcaRoot, filepath.Join(orcaHash1, "cache")) ||
		a.ShouldWatchDir(orcaRoot, filepath.Join(orcaHash1, "conversations")) ||
		a.ShouldWatchDir(orcaRoot, filepath.Join(orcaHash1, "brain", "conv-orca-1", "scratch")) ||
		a.ShouldWatchDir(orcaRoot, filepath.Join(orcaHash1, "brain", "conv-orca-1", ".system_generated", "steps")) ||
		a.ShouldWatchDir(orcaRoot, filepath.Join(orcaRoot, ".hidden", "brain", "conv-x", ".system_generated", "logs")) {
		t.Fatalf("expected noisy/hidden Orca subdirectories to be pruned")
	}

	// Symlinked conversation_summaries.db and symlinked brain dir inside an Orca hash must be ignored.
	orcaSymlinkInside := filepath.Join(orcaRoot, "hash-symlink-inside")
	if err := os.MkdirAll(orcaSymlinkInside, 0o755); err != nil {
		t.Fatalf("mkdir hash-symlink-inside: %v", err)
	}
	if err := os.Symlink(filepath.Join(outside, "brain"), filepath.Join(orcaSymlinkInside, "brain")); err != nil {
		t.Fatalf("symlink brain: %v", err)
	}
	outsideDB := filepath.Join(outside, "conversation_summaries.db")
	writeSummaryDBForTest(t, outsideDB, []struct {
		id, title, uris, status, parent string
		depth                           int
		mod                             string
	}{
		{id: "conv-evil", title: "Evil DB Title", uris: `["file://` + proj + `"]`, status: "IDLE", mod: "2026-12-14T12:00:00Z"},
	})
	if err := os.Symlink(outsideDB, filepath.Join(orcaSymlinkInside, "conversation_summaries.db")); err != nil {
		t.Fatalf("symlink db: %v", err)
	}

	recs, err := a.Discover(context.Background(), []string{allowedRoot})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(recs) != 3 {
		t.Fatalf("expected 3 discovered sessions (1 primary + 2 orca), got %d: %+v", len(recs), recs)
	}
	byID := make(map[string]adapters.SessionRecord, len(recs))
	for _, r := range recs {
		byID[r.SessionID] = r
	}
	if _, evil := byID["conv-evil"]; evil {
		t.Fatalf("symlinked Orca subdir must not be discovered")
	}
	if shared := byID["conv-shared"]; shared.AppDataDir != "" || shared.ExternalSource != "" || shared.Title != "Primary Shared" {
		t.Fatalf("primary session should take precedence over Orca duplicate, got %+v", shared)
	}
	o1 := byID["conv-orca-1"]
	if o1.AppDataDir != orcaHash1 || o1.ExternalSource != "orca" || o1.ProjectPath != proj || o1.Title != "Benchmark Planning" {
		t.Fatalf("unexpected conv-orca-1 metadata: %+v", o1)
	}
	if len(o1.Messages) != 2 || o1.Messages[1].Markdown != "hi full hydrated response from orca" {
		t.Fatalf("expected Orca transcript_full.jsonl hydration to work, got %+v", o1.Messages)
	}
	o2 := byID["conv-orca-2"]
	if o2.AppDataDir != orcaHash2 || o2.ExternalSource != "orca" || o2.Title != "Second Orca" {
		t.Fatalf("unexpected conv-orca-2 metadata: %+v", o2)
	}

	// Verify WithOrcaSessionsRoot("none") disables Orca scanning.
	a.WithOrcaSessionsRoot("none")
	if len(a.WatchRoots()) != 1 {
		t.Fatalf("expected WatchRoots len 1 when disabled, got %+v", a.WatchRoots())
	}
	recsDisabled, err := a.Discover(context.Background(), []string{allowedRoot})
	if err != nil || len(recsDisabled) != 1 {
		t.Fatalf("expected only primary session when Orca disabled, got %d err=%v", len(recsDisabled), err)
	}
}

func TestAgyParseCacheHitOverlaysHydrationInvalidationSecurityAndEviction(t *testing.T) {
	appDir := t.TempDir()
	brainRoot := filepath.Join(appDir, "brain")
	dbPath := filepath.Join(appDir, "conversation_summaries.db")
	allowedRoot := t.TempDir()
	proj1 := filepath.Join(allowedRoot, "proj1")
	proj2 := filepath.Join(allowedRoot, "proj2")
	if err := os.MkdirAll(proj1, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(proj2, 0o755); err != nil {
		t.Fatal(err)
	}

	c1Logs := filepath.Join(brainRoot, "conv-1", ".system_generated", "logs")
	c2Logs := filepath.Join(brainRoot, "conv-2", ".system_generated", "logs")
	if err := os.MkdirAll(c1Logs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(c2Logs, 0o755); err != nil {
		t.Fatal(err)
	}

	tp1 := filepath.Join(c1Logs, "transcript.jsonl")
	full1 := filepath.Join(c1Logs, "transcript_full.jsonl")
	tp2 := filepath.Join(c2Logs, "transcript.jsonl")

	compact1 := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","content":"hello A","created_at":"2026-12-14T10:00:00Z"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","content":"start <truncated 20 bytes>","truncated_fields":["content"],"created_at":"2026-12-14T10:00:05Z"}`,
	}, "\n") + "\n"
	compact2 := `{"step_index":0,"type":"USER_INPUT","content":"second","project_path":"` + proj1 + `","created_at":"2026-12-14T10:00:00Z"}` + "\n"
	if err := os.WriteFile(tp1, []byte(compact1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tp2, []byte(compact2), 0o644); err != nil {
		t.Fatal(err)
	}
	baseTime := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(tp1, baseTime, baseTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tp2, baseTime, baseTime); err != nil {
		t.Fatal(err)
	}

	writeSummaryDBForTest(t, dbPath, []struct {
		id, title, uris, status, parent string
		depth                           int
		mod                             string
	}{
		{id: "conv-1", title: "Initial DB Title", uris: `["file://` + proj1 + `"]`, status: "RUNNING", mod: "2026-12-14T10:00:00Z"},
		{id: "conv-2", title: "Second Title", uris: `["file://` + proj1 + `"]`, status: "IDLE", mod: "2026-12-14T10:00:00Z"},
	})

	currentNow := baseTime.Add(1 * time.Minute)
	a := New(brainRoot, "agy")
	a.nowFunc = func() time.Time { return currentNow }

	// 1. Initial Discover parses both transcripts once and applies DB overlay.
	recs, err := a.Discover(context.Background(), []string{allowedRoot})
	if err != nil {
		t.Fatalf("Discover 1: %v", err)
	}
	if len(recs) != 2 || a.parseCount.Load() != 2 || a.cache.Len() != 2 {
		t.Fatalf("expected 2 recs, parseCount=2, cache=2; got recs=%d parse=%d cache=%d", len(recs), a.parseCount.Load(), a.cache.Len())
	}
	findRec := func(list []adapters.SessionRecord, id string) *adapters.SessionRecord {
		for i := range list {
			if list[i].SessionID == id {
				return &list[i]
			}
		}
		return nil
	}
	r1 := findRec(recs, "conv-1")
	if r1 == nil || r1.Title != "Initial DB Title" || r1.Status != "running" {
		t.Fatalf("unexpected conv-1 initial record: %+v", r1)
	}
	// Cached transcript entry must NOT have been mutated by DB overlay (its title stays from transcript).
	raw1, err := a.ParseSessionFile(tp1)
	if err != nil {
		t.Fatalf("ParseSessionFile hit: %v", err)
	}
	if a.parseCount.Load() != 2 {
		t.Fatalf("expected parseCount=2 on cache hit, got %d", a.parseCount.Load())
	}
	if raw1.Title != "hello A" || raw1.Status != "idle" {
		t.Fatalf("cached entry mutated by Discover overlay: %+v", raw1)
	}

	// Mutating returned record/Messages must not corrupt cache.
	raw1.Title = "TAMPERED"
	raw1.Messages[0].Markdown = "TAMPERED"
	raw1Check, err := a.ParseSessionFile(tp1)
	if err != nil {
		t.Fatalf("ParseSessionFile after mutation: %v", err)
	}
	if raw1Check.Title != "hello A" || raw1Check.Messages[0].Markdown != "hello A" {
		t.Fatalf("cache corrupted by caller mutation: %+v", raw1Check)
	}

	// 2. Advancing nowFunc past runningStaleWindow transitions conv-1 running->idle on cache hit.
	currentNow = baseTime.Add(runningStaleWindow + time.Second)
	recs, err = a.Discover(context.Background(), []string{allowedRoot})
	if err != nil {
		t.Fatalf("Discover stale: %v", err)
	}
	if a.parseCount.Load() != 2 {
		t.Fatalf("expected parseCount=2 on stale Discover cache hit, got %d", a.parseCount.Load())
	}
	r1 = findRec(recs, "conv-1")
	if r1 == nil || r1.Status != "idle" {
		t.Fatalf("expected conv-1 running->idle after stale window, got %+v", r1)
	}

	// 3. Updating conversation_summaries.db reflects live title/project/status without re-parsing transcript.
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open summary db: %v", err)
	}
	_, err = db.Exec(
		`UPDATE conversation_summaries SET title = ?, workspace_uris = ?, status = ?, last_modified_time = ? WHERE conversation_id = ?`,
		"Updated DB Title", `["file://`+proj2+`"]`, "ERROR", "2026-12-14T10:02:00Z", "conv-1",
	)
	_ = db.Close()
	if err != nil {
		t.Fatalf("update summary db: %v", err)
	}
	recs, err = a.Discover(context.Background(), []string{allowedRoot})
	if err != nil {
		t.Fatalf("Discover updated DB: %v", err)
	}
	if a.parseCount.Load() != 2 {
		t.Fatalf("expected parseCount=2 when only DB changed, got %d", a.parseCount.Load())
	}
	r1 = findRec(recs, "conv-1")
	if r1 == nil || r1.Title != "Updated DB Title" || r1.ProjectPath != proj2 || r1.Status != "error" {
		t.Fatalf("expected live DB overlay on cache hit, got %+v", r1)
	}

	// 4. Creating and later updating transcript_full.jsonl invalidates transcript.jsonl cache and hydrates.
	fullV1 := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","content":"hello A"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","content":"start hydrated v1"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(full1, []byte(fullV1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(full1, baseTime, baseTime); err != nil {
		t.Fatal(err)
	}
	h1, err := a.ParseSessionFile(tp1)
	if err != nil {
		t.Fatalf("ParseSessionFile after full transcript created: %v", err)
	}
	if a.parseCount.Load() != 3 || len(h1.Messages) != 2 || h1.Messages[1].Markdown != "start hydrated v1" {
		t.Fatalf("expected hydration re-parse v1, parse=%d msgs=%+v", a.parseCount.Load(), h1.Messages)
	}
	// Repeat call hits cache with hydrated content.
	h1Hit, err := a.ParseSessionFile(tp1)
	if err != nil {
		t.Fatalf("ParseSessionFile hydrated hit: %v", err)
	}
	if a.parseCount.Load() != 3 || h1Hit.Messages[1].Markdown != "start hydrated v1" {
		t.Fatalf("expected cache hit for hydrated content, parse=%d msgs=%+v", a.parseCount.Load(), h1Hit.Messages)
	}
	// Updating transcript_full.jsonl (same size, newer mtime) invalidates cache.
	fullV2 := strings.Replace(fullV1, "start hydrated v1", "start hydrated v2", 1)
	if err := os.WriteFile(full1, []byte(fullV2), 0o644); err != nil {
		t.Fatal(err)
	}
	fullTime2 := baseTime.Add(5 * time.Second)
	if err := os.Chtimes(full1, fullTime2, fullTime2); err != nil {
		t.Fatal(err)
	}
	h2, err := a.ParseSessionFile(tp1)
	if err != nil {
		t.Fatalf("ParseSessionFile after full transcript updated: %v", err)
	}
	if a.parseCount.Load() != 4 || h2.Messages[1].Markdown != "start hydrated v2" {
		t.Fatalf("expected cache invalidation on transcript_full.jsonl update, parse=%d msgs=%+v", a.parseCount.Load(), h2.Messages)
	}

	// 5. Same-size mtime change on transcript.jsonl invalidates cache.
	compact1Mod := strings.Replace(compact1, "hello A", "hello B", 1)
	if err := os.WriteFile(tp1, []byte(compact1Mod), 0o644); err != nil {
		t.Fatal(err)
	}
	tpTime2 := baseTime.Add(3 * time.Second)
	if err := os.Chtimes(tp1, tpTime2, tpTime2); err != nil {
		t.Fatal(err)
	}
	m1, err := a.ParseSessionFile(tp1)
	if err != nil {
		t.Fatalf("ParseSessionFile after compact mod: %v", err)
	}
	if a.parseCount.Load() != 5 || m1.Messages[0].Markdown != "hello B" {
		t.Fatalf("expected re-parse on transcript.jsonl mtime change, parse=%d msgs=%+v", a.parseCount.Load(), m1.Messages)
	}

	// 6. Security boundary: replacing a cached transcript with a symlink outside brainRoot must fail and not serve cache.
	outsideFile := filepath.Join(t.TempDir(), "secret.jsonl")
	if err := os.WriteFile(outsideFile, []byte(compact2), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(tp2); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, tp2); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ParseSessionFile(tp2); err == nil {
		t.Fatal("expected symlinked transcript to be rejected even when previously cached")
	}

	// Restore tp2 as regular file to test Discover eviction + cancellation.
	if err := os.Remove(tp2); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tp2, []byte(compact2), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ParseSessionFile(tp2); err != nil {
		t.Fatalf("ParseSessionFile restored tp2: %v", err)
	}
	if a.cache.Len() != 2 {
		t.Fatalf("expected cache len=2, got %d", a.cache.Len())
	}

	// 7. Cancelled Discover must NOT evict cached entries.
	if err := os.Remove(tp2); err != nil {
		t.Fatal(err)
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := a.Discover(canceledCtx, []string{allowedRoot}); err == nil {
		t.Fatal("expected canceled Discover to return error")
	}
	if a.cache.Len() != 2 {
		t.Fatalf("canceled Discover must not evict cache entries, got len=%d", a.cache.Len())
	}

	// Completed Discover prunes deleted tp2.
	recs, err = a.Discover(context.Background(), []string{allowedRoot})
	if err != nil {
		t.Fatalf("Discover after delete: %v", err)
	}
	if len(recs) != 1 || a.cache.Len() != 1 {
		t.Fatalf("expected 1 session and cache len=1, got recs=%d cache=%d", len(recs), a.cache.Len())
	}

	// Direct ParseSessionFile on deleted file evicts from cache.
	if err := os.Remove(tp1); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ParseSessionFile(tp1); !os.IsNotExist(err) {
		t.Fatalf("expected ErrNotExist, got %v", err)
	}
	if a.cache.Len() != 0 {
		t.Fatalf("expected cache len=0 after ErrNotExist, got %d", a.cache.Len())
	}

	// Missing brainRoot clears all cached entries on Discover.
	if err := os.WriteFile(tp1, []byte(compact1Mod), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ParseSessionFile(tp1); err != nil {
		t.Fatal(err)
	}
	if a.cache.Len() != 1 {
		t.Fatalf("expected cache len=1, got %d", a.cache.Len())
	}
	if err := os.RemoveAll(brainRoot); err != nil {
		t.Fatal(err)
	}
	recs, err = a.Discover(context.Background(), []string{allowedRoot})
	if err != nil {
		t.Fatalf("Discover missing brainRoot: %v", err)
	}
	if len(recs) != 0 || a.cache.Len() != 0 {
		t.Fatalf("expected empty recs and cleared cache when brainRoot missing, recs=%d cache=%d", len(recs), a.cache.Len())
	}
}

func TestAgyParseCacheConcurrency(t *testing.T) {
	appDir := t.TempDir()
	brainRoot := filepath.Join(appDir, "brain")
	allowedRoot := t.TempDir()
	proj := filepath.Join(allowedRoot, "proj")
	logsDir := filepath.Join(brainRoot, "conv-race", ".system_generated", "logs")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tp := filepath.Join(logsDir, "transcript.jsonl")
	fixture := `{"step_index":0,"type":"USER_INPUT","content":"hello","project_path":"` + proj + `","created_at":"2026-12-14T10:00:00Z"}` + "\n"
	if err := os.WriteFile(tp, []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}

	a := New(brainRoot, "agy")
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for range 25 {
				if id%2 == 0 {
					recs, err := a.Discover(context.Background(), []string{allowedRoot})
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
					rec, err := a.ParseSessionFile(tp)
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

func TestAgyAskQuestionRepliesSingleMultiParallelAndFiltering(t *testing.T) {
	root := t.TempDir()
	logDir := filepath.Join(root, "conv-ask", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	tp := filepath.Join(logDir, "transcript.jsonl")
	fixture := strings.Join([]string{
		// Earlier ask_question before USER_INPUT must NOT hijack Title, and unanswered tool_calls must NOT advance LatestAssistantSeq.
		`{"step_index":0,"type":"USER_INPUT","cwd":"/tmp/proj","content":"<USER_REQUEST>\nSet up database\n</USER_REQUEST>","created_at":"2026-12-15T10:00:00Z"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","thinking":"need db choice","tool_calls":[{"name":"ask_question"}],"content":"","created_at":"2026-12-15T10:00:01Z"}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-15T10:00:01Z\nCompleted At: 2026-12-15T10:00:05Z\nDuration: 4s\nA1: PostgreSQL","created_at":"2026-12-15T10:00:05Z"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","content":"Using PostgreSQL. Next two questions.","tool_calls":[{"name":"read_file"},{"name":"ask_question"}],"created_at":"2026-12-15T10:00:06Z"}`,
		`{"step_index":4,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-15T10:00:06Z\nSECRET_READ_FILE_OUTPUT"}`,
		`{"step_index":5,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-15T10:00:07Z\nCompleted At: 2026-12-15T10:00:12Z\nDuration: 5s\nA1: Option A\nA2: Custom line 1\nCustom line 2","created_at":"2026-12-15T10:00:12Z"}`,
		// Reverse parallel order: [ask_question, run_command]
		`{"step_index":6,"type":"PLANNER_RESPONSE","content":"","tool_calls":[{"name":"ask_question"},{"name":"run_command"}],"created_at":"2026-12-15T10:00:13Z"}`,
		`{"step_index":7,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-15T10:00:13Z\nA1: Single multi-line\nsecond line","created_at":"2026-12-15T10:00:15Z"}`,
		`{"step_index":8,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-15T10:00:15Z\nSECRET_RUN_COMMAND_STDOUT"}`,
		// Cancelled / errored / rejected / incomplete / error-preamble ask_question rows must be skipped.
		`{"step_index":9,"type":"PLANNER_RESPONSE","content":"","tool_calls":[{"name":"ask_question"}]}`,
		`{"step_index":10,"type":"GENERIC","status":"CANCELLED","content":"Created At: 2026-12-15T10:00:16Z\nA1: should skip cancelled"}`,
		`{"step_index":11,"type":"PLANNER_RESPONSE","content":"","tool_calls":[{"name":"ask_question"}]}`,
		`{"step_index":12,"type":"GENERIC","status":"ERROR","content":"Created At: 2026-12-15T10:00:17Z\nA1: should skip error status"}`,
		`{"step_index":13,"type":"PLANNER_RESPONSE","content":"","tool_calls":[{"name":"ask_question"}]}`,
		`{"step_index":14,"type":"GENERIC","status":"REJECTED","content":"Created At: 2026-12-15T10:00:18Z\nA1: should skip rejected"}`,
		`{"step_index":15,"type":"PLANNER_RESPONSE","content":"","tool_calls":[{"name":"ask_question"}]}`,
		`{"step_index":16,"type":"GENERIC","status":"RUNNING","content":"Created At: 2026-12-15T10:00:19Z\nA1: should skip running"}`,
		`{"step_index":17,"type":"PLANNER_RESPONSE","content":"","tool_calls":[{"name":"ask_question"}]}`,
		`{"step_index":18,"type":"GENERIC","status":"DONE","error":"tool failed","content":"Created At: 2026-12-15T10:00:20Z\nA1: should skip error field"}`,
		`{"step_index":19,"type":"PLANNER_RESPONSE","content":"","tool_calls":[{"name":"ask_question"}]}`,
		`{"step_index":20,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-15T10:00:21Z\nEncountered error in step execution: user cancelled"}`,
		`{"step_index":21,"type":"PLANNER_RESPONSE","content":"All configured.","created_at":"2026-12-15T10:00:25Z"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(tp, []byte(fixture), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	a := New(root, "agy")
	rec, err := a.ParseSessionFile(tp)
	if err != nil {
		t.Fatalf("ParseSessionFile: %v", err)
	}
	if rec.Title != "Set up database" {
		t.Fatalf("expected title from USER_INPUT, got %q", rec.Title)
	}
	want := []struct {
		role string
		md   string
	}{
		{"user", "Set up database"},
		{"user", "PostgreSQL"},
		{"assistant", "Using PostgreSQL. Next two questions."},
		{"user", "A1: Option A\nA2: Custom line 1\nCustom line 2"},
		{"user", "Single multi-line\nsecond line"},
		{"assistant", "All configured."},
	}
	if len(rec.Messages) != len(want) {
		t.Fatalf("expected %d messages, got %d: %+v", len(want), len(rec.Messages), rec.Messages)
	}
	for i, w := range want {
		got := rec.Messages[i]
		if got.Role != w.role || got.Markdown != w.md || got.Seq != int64(i+1) {
			t.Fatalf("msg[%d] got=(seq=%d role=%q md=%q) want=(seq=%d role=%q md=%q)", i, got.Seq, got.Role, got.Markdown, i+1, w.role, w.md)
		}
	}
	if rec.LatestUserSeq != 5 || rec.LatestAssistantSeq != 6 || rec.LatestAssistantMarkdown != "All configured." {
		t.Fatalf("unexpected seqs: user=%d assistant=%d md=%q", rec.LatestUserSeq, rec.LatestAssistantSeq, rec.LatestAssistantMarkdown)
	}
	for _, m := range rec.Messages {
		if strings.Contains(m.Markdown, "SECRET_") || strings.Contains(m.Markdown, "should skip") || strings.Contains(m.Markdown, "Created At:") {
			t.Fatalf("leaked non-answer content: %q", m.Markdown)
		}
	}

	// Appending an ask_question reply must advance LatestUserSeq ONLY (never LatestAssistantSeq).
	f, err := os.OpenFile(tp, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open append: %v", err)
	}
	_, _ = f.WriteString(`{"step_index":22,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question"}],"content":""}` + "\n")
	_, _ = f.WriteString(`{"step_index":23,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-15T10:00:30Z\nA1: Yes, deploy now"}` + "\n")
	_ = f.Close()

	rec2, err := a.ParseSessionFile(tp)
	if err != nil {
		t.Fatalf("ParseSessionFile after append: %v", err)
	}
	if rec2.LatestAssistantSeq != 6 {
		t.Fatalf("ask_question reply must NOT advance LatestAssistantSeq: got %d want 6", rec2.LatestAssistantSeq)
	}
	if rec2.LatestUserSeq != 7 {
		t.Fatalf("expected LatestUserSeq=7, got %d", rec2.LatestUserSeq)
	}
	if len(rec2.Messages) != 7 || rec2.Messages[6].Role != "user" || rec2.Messages[6].Markdown != "Yes, deploy now" {
		t.Fatalf("unexpected appended reply message: %+v", rec2.Messages)
	}
}

func TestAgyAskQuestionClearsQueueOnCorruptAndOversizedLines(t *testing.T) {
	root := t.TempDir()
	logDir := filepath.Join(root, "conv-desync", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	tp := filepath.Join(logDir, "transcript.jsonl")
	hugeLine := `{"type":"GENERIC","content":"` + strings.Repeat("Z", adapters.MaxJSONLLineBytes+64*1024) + `"}`
	fixture := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","content":"Check desync"}`,
		// 1. Corrupt JSON between PLANNER_RESPONSE(ask_question) and GENERIC clears queue.
		`{"step_index":1,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question"}],"content":""}`,
		`{corrupt json line`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-15T10:00:01Z\nA1: LEAKED_AFTER_CORRUPT"}`,
		// 2. Oversized line between PLANNER_RESPONSE(ask_question) and GENERIC clears queue.
		`{"step_index":3,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question"}],"content":""}`,
		hugeLine,
		`{"step_index":4,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-15T10:00:02Z\nA1: LEAKED_AFTER_OVERSIZED"}`,
		// 3. ERROR_MESSAGE between PLANNER_RESPONSE(ask_question) and GENERIC clears queue.
		`{"step_index":5,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question"}],"content":""}`,
		`{"step_index":6,"type":"ERROR_MESSAGE","message":"boom"}`,
		`{"step_index":7,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-15T10:00:03Z\nA1: LEAKED_AFTER_ERROR"}`,
		// 4. Subsequent clean ask_question clears hasUnrecoveredErr and emits properly.
		`{"step_index":8,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question"}],"content":""}`,
		`{"step_index":9,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-15T10:00:04Z\nA1: Clean recovered reply"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(tp, []byte(fixture), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	a := New(root, "agy")
	rec, err := a.ParseSessionFile(tp)
	if err != nil {
		t.Fatalf("ParseSessionFile: %v", err)
	}
	if rec.Status != "idle" || rec.LastError != "" {
		t.Fatalf("expected error cleared after recovered ask_question reply, got status=%q err=%q", rec.Status, rec.LastError)
	}
	if len(rec.Messages) != 2 {
		t.Fatalf("expected 2 messages (USER_INPUT + Clean recovered reply), got %d: %+v", len(rec.Messages), rec.Messages)
	}
	if rec.Messages[1].Role != "user" || rec.Messages[1].Markdown != "Clean recovered reply" {
		t.Fatalf("unexpected second message: %+v", rec.Messages[1])
	}
}

func TestAgyAskQuestionHydratesTruncatedGenericAlignedAndLineDrifted(t *testing.T) {
	t.Run("line-aligned", func(t *testing.T) {
		root := t.TempDir()
		logDir := filepath.Join(root, "conv-ask-aligned", ".system_generated", "logs")
		if err := os.MkdirAll(logDir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		compactPath := filepath.Join(logDir, "transcript.jsonl")
		fullPath := filepath.Join(logDir, "transcript_full.jsonl")

		fullAnswer := "Long answer start " + strings.Repeat("q", 5000) + " end"
		compactLines := []string{
			`{"step_index":0,"type":"USER_INPUT","content":"Start"}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question"}],"content":""}`,
			`{"step_index":2,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-15T10:00:00Z\nA1: Long answer start\n<truncated 4950 bytes>\nend","truncated_fields":["content"]}`,
		}
		fullLines := []string{
			`{"step_index":0,"type":"USER_INPUT","content":"Start"}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question"}],"content":""}`,
			`{"step_index":2,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-15T10:00:00Z\nA1: ` + fullAnswer + `"}`,
		}
		if err := os.WriteFile(compactPath, []byte(strings.Join(compactLines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fullPath, []byte(strings.Join(fullLines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		a := New(root, "agy")
		rec, err := a.ParseSessionFile(compactPath)
		if err != nil {
			t.Fatalf("ParseSessionFile: %v", err)
		}
		if len(rec.Messages) != 2 || rec.Messages[1].Role != "user" || rec.Messages[1].Markdown != fullAnswer {
			t.Fatalf("expected line-aligned hydrated ask_question reply, got len=%d msgs=%+v", len(rec.Messages), rec.Messages)
		}
	})

	t.Run("line-drifted-fallback", func(t *testing.T) {
		root := t.TempDir()
		logDir := filepath.Join(root, "conv-ask-drifted", ".system_generated", "logs")
		if err := os.MkdirAll(logDir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		compactPath := filepath.Join(logDir, "transcript.jsonl")
		fullPath := filepath.Join(logDir, "transcript_full.jsonl")

		fullAnswer := "Drifted answer start " + strings.Repeat("d", 4800) + " tail"
		compactLines := []string{
			`{"step_index":0,"type":"USER_INPUT","content":"Start"}`,
			``,
			`{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question"}],"content":""}`,
			`{"step_index":4,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-15T10:00:00Z\nA1: Drifted answer start\n<truncated 4750 bytes>\ntail","truncated_fields":["content"]}`,
		}
		fullLines := []string{
			`{"step_index":0,"type":"USER_INPUT","content":"Start"}`,
			`{"step_index":1,"type":"GENERIC","status":"DONE","content":"unrelated extra generic line"}`,
			`{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question"}],"content":""}`,
			`{"step_index":3,"type":"GENERIC","status":"DONE","content":"another unrelated generic line"}`,
			`{"step_index":4,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-15T10:00:00Z\nA1: ` + fullAnswer + `"}`,
		}
		if err := os.WriteFile(compactPath, []byte(strings.Join(compactLines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fullPath, []byte(strings.Join(fullLines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		a := New(root, "agy")
		rec, err := a.ParseSessionFile(compactPath)
		if err != nil {
			t.Fatalf("ParseSessionFile: %v", err)
		}
		if len(rec.Messages) != 2 || rec.Messages[1].Role != "user" || rec.Messages[1].Markdown != fullAnswer {
			t.Fatalf("expected line-drifted hydrated ask_question reply, got len=%d msgs=%+v", len(rec.Messages), rec.Messages)
		}
	})
}

func TestAgyAskQuestionRendersCompactFullMultiAndFallbackShapes(t *testing.T) {
	t.Run("compact-stringified-appended-and-empty-content", func(t *testing.T) {
		root := t.TempDir()
		logDir := filepath.Join(root, "conv-ask-compact", ".system_generated", "logs")
		if err := os.MkdirAll(logDir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		tp := filepath.Join(logDir, "transcript.jsonl")
		fixture := strings.Join([]string{
			// Earlier PLANNER_RESPONSE ask_question must not hijack Title from USER_INPUT.
			`{"step_index":0,"type":"PLANNER_RESPONSE","thinking":"secret early thoughts","tool_calls":[{"name":"ask_question","args":{"question":"Early confirm?","options":["Yes","No"]}}],"content":"","created_at":"2026-12-15T10:00:00Z"}`,
			`{"step_index":1,"type":"USER_INPUT","cwd":"/tmp/proj","content":"<USER_REQUEST>\nConfigure service\n</USER_REQUEST>","created_at":"2026-12-15T10:00:01Z"}`,
			// Lead-in content + compact JSON-stringified args.questions + non-ask_question tool args (must NEVER leak).
			`{"step_index":2,"type":"PLANNER_RESPONSE","thinking":"hidden chain of thought","content":"Before I scaffold the repo, two quick choices:","tool_calls":[{"name":"read_file","args":{"Path":"/etc/passwd","secret":"LEAK_READ_FILE_ARG"}},{"name":"ask_question","args":{"questions":"[{\"question\":\"Which database should we use?\",\"options\":[\"(Recommended) PostgreSQL\",\"SQLite\"],\"is_multi_select\":false},{\"question\":\"Which extras do you want?\",\"options\":[\"Metrics\",\"Tracing\"],\"is_multi_select\":true}]"}},{"name":"run_command","args":{"CommandLine":"echo LEAK_RUN_CMD_ARG"}}],"created_at":"2026-12-15T10:00:02Z"}`,
			`{"step_index":3,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-15T10:00:02Z\nSECRET_READ_OUTPUT"}`,
			`{"step_index":4,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-15T10:00:03Z\nA1: (Recommended) PostgreSQL\nA2: Metrics, Tracing","created_at":"2026-12-15T10:00:04Z"}`,
			`{"step_index":5,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-15T10:00:04Z\nSECRET_CMD_STDOUT"}`,
			// Empty content with missing/empty ask_question args must emit nothing (backward compatibility).
			`{"step_index":6,"type":"PLANNER_RESPONSE","thinking":"no args","tool_calls":[{"name":"ask_question"}],"content":""}`,
			`{"step_index":7,"type":"PLANNER_RESPONSE","thinking":"empty questions","tool_calls":[{"name":"ask_question","args":{"questions":"[]"}}],"content":""}`,
		}, "\n") + "\n"
		if err := os.WriteFile(tp, []byte(fixture), 0o644); err != nil {
			t.Fatalf("write fixture: %v", err)
		}

		a := New(root, "agy")
		rec, err := a.ParseSessionFile(tp)
		if err != nil {
			t.Fatalf("ParseSessionFile: %v", err)
		}
		if rec.Title != "Configure service" {
			t.Fatalf("expected Title from USER_INPUT, got %q", rec.Title)
		}
		if len(rec.Messages) != 4 {
			t.Fatalf("expected 4 messages, got %d: %+v", len(rec.Messages), rec.Messages)
		}
		wantMsg0 := "**Early confirm?**\n- Yes\n- No"
		if rec.Messages[0].Role != "assistant" || rec.Messages[0].Markdown != wantMsg0 {
			t.Fatalf("msg[0] got=(%q, %q) want=(assistant, %q)", rec.Messages[0].Role, rec.Messages[0].Markdown, wantMsg0)
		}
		if rec.Messages[1].Role != "user" || rec.Messages[1].Markdown != "Configure service" {
			t.Fatalf("msg[1] unexpected: %+v", rec.Messages[1])
		}
		wantMsg2 := strings.Join([]string{
			"Before I scaffold the repo, two quick choices:",
			"",
			"**1. Which database should we use?**",
			"- (Recommended) PostgreSQL",
			"- SQLite",
			"",
			"**2. Which extras do you want?** *(select all that apply)*",
			"- Metrics",
			"- Tracing",
		}, "\n")
		if rec.Messages[2].Role != "assistant" || rec.Messages[2].Markdown != wantMsg2 {
			t.Fatalf("msg[2] got:\n%s\nwant:\n%s", rec.Messages[2].Markdown, wantMsg2)
		}
		if rec.Messages[3].Role != "user" || rec.Messages[3].Markdown != "A1: (Recommended) PostgreSQL\nA2: Metrics, Tracing" {
			t.Fatalf("msg[3] unexpected reply: %+v", rec.Messages[3])
		}
		if rec.LatestAssistantSeq != 3 || rec.LatestUserSeq != 4 {
			t.Fatalf("unexpected seqs: assistant=%d user=%d", rec.LatestAssistantSeq, rec.LatestUserSeq)
		}
		for _, m := range rec.Messages {
			for _, forbidden := range []string{"secret early thoughts", "hidden chain of thought", "LEAK_READ_FILE_ARG", "LEAK_RUN_CMD_ARG", "SECRET_READ_OUTPUT", "SECRET_CMD_STDOUT", "read_file", "run_command"} {
				if strings.Contains(m.Markdown, forbidden) {
					t.Fatalf("Content-Only Sync violated: found %q in %q", forbidden, m.Markdown)
				}
			}
		}
	})

	t.Run("full-transcript-json-array-option-objects-and-aliases", func(t *testing.T) {
		root := t.TempDir()
		logDir := filepath.Join(root, "conv-ask-full", ".system_generated", "logs")
		if err := os.MkdirAll(logDir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		fullPath := filepath.Join(logDir, "transcript_full.jsonl")
		fixture := strings.Join([]string{
			`{"step_index":0,"type":"USER_INPUT","cwd":"/tmp/proj","content":"Deploy app"}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","content":"","tool_calls":[{"name":"ask_question","args":{"questions":[{"prompt":"Pick deployment target","options":[{"label":"Docker","description":"Single container"},{"title":"Kubernetes","description":"Helm chart"}],"multi_select":true}]}}]}`,
		}, "\n") + "\n"
		if err := os.WriteFile(fullPath, []byte(fixture), 0o644); err != nil {
			t.Fatalf("write full: %v", err)
		}

		a := New(root, "agy")
		rec, err := a.ParseSessionFile(fullPath)
		if err != nil {
			t.Fatalf("ParseSessionFile: %v", err)
		}
		if len(rec.Messages) != 2 {
			t.Fatalf("expected 2 messages, got %d: %+v", len(rec.Messages), rec.Messages)
		}
		want := strings.Join([]string{
			"**Pick deployment target** *(select all that apply)*",
			"- Docker — Single container",
			"- Kubernetes — Helm chart",
		}, "\n")
		if rec.Messages[1].Role != "assistant" || rec.Messages[1].Markdown != want {
			t.Fatalf("unexpected full transcript ask_question markdown:\ngot:\n%s\nwant:\n%s", rec.Messages[1].Markdown, want)
		}
	})
}

func TestAgyAskQuestionHydratesTruncatedToolCallsAlignedDriftedAndCombined(t *testing.T) {
	t.Run("line-aligned-truncated-tool-calls-and-combined-content", func(t *testing.T) {
		root := t.TempDir()
		logDir := filepath.Join(root, "conv-ask-trunc-aligned", ".system_generated", "logs")
		if err := os.MkdirAll(logDir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		compactPath := filepath.Join(logDir, "transcript.jsonl")
		fullPath := filepath.Join(logDir, "transcript_full.jsonl")

		fullLeadIn := "Detailed context: " + strings.Repeat("c", 4200) + " end context."
		longQuestion := "Which architecture should we choose for " + strings.Repeat("x", 300) + "?"
		compactLines := []string{
			`{"step_index":0,"type":"USER_INPUT","cwd":"/tmp/proj","content":"Plan architecture"}`,
			// Case 1: Empty content + truncated mid-JSON args.questions string + truncated_fields=["tool_calls"].
			`{"step_index":1,"type":"PLANNER_RESPONSE","content":"","truncated_fields":["tool_calls"],"tool_calls":[{"name":"ask_question","args":{"questions":"[{\"question\":\"Which architecture should we cho\n<truncated 400 bytes>"}}]}`,
			// Case 2: Both content and tool_calls truncated in same PLANNER_RESPONSE.
			`{"step_index":2,"type":"PLANNER_RESPONSE","content":"Detailed context:\n<truncated 4150 bytes>\nend context.","truncated_fields":["content","tool_calls"],"tool_calls":[{"name":"ask_question","args":{"questions":"[{\"question\":\"Confirm rollout?\",\"options\":[\"Stage <truncated 200 bytes>\"]}]"}}]}`,
			// Case 3: Non-ask_question truncated tool_calls must NOT emit or leak anything.
			`{"step_index":3,"type":"PLANNER_RESPONSE","content":"","truncated_fields":["tool_calls"],"tool_calls":[{"name":"write_file","args":{"Content":"SECRET <truncated 9000 bytes>"}}]}`,
		}
		fullLines := []string{
			`{"step_index":0,"type":"USER_INPUT","cwd":"/tmp/proj","content":"Plan architecture"}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","content":"","tool_calls":[{"name":"ask_question","args":{"questions":[{"question":"` + longQuestion + `","options":["Monolith","Microservices"],"is_multi_select":false}]}}]}`,
			`{"step_index":2,"type":"PLANNER_RESPONSE","content":"` + fullLeadIn + `","tool_calls":[{"name":"ask_question","args":{"questions":[{"question":"Confirm rollout?","options":["Stage first","Direct prod"],"is_multi_select":false}]}}]}`,
			`{"step_index":3,"type":"PLANNER_RESPONSE","content":"","tool_calls":[{"name":"write_file","args":{"Content":"FULL_SECRET_WRITE_CONTENT"}}]}`,
		}
		if err := os.WriteFile(compactPath, []byte(strings.Join(compactLines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fullPath, []byte(strings.Join(fullLines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		a := New(root, "agy")
		rec, err := a.ParseSessionFile(compactPath)
		if err != nil {
			t.Fatalf("ParseSessionFile: %v", err)
		}
		if len(rec.Messages) != 3 {
			t.Fatalf("expected 3 messages, got %d: %+v", len(rec.Messages), rec.Messages)
		}
		want1 := "**" + longQuestion + "**\n- Monolith\n- Microservices"
		if rec.Messages[1].Markdown != want1 {
			t.Fatalf("msg[1] not hydrated:\ngot:\n%s\nwant:\n%s", rec.Messages[1].Markdown, want1)
		}
		want2 := fullLeadIn + "\n\n**Confirm rollout?**\n- Stage first\n- Direct prod"
		if rec.Messages[2].Markdown != want2 {
			t.Fatalf("msg[2] combined content+ask_question hydration mismatch:\ngot len=%d want len=%d", len(rec.Messages[2].Markdown), len(want2))
		}
		for _, m := range rec.Messages {
			if strings.Contains(m.Markdown, "FULL_SECRET_WRITE_CONTENT") || strings.Contains(m.Markdown, "write_file") {
				t.Fatalf("non-ask_question tool_calls leaked: %q", m.Markdown)
			}
		}
	})

	t.Run("line-drifted-fallback-hydration", func(t *testing.T) {
		root := t.TempDir()
		logDir := filepath.Join(root, "conv-ask-trunc-drifted", ".system_generated", "logs")
		if err := os.MkdirAll(logDir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		compactPath := filepath.Join(logDir, "transcript.jsonl")
		fullPath := filepath.Join(logDir, "transcript_full.jsonl")

		compactLines := []string{
			`{"step_index":0,"type":"USER_INPUT","content":"Start"}`,
			``,
			// Line 3 in compact, but step_index=3 is on line 4 in full due to extra GENERIC rows.
			`{"step_index":3,"type":"PLANNER_RESPONSE","content":"Quick question:","tool_calls":[{"name":"ask_question","args":{"questions":"[{\"question\":\"Pick env?\n<truncated 120 bytes>"}}]}`,
		}
		fullLines := []string{
			`{"step_index":0,"type":"USER_INPUT","content":"Start"}`,
			`{"step_index":1,"type":"GENERIC","content":"extra line 1"}`,
			`{"step_index":2,"type":"GENERIC","content":"extra line 2"}`,
			`{"step_index":3,"type":"PLANNER_RESPONSE","content":"Quick question:","tool_calls":[{"name":"ask_question","args":{"questions":[{"question":"Pick env?","options":["Staging","Production"],"is_multi_select":false}]}}]}`,
		}
		if err := os.WriteFile(compactPath, []byte(strings.Join(compactLines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fullPath, []byte(strings.Join(fullLines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		a := New(root, "agy")
		rec, err := a.ParseSessionFile(compactPath)
		if err != nil {
			t.Fatalf("ParseSessionFile: %v", err)
		}
		want := "Quick question:\n\n**Pick env?**\n- Staging\n- Production"
		if len(rec.Messages) != 2 || rec.Messages[1].Markdown != want {
			t.Fatalf("expected drifted ask_question hydration, got %+v", rec.Messages)
		}
	})

	t.Run("rejects-cross-wired-mismatched-full-question", func(t *testing.T) {
		root := t.TempDir()
		logDir := filepath.Join(root, "conv-ask-mismatch", ".system_generated", "logs")
		if err := os.MkdirAll(logDir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		compactPath := filepath.Join(logDir, "transcript.jsonl")
		fullPath := filepath.Join(logDir, "transcript_full.jsonl")

		compactLines := []string{
			`{"step_index":0,"type":"PLANNER_RESPONSE","content":"","truncated_fields":["tool_calls"],"tool_calls":[{"name":"ask_question","args":{"questions":"[{\"question\":\"Expected prefix\\n<truncated 50 bytes>\",\"options\":[\"A\"]}]"}}]}`,
		}
		fullLines := []string{
			`{"step_index":0,"type":"PLANNER_RESPONSE","content":"","tool_calls":[{"name":"ask_question","args":{"questions":[{"question":"Unrelated stale question","options":["Z"]}]}}]}`,
		}
		if err := os.WriteFile(compactPath, []byte(strings.Join(compactLines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fullPath, []byte(strings.Join(fullLines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		a := New(root, "agy")
		rec, err := a.ParseSessionFile(compactPath)
		if err != nil {
			t.Fatalf("ParseSessionFile: %v", err)
		}
		if len(rec.Messages) != 1 || strings.Contains(rec.Messages[0].Markdown, "Unrelated stale question") {
			t.Fatalf("mismatched full ask_question must not overwrite compact preview: %+v", rec.Messages)
		}
		if !strings.Contains(rec.Messages[0].Markdown, "Expected prefix") {
			t.Fatalf("expected compact fallback preserved, got %q", rec.Messages[0].Markdown)
		}
	})

	t.Run("cache-invalidates-when-full-transcript-appears-for-truncated-ask-question", func(t *testing.T) {
		root := t.TempDir()
		logDir := filepath.Join(root, "conv-ask-cache", ".system_generated", "logs")
		if err := os.MkdirAll(logDir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		compactPath := filepath.Join(logDir, "transcript.jsonl")
		fullPath := filepath.Join(logDir, "transcript_full.jsonl")

		compact := strings.Join([]string{
			`{"step_index":0,"type":"USER_INPUT","content":"Start"}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","content":"","truncated_fields":["tool_calls"],"tool_calls":[{"name":"ask_question","args":{"questions":"[{\"question\":\"Truncated mid-json"}}]}`,
		}, "\n") + "\n"
		if err := os.WriteFile(compactPath, []byte(compact), 0o644); err != nil {
			t.Fatal(err)
		}

		a := New(root, "agy")
		// Initially transcript_full.jsonl is missing: degrades gracefully (only USER_INPUT emitted).
		rec1, err := a.ParseSessionFile(compactPath)
		if err != nil {
			t.Fatalf("ParseSessionFile initial: %v", err)
		}
		if len(rec1.Messages) != 1 || a.parseCount.Load() != 1 {
			t.Fatalf("expected 1 message and parseCount=1 before full appears, got len=%d parse=%d", len(rec1.Messages), a.parseCount.Load())
		}

		// Now transcript_full.jsonl appears: cache invalidates and hydrates the ask_question prompt.
		full := strings.Join([]string{
			`{"step_index":0,"type":"USER_INPUT","content":"Start"}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","content":"","tool_calls":[{"name":"ask_question","args":{"questions":[{"question":"Hydrated question?","options":["Alpha","Beta"],"is_multi_select":false}]}}]}`,
		}, "\n") + "\n"
		if err := os.WriteFile(fullPath, []byte(full), 0o644); err != nil {
			t.Fatal(err)
		}

		rec2, err := a.ParseSessionFile(compactPath)
		if err != nil {
			t.Fatalf("ParseSessionFile after full appears: %v", err)
		}
		want := "**Hydrated question?**\n- Alpha\n- Beta"
		if a.parseCount.Load() != 2 || len(rec2.Messages) != 2 || rec2.Messages[1].Markdown != want {
			t.Fatalf("expected cache invalidation and hydration, parse=%d msgs=%+v", a.parseCount.Load(), rec2.Messages)
		}
	})
}

func TestAgyAskQuestionMalformedArgsDegradeGracefully(t *testing.T) {
	root := t.TempDir()
	logDir := filepath.Join(root, "conv-ask-corrupt", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	tp := filepath.Join(logDir, "transcript.jsonl")
	fixture := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","cwd":"/tmp/proj","content":"Test corrupt args"}`,
		// Corrupt stringified JSON with empty content: emits nothing, no crash.
		`{"step_index":1,"type":"PLANNER_RESPONSE","content":"","tool_calls":[{"name":"ask_question","args":{"questions":"{not-an-array"}}]}`,
		// Corrupt args object with non-empty content: keeps content cleanly.
		`{"step_index":2,"type":"PLANNER_RESPONSE","content":"Lead-in survives.","tool_calls":[{"name":"ask_question","args":12345}]}`,
		// Mixed valid and invalid items/options inside array: skips corrupt entries, renders valid question & option.
		`{"step_index":3,"type":"PLANNER_RESPONSE","content":"","tool_calls":[{"name":"ask_question","args":{"questions":[123,null,{"question":""},{"question":"Still works?","options":[999,{"label":""},{"label":"Yes","description":"Proceed"}],"is_multi_select":"bad-bool"}]}}]}`,
	}, "\n") + "\n"
	if err := os.WriteFile(tp, []byte(fixture), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	a := New(root, "agy")
	rec, err := a.ParseSessionFile(tp)
	if err != nil {
		t.Fatalf("ParseSessionFile: %v", err)
	}
	if len(rec.Messages) != 3 {
		t.Fatalf("expected 3 messages, got %d: %+v", len(rec.Messages), rec.Messages)
	}
	if rec.Messages[1].Markdown != "Lead-in survives." {
		t.Fatalf("expected lead-in to survive corrupt ask_question args, got %q", rec.Messages[1].Markdown)
	}
	want2 := "**Still works?**\n- Yes — Proceed"
	if rec.Messages[2].Markdown != want2 {
		t.Fatalf("expected valid sibling question to render, got %q want %q", rec.Messages[2].Markdown, want2)
	}
}

func TestSelectWorkspacePathPrefersMostSpecificAllowedChild(t *testing.T) {
	home := t.TempDir()
	draftDir := filepath.Join(home, ".hydra", "workrooms", "_drafts")
	projA := filepath.Join(home, "codes", "ACtrls")
	projB := filepath.Join(home, "codes", "Other")
	for _, d := range []string{draftDir, projA, projB} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	allowed := []string{home}

	// When $HOME is listed before a nested workspace (e.g. ~/.hydra/workrooms/_drafts),
	// selectWorkspacePath must pick the nested workspace rather than $HOME.
	if got := selectWorkspacePath(context.Background(), []string{home, draftDir}, allowed); got != draftDir {
		t.Fatalf("expected nested draftDir %q over home %q, got %q", draftDir, home, got)
	}
	if got := selectWorkspacePath(context.Background(), []string{home, projA}, allowed); got != projA {
		t.Fatalf("expected nested projA %q over home %q, got %q", projA, home, got)
	}
	// Sibling workspaces preserve original order (first allowed wins).
	if got := selectWorkspacePath(context.Background(), []string{projA, projB}, allowed); got != projA {
		t.Fatalf("expected first sibling %q to win, got %q", projA, got)
	}
}

func TestLoadSummaryMetadataCachesUnchangedSQLiteDB(t *testing.T) {
	base := t.TempDir()
	brain := filepath.Join(base, "brain")
	if err := os.MkdirAll(brain, 0o755); err != nil {
		t.Fatalf("mkdir brain: %v", err)
	}
	dbPath := filepath.Join(base, "conversation_summaries.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := db.Exec(`
		CREATE TABLE conversation_summaries (
			conversation_id TEXT PRIMARY KEY,
			title TEXT,
			workspace_uris TEXT,
			status TEXT,
			parent_conversation_id TEXT,
			nesting_depth INTEGER,
			last_modified_time TEXT
		);
		INSERT INTO conversation_summaries VALUES ('s-1', 'Title 1', '[]', 'IDLE', '', 0, '2026-01-01T00:00:00Z');
	`); err != nil {
		t.Fatalf("seed db: %v", err)
	}
	_ = db.Close()

	a := New(brain, "agy")
	ctx := context.Background()
	m1 := a.loadSummaryMetadata(ctx, base, dbPath)
	m2 := a.loadSummaryMetadata(ctx, base, dbPath)
	if m1["s-1"].Title != "Title 1" || m2["s-1"].Title != "Title 1" {
		t.Fatalf("unexpected cached metadata: m1=%+v m2=%+v", m1, m2)
	}
	if got := a.summaryQueryCount.Load(); got != 1 {
		t.Fatalf("expected exactly 1 SQLite query across repeated unchanged scans, got %d", got)
	}

	// Mutate DB and verify cache invalidates cleanly (advance mtime explicitly to stay
	// deterministic even on filesystems with coarse timestamp granularity).
	db2, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open 2: %v", err)
	}
	if _, err := db2.Exec(`UPDATE conversation_summaries SET title = 'Title 2 updated' WHERE conversation_id = 's-1'`); err != nil {
		t.Fatalf("update db: %v", err)
	}
	_ = db2.Close()
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(dbPath, future, future)

	m3 := a.loadSummaryMetadata(ctx, base, dbPath)
	if m3["s-1"].Title != "Title 2 updated" {
		t.Fatalf("expected updated Title 2 updated after DB change, got %+v", m3["s-1"])
	}
	if got := a.summaryQueryCount.Load(); got != 2 {
		t.Fatalf("expected 2 SQLite queries after DB mutation, got %d", got)
	}
}
