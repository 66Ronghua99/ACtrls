package watcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/adapters"
	"github.com/fsnotify/fsnotify"
)

type watchTreeStubAdapter struct {
	*stubRewindAdapter
	extraFiles []string
	skipDirs   map[string]bool
}

func (a *watchTreeStubAdapter) ExtraWatchFiles() []string {
	return a.extraFiles
}

func (a *watchTreeStubAdapter) ShouldWatchDir(_ string, dir string) bool {
	return !a.skipDirs[filepath.Clean(dir)]
}

func newWatchTreeTestWatcher(t *testing.T) *fsnotify.Watcher {
	t.Helper()
	fw, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fw.Close() })
	return fw
}

func TestBuildExtraParentFiltersAndMatchesExtraWatchEvent(t *testing.T) {
	base := filepath.Join(string(filepath.Separator), "data")
	dbFile := filepath.Join(base, "agy", "conversation_summaries.db")
	jsonlFile := filepath.Join(base, "codex", "history.jsonl")

	filters := buildExtraParentFilters([]string{dbFile, jsonlFile})

	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		p := dbFile + suffix
		if !matchesExtraWatchEvent(p, filters) {
			t.Fatalf("expected SQLite sidecar event %q to match", p)
		}
	}
	if !matchesExtraWatchEvent(jsonlFile, filters) {
		t.Fatalf("expected extra file %q to match", jsonlFile)
	}
	for _, p := range []string{
		jsonlFile + "-wal",
		filepath.Join(base, "agy", "other.db-wal"),
		filepath.Join(base, "agy", "notes.txt"),
		filepath.Join(base, "agy", "sub", "conversation_summaries.db-wal"),
		filepath.Join(base, "conversation_summaries.db-wal"),
	} {
		if matchesExtraWatchEvent(p, filters) {
			t.Fatalf("unexpected extra watch match for %q", p)
		}
	}
	if matchesExtraWatchEvent(dbFile+"-wal", nil) {
		t.Fatal("expected empty filter map to reject events")
	}
}

func TestAddWatchTreeWithFilterEnforcesDepthAndDirFilter(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "d1", "d2", "d3", "d4", "d5", "d6", "d7", "d8")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	pruned := filepath.Join(root, "pruned")
	if err := os.MkdirAll(filepath.Join(pruned, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}

	fw := newWatchTreeTestWatcher(t)
	roots := []string{filepath.Clean(root)}
	watched := make(map[string]struct{})
	addWatchTreeWithFilter(fw, root, roots, watched, func(dir string) bool {
		return dir != pruned && !strings.HasPrefix(dir, pruned+string(filepath.Separator))
	})

	for i := 0; i <= maxWatchDepth; i++ {
		parts := []string{root}
		for d := 1; d <= i; d++ {
			parts = append(parts, fmt.Sprintf("d%d", d))
		}
		p := filepath.Clean(filepath.Join(parts...))
		if _, ok := watched[p]; !ok {
			t.Fatalf("expected depth %d dir %q to be watched", i, p)
		}
	}
	for _, p := range []string{
		filepath.Join(root, "d1", "d2", "d3", "d4", "d5", "d6", "d7"),
		nested,
		pruned,
		filepath.Join(pruned, "sub"),
	} {
		if _, ok := watched[p]; ok {
			t.Fatalf("expected %q to be skipped", p)
		}
	}
}

func TestAddWatchTreeWithFilterEnforcesMaxWatchedDirs(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	fw := newWatchTreeTestWatcher(t)
	roots := []string{filepath.Clean(root)}

	full := make(map[string]struct{}, maxWatchedDirs)
	for i := 0; i < maxWatchedDirs; i++ {
		full[filepath.Join(string(filepath.Separator), "existing", fmt.Sprintf("dir-%d", i))] = struct{}{}
	}
	addWatchTreeWithFilter(fw, root, roots, full, nil)
	if _, ok := full[filepath.Clean(root)]; ok {
		t.Fatal("expected no additions when watched map is already at maxWatchedDirs")
	}

	partial := make(map[string]struct{}, maxWatchedDirs)
	for i := 0; i < maxWatchedDirs-1; i++ {
		partial[filepath.Join(string(filepath.Separator), "existing", fmt.Sprintf("dir-%d", i))] = struct{}{}
	}
	addWatchTreeWithFilter(fw, root, roots, partial, nil)
	if len(partial) != maxWatchedDirs {
		t.Fatalf("expected watch cap %d to be enforced mid-walk, got %d", maxWatchedDirs, len(partial))
	}
	if _, ok := partial[filepath.Clean(root)]; !ok {
		t.Fatal("expected root itself to occupy the final watch slot")
	}
}

func TestCollectWatchRootsExtraFilesAndShouldWatchDir(t *testing.T) {
	rootA := filepath.Join(string(filepath.Separator), "sessions", "a")
	rootB := filepath.Join(string(filepath.Separator), "sessions", "b")
	extraA := filepath.Join(rootA, "..", "state.db")
	extraB := filepath.Join(rootB, "index.jsonl")
	prunedDir := filepath.Join(rootB, "cache")

	mgr := &Manager{
		adapters: map[string]adapters.AgentAdapter{
			"b": &watchTreeStubAdapter{
				stubRewindAdapter: &stubRewindAdapter{name: "b", watchRoots: []string{"  " + rootB + " ", "", rootB}},
				extraFiles:        []string{extraB, "  " + extraB},
				skipDirs:          map[string]bool{prunedDir: true},
			},
			"a": &watchTreeStubAdapter{
				stubRewindAdapter: &stubRewindAdapter{name: "a", watchRoots: []string{rootA, rootA + string(filepath.Separator) + "."}},
				extraFiles:        []string{extraA},
			},
		},
	}

	wantRoots := []string{filepath.Clean(rootA), filepath.Clean(rootB)}
	if got := mgr.collectWatchRoots(); !reflect.DeepEqual(got, wantRoots) {
		t.Fatalf("collectWatchRoots() = %v, want %v", got, wantRoots)
	}
	wantExtra := []string{filepath.Clean(extraB), filepath.Clean(extraA)}
	if got := mgr.collectExtraWatchFiles(); !reflect.DeepEqual(got, wantExtra) {
		t.Fatalf("collectExtraWatchFiles() = %v, want %v", got, wantExtra)
	}

	if !mgr.shouldWatchDir(filepath.Clean(filepath.Join(rootA, "any"))) {
		t.Fatal("expected unfiltered adapter dir to be watched")
	}
	if mgr.shouldWatchDir(filepath.Clean(prunedDir)) {
		t.Fatal("expected filtered adapter dir to be pruned")
	}
	if !mgr.shouldWatchDir(filepath.Clean(filepath.Join(rootB, "kept"))) {
		t.Fatal("expected non-pruned filtered adapter dir to be watched")
	}
	if !mgr.shouldWatchDir(filepath.Clean(filepath.Join(string(filepath.Separator), "outside", "dir"))) {
		t.Fatal("expected path outside all watch roots to default to watched")
	}
}

func TestSyncAndResyncExtraWatchFiles(t *testing.T) {
	root := t.TempDir()
	externalDir := filepath.Join(t.TempDir(), "external")
	if err := os.MkdirAll(externalDir, 0o755); err != nil {
		t.Fatal(err)
	}
	externalDB := filepath.Join(externalDir, "state.db")
	if err := os.WriteFile(externalDB, []byte("db"), 0o644); err != nil {
		t.Fatal(err)
	}
	inRootFile := filepath.Join(root, "in-root.db")
	if err := os.WriteFile(inRootFile, []byte("db"), 0o644); err != nil {
		t.Fatal(err)
	}
	missingDB := filepath.Join(externalDir, "missing.db")

	fw := newWatchTreeTestWatcher(t)
	watchedDirs := map[string]struct{}{filepath.Clean(root): {}}
	watchedExtra := make(map[string]struct{})
	extraFiles := []string{externalDB, inRootFile, missingDB}

	syncExtraWatchFiles(fw, extraFiles, watchedDirs, watchedExtra)
	if _, ok := watchedExtra[filepath.Clean(externalDir)]; !ok {
		t.Fatal("expected external parent dir to be watched")
	}
	if _, ok := watchedExtra[externalDB]; !ok {
		t.Fatal("expected external DB file to be watched")
	}
	if _, ok := watchedExtra[inRootFile]; !ok {
		t.Fatal("expected in-root extra file to be watched")
	}
	if _, ok := watchedExtra[filepath.Clean(root)]; ok {
		t.Fatal("expected dir already in watchedDirs not to be duplicated in watchedExtra")
	}
	if _, ok := watchedExtra[missingDB]; ok {
		t.Fatal("expected missing extra file not to be watched")
	}

	if err := os.Remove(externalDB); err != nil {
		t.Fatal(err)
	}
	syncExtraWatchFiles(fw, extraFiles, watchedDirs, watchedExtra)
	if _, ok := watchedExtra[externalDB]; ok {
		t.Fatal("expected removed extra file to be pruned")
	}

	if err := os.WriteFile(externalDB, []byte("db2"), 0o644); err != nil {
		t.Fatal(err)
	}
	resyncExtraWatchFiles(fw, extraFiles, watchedDirs, watchedExtra)
	if _, ok := watchedExtra[externalDB]; !ok {
		t.Fatal("expected recreated extra file to be re-watched after resync")
	}
}

func TestRunWatchLoopRegistersWatchesBeforeBaseline(t *testing.T) {
	root := t.TempDir()
	mgr := &Manager{
		adapters: map[string]adapters.AgentAdapter{
			"stub": &stubRewindAdapter{name: "stub", watchRoots: []string{root}},
		},
		fallbackInterval: time.Hour,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	var calls []bool
	done := make(chan error, 1)
	go func() {
		done <- mgr.runWatchLoop(ctx, 30*time.Millisecond, func(scanCtx context.Context, baseline bool) {
			mu.Lock()
			calls = append(calls, baseline)
			mu.Unlock()
			if baseline {
				// Create a file during the baseline callback. If watches were registered
				// first, fsnotify will emit an event and trigger a debounced rescan.
				_ = os.WriteFile(filepath.Join(root, "created-during-baseline.jsonl"), []byte("{}\n"), 0o644)
			}
		})
	}()

	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		snapshot := append([]bool(nil), calls...)
		mu.Unlock()
		if len(snapshot) >= 2 && snapshot[0] {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected debounced rescan after baseline file creation, got calls %v", snapshot)
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runWatchLoop did not exit after context cancellation")
	}
}
