package fspolicy

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

const maxSymlinkHops = 16

var defaultSecretDenyGlobs = []string{
	// Environment & credentials
	".env*",
	"*.pem",
	"*.key",
	"*.p12",
	"*.pfx",
	"*.p8",
	"*.jks",
	"*.kdbx",
	"id_rsa*",
	"id_ed25519*",
	".npmrc",
	".netrc",
	".pgpass",
	".my.cnf",
	"credentials",
	"credentials.json",
	"credentials.toml",
	"credentials.yaml",
	"credentials.yml",
	"*credentials*.json",
	".git-credentials",
	".git/config",
	".pypirc",
	".vault-token",
	".claude.json",
	"config.local.yaml",
	"kubeconfig*",
	"*.tfvars",
	"terraform.tfstate*",
	".zsh_history",
	".bash_history",
	".sh_history",
}

var defaultDeniedDirNameList = []string{
	".ssh",
	".gnupg",
	".aws",
	".kube",
	".hydra",
	".actrl",
	".docker",
	".azure",
	".claude",
	".codex",
	".gemini",
	".omp",
	".kimi-code",
}

var defaultDeniedDirNames = map[string]bool{
	".ssh":       true,
	".gnupg":     true,
	".aws":       true,
	".kube":      true,
	".hydra":     true,
	".actrl":     true,
	".docker":    true,
	".azure":     true,
	".claude":    true,
	".codex":     true,
	".gemini":    true,
	".omp":       true,
	".kimi-code": true,
}

var defaultHomeDeniedRelPaths = []string{
	".hydra",
	".actrl",
	".ssh",
	".gnupg",
	".aws",
	".kube",
	".docker",
	".azure",
	".config/gh",
	".config/gcloud",
	"Library/Keychains",
	".claude",
	".codex",
	".gemini",
	".omp",
	".kimi-code",
}

var defaultSystemDeniedPrefixes = []string{
	"/etc",
	"/private/etc",
	"/proc",
	"/sys",
	"/dev",
	"/var/db",
	"/private/var/db",
	"/root",
	"/private/var/root",
}

var defaultDeniedSubpathList = []string{
	".config/gh",
	".config/gcloud",
	"library/keychains",
}

// DefaultSecretDenyGlobs returns a defensive copy of the expanded built-in
// secret file deny globs (supporting both basename globs and multi-segment path globs).
func DefaultSecretDenyGlobs() []string {
	out := make([]string, len(defaultSecretDenyGlobs))
	copy(out, defaultSecretDenyGlobs)
	return out
}

// DefaultDeniedDirNames returns a defensive copy of built-in sensitive directory names.
func DefaultDeniedDirNames() []string {
	out := make([]string, len(defaultDeniedDirNameList))
	copy(out, defaultDeniedDirNameList)
	return out
}

// DefaultDeniedSubpaths returns built-in multi-segment sensitive directory subpaths
// (without leading slash).
func DefaultDeniedSubpaths() []string {
	out := make([]string, len(defaultDeniedSubpathList))
	copy(out, defaultDeniedSubpathList)
	return out
}

// IsSensitiveDirName reports whether a single directory name is a built-in sensitive
// credential or daemon directory name.
func IsSensitiveDirName(name string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(name))
	if trimmed == "" || trimmed == "." || trimmed == ".." {
		return false
	}
	return defaultDeniedDirNames[trimmed]
}

// ValidateSecretDenyGlobs strictly validates every non-empty glob pattern using path.Match.
func ValidateSecretDenyGlobs(globs []string) error {
	for _, raw := range globs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if strings.ContainsAny(trimmed, "\x00\r\n") {
			return fmt.Errorf("invalid secret_deny_glob %q: contains control characters", raw)
		}
		if _, err := path.Match(trimmed, "probe"); err != nil {
			return fmt.Errorf("invalid secret_deny_glob %q: %w", raw, err)
		}
	}
	return nil
}

// MergeSecretDenyGlobs merges user-supplied globs additively onto DefaultSecretDenyGlobs.
// Malformed user patterns are returned in dropped rather than replacing or wiping built-ins.
func MergeSecretDenyGlobs(userGlobs []string) (merged []string, dropped []string) {
	defaults := DefaultSecretDenyGlobs()
	merged = make([]string, 0, len(defaults)+len(userGlobs))
	seen := make(map[string]struct{}, len(defaults)+len(userGlobs))
	for _, g := range defaults {
		if _, dup := seen[g]; dup {
			continue
		}
		seen[g] = struct{}{}
		merged = append(merged, g)
	}
	for _, raw := range userGlobs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if err := ValidateSecretDenyGlobs([]string{trimmed}); err != nil {
			dropped = append(dropped, trimmed)
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		merged = append(merged, trimmed)
	}
	return merged, dropped
}

// IsFilesystemRoot reports whether raw resolves to the OS filesystem root ("/" or drive root).
func IsFilesystemRoot(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	if !filepath.IsAbs(trimmed) {
		return false
	}
	cleaned := filepath.Clean(trimmed)
	if filepath.Dir(cleaned) == cleaned {
		return true
	}
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		rc := filepath.Clean(resolved)
		if filepath.Dir(rc) == rc {
			return true
		}
	}
	return false
}

// Options configures a unified filesystem Policy.
type Options struct {
	AllowedRoots    []string
	SecretDenyGlobs []string
	HomeDir         string
	WorktreeDir     string
}

// Policy is the single source of truth for workspace allowlists, canonical host
// hard-deny paths, secret file deny globs, and managed worktree path validation.
type Policy struct {
	allowedRoots           []string
	secretDenyGlobs        []string
	hardDenyPaths          []string
	systemHardDenyPaths    []string
	worktreeExemptPrefixes []string
	worktreeDir            string
	homeResolved           bool
	caseInsensitive        bool
}

// New constructs a Policy from opts. User SecretDenyGlobs are always merged
// additively onto DefaultSecretDenyGlobs (malformed patterns are safely dropped).
func New(opts Options) *Policy {
	caseInsensitive := runtime.GOOS == "darwin" || runtime.GOOS == "windows"

	roots := make([]string, 0, len(opts.AllowedRoots))
	seenRoots := make(map[string]struct{}, len(opts.AllowedRoots))
	for _, r := range opts.AllowedRoots {
		resolved, err := resolveRootPath(r)
		if err != nil {
			continue
		}
		key := pathKey(resolved, caseInsensitive)
		if _, dup := seenRoots[key]; dup {
			continue
		}
		seenRoots[key] = struct{}{}
		roots = append(roots, resolved)
	}

	mergedGlobs, _ := MergeSecretDenyGlobs(opts.SecretDenyGlobs)

	homeDir := strings.TrimSpace(opts.HomeDir)
	if homeDir == "" {
		if h, err := os.UserHomeDir(); err == nil {
			homeDir = strings.TrimSpace(h)
		}
	}
	if homeDir == "" {
		homeDir = strings.TrimSpace(os.Getenv("HOME"))
	}
	homeResolved := homeDir != ""

	hardDeny, sysHardDeny, wtExempt := buildHardDenyPaths(homeDir, caseInsensitive)

	var wtDir string
	if rawWT := strings.TrimSpace(opts.WorktreeDir); rawWT != "" {
		if resolved, err := resolveRootPath(rawWT); err == nil {
			wtDir = resolved
		} else if abs, err := filepath.Abs(rawWT); err == nil {
			wtDir = filepath.Clean(abs)
		}
	}

	return &Policy{
		allowedRoots:           roots,
		secretDenyGlobs:        mergedGlobs,
		hardDenyPaths:          hardDeny,
		systemHardDenyPaths:    sysHardDeny,
		worktreeExemptPrefixes: wtExempt,
		worktreeDir:            wtDir,
		homeResolved:           homeResolved,
		caseInsensitive:        caseInsensitive,
	}
}

func buildHardDenyPaths(homeDir string, caseInsensitive bool) (all []string, system []string, wtExempt []string) {
	all = make([]string, 0, len(defaultHomeDeniedRelPaths)*2+len(defaultSystemDeniedPrefixes)*2)
	system = make([]string, 0, len(defaultSystemDeniedPrefixes)*2)
	wtExempt = make([]string, 0, 4)

	seenAll := make(map[string]struct{}, len(defaultHomeDeniedRelPaths)*2+len(defaultSystemDeniedPrefixes)*2)
	seenSys := make(map[string]struct{}, len(defaultSystemDeniedPrefixes)*2)
	seenExempt := make(map[string]struct{}, 4)

	appendUnique := func(dst *[]string, seen map[string]struct{}, p string) {
		p = filepath.Clean(p)
		if p == "" || p == "." || filepath.Dir(p) == p {
			return
		}
		key := pathKey(p, caseInsensitive)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		*dst = append(*dst, p)
	}
	addWithCanonical := func(raw string, isSystem, isWTExempt bool) {
		abs, err := filepath.Abs(raw)
		if err != nil {
			return
		}
		abs = filepath.Clean(abs)
		appendUnique(&all, seenAll, abs)
		if isSystem {
			appendUnique(&system, seenSys, abs)
		}
		if isWTExempt {
			appendUnique(&wtExempt, seenExempt, abs)
		}
		if resolved, err := resolveRootPath(abs); err == nil {
			appendUnique(&all, seenAll, resolved)
			if isSystem {
				appendUnique(&system, seenSys, resolved)
			}
			if isWTExempt {
				appendUnique(&wtExempt, seenExempt, resolved)
			}
		}
	}

	if homeDir != "" {
		for _, rel := range defaultHomeDeniedRelPaths {
			exempt := rel == ".hydra" || rel == ".actrl"
			addWithCanonical(filepath.Join(homeDir, filepath.FromSlash(rel)), false, exempt)
		}
	}
	for _, sysPrefix := range defaultSystemDeniedPrefixes {
		addWithCanonical(sysPrefix, true, false)
	}
	return all, system, wtExempt
}

// WithExtraSecretGlobs returns a copy of p with extra secret globs merged additively
// onto p's existing globs without mutating p.
func (p *Policy) WithExtraSecretGlobs(extra []string) *Policy {
	if p == nil {
		return New(Options{SecretDenyGlobs: extra})
	}
	combined := make([]string, 0, len(p.secretDenyGlobs)+len(extra))
	combined = append(combined, p.secretDenyGlobs...)
	combined = append(combined, extra...)
	merged, _ := MergeSecretDenyGlobs(combined)

	cp := *p
	cp.secretDenyGlobs = merged
	return &cp
}

// AllowedRoots returns a defensive copy of the resolved workspace allowlist roots.
func (p *Policy) AllowedRoots() []string {
	if p == nil {
		return nil
	}
	out := make([]string, len(p.allowedRoots))
	copy(out, p.allowedRoots)
	return out
}

// SecretDenyGlobs returns a defensive copy of the effective secret deny globs.
func (p *Policy) SecretDenyGlobs() []string {
	if p == nil {
		return DefaultSecretDenyGlobs()
	}
	out := make([]string, len(p.secretDenyGlobs))
	copy(out, p.secretDenyGlobs)
	return out
}

// WorktreeDir returns the resolved managed worktree base directory, if configured.
func (p *Policy) WorktreeDir() string {
	if p == nil {
		return ""
	}
	return p.worktreeDir
}

// HasUnrestrictedRoot reports whether any configured allowed root resolves to
// the filesystem root ("/" or drive root).
func (p *Policy) HasUnrestrictedRoot() bool {
	if p == nil {
		return false
	}
	for _, r := range p.allowedRoots {
		if IsFilesystemRoot(r) {
			return true
		}
	}
	return false
}

// IsHostHardDenied reports whether target (checked as both its cleaned absolute
// form and its canonical symlink-resolved form) falls on or beneath any host
// hard-deny path ($HOME/.hydra, $HOME/.ssh, /etc, etc.). Dangling symlink hop
// overflow (>16 hops) fails closed returning true.
func (p *Policy) IsHostHardDenied(target string) bool {
	if p == nil {
		return true
	}
	trimmed := strings.TrimSpace(target)
	if trimmed == "" {
		return false
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return true
	}
	abs = filepath.Clean(abs)
	if p.matchesHardDeny(abs) {
		return true
	}
	resolved, hopOverflow := resolvePathWithHopCap(abs, maxSymlinkHops)
	if hopOverflow {
		return true
	}
	if resolved != "" && resolved != abs && p.matchesHardDeny(resolved) {
		return true
	}
	return false
}

func (p *Policy) matchesHardDeny(cleanAbs string) bool {
	for _, deny := range p.hardDenyPaths {
		if isSameOrUnder(cleanAbs, deny, p.caseInsensitive) {
			return true
		}
	}
	// If $HOME could not be resolved, fail closed by blocking any sensitive
	// directory segment or subpath rather than silently skipping home-anchored denies.
	if !p.homeResolved {
		slash := filepath.ToSlash(cleanAbs)
		lowerSlash := strings.ToLower(slash)
		for _, sub := range defaultDeniedSubpathList {
			needle := "/" + strings.ToLower(strings.TrimPrefix(sub, "/"))
			if strings.HasSuffix(lowerSlash, needle) || strings.Contains(lowerSlash, needle+"/") {
				return true
			}
		}
		for _, seg := range strings.Split(slash, "/") {
			if seg == "" || seg == "." || seg == ".." {
				continue
			}
			if IsSensitiveDirName(seg) {
				return true
			}
		}
	}
	return false
}

// IsPathAllowed reports whether target is an existing absolute path that resolves
// within at least one configured allowed root and does not hit any host hard-deny
// path. Fails closed if allowed_roots is empty or symlink resolution overflows.
func (p *Policy) IsPathAllowed(target string) bool {
	if p == nil || len(p.allowedRoots) == 0 {
		return false
	}
	trimmed := strings.TrimSpace(target)
	if trimmed == "" || !filepath.IsAbs(trimmed) {
		return false
	}
	abs := filepath.Clean(trimmed)
	if p.IsHostHardDenied(abs) {
		return false
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return false
	}
	resolved = filepath.Clean(resolved)
	if p.IsHostHardDenied(resolved) {
		return false
	}
	for _, root := range p.allowedRoots {
		if isSameOrUnder(resolved, root, p.caseInsensitive) {
			return true
		}
	}
	return false
}

// IsSecretPath reports whether a relative path matches any configured secret deny
// glob (supporting both single-segment basename globs and multi-segment path globs
// such as ".git/config"). Matching is case-insensitive on macOS and Windows.
func (p *Policy) IsSecretPath(relPath string) bool {
	if p == nil {
		return true
	}
	trimmed := strings.TrimSpace(relPath)
	if trimmed == "" || trimmed == "." {
		return false
	}
	norm := filepath.ToSlash(trimmed)
	norm = strings.TrimPrefix(norm, "./")
	norm = strings.Trim(norm, "/")
	if norm == "" || norm == "." {
		return false
	}
	rawSegs := strings.Split(norm, "/")
	segs := make([]string, 0, len(rawSegs))
	for _, s := range rawSegs {
		if s == "" || s == "." || s == ".." {
			continue
		}
		if p.caseInsensitive {
			segs = append(segs, strings.ToLower(s))
		} else {
			segs = append(segs, s)
		}
	}
	if len(segs) == 0 {
		return false
	}

	for _, pat := range p.secretDenyGlobs {
		if matchSecretGlob(pat, segs, p.caseInsensitive) {
			return true
		}
	}
	return false
}

func matchSecretGlob(pat string, segs []string, caseInsensitive bool) bool {
	p := pat
	if caseInsensitive {
		p = strings.ToLower(p)
	}
	if !strings.Contains(p, "/") {
		for _, seg := range segs {
			if ok, err := path.Match(p, seg); err == nil && ok {
				return true
			}
		}
		return false
	}
	patClean := strings.Trim(p, "/")
	patSegs := strings.Split(patClean, "/")
	n := len(patSegs)
	if n == 0 || n > len(segs) {
		return false
	}
	for i := 0; i <= len(segs)-n; i++ {
		window := strings.Join(segs[i:i+n], "/")
		if ok, err := path.Match(patClean, window); err == nil && ok {
			return true
		}
	}
	return false
}

// IsSecretFile reports whether absPath (relative to root when provided) is a secret
// file or traverses a secret path or host hard-deny path, following symlink chains
// up to 16 hops. Dangling symlink hop overflow (>16 hops) fails closed returning true.
func (p *Policy) IsSecretFile(absPath, root string) bool {
	return p.isSecretFile(absPath, root, "")
}

// IsSecretFileWithinManagedRoot behaves like IsSecretFile while exempting ONLY
// $HOME/.hydra and $HOME/.actrl hard-deny prefixes when the target lives
// strictly inside a verified managed root (such as a Workroom worktree or
// scratch directory). All other host hard-denies, nested sensitive directory
// segments (.ssh, .hydra, .config/gh), secret deny globs (.env*, *.key, etc.),
// symlink escapes, and >16-hop symlink caps remain enforced.
func (p *Policy) IsSecretFileWithinManagedRoot(absPath, root, managedRoot string) bool {
	return p.isSecretFile(absPath, root, managedRoot)
}

func (p *Policy) isSecretFile(absPath, root, managedRoot string) bool {
	if p == nil {
		return true
	}
	trimmed := strings.TrimSpace(absPath)
	if trimmed == "" {
		return true
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return true
	}
	abs = filepath.Clean(abs)

	var cleanManaged string
	if mr := strings.TrimSpace(managedRoot); mr != "" {
		if amr, err := filepath.Abs(mr); err == nil {
			cleanManaged = filepath.Clean(amr)
			if rmr, err := resolveRootPath(cleanManaged); err == nil && rmr != "" {
				cleanManaged = rmr
			}
		} else {
			return true
		}
	}

	if cleanManaged != "" {
		if p.isHardDeniedForWorktreeTarget(abs, cleanManaged) {
			return true
		}
	} else if p.IsHostHardDenied(abs) {
		return true
	}

	var cleanRoot, resolvedRoot string
	if r := strings.TrimSpace(root); r != "" {
		if ar, err := filepath.Abs(r); err == nil {
			cleanRoot = filepath.Clean(ar)
			if rr, err := resolveRootPath(cleanRoot); err == nil {
				resolvedRoot = rr
			} else {
				resolvedRoot = cleanRoot
			}
		}
	}

	checkCandidate := func(cand string) bool {
		if cleanManaged != "" {
			if p.isHardDeniedForWorktreeTarget(cand, cleanManaged) {
				return true
			}
		} else if p.matchesHardDeny(cand) {
			return true
		}
		underRoot := false
		if cleanRoot != "" {
			if rel, ok := relUnderRoot(cleanRoot, cand, p.caseInsensitive); ok && rel != "." {
				underRoot = true
				if p.IsSecretPath(rel) {
					return true
				}
			}
		}
		if resolvedRoot != "" && resolvedRoot != cleanRoot {
			if rel, ok := relUnderRoot(resolvedRoot, cand, p.caseInsensitive); ok && rel != "." {
				underRoot = true
				if p.IsSecretPath(rel) {
					return true
				}
			}
		}
		if !underRoot {
			return p.IsSecretPath(cand)
		}
		return p.IsSecretPath(filepath.Base(cand))
	}

	if checkCandidate(abs) {
		return true
	}

	hops, hopOverflow := walkSymlinkChain(abs, maxSymlinkHops)
	if hopOverflow {
		return true
	}
	for _, hopPath := range hops {
		if checkCandidate(hopPath) {
			return true
		}
	}
	return false
}

// IsWorktreePathAllowed reports whether target is a valid managed Bot worktree
// directory (<worktreeDir>/<repoKey>/<taskSlug>[/...]) without symlink escape,
// dangling symlinks, sensitive ingress traversal, or sensitive subdirectories.
func (p *Policy) IsWorktreePathAllowed(target string) bool {
	if p == nil || p.worktreeDir == "" {
		return false
	}
	return IsWorktreePathAllowed(target, p.worktreeDir)
}

// IsWorktreePathAllowed reports whether target is a valid managed Bot worktree
// path under worktreeDir, porting all ingress, symlink, segment, and subpath guards.
func IsWorktreePathAllowed(target, worktreeDir string) bool {
	trimmed := strings.TrimSpace(target)
	wt := strings.TrimSpace(worktreeDir)
	if trimmed == "" || wt == "" || !filepath.IsAbs(trimmed) || !filepath.IsAbs(wt) {
		return false
	}
	cleanPath := filepath.Clean(trimmed)
	cleanWT := filepath.Clean(wt)

	resolvedWT, overflowWT := resolvePathWithHopCap(cleanWT, maxSymlinkHops)
	if overflowWT || resolvedWT == "" {
		return false
	}
	resolvedPath, overflowPath := resolvePathWithHopCap(cleanPath, maxSymlinkHops)
	if overflowPath || resolvedPath == "" {
		return false
	}
	if !isSameOrUnder(resolvedPath, resolvedWT, false) {
		return false
	}
	rel, err := filepath.Rel(resolvedWT, resolvedPath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}

	// Syntactic ingress guard: cleanPath must end with "/<rel>" and its base prefix
	// must resolve to resolvedWT without traversing extra symlinks or sensitive dirs
	// (handles OS-level aliases like /var -> /private/var while rejecting ~/.ssh/link -> worktree).
	relSuffix := string(filepath.Separator) + rel
	if !strings.HasSuffix(cleanPath, relSuffix) {
		return false
	}
	basePrefix := strings.TrimSuffix(cleanPath, relSuffix)
	if basePrefix == "" {
		return false
	}
	resolvedPrefix, overflowPrefix := resolvePathWithHopCap(basePrefix, maxSymlinkHops)
	if overflowPrefix || resolvedPrefix != resolvedWT {
		return false
	}
	if info, statErr := os.Lstat(basePrefix); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	if !prefixSensitiveSegmentsMatch(basePrefix, resolvedWT) {
		return false
	}

	segs := strings.Split(filepath.ToSlash(rel), "/")
	// Managed worktrees always live at <worktreeDir>/<repoKey>/<taskSlug> (at least 2 segments).
	if len(segs) < 2 {
		return false
	}
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." || IsSensitiveDirName(seg) {
			return false
		}
	}

	// Reject multi-segment sensitive subpaths inside the worktree (e.g. .config/gh).
	lowerRel := "/" + strings.ToLower(filepath.ToSlash(rel))
	for _, sub := range defaultDeniedSubpathList {
		needle := "/" + strings.ToLower(strings.TrimPrefix(sub, "/"))
		if strings.HasSuffix(lowerRel, needle) || strings.Contains(lowerRel, needle+"/") {
			return false
		}
	}

	// If path cannot be fully resolved (e.g. pruned historical worktree or dangling symlink),
	// walk relative components and reject any symlink while still permitting missing dirs.
	if _, evalErr := filepath.EvalSymlinks(cleanPath); evalErr != nil {
		cur := resolvedWT
		for _, seg := range segs {
			cur = filepath.Join(cur, seg)
			info, statErr := os.Lstat(cur)
			if statErr == nil {
				if info.Mode()&os.ModeSymlink != 0 {
					return false
				}
				continue
			}
			if os.IsNotExist(statErr) {
				break
			}
			return false
		}
	}
	return true
}

func prefixSensitiveSegmentsMatch(basePrefix, resolvedWT string) bool {
	allowedCounts := make(map[string]int)
	for _, seg := range strings.Split(filepath.ToSlash(resolvedWT), "/") {
		if IsSensitiveDirName(seg) {
			allowedCounts[strings.ToLower(strings.TrimSpace(seg))]++
		}
	}
	prefixCounts := make(map[string]int)
	for _, seg := range strings.Split(filepath.ToSlash(basePrefix), "/") {
		if IsSensitiveDirName(seg) {
			k := strings.ToLower(strings.TrimSpace(seg))
			prefixCounts[k]++
			if prefixCounts[k] > allowedCounts[k] {
				return false
			}
		}
	}
	return true
}

func hasPathSuffix(p, suffix string, caseInsensitive bool) bool {
	if len(p) < len(suffix) {
		return false
	}
	tail := p[len(p)-len(suffix):]
	if caseInsensitive {
		return strings.EqualFold(tail, suffix)
	}
	return tail == suffix
}

func (p *Policy) prefixSecretSegmentsMatch(basePrefix, resolvedRoot string) bool {
	allowedCounts := make(map[string]int)
	for _, seg := range strings.Split(filepath.ToSlash(resolvedRoot), "/") {
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		if p.IsSecretPath(seg) {
			allowedCounts[pathKey(seg, p.caseInsensitive)]++
		}
	}
	prefixCounts := make(map[string]int)
	for _, seg := range strings.Split(filepath.ToSlash(basePrefix), "/") {
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		if p.IsSecretPath(seg) {
			k := pathKey(seg, p.caseInsensitive)
			prefixCounts[k]++
			if prefixCounts[k] > allowedCounts[k] {
				return false
			}
		}
	}
	return true
}

func prefixDeniedSubpathsMatch(basePrefix, resolvedRoot string) bool {
	lowerBase := "/" + strings.ToLower(strings.Trim(filepath.ToSlash(basePrefix), "/")) + "/"
	lowerRoot := "/" + strings.ToLower(strings.Trim(filepath.ToSlash(resolvedRoot), "/")) + "/"
	for _, sub := range defaultDeniedSubpathList {
		needle := "/" + strings.ToLower(strings.Trim(sub, "/")) + "/"
		if strings.Count(lowerBase, needle) > strings.Count(lowerRoot, needle) {
			return false
		}
	}
	return true
}

// IsManagedRootIngressAllowed reports whether rawPath is a safe ingress path
// into a verified managed root (such as a Workroom scratch or worktree directory).
// It mirrors IsWorktreePathAllowed's syntactic ingress checks so OS-level aliases
// (e.g. /var -> /private/var) remain allowed while symlink ingress or sensitive/
// secret directory traversal outside managedRoot (e.g. ~/.ssh/link -> managedRoot)
// is rejected.
func (p *Policy) IsManagedRootIngressAllowed(rawPath, managedRoot string) bool {
	if p == nil {
		return false
	}
	trimmed := strings.TrimSpace(rawPath)
	mr := strings.TrimSpace(managedRoot)
	if trimmed == "" || mr == "" || !filepath.IsAbs(trimmed) || !filepath.IsAbs(mr) {
		return false
	}
	cleanPath := filepath.Clean(trimmed)
	cleanMR := filepath.Clean(mr)

	resolvedMR, overflowMR := resolvePathWithHopCap(cleanMR, maxSymlinkHops)
	if overflowMR || resolvedMR == "" || IsFilesystemRoot(resolvedMR) || p.isSystemHardDenied(resolvedMR) {
		return false
	}
	resolvedPath, overflowPath := resolvePathWithHopCap(cleanPath, maxSymlinkHops)
	if overflowPath || resolvedPath == "" {
		return false
	}

	rel, ok := relUnderRoot(resolvedMR, resolvedPath, p.caseInsensitive)
	if !ok {
		return false
	}

	var basePrefix string
	if rel == "." {
		basePrefix = cleanPath
	} else {
		relSuffix := string(filepath.Separator) + rel
		if !hasPathSuffix(cleanPath, relSuffix, p.caseInsensitive) {
			return false
		}
		basePrefix = cleanPath[:len(cleanPath)-len(relSuffix)]
		if basePrefix == "" {
			return false
		}
	}

	resolvedPrefix, overflowPrefix := resolvePathWithHopCap(basePrefix, maxSymlinkHops)
	if overflowPrefix || pathKey(resolvedPrefix, p.caseInsensitive) != pathKey(resolvedMR, p.caseInsensitive) {
		return false
	}
	if info, statErr := os.Lstat(basePrefix); statErr != nil || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	if !prefixSensitiveSegmentsMatch(basePrefix, resolvedMR) {
		return false
	}
	if !p.prefixSecretSegmentsMatch(basePrefix, resolvedMR) {
		return false
	}
	if !prefixDeniedSubpathsMatch(basePrefix, resolvedMR) {
		return false
	}
	for _, deny := range p.hardDenyPaths {
		if !isSameOrUnder(basePrefix, deny, p.caseInsensitive) {
			continue
		}
		if p.isExemptWorktreeHardDenyPrefix(deny, resolvedMR) || p.isExemptWorktreeHardDenyPrefix(deny, basePrefix) {
			continue
		}
		return false
	}
	return true
}

func resolveRootPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("empty root path")
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	if eval, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(eval), nil
	}
	// Resolve deepest existing ancestor so symlinked prefixes (e.g. /var -> /private/var)
	// still normalize cleanly if the directory is created later.
	cur := abs
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if eval, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, eval)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Clean(filepath.Join(parts...)), nil
		}
	}
}

// resolvePathWithHopCap resolves symlinks (including dangling symlink chains) up
// to maxHops. If the symlink chain exceeds maxHops (overflow or cycle), it returns
// ("", true) so callers fail closed.
func resolvePathWithHopCap(cleanAbs string, maxHops int) (string, bool) {
	hops, overflow := walkSymlinkChain(cleanAbs, maxHops)
	if overflow {
		return "", true
	}
	if len(hops) == 0 {
		return cleanAbs, false
	}
	return hops[len(hops)-1], false
}

func walkSymlinkChain(cleanAbs string, maxHops int) ([]string, bool) {
	var visited []string
	curTarget := cleanAbs
	for depth := 0; ; depth++ {
		if depth > maxHops {
			return nil, true
		}
		if eval, err := filepath.EvalSymlinks(curTarget); err == nil {
			rc := filepath.Clean(eval)
			if rc != curTarget || len(visited) == 0 {
				visited = append(visited, rc)
			}
			return visited, false
		}
		// Walk upward from curTarget to find either a dangling symlink or deepest existing ancestor.
		cur := curTarget
		var tail []string
		followedSymlink := false
		for {
			if info, err := os.Lstat(cur); err == nil && info.Mode()&os.ModeSymlink != 0 {
				linkTarget, readErr := os.Readlink(cur)
				if readErr != nil || strings.TrimSpace(linkTarget) == "" {
					return nil, true
				}
				next := linkTarget
				if !filepath.IsAbs(next) {
					next = filepath.Join(filepath.Dir(cur), next)
				}
				parts := make([]string, 0, len(tail)+1)
				parts = append(parts, filepath.Clean(next))
				for i := len(tail) - 1; i >= 0; i-- {
					parts = append(parts, tail[i])
				}
				curTarget = filepath.Clean(filepath.Join(parts...))
				visited = append(visited, curTarget)
				followedSymlink = true
				break
			}
			parent := filepath.Dir(cur)
			if parent == cur {
				visited = append(visited, curTarget)
				return visited, false
			}
			tail = append(tail, filepath.Base(cur))
			cur = parent
			if eval, err := filepath.EvalSymlinks(cur); err == nil {
				parts := make([]string, 0, len(tail)+1)
				parts = append(parts, eval)
				for i := len(tail) - 1; i >= 0; i-- {
					parts = append(parts, tail[i])
				}
				resolved := filepath.Clean(filepath.Join(parts...))
				visited = append(visited, resolved)
				return visited, false
			}
		}
		if !followedSymlink {
			return visited, false
		}
	}
}

func pathKey(p string, caseInsensitive bool) string {
	if caseInsensitive {
		return strings.ToLower(p)
	}
	return p
}

func isSameOrUnder(candidate, root string, caseInsensitive bool) bool {
	c := filepath.Clean(candidate)
	r := filepath.Clean(root)
	if caseInsensitive {
		c = strings.ToLower(c)
		r = strings.ToLower(r)
	}
	if c == r {
		return true
	}
	sep := string(filepath.Separator)
	if r == sep || filepath.Dir(r) == r {
		return strings.HasPrefix(c, r)
	}
	return strings.HasPrefix(c, r+sep)
}

// relUnderRoot computes the relative path from root to cand after cleaning both
// paths and verifying isSameOrUnder. When caseInsensitive is true, both paths
// are lowercased prior to filepath.Rel so differing prefix casing on macOS/Windows
// does not produce "../" escapes. Any ".." escape returns ("", false).
func relUnderRoot(root, cand string, caseInsensitive bool) (string, bool) {
	if strings.TrimSpace(root) == "" || strings.TrimSpace(cand) == "" {
		return "", false
	}
	r := filepath.Clean(root)
	c := filepath.Clean(cand)
	if !isSameOrUnder(c, r, caseInsensitive) {
		return "", false
	}
	if caseInsensitive {
		r = strings.ToLower(r)
		c = strings.ToLower(c)
	}
	rel, err := filepath.Rel(r, c)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

func (p *Policy) isSystemHardDenied(cleanAbs string) bool {
	if p == nil {
		return true
	}
	check := func(cand string) bool {
		for _, sys := range p.systemHardDenyPaths {
			if isSameOrUnder(cand, sys, p.caseInsensitive) {
				return true
			}
		}
		return false
	}
	if check(cleanAbs) {
		return true
	}
	resolved, overflow := resolvePathWithHopCap(cleanAbs, maxSymlinkHops)
	if overflow {
		return true
	}
	if resolved != "" && resolved != cleanAbs && check(resolved) {
		return true
	}
	return false
}

func (p *Policy) isExemptWorktreeHardDenyPrefix(deny, cleanWT string) bool {
	for _, exempt := range p.worktreeExemptPrefixes {
		if pathKey(deny, p.caseInsensitive) == pathKey(exempt, p.caseInsensitive) {
			if rel, ok := relUnderRoot(exempt, cleanWT, p.caseInsensitive); ok && rel != "." {
				return true
			}
		}
	}
	return false
}

// IsHostHardDeniedWithinManagedRoot behaves like IsHostHardDenied while
// exempting ONLY $HOME/.hydra and $HOME/.actrl prefixes when absPath lives
// strictly inside a verified managed root (such as a Workroom worktree or
// scratch directory). All other host hard-denies, nested sensitive directory
// segments (.ssh, .hydra, .config/gh), symlink escapes, and >16-hop symlink
// caps remain enforced.
func (p *Policy) IsHostHardDeniedWithinManagedRoot(absPath, managedRoot string) bool {
	if p == nil {
		return true
	}
	trimmed := strings.TrimSpace(absPath)
	if trimmed == "" {
		return true
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return true
	}
	abs = filepath.Clean(abs)
	mr := strings.TrimSpace(managedRoot)
	if mr == "" {
		return p.IsHostHardDenied(abs)
	}
	absMR, err := filepath.Abs(mr)
	if err != nil {
		return true
	}
	cleanMR := filepath.Clean(absMR)
	if resolvedMR, err := resolveRootPath(cleanMR); err == nil && resolvedMR != "" {
		cleanMR = resolvedMR
	}
	return p.isHardDeniedForWorktreeTarget(abs, cleanMR)
}

// isHardDeniedForWorktreeTarget reports whether resolved is host hard-denied,
// granting the managed worktree exemption only when realWT is neither a
// filesystem root nor under any system hard-deny prefix, and only exempting
// $HOME/.hydra or $HOME/.actrl when realWT lives strictly beneath it.
func (p *Policy) isHardDeniedForWorktreeTarget(resolved, realWT string) bool {
	if p == nil {
		return true
	}
	cleanResolved := filepath.Clean(resolved)
	if strings.TrimSpace(realWT) == "" {
		return p.IsHostHardDenied(cleanResolved)
	}
	cleanWT := filepath.Clean(realWT)
	if IsFilesystemRoot(cleanWT) || p.isSystemHardDenied(cleanWT) {
		return p.IsHostHardDenied(cleanResolved)
	}
	if !isSameOrUnder(cleanResolved, cleanWT, p.caseInsensitive) {
		return p.IsHostHardDenied(cleanResolved)
	}

	rel, ok := relUnderRoot(cleanWT, cleanResolved, p.caseInsensitive)
	if !ok {
		return true
	}
	if rel != "." {
		for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
			if IsSensitiveDirName(seg) {
				return true
			}
		}
		lowerRel := "/" + strings.ToLower(filepath.ToSlash(rel))
		for _, sub := range defaultDeniedSubpathList {
			needle := "/" + strings.ToLower(strings.TrimPrefix(sub, "/"))
			if strings.HasSuffix(lowerRel, needle) || strings.Contains(lowerRel, needle+"/") {
				return true
			}
		}
	}

	checkCand := func(cand string) bool {
		for _, deny := range p.hardDenyPaths {
			if !isSameOrUnder(cand, deny, p.caseInsensitive) {
				continue
			}
			if p.isExemptWorktreeHardDenyPrefix(deny, cleanWT) {
				continue
			}
			return true
		}
		if !p.homeResolved {
			baseWT := strings.ToLower(strings.TrimSpace(filepath.Base(cleanWT)))
			if baseWT == ".hydra" || baseWT == ".actrl" {
				return true
			}
			slash := filepath.ToSlash(cleanWT)
			lowerSlash := strings.ToLower(slash)
			for _, sub := range defaultDeniedSubpathList {
				needle := "/" + strings.ToLower(strings.TrimPrefix(sub, "/"))
				if strings.HasSuffix(lowerSlash, needle) || strings.Contains(lowerSlash, needle+"/") {
					return true
				}
			}
			for _, seg := range strings.Split(slash, "/") {
				if seg == "" || seg == "." || seg == ".." {
					continue
				}
				lowerSeg := strings.ToLower(strings.TrimSpace(seg))
				if IsSensitiveDirName(lowerSeg) && lowerSeg != ".hydra" && lowerSeg != ".actrl" {
					return true
				}
			}
		}
		return false
	}

	if checkCand(cleanResolved) {
		return true
	}
	next, overflow := resolvePathWithHopCap(cleanResolved, maxSymlinkHops)
	if overflow {
		return true
	}
	if next != "" && next != cleanResolved {
		if !isSameOrUnder(next, cleanWT, p.caseInsensitive) {
			if p.IsHostHardDenied(next) {
				return true
			}
		} else {
			if relNext, ok := relUnderRoot(cleanWT, next, p.caseInsensitive); ok && relNext != "." {
				for _, seg := range strings.Split(filepath.ToSlash(relNext), "/") {
					if IsSensitiveDirName(seg) {
						return true
					}
				}
				lowerRelNext := "/" + strings.ToLower(filepath.ToSlash(relNext))
				for _, sub := range defaultDeniedSubpathList {
					needle := "/" + strings.ToLower(strings.TrimPrefix(sub, "/"))
					if strings.HasSuffix(lowerRelNext, needle) || strings.Contains(lowerRelNext, needle+"/") {
						return true
					}
				}
			}
			if checkCand(next) {
				return true
			}
		}
	}
	return false
}
