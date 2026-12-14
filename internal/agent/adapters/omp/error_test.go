package omp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseSessionFileExtractsStopReasonErrorWithoutAdvancingContentSeq(t *testing.T) {
	dir := t.TempDir()
	sf := filepath.Join(dir, "session.jsonl")
	fixture := strings.Join([]string{
		`{"type":"session","id":"omp-err-1","cwd":"/tmp/repo","timestamp":"2026-12-14T10:00:00Z"}`,
		`{"type":"message","timestamp":"2026-12-14T10:00:01Z","message":{"role":"user","content":"refactor auth"}}`,
		`{"type":"message","timestamp":"2026-12-14T10:00:30Z","message":{"role":"assistant","stopReason":"error","errorMessage":"HTTP 503 Service Unavailable","content":[]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(sf, []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}

	adp := New(dir, "omp")
	rec, err := adp.ParseSessionFile(sf)
	if err != nil {
		t.Fatalf("ParseSessionFile failed: %v", err)
	}
	if rec.Status != "error" || !strings.Contains(rec.LastError, "HTTP 503 Service Unavailable") || rec.LastErrorAt == 0 {
		t.Fatalf("unexpected error state: status=%q err=%q at=%d", rec.Status, rec.LastError, rec.LastErrorAt)
	}
	if rec.LatestAssistantSeq != 0 || len(rec.Messages) != 1 {
		t.Fatalf("expected LatestAssistantSeq=0 (error stopReason must not emit message), got seq=%d msgs=%+v", rec.LatestAssistantSeq, rec.Messages)
	}

	// Recovery on subsequent assistant message.
	recovered := fixture +
		`{"type":"message","timestamp":"2026-12-14T10:01:00Z","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"refactored"}]}}` + "\n"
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
