package files

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

const (
	MaxFileReadBytes          = 1 << 20 // 1 MiB
	DefaultContextEmbedBytes  = 64 << 10
	MaxGitDiffBytes           = 512 << 10
	MaxDirListEntries         = 500
	MaxSearchInspectedEntries = 5000
	DefaultSearchLimit        = 30
	MaxSearchLimit            = 50

	binaryProbeBytes  = 8192
	maxGitStderrBytes = 8 << 10
)

// ContextFile describes a validated, read-only project file prepared for prompt context injection.
type ContextFile struct {
	RelPath   string
	AbsPath   string
	URI       string
	MIMEType  string
	StartLine int
	EndLine   int
	Mode      string // "embedded" | "link"
	Content   string
	SizeBytes int64
}

var defaultIgnoredDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	".venv":        true,
	"__pycache__":  true,
}

type Service struct {
	guard       *guard.Guard
	secretGlobs []string
}

func NewService(g *guard.Guard, secretGlobs []string) *Service {
	globs := make([]string, 0, len(secretGlobs))
	for _, pat := range secretGlobs {
		pat = strings.ToLower(strings.TrimSpace(pat))
		if pat != "" {
			globs = append(globs, pat)
		}
	}
	return &Service{
		guard:       g,
		secretGlobs: globs,
	}
}

func (s *Service) resolveSafePath(projectPath, target string) (string, string, *protocol.RPCError) {
	if s.guard == nil {
		return "", "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "guard not configured"}
	}
	if strings.TrimSpace(projectPath) == "" {
		return "", "", &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "project path is required"}
	}
	if !filepath.IsAbs(strings.TrimSpace(projectPath)) {
		return "", "", &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "project path must be absolute"}
	}
	if !s.guard.IsPathAllowed(projectPath) {
		return "", "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project outside allowed roots"}
	}
	absProj := filepath.Clean(strings.TrimSpace(projectPath))

	projReal, err := filepath.EvalSymlinks(absProj)
	if err != nil {
		return "", "", &protocol.RPCError{Code: protocol.ErrNotFound, Message: "project not found"}
	}
	projReal = filepath.Clean(projReal)
	if projReal == string(filepath.Separator) {
		return "", "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "filesystem root cannot be opened as a project"}
	}
	if !s.guard.IsPathAllowed(projReal) {
		return "", "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project outside allowed roots"}
	}
	matchedRoot, ok := s.matchingAllowedRoot(projReal)
	if !ok {
		return "", "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project outside allowed roots"}
	}
	if s.hasSecretProjectPath(absProj, projReal, matchedRoot) {
		return "", "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "accessing secret paths is blocked"}
	}
	projInfo, err := os.Stat(projReal)
	if err != nil {
		return "", "", &protocol.RPCError{Code: protocol.ErrNotFound, Message: "project not found"}
	}
	if !projInfo.IsDir() {
		return "", "", &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "project path is not a directory"}
	}

	if target == "" || target == "." {
		return projReal, projReal, nil
	}

	var candidate string
	if filepath.IsAbs(target) {
		candidate = filepath.Clean(target)
	} else {
		candidate = filepath.Join(projReal, target)
		if !isWithinDir(candidate, projReal) {
			return "", "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "path escapes project directory"}
		}
	}
	if config.IsSensitivePath(candidate) {
		return "", "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "accessing sensitive paths is blocked"}
	}

	realTarget, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		if filepath.IsAbs(target) && !isWithinDir(candidate, projReal) && !isWithinDir(candidate, absProj) {
			return "", "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "path escapes project directory"}
		}
		if errors.Is(err, os.ErrPermission) {
			return "", "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "path permission denied"}
		}
		return "", "", &protocol.RPCError{Code: protocol.ErrNotFound, Message: "path not found"}
	}
	realTarget = filepath.Clean(realTarget)
	if !isWithinDir(realTarget, projReal) {
		return "", "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "path escapes project directory"}
	}
	if !s.guard.IsPathAllowed(realTarget) {
		return "", "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "path outside allowed roots"}
	}
	return projReal, realTarget, nil
}

func isWithinDir(path, dir string) bool {
	if path == dir {
		return true
	}
	sep := string(filepath.Separator)
	if dir == sep {
		return strings.HasPrefix(path, sep)
	}
	return strings.HasPrefix(path, dir+sep)
}

func (s *Service) matchingAllowedRoot(resolved string) (string, bool) {
	best := ""
	for _, root := range s.guard.AllowedRoots() {
		if isWithinDir(resolved, root) && len(root) > len(best) {
			best = root
		}
	}
	return best, best != ""
}

// hasSecretProjectPath checks whether any path segment between the matching
// allowed root and either the resolved project path or the requested project
// path matches secretGlobs (blocking e.g. project_path="/allowed/proj/credentials"
// or "/allowed/.envdir").
func (s *Service) hasSecretProjectPath(absProj, projReal, matchedRoot string) bool {
	relReal, err := filepath.Rel(matchedRoot, projReal)
	if err != nil || s.hasSecretSegment(relReal) {
		return true
	}
	if isWithinDir(absProj, matchedRoot) {
		relReq, err := filepath.Rel(matchedRoot, absProj)
		if err != nil || s.hasSecretSegment(relReq) {
			return true
		}
		return false
	}
	// Handle symlinked ancestors above matchedRoot (e.g. /var -> /private/var).
	cur := absProj
	var tail []string
	for {
		if eval, err := filepath.EvalSymlinks(cur); err == nil && filepath.Clean(eval) == matchedRoot {
			for i := len(tail) - 1; i >= 0; i-- {
				if s.isSecretName(tail[i]) {
					return true
				}
			}
			return false
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
	return s.isSecretName(filepath.Base(absProj))
}

func (s *Service) isSecretName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	base := strings.ToLower(filepath.Base(name))
	if base == "" || base == "." || base == ".." || base == string(filepath.Separator) {
		return false
	}
	for _, pat := range s.secretGlobs {
		if ok, _ := filepath.Match(pat, base); ok {
			return true
		}
	}
	return config.IsSensitiveDirName(base)
}

func (s *Service) hasSecretSegment(relPath string) bool {
	if relPath == "" || relPath == "." {
		return false
	}
	normalized := filepath.ToSlash(relPath)
	lowerNorm := strings.ToLower(normalized)
	for _, sub := range config.DefaultDeniedSubpaths() {
		if lowerNorm == sub ||
			strings.HasPrefix(lowerNorm, sub+"/") ||
			strings.HasSuffix(lowerNorm, "/"+sub) ||
			strings.Contains(lowerNorm, "/"+sub+"/") {
			return true
		}
	}
	for _, seg := range strings.Split(normalized, "/") {
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		if s.isSecretName(seg) {
			return true
		}
	}
	return false
}

// isSecretTarget checks BOTH the requested path segments/basename and the
// symlink-resolved path segments/basename within the project against secretGlobs.
func (s *Service) isSecretTarget(projectPath, projReal, reqPath, realTarget string) bool {
	relReal, err := filepath.Rel(projReal, realTarget)
	if err != nil {
		return true
	}
	if s.hasSecretSegment(relReal) {
		return true
	}

	if reqPath == "" || reqPath == "." {
		return false
	}
	if !filepath.IsAbs(reqPath) {
		if s.hasSecretSegment(reqPath) || s.hasSecretSegment(filepath.Clean(reqPath)) {
			return true
		}
		return false
	}

	cleanReq := filepath.Clean(reqPath)
	if cleanReq == projReal {
		return false
	}
	if relReq, err := filepath.Rel(projReal, cleanReq); err == nil && relReq != ".." && !strings.HasPrefix(relReq, ".."+string(filepath.Separator)) {
		if s.hasSecretSegment(relReq) {
			return true
		}
		return false
	}
	if absProj, err := filepath.Abs(projectPath); err == nil {
		absProj = filepath.Clean(absProj)
		if cleanReq == absProj {
			return false
		}
		if relReq, err := filepath.Rel(absProj, cleanReq); err == nil && relReq != ".." && !strings.HasPrefix(relReq, ".."+string(filepath.Separator)) {
			if s.hasSecretSegment(relReq) {
				return true
			}
			return false
		}
	}
	return s.isSecretName(filepath.Base(cleanReq))
}

func (s *Service) ListTree(projectPath, relDir string, includeIgnored bool) ([]protocol.FileTreeEntry, *protocol.RPCError) {
	projReal, dirReal, rpcErr := s.resolveSafePath(projectPath, relDir)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if s.isSecretTarget(projectPath, projReal, relDir, dirReal) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "accessing secret paths is blocked"}
	}
	dirInfo, err := os.Stat(dirReal)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: err.Error()}
	}
	if !dirInfo.IsDir() {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "path is not a directory"}
	}

	entries, err := os.ReadDir(dirReal)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}

	out := make([]protocol.FileTreeEntry, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if s.isSecretName(name) {
			continue
		}
		full := filepath.Join(dirReal, name)
		// Skip symlinks pointing outside project or dangling targets.
		_, targetReal, safeErr := s.resolveSafePath(projReal, full)
		if safeErr != nil {
			continue
		}
		// Skip symlinks targeting secret files or directories.
		if s.isSecretTarget(projReal, projReal, full, targetReal) {
			continue
		}
		info, err := os.Stat(targetReal)
		if err != nil {
			continue
		}
		isDir := info.IsDir()
		if !includeIgnored && isDir && defaultIgnoredDirs[name] {
			continue
		}
		rel, err := filepath.Rel(projReal, full)
		if err != nil {
			continue
		}
		item := protocol.FileTreeEntry{
			Name:  name,
			Path:  filepath.ToSlash(rel),
			IsDir: isDir,
		}
		if !isDir {
			item.Size = info.Size()
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		li, lj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if li != lj {
			return li < lj
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// ListDirs lists readable subdirectories of reqPath for project/folder selection.
// It is strictly read-only, enforces ControlGuard allowlists and sensitive-path
// denylists across symlinks, and never returns file contents.
func (s *Service) ListDirs(reqPath string, showHidden bool) (*protocol.DirListResponse, *protocol.RPCError) {
	if s.guard == nil {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "guard not configured"}
	}
	allowedRoots := s.guard.AllowedRoots()
	if len(allowedRoots) == 0 {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "no allowed roots configured"}
	}

	homePath := s.resolveAllowedHomeDir()
	trimmed := strings.TrimSpace(reqPath)

	var candidate string
	if trimmed == "" {
		if homePath != "" {
			candidate = homePath
		} else {
			for _, r := range allowedRoots {
				if realRoot, rpcErr := s.resolveBrowsableDir(r); rpcErr == nil {
					candidate = realRoot
					break
				}
			}
			if candidate == "" {
				return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "no accessible allowed root directory"}
			}
		}
	} else {
		expanded, rpcErr := expandUserHome(trimmed)
		if rpcErr != nil {
			return nil, rpcErr
		}
		if !filepath.IsAbs(expanded) {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "directory path must be absolute"}
		}
		candidate = filepath.Clean(expanded)
	}

	dirReal, rpcErr := s.resolveBrowsableDir(candidate)
	if rpcErr != nil {
		return nil, rpcErr
	}

	rawEntries, err := os.ReadDir(dirReal)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "directory permission denied"}
		}
		if errors.Is(err, os.ErrNotExist) {
			return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "directory not found"}
		}
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}

	out := make([]protocol.DirEntry, 0, len(rawEntries))
	for _, e := range rawEntries {
		// Fast-skip regular files, sockets, FIFOs without extra syscalls.
		isSymlink := e.Type()&os.ModeSymlink != 0
		if !e.IsDir() && !isSymlink {
			continue
		}
		name := e.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		if s.isSecretName(name) || config.IsSensitiveDirName(name) {
			continue
		}
		full := filepath.Join(dirReal, name)
		var entryReal string
		if isSymlink {
			if config.IsSensitivePath(full) {
				continue
			}
			resolved, err := filepath.EvalSymlinks(full)
			if err != nil {
				continue
			}
			entryReal = filepath.Clean(resolved)
			info, err := os.Stat(entryReal)
			if err != nil || !info.IsDir() {
				continue
			}
		} else {
			entryReal = full
		}
		if !s.guard.IsPathAllowed(entryReal) {
			continue
		}
		matchedRoot, ok := s.matchingAllowedRoot(entryReal)
		if !ok || s.hasSecretProjectPath(full, entryReal, matchedRoot) {
			continue
		}
		_, gitErr := os.Stat(filepath.Join(entryReal, ".git"))
		out = append(out, protocol.DirEntry{
			Name:      name,
			Path:      entryReal,
			IsGitRepo: gitErr == nil,
		})
	}

	sort.Slice(out, func(i, j int) bool {
		li, lj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if li != lj {
			return li < lj
		}
		return out[i].Name < out[j].Name
	})

	truncated := false
	if len(out) > MaxDirListEntries {
		out = out[:MaxDirListEntries]
		truncated = true
	}

	parentPath := ""
	parent := filepath.Dir(dirReal)
	if parent != dirReal {
		if parentReal, parentErr := s.resolveBrowsableDir(parent); parentErr == nil {
			parentPath = parentReal
		}
	}

	return &protocol.DirListResponse{
		CurrentPath:  dirReal,
		ParentPath:   parentPath,
		HomePath:     homePath,
		AllowedRoots: allowedRoots,
		Entries:      out,
		Truncated:    truncated,
	}, nil
}

func (s *Service) resolveAllowedHomeDir() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	homeReal, rpcErr := s.resolveBrowsableDir(home)
	if rpcErr != nil {
		return ""
	}
	return homeReal
}

func (s *Service) resolveBrowsableDir(target string) (string, *protocol.RPCError) {
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return "", &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid directory path"}
	}
	absTarget = filepath.Clean(absTarget)
	if config.IsSensitivePath(absTarget) {
		return "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "accessing sensitive directory is blocked"}
	}
	dirReal, err := filepath.EvalSymlinks(absTarget)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", &protocol.RPCError{Code: protocol.ErrNotFound, Message: "directory not found"}
		}
		if errors.Is(err, os.ErrPermission) {
			return "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "directory permission denied"}
		}
		return "", &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid directory path"}
	}
	dirReal = filepath.Clean(dirReal)
	if !s.guard.IsPathAllowed(dirReal) {
		return "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "directory outside allowed roots or blocked"}
	}
	matchedRoot, ok := s.matchingAllowedRoot(dirReal)
	if !ok {
		return "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "directory outside allowed roots"}
	}
	if s.hasSecretProjectPath(absTarget, dirReal, matchedRoot) {
		return "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "accessing secret paths is blocked"}
	}
	info, err := os.Stat(dirReal)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", &protocol.RPCError{Code: protocol.ErrNotFound, Message: "directory not found"}
		}
		if errors.Is(err, os.ErrPermission) {
			return "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "directory permission denied"}
		}
		return "", &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	if !info.IsDir() {
		return "", &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "path is not a directory"}
	}
	return dirReal, nil
}

func expandUserHome(raw string) (string, *protocol.RPCError) {
	if raw == "~" || strings.HasPrefix(raw, "~/") || strings.HasPrefix(raw, "~"+string(filepath.Separator)) {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return "", &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "cannot resolve home directory"}
		}
		if raw == "~" {
			return home, nil
		}
		return filepath.Join(home, raw[2:]), nil
	}
	return raw, nil
}

func (s *Service) ReadFile(projectPath, reqPath string) (*protocol.FileContentResponse, *protocol.RPCError) {
	if strings.TrimSpace(reqPath) == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "file path is required"}
	}
	projReal, fileReal, rpcErr := s.resolveSafePath(projectPath, reqPath)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if s.isSecretTarget(projectPath, projReal, reqPath, fileReal) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "reading secret files is blocked"}
	}

	rel, err := filepath.Rel(projReal, fileReal)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	if rel == "." || rel == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "cannot read directory as file"}
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "path escapes project directory"}
	}

	root, err := os.OpenRoot(projReal)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "project not found"}
		}
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	defer root.Close()

	f, err := root.OpenFile(rel, openReadOnlyFlags, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: err.Error()}
		}
		if errors.Is(err, os.ErrPermission) || strings.Contains(err.Error(), "escapes") {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: err.Error()}
		}
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	defer f.Close()

	finfo, err := f.Stat()
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	if finfo.IsDir() {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "cannot read directory as file"}
	}
	if !finfo.Mode().IsRegular() {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "cannot read non-regular file"}
	}

	limited := io.LimitReader(f, MaxFileReadBytes+1)
	raw, err := io.ReadAll(limited)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	truncated := len(raw) > MaxFileReadBytes
	if truncated {
		raw = trimIncompleteTrailingUTF8(raw[:MaxFileReadBytes])
	}

	if bytes.IndexByte(raw, 0) >= 0 || !utf8.Valid(raw) {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "binary files are not supported in read-only viewer"}
	}

	return &protocol.FileContentResponse{
		Path:      filepath.ToSlash(rel),
		Content:   string(raw),
		Truncated: truncated,
		Size:      finfo.Size(),
	}, nil
}

// SearchFiles searches non-secret, non-ignored project files by relative path/basename.
// It is strictly read-only, skips symlinks that escape the project or target secrets,
// and caps both inspected entries and returned results.
func (s *Service) SearchFiles(projectPath, query string, limit int) (*protocol.FileSearchResponse, *protocol.RPCError) {
	projReal, _, rpcErr := s.resolveSafePath(projectPath, ".")
	if rpcErr != nil {
		return nil, rpcErr
	}
	if s.isSecretTarget(projectPath, projReal, ".", projReal) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "accessing secret paths is blocked"}
	}
	if limit <= 0 {
		limit = DefaultSearchLimit
	} else if limit > MaxSearchLimit {
		limit = MaxSearchLimit
	}

	q := strings.ToLower(strings.TrimSpace(query))
	terms := strings.Fields(q)

	type scoredEntry struct {
		entry protocol.FileTreeEntry
		score int
	}
	var matches []scoredEntry
	inspected := 0
	truncated := false

	_ = filepath.WalkDir(projReal, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d == nil {
			return nil
		}
		if path == projReal {
			return nil
		}
		inspected++
		if inspected > MaxSearchInspectedEntries {
			truncated = true
			return fs.SkipAll
		}

		name := d.Name()
		isSymlink := d.Type()&os.ModeSymlink != 0
		if d.IsDir() {
			if defaultIgnoredDirs[name] || s.isSecretName(name) || config.IsSensitiveDirName(name) {
				return filepath.SkipDir
			}
			rel, err := filepath.Rel(projReal, path)
			if err != nil || s.hasSecretSegment(rel) {
				return filepath.SkipDir
			}
			return nil
		}
		if s.isSecretName(name) {
			return nil
		}

		rel, err := filepath.Rel(projReal, path)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil
		}
		if s.hasSecretSegment(rel) {
			return nil
		}

		var size int64
		if isSymlink {
			_, targetReal, safeErr := s.resolveSafePath(projReal, path)
			if safeErr != nil {
				return nil
			}
			if s.isSecretTarget(projReal, projReal, path, targetReal) {
				return nil
			}
			info, statErr := os.Stat(targetReal)
			if statErr != nil || info.IsDir() || !info.Mode().IsRegular() {
				return nil
			}
			size = info.Size()
		} else {
			if !d.Type().IsRegular() {
				return nil
			}
			if info, infoErr := d.Info(); infoErr == nil {
				size = info.Size()
			}
		}

		relSlash := filepath.ToSlash(rel)
		score, ok := scoreFileMatch(name, relSlash, q, terms)
		if !ok {
			return nil
		}
		matches = append(matches, scoredEntry{
			entry: protocol.FileTreeEntry{
				Name:  name,
				Path:  relSlash,
				IsDir: false,
				Size:  size,
			},
			score: score,
		})
		return nil
	})

	sort.Slice(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score < matches[j].score
		}
		if len(matches[i].entry.Path) != len(matches[j].entry.Path) {
			return len(matches[i].entry.Path) < len(matches[j].entry.Path)
		}
		li, lj := strings.ToLower(matches[i].entry.Path), strings.ToLower(matches[j].entry.Path)
		if li != lj {
			return li < lj
		}
		return matches[i].entry.Path < matches[j].entry.Path
	})

	if len(matches) > limit {
		matches = matches[:limit]
		truncated = true
	}
	out := make([]protocol.FileTreeEntry, len(matches))
	for i, m := range matches {
		out[i] = m.entry
	}
	return &protocol.FileSearchResponse{
		Entries:   out,
		Truncated: truncated,
	}, nil
}

func scoreFileMatch(name, relSlash, query string, terms []string) (int, bool) {
	if query == "" {
		return 100, true
	}
	lowerName := strings.ToLower(name)
	lowerPath := strings.ToLower(relSlash)
	switch {
	case lowerName == query:
		return 0, true
	case strings.HasPrefix(lowerName, query):
		return 1, true
	case strings.Contains(lowerName, query):
		return 2, true
	case strings.Contains(lowerPath, query):
		return 3, true
	}
	if len(terms) > 1 {
		allMatch := true
		for _, t := range terms {
			if !strings.Contains(lowerPath, t) {
				allMatch = false
				break
			}
		}
		if allMatch {
			return 4, true
		}
	}
	if isSubsequence(query, lowerPath) {
		return 5, true
	}
	return 0, false
}

func isSubsequence(needle, haystack string) bool {
	if needle == "" {
		return true
	}
	ni := 0
	for hi := 0; hi < len(haystack) && ni < len(needle); hi++ {
		if haystack[hi] == needle[ni] {
			ni++
		}
	}
	return ni == len(needle)
}

// ResolveContextFile validates a project file through all read-only security guards
// and prepares it for prompt context injection: embedding text up to maxEmbedBytes
// (or explicit line slices up to maxEmbedBytes), and downgrading larger text files
// to lightweight path references ("link"). Binary and secret files are always rejected.
func (s *Service) ResolveContextFile(projectPath, relPath string, startLine, endLine int, maxEmbedBytes int) (*ContextFile, *protocol.RPCError) {
	relPath = strings.TrimSpace(relPath)
	if relPath == "" || relPath == "." {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "file path is required"}
	}
	if startLine < 0 || endLine < 0 {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "line numbers must be positive"}
	}
	if startLine == 0 && endLine > 0 {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "start_line is required when end_line is set"}
	}
	if startLine > 0 && endLine > 0 && endLine < startLine {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "end_line must be >= start_line"}
	}
	if maxEmbedBytes > MaxFileReadBytes {
		maxEmbedBytes = MaxFileReadBytes
	}

	projReal, fileReal, rpcErr := s.resolveSafePath(projectPath, relPath)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if s.isSecretTarget(projectPath, projReal, relPath, fileReal) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "accessing secret files is blocked"}
	}
	rel, err := filepath.Rel(projReal, fileReal)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "path escapes project directory"}
	}

	root, err := os.OpenRoot(projReal)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "project not found"}
	}
	defer root.Close()

	f, err := root.OpenFile(rel, openReadOnlyFlags, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: err.Error()}
		}
		if errors.Is(err, os.ErrPermission) || strings.Contains(err.Error(), "escapes") {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: err.Error()}
		}
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	defer f.Close()

	finfo, err := f.Stat()
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	if finfo.IsDir() {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "cannot attach directory as file context"}
	}
	if !finfo.Mode().IsRegular() {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "cannot attach non-regular file"}
	}

	relSlash := filepath.ToSlash(rel)
	mimeType := detectTextMIME(relSlash)
	baseURI := (&url.URL{Scheme: "file", Path: filepath.ToSlash(fileReal)}).String()

	buildURI := func(sLine, eLine int) string {
		if sLine <= 0 {
			return baseURI
		}
		if eLine > sLine {
			return fmt.Sprintf("%s#L%d-L%d", baseURI, sLine, eLine)
		}
		return fmt.Sprintf("%s#L%d", baseURI, sLine)
	}

	probeNonBinary := func() *protocol.RPCError {
		probe, rerr := io.ReadAll(io.LimitReader(f, binaryProbeBytes))
		if rerr != nil {
			return &protocol.RPCError{Code: protocol.ErrInternal, Message: rerr.Error()}
		}
		if int64(len(probe)) < finfo.Size() {
			probe = trimIncompleteTrailingUTF8(probe)
		}
		if bytes.IndexByte(probe, 0) >= 0 || !utf8.Valid(probe) {
			return &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "binary files cannot be attached as text context; upload images using the image button"}
		}
		return nil
	}

	if maxEmbedBytes <= 0 {
		if bErr := probeNonBinary(); bErr != nil {
			return nil, bErr
		}
		effEnd := endLine
		if startLine > 0 && effEnd == 0 {
			effEnd = startLine
		}
		return &ContextFile{
			RelPath:   relSlash,
			AbsPath:   fileReal,
			URI:       buildURI(startLine, effEnd),
			MIMEType:  mimeType,
			StartLine: startLine,
			EndLine:   effEnd,
			Mode:      "link",
			SizeBytes: finfo.Size(),
		}, nil
	}

	if startLine > 0 {
		raw, rerr := io.ReadAll(io.LimitReader(f, MaxFileReadBytes+1))
		if rerr != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: rerr.Error()}
		}
		truncated := len(raw) > MaxFileReadBytes
		if truncated {
			raw = trimIncompleteTrailingUTF8(raw[:MaxFileReadBytes])
		}
		if bytes.IndexByte(raw, 0) >= 0 || !utf8.Valid(raw) {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "binary files cannot be attached as text context; upload images using the image button"}
		}
		lines := strings.Split(string(raw), "\n")
		effEnd := endLine
		if effEnd == 0 {
			effEnd = startLine
		}
		if startLine > len(lines) {
			if truncated {
				return &ContextFile{
					RelPath:   relSlash,
					AbsPath:   fileReal,
					URI:       buildURI(startLine, effEnd),
					MIMEType:  mimeType,
					StartLine: startLine,
					EndLine:   effEnd,
					Mode:      "link",
					SizeBytes: finfo.Size(),
				}, nil
			}
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("start_line %d exceeds file line count (%d)", startLine, len(lines))}
		}
		if truncated && effEnd >= len(lines) {
			return &ContextFile{
				RelPath:   relSlash,
				AbsPath:   fileReal,
				URI:       buildURI(startLine, effEnd),
				MIMEType:  mimeType,
				StartLine: startLine,
				EndLine:   effEnd,
				Mode:      "link",
				SizeBytes: finfo.Size(),
			}, nil
		}
		if effEnd > len(lines) {
			effEnd = len(lines)
		}
		snippet := strings.Join(lines[startLine-1:effEnd], "\n")
		if len(snippet) > maxEmbedBytes {
			return &ContextFile{
				RelPath:   relSlash,
				AbsPath:   fileReal,
				URI:       buildURI(startLine, effEnd),
				MIMEType:  mimeType,
				StartLine: startLine,
				EndLine:   effEnd,
				Mode:      "link",
				SizeBytes: finfo.Size(),
			}, nil
		}
		return &ContextFile{
			RelPath:   relSlash,
			AbsPath:   fileReal,
			URI:       buildURI(startLine, effEnd),
			MIMEType:  mimeType,
			StartLine: startLine,
			EndLine:   effEnd,
			Mode:      "embedded",
			Content:   snippet,
			SizeBytes: finfo.Size(),
		}, nil
	}

	if finfo.Size() > int64(maxEmbedBytes) {
		if bErr := probeNonBinary(); bErr != nil {
			return nil, bErr
		}
		return &ContextFile{
			RelPath:   relSlash,
			AbsPath:   fileReal,
			URI:       baseURI,
			MIMEType:  mimeType,
			Mode:      "link",
			SizeBytes: finfo.Size(),
		}, nil
	}

	raw, rerr := io.ReadAll(io.LimitReader(f, int64(maxEmbedBytes)+1))
	if rerr != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: rerr.Error()}
	}
	if len(raw) > maxEmbedBytes {
		prefix := trimIncompleteTrailingUTF8(raw[:min(len(raw), binaryProbeBytes)])
		if bytes.IndexByte(prefix, 0) >= 0 || !utf8.Valid(prefix) {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "binary files cannot be attached as text context; upload images using the image button"}
		}
		return &ContextFile{
			RelPath:   relSlash,
			AbsPath:   fileReal,
			URI:       baseURI,
			MIMEType:  mimeType,
			Mode:      "link",
			SizeBytes: finfo.Size(),
		}, nil
	}
	if bytes.IndexByte(raw, 0) >= 0 || !utf8.Valid(raw) {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "binary files cannot be attached as text context; upload images using the image button"}
	}
	return &ContextFile{
		RelPath:   relSlash,
		AbsPath:   fileReal,
		URI:       baseURI,
		MIMEType:  mimeType,
		Mode:      "embedded",
		Content:   string(raw),
		SizeBytes: finfo.Size(),
	}, nil
}

func detectTextMIME(relPath string) string {
	switch strings.ToLower(filepath.Ext(relPath)) {
	case ".md", ".markdown":
		return "text/markdown"
	case ".json":
		return "application/json"
	case ".yaml", ".yml":
		return "text/yaml"
	case ".toml":
		return "application/toml"
	case ".html", ".htm":
		return "text/html"
	case ".css":
		return "text/css"
	case ".xml", ".svg":
		return "application/xml"
	case ".js", ".mjs", ".cjs":
		return "text/javascript"
	case ".ts", ".tsx":
		return "text/typescript"
	case ".go":
		return "text/x-go"
	case ".py":
		return "text/x-python"
	case ".rs":
		return "text/x-rust"
	case ".sh", ".bash", ".zsh":
		return "text/x-shellscript"
	case ".sql":
		return "text/x-sql"
	default:
		return "text/plain"
	}
}

func (s *Service) GitDiff(ctx context.Context, projectPath string) (*protocol.GitDiffResponse, *protocol.RPCError) {
	if ctx == nil {
		ctx = context.Background()
	}
	projReal, _, rpcErr := s.resolveSafePath(projectPath, ".")
	if rpcErr != nil {
		return nil, rpcErr
	}

	// Prevent git from walking above projReal to discover parent repositories.
	ceiling := filepath.Dir(projReal)
	if ceiling == projReal {
		ceiling = ""
	}

	topOut, _, err := runGitBounded(ctx, projReal, ceiling, 4096, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("not a git repo or git failed: %v", err)}
	}
	topPath := strings.TrimSpace(string(topOut))
	if topPath == "" {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "not a git repo"}
	}
	topReal, err := filepath.EvalSymlinks(topPath)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "git repository root invalid"}
	}
	topReal = filepath.Clean(topReal)
	if topReal != projReal || !s.guard.IsPathAllowed(topReal) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "git repository escapes project directory"}
	}

	statusOut, statusTrunc, err := runGitBounded(ctx, projReal, ceiling, MaxGitDiffBytes, "-c", "core.quotePath=false", "status", "--short")
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("not a git repo or git failed: %v", err)}
	}
	if statusTrunc {
		if idx := bytes.LastIndexByte(statusOut, '\n'); idx >= 0 {
			statusOut = statusOut[:idx+1]
		} else {
			statusOut = nil
		}
		statusOut = trimIncompleteTrailingUTF8(statusOut)
	}
	filteredStatus := s.filterGitStatusLines(string(statusOut))

	excludes := s.gitExcludePathspecs()
	statArgs := append([]string{"diff", "--no-ext-diff", "--no-textconv", "--stat", "--", "."}, excludes...)
	statOut, statTrunc, err := runGitBounded(ctx, projReal, ceiling, MaxGitDiffBytes, statArgs...)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("git diff --stat failed: %v", err)}
	}
	if statTrunc {
		statOut = trimIncompleteTrailingUTF8(statOut)
	}

	diffArgs := append([]string{"diff", "--no-ext-diff", "--no-textconv", "--", "."}, excludes...)
	diffOut, diffTrunc, err := runGitBounded(ctx, projReal, ceiling, MaxGitDiffBytes, diffArgs...)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("git diff failed: %v", err)}
	}
	if diffTrunc {
		diffOut = append(trimIncompleteTrailingUTF8(diffOut), []byte("\n... [diff truncated at 512 KiB] ...")...)
	}

	return &protocol.GitDiffResponse{
		StatusShort: filteredStatus,
		DiffStat:    string(statOut),
		UnifiedDiff: string(diffOut),
	}, nil
}

func (s *Service) gitExcludePathspecs() []string {
	deniedDirs := config.DefaultDeniedDirNames()
	deniedSubpaths := config.DefaultDeniedSubpaths()
	specs := make([]string, 0, (len(s.secretGlobs)+len(deniedDirs)+len(deniedSubpaths))*4)
	addSingleSegment := func(pat string) {
		if strings.ContainsAny(pat, "/:") {
			return
		}
		specs = append(specs,
			":(exclude,glob,icase)"+pat,
			":(exclude,glob,icase)**/"+pat,
			":(exclude,glob,icase)"+pat+"/**",
			":(exclude,glob,icase)**/"+pat+"/**",
		)
	}
	for _, pat := range s.secretGlobs {
		addSingleSegment(pat)
	}
	for _, dir := range deniedDirs {
		addSingleSegment(dir)
	}
	for _, sub := range deniedSubpaths {
		if strings.Contains(sub, ":") {
			continue
		}
		specs = append(specs,
			":(exclude,glob,icase)"+sub,
			":(exclude,glob,icase)**/"+sub,
			":(exclude,glob,icase)"+sub+"/**",
			":(exclude,glob,icase)**/"+sub+"/**",
		)
	}
	return specs
}

func (s *Service) filterGitStatusLines(raw string) string {
	if raw == "" {
		return ""
	}
	trailingNewline := strings.HasSuffix(raw, "\n")
	lines := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		if line == "" {
			continue
		}
		if s.isSecretStatusLine(line) {
			continue
		}
		kept = append(kept, line)
	}
	if len(kept) == 0 {
		return ""
	}
	out := strings.Join(kept, "\n")
	if trailingNewline {
		out += "\n"
	}
	return out
}

func (s *Service) isSecretStatusLine(line string) bool {
	if len(line) < 4 {
		return false
	}
	pathPart := line[3:]
	if idx := strings.Index(pathPart, " -> "); idx >= 0 {
		left := unquoteGitPath(pathPart[:idx])
		right := unquoteGitPath(pathPart[idx+4:])
		return s.hasSecretSegment(strings.TrimSuffix(left, "/")) ||
			s.hasSecretSegment(strings.TrimSuffix(right, "/"))
	}
	p := unquoteGitPath(pathPart)
	return s.hasSecretSegment(strings.TrimSuffix(p, "/"))
}

func unquoteGitPath(p string) string {
	if len(p) >= 2 && p[0] == '"' && p[len(p)-1] == '"' {
		if unq, err := strconv.Unquote(p); err == nil {
			return unq
		}
		return p[1 : len(p)-1]
	}
	return p
}

type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if l.buf.Len() >= l.limit {
		l.truncated = true
		return len(p), nil
	}
	rem := l.limit - l.buf.Len()
	if len(p) > rem {
		l.buf.Write(p[:rem])
		l.truncated = true
		return len(p), nil
	}
	l.buf.Write(p)
	return len(p), nil
}

func gitSafeEnv(ceilingDir string) []string {
	blocked := map[string]bool{
		"GIT_DIR":                          true,
		"GIT_WORK_TREE":                    true,
		"GIT_COMMON_DIR":                   true,
		"GIT_INDEX_FILE":                   true,
		"GIT_OBJECT_DIRECTORY":             true,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES": true,
		"GIT_EXTERNAL_DIFF":                true,
		"GIT_CONFIG_PARAMETERS":            true,
		"GIT_CONFIG_COUNT":                 true,
		"GIT_CEILING_DIRECTORIES":          true,
		"GIT_TERMINAL_PROMPT":              true,
	}
	base := os.Environ()
	env := make([]string, 0, len(base)+2)
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if ok && blocked[k] {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "GIT_TERMINAL_PROMPT=0")
	if ceilingDir != "" {
		env = append(env, "GIT_CEILING_DIRECTORIES="+ceilingDir)
	}
	return env
}

func runGitBounded(ctx context.Context, dir, ceilingDir string, maxBytes int, args ...string) ([]byte, bool, error) {
	fullArgs := make([]string, 0, 8+len(args))
	fullArgs = append(fullArgs,
		"-C", dir,
		"-c", "core.fsmonitor=false",
		"-c", "diff.external=",
		"-c", "core.hooksPath=/dev/null",
	)
	fullArgs = append(fullArgs, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	cmd.Env = gitSafeEnv(ceilingDir)
	stdout := &limitedBuffer{limit: maxBytes}
	stderr := &limitedBuffer{limit: maxGitStderrBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return nil, false, err
	}
	return stdout.buf.Bytes(), stdout.truncated, nil
}

// trimIncompleteTrailingUTF8 strips an incomplete multi-byte UTF-8 rune cut off
// at a fixed byte truncation boundary, while leaving genuinely invalid UTF-8
// byte sequences intact so binary detection still rejects them.
func trimIncompleteTrailingUTF8(b []byte) []byte {
	n := len(b)
	for i := 1; i <= n && i < utf8.UTFMax; i++ {
		if utf8.RuneStart(b[n-i]) {
			if !utf8.FullRune(b[n-i:]) {
				return b[:n-i]
			}
			return b
		}
	}
	return b
}
