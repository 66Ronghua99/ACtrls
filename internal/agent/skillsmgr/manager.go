package skillsmgr

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/protocol"
	bundledskills "github.com/66Ronghua99/Hydra/skills"
)

const (
	manifestVersion  = 1
	manifestFileName = ".manifest.json"
)

type targetDef struct {
	Agent   string
	Label   string
	RelPath []string // relative to homeDir
}

var defaultTargetDefs = []targetDef{
	{Agent: "agy", Label: "Antigravity (agy)", RelPath: []string{".gemini", "skills"}},
	{Agent: "codex", Label: "Codex CLI", RelPath: []string{".codex", "skills"}},
	{Agent: "omp", Label: "Oh My Pi (omp)", RelPath: []string{".omp", "agent", "skills"}},
	{Agent: "kimi-code", Label: "Kimi Code", RelPath: []string{".kimi-code", "skills"}},
}

type manifestSkillRecord struct {
	SHA256 string `json:"sha256"`
}

type manifestLinkRecord struct {
	Agent            string `json:"agent"`
	Skill            string `json:"skill"`
	LinkPath         string `json:"link_path"`
	ResolvedLinkPath string `json:"resolved_link_path,omitempty"`
	TargetPath       string `json:"target_path"`
}

type manifest struct {
	Version    int                            `json:"version"`
	BundleHash string                         `json:"bundle_hash"`
	UpdatedAt  int64                          `json:"updated_at"`
	Skills     map[string]manifestSkillRecord `json:"skills"`
	Links      []manifestLinkRecord           `json:"links"`
}

// Options configures a skills Manager. Zero fields fall back to user home defaults.
type Options struct {
	HomeDir    string
	ManagedDir string // defaults to filepath.Join(HomeDir, ".hydra", "skills")
	ListSkills func() ([]bundledskills.BundledSkill, string, error)
	LookPath   func(file string) (string, error)
	NowFunc    func() time.Time
}

// Manager manages Hydra bundled platform skills in a unified managed directory
// (~/.hydra/skills/) and links them safely into local CLI agents' skills directories.
type Manager struct {
	mu         sync.Mutex
	cfg        *config.Config
	homeDir    string
	managedDir string
	listSkills func() ([]bundledskills.BundledSkill, string, error)
	lookPath   func(file string) (string, error)
	nowFunc    func() time.Time
}

func NewManager(cfg *config.Config, opts Options) *Manager {
	home := strings.TrimSpace(opts.HomeDir)
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	managedDir := strings.TrimSpace(opts.ManagedDir)
	if managedDir == "" && home != "" {
		managedDir = filepath.Join(home, ".hydra", "skills")
	}
	listFn := opts.ListSkills
	if listFn == nil {
		listFn = bundledskills.List
	}
	lookFn := opts.LookPath
	if lookFn == nil {
		lookFn = exec.LookPath
	}
	nowFn := opts.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Manager{
		cfg:        cfg,
		homeDir:    home,
		managedDir: managedDir,
		listSkills: listFn,
		lookPath:   lookFn,
		nowFunc:    nowFn,
	}
}

func normalizeAgentID(raw string) (string, bool) {
	id := strings.ToLower(strings.TrimSpace(raw))
	switch id {
	case "agy", "codex", "omp", "kimi-code":
		return id, true
	case "kimi":
		return "kimi-code", true
	default:
		return "", false
	}
}

func (m *Manager) enabledSet() map[string]bool {
	out := make(map[string]bool)
	if m.cfg == nil {
		return out
	}
	for _, raw := range m.cfg.EnabledCLIs {
		if norm, ok := normalizeAgentID(raw); ok {
			out[norm] = true
		}
	}
	return out
}

func (m *Manager) enabledList() []string {
	set := m.enabledSet()
	var list []string
	for _, td := range defaultTargetDefs {
		if set[td.Agent] {
			list = append(list, td.Agent)
		}
	}
	return list
}

func (m *Manager) targetDir(td targetDef) string {
	parts := append([]string{m.homeDir}, td.RelPath...)
	return filepath.Join(parts...)
}

func (m *Manager) findCLIBinary(name string) string {
	if p, err := m.lookPath(name); err == nil && strings.TrimSpace(p) != "" {
		return p
	}
	// Check common user-local fallback locations if PATH in launchd/systemd is narrow.
	candidates := []string{}
	if m.homeDir != "" {
		candidates = append(candidates, filepath.Join(m.homeDir, ".local", "bin", name))
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), name))
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return c
		}
	}
	return ""
}

// findHydraCLI locates the primary `hydra` CLI binary, falling back to legacy `actrl`
// during transition if `hydra` is not yet installed.
func (m *Manager) findHydraCLI() string {
	if p := m.findCLIBinary("hydra"); p != "" {
		return p
	}
	return m.findCLIBinary("actrl")
}

// canonicalPath resolves symlinks for the longest existing prefix of p and appends the remainder.
func canonicalPath(p string) string {
	if p == "" {
		return ""
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved)
	}
	cur := abs
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, tail...)
			return filepath.Clean(filepath.Join(parts...))
		}
	}
	return filepath.Clean(abs)
}

func fileSHA256(path string) (string, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), true
}

func (m *Manager) loadManifest() manifest {
	out := manifest{
		Version: manifestVersion,
		Skills:  make(map[string]manifestSkillRecord),
	}
	raw, err := os.ReadFile(filepath.Join(m.managedDir, manifestFileName))
	if err != nil {
		return out
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return manifest{
			Version: manifestVersion,
			Skills:  make(map[string]manifestSkillRecord),
		}
	}
	if out.Skills == nil {
		out.Skills = make(map[string]manifestSkillRecord)
	}
	return out
}

func (m *Manager) saveManifest(mf manifest) error {
	mf.Version = manifestVersion
	raw, err := json.MarshalIndent(mf, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writeFileAtomic(filepath.Join(m.managedDir, manifestFileName), raw, 0o600)
}

func writeFileAtomic(dst string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".hydra-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (m *Manager) managedCanonicalDir() string {
	return canonicalPath(m.managedDir)
}

// pointsInsideManaged returns true if symlink at linkPath resolves to a path equal to or inside managedDir.
func (m *Manager) inspectSymlinkTarget(linkPath string) (isSymlink bool, resolvedTarget string, err error) {
	info, err := os.Lstat(linkPath)
	if err != nil {
		return false, "", err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return false, "", nil
	}
	rawTarget, err := os.Readlink(linkPath)
	if err != nil {
		return true, "", err
	}
	if !filepath.IsAbs(rawTarget) {
		rawTarget = filepath.Join(filepath.Dir(linkPath), rawTarget)
	}
	return true, canonicalPath(rawTarget), nil
}

func isPathWithin(base, target string) bool {
	if base == "" || target == "" {
		return false
	}
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func isSafeSkillName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			continue
		}
		if c == '.' && i > 0 {
			continue
		}
		return false
	}
	return true
}

func (m *Manager) removeManagedSkillDir(skillName, managedCanon string) {
	if !isSafeSkillName(skillName) {
		return
	}
	skillDir := filepath.Join(m.managedDir, skillName)
	canonDir := canonicalPath(skillDir)
	if canonDir == managedCanon || !isPathWithin(managedCanon, canonDir) {
		return
	}
	if info, err := os.Lstat(skillDir); err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
		_ = os.RemoveAll(skillDir)
	}
}

// Status inspects the local managed skills directory, embedded bundle, and all known Agent target dirs.
func (m *Manager) Status() (*protocol.MachineSkillsStatusResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.statusLocked()
}

func (m *Manager) statusLocked() (*protocol.MachineSkillsStatusResponse, error) {
	if strings.TrimSpace(m.homeDir) == "" {
		return nil, fmt.Errorf("user home directory could not be resolved")
	}
	bundled, bundleHash, err := m.listSkills()
	if err != nil {
		return nil, err
	}
	mf := m.loadManifest()
	enabled := m.enabledSet()
	managedCanon := m.managedCanonicalDir()

	skillStatusByName := make(map[string]string, len(bundled))
	skillStatuses := make([]protocol.BundledSkillStatus, 0, len(bundled))
	for _, sk := range bundled {
		mdPath := filepath.Join(m.managedDir, sk.Name, "SKILL.md")
		st := "missing"
		if diskHash, ok := fileSHA256(mdPath); ok {
			if diskHash == sk.SHA256 {
				st = "installed"
			} else {
				st = "outdated"
			}
		}
		skillStatusByName[sk.Name] = st
		skillStatuses = append(skillStatuses, protocol.BundledSkillStatus{
			Name:          sk.Name,
			Description:   sk.Description,
			SHA256:        sk.SHA256,
			ManagedStatus: st,
		})
	}

	// Precompute resolved directories to identify shared targets (e.g., dotfiles symlinked skills dirs).
	type targetMeta struct {
		def          targetDef
		dir          string
		exists       bool
		isSymlinkDir bool
		resolvedDir  string
	}
	metas := make([]targetMeta, 0, len(defaultTargetDefs))
	byResolved := make(map[string][]string)
	for _, td := range defaultTargetDefs {
		dir := m.targetDir(td)
		isSym := false
		exists := false
		if linfo, err := os.Lstat(dir); err == nil {
			isSym = linfo.Mode()&os.ModeSymlink != 0
			if sinfo, serr := os.Stat(dir); serr == nil && sinfo.IsDir() {
				exists = true
			}
		}
		resDir := canonicalPath(dir)
		metas = append(metas, targetMeta{
			def:          td,
			dir:          dir,
			exists:       exists,
			isSymlinkDir: isSym,
			resolvedDir:  resDir,
		})
		byResolved[resDir] = append(byResolved[resDir], td.Agent)
	}

	targets := make([]protocol.AgentSkillsTargetStatus, 0, len(metas))
	var conflicts []string
	needsUpdate := false

	for _, tm := range metas {
		var shared []string
		for _, other := range byResolved[tm.resolvedDir] {
			if other != tm.def.Agent {
				shared = append(shared, other)
			}
		}

		links := make([]protocol.AgentSkillLinkStatus, 0, len(bundled))
		installedCount := 0
		outdatedCount := 0
		missingCount := 0
		conflictCount := 0

		for _, sk := range bundled {
			linkPath := filepath.Join(tm.dir, sk.Name)
			expectedTarget := canonicalPath(filepath.Join(m.managedDir, sk.Name))
			linkSt := protocol.AgentSkillLinkStatus{
				Skill:    sk.Name,
				LinkPath: linkPath,
			}

			isSym, resolvedTarget, lerr := m.inspectSymlinkTarget(linkPath)
			switch {
			case errors.Is(lerr, os.ErrNotExist):
				linkSt.Status = "missing"
				missingCount++
			case lerr != nil:
				linkSt.Status = "conflict"
				linkSt.ExistingTarget = lerr.Error()
				conflictCount++
			case !isSym:
				linkSt.Status = "conflict"
				linkSt.ExistingTarget = "existing non-symlink file or directory"
				conflictCount++
			case resolvedTarget == expectedTarget:
				if skillStatusByName[sk.Name] == "installed" {
					linkSt.Status = "installed"
					installedCount++
				} else {
					linkSt.Status = "outdated"
					outdatedCount++
				}
			case isPathWithin(managedCanon, resolvedTarget):
				linkSt.Status = "outdated"
				linkSt.ExistingTarget = resolvedTarget
				outdatedCount++
			default:
				linkSt.Status = "conflict"
				linkSt.ExistingTarget = resolvedTarget
				conflictCount++
			}
			if linkSt.Status == "conflict" {
				conflicts = append(conflicts, fmt.Sprintf("%s/%s: %s", tm.def.Agent, sk.Name, linkSt.ExistingTarget))
			}
			links = append(links, linkSt)
		}

		targetStatus := "not_installed"
		switch {
		case conflictCount > 0:
			targetStatus = "conflict"
		case outdatedCount > 0:
			targetStatus = "outdated"
		case installedCount == len(bundled) && len(bundled) > 0:
			targetStatus = "installed"
		case installedCount > 0:
			targetStatus = "partial"
		default:
			targetStatus = "not_installed"
		}

		isEnabled := enabled[tm.def.Agent]
		if targetStatus == "outdated" || targetStatus == "partial" {
			needsUpdate = true
		} else if isEnabled && targetStatus == "not_installed" {
			needsUpdate = true
		}

		targets = append(targets, protocol.AgentSkillsTargetStatus{
			Agent:        tm.def.Agent,
			Label:        tm.def.Label,
			Enabled:      isEnabled,
			SkillsDir:    tm.dir,
			DirExists:    tm.exists,
			IsSymlinkDir: tm.isSymlinkDir,
			ResolvedDir:  tm.resolvedDir,
			SharedWith:   shared,
			Status:       targetStatus,
			Skills:       links,
		})
	}

	cliPath := m.findHydraCLI()
	return &protocol.MachineSkillsStatusResponse{
		ManagedDir:        m.managedDir,
		BundleHash:        bundleHash,
		ManifestUpdatedAt: mf.UpdatedAt,
		ActrlCLIPath:      cliPath,
		ActrlCLIAvailable: cliPath != "",
		EnabledCLIs:       m.enabledList(),
		Skills:            skillStatuses,
		Targets:           targets,
		NeedsUpdate:       needsUpdate,
		Conflicts:         conflicts,
	}, nil
}

func (m *Manager) resolveSelectedAgents(requested []string, defaultToEnabled bool) ([]targetDef, error) {
	defByAgent := make(map[string]targetDef, len(defaultTargetDefs))
	for _, td := range defaultTargetDefs {
		defByAgent[td.Agent] = td
	}

	if len(requested) > 0 {
		seen := make(map[string]bool)
		out := make([]targetDef, 0, len(requested))
		for _, raw := range requested {
			norm, ok := normalizeAgentID(raw)
			if !ok {
				return nil, &protocol.RPCError{
					Code:    protocol.ErrBadRequest,
					Message: fmt.Sprintf("unknown agent target %q (expected agy, codex, omp, or kimi-code)", raw),
				}
			}
			if seen[norm] {
				continue
			}
			seen[norm] = true
			out = append(out, defByAgent[norm])
		}
		return out, nil
	}

	if defaultToEnabled {
		enabled := m.enabledSet()
		var out []targetDef
		for _, td := range defaultTargetDefs {
			if enabled[td.Agent] {
				out = append(out, td)
			}
		}
		if len(out) > 0 {
			return out, nil
		}
	}
	return append([]targetDef(nil), defaultTargetDefs...), nil
}

// Sync extracts/updates all bundled skills into ~/.hydra/skills/, cleans obsolete managed
// skills/links recorded in .manifest.json, and installs/repairs per-skill symlinks for the selected agents.
func (m *Manager) Sync(agents []string) (*protocol.MachineSkillsStatusResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if strings.TrimSpace(m.homeDir) == "" {
		return nil, fmt.Errorf("user home directory could not be resolved")
	}
	if m.managedDir == "" {
		return nil, fmt.Errorf("managed skills directory is not configured")
	}
	selected, err := m.resolveSelectedAgents(agents, true)
	if err != nil {
		return nil, err
	}
	bundled, bundleHash, err := m.listSkills()
	if err != nil {
		return nil, err
	}

	// Guard against symlinked managed directory.
	if info, err := os.Lstat(m.managedDir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("refusing to write into symlinked managed skills directory %q", m.managedDir)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("managed skills path %q is not a directory", m.managedDir)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("stat managed dir: %w", err)
	}
	if err := os.MkdirAll(m.managedDir, 0o755); err != nil {
		return nil, fmt.Errorf("create managed skills dir: %w", err)
	}

	prevMF := m.loadManifest()
	managedCanon := m.managedCanonicalDir()

	// 1. Write/update every bundled skill atomically into ~/.hydra/skills/<name>/SKILL.md.
	currentSkillSet := make(map[string]bool, len(bundled))
	newSkillsMap := make(map[string]manifestSkillRecord, len(bundled))
	for _, sk := range bundled {
		currentSkillSet[sk.Name] = true
		skillDir := filepath.Join(m.managedDir, sk.Name)
		if info, err := os.Lstat(skillDir); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("refusing to write into symlinked skill directory %q", skillDir)
		}
		if err := os.MkdirAll(skillDir, 0o755); err != nil {
			return nil, fmt.Errorf("create skill dir %s: %w", sk.Name, err)
		}
		if err := writeFileAtomic(filepath.Join(skillDir, "SKILL.md"), sk.Content, 0o644); err != nil {
			return nil, fmt.Errorf("write skill %s: %w", sk.Name, err)
		}
		newSkillsMap[sk.Name] = manifestSkillRecord{SHA256: sk.SHA256}
	}

	// 2. Prune obsolete skills previously managed by Hydra that are no longer in the bundle.
	for _, rec := range prevMF.Links {
		if currentSkillSet[rec.Skill] {
			continue
		}
		m.removeIfManagedSymlink(rec.LinkPath, managedCanon)
		if rec.ResolvedLinkPath != "" && rec.ResolvedLinkPath != rec.LinkPath {
			m.removeIfManagedSymlink(rec.ResolvedLinkPath, managedCanon)
		}
	}
	for oldSkill := range prevMF.Skills {
		if currentSkillSet[oldSkill] {
			continue
		}
		m.removeManagedSkillDir(oldSkill, managedCanon)
	}

	// 3. Create or repair symlinks for each selected target, deduplicating shared resolved dirs.
	activeLinks := make([]manifestLinkRecord, 0, len(selected)*len(bundled))
	activeResolvedPaths := make(map[string]bool)
	seenTargetLink := make(map[string]bool) // resolvedDir + "/" + skill

	for _, td := range selected {
		dir := m.targetDir(td)
		if linfo, lerr := os.Lstat(dir); lerr == nil && linfo.Mode()&os.ModeSymlink != 0 {
			// Directory itself is a symlink (e.g. ~/.gemini/skills -> ~/dotfiles/skills).
			// Verify the symlink target resolves to an existing directory (not dangling).
			sinfo, serr := os.Stat(dir)
			if serr != nil {
				return nil, fmt.Errorf("agent %s skills directory %q is a broken symlink: %w", td.Agent, dir, serr)
			}
			if !sinfo.IsDir() {
				return nil, fmt.Errorf("agent %s skills path %q is not a directory", td.Agent, dir)
			}
		} else if errors.Is(lerr, os.ErrNotExist) {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create skills dir for %s (%s): %w", td.Agent, dir, err)
			}
		} else if lerr != nil {
			return nil, fmt.Errorf("stat skills dir for %s: %w", td.Agent, lerr)
		} else if !linfo.IsDir() {
			return nil, fmt.Errorf("agent %s skills path %q is not a directory", td.Agent, dir)
		}

		resolvedDir := canonicalPath(dir)
		for _, sk := range bundled {
			linkPath := filepath.Join(dir, sk.Name)
			resolvedLinkPath := filepath.Join(resolvedDir, sk.Name)
			targetPath := filepath.Join(m.managedDir, sk.Name)
			expectedTargetCanon := canonicalPath(targetPath)

			dedupKey := resolvedLinkPath
			linked := false

			if seenTargetLink[dedupKey] {
				linked = true
			} else {
				isSym, existingTarget, lerr := m.inspectSymlinkTarget(linkPath)
				switch {
				case errors.Is(lerr, os.ErrNotExist):
					if err := os.Symlink(targetPath, linkPath); err != nil {
						return nil, fmt.Errorf("symlink %s -> %s: %w", linkPath, targetPath, err)
					}
					linked = true
				case lerr == nil && isSym && existingTarget == expectedTargetCanon:
					linked = true
				case lerr == nil && isSym && isPathWithin(managedCanon, existingTarget):
					// Stale symlink pointing inside our managed dir: atomically replace.
					_ = os.Remove(linkPath)
					if err := os.Symlink(targetPath, linkPath); err != nil {
						return nil, fmt.Errorf("relink %s -> %s: %w", linkPath, targetPath, err)
					}
					linked = true
				default:
					// Conflict with user-owned file, directory, or foreign symlink: never overwrite!
					linked = false
				}
				if linked {
					seenTargetLink[dedupKey] = true
				}
			}

			if linked {
				activeResolvedPaths[resolvedLinkPath] = true
				activeLinks = append(activeLinks, manifestLinkRecord{
					Agent:            td.Agent,
					Skill:            sk.Name,
					LinkPath:         linkPath,
					ResolvedLinkPath: resolvedLinkPath,
					TargetPath:       targetPath,
				})
			}
		}
	}

	// Preserve manifest link records for agents that were NOT part of this selective sync,
	// while cleaning up any moved symlink paths belonging to agents that WERE synced.
	selectedSet := make(map[string]bool, len(selected))
	for _, td := range selected {
		selectedSet[td.Agent] = true
	}
	for _, prev := range prevMF.Links {
		if !currentSkillSet[prev.Skill] {
			continue
		}
		if selectedSet[prev.Agent] {
			// If an agent's skills directory symlink moved since last sync, clean the old managed symlink.
			if prev.ResolvedLinkPath != "" && !activeResolvedPaths[prev.ResolvedLinkPath] {
				m.removeIfManagedSymlink(prev.ResolvedLinkPath, managedCanon)
			}
			continue
		}
		// Keep valid links for untouched agents.
		if isSym, target, err := m.inspectSymlinkTarget(prev.LinkPath); err == nil && isSym && isPathWithin(managedCanon, target) {
			activeLinks = append(activeLinks, prev)
		}
	}

	sort.Slice(activeLinks, func(i, j int) bool {
		if activeLinks[i].Agent != activeLinks[j].Agent {
			return activeLinks[i].Agent < activeLinks[j].Agent
		}
		return activeLinks[i].Skill < activeLinks[j].Skill
	})

	newMF := manifest{
		Version:    manifestVersion,
		BundleHash: bundleHash,
		UpdatedAt:  m.nowFunc().Unix(),
		Skills:     newSkillsMap,
		Links:      activeLinks,
	}
	if err := m.saveManifest(newMF); err != nil {
		return nil, fmt.Errorf("save skills manifest: %w", err)
	}
	return m.statusLocked()
}

// Uninstall removes Hydra-managed symlinks for the selected agents (or all agents if empty).
// It never removes user-owned files, directories, or symlinks pointing outside ~/.hydra/skills/.
func (m *Manager) Uninstall(agents []string) (*protocol.MachineSkillsStatusResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if strings.TrimSpace(m.homeDir) == "" {
		return nil, fmt.Errorf("user home directory could not be resolved")
	}
	selected, err := m.resolveSelectedAgents(agents, false)
	if err != nil {
		return nil, err
	}
	bundled, _, err := m.listSkills()
	if err != nil {
		return nil, err
	}
	prevMF := m.loadManifest()
	managedCanon := m.managedCanonicalDir()

	selectedSet := make(map[string]bool, len(selected))
	for _, td := range selected {
		selectedSet[td.Agent] = true
		dir := m.targetDir(td)
		for _, sk := range bundled {
			m.removeIfManagedSymlink(filepath.Join(dir, sk.Name), managedCanon)
		}
	}

	remainingLinks := make([]manifestLinkRecord, 0, len(prevMF.Links))
	for _, rec := range prevMF.Links {
		if selectedSet[rec.Agent] {
			m.removeIfManagedSymlink(rec.LinkPath, managedCanon)
			if rec.ResolvedLinkPath != "" && rec.ResolvedLinkPath != rec.LinkPath {
				m.removeIfManagedSymlink(rec.ResolvedLinkPath, managedCanon)
			}
			continue
		}
		if isSym, target, err := m.inspectSymlinkTarget(rec.LinkPath); err == nil && isSym && isPathWithin(managedCanon, target) {
			remainingLinks = append(remainingLinks, rec)
		}
	}

	// If no managed links remain anywhere on disk across all targets, also clean managed skill files.
	anyRemaining := len(remainingLinks) > 0
	if !anyRemaining {
		for _, td := range defaultTargetDefs {
			dir := m.targetDir(td)
			for _, sk := range bundled {
				if isSym, target, err := m.inspectSymlinkTarget(filepath.Join(dir, sk.Name)); err == nil && isSym && isPathWithin(managedCanon, target) {
					anyRemaining = true
					break
				}
			}
		}
	}

	if !anyRemaining {
		for _, sk := range bundled {
			m.removeManagedSkillDir(sk.Name, managedCanon)
		}
		for oldSkill := range prevMF.Skills {
			m.removeManagedSkillDir(oldSkill, managedCanon)
		}
		_ = os.Remove(filepath.Join(m.managedDir, manifestFileName))
	} else {
		prevMF.Links = remainingLinks
		prevMF.UpdatedAt = m.nowFunc().Unix()
		if err := m.saveManifest(prevMF); err != nil {
			return nil, fmt.Errorf("save skills manifest: %w", err)
		}
	}

	return m.statusLocked()
}

func (m *Manager) removeIfManagedSymlink(linkPath, managedCanon string) {
	if linkPath == "" {
		return
	}
	isSym, target, err := m.inspectSymlinkTarget(linkPath)
	if err != nil || !isSym {
		return
	}
	if isPathWithin(managedCanon, target) {
		_ = os.Remove(linkPath)
	}
}
