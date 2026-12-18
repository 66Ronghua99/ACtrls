package kimi

import (
	"context"
	"encoding/json"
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

func TestKimiDiscoveryAndContentFiltering(t *testing.T) {
	base := t.TempDir()
	workDir := t.TempDir()
	sessDir := filepath.Join(base, "sessions", "wd_1", "session_abc")
	wireDir := filepath.Join(sessDir, "agents", "main")
	if err := os.MkdirAll(wireDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	idxLine, err := json.Marshal(indexRow{SessionID: "abc", WorkDir: workDir, SessionDir: sessDir})
	if err != nil {
		t.Fatalf("Marshal indexRow: %v", err)
	}
	writeFile(t, filepath.Join(base, "session_index.jsonl"), string(idxLine)+"\n")

	wire := strings.Join([]string{
		`{"type":"llm.request","time":1700000000}`,
		`{"type":"context.append_message","time":1700000001,"message":{"role":"system","content":"secret system prompt"}}`,
		`{"type":"context.append_message","time":1700000002000,"message":{"role":"user","content":[{"type":"text","text":"Explain auth"}]}}`,
		`{"type":"context.append_message","time":1700000003,"message":{"role":"assistant","content":[{"type":"think","text":"internal"},{"type":"thinking","text":"more internal"}],"toolCalls":[{"name":"grep"}]}}`,
		`{"type":"context.append_message","time":1700000004,"message":{"role":"tool","content":"file output"}}`,
		`{"type":"context.append_message","time":1700000005,"message":{"role":"assistant","content":[{"type":"think","text":"more"},{"type":"text","text":"Auth uses Ed25519."},{"type":"thinking","text":"secret"},{"type":"text","text":"Verified locally."}],"toolCalls":[{"name":"read"}]}}`,
		`{"type":"context.append_message","time":1700000006,"message":{"role":"user","content":"Thanks!"}}`,
	}, "\n") + "\n"
	writeFile(t, filepath.Join(wireDir, "wire.jsonl"), wire)

	a := New(base, "kimi")
	recs, err := a.Discover(context.Background(), []string{workDir})
	if err != nil || len(recs) != 1 {
		t.Fatalf("expected 1 kimi session, got len=%d err=%v", len(recs), err)
	}
	rec := recs[0]
	if rec.SessionID != "abc" || rec.ProjectPath != workDir || rec.Title != "Explain auth" {
		t.Fatalf("unexpected metadata: %+v", rec)
	}
	if len(rec.Messages) != 3 {
		t.Fatalf("expected 3 content messages, got %d: %+v", len(rec.Messages), rec.Messages)
	}
	if rec.Messages[0].Timestamp != 1700000002 {
		t.Fatalf("expected ms timestamp normalized to seconds (1700000002), got %d", rec.Messages[0].Timestamp)
	}
	wantAssistant := "Auth uses Ed25519.\n\nVerified locally."
	if rec.Messages[1].Markdown != wantAssistant || rec.LatestAssistantSeq != 2 || rec.LatestAssistantMarkdown != wantAssistant {
		t.Fatalf("unexpected assistant message: %+v (latestSeq=%d md=%q)", rec.Messages[1], rec.LatestAssistantSeq, rec.LatestAssistantMarkdown)
	}
	if rec.Messages[2].Role != "user" || rec.Messages[2].Markdown != "Thanks!" || rec.LatestUserSeq != 3 {
		t.Fatalf("unexpected string content user message: %+v", rec.Messages[2])
	}
}

func TestKimiNonContentLinesDoNotAdvanceAssistantSeq(t *testing.T) {
	dir := t.TempDir()
	wirePath := filepath.Join(dir, "wire.jsonl")
	initial := strings.Join([]string{
		`{"type":"context.append_message","time":1700000001,"message":{"role":"user","content":"Status?"}}`,
		`{"type":"context.append_message","time":1700000002,"message":{"role":"assistant","content":[{"type":"text","text":"All green."}]}}`,
	}, "\n") + "\n"
	writeFile(t, wirePath, initial)

	a := New(dir, "kimi")
	rec1, err := a.ParseSessionFile(wirePath)
	if err != nil {
		t.Fatalf("ParseSessionFile initial: %v", err)
	}
	if rec1.LatestAssistantSeq != 2 {
		t.Fatalf("expected initial LatestAssistantSeq=2, got %d", rec1.LatestAssistantSeq)
	}

	nonContent := strings.Join([]string{
		`{"type":"llm.request","time":1700000003}`,
		`{"type":"context.append_message","time":1700000004,"message":{"role":"assistant","content":[{"type":"think","text":"hmm"},{"type":"thinking","text":"still thinking"}],"toolCalls":[{"name":"shell"}]}}`,
		`{"type":"context.append_message","time":1700000005,"message":{"role":"assistant","content":[{"type":"text","text":"   \n  "}]}}`,
		`{"type":"context.append_message","time":1700000006,"message":{"role":"tool","content":"command output"}}`,
		`{"type":"context.append_message","time":1700000007,"message":{"role":"system","content":"system note"}}`,
	}, "\n") + "\n"
	appendFile(t, wirePath, nonContent)

	rec2, err := a.ParseSessionFile(wirePath)
	if err != nil {
		t.Fatalf("ParseSessionFile after non-content: %v", err)
	}
	if rec2.LatestAssistantSeq != rec1.LatestAssistantSeq {
		t.Fatalf("LatestAssistantSeq advanced on non-content lines: before=%d after=%d", rec1.LatestAssistantSeq, rec2.LatestAssistantSeq)
	}
	if rec2.LatestAssistantMarkdown != "All green." {
		t.Fatalf("LatestAssistantMarkdown changed unexpectedly: %q", rec2.LatestAssistantMarkdown)
	}

	appendFile(t, wirePath, `{"type":"context.append_message","time":1700000008,"message":{"role":"assistant","content":"Done."}}`+"\n")
	rec3, err := a.ParseSessionFile(wirePath)
	if err != nil {
		t.Fatalf("ParseSessionFile after new content: %v", err)
	}
	if rec3.LatestAssistantSeq != 3 || rec3.LatestAssistantMarkdown != "Done." {
		t.Fatalf("expected LatestAssistantSeq=3 and Done., got seq=%d md=%q", rec3.LatestAssistantSeq, rec3.LatestAssistantMarkdown)
	}
}

func TestKimiCorruptAndOversizedLinesDegradeCleanly(t *testing.T) {
	base := t.TempDir()
	workDir := t.TempDir()
	sessDir := filepath.Join(base, "sessions", "wd_1", "session_huge")
	wireDir := filepath.Join(sessDir, "agents", "main")
	if err := os.MkdirAll(wireDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	// Oversized line (> 8 MiB) in both session_index.jsonl and wire.jsonl must be skipped cleanly.
	hugePadding := strings.Repeat("a", adapters.MaxJSONLLineBytes+1024*1024)
	validIdx, _ := json.Marshal(indexRow{SessionID: "huge", WorkDir: workDir, SessionDir: sessDir})
	idxContent := strings.Join([]string{
		`{"sessionId":"corrupt`,
		`{"sessionId":"oversized-idx","workDir":"` + workDir + `","sessionDir":"` + sessDir + `","pad":"` + hugePadding + `"}`,
		string(validIdx),
	}, "\n") // omit trailing newline intentionally
	writeFile(t, filepath.Join(base, "session_index.jsonl"), idxContent)

	wireContent := strings.Join([]string{
		`{"type":"context.append_message","time":1700000001,"message":{"role":"user","content":"Run build"}}`,
		`{"type":"context.append_message","message":TRUNCATED`,
		`{"type":"context.append_message","time":1700000002,"message":{"role":"assistant","content":"` + hugePadding + `"}}`,
		`not-valid-json`,
		`{"type":"context.append_message","time":1700000003,"message":{"role":"assistant","content":[{"type":"text","text":"Build succeeded."}]}}`,
	}, "\n") // omit trailing newline intentionally
	writeFile(t, filepath.Join(wireDir, "wire.jsonl"), wireContent)

	a := New(base, "kimi")
	recs, err := a.Discover(context.Background(), []string{workDir})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(recs) != 1 || len(recs[0].Messages) != 2 {
		t.Fatalf("expected 1 session with 2 messages, got %+v", recs)
	}
	if recs[0].LatestAssistantMarkdown != "Build succeeded." {
		t.Fatalf("unexpected final assistant message: %q", recs[0].LatestAssistantMarkdown)
	}
}

func TestKimiDiscoverFiltersAllowedRootsAndRejectsEscapingSessionDir(t *testing.T) {
	base := t.TempDir()
	allowedWorkDir := t.TempDir()
	disallowedWorkDir := t.TempDir()
	outsideBase := t.TempDir()

	// 1. Legitimate session inside base & allowedWorkDir.
	okSess := filepath.Join(base, "sessions", "ok")
	makeWireFile(t, okSess, `{"type":"context.append_message","time":1700000001,"message":{"role":"user","content":"valid"}}`+"\n")

	// 2. Session inside base but workDir outside allowedRoots.
	blockedWorkSess := filepath.Join(base, "sessions", "blocked-work")
	makeWireFile(t, blockedWorkSess, `{"type":"context.append_message","time":1700000001,"message":{"role":"user","content":"blocked workdir"}}`+"\n")

	// 3. Session with empty workDir.
	emptyWorkSess := filepath.Join(base, "sessions", "empty-work")
	makeWireFile(t, emptyWorkSess, `{"type":"context.append_message","time":1700000001,"message":{"role":"user","content":"empty workdir"}}`+"\n")

	// 4. Crafted absolute sessionDir outside baseDir.
	outsideAbsSess := filepath.Join(outsideBase, "escaped-abs")
	makeWireFile(t, outsideAbsSess, `{"type":"context.append_message","time":1700000001,"message":{"role":"user","content":"abs escape"}}`+"\n")

	// 5. Crafted relative traversal sessionDir escaping baseDir.
	relEscape, err := filepath.Rel(base, outsideAbsSess)
	if err != nil {
		t.Fatalf("filepath.Rel: %v", err)
	}

	// 6. Session inside baseDir whose wire.jsonl is a symlink pointing outside baseDir.
	symlinkSess := filepath.Join(base, "sessions", "symlink-escape")
	symlinkWireDir := filepath.Join(symlinkSess, "agents", "main")
	if err := os.MkdirAll(symlinkWireDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	outsideWire := filepath.Join(outsideBase, "secret.jsonl")
	writeFile(t, outsideWire, `{"type":"context.append_message","time":1700000001,"message":{"role":"user","content":"symlink escape"}}`+"\n")
	if err := os.Symlink(outsideWire, filepath.Join(symlinkWireDir, "wire.jsonl")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	rows := []indexRow{
		{SessionID: "ok", WorkDir: allowedWorkDir, SessionDir: okSess},
		{SessionID: "blocked-work", WorkDir: disallowedWorkDir, SessionDir: blockedWorkSess},
		{SessionID: "empty-work", WorkDir: "", SessionDir: emptyWorkSess},
		{SessionID: "abs-escape", WorkDir: allowedWorkDir, SessionDir: outsideAbsSess},
		{SessionID: "rel-escape", WorkDir: allowedWorkDir, SessionDir: relEscape},
		{SessionID: "symlink-escape", WorkDir: allowedWorkDir, SessionDir: symlinkSess},
	}
	var idxBuilder strings.Builder
	for _, r := range rows {
		b, _ := json.Marshal(r)
		idxBuilder.Write(b)
		idxBuilder.WriteByte('\n')
	}
	writeFile(t, filepath.Join(base, "session_index.jsonl"), idxBuilder.String())

	a := New(base, "kimi")
	recs, err := a.Discover(context.Background(), []string{allowedWorkDir})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(recs) != 1 || recs[0].SessionID != "ok" {
		t.Fatalf("expected only 'ok' session, got %+v", recs)
	}

	// Empty allowedRoots must fail closed.
	noRootRecs, err := a.Discover(context.Background(), nil)
	if err != nil || len(noRootRecs) != 0 {
		t.Fatalf("expected 0 sessions when allowedRoots is empty, got %+v err=%v", noRootRecs, err)
	}

	missing := New(filepath.Join(t.TempDir(), "missing"), "kimi")
	emptyRecs, err := missing.Discover(context.Background(), []string{allowedWorkDir})
	if err != nil || len(emptyRecs) != 0 {
		t.Fatalf("expected nil/empty for missing base dir, got len=%d err=%v", len(emptyRecs), err)
	}
}

func TestKimiRunFollowUpAndNewSessionSecurity(t *testing.T) {
	a := New(t.TempDir(), "kimi")

	badIDs := []string{
		"",
		"   ",
		" leading",
		"trailing ",
		"-S",
		"--yolo",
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
			SessionID:   "kimi-123",
			ProjectPath: emptyPath,
		}, "hello", adapters.PromptOptions{})
		if err == nil {
			t.Fatalf("expected RunFollowUp to reject empty ProjectPath %q", emptyPath)
		}
	}

	// AllowFullAccess=false must NEVER emit standalone --yolo, and dash-prefixed prompts must be
	// bound unambiguously with -p=<prompt>.
	cmd, err := a.RunFollowUp(context.Background(), adapters.SessionRecord{
		SessionID:   "kimi-123",
		ProjectPath: "/tmp/proj",
	}, "--yolo", adapters.PromptOptions{
		PermissionMode: "full-access",
		Policy: config.CLIPolicy{
			DefaultPermission: "full-access",
			AllowFullAccess:   false,
			BinaryPath:        "/opt/bin/kimi-custom",
		},
	})
	if err != nil {
		t.Fatalf("RunFollowUp: %v", err)
	}
	if containsArg(cmd.Args, "--yolo") {
		t.Fatalf("AllowFullAccess=false must never pass standalone --yolo flag: %#v", cmd.Args)
	}
	wantArgs := []string{
		"/opt/bin/kimi-custom",
		"-S",
		"kimi-123",
		"--output-format",
		"stream-json",
		"-p=--yolo",
	}
	if !reflect.DeepEqual(cmd.Args, wantArgs) {
		t.Fatalf("unexpected args:\ngot:  %#v\nwant: %#v", cmd.Args, wantArgs)
	}
	if cmd.Dir != "/tmp/proj" {
		t.Fatalf("expected cmd.Dir=/tmp/proj, got %q", cmd.Dir)
	}

	// AllowFullAccess=true with perm=="full-access" enables --yolo.
	cmdYolo, err := a.RunFollowUp(context.Background(), adapters.SessionRecord{
		SessionID:   "kimi-123",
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
	if !containsArg(cmdYolo.Args, "--yolo") {
		t.Fatalf("expected --yolo, got %#v", cmdYolo.Args)
	}

	// RunNewSession validates projectPath, respects AllowFullAccess=false, and binds dash-prefixed prompts.
	if _, err := a.RunNewSession(context.Background(), "", "hi", adapters.PromptOptions{}); err == nil {
		t.Fatalf("expected RunNewSession to reject empty projectPath")
	}
	newCmd, err := a.RunNewSession(context.Background(), "/tmp/proj", "--yolo", adapters.PromptOptions{
		PermissionMode: "full-access",
		Policy: config.CLIPolicy{
			AllowFullAccess: false,
		},
	})
	if err != nil {
		t.Fatalf("RunNewSession: %v", err)
	}
	if containsArg(newCmd.Args, "--yolo") {
		t.Fatalf("AllowFullAccess=false must never pass standalone --yolo flag in RunNewSession: %#v", newCmd.Args)
	}
	wantNewArgs := []string{
		"kimi",
		"--output-format",
		"stream-json",
		"-p=--yolo",
	}
	if !reflect.DeepEqual(newCmd.Args, wantNewArgs) {
		t.Fatalf("unexpected RunNewSession args:\ngot:  %#v\nwant: %#v", newCmd.Args, wantNewArgs)
	}
	if newCmd.Dir != "/tmp/proj" {
		t.Fatalf("expected newCmd.Dir=/tmp/proj, got %q", newCmd.Dir)
	}
}

func TestKimiWireV15LoopEventsAndSystemReminderStripping(t *testing.T) {
	dir := t.TempDir()
	wirePath := filepath.Join(dir, "wire.jsonl")
	wire := strings.Join([]string{
		`{"type":"metadata","protocol_version":"1.5","created_at":1796959184761}`,
		`{"type":"turn.prompt","time":1796959184830,"input":[{"type":"text","text":"Review dashboard design"}]}`,
		`{"type":"context.append_message","time":1796959184831,"message":{"role":"user","content":[{"type":"text","text":"Review dashboard design"}]}}`,
		`{"type":"context.append_message","time":1796959184853,"message":{"role":"user","content":[{"type":"text","text":"<system-reminder>\nToday is 2026-12-11\n</system-reminder>"}]}}`,
		`{"type":"context.append_message","time":1796959184854,"message":{"role":"user","content":[{"type":"text","text":"<bash-input>\ngit status\n</bash-input>"}]}}`,
		`{"type":"context.append_message","time":1796959184855,"message":{"role":"user","content":[{"type":"text","text":"<bash-stdout>clean</bash-stdout>"}]}}`,
		`{"type":"context.append_loop_event","time":1796959185000,"event":{"type":"content.part","stepUuid":"step-1","part":{"type":"think","think":"hidden chain of thought"}}}`,
		`{"type":"context.append_loop_event","time":1796959185100,"event":{"type":"content.part","stepUuid":"step-1","part":{"type":"text","text":"Use obsidian surfaces."}}}`,
		`{"type":"context.append_loop_event","time":1796959185200,"event":{"type":"content.part","stepUuid":"step-1","part":{"type":"text","text":"Keep rows to 2 lines."}}}`,
		`{"type":"context.append_loop_event","time":1796959185300,"event":{"type":"tool.call","stepUuid":"step-1","toolCallId":"t1"}}`,
	}, "\n") + "\n"
	writeFile(t, wirePath, wire)

	a := New(dir, "kimi")
	rec, err := a.ParseSessionFile(wirePath)
	if err != nil {
		t.Fatalf("ParseSessionFile: %v", err)
	}
	if rec.Title != "Review dashboard design" {
		t.Fatalf("unexpected title: %q", rec.Title)
	}
	if len(rec.Messages) != 2 {
		t.Fatalf("expected 2 clean messages (deduplicated user + coalesced assistant), got %d: %+v", len(rec.Messages), rec.Messages)
	}
	if rec.Messages[0].Role != "user" || rec.Messages[0].Markdown != "Review dashboard design" {
		t.Fatalf("unexpected user message: %+v", rec.Messages[0])
	}
	wantAsst := "Use obsidian surfaces.\n\nKeep rows to 2 lines."
	if rec.Messages[1].Role != "assistant" || rec.Messages[1].Markdown != wantAsst || rec.LatestAssistantMarkdown != wantAsst {
		t.Fatalf("unexpected assistant message: %+v", rec.Messages[1])
	}
}

func makeWireFile(t *testing.T, sessDir, content string) {
	t.Helper()
	wireDir := filepath.Join(sessDir, "agents", "main")
	if err := os.MkdirAll(wireDir, 0o755); err != nil {
		t.Fatalf("MkdirAll(%s): %v", wireDir, err)
	}
	writeFile(t, filepath.Join(wireDir, "wire.jsonl"), content)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile(%s): %v", path, err)
	}
}

func appendFile(t *testing.T, path, content string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("OpenFile(%s): %v", path, err)
	}
	defer f.Close()
	if _, err := f.WriteString(content); err != nil {
		t.Fatalf("WriteString(%s): %v", path, err)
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

func TestKimiRunningIdleAndWatchDirFilter(t *testing.T) {
	base := t.TempDir()
	wirePath := filepath.Join(base, "wire.jsonl")
	writeFile(t, wirePath, strings.Join([]string{
		`{"type":"turn.prompt","time":1700000001,"input":[{"type":"text","text":"Audit files"}]}`,
		`{"type":"context.append_loop_event","time":1700000002,"event":{"type":"content.part","stepUuid":"step-1","part":{"type":"text","text":"Scanning..."}}}`,
		`{"type":"context.append_loop_event","time":1700000003,"event":{"type":"tool.call","stepUuid":"step-1","toolCallId":"tc-1"}}`,
	}, "\n")+"\n")

	a := New(base, "kimi")
	recRun, err := a.ParseSessionFile(wirePath)
	if err != nil {
		t.Fatalf("ParseSessionFile running: %v", err)
	}
	if recRun.Status != "running" {
		t.Fatalf("expected running during active tool call, got %q", recRun.Status)
	}

	appendFile(t, wirePath, `{"type":"context.append_loop_event","time":1700000004,"event":{"type":"content.part","stepUuid":"step-1","part":{"type":"text","text":"Audit complete."}}}`+"\n"+
		`{"type":"turn.end","time":1700000005}`+"\n")
	recIdle, err := a.ParseSessionFile(wirePath)
	if err != nil {
		t.Fatalf("ParseSessionFile idle: %v", err)
	}
	if recIdle.Status != "idle" {
		t.Fatalf("expected idle after turn.end, got %q", recIdle.Status)
	}

	if !a.ShouldWatchDir(base, base) || !a.ShouldWatchDir(base, filepath.Join(base, "sessions")) {
		t.Fatalf("expected base and sessions dirs to be watched")
	}
	if a.ShouldWatchDir(base, filepath.Join(base, "bin")) || a.ShouldWatchDir(base, filepath.Join(base, "cache")) {
		t.Fatalf("expected bin/cache dirs under baseDir to be pruned")
	}
}

func TestKimiUserImageMarkerParsing(t *testing.T) {
	base := t.TempDir()
	wirePath := filepath.Join(base, "wire.jsonl")
	writeFile(t, wirePath, strings.Join([]string{
		`{"type":"turn.prompt","time":1700000001,"input":[{"type":"image","data":"AAAA"}]}`,
		`{"type":"turn.prompt","time":1700000002,"input":[{"type":"text","text":"Inspect UI"},{"type":"image","data":"BBBB"},{"type":"image_url","url":"data:image/png;base64,CCCC"}]}`,
	}, "\n")+"\n")
	a := New(base, "kimi")
	rec, err := a.ParseSessionFile(wirePath)
	if err != nil {
		t.Fatalf("ParseSessionFile: %v", err)
	}
	if len(rec.Messages) != 2 || rec.Messages[0].Markdown != "[Image]" || rec.Messages[1].Markdown != "Inspect UI\n\n[2 images]" {
		t.Fatalf("unexpected Kimi image marker messages: %+v", rec.Messages)
	}
}

func TestKimiParseCacheHitInvalidationEvictionAndRunningTransition(t *testing.T) {
	base := t.TempDir()
	workDir := t.TempDir()
	s1Dir := filepath.Join(base, "sessions", "wd_1", "s1")
	s2Dir := filepath.Join(base, "sessions", "wd_1", "s2")
	w1 := filepath.Join(s1Dir, "agents", "main", "wire.jsonl")
	w2 := filepath.Join(s2Dir, "agents", "main", "wire.jsonl")
	idxPath := filepath.Join(base, "session_index.jsonl")
	if err := os.MkdirAll(filepath.Dir(w1), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(w2), 0o755); err != nil {
		t.Fatal(err)
	}

	writeIndex := func(rows ...indexRow) {
		var lines []string
		for _, r := range rows {
			b, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, string(b))
		}
		writeFile(t, idxPath, strings.Join(lines, "\n")+"\n")
	}

	line1 := `{"type":"turn.prompt","time":1700000001,"input":"hello A"}` + "\n"
	line2 := `{"type":"turn.prompt","time":1700000001,"input":"second"}` + "\n" +
		`{"type":"turn.end","time":1700000002}` + "\n"
	writeFile(t, w1, line1)
	writeFile(t, w2, line2)
	writeIndex(
		indexRow{SessionID: "s1", WorkDir: workDir, SessionDir: s1Dir},
		indexRow{SessionID: "s2", WorkDir: workDir, SessionDir: s2Dir},
	)

	baseTime := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(w1, baseTime, baseTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(w2, baseTime, baseTime); err != nil {
		t.Fatal(err)
	}

	currentNow := baseTime.Add(1 * time.Minute)
	a := New(base, "kimi")
	a.nowFunc = func() time.Time { return currentNow }

	// Initial Discover parses both wire files once.
	recs, err := a.Discover(context.Background(), []string{workDir})
	if err != nil {
		t.Fatalf("Discover 1: %v", err)
	}
	if len(recs) != 2 || a.parseCount.Load() != 2 || a.cache.Len() != 2 {
		t.Fatalf("expected 2 recs, parseCount=2, cache=2; got recs=%d parse=%d cache=%d", len(recs), a.parseCount.Load(), a.cache.Len())
	}

	// Second Discover + direct ParseSessionFile hit cache.
	if _, err := a.Discover(context.Background(), []string{workDir}); err != nil {
		t.Fatalf("Discover 2: %v", err)
	}
	rec1, err := a.ParseSessionFile(w1)
	if err != nil {
		t.Fatalf("ParseSessionFile hit: %v", err)
	}
	if a.parseCount.Load() != 2 {
		t.Fatalf("expected parseCount=2 on cache hit, got %d", a.parseCount.Load())
	}
	if rec1.Status != "running" {
		t.Fatalf("expected running within stale window, got %q", rec1.Status)
	}

	// Mutating returned SessionRecord / Messages must not corrupt cache.
	rec1.Title = "TAMPERED"
	rec1.Messages[0].Markdown = "TAMPERED"
	rec1Check, err := a.ParseSessionFile(w1)
	if err != nil {
		t.Fatalf("ParseSessionFile check: %v", err)
	}
	if rec1Check.Title != "hello A" || rec1Check.Messages[0].Markdown != "hello A" {
		t.Fatalf("cache corrupted by mutation: %+v", rec1Check)
	}

	// Advance nowFunc past runningStaleWindow -> running transitions to idle on cache hit.
	currentNow = baseTime.Add(runningStaleWindow + time.Second)
	rec1Stale, err := a.ParseSessionFile(w1)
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
	writeFile(t, w1, sameSizeLine1)
	mtime2 := baseTime.Add(2 * time.Second)
	if err := os.Chtimes(w1, mtime2, mtime2); err != nil {
		t.Fatal(err)
	}
	rec1Mod, err := a.ParseSessionFile(w1)
	if err != nil {
		t.Fatalf("ParseSessionFile same-size mod: %v", err)
	}
	if a.parseCount.Load() != 3 || rec1Mod.Messages[0].Markdown != "hello B" {
		t.Fatalf("expected re-parse on mtime change, parse=%d msg=%q", a.parseCount.Load(), rec1Mod.Messages[0].Markdown)
	}

	// Size change invalidates cache.
	appended := sameSizeLine1 + `{"type":"context.append_message","time":1700000005,"message":{"role":"assistant","content":"done"}}` + "\n"
	writeFile(t, w1, appended)
	rec1App, err := a.ParseSessionFile(w1)
	if err != nil {
		t.Fatalf("ParseSessionFile size mod: %v", err)
	}
	if a.parseCount.Load() != 4 || len(rec1App.Messages) != 2 {
		t.Fatalf("expected re-parse on size change, parse=%d msgs=%d", a.parseCount.Load(), len(rec1App.Messages))
	}

	// Cancelled Discover must NOT evict cache entries.
	writeIndex(indexRow{SessionID: "s1", WorkDir: workDir, SessionDir: s1Dir})
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := a.Discover(canceledCtx, []string{workDir}); err == nil {
		t.Fatal("expected canceled Discover to return error")
	}
	if a.cache.Len() != 2 {
		t.Fatalf("canceled Discover must not evict cache, got len=%d", a.cache.Len())
	}

	// Completed Discover prunes removed session s2.
	recs, err = a.Discover(context.Background(), []string{workDir})
	if err != nil {
		t.Fatalf("Discover after prune: %v", err)
	}
	if len(recs) != 1 || a.cache.Len() != 1 {
		t.Fatalf("expected 1 session and cache len=1, got recs=%d cache=%d", len(recs), a.cache.Len())
	}

	// Direct ParseSessionFile on deleted file evicts from cache.
	if err := os.Remove(w1); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ParseSessionFile(w1); !os.IsNotExist(err) {
		t.Fatalf("expected ErrNotExist, got %v", err)
	}
	if a.cache.Len() != 0 {
		t.Fatalf("expected cache len=0 after ErrNotExist, got %d", a.cache.Len())
	}

	// Missing session_index.jsonl clears all cached entries.
	writeFile(t, w1, appended)
	if _, err := a.ParseSessionFile(w1); err != nil {
		t.Fatal(err)
	}
	if a.cache.Len() != 1 {
		t.Fatalf("expected cache len=1, got %d", a.cache.Len())
	}
	if err := os.Remove(idxPath); err != nil {
		t.Fatal(err)
	}
	recs, err = a.Discover(context.Background(), []string{workDir})
	if err != nil {
		t.Fatalf("Discover missing index: %v", err)
	}
	if len(recs) != 0 || a.cache.Len() != 0 {
		t.Fatalf("expected cleared cache when session_index.jsonl missing, recs=%d cache=%d", len(recs), a.cache.Len())
	}
}

func TestKimiParseCacheConcurrency(t *testing.T) {
	base := t.TempDir()
	workDir := t.TempDir()
	s1Dir := filepath.Join(base, "sessions", "wd_1", "s1")
	w1 := filepath.Join(s1Dir, "agents", "main", "wire.jsonl")
	if err := os.MkdirAll(filepath.Dir(w1), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, w1, `{"type":"turn.prompt","time":1700000001,"input":"hi"}`+"\n")
	b, _ := json.Marshal(indexRow{SessionID: "s1", WorkDir: workDir, SessionDir: s1Dir})
	writeFile(t, filepath.Join(base, "session_index.jsonl"), string(b)+"\n")

	a := New(base, "kimi")
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for range 25 {
				if id%2 == 0 {
					recs, err := a.Discover(context.Background(), []string{workDir})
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
					rec, err := a.ParseSessionFile(w1)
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

func TestKimiAskUserQuestionSurfacesRepliesDeduplicatesAndStripsOtherTools(t *testing.T) {
	dir := t.TempDir()
	wirePath := filepath.Join(dir, "wire.jsonl")
	wire := strings.Join([]string{
		`{"type":"turn.prompt","time":1700000001,"input":[{"type":"text","text":"Deploy app"}]}`,
		// 1. context.append_message toolCalls + role:"tool"
		`{"type":"context.append_message","time":1700000002,"message":{"role":"assistant","content":"","toolCalls":[{"id":"tc-ask-1","name":"AskUserQuestion"},{"id":"tc-read-1","name":"read_file"}]}}`,
		`{"type":"context.append_message","time":1700000003,"message":{"role":"tool","toolCallId":"tc-read-1","content":"SECRET_FILE_DATA"}}`,
		`{"type":"context.append_message","time":1700000004,"message":{"role":"tool","toolCallId":"tc-ask-1","content":"{\"answers\":{\"Target env\":\"staging\"}}"}}`,
		// 2. context.append_loop_event tool.call + tool.result AND duplicate role:"tool" with same toolCallId
		`{"type":"context.append_loop_event","time":1700000005,"event":{"type":"content.part","stepUuid":"step-1","part":{"type":"text","text":"Checking options."}}}`,
		`{"type":"context.append_loop_event","time":1700000006,"event":{"type":"tool.call","stepUuid":"step-1","toolCallId":"tc-ask-2","name":"AskUserQuestion"}}`,
		`{"type":"context.append_loop_event","time":1700000007,"event":{"type":"tool.call","stepUuid":"step-1","toolCallId":"tc-shell-2","name":"shell"}}`,
		`{"type":"context.append_loop_event","time":1700000008,"event":{"type":"tool.result","stepUuid":"step-1","toolCallId":"tc-shell-2","output":"SECRET_SHELL_OUT"}}`,
		`{"type":"context.append_loop_event","time":1700000009,"event":{"type":"tool.result","stepUuid":"step-1","toolCallId":"tc-ask-2","returnValue":{"is_error":false,"output":"{\"answers\":{\"DB\":\"PostgreSQL\",\"Cache\":\"Redis\"}}"}}}`,
		`{"type":"context.append_message","time":1700000010,"message":{"role":"tool","toolCallId":"tc-ask-2","content":"{\"answers\":{\"DB\":\"PostgreSQL\",\"Cache\":\"Redis\"}}"}}`,
		// 3. Errored and cancelled AskUserQuestion results must be skipped.
		`{"type":"context.append_loop_event","time":1700000011,"event":{"type":"tool.call","stepUuid":"step-1","toolCallId":"tc-ask-err","name":"AskUserQuestion"}}`,
		`{"type":"context.append_loop_event","time":1700000012,"event":{"type":"tool.result","stepUuid":"step-1","toolCallId":"tc-ask-err","returnValue":{"is_error":true,"output":"User cancelled"}}}`,
		`{"type":"context.append_loop_event","time":1700000013,"event":{"type":"content.part","stepUuid":"step-1","part":{"type":"text","text":"Deploying now."}}}`,
		`{"type":"turn.end","time":1700000014}`,
	}, "\n") + "\n"
	writeFile(t, wirePath, wire)

	a := New(dir, "kimi")
	rec, err := a.ParseSessionFile(wirePath)
	if err != nil {
		t.Fatalf("ParseSessionFile: %v", err)
	}
	if rec.Title != "Deploy app" {
		t.Fatalf("unexpected title: %q", rec.Title)
	}
	want := []struct {
		role string
		md   string
	}{
		{"user", "Deploy app"},
		{"user", "staging"},
		{"assistant", "Checking options."},
		{"user", "Cache: Redis\nDB: PostgreSQL"},
		{"assistant", "Deploying now."},
	}
	if len(rec.Messages) != len(want) {
		t.Fatalf("expected %d messages, got %d: %+v", len(want), len(rec.Messages), rec.Messages)
	}
	for i, w := range want {
		if rec.Messages[i].Role != w.role || rec.Messages[i].Markdown != w.md {
			t.Fatalf("msg[%d] got=(role=%q md=%q) want=(role=%q md=%q)", i, rec.Messages[i].Role, rec.Messages[i].Markdown, w.role, w.md)
		}
	}
	if rec.LatestUserSeq != 4 || rec.LatestAssistantSeq != 5 {
		t.Fatalf("unexpected seqs: user=%d assistant=%d", rec.LatestUserSeq, rec.LatestAssistantSeq)
	}
}

func TestKimiV210OriginKindAndSkillPrefixGoldenFixture(t *testing.T) {
	fixturePath := filepath.Join("testdata", "wire_v210_origins.jsonl")
	a := New(t.TempDir(), "kimi")

	rec, err := a.ParseSessionFile(fixturePath)
	if err != nil {
		t.Fatalf("ParseSessionFile(%s): %v", fixturePath, err)
	}
	if rec.Title != "Audit the parser filter." {
		t.Fatalf("expected title from first real user prompt, got %q", rec.Title)
	}

	want := []struct {
		seq  int64
		role string
		md   string
	}{
		{1, "user", "Audit the parser filter."},
		{2, "assistant", "Parser filter looks clean."},
		{3, "user", "Check edge cases too."},
		{4, "assistant", "Edge cases verified."},
		{5, "user", "Summarize findings."},
		{6, "user", "Keep it brief."},
		{7, "assistant", "All checks pass."},
	}
	if len(rec.Messages) != len(want) {
		t.Fatalf("expected %d visible messages, got %d: %+v", len(want), len(rec.Messages), rec.Messages)
	}
	for i, w := range want {
		got := rec.Messages[i]
		if got.Seq != w.seq || got.Role != w.role || got.Markdown != w.md {
			t.Fatalf("msg[%d] got=(seq=%d role=%q md=%q) want=(seq=%d role=%q md=%q)",
				i, got.Seq, got.Role, got.Markdown, w.seq, w.role, w.md)
		}
	}
	if rec.LatestUserSeq != 6 || rec.LatestAssistantSeq != 7 {
		t.Fatalf("unexpected seq watermarks: user=%d assistant=%d", rec.LatestUserSeq, rec.LatestAssistantSeq)
	}
	if rec.LatestAssistantMarkdown != "All checks pass." {
		t.Fatalf("unexpected LatestAssistantMarkdown: %q", rec.LatestAssistantMarkdown)
	}
	if rec.Status != "idle" {
		t.Fatalf("expected idle after turn.end, got %q", rec.Status)
	}
}
