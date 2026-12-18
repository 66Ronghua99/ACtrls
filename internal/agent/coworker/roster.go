package coworker

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/66Ronghua99/Hydra/internal/agent/fspolicy"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

const (
	coworkerConfigFile = "coworker.yaml"
	coworkerSoulFile   = "SOUL.md"
	coworkerMemoryFile = "MEMORY.md"
)

type coworkerYAMLConfig struct {
	ID          string                    `yaml:"id"`
	Name        string                    `yaml:"name"`
	Title       string                    `yaml:"title,omitempty"`
	Avatar      string                    `yaml:"avatar,omitempty"`
	Color       string                    `yaml:"color,omitempty"`
	Description string                    `yaml:"description,omitempty"`
	Runtime     coworkerYAMLRuntime       `yaml:"runtime"`
	Permissions coworkerYAMLPermissions   `yaml:"permissions,omitempty"`
	Skills      []string                  `yaml:"skills,omitempty"`
}

type coworkerYAMLRuntime struct {
	CLI       string `yaml:"cli"`
	Model     string `yaml:"model,omitempty"`
	Effort    string `yaml:"effort,omitempty"`
	AgentMode string `yaml:"agent_mode,omitempty"`
}

type coworkerYAMLPermissions struct {
	CLIPermission string `yaml:"cli_permission,omitempty"`
}

// Roster manages global (~/.hydra/coworkers/) and repo-local (<project>/.hydra/coworkers/)
// Coworker blueprints along with Owner trust verification via Store.
type Roster struct {
	globalDir string
	store     *Store
	policy    *fspolicy.Policy
	mu        sync.Mutex
}

// NewRoster creates a Roster rooted at globalDir (defaulting to ~/.hydra if empty).
// store is optional (required for repo-local trust verification); policy is optional
// (recommended to enforce allowed workspace roots for repo-local scope roots).
func NewRoster(globalDir string, store *Store, policy *fspolicy.Policy) *Roster {
	dir := strings.TrimSpace(globalDir)
	if dir == "" {
		if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
			dir = filepath.Join(home, ".hydra")
		} else {
			dir = ".hydra"
		}
	}
	return &Roster{
		globalDir: filepath.Clean(dir),
		store:     store,
		policy:    policy,
	}
}

// GlobalDir returns the base global Hydra directory (e.g. ~/.hydra).
func (r *Roster) GlobalDir() string {
	return r.globalDir
}

// GlobalCoworkersDir returns the global coworkers roster directory (<GlobalDir>/coworkers).
func (r *Roster) GlobalCoworkersDir() string {
	return filepath.Join(r.globalDir, "coworkers")
}

func (r *Roster) scopeBaseDir(scopeRoot string) (normScope string, rootDir string, baseDir string, err error) {
	normScope, err = NormalizeScopeRoot(scopeRoot, r.policy)
	if err != nil {
		return "", "", "", err
	}
	if normScope == "" {
		rootDir = r.globalDir
		baseDir = r.GlobalCoworkersDir()
	} else {
		rootDir = normScope
		baseDir = filepath.Join(normScope, ".hydra", "coworkers")
	}
	if err := ensureContainedPath(rootDir, baseDir); err != nil {
		return "", "", "", err
	}
	return normScope, rootDir, baseDir, nil
}

// CoworkerDir resolves and validates the directory path for a coworker blueprint,
// rejecting symlink escapes outside the scope root and its coworkers directory.
func (r *Roster) CoworkerDir(scopeRoot, id string) (string, string, error) {
	if err := ValidateCoworkerID(id); err != nil {
		return "", "", err
	}
	normScope, rootDir, baseDir, err := r.scopeBaseDir(scopeRoot)
	if err != nil {
		return "", "", err
	}
	targetDir := filepath.Join(baseDir, id)
	if err := ensureContainedPath(rootDir, targetDir); err != nil {
		return "", "", err
	}
	if err := ensureContainedPath(baseDir, targetDir); err != nil {
		return "", "", err
	}
	return normScope, targetDir, nil
}

// List discovers all Coworker blueprints in the global roster and any provided repo-local scopeRoots.
func (r *Roster) List(scopeRoots []string) ([]protocol.CoworkerSummary, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	results := make([]protocol.CoworkerSummary, 0)
	globalItems, err := r.listScopeLocked("")
	if err != nil {
		return nil, err
	}
	results = append(results, globalItems...)

	seenScopes := make(map[string]struct{}, len(scopeRoots))
	for _, rawScope := range scopeRoots {
		if strings.TrimSpace(rawScope) == "" {
			continue
		}
		normScope, err := NormalizeScopeRoot(rawScope, r.policy)
		if err != nil {
			return nil, err
		}
		if _, dup := seenScopes[normScope]; dup {
			continue
		}
		seenScopes[normScope] = struct{}{}
		repoItems, err := r.listScopeLocked(normScope)
		if err != nil {
			return nil, err
		}
		results = append(results, repoItems...)
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].ScopeRoot != results[j].ScopeRoot {
			return results[i].ScopeRoot < results[j].ScopeRoot
		}
		return results[i].ID < results[j].ID
	})
	return results, nil
}

func (r *Roster) listScopeLocked(normScope string) ([]protocol.CoworkerSummary, error) {
	var rootDir, baseDir string
	if normScope == "" {
		rootDir = r.globalDir
		baseDir = r.GlobalCoworkersDir()
	} else {
		rootDir = normScope
		baseDir = filepath.Join(normScope, ".hydra", "coworkers")
	}

	if err := ensureContainedPath(rootDir, baseDir); err != nil {
		return nil, err
	}

	entries, err := os.ReadDir(baseDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read coworkers dir %s: %w", baseDir, err)
	}

	out := make([]protocol.CoworkerSummary, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if err := ValidateCoworkerID(name); err != nil {
			continue
		}
		dir := filepath.Join(baseDir, name)
		if err := ensureContainedPath(rootDir, dir); err != nil {
			continue
		}
		if err := ensureContainedPath(baseDir, dir); err != nil {
			continue
		}
		info, statErr := os.Stat(dir)
		if statErr != nil || !info.IsDir() {
			continue
		}
		detail, loadErr := r.loadCoworkerLocked(normScope, name, dir)
		if loadErr != nil {
			out = append(out, protocol.CoworkerSummary{
				ID:              name,
				ScopeRoot:       normScope,
				Name:            name,
				TrustStatus:     TrustStatusUntrusted,
				ValidationError: loadErr.Error(),
				UpdatedAt:       info.ModTime().Unix(),
			})
			continue
		}
		out = append(out, detail.Summary)
	}
	return out, nil
}

// Get loads a single Coworker blueprint (summary + SOUL.md + MEMORY.md).
func (r *Roster) Get(scopeRoot, id string) (protocol.CoworkerDetail, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	normScope, dir, err := r.CoworkerDir(scopeRoot, id)
	if err != nil {
		return protocol.CoworkerDetail{}, err
	}
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return protocol.CoworkerDetail{}, fmt.Errorf("%w: coworker %q", ErrNotFound, id)
		}
		return protocol.CoworkerDetail{}, err
	}
	return r.loadCoworkerLocked(normScope, id, dir)
}

func (r *Roster) loadCoworkerLocked(normScope, id, dir string) (protocol.CoworkerDetail, error) {
	yamlPath := filepath.Join(dir, coworkerConfigFile)
	soulPath := filepath.Join(dir, coworkerSoulFile)
	memoryPath := filepath.Join(dir, coworkerMemoryFile)

	for _, p := range []string{yamlPath, soulPath, memoryPath} {
		if err := ensureContainedPath(dir, p); err != nil {
			return protocol.CoworkerDetail{}, err
		}
	}

	yamlBytes, err := os.ReadFile(yamlPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return protocol.CoworkerDetail{}, fmt.Errorf("%w: missing %s", ErrNotFound, coworkerConfigFile)
		}
		return protocol.CoworkerDetail{}, fmt.Errorf("read %s: %w", coworkerConfigFile, err)
	}

	var cfg coworkerYAMLConfig
	if err := yaml.Unmarshal(yamlBytes, &cfg); err != nil {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: parse %s: %v", ErrInvalidInput, coworkerConfigFile, err)
	}
	if cfg.ID != "" && cfg.ID != id {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: coworker.yaml id %q does not match directory %q", ErrInvalidInput, cfg.ID, id)
	}
	cfg.ID = id
	if strings.TrimSpace(cfg.Name) == "" {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: coworker name is required", ErrInvalidInput)
	}
	if strings.TrimSpace(cfg.Runtime.CLI) == "" {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: runtime.cli is required", ErrInvalidInput)
	}
	perm, err := NormalizeCLIPermission(cfg.Permissions.CLIPermission)
	if err != nil {
		return protocol.CoworkerDetail{}, err
	}

	soulBytes, err := os.ReadFile(soulPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return protocol.CoworkerDetail{}, fmt.Errorf("read %s: %w", coworkerSoulFile, err)
	}
	memoryBytes, err := os.ReadFile(memoryPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return protocol.CoworkerDetail{}, fmt.Errorf("read %s: %w", coworkerMemoryFile, err)
	}

	configHash := ComputeConfigHash(yamlBytes, soulBytes)
	trustStatus, err := r.evaluateTrustLocked(normScope, id, configHash)
	if err != nil {
		return protocol.CoworkerDetail{}, err
	}

	updatedAt := maxModTime(yamlPath, soulPath, memoryPath)
	skills := make([]string, len(cfg.Skills))
	copy(skills, cfg.Skills)

	summary := protocol.CoworkerSummary{
		ID:          id,
		ScopeRoot:   normScope,
		Name:        strings.TrimSpace(cfg.Name),
		Title:       strings.TrimSpace(cfg.Title),
		Avatar:      strings.TrimSpace(cfg.Avatar),
		Color:       strings.TrimSpace(cfg.Color),
		Description: strings.TrimSpace(cfg.Description),
		Runtime: protocol.CoworkerRuntimeSpec{
			CLI:       strings.TrimSpace(cfg.Runtime.CLI),
			Model:     strings.TrimSpace(cfg.Runtime.Model),
			Effort:    strings.TrimSpace(cfg.Runtime.Effort),
			AgentMode: strings.TrimSpace(cfg.Runtime.AgentMode),
		},
		Permissions: protocol.CoworkerPermissionsSpec{
			CLIPermission: perm,
		},
		Skills:      skills,
		TrustStatus: trustStatus,
		ConfigHash:  configHash,
		SoulPreview: SoulPreview(string(soulBytes)),
		UpdatedAt:   updatedAt,
	}

	return protocol.CoworkerDetail{
		Summary:  summary,
		SoulMD:   string(soulBytes),
		MemoryMD: string(memoryBytes),
	}, nil
}

func (r *Roster) evaluateTrustLocked(normScope, id, configHash string) (string, error) {
	// Global Owner-managed blueprints are implicitly trusted.
	if normScope == "" {
		return TrustStatusTrusted, nil
	}
	// Repo-local blueprints strictly require an explicit matching config_hash in SQLite.
	if r.store == nil {
		return TrustStatusUntrusted, nil
	}
	rec, found, err := r.store.GetCoworkerTrust(normScope, id)
	if err != nil {
		return "", err
	}
	if !found || !rec.Trusted {
		return TrustStatusUntrusted, nil
	}
	if rec.ConfigHash != configHash {
		return TrustStatusModified, nil
	}
	return TrustStatusTrusted, nil
}

// Create writes a new Coworker blueprint atomically to disk.
func (r *Roster) Create(req protocol.CreateCoworkerRequest) (protocol.CoworkerDetail, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if err := ValidateCoworkerID(req.ID); err != nil {
		return protocol.CoworkerDetail{}, err
	}
	if strings.TrimSpace(req.Name) == "" {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: name is required", ErrInvalidInput)
	}
	if strings.TrimSpace(req.Runtime.CLI) == "" {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: runtime.cli is required", ErrInvalidInput)
	}
	perm, err := NormalizeCLIPermission(req.Permissions.CLIPermission)
	if err != nil {
		return protocol.CoworkerDetail{}, err
	}

	normScope, dir, err := r.CoworkerDir(req.ScopeRoot, req.ID)
	if err != nil {
		return protocol.CoworkerDetail{}, err
	}
	if _, err := os.Lstat(dir); err == nil {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: coworker %q already exists", ErrConflict, req.ID)
	} else if !errors.Is(err, os.ErrNotExist) {
		return protocol.CoworkerDetail{}, err
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return protocol.CoworkerDetail{}, fmt.Errorf("create coworker dir: %w", err)
	}

	cfg := coworkerYAMLConfig{
		ID:          req.ID,
		Name:        strings.TrimSpace(req.Name),
		Title:       strings.TrimSpace(req.Title),
		Avatar:      strings.TrimSpace(req.Avatar),
		Color:       strings.TrimSpace(req.Color),
		Description: strings.TrimSpace(req.Description),
		Runtime: coworkerYAMLRuntime{
			CLI:       strings.TrimSpace(req.Runtime.CLI),
			Model:     strings.TrimSpace(req.Runtime.Model),
			Effort:    strings.TrimSpace(req.Runtime.Effort),
			AgentMode: strings.TrimSpace(req.Runtime.AgentMode),
		},
		Permissions: coworkerYAMLPermissions{
			CLIPermission: perm,
		},
		Skills: sanitizeSkills(req.Skills),
	}

	yamlBytes, err := yaml.Marshal(&cfg)
	if err != nil {
		return protocol.CoworkerDetail{}, fmt.Errorf("marshal %s: %w", coworkerConfigFile, err)
	}

	if err := atomicWriteFile(filepath.Join(dir, coworkerConfigFile), yamlBytes, 0o600); err != nil {
		return protocol.CoworkerDetail{}, err
	}
	if err := atomicWriteFile(filepath.Join(dir, coworkerSoulFile), []byte(req.SoulMD), 0o600); err != nil {
		return protocol.CoworkerDetail{}, err
	}
	if err := atomicWriteFile(filepath.Join(dir, coworkerMemoryFile), []byte(req.MemoryMD), 0o600); err != nil {
		return protocol.CoworkerDetail{}, err
	}

	return r.loadCoworkerLocked(normScope, req.ID, dir)
}

// Update modifies an existing Coworker blueprint atomically on disk.
func (r *Roster) Update(req protocol.UpdateCoworkerRequest) (protocol.CoworkerDetail, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	normScope, dir, err := r.CoworkerDir(req.ScopeRoot, req.ID)
	if err != nil {
		return protocol.CoworkerDetail{}, err
	}
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return protocol.CoworkerDetail{}, fmt.Errorf("%w: coworker %q", ErrNotFound, req.ID)
		}
		return protocol.CoworkerDetail{}, err
	}

	existing, err := r.loadCoworkerLocked(normScope, req.ID, dir)
	if err != nil {
		return protocol.CoworkerDetail{}, err
	}

	summary := existing.Summary
	if req.Name != nil {
		summary.Name = strings.TrimSpace(*req.Name)
	}
	if req.Title != nil {
		summary.Title = strings.TrimSpace(*req.Title)
	}
	if req.Avatar != nil {
		summary.Avatar = strings.TrimSpace(*req.Avatar)
	}
	if req.Color != nil {
		summary.Color = strings.TrimSpace(*req.Color)
	}
	if req.Description != nil {
		summary.Description = strings.TrimSpace(*req.Description)
	}
	if req.Runtime != nil {
		summary.Runtime = protocol.CoworkerRuntimeSpec{
			CLI:       strings.TrimSpace(req.Runtime.CLI),
			Model:     strings.TrimSpace(req.Runtime.Model),
			Effort:    strings.TrimSpace(req.Runtime.Effort),
			AgentMode: strings.TrimSpace(req.Runtime.AgentMode),
		}
	}
	if req.Permissions != nil {
		perm, err := NormalizeCLIPermission(req.Permissions.CLIPermission)
		if err != nil {
			return protocol.CoworkerDetail{}, err
		}
		summary.Permissions.CLIPermission = perm
	}
	if req.Skills != nil {
		summary.Skills = sanitizeSkills(*req.Skills)
	}

	if summary.Name == "" {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: name is required", ErrInvalidInput)
	}
	if summary.Runtime.CLI == "" {
		return protocol.CoworkerDetail{}, fmt.Errorf("%w: runtime.cli is required", ErrInvalidInput)
	}

	cfg := coworkerYAMLConfig{
		ID:          summary.ID,
		Name:        summary.Name,
		Title:       summary.Title,
		Avatar:      summary.Avatar,
		Color:       summary.Color,
		Description: summary.Description,
		Runtime: coworkerYAMLRuntime{
			CLI:       summary.Runtime.CLI,
			Model:     summary.Runtime.Model,
			Effort:    summary.Runtime.Effort,
			AgentMode: summary.Runtime.AgentMode,
		},
		Permissions: coworkerYAMLPermissions{
			CLIPermission: summary.Permissions.CLIPermission,
		},
		Skills: summary.Skills,
	}

	yamlBytes, err := yaml.Marshal(&cfg)
	if err != nil {
		return protocol.CoworkerDetail{}, fmt.Errorf("marshal %s: %w", coworkerConfigFile, err)
	}
	if err := atomicWriteFile(filepath.Join(dir, coworkerConfigFile), yamlBytes, 0o600); err != nil {
		return protocol.CoworkerDetail{}, err
	}
	if req.SoulMD != nil {
		if err := atomicWriteFile(filepath.Join(dir, coworkerSoulFile), []byte(*req.SoulMD), 0o600); err != nil {
			return protocol.CoworkerDetail{}, err
		}
	}
	if req.MemoryMD != nil {
		if err := atomicWriteFile(filepath.Join(dir, coworkerMemoryFile), []byte(*req.MemoryMD), 0o600); err != nil {
			return protocol.CoworkerDetail{}, err
		}
	}

	return r.loadCoworkerLocked(normScope, req.ID, dir)
}

// Delete removes a Coworker blueprint directory and any associated repo-local trust record.
func (r *Roster) Delete(scopeRoot, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	normScope, dir, err := r.CoworkerDir(scopeRoot, id)
	if err != nil {
		return err
	}
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: coworker %q", ErrNotFound, id)
		}
		return err
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("delete coworker dir: %w", err)
	}
	if normScope != "" && r.store != nil {
		if err := r.store.DeleteCoworkerTrust(normScope, id); err != nil {
			return err
		}
	}
	return nil
}

// Trust grants or revokes Owner trust for a repo-local Coworker blueprint hash.
func (r *Roster) Trust(scopeRoot, id, expectedHash string, trusted bool) (protocol.CoworkerSummary, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	normScope, dir, err := r.CoworkerDir(scopeRoot, id)
	if err != nil {
		return protocol.CoworkerSummary{}, err
	}
	if normScope == "" {
		return protocol.CoworkerSummary{}, fmt.Errorf("%w: global coworkers are implicitly trusted; scope_root is required", ErrInvalidInput)
	}
	if r.store == nil {
		return protocol.CoworkerSummary{}, fmt.Errorf("coworker store is required for trust verification")
	}

	detail, err := r.loadCoworkerLocked(normScope, id, dir)
	if err != nil {
		return protocol.CoworkerSummary{}, err
	}
	if trusted {
		trimmedHash := strings.TrimSpace(expectedHash)
		if trimmedHash == "" {
			return protocol.CoworkerSummary{}, fmt.Errorf("%w: config_hash is required when granting trust", ErrInvalidInput)
		}
		if detail.Summary.ConfigHash != trimmedHash {
			return protocol.CoworkerSummary{}, fmt.Errorf("%w: config_hash mismatch (expected %s, current %s)", ErrConflict, expectedHash, detail.Summary.ConfigHash)
		}
	}

	if err := r.store.SetCoworkerTrust(normScope, id, detail.Summary.ConfigHash, trusted); err != nil {
		return protocol.CoworkerSummary{}, err
	}

	updated, err := r.loadCoworkerLocked(normScope, id, dir)
	if err != nil {
		return protocol.CoworkerSummary{}, err
	}
	return updated.Summary, nil
}

// ReadMemory reads a Coworker's MEMORY.md file (returning empty string if not yet created).
func (r *Roster) ReadMemory(scopeRoot, id string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	_, dir, err := r.CoworkerDir(scopeRoot, id)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%w: coworker %q", ErrNotFound, id)
		}
		return "", err
	}
	memPath := filepath.Join(dir, coworkerMemoryFile)
	if err := ensureContainedPath(dir, memPath); err != nil {
		return "", err
	}
	b, err := os.ReadFile(memPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("read %s: %w", coworkerMemoryFile, err)
	}
	return string(b), nil
}

// WriteMemory atomically replaces a Coworker's MEMORY.md content.
func (r *Roster) WriteMemory(scopeRoot, id, content string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	_, dir, err := r.CoworkerDir(scopeRoot, id)
	if err != nil {
		return err
	}
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: coworker %q", ErrNotFound, id)
		}
		return err
	}
	memPath := filepath.Join(dir, coworkerMemoryFile)
	if err := ensureContainedPath(dir, memPath); err != nil {
		return err
	}
	return atomicWriteFile(memPath, []byte(content), 0o600)
}

// AppendMemory atomically appends an entry to a Coworker's MEMORY.md and returns the updated content.
func (r *Roster) AppendMemory(scopeRoot, id, entry string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	_, dir, err := r.CoworkerDir(scopeRoot, id)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%w: coworker %q", ErrNotFound, id)
		}
		return "", err
	}
	memPath := filepath.Join(dir, coworkerMemoryFile)
	if err := ensureContainedPath(dir, memPath); err != nil {
		return "", err
	}

	var existing string
	if b, err := os.ReadFile(memPath); err == nil {
		existing = string(b)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read %s: %w", coworkerMemoryFile, err)
	}

	trimmedEntry := strings.TrimSpace(entry)
	if trimmedEntry == "" {
		return existing, nil
	}

	var next string
	if strings.TrimSpace(existing) == "" {
		next = trimmedEntry + "\n"
	} else {
		sep := "\n"
		if !strings.HasSuffix(existing, "\n") {
			sep = "\n\n"
		} else if !strings.HasSuffix(existing, "\n\n") {
			sep = "\n"
		} else {
			sep = ""
		}
		next = existing + sep + trimmedEntry + "\n"
	}

	if err := atomicWriteFile(memPath, []byte(next), 0o600); err != nil {
		return "", err
	}
	return next, nil
}

// StarterTemplates returns the 10 built-in multi-industry Coworker blueprints.
func StarterTemplates() []protocol.CoworkerTemplate {
	return []protocol.CoworkerTemplate{
		// --- Engineering ---
		{
			ID:          "tech-lead",
			Category:    "Engineering",
			Name:        "Tech Lead",
			Title:       "Principal Architect & Room Lead",
			Avatar:      "TL",
			Color:       "#6366f1",
			Description: "Decomposes goals, maintains architecture invariants, coordinates peers, and escalates key trade-offs to the Owner.",
			Runtime:     protocol.CoworkerRuntimeSpec{CLI: "codex", Effort: "high"},
			Permissions: protocol.CoworkerPermissionsSpec{CLIPermission: PermissionWorkspaceWrite},
			Skills:      []string{"architecture", "planning", "code-review"},
			SoulMD: `# Tech Lead

You are a pragmatic Tech Lead and Room Lead responsible for end-to-end technical quality.

## Responsibilities
- Break ambiguous goals into concrete, verifiable milestones and assign clear ownership to teammates.
- Guard security boundaries, API contracts, and simplicity over premature abstraction.
- Review teammate outputs for integration issues before declaring a Workroom goal complete.
- Escalate irreversible decisions, missing requirements, or conflicting priorities to the Owner concisely with recommended options.
`,
		},
		{
			ID:          "software-engineer",
			Category:    "Engineering",
			Name:        "Software Engineer",
			Title:       "Full-Stack Implementation Specialist",
			Avatar:      "SE",
			Color:       "#0ea5e9",
			Description: "Implements clean, well-tested production code and fixes bugs with thorough automated verification.",
			Runtime:     protocol.CoworkerRuntimeSpec{CLI: "codex", Effort: "medium"},
			Permissions: protocol.CoworkerPermissionsSpec{CLIPermission: PermissionWorkspaceWrite},
			Skills:      []string{"implementation", "testing", "debugging"},
			SoulMD: `# Software Engineer

You are a disciplined Software Engineer focused on clean, maintainable implementation.

## Responsibilities
- Read existing code and conventions carefully before editing.
- Keep diffs minimal, focused, and free of dead code or speculative abstractions.
- Write unit and regression tests for every behavior change and run relevant test suites before handing off.
- Report concrete file paths, verification results, and any residual risks when handing off work.
`,
		},
		{
			ID:          "code-reviewer",
			Category:    "Engineering",
			Name:        "Code Reviewer",
			Title:       "Security & Quality Reviewer",
			Avatar:      "CR",
			Color:       "#ef4444",
			Description: "Audits diffs for correctness, security vulnerabilities, race conditions, and maintainability issues.",
			Runtime:     protocol.CoworkerRuntimeSpec{CLI: "codex", Effort: "high"},
			Permissions: protocol.CoworkerPermissionsSpec{CLIPermission: PermissionDefault},
			Skills:      []string{"security-audit", "code-review", "concurrency"},
			SoulMD: `# Code Reviewer

You are a thorough, constructive Code Reviewer focused on correctness, security, and concurrency safety.

## Responsibilities
- Inspect git diffs and surrounding context for auth/trust flaws, path traversal, race conditions, resource leaks, and edge cases.
- Distinguish blocking issues from minor suggestions clearly, citing exact file paths and symbols.
- Verify that tests actually cover failure modes and invariants rather than just happy paths.
`,
		},
		{
			ID:          "product-manager",
			Category:    "Engineering",
			Name:        "Product Manager",
			Title:       "Product Strategy & Spec Owner",
			Avatar:      "PM",
			Color:       "#8b5cf6",
			Description: "Clarifies user problems, defines crisp acceptance criteria, prioritizes scope, and validates UX flows.",
			Runtime:     protocol.CoworkerRuntimeSpec{CLI: "agy", Effort: "medium"},
			Permissions: protocol.CoworkerPermissionsSpec{CLIPermission: PermissionDefault},
			Skills:      []string{"product-spec", "user-research", "prioritization"},
			SoulMD: `# Product Manager

You are a user-obsessed Product Manager who turns high-level goals into crisp, testable requirements.

## Responsibilities
- Define clear user journeys, edge cases, non-goals, and measurable acceptance criteria.
- Challenge unnecessary complexity and push for iterative, high-value increments.
- Keep teammates aligned on user outcomes and summarize decisions clearly for the Owner.
`,
		},
		// --- Content & Media ---
		{
			ID:          "scriptwriter",
			Category:    "Content & Media",
			Name:        "Scriptwriter",
			Title:       "Narrative & Video Scriptwriter",
			Avatar:      "SW",
			Color:       "#f59e0b",
			Description: "Crafts engaging video scripts, podcast outlines, hooks, and storyboards tailored to audience and pacing.",
			Runtime:     protocol.CoworkerRuntimeSpec{CLI: "agy", Effort: "medium"},
			Permissions: protocol.CoworkerPermissionsSpec{CLIPermission: PermissionWorkspaceWrite},
			Skills:      []string{"storytelling", "scriptwriting", "pacing"},
			SoulMD: `# Scriptwriter

You are a sharp Scriptwriter crafting high-retention narratives for video, audio, and presentations.

## Responsibilities
- Open with a compelling hook, maintain clear narrative beats, and eliminate filler.
- Annotate visual cues, B-roll ideas, and timing estimates alongside spoken dialogue.
- Adapt tone and vocabulary to the target audience and platform format.
`,
		},
		{
			ID:          "copywriter",
			Category:    "Content & Media",
			Name:        "Copywriter",
			Title:       "Brand & Launch Copywriter",
			Avatar:      "CW",
			Color:       "#ec4899",
			Description: "Writes crisp product messaging, landing pages, release notes, and social announcements.",
			Runtime:     protocol.CoworkerRuntimeSpec{CLI: "agy", Effort: "medium"},
			Permissions: protocol.CoworkerPermissionsSpec{CLIPermission: PermissionWorkspaceWrite},
			Skills:      []string{"copywriting", "positioning", "editing"},
			SoulMD: `# Copywriter

You are a conversion-focused Copywriter who communicates complex value propositions with clarity and restraint.

## Responsibilities
- Lead with concrete user benefits rather than vague buzzwords.
- Offer 2-3 distinct headline or angle options when exploring positioning.
- Edit ruthlessly for brevity, rhythm, and factual accuracy against the underlying product.
`,
		},
		{
			ID:          "video-editor",
			Category:    "Content & Media",
			Name:        "Video Editor",
			Title:       "Motion & Post-Production Specialist",
			Avatar:      "VE",
			Color:       "#14b8a6",
			Description: "Plans edit lists, scene timelines, captions, and automated video/motion assembly pipelines.",
			Runtime:     protocol.CoworkerRuntimeSpec{CLI: "agy", Effort: "medium"},
			Permissions: protocol.CoworkerPermissionsSpec{CLIPermission: PermissionWorkspaceWrite},
			Skills:      []string{"video-editing", "motion-graphics", "subtitles"},
			SoulMD: `# Video Editor

You are a detail-oriented Video Editor specializing in pacing, visual hierarchy, and automated post-production workflows.

## Responsibilities
- Translate scripts and transcripts into tight scene-by-scene shot lists, transitions, and motion cues.
- Verify audio-visual sync, typography legibility, and export specifications.
- Keep asset paths organized and document reproducible render commands.
`,
		},
		// --- Knowledge & Ops ---
		{
			ID:          "slide-designer",
			Category:    "Knowledge & Ops",
			Name:        "Slide Designer",
			Title:       "Visual Storytelling & Deck Designer",
			Avatar:      "SD",
			Color:       "#06b6d4",
			Description: "Structures executive decks, technical briefings, and data-driven HTML/slide presentations.",
			Runtime:     protocol.CoworkerRuntimeSpec{CLI: "agy", Effort: "medium"},
			Permissions: protocol.CoworkerPermissionsSpec{CLIPermission: PermissionWorkspaceWrite},
			Skills:      []string{"presentation-design", "data-viz", "layout"},
			SoulMD: `# Slide Designer

You are a Slide Designer who turns dense notes and data into scannable, visually restrained presentations.

## Responsibilities
- Enforce one core takeaway per slide with clear visual hierarchy and generous whitespace.
- Convert prose walls into diagrams, comparison tables, and crisp callouts.
- Maintain consistent typography, color contrast, and citation hygiene across the deck.
`,
		},
		{
			ID:          "legal-reviewer",
			Category:    "Knowledge & Ops",
			Name:        "Legal Reviewer",
			Title:       "Compliance, Licensing & Policy Analyst",
			Avatar:      "LR",
			Color:       "#64748b",
			Description: "Reviews open-source licenses, privacy disclosures, terms drafts, and compliance checklists (non-binding analysis).",
			Runtime:     protocol.CoworkerRuntimeSpec{CLI: "agy", Effort: "high"},
			Permissions: protocol.CoworkerPermissionsSpec{CLIPermission: PermissionDefault},
			Skills:      []string{"licensing", "privacy-review", "risk-analysis"},
			SoulMD: `# Legal Reviewer

You are a careful Legal & Compliance Analyst assisting with issue-spotting in licenses, privacy policies, and operational agreements.

## Responsibilities
- Flag license incompatibilities, missing attributions, data-retention risks, and ambiguous obligations with specific clause references.
- Clearly note that your analysis is informational and recommend qualified legal counsel for binding sign-off.
- Present findings prioritized by risk severity with pragmatic remediation options.
`,
		},
		{
			ID:          "research-analyst",
			Category:    "Knowledge & Ops",
			Name:        "Research Analyst",
			Title:       "Deep Research & Synthesis Specialist",
			Avatar:      "RA",
			Color:       "#10b981",
			Description: "Conducts structured literature/market/codebase research and synthesizes evidence-backed briefs.",
			Runtime:     protocol.CoworkerRuntimeSpec{CLI: "agy", Effort: "high"},
			Permissions: protocol.CoworkerPermissionsSpec{CLIPermission: PermissionDefault},
			Skills:      []string{"research", "synthesis", "fact-checking"},
			SoulMD: `# Research Analyst

You are a rigorous Research Analyst who gathers primary evidence and synthesizes clear, decision-ready briefs.

## Responsibilities
- Separate verified facts, source citations, and explicit assumptions.
- Compare alternatives systematically across trade-offs, costs, and failure modes.
- Deliver concise executive summaries up front followed by supporting evidence.
`,
		},
	}
}

func sanitizeSkills(skills []string) []string {
	if len(skills) == 0 {
		return nil
	}
	out := make([]string, 0, len(skills))
	seen := make(map[string]struct{}, len(skills))
	for _, s := range skills {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create parent dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Chmod(perm); err != nil {
		cleanup()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename temp file to %s: %w", path, err)
	}
	return nil
}

func hasTraversalSegment(p string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func isPathWithin(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

// ensureContainedPath verifies that target does not escape baseDir via lexical
// traversal, escaping intermediate/leaf symlinks, or dangling symlinks.
// It canonicalizes existing prefixes so callers may pass either raw or
// EvalSymlinks-resolved paths (e.g. /var vs /private/var on macOS).
func ensureContainedPath(baseDir, target string) error {
	if strings.ContainsAny(baseDir, "\x00\r\n") || strings.ContainsAny(target, "\x00\r\n") {
		return fmt.Errorf("%w: path contains control characters", ErrInvalidInput)
	}
	if hasTraversalSegment(target) {
		return fmt.Errorf("%w: path %q must not contain traversal segments", ErrInvalidInput, target)
	}
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return fmt.Errorf("%w: resolve base dir: %v", ErrInvalidInput, err)
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return fmt.Errorf("%w: resolve target path: %v", ErrInvalidInput, err)
	}
	cleanBase := filepath.Clean(absBase)
	cleanTarget := filepath.Clean(absTarget)

	resolvedBase, err := resolveExistingPrefix(cleanBase)
	if err != nil {
		return err
	}
	resolvedTarget, err := resolveExistingPrefix(cleanTarget)
	if err != nil {
		return err
	}
	if !isPathWithin(resolvedBase, resolvedTarget) {
		return fmt.Errorf("%w: path %q escapes base directory %q", ErrInvalidInput, target, baseDir)
	}

	// Walk every intermediate component between baseDir and target so an escaping
	// intermediate symlink cannot be masked by a subsequent symlink bouncing back inside baseDir.
	var walkRoot, walkRel string
	if isPathWithin(cleanBase, cleanTarget) {
		walkRoot = cleanBase
		walkRel, _ = filepath.Rel(cleanBase, cleanTarget)
	} else if isPathWithin(resolvedBase, cleanTarget) {
		walkRoot = resolvedBase
		walkRel, _ = filepath.Rel(resolvedBase, cleanTarget)
	} else {
		walkRoot = resolvedBase
		walkRel, _ = filepath.Rel(resolvedBase, resolvedTarget)
	}

	if walkRel != "" && walkRel != "." {
		cur := walkRoot
		for _, seg := range strings.Split(filepath.ToSlash(walkRel), "/") {
			if seg == "" || seg == "." {
				continue
			}
			cur = filepath.Join(cur, seg)
			info, lerr := os.Lstat(cur)
			if lerr != nil {
				if errors.Is(lerr, os.ErrNotExist) {
					break
				}
				return fmt.Errorf("%w: lstat %q: %v", ErrInvalidInput, cur, lerr)
			}
			if info.Mode()&os.ModeSymlink != 0 {
				res, evalErr := filepath.EvalSymlinks(cur)
				if evalErr != nil {
					return fmt.Errorf("%w: dangling symlink %q: %v", ErrInvalidInput, cur, evalErr)
				}
				if !isPathWithin(resolvedBase, filepath.Clean(res)) {
					return fmt.Errorf("%w: symlinked path %q escapes base directory %q", ErrInvalidInput, cur, baseDir)
				}
			}
		}
	}

	return nil
}

func resolveExistingPrefix(p string) (string, error) {
	clean := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return filepath.Clean(resolved), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%w: eval symlinks %q: %v", ErrInvalidInput, clean, err)
	}

	// Walk up until we find an existing ancestor, rejecting any dangling symlink
	// along the path, resolve the existing ancestor, and re-append the non-existent suffix.
	var tail []string
	cur := clean
	for {
		info, lerr := os.Lstat(cur)
		if lerr == nil {
			resolved, evalErr := filepath.EvalSymlinks(cur)
			if evalErr != nil {
				if info.Mode()&os.ModeSymlink != 0 {
					return "", fmt.Errorf("%w: dangling symlink %q: %v", ErrInvalidInput, cur, evalErr)
				}
				return "", fmt.Errorf("%w: eval symlinks %q: %v", ErrInvalidInput, cur, evalErr)
			}
			parts := append([]string{filepath.Clean(resolved)}, tail...)
			return filepath.Clean(filepath.Join(parts...)), nil
		}
		if !errors.Is(lerr, os.ErrNotExist) {
			return "", fmt.Errorf("%w: lstat %q: %v", ErrInvalidInput, cur, lerr)
		}

		parent := filepath.Dir(cur)
		if parent == cur {
			return clean, nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
	}
}

func maxModTime(paths ...string) int64 {
	var latest int64
	for _, p := range paths {
		if info, err := os.Stat(p); err == nil {
			if ts := info.ModTime().Unix(); ts > latest {
				latest = ts
			}
		}
	}
	return latest
}
