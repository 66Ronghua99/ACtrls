package watcher

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/adapters"
	"github.com/fsnotify/fsnotify"
)

const (
	maxWatchDepth  = 6
	maxWatchedDirs = 2048
)

// runWatchLoop registers fsnotify watches before the initial baseline scan, then
// services fallback ticker, debounced scan, event, and error channels until ctx
// is cancelled. The onScan callback receives baseline=true for the initial scan.
func (m *Manager) runWatchLoop(ctx context.Context, debounceInterval time.Duration, onScan func(ctx context.Context, baseline bool)) error {
	// 1. Register fsnotify watches BEFORE the initial baseline scan so changes
	// written while the baseline scan completes are never missed in the gap.
	roots := m.collectWatchRoots()
	extraFiles := m.collectExtraWatchFiles()
	extraParentNames := buildExtraParentFilters(extraFiles)
	watched := make(map[string]struct{})
	watchedExtra := make(map[string]struct{})

	fw, err := fsnotify.NewWatcher()
	if err == nil {
		defer fw.Close()
		for _, root := range roots {
			m.addWatchTree(fw, root, roots, watched)
		}
		syncExtraWatchFiles(fw, extraFiles, watched, watchedExtra)
	}

	// 2. Initial baseline scan so existing sessions never flood unread badges.
	onScan(ctx, true)

	if debounceInterval <= 0 {
		debounceInterval = fsDebounceInterval
	}
	fallbackInterval := m.fallbackInterval
	if fallbackInterval <= 0 {
		fallbackInterval = fallbackScanInterval
	}

	ticker := time.NewTicker(fallbackInterval)
	defer ticker.Stop()

	var debounceTimer *time.Timer
	var debounceC <-chan time.Time
	defer func() {
		if debounceTimer != nil {
			debounceTimer.Stop()
		}
	}()
	triggerDebounce := func() {
		if debounceTimer == nil {
			debounceTimer = time.NewTimer(debounceInterval)
			debounceC = debounceTimer.C
		} else {
			debounceTimer.Reset(debounceInterval)
		}
	}

	var eventsCh chan fsnotify.Event
	var errorsCh chan error
	if fw != nil {
		eventsCh = fw.Events
		errorsCh = fw.Errors
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if fw != nil {
				m.syncWatchTrees(fw, roots, watched)
				syncExtraWatchFiles(fw, extraFiles, watched, watchedExtra)
			}
			onScan(ctx, false)
		case <-debounceC:
			debounceTimer = nil
			debounceC = nil
			onScan(ctx, false)
		case ev, ok := <-eventsCh:
			if !ok {
				eventsCh = nil
				continue
			}
			cleanName := filepath.Clean(ev.Name)
			_, underNormalRoot := minDepthUnderRoots(cleanName, roots)
			if !underNormalRoot {
				if !matchesExtraWatchEvent(cleanName, extraParentNames) {
					continue
				}
				if ev.Has(fsnotify.Create) {
					if info, statErr := os.Lstat(cleanName); statErr == nil && !info.IsDir() {
						if _, exists := watchedExtra[cleanName]; !exists {
							if addErr := fw.Add(cleanName); addErr == nil {
								watchedExtra[cleanName] = struct{}{}
							}
						}
					}
				}
				if ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename) {
					if _, exists := watchedExtra[cleanName]; exists {
						_ = fw.Remove(cleanName)
						delete(watchedExtra, cleanName)
					}
				}
				if ev.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename) != 0 {
					triggerDebounce()
				}
				continue
			}
			if ev.Has(fsnotify.Create) {
				if info, statErr := os.Lstat(cleanName); statErr == nil && info.IsDir() {
					m.addWatchTree(fw, cleanName, roots, watched)
				}
			}
			if ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename) {
				pruneWatchedDir(fw, cleanName, watched)
			}
			if ev.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename) != 0 {
				triggerDebounce()
			}
		case _, ok := <-errorsCh:
			if !ok {
				errorsCh = nil
				continue
			}
			if fw != nil {
				m.resyncWatchTrees(fw, roots, watched)
				resyncExtraWatchFiles(fw, extraFiles, watched, watchedExtra)
			}
			triggerDebounce()
		}
	}
}

func (m *Manager) collectWatchRoots() []string {
	seen := make(map[string]struct{})
	var roots []string
	for _, a := range m.adapters {
		for _, r := range a.WatchRoots() {
			r = strings.TrimSpace(r)
			if r == "" {
				continue
			}
			clean := filepath.Clean(r)
			if _, ok := seen[clean]; ok {
				continue
			}
			seen[clean] = struct{}{}
			roots = append(roots, clean)
		}
	}
	sort.Strings(roots)
	return roots
}

func (m *Manager) collectExtraWatchFiles() []string {
	seen := make(map[string]struct{})
	var files []string
	for _, a := range m.adapters {
		provider, ok := a.(adapters.ExtraWatchFilesProvider)
		if !ok {
			continue
		}
		for _, f := range provider.ExtraWatchFiles() {
			f = strings.TrimSpace(f)
			if f == "" {
				continue
			}
			clean := filepath.Clean(f)
			if _, exists := seen[clean]; exists {
				continue
			}
			seen[clean] = struct{}{}
			files = append(files, clean)
		}
	}
	sort.Strings(files)
	return files
}

func buildExtraParentFilters(extraFiles []string) map[string]map[string]struct{} {
	filters := make(map[string]map[string]struct{})
	for _, f := range extraFiles {
		parent := filepath.Dir(f)
		base := filepath.Base(f)
		if filters[parent] == nil {
			filters[parent] = make(map[string]struct{})
		}
		filters[parent][base] = struct{}{}
		if strings.HasSuffix(base, ".db") {
			filters[parent][base+"-wal"] = struct{}{}
			filters[parent][base+"-shm"] = struct{}{}
			filters[parent][base+"-journal"] = struct{}{}
		}
	}
	return filters
}

func matchesExtraWatchEvent(cleanPath string, parentFilters map[string]map[string]struct{}) bool {
	if len(parentFilters) == 0 {
		return false
	}
	parent := filepath.Dir(cleanPath)
	allowed, ok := parentFilters[parent]
	if !ok {
		return false
	}
	_, match := allowed[filepath.Base(cleanPath)]
	return match
}

func syncExtraWatchFiles(fw *fsnotify.Watcher, extraFiles []string, watchedDirs, watchedExtra map[string]struct{}) {
	if fw == nil || len(extraFiles) == 0 {
		return
	}
	for p := range watchedExtra {
		if _, err := os.Stat(p); err != nil {
			_ = fw.Remove(p)
			delete(watchedExtra, p)
		}
	}
	for _, f := range extraFiles {
		parent := filepath.Dir(f)
		if info, err := os.Stat(parent); err == nil && info.IsDir() {
			_, inDirs := watchedDirs[parent]
			_, inExtra := watchedExtra[parent]
			if !inDirs && !inExtra {
				if addErr := fw.Add(parent); addErr == nil {
					watchedExtra[parent] = struct{}{}
				}
			}
		}
		if info, err := os.Stat(f); err == nil && !info.IsDir() {
			if _, exists := watchedExtra[f]; !exists {
				if addErr := fw.Add(f); addErr == nil {
					watchedExtra[f] = struct{}{}
				}
			}
		}
	}
}

func resyncExtraWatchFiles(fw *fsnotify.Watcher, extraFiles []string, watchedDirs, watchedExtra map[string]struct{}) {
	if fw == nil {
		return
	}
	for p := range watchedExtra {
		_ = fw.Remove(p)
		delete(watchedExtra, p)
	}
	syncExtraWatchFiles(fw, extraFiles, watchedDirs, watchedExtra)
}

func (m *Manager) shouldWatchDir(cleanDir string) bool {
	matchedAny := false
	for _, a := range m.adapters {
		for _, rawRoot := range a.WatchRoots() {
			root := filepath.Clean(strings.TrimSpace(rawRoot))
			if root == "" {
				continue
			}
			rel, err := filepath.Rel(root, cleanDir)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				continue
			}
			matchedAny = true
			filter, ok := a.(adapters.WatchDirFilter)
			if !ok || filter.ShouldWatchDir(root, cleanDir) {
				return true
			}
		}
	}
	return !matchedAny
}

func minDepthUnderRoots(dir string, roots []string) (int, bool) {
	cleanDir := filepath.Clean(dir)
	best := -1
	for _, root := range roots {
		rel, err := filepath.Rel(root, cleanDir)
		if err != nil {
			continue
		}
		if rel == "." {
			return 0, true
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		depth := strings.Count(rel, string(filepath.Separator)) + 1
		if best == -1 || depth < best {
			best = depth
		}
	}
	if best < 0 {
		return 0, false
	}
	return best, true
}

func (m *Manager) addWatchTree(fw *fsnotify.Watcher, startDir string, roots []string, watched map[string]struct{}) {
	addWatchTreeWithFilter(fw, startDir, roots, watched, m.shouldWatchDir)
}

func addWatchTreeWithFilter(fw *fsnotify.Watcher, startDir string, roots []string, watched map[string]struct{}, allowDir func(string) bool) {
	if fw == nil || len(watched) >= maxWatchedDirs {
		return
	}
	cleanStart := filepath.Clean(startDir)
	info, err := os.Lstat(cleanStart)
	if err != nil || !info.IsDir() {
		return
	}
	_ = filepath.WalkDir(cleanStart, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d == nil {
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		cleanPath := filepath.Clean(path)
		depth, under := minDepthUnderRoots(cleanPath, roots)
		if !under || depth > maxWatchDepth {
			return filepath.SkipDir
		}
		if allowDir != nil && !allowDir(cleanPath) {
			return filepath.SkipDir
		}
		if _, exists := watched[cleanPath]; exists {
			return nil
		}
		if len(watched) >= maxWatchedDirs {
			return fs.SkipAll
		}
		if addErr := fw.Add(cleanPath); addErr == nil {
			watched[cleanPath] = struct{}{}
		}
		return nil
	})
}

func pruneWatchedDir(fw *fsnotify.Watcher, path string, watched map[string]struct{}) {
	clean := filepath.Clean(path)
	prefix := clean + string(filepath.Separator)
	for p := range watched {
		if p == clean || strings.HasPrefix(p, prefix) {
			_ = fw.Remove(p)
			delete(watched, p)
		}
	}
}

func pruneMissingWatched(fw *fsnotify.Watcher, watched map[string]struct{}) {
	if fw == nil {
		return
	}
	for p := range watched {
		info, err := os.Stat(p)
		if err != nil || !info.IsDir() {
			_ = fw.Remove(p)
			delete(watched, p)
		}
	}
}

func (m *Manager) syncWatchTrees(fw *fsnotify.Watcher, roots []string, watched map[string]struct{}) {
	syncWatchTreesWithFilter(fw, roots, watched, m.shouldWatchDir)
}

func syncWatchTreesWithFilter(fw *fsnotify.Watcher, roots []string, watched map[string]struct{}, allowDir func(string) bool) {
	if fw == nil {
		return
	}
	pruneMissingWatched(fw, watched)
	for _, root := range roots {
		addWatchTreeWithFilter(fw, root, roots, watched, allowDir)
	}
}

func (m *Manager) resyncWatchTrees(fw *fsnotify.Watcher, roots []string, watched map[string]struct{}) {
	resyncWatchTreesWithFilter(fw, roots, watched, m.shouldWatchDir)
}

func resyncWatchTreesWithFilter(fw *fsnotify.Watcher, roots []string, watched map[string]struct{}, allowDir func(string) bool) {
	if fw == nil {
		return
	}
	for p := range watched {
		_ = fw.Remove(p)
		delete(watched, p)
	}
	for _, root := range roots {
		addWatchTreeWithFilter(fw, root, roots, watched, allowDir)
	}
}
