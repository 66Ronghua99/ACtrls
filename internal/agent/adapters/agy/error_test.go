package agy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseSessionFileExtractsTerminalErrorWithoutAdvancingContentSeq(t *testing.T) {
	brainRoot := t.TempDir()
	logsDir := filepath.Join(brainRoot, "conv-net-err", ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tp := filepath.Join(logsDir, "transcript.jsonl")
	fixture := strings.Join([]string{
		`{"type":"USER_INPUT","content":"hello","project_path":"/tmp/repo","created_at":"2026-12-14T10:00:00Z"}`,
		`{"type":"PLANNER_RESPONSE","content":"first reply","created_at":"2026-12-14T10:00:05Z"}`,
		`{"type":"USER_INPUT","content":"next step","created_at":"2026-12-14T10:01:00Z"}`,
		`{"type":"ERROR_MESSAGE","content":"API error (attempt 8/8): Post https://api.example.com?key=AIzaSySecretKey1234567890123: EOF","created_at":"2026-12-14T10:02:00Z"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(tp, []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}

	adp := New(brainRoot, "agy")
	rec, err := adp.ParseSessionFile(tp)
	if err != nil {
		t.Fatalf("ParseSessionFile failed: %v", err)
	}
	if rec.Status != "error" {
		t.Fatalf("expected status=error, got %q", rec.Status)
	}
	if !strings.Contains(rec.LastError, "API error (attempt 8/8)") || !strings.Contains(rec.LastError, "EOF") {
		t.Fatalf("unexpected LastError: %q", rec.LastError)
	}
	if strings.Contains(rec.LastError, "AIzaSySecretKey") {
		t.Fatalf("expected API key redacted in LastError, got %q", rec.LastError)
	}
	if rec.LastErrorAt == 0 {
		t.Fatalf("expected non-zero LastErrorAt")
	}
	// Content-Only Sync invariant: ERROR_MESSAGE must not appear in Messages or advance LatestAssistantSeq.
	if len(rec.Messages) != 3 {
		t.Fatalf("expected 3 content messages (no error message), got %d: %+v", len(rec.Messages), rec.Messages)
	}
	if rec.LatestAssistantSeq != 2 || rec.LatestAssistantMarkdown != "first reply" {
		t.Fatalf("expected LatestAssistantSeq=2 ('first reply'), got seq=%d md=%q", rec.LatestAssistantSeq, rec.LatestAssistantMarkdown)
	}

	// Appending a subsequent assistant reply recovers the session back to idle and clears LastError.
	recovered := fixture + `{"type":"PLANNER_RESPONSE","content":"recovered reply","created_at":"2026-12-14T10:03:00Z"}` + "\n"
	if err := os.WriteFile(tp, []byte(recovered), 0o644); err != nil {
		t.Fatal(err)
	}
	rec2, err := adp.ParseSessionFile(tp)
	if err != nil {
		t.Fatalf("ParseSessionFile recovered failed: %v", err)
	}
	if rec2.Status != "idle" || rec2.LastError != "" || rec2.LastErrorAt != 0 {
		t.Fatalf("expected recovered idle status and cleared error, got status=%q err=%q at=%d", rec2.Status, rec2.LastError, rec2.LastErrorAt)
	}
	if rec2.LatestAssistantSeq != 4 || rec2.LatestAssistantMarkdown != "recovered reply" {
		t.Fatalf("expected LatestAssistantSeq=4, got %d", rec2.LatestAssistantSeq)
	}
}
