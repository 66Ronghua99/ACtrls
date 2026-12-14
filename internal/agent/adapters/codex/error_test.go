package codex

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseSessionFileExtractsTerminalErrorWithoutAdvancingContentSeq(t *testing.T) {
	dir := t.TempDir()
	sf := filepath.Join(dir, "rollout-err.jsonl")
	fixture := strings.Join([]string{
		`{"type":"session_meta","timestamp":"2026-12-14T10:00:00Z","payload":{"session_id":"c-err","cwd":"/tmp/repo"}}`,
		`{"type":"event_msg","timestamp":"2026-12-14T10:00:01Z","payload":{"type":"task_started"}}`,
		`{"type":"response_item","timestamp":"2026-12-14T10:00:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"run tests"}]}}`,
		`{"type":"event_msg","timestamp":"2026-12-14T10:00:30Z","payload":{"type":"error","will_retry":true,"message":"reconnecting..."}}`,
		`{"type":"event_msg","timestamp":"2026-12-14T10:01:00Z","payload":{"type":"turn_failed","error":{"message":"stream disconnected: Bearer secret_token_1234567890"}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(sf, []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}

	adp := New(dir, "codex")
	rec, err := adp.ParseSessionFile(sf)
	if err != nil {
		t.Fatalf("ParseSessionFile failed: %v", err)
	}
	if rec.Status != "error" {
		t.Fatalf("expected status=error, got %q", rec.Status)
	}
	if !strings.Contains(rec.LastError, "stream disconnected") || strings.Contains(rec.LastError, "secret_token_1234567890") {
		t.Fatalf("expected sanitized LastError, got %q", rec.LastError)
	}
	if rec.LatestAssistantSeq != 0 || len(rec.Messages) != 1 {
		t.Fatalf("expected no assistant message emitted for error, got seq=%d msgs=%+v", rec.LatestAssistantSeq, rec.Messages)
	}

	// Subsequent assistant completion recovers to idle.
	recovered := fixture +
		`{"type":"event_msg","timestamp":"2026-12-14T10:02:00Z","payload":{"type":"task_started"}}` + "\n" +
		`{"type":"response_item","timestamp":"2026-12-14T10:02:10Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}}` + "\n" +
		`{"type":"event_msg","timestamp":"2026-12-14T10:02:11Z","payload":{"type":"task_complete"}}` + "\n"
	if err := os.WriteFile(sf, []byte(recovered), 0o644); err != nil {
		t.Fatal(err)
	}
	rec2, err := adp.ParseSessionFile(sf)
	if err != nil {
		t.Fatalf("ParseSessionFile failed: %v", err)
	}
	if rec2.Status != "idle" || rec2.LastError != "" || rec2.LatestAssistantSeq != 2 {
		t.Fatalf("expected recovered idle state, got %+v", rec2)
	}
}
