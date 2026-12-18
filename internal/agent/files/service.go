package files

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/66Ronghua99/Hydra/internal/agent/fspolicy"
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

func isDefaultIgnoredDir(name string) bool {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		name = strings.ToLower(name)
	}
	return defaultIgnoredDirs[name]
}

type Service struct {
	guard                *guard.Guard
	policy               *fspolicy.Policy
	workroomRootResolver func(resolvedPath string) (string, bool)
}

// SetWorkroomRootResolver registers an optional resolver that allows read-only
// file browsing within managed Workroom worktree or scratch directories.
func (s *Service) SetWorkroomRootResolver(fn func(resolvedPath string) (string, bool)) {
	s.workroomRootResolver = fn
}

func (s *Service) resolveWorkroomRoot(target string) (string, bool) {
	if s.workroomRootResolver == nil || s.policy == nil {
		return "", false
	}
	trimmed := strings.TrimSpace(target)
	if trimmed == "" || !filepath.IsAbs(trimmed) {
		return "", false
	}
	cleanTarget := filepath.Clean(trimmed)
	resolved, err := filepath.EvalSymlinks(cleanTarget)
	if err != nil {
		return "", false
	}
	workroomRoot, ok := s.workroomRootResolver(filepath.Clean(resolved))
	if !ok {
		return "", false
	}
	if !s.policy.IsManagedRootIngressAllowed(cleanTarget, workroomRoot) {
		return "", false
	}
	return workroomRoot, true
}

func (s *Service) isPathAllowed(target string) bool {
	if s.policy == nil {
		return false
	}
	if s.policy.IsPathAllowed(target) {
		return true
	}
	_, ok := s.resolveWorkroomRoot(target)
	return ok
}

func NewService(g *guard.Guard, secretGlobs []string) *Service {
	var policy *fspolicy.Policy
	if g != nil {
		if p := g.FSPolicy(); p != nil {
			if len(secretGlobs) > 0 {
				policy = p.WithExtraSecretGlobs(secretGlobs)
			} else {
				policy = p
			}
		}
	}
	return &Service{
		guard:  g,
		policy: policy,
	}
}

func (s *Service) resolveSafePath(projectPath, target string) (string, string, *protocol.RPCError) {
	if s.guard == nil || s.policy == nil {
		return "", "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "guard not configured"}
	}
	if strings.TrimSpace(projectPath) == "" {
		return "", "", &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "project path is required"}
	}
	if !filepath.IsAbs(strings.TrimSpace(projectPath)) {
		return "", "", &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "project path must be absolute"}
	}
	if !s.isPathAllowed(projectPath) {
		return "", "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project outside allowed roots"}
	}
	absProj := filepath.Clean(strings.TrimSpace(projectPath))

	projReal, err := filepath.EvalSymlinks(absProj)
	if err != nil {
		return "", "", &protocol.RPCError{Code: protocol.ErrNotFound, Message: "project not found"}
	}
	projReal = filepath.Clean(projReal)
	if fspolicy.IsFilesystemRoot(projReal) {
		return "", "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "filesystem root cannot be opened as a project"}
	}
	if !s.isPathAllowed(projReal) {
		return "", "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project outside allowed roots"}
	}
	matchedRoot, ok := s.matchingAllowedRoot(projReal)
	if !ok {
		return "", "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "project outside allowed roots"}
	}
	workroomRoot, isWorkroomProj := s.resolveWorkroomRoot(projReal)
	if isWorkroomProj {
		if !s.policy.IsManagedRootIngressAllowed(absProj, workroomRoot) {
			return "", "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "accessing sensitive paths is blocked"}
		}
		if s.policy.IsHostHardDeniedWithinManagedRoot(projReal, workroomRoot) {
			return "", "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "accessing sensitive paths is blocked"}
		}
		matchedRoot = workroomRoot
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
	if isWorkroomProj {
		if s.policy.IsHostHardDeniedWithinManagedRoot(candidate, workroomRoot) {
			return "", "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "accessing sensitive paths is blocked"}
		}
	} else if s.policy.IsHostHardDenied(candidate) {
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
	if !s.isPathAllowed(realTarget) {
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
	if s.policy == nil {
		return "", false
	}
	best := ""
	for _, root := range s.policy.AllowedRoots() {
		if isWithinDir(resolved, root) && len(root) > len(best) {
			best = root
		}
	}
	if workroomRoot, ok := s.resolveWorkroomRoot(resolved); ok && isWithinDir(resolved, workroomRoot) && len(workroomRoot) > len(best) {
		best = workroomRoot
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
	if s.policy == nil {
		return true
	}
	if name == "" || name == "." || name == ".." {
		return false
	}
	base := filepath.Base(name)
	if base == "" || base == "." || base == ".." || base == string(filepath.Separator) {
		return false
	}
	if s.policy.IsSecretPath(base) || s.policy.IsSecretPath(strings.ToLower(base)) {
		return true
	}
	return fspolicy.IsSensitiveDirName(base)
}

func (s *Service) hasSecretSegment(relPath string) bool {
	if s.policy == nil {
		return true
	}
	if relPath == "" || relPath == "." {
		return false
	}
	normalized := filepath.ToSlash(relPath)
	lowerNorm := strings.ToLower(normalized)
	if s.policy.IsSecretPath(normalized) || s.policy.IsSecretPath(lowerNorm) {
		return true
	}
	for _, sub := range fspolicy.DefaultDeniedSubpaths() {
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
// symlink-resolved path segments/basename within the project against fspolicy.
func (s *Service) isSecretTarget(projectPath, projReal, reqPath, realTarget string) bool {
	if s.policy == nil {
		return true
	}
	if workroomRoot, ok := s.resolveWorkroomRoot(projReal); ok {
		if s.policy.IsSecretFileWithinManagedRoot(realTarget, projReal, workroomRoot) {
			return true
		}
	} else if s.policy.IsSecretFile(realTarget, projReal) {
		return true
	}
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

// openDirRootStepByStep opens projReal with os.OpenRoot and walks each segment
// of relDir one component at a time via Lstat + OpenRoot so intermediate
// symlink swaps cannot escape projReal between validation and I/O (TOCTOU).
func openDirRootStepByStep(projReal, relDir string) (*os.Root, *protocol.RPCError) {
	cur, err := os.OpenRoot(projReal)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: "project not found"}
		}
		if errors.Is(err, os.ErrPermission) {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: err.Error()}
		}
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	cleanRel := filepath.Clean(relDir)
	if cleanRel == "" || cleanRel == "." {
		return cur, nil
	}
	if cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) || filepath.IsAbs(cleanRel) {
		_ = cur.Close()
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "path escapes project directory"}
	}
	for _, seg := range strings.Split(filepath.ToSlash(cleanRel), "/") {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			_ = cur.Close()
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "path escapes project directory"}
		}
		info, lerr := cur.Lstat(seg)
		if lerr != nil {
			_ = cur.Close()
			if errors.Is(lerr, os.ErrNotExist) {
				return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: lerr.Error()}
			}
			if errors.Is(lerr, os.ErrPermission) || strings.Contains(lerr.Error(), "escapes") {
				return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: lerr.Error()}
			}
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: lerr.Error()}
		}
		if info.Mode()&os.ModeSymlink != 0 {
			_ = cur.Close()
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "symlink directory traversal blocked"}
		}
		if !info.IsDir() {
			_ = cur.Close()
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "path is not a directory"}
		}
		next, oerr := cur.OpenRoot(seg)
		_ = cur.Close()
		if oerr != nil {
			if errors.Is(oerr, os.ErrNotExist) {
				return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: oerr.Error()}
			}
			if errors.Is(oerr, os.ErrPermission) || strings.Contains(oerr.Error(), "escapes") {
				return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: oerr.Error()}
			}
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: oerr.Error()}
		}
		cur = next
	}
	return cur, nil
}

// openFileStepByStep opens relPath inside projReal by traversing every parent
// directory step-by-step via openDirRootStepByStep and opening the leaf with
// non-following read-only flags.
func openFileStepByStep(projReal, relPath string) (*os.File, *protocol.RPCError) {
	cleanRel := filepath.Clean(relPath)
	if cleanRel == "" || cleanRel == "." {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "cannot read directory as file"}
	}
	if cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) || filepath.IsAbs(cleanRel) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "path escapes project directory"}
	}
	dirRel := filepath.Dir(cleanRel)
	base := filepath.Base(cleanRel)
	dirRoot, rpcErr := openDirRootStepByStep(projReal, dirRel)
	if rpcErr != nil {
		return nil, rpcErr
	}
	defer dirRoot.Close()

	if linfo, lerr := dirRoot.Lstat(base); lerr == nil && linfo.Mode()&os.ModeSymlink != 0 {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "symlink file open blocked"}
	}

	f, err := dirRoot.OpenFile(base, openReadOnlyFlags, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: err.Error()}
		}
		if errors.Is(err, os.ErrPermission) || strings.Contains(err.Error(), "escapes") {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: err.Error()}
		}
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	return f, nil
}

func (s *Service) ListTree(projectPath, relDir string, includeIgnored bool) ([]protocol.FileTreeEntry, *protocol.RPCError) {
	projReal, dirReal, rpcErr := s.resolveSafePath(projectPath, relDir)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if s.isSecretTarget(projectPath, projReal, relDir, dirReal) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "accessing secret paths is blocked"}
	}
	relDirClean, err := filepath.Rel(projReal, dirReal)
	if err != nil || relDirClean == ".." || strings.HasPrefix(relDirClean, ".."+string(filepath.Separator)) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "path escapes project directory"}
	}

	dirRoot, rpcErr := openDirRootStepByStep(projReal, relDirClean)
	if rpcErr != nil {
		return nil, rpcErr
	}
	defer dirRoot.Close()

	dirFile, err := dirRoot.Open(".")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &protocol.RPCError{Code: protocol.ErrNotFound, Message: err.Error()}
		}
		if errors.Is(err, os.ErrPermission) {
			return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: err.Error()}
		}
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	defer dirFile.Close()

	entries, err := dirFile.ReadDir(-1)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}

	out := make([]protocol.FileTreeEntry, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		entryRel := name
		if relDirClean != "." && relDirClean != "" {
			entryRel = filepath.Join(relDirClean, name)
		}
		// Always block secret names and multi-segment secret paths (e.g. .git/config)
		// even when includeIgnored=true.
		if s.isSecretName(name) || s.hasSecretSegment(entryRel) {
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
		if !includeIgnored && isDir && isDefaultIgnoredDir(name) {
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
	if s.guard == nil || s.policy == nil {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "guard not configured"}
	}
	allowedRoots := s.policy.AllowedRoots()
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
		if s.isSecretName(name) || fspolicy.IsSensitiveDirName(name) {
			continue
		}
		full := filepath.Join(dirReal, name)
		var entryReal string
		if isSymlink {
			if s.policy.IsHostHardDenied(full) {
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
		if !s.policy.IsPathAllowed(entryReal) {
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
		CurrentPath:             dirReal,
		ParentPath:              parentPath,
		HomePath:                homePath,
		AllowedRoots:            allowedRoots,
		Entries:                 out,
		Truncated:               truncated,
		UnrestrictedRootWarning: s.policy.HasUnrestrictedRoot(),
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
	if s.policy == nil {
		return "", &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "guard not configured"}
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return "", &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "invalid directory path"}
	}
	absTarget = filepath.Clean(absTarget)
	if s.policy.IsHostHardDenied(absTarget) {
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
	if !s.policy.IsPathAllowed(dirReal) {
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

	f, rpcErr := openFileStepByStep(projReal, rel)
	if rpcErr != nil {
		return nil, rpcErr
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

	probe := make([]byte, mediaMagicProbeBytes)
	n, err := io.ReadFull(f, probe)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	probe = probe[:n]

	if mimeType, ok := detectAllowedBinaryMIME(probe, rel); ok {
		if finfo.Size() > MaxBinaryFileReadBytes {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "binary preview exceeds 10 MiB limit"}
		}
		initCap := int(finfo.Size())
		if initCap < len(probe) {
			initCap = len(probe)
		}
		if initCap > MaxBinaryFileReadBytes+1 {
			initCap = MaxBinaryFileReadBytes + 1
		}
		buf := bytes.NewBuffer(make([]byte, 0, initCap))
		buf.Write(probe)
		restLimit := int64(MaxBinaryFileReadBytes) - int64(len(probe)) + 1
		if _, err := buf.ReadFrom(io.LimitReader(f, restLimit)); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
		}
		if buf.Len() > MaxBinaryFileReadBytes {
			return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "binary preview exceeds 10 MiB limit"}
		}
		allBytes := buf.Bytes()
		return &protocol.FileContentResponse{
			Path:      filepath.ToSlash(rel),
			Content:   base64.StdEncoding.EncodeToString(allBytes),
			Encoding:  "base64",
			MIMEType:  mimeType,
			Truncated: false,
			Size:      int64(len(allBytes)),
		}, nil
	}

	restLimit := int64(MaxFileReadBytes) - int64(len(probe)) + 1
	rest, err := io.ReadAll(io.LimitReader(f, restLimit))
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.ErrInternal, Message: err.Error()}
	}
	raw := make([]byte, 0, len(probe)+len(rest))
	raw = append(raw, probe...)
	raw = append(raw, rest...)

	truncated := len(raw) > MaxFileReadBytes
	if truncated {
		raw = trimIncompleteTrailingUTF8(raw[:MaxFileReadBytes])
	}

	if bytes.IndexByte(raw, 0) >= 0 || !utf8.Valid(raw) {
		return nil, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "binary files are not supported in read-only viewer"}
	}

	var mimeType string
	if isSVGContent(rel, raw) {
		mimeType = "image/svg+xml"
	}

	return &protocol.FileContentResponse{
		Path:      filepath.ToSlash(rel),
		Content:   string(raw),
		MIMEType:  mimeType,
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
			if isDefaultIgnoredDir(name) || s.isSecretName(name) || fspolicy.IsSensitiveDirName(name) {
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

	f, rpcErr := openFileStepByStep(projReal, rel)
	if rpcErr != nil {
		return nil, rpcErr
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

	topOut, _, rpcErr := s.runGitBounded(ctx, projReal, 4096, "rev-parse", "--show-toplevel")
	if rpcErr != nil {
		return nil, rpcErr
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
	if topReal != projReal || !s.isPathAllowed(topReal) {
		return nil, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: "git repository escapes project directory"}
	}

	statusOut, statusTrunc, rpcErr := s.runGitBounded(ctx, projReal, MaxGitDiffBytes, "-c", "core.quotePath=false", "status", "--short")
	if rpcErr != nil {
		return nil, rpcErr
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
	statOut, statTrunc, rpcErr := s.runGitBounded(ctx, projReal, MaxGitDiffBytes, statArgs...)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if statTrunc {
		statOut = trimIncompleteTrailingUTF8(statOut)
	}

	diffArgs := append([]string{"diff", "--no-ext-diff", "--no-textconv", "--", "."}, excludes...)
	diffOut, diffTrunc, rpcErr := s.runGitBounded(ctx, projReal, MaxGitDiffBytes, diffArgs...)
	if rpcErr != nil {
		return nil, rpcErr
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
	secretGlobs := s.policy.SecretDenyGlobs()
	deniedDirs := fspolicy.DefaultDeniedDirNames()
	deniedSubpaths := fspolicy.DefaultDeniedSubpaths()
	specs := make([]string, 0, (len(secretGlobs)+len(deniedDirs)+len(deniedSubpaths))*4)
	addPattern := func(pat string) {
		pat = strings.Trim(strings.TrimSpace(pat), "/")
		if pat == "" || strings.Contains(pat, ":") {
			return
		}
		specs = append(specs,
			":(exclude,glob,icase)"+pat,
			":(exclude,glob,icase)**/"+pat,
			":(exclude,glob,icase)"+pat+"/**",
			":(exclude,glob,icase)**/"+pat+"/**",
		)
	}
	for _, pat := range secretGlobs {
		addPattern(pat)
	}
	for _, dir := range deniedDirs {
		addPattern(dir)
	}
	for _, sub := range deniedSubpaths {
		addPattern(sub)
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

func (s *Service) runGitBounded(ctx context.Context, dir string, maxBytes int, args ...string) ([]byte, bool, *protocol.RPCError) {
	var (
		cmd *exec.Cmd
		err error
	)
	if workroomRoot, ok := s.resolveWorkroomRoot(dir); ok {
		cmd, err = s.policy.SafeGitCommandWithinManagedRoot(ctx, dir, workroomRoot, nil, args...)
	} else {
		cmd, err = s.policy.SafeGitCommand(ctx, dir, nil, args...)
	}
	if err != nil {
		return nil, false, &protocol.RPCError{Code: protocol.ErrPathForbidden, Message: fmt.Sprintf("git repository rejected: %v", err)}
	}
	stdout := &limitedBuffer{limit: maxBytes}
	stderr := &limitedBuffer{limit: maxGitStderrBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return nil, false, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: fmt.Sprintf("not a git repo or git failed: %v", err)}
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
