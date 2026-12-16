package adapters

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func TestCloneSessionRecordDeepCopy(t *testing.T) {
	if CloneSessionRecord(nil) != nil {
		t.Fatal("expected nil clone for nil record")
	}
	orig := &SessionRecord{
		AgentType:               "codex",
		SessionID:               "s1",
		Title:                   "Hello",
		ProjectPath:             "/tmp/proj",
		FilePath:                "/tmp/s1.jsonl",
		Status:                  "idle",
		UpdatedAt:               100,
		LatestUserSeq:           1,
		LatestAssistantSeq:      2,
		LatestAssistantMarkdown: "hi",
		Messages: []protocol.ContentMessage{
			{Seq: 1, Role: "user", Markdown: "hello"},
			{Seq: 2, Role: "assistant", Markdown: "hi"},
		},
	}

	cp := CloneSessionRecord(orig)
	cp.Title = "Mutated"
	cp.Status = "running"
	cp.Messages[0].Markdown = "tampered"
	cp.Messages = append(cp.Messages, protocol.ContentMessage{Seq: 3, Role: "user", Markdown: "extra"})

	if orig.Title != "Hello" || orig.Status != "idle" {
		t.Fatalf("scalar fields mutated: %+v", orig)
	}
	if len(orig.Messages) != 2 || orig.Messages[0].Markdown != "hello" {
		t.Fatalf("Messages slice mutated: %+v", orig.Messages)
	}
}

func TestFileStatKeyAndSnapshot(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "a.jsonl")
	if err := os.WriteFile(f, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(f)
	if err != nil {
		t.Fatal(err)
	}
	k, ok := NewFileStatKey(dir+string(filepath.Separator)+"."+string(filepath.Separator)+"a.jsonl", fi)
	if !ok {
		t.Fatal("expected regular file to produce valid FileStatKey")
	}
	if k.Path != filepath.Clean(f) || k.Size != 5 || k.ModTimeUnixNano != fi.ModTime().UnixNano() {
		t.Fatalf("unexpected key: %+v", k)
	}

	snap := SnapshotFileStat(fi)
	if !snap.Exists || snap.Size != 5 || snap.ModTimeUnixNano != fi.ModTime().UnixNano() {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := NewFileStatKey(dir, dirInfo); ok {
		t.Fatal("expected directory to be rejected by NewFileStatKey")
	}
	if SnapshotFileStat(dirInfo).Exists {
		t.Fatal("expected directory to yield Exists=false in SnapshotFileStat")
	}
	if _, ok := NewFileStatKey(f, nil); ok {
		t.Fatal("expected nil FileInfo to return false")
	}
	if SnapshotFileStat(nil).Exists {
		t.Fatal("expected nil FileInfo to yield Exists=false")
	}
}

func TestFileParseCacheOperationsAndConcurrency(t *testing.T) {
	var c FileParseCache[int]
	if c.Len() != 0 {
		t.Fatalf("expected empty zero-value cache, got %d", c.Len())
	}
	if _, ok := c.Get("/tmp/missing"); ok {
		t.Fatal("expected miss on zero-value cache")
	}
	c.Delete("/tmp/missing")
	c.Prune(map[string]struct{}{})
	c.Clear()

	c.Set("/tmp/a/../a.jsonl", 1)
	c.Set("/tmp/b.jsonl", 2)
	if v, ok := c.Get("/tmp/a.jsonl"); !ok || v != 1 {
		t.Fatalf("expected cleaned path hit=1, got %d (ok=%v)", v, ok)
	}
	if c.Len() != 2 {
		t.Fatalf("expected len=2, got %d", c.Len())
	}

	c.Prune(map[string]struct{}{filepath.Clean("/tmp/a.jsonl"): {}})
	if c.Len() != 1 {
		t.Fatalf("expected len=1 after prune, got %d", c.Len())
	}
	if _, ok := c.Get("/tmp/b.jsonl"); ok {
		t.Fatal("expected /tmp/b.jsonl pruned")
	}

	c.Clear()
	if c.Len() != 0 {
		t.Fatalf("expected len=0 after clear, got %d", c.Len())
	}

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			p := filepath.Join("/tmp", "s", string(rune('a'+id))+".jsonl")
			for i := range 100 {
				c.Set(p, i)
				_, _ = c.Get(p)
				if i%10 == 0 {
					c.Prune(map[string]struct{}{filepath.Clean(p): {}})
				}
				if i%25 == 0 {
					c.Delete(p)
				}
			}
		}(g)
	}
	wg.Wait()
}
