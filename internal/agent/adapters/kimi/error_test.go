package kimi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseSessionFileExtractsTurnErrorWithoutAdvancingContentSeq(t *testing.T) {
	dir := t.TempDir()
	wf := filepath.Join(dir, "wire.jsonl")
	fixture := strings.Join([]string{
		`{"type":"turn.prompt","time":1700000000,"input":"explain this"}`,
		`{"type":"context.append_loop_event","time":1700000010,"event":{"type":"turn.error","error":{"message":"connection reset by peer"}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(wf, []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}

	adp := New(dir, "kimi")
	rec, err := adp.ParseSessionFile(wf)
	if err != nil {
		t.Fatalf("ParseSessionFile failed: %v", err)
	}
	if rec.Status != "error" || !strings.Contains(rec.LastError, "connection reset by peer") || rec.LastErrorAt != 1700000010 {
		t.Fatalf("unexpected error state: status=%q err=%q at=%d", rec.Status, rec.LastError, rec.LastErrorAt)
	}
	if rec.LatestAssistantSeq != 0 || len(rec.Messages) != 1 {
		t.Fatalf("expected LatestAssistantSeq=0 (turn.error must not create assistant message), got seq=%d msgs=%+v", rec.LatestAssistantSeq, rec.Messages)
	}

	// Recovery on subsequent assistant message.
	recovered := fixture +
		`{"type":"context.append_message","time":1700000020,"message":{"role":"assistant","content":"all good"}}` + "\n" +
		`{"type":"turn.end","time":1700000021}` + "\n"
	if err := os.WriteFile(wf, []byte(recovered), 0o644); err != nil {
		t.Fatal(err)
	}
	rec2, err := adp.ParseSessionFile(wf)
	if err != nil {
		t.Fatalf("ParseSessionFile failed: %v", err)
	}
	if rec2.Status != "idle" || rec2.LastError != "" || rec2.LatestAssistantSeq != 2 {
		t.Fatalf("expected recovered idle state, got %+v", rec2)
	}
}
