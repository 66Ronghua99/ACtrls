package adapters

import (
	"os"
	"path/filepath"
	"slices"
	"sync"
)

// FileStatKey identifies a specific on-disk version of a regular file using
// its cleaned path, byte size, and nanosecond modification timestamp.
type FileStatKey struct {
	Path            string
	Size            int64
	ModTimeUnixNano int64
}

// NewFileStatKey builds a FileStatKey from filePath and info.
// It returns false if info is nil or does not describe a regular file.
func NewFileStatKey(filePath string, info os.FileInfo) (FileStatKey, bool) {
	if info == nil || !info.Mode().IsRegular() {
		return FileStatKey{}, false
	}
	return FileStatKey{
		Path:            filepath.Clean(filePath),
		Size:            info.Size(),
		ModTimeUnixNano: info.ModTime().UnixNano(),
	}, true
}

// FileStatSnapshot captures the presence, byte size, and nanosecond
// modification timestamp of an optional companion regular file.
type FileStatSnapshot struct {
	Exists          bool
	Size            int64
	ModTimeUnixNano int64
}

// SnapshotFileStat creates a FileStatSnapshot from info.
// A nil or non-regular FileInfo yields Exists=false.
func SnapshotFileStat(info os.FileInfo) FileStatSnapshot {
	if info == nil || !info.Mode().IsRegular() {
		return FileStatSnapshot{}
	}
	return FileStatSnapshot{
		Exists:          true,
		Size:            info.Size(),
		ModTimeUnixNano: info.ModTime().UnixNano(),
	}
}

// CloneSessionRecord returns a defensive deep copy of rec (including a cloned
// Messages slice) so callers and metadata overlays never mutate cached entries.
func CloneSessionRecord(rec *SessionRecord) *SessionRecord {
	if rec == nil {
		return nil
	}
	cp := *rec
	cp.Messages = slices.Clone(rec.Messages)
	return &cp
}

// FileParseCache is a nil-safe, thread-safe map of cleaned file paths to
// immutable cached parse values. Callers must never perform disk I/O or JSON
// parsing while holding the cache lock, and must treat stored values as
// immutable after calling Set.
type FileParseCache[T any] struct {
	mu      sync.RWMutex
	entries map[string]T
}

// Get returns the cached value for path, if any.
func (c *FileParseCache[T]) Get(path string) (T, bool) {
	clean := filepath.Clean(path)
	c.mu.RLock()
	v, ok := c.entries[clean]
	c.mu.RUnlock()
	return v, ok
}

// Set stores an immutable cached value for path.
func (c *FileParseCache[T]) Set(path string, val T) {
	clean := filepath.Clean(path)
	c.mu.Lock()
	if c.entries == nil {
		c.entries = make(map[string]T)
	}
	c.entries[clean] = val
	c.mu.Unlock()
}

// Delete removes any cached entry for path.
func (c *FileParseCache[T]) Delete(path string) {
	clean := filepath.Clean(path)
	c.mu.Lock()
	delete(c.entries, clean)
	c.mu.Unlock()
}

// Prune removes every cached entry whose cleaned path is not in seen.
// All keys in seen must already be cleaned with filepath.Clean.
func (c *FileParseCache[T]) Prune(seen map[string]struct{}) {
	c.mu.Lock()
	if len(seen) == 0 {
		c.entries = nil
		c.mu.Unlock()
		return
	}
	for k := range c.entries {
		if _, ok := seen[k]; !ok {
			delete(c.entries, k)
		}
	}
	c.mu.Unlock()
}

// Clear removes all cached entries and releases the underlying map.
func (c *FileParseCache[T]) Clear() {
	c.mu.Lock()
	c.entries = nil
	c.mu.Unlock()
}

// Len returns the number of entries currently stored in the cache.
func (c *FileParseCache[T]) Len() int {
	c.mu.RLock()
	n := len(c.entries)
	c.mu.RUnlock()
	return n
}
