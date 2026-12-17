package checkpoint

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/fspolicy"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	"github.com/google/uuid"
)

const (
	maxDiffBytes       = 1 << 20 // 1 MiB cap matching internal/agent/files
	gcTriggerDeletions = 20
)

var (
	validTreeSHARe = regexp.MustCompile(`^[0-9a-f]{40}$`)
	validRefIDRe   = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,128}$`)
)

var builtInExcludeDirs = []string{
	".git",
	"node_modules",
	".venv",
	"venv",
	"__pycache__",
	"target",
	"dist",
	"build",
	".next",
	".nuxt",
	".cache",
}

var builtInExcludeFiles = []string{
	".DS_Store",
	"*.swp",
	"*.tmp",
}

// Manager maintains external Shadow Git repositories under ~/.hydra/checkpoints/
// to provide workspace snapshots, diff previews, and reversible restores for both
// Git repositories and non-Git directories without touching any project .git folder.
type Manager struct {
	rootDir   string
	cfg       config.EffectiveCheckpointConfig
	guard     *guard.Guard
	policy    *fspolicy.Policy
	gitBinary string

	mu            sync.Mutex
	projectLocks  map[string]*sync.Mutex
	deletedCounts map[string]int
}

func NewManager(checkpointsRoot string, cfg config.EffectiveCheckpointConfig, g *guard.Guard, secretDenyGlobs []string) *Manager {
	var policy *fspolicy.Policy
	if g != nil {
		if p := g.FSPolicy(); p != nil {
			if len(secretDenyGlobs) > 0 {
				policy = p.WithExtraSecretGlobs(secretDenyGlobs)
			} else {
				policy = p
			}
		}
	}
	return &Manager{
		rootDir:       filepath.Clean(checkpointsRoot),
		cfg:           cfg,
		guard:         g,
		policy:        policy,
		gitBinary:     "git",
		projectLocks:  make(map[string]*sync.Mutex),
		deletedCounts: make(map[string]int),
	}
}

func (m *Manager) Enabled() bool {
	return m != nil && m.cfg.Enabled && strings.TrimSpace(m.rootDir) != ""
}

func (m *Manager) lockProject(canonicalPath string) func() {
	m.mu.Lock()
	pm, ok := m.projectLocks[canonicalPath]
	if !ok {
		pm = &sync.Mutex{}
		m.projectLocks[canonicalPath] = pm
	}
	m.mu.Unlock()
	pm.Lock()
	return pm.Unlock
}

func (m *Manager) resolveAllowedProject(projectPath string) (string, error) {
	if m.guard == nil || m.policy == nil {
		return "", fmt.Errorf("guard not configured")
	}
	raw := strings.TrimSpace(projectPath)
	if raw == "" {
		return "", fmt.Errorf("project path is required")
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", fmt.Errorf("resolve project path: %w", err)
	}
	eval, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("eval project symlinks: %w", err)
	}
	canonical := filepath.Clean(eval)
	info, err := os.Stat(canonical)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("project path must be an existing directory")
	}
	if !m.policy.IsPathAllowed(canonical) {
		return "", fmt.Errorf("project path is outside allowed_roots")
	}
	if isForbiddenSnapshotRoot(canonical) {
		return "", fmt.Errorf("refusing to snapshot filesystem root or home directory")
	}
	return canonical, nil
}

func isForbiddenSnapshotRoot(canonical string) bool {
	clean := filepath.Clean(canonical)
	if clean == string(filepath.Separator) || filepath.Dir(clean) == clean {
		return true
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		homeClean := filepath.Clean(home)
		if evalHome, err := filepath.EvalSymlinks(homeClean); err == nil {
			homeClean = filepath.Clean(evalHome)
		}
		if clean == homeClean {
			return true
		}
	}
	return false
}

func (m *Manager) shadowDirFor(canonicalProject string) string {
	sum := sha256.Sum256([]byte(canonicalProject))
	return filepath.Join(m.rootDir, hex.EncodeToString(sum[:8])+".git")
}

func (m *Manager) gitAvailable() bool {
	_, err := exec.LookPath(m.gitBinary)
	return err == nil
}

func (m *Manager) runGit(ctx context.Context, repoRoot, shadowDir, workTree, indexFile string, stdin []byte, args ...string) ([]byte, error) {
	if m.policy == nil {
		return nil, fmt.Errorf("guard not configured")
	}
	var extraEnv []string
	if shadowDir != "" {
		extraEnv = append(extraEnv, "GIT_DIR="+shadowDir)
	}
	if workTree != "" {
		extraEnv = append(extraEnv, "GIT_WORK_TREE="+workTree)
	}
	if indexFile != "" {
		extraEnv = append(extraEnv, "GIT_INDEX_FILE="+indexFile)
	}
	cmd, err := m.policy.SafeGitCommand(ctx, repoRoot, extraEnv, args...)
	if err != nil {
		return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return stdout.Bytes(), nil
}

func (m *Manager) ensureShadowRepo(ctx context.Context, canonicalProject string, nestedRepoRelDirs []string) (string, error) {
	if err := os.MkdirAll(m.rootDir, 0o700); err != nil {
		return "", fmt.Errorf("create checkpoints root: %w", err)
	}
	shadowDir := m.shadowDirFor(canonicalProject)
	if _, err := os.Stat(filepath.Join(shadowDir, "HEAD")); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if _, err := m.runGit(ctx, canonicalProject, "", "", "", nil, "init", "--bare", shadowDir); err != nil {
			return "", err
		}
		for _, kv := range [][2]string{
			{"core.bare", "false"},
			{"core.autocrlf", "false"},
			{"core.quotepath", "false"},
			{"gc.auto", "0"},
		} {
			if _, err := m.runGit(ctx, canonicalProject, shadowDir, "", "", nil, "config", kv[0], kv[1]); err != nil {
				return "", err
			}
		}
	}

	if err := m.writeExcludeFile(shadowDir, nestedRepoRelDirs); err != nil {
		return "", err
	}
	return shadowDir, nil
}

func toCaseInsensitiveExcludeGlob(pat string) string {
	var b strings.Builder
	inClass := false
	for _, r := range pat {
		switch {
		case r == '[':
			inClass = true
			b.WriteRune(r)
		case r == ']':
			inClass = false
			b.WriteRune(r)
		case !inClass && r >= 'a' && r <= 'z':
			b.WriteByte('[')
			b.WriteRune(r)
			b.WriteRune(r - 'a' + 'A')
			b.WriteByte(']')
		case !inClass && r >= 'A' && r <= 'Z':
			b.WriteByte('[')
			b.WriteRune(r - 'A' + 'a')
			b.WriteRune(r)
			b.WriteByte(']')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (m *Manager) writeExcludeFile(shadowDir string, nestedRepoRelDirs []string) error {
	infoDir := filepath.Join(shadowDir, "info")
	if err := os.MkdirAll(infoDir, 0o700); err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("# Hydra Shadow Git excludes\n")
	b.WriteString(".git\n.git/\n")
	for _, d := range builtInExcludeDirs {
		if d == ".git" {
			continue
		}
		b.WriteString(d + "/\n")
	}
	for _, f := range builtInExcludeFiles {
		b.WriteString(f + "\n")
	}
	for _, d := range fspolicy.DefaultDeniedDirNames() {
		b.WriteString(toCaseInsensitiveExcludeGlob(d) + "/\n")
	}
	for _, pat := range m.policy.SecretDenyGlobs() {
		b.WriteString(toCaseInsensitiveExcludeGlob(pat) + "\n")
	}
	for _, rel := range nestedRepoRelDirs {
		clean := strings.Trim(filepath.ToSlash(rel), "/")
		if clean != "" {
			b.WriteString("/" + clean + "/\n")
		}
	}
	return os.WriteFile(filepath.Join(infoDir, "exclude"), []byte(b.String()), 0o600)
}

func (m *Manager) isBuiltInIgnoredDir(name string) bool {
	cmp := name
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		cmp = strings.ToLower(name)
	}
	for _, d := range builtInExcludeDirs {
		if cmp == d {
			return true
		}
	}
	return fspolicy.IsSensitiveDirName(name)
}

func (m *Manager) isBuiltInIgnoredFile(name string) bool {
	cmp := name
	caseInsensitive := runtime.GOOS == "darwin" || runtime.GOOS == "windows"
	if caseInsensitive {
		cmp = strings.ToLower(name)
	}
	for _, pat := range builtInExcludeFiles {
		p := pat
		if caseInsensitive {
			p = strings.ToLower(pat)
		}
		if ok, _ := path.Match(p, cmp); ok {
			return true
		}
	}
	return false
}

func (m *Manager) isSecretPath(relPath string) bool {
	if m.policy == nil {
		return true
	}
	slash := filepath.ToSlash(strings.TrimPrefix(relPath, "/"))
	lowerSlash := strings.ToLower(slash)
	if m.policy.IsSecretPath(slash) || m.policy.IsSecretPath(lowerSlash) {
		return true
	}
	for _, sub := range fspolicy.DefaultDeniedSubpaths() {
		if lowerSlash == sub ||
			strings.HasPrefix(lowerSlash, sub+"/") ||
			strings.HasSuffix(lowerSlash, "/"+sub) ||
			strings.Contains(lowerSlash, "/"+sub+"/") {
			return true
		}
	}
	for _, seg := range strings.Split(slash, "/") {
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		if strings.ToLower(seg) == ".git" || fspolicy.IsSensitiveDirName(seg) {
			return true
		}
	}
	return false
}

// preflightWalk walks canonicalProject in Go, applying fspolicy secret/sensitive filters,
// built-in dir/file excludes, symlink skipping, nested .git repo skipping, and maxFiles/maxBytes
// guardrails. Returning the exact stageable file list avoids `git add -A` and prevents
// project .gitignore negation rules (e.g. `!.env`) from pulling secrets into the shadow index.
func (m *Manager) preflightWalk(ctx context.Context, canonicalProject string) (filesToStage []string, nestedRepos []string, unavailableReason string, err error) {
	maxFiles := m.cfg.MaxFiles
	maxBytes := int64(m.cfg.MaxMB) * 1024 * 1024
	var fileCount int
	var totalBytes int64

	walkErr := filepath.WalkDir(canonicalProject, func(p string, d fs.DirEntry, werr error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if werr != nil {
			return nil
		}
		if p == canonicalProject {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if m.isBuiltInIgnoredDir(name) {
				return filepath.SkipDir
			}
			rel, relErr := filepath.Rel(canonicalProject, p)
			if relErr != nil || m.isSecretPath(rel) {
				return filepath.SkipDir
			}
			// Detect nested Git repositories (submodules or independent sub-repos).
			if _, statErr := os.Lstat(filepath.Join(p, ".git")); statErr == nil {
				if rel != "." {
					nestedRepos = append(nestedRepos, filepath.ToSlash(rel))
				}
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 || !d.Type().IsRegular() {
			return nil
		}
		if m.isBuiltInIgnoredFile(name) {
			return nil
		}
		rel, relErr := filepath.Rel(canonicalProject, p)
		if relErr != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if m.isSecretPath(relSlash) || m.policy.IsSecretFile(p, canonicalProject) {
			return nil
		}
		fileCount++
		if maxFiles > 0 && fileCount > maxFiles {
			unavailableReason = fmt.Sprintf("workspace exceeds %d-file checkpoint limit", maxFiles)
			return errLimitExceeded
		}
		if info, infoErr := d.Info(); infoErr == nil {
			totalBytes += info.Size()
			if maxBytes > 0 && totalBytes > maxBytes {
				unavailableReason = fmt.Sprintf("workspace exceeds %dMB checkpoint size limit", m.cfg.MaxMB)
				return errLimitExceeded
			}
		}
		filesToStage = append(filesToStage, relSlash)
		return nil
	})
	if errors.Is(walkErr, errLimitExceeded) {
		return nil, nestedRepos, unavailableReason, nil
	}
	if walkErr != nil {
		if errors.Is(walkErr, context.DeadlineExceeded) {
			return nil, nil, "workspace checkpoint scan timed out", nil
		}
		return nil, nil, "", walkErr
	}
	return filesToStage, nestedRepos, "", nil
}

var errLimitExceeded = errors.New("checkpoint limit exceeded")

func (m *Manager) captureLocked(ctx context.Context, canonicalProject, refID string) (string, string, error) {
	if !m.gitAvailable() {
		return "", "git binary not available on host", nil
	}
	opCtx, cancel := context.WithTimeout(ctx, time.Duration(m.cfg.TimeoutSec)*time.Second)
	defer cancel()

	filesToStage, nestedRepos, unavailable, err := m.preflightWalk(opCtx, canonicalProject)
	if err != nil {
		return "", "", err
	}
	if unavailable != "" {
		return "", unavailable, nil
	}

	shadowDir, err := m.ensureShadowRepo(opCtx, canonicalProject, nestedRepos)
	if err != nil {
		return "", "", err
	}

	tmpIndex := filepath.Join(shadowDir, "index.tmp."+uuid.NewString())
	defer func() { _ = os.Remove(tmpIndex) }()

	if len(filesToStage) > 0 {
		var stdinBuf bytes.Buffer
		for _, rel := range filesToStage {
			stdinBuf.WriteString(rel)
			stdinBuf.WriteByte(0)
		}
		if _, err := m.runGit(opCtx, canonicalProject, shadowDir, canonicalProject, tmpIndex, stdinBuf.Bytes(), "update-index", "--add", "--replace", "-z", "--stdin"); err != nil {
			if errors.Is(opCtx.Err(), context.DeadlineExceeded) {
				return "", "workspace checkpoint timed out", nil
			}
			return "", "", err
		}
	}
	out, err := m.runGit(opCtx, canonicalProject, shadowDir, canonicalProject, tmpIndex, nil, "write-tree")
	if err != nil {
		return "", "", err
	}
	treeSHA := strings.TrimSpace(string(out))
	if !validTreeSHARe.MatchString(treeSHA) {
		return "", "", fmt.Errorf("unexpected tree sha %q", treeSHA)
	}
	if refID != "" {
		if !validRefIDRe.MatchString(refID) {
			return "", "", fmt.Errorf("invalid checkpoint ref id %q", refID)
		}
		if _, err := m.runGit(opCtx, canonicalProject, shadowDir, "", "", nil, "update-ref", "refs/actrls/cp/"+refID, treeSHA); err != nil {
			return "", "", err
		}
	}
	return treeSHA, "", nil
}

// Capture snapshots the non-ignored workspace tree into the external Shadow Git repo.
// If guardrails prevent snapshotting (disabled, $HOME, oversized dir, timeout, missing git),
// Capture returns ("", unavailableReason, nil) so callers can continue without blocking prompts.
func (m *Manager) Capture(ctx context.Context, projectPath, refID string) (string, string, error) {
	if !m.Enabled() {
		return "", "workspace checkpoints are disabled", nil
	}
	canonical, err := m.resolveAllowedProject(projectPath)
	if err != nil {
		return "", err.Error(), nil
	}
	unlock := m.lockProject(canonical)
	defer unlock()
	return m.captureLocked(ctx, canonical, refID)
}

type treeDeltaEntry struct {
	Status string // "A" | "M" | "D" | "T"
	Path   string
}

func parseDiffTreeZ(raw []byte) []treeDeltaEntry {
	if len(raw) == 0 {
		return nil
	}
	parts := bytes.Split(raw, []byte{0})
	out := make([]treeDeltaEntry, 0, len(parts)/2)
	for i := 0; i+1 < len(parts); i += 2 {
		status := strings.TrimSpace(string(parts[i]))
		relPath := string(parts[i+1])
		if status == "" || relPath == "" {
			continue
		}
		out = append(out, treeDeltaEntry{Status: status[:1], Path: relPath})
	}
	return out
}

func mapDeltaStatus(st string) string {
	switch st {
	case "A":
		return "added"
	case "D":
		return "deleted"
	default:
		return "modified"
	}
}

// DiffToWorkingTree previews the exact workspace changes that restoring targetTreeSHA would apply.
func (m *Manager) DiffToWorkingTree(ctx context.Context, projectPath, targetTreeSHA string) (*protocol.CheckpointDiffResponse, error) {
	if !m.Enabled() {
		return &protocol.CheckpointDiffResponse{Available: false, Reason: "workspace checkpoints are disabled"}, nil
	}
	if !validTreeSHARe.MatchString(targetTreeSHA) {
		return nil, fmt.Errorf("invalid target tree sha")
	}
	canonical, err := m.resolveAllowedProject(projectPath)
	if err != nil {
		return &protocol.CheckpointDiffResponse{Available: false, Reason: err.Error()}, nil
	}
	unlock := m.lockProject(canonical)
	defer unlock()

	curTree, unavailable, err := m.captureLocked(ctx, canonical, "")
	if err != nil {
		return nil, err
	}
	if unavailable != "" {
		return &protocol.CheckpointDiffResponse{Available: false, Reason: unavailable}, nil
	}

	shadowDir := m.shadowDirFor(canonical)
	opCtx, cancel := context.WithTimeout(ctx, time.Duration(m.cfg.TimeoutSec)*time.Second)
	defer cancel()

	rawNames, err := m.runGit(opCtx, canonical, shadowDir, "", "", nil, "diff-tree", "-r", "-z", "--no-renames", "--name-status", curTree, targetTreeSHA)
	if err != nil {
		return nil, err
	}
	entries := parseDiffTreeZ(rawNames)
	files := make([]protocol.CheckpointFileChange, 0, len(entries))
	safePaths := make([]string, 0, len(entries))
	for _, e := range entries {
		if m.isSecretPath(e.Path) {
			continue
		}
		files = append(files, protocol.CheckpointFileChange{
			Path:   e.Path,
			Status: mapDeltaStatus(e.Status),
		})
		safePaths = append(safePaths, e.Path)
	}
	if len(files) == 0 {
		return &protocol.CheckpointDiffResponse{
			Available: true,
			Files:     []protocol.CheckpointFileChange{},
			Diff:      "",
		}, nil
	}

	var diffBuf bytes.Buffer
	truncated := false
	const batchSize = 100
	for start := 0; start < len(safePaths) && !truncated; start += batchSize {
		end := start + batchSize
		if end > len(safePaths) {
			end = len(safePaths)
		}
		args := append([]string{"diff", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--unified=3", curTree, targetTreeSHA, "--"}, safePaths[start:end]...)
		chunk, err := m.runGit(opCtx, canonical, shadowDir, "", "", nil, args...)
		if err != nil {
			return nil, err
		}
		if diffBuf.Len()+len(chunk) > maxDiffBytes {
			remain := maxDiffBytes - diffBuf.Len()
			if remain > 0 {
				diffBuf.Write(chunk[:remain])
			}
			truncated = true
			break
		}
		diffBuf.Write(chunk)
	}

	return &protocol.CheckpointDiffResponse{
		Available: true,
		Files:     files,
		Diff:      diffBuf.String(),
		Truncated: truncated,
	}, nil
}

// verifySafeRestoreTarget ensures relPath is strictly inside canonicalProject and no existing
// parent directory traverses a symlink outside canonicalProject.
func verifySafeRestoreTarget(canonicalProject, relPath string) (string, error) {
	if relPath == "" || filepath.IsAbs(relPath) {
		return "", fmt.Errorf("invalid relative path %q", relPath)
	}
	cleanRel := filepath.Clean(filepath.FromSlash(relPath))
	if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path escapes workspace: %q", relPath)
	}
	absTarget := filepath.Join(canonicalProject, cleanRel)

	// Walk ancestors from parent up to canonicalProject; verify any existing ancestor resolves inside canonicalProject.
	cur := filepath.Dir(absTarget)
	for {
		if info, err := os.Lstat(cur); err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("symlink directory traversal refused: %q", relPath)
			}
			eval, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return "", err
			}
			evalClean := filepath.Clean(eval)
			if evalClean != canonicalProject && !strings.HasPrefix(evalClean, canonicalProject+string(filepath.Separator)) {
				return "", fmt.Errorf("ancestor escapes workspace: %q", relPath)
			}
			break
		}
		if cur == canonicalProject {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", fmt.Errorf("path outside workspace: %q", relPath)
		}
		cur = parent
	}
	return absTarget, nil
}

func pruneEmptyParentDirs(canonicalProject, removedFile string) {
	dir := filepath.Dir(removedFile)
	for dir != canonicalProject && strings.HasPrefix(dir, canonicalProject+string(filepath.Separator)) {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) > 0 {
			break
		}
		if err := os.Remove(dir); err != nil {
			break
		}
		dir = filepath.Dir(dir)
	}
}

// Restore reverts only the delta between the current working tree and targetTreeSHA,
// leaving ignored files (.git, .env, node_modules) completely untouched.
// Before modifying any file, it captures and pins a pre_restore snapshot so restores can be undone.
func (m *Manager) Restore(ctx context.Context, projectPath, targetTreeSHA, preRestoreRefID string) (string, []protocol.CheckpointFileChange, error) {
	if !m.Enabled() {
		return "", nil, fmt.Errorf("workspace checkpoints are disabled")
	}
	if !validTreeSHARe.MatchString(targetTreeSHA) {
		return "", nil, fmt.Errorf("invalid target tree sha")
	}
	if !validRefIDRe.MatchString(preRestoreRefID) {
		return "", nil, fmt.Errorf("invalid pre-restore ref id")
	}
	canonical, err := m.resolveAllowedProject(projectPath)
	if err != nil {
		return "", nil, err
	}
	unlock := m.lockProject(canonical)
	defer unlock()

	preRestoreTreeSHA, unavailable, err := m.captureLocked(ctx, canonical, preRestoreRefID)
	if err != nil {
		return "", nil, err
	}
	if unavailable != "" {
		return "", nil, errors.New(unavailable)
	}

	shadowDir := m.shadowDirFor(canonical)
	opCtx, cancel := context.WithTimeout(ctx, time.Duration(m.cfg.TimeoutSec)*time.Second)
	defer cancel()

	rawNames, err := m.runGit(opCtx, canonical, shadowDir, "", "", nil, "diff-tree", "-r", "-z", "--no-renames", "--name-status", preRestoreTreeSHA, targetTreeSHA)
	if err != nil {
		return "", nil, err
	}
	entries := parseDiffTreeZ(rawNames)
	if len(entries) == 0 {
		return preRestoreTreeSHA, []protocol.CheckpointFileChange{}, nil
	}

	var toDelete []string
	var toCheckout []string
	changes := make([]protocol.CheckpointFileChange, 0, len(entries))
	for _, e := range entries {
		if m.isSecretPath(e.Path) {
			continue
		}
		absTarget, err := verifySafeRestoreTarget(canonical, e.Path)
		if err != nil {
			return "", nil, err
		}
		changes = append(changes, protocol.CheckpointFileChange{
			Path:   e.Path,
			Status: mapDeltaStatus(e.Status),
		})
		if e.Status == "D" {
			toDelete = append(toDelete, absTarget)
		} else {
			toCheckout = append(toCheckout, e.Path)
		}
	}

	for _, absPath := range toDelete {
		if err := os.Remove(absPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", nil, fmt.Errorf("remove %s: %w", absPath, err)
		}
		pruneEmptyParentDirs(canonical, absPath)
	}

	if len(toCheckout) > 0 {
		tmpIndex := filepath.Join(shadowDir, "index.tmp."+uuid.NewString())
		defer func() { _ = os.Remove(tmpIndex) }()

		if _, err := m.runGit(opCtx, canonical, shadowDir, canonical, tmpIndex, nil, "read-tree", targetTreeSHA); err != nil {
			return "", nil, err
		}
		var stdinBuf bytes.Buffer
		for _, rel := range toCheckout {
			stdinBuf.WriteString(rel)
			stdinBuf.WriteByte(0)
		}
		if _, err := m.runGit(opCtx, canonical, shadowDir, canonical, tmpIndex, stdinBuf.Bytes(), "checkout-index", "-f", "-z", "--stdin"); err != nil {
			return "", nil, err
		}
	}

	return preRestoreTreeSHA, changes, nil
}

// PinRefs creates shadow git refs for copied checkpoint rows so each DB checkpoint ID
// owns its own ref lifecycle and can be pruned/GC'd independently.
func (m *Manager) PinRefs(ctx context.Context, projectPath string, refs map[string]string) {
	if !m.Enabled() || len(refs) == 0 {
		return
	}
	canonical, err := m.resolveAllowedProject(projectPath)
	if err != nil {
		return
	}
	unlock := m.lockProject(canonical)
	defer unlock()

	shadowDir := m.shadowDirFor(canonical)
	if _, err := os.Stat(filepath.Join(shadowDir, "HEAD")); err != nil {
		return
	}
	opCtx, cancel := context.WithTimeout(ctx, time.Duration(m.cfg.TimeoutSec)*time.Second)
	defer cancel()

	for id, sha := range refs {
		if !validRefIDRe.MatchString(id) || !validTreeSHARe.MatchString(sha) {
			continue
		}
		_, _ = m.runGit(opCtx, canonical, shadowDir, "", "", nil, "update-ref", "refs/actrls/cp/"+id, sha)
	}
}

// DeleteRefs unpins pruned checkpoint refs and opportunistically runs git gc in the shadow repo.
func (m *Manager) DeleteRefs(ctx context.Context, projectPath string, refIDs []string) {
	if !m.Enabled() || len(refIDs) == 0 {
		return
	}
	canonical, err := m.resolveAllowedProject(projectPath)
	if err != nil {
		return
	}
	unlock := m.lockProject(canonical)
	defer unlock()

	shadowDir := m.shadowDirFor(canonical)
	if _, err := os.Stat(filepath.Join(shadowDir, "HEAD")); err != nil {
		return
	}
	opCtx, cancel := context.WithTimeout(ctx, time.Duration(m.cfg.TimeoutSec)*time.Second)
	defer cancel()

	deleted := 0
	for _, id := range refIDs {
		if !validRefIDRe.MatchString(id) {
			continue
		}
		if _, err := m.runGit(opCtx, canonical, shadowDir, "", "", nil, "update-ref", "-d", "refs/actrls/cp/"+id); err == nil {
			deleted++
		}
	}
	if deleted == 0 {
		return
	}
	m.mu.Lock()
	m.deletedCounts[canonical] += deleted
	shouldGC := m.deletedCounts[canonical] >= gcTriggerDeletions
	if shouldGC {
		m.deletedCounts[canonical] = 0
	}
	m.mu.Unlock()

	if shouldGC {
		_, _ = m.runGit(opCtx, canonical, shadowDir, "", "", nil, "gc", "--prune=now", "--quiet")
	}
}
