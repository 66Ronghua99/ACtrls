package taskhub

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	maxConfigFileBytes = 512 * 1024 // 512 KiB
	maxSoulFileBytes   = 256 * 1024 // 256 KiB
)

var validBotIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// ValidateBotID verifies a Bot ID is a safe slug (no path separators, "..", or control chars).
func ValidateBotID(id string) error {
	if !validBotIDRe.MatchString(id) {
		return fmt.Errorf("invalid bot id %q (must match %s)", id, validBotIDRe.String())
	}
	return nil
}

// readFileNoSymlink safely reads a file strictly inside baseDir, rejecting any symlink
// component along the relative path from baseDir to the target file and enforcing maxBytes.
func readFileNoSymlink(baseDir, relPath string, maxBytes int64) ([]byte, error) {
	resolvedBase, err := filepath.EvalSymlinks(baseDir)
	if err != nil {
		return nil, err
	}
	resolvedBase = filepath.Clean(resolvedBase)

	cleanRel := filepath.Clean(relPath)
	if filepath.IsAbs(cleanRel) || cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("invalid relative path %q", relPath)
	}

	cur := resolvedBase
	parts := strings.Split(cleanRel, string(filepath.Separator))
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("symlink not permitted at %q", cur)
		}
	}

	f, err := os.Open(cur)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %q", cur)
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		return nil, fmt.Errorf("file %q exceeds %d byte limit", cur, maxBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if maxBytes > 0 && int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file %q exceeds %d byte limit", cur, maxBytes)
	}
	return data, nil
}

// writeFileNoSymlink safely writes a file strictly inside baseDir, rejecting symlinks
// along any existing parent directory or leaf file, using atomic temp-file + rename.
func writeFileNoSymlink(baseDir, relPath string, data []byte, overwrite bool) (bool, error) {
	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return false, err
	}
	resolvedBase, err := filepath.EvalSymlinks(baseDir)
	if err != nil {
		return false, err
	}
	resolvedBase = filepath.Clean(resolvedBase)

	cleanRel := filepath.Clean(relPath)
	if filepath.IsAbs(cleanRel) || cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
		return false, fmt.Errorf("invalid relative path %q", relPath)
	}

	parts := strings.Split(cleanRel, string(filepath.Separator))
	cur := resolvedBase
	for i := 0; i < len(parts)-1; i++ {
		part := parts[i]
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		if info, err := os.Lstat(cur); err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return false, fmt.Errorf("symlink directory not permitted at %q", cur)
			}
			if !info.IsDir() {
				return false, fmt.Errorf("expected directory at %q", cur)
			}
		} else if os.IsNotExist(err) {
			if err := os.Mkdir(cur, 0o700); err != nil {
				return false, err
			}
		} else {
			return false, err
		}
	}

	leaf := filepath.Join(cur, parts[len(parts)-1])
	if info, err := os.Lstat(leaf); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return false, fmt.Errorf("symlink file not permitted at %q", leaf)
		}
		if !overwrite {
			return false, nil
		}
	} else if !os.IsNotExist(err) {
		return false, err
	}

	tmp, err := os.CreateTemp(cur, ".hydra-tmp-*")
	if err != nil {
		return false, err
	}
	tmpPath := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return false, err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return false, err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return false, err
	}
	if err := os.Rename(tmpPath, leaf); err != nil {
		_ = os.Remove(tmpPath)
		return false, err
	}
	return true, nil
}

// CanonicalProjectRoot normalizes a workspace path to its canonical project identity:
// - "" stays "" (Global scope)
// - Any path inside a Git repository (including subdirectories and linked git worktrees)
//   normalizes to the canonical main repository root purely via filesystem `.git` / `commondir`
//   inspection (never spawning `git`, avoiding subprocess overhead and macOS TCC hangs).
// - Non-Git directories resolve symlinks and return the cleaned directory path.
func CanonicalProjectRoot(raw string) (string, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false, nil
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", false, fmt.Errorf("abs path: %w", err)
	}
	resolved := filepath.Clean(abs)
	if eval, err := filepath.EvalSymlinks(abs); err == nil {
		resolved = filepath.Clean(eval)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return resolved, false, nil
	}
	dir := resolved
	if !info.IsDir() {
		dir = filepath.Dir(resolved)
	}

	if root, ok := resolveGitCanonicalRoot(dir); ok {
		return root, true, nil
	}
	return dir, false, nil
}

func resolveGitCanonicalRoot(startDir string) (string, bool) {
	cur := filepath.Clean(startDir)
	for depth := 0; depth < 64; depth++ {
		dotGit := filepath.Join(cur, ".git")
		fi, err := os.Stat(dotGit)
		if err == nil {
			if fi.IsDir() {
				if eval, e := filepath.EvalSymlinks(cur); e == nil {
					cur = filepath.Clean(eval)
				}
				return cur, true
			}
			if fi.Mode().IsRegular() && fi.Size() <= 4096 {
				if data, rErr := os.ReadFile(dotGit); rErr == nil {
					line := strings.TrimSpace(string(data))
					if nl := strings.IndexByte(line, '\n'); nl >= 0 {
						line = strings.TrimSpace(line[:nl])
					}
					if strings.HasPrefix(line, "gitdir:") {
						gitDir := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
						if gitDir != "" {
							if !filepath.IsAbs(gitDir) {
								gitDir = filepath.Join(cur, gitDir)
							}
							gitDir = filepath.Clean(gitDir)
							if eval, e := filepath.EvalSymlinks(gitDir); e == nil {
								gitDir = filepath.Clean(eval)
							}
							if commonBytes, cErr := os.ReadFile(filepath.Join(gitDir, "commondir")); cErr == nil {
								common := strings.TrimSpace(string(commonBytes))
								if common != "" {
									if !filepath.IsAbs(common) {
										common = filepath.Join(gitDir, common)
									}
									common = filepath.Clean(common)
									if eval, e := filepath.EvalSymlinks(common); e == nil {
										common = filepath.Clean(eval)
									}
									if filepath.Base(common) == ".git" {
										return filepath.Dir(common), true
									}
								}
							}
						}
					}
				}
				if eval, e := filepath.EvalSymlinks(cur); e == nil {
					cur = filepath.Clean(eval)
				}
				return cur, true
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return "", false
}

// BuiltinGeneralTaskType returns the platform fallback TaskTypeSpec.
func BuiltinGeneralTaskType() TaskTypeSpec {
	return TaskTypeSpec{
		Name:        DefaultTaskTypeGeneral,
		ScopeRoot:   "",
		Description: "General-purpose task with free-form Markdown instructions",
		Fields:      map[string]TaskFieldSpec{},
	}
}

// BuiltinFinishTaskType returns the reserved terminal TaskTypeSpec consumed directly by Human.
func BuiltinFinishTaskType() TaskTypeSpec {
	return TaskTypeSpec{
		Name:        DefaultTaskTypeFinish,
		ScopeRoot:   "",
		Description: "Terminal handoff task delivered directly to Human (never claimed by a Bot)",
		Fields: map[string]TaskFieldSpec{
			"summary": {
				Type:        "string",
				Description: "Concise final summary for Human",
			},
			"artifacts": {
				Type:        "string[]",
				Description: "Delivered links, PR URLs, or file paths",
			},
			"requires_ack": {
				Type:        "boolean",
				Default:     false,
				Description: "If true, pauses in Needs You until Human acknowledges",
			},
		},
	}
}

// LoadScopeRegistry loads task-types and bots for a single scope.
func LoadScopeRegistry(globalRootDir, projectRoot string) (*ScopeRegistry, error) {
	canonicalProj, isGit, err := CanonicalProjectRoot(projectRoot)
	if err != nil {
		return nil, err
	}

	reg := &ScopeRegistry{
		ScopeRoot: canonicalProj,
		IsGitRepo: isGit,
		TaskTypes: map[string]TaskTypeSpec{
			DefaultTaskTypeGeneral: BuiltinGeneralTaskType(),
			DefaultTaskTypeFinish:  BuiltinFinishTaskType(),
		},
		Bots:     make(map[string]BotSpec),
		BotGroup: make(map[string]string),
	}

	if globalRootDir != "" {
		if err := loadTaskTypesInto(globalRootDir, "task-types.yaml", "", reg.TaskTypes); err != nil {
			return nil, err
		}
	}

	if canonicalProj == "" {
		if globalRootDir != "" {
			if err := loadBotsInto(globalRootDir, "bots", "", reg); err != nil {
				return nil, err
			}
		}
	} else {
		// Resolve project bot config directory: prefer .hydra, fall back to legacy .actrl.
		// Reject symlinked .hydra or .actrl directories inside project repo.
		projRel, err := resolveProjectBotConfigRelDir(canonicalProj)
		if err != nil {
			return nil, err
		}
		if projRel != "" {
			if err := loadTaskTypesInto(canonicalProj, filepath.Join(projRel, "task-types.yaml"), canonicalProj, reg.TaskTypes); err != nil {
				return nil, err
			}
			if err := loadBotsInto(canonicalProj, filepath.Join(projRel, "bots"), canonicalProj, reg); err != nil {
				return nil, err
			}
		}
	}

	for id, bot := range reg.Bots {
		refTypes := make(map[string]TaskTypeSpec)
		for _, t := range bot.Accepts {
			if spec, ok := reg.TaskTypes[t]; ok {
				refTypes[t] = spec
			}
		}
		for _, t := range bot.Emits {
			if spec, ok := reg.TaskTypes[t]; ok {
				refTypes[t] = spec
			}
		}
		for _, tr := range bot.Triggers {
			if spec, ok := reg.TaskTypes[tr.TaskType]; ok {
				refTypes[tr.TaskType] = spec
			}
		}
		h, err := ComputeBotConfigHash(bot, bot.SoulMD, refTypes)
		if err != nil {
			return nil, fmt.Errorf("hash bot %q: %w", id, err)
		}
		bot.ConfigHash = h
		reg.Bots[id] = bot
	}

	reg.Groups = BuildBotGroups(reg)
	for _, g := range reg.Groups {
		for _, bid := range g.BotIDs {
			reg.BotGroup[bid] = g.ID
		}
	}
	return reg, nil
}

func resolveProjectBotConfigRelDir(canonicalProj string) (string, error) {
	for _, rel := range []string{".hydra", ".actrl"} {
		info, err := os.Lstat(filepath.Join(canonicalProj, rel))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("symlinked %s directory is not permitted in %q", rel, canonicalProj)
		}
		return rel, nil
	}
	return "", nil
}

func loadTaskTypesInto(baseDir, relPath, scopeRoot string, dst map[string]TaskTypeSpec) error {
	b, err := readFileNoSymlink(baseDir, relPath, maxConfigFileBytes)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", filepath.Join(baseDir, relPath), err)
	}
	var parsed TaskTypesFile
	if err := yaml.Unmarshal(b, &parsed); err != nil {
		return fmt.Errorf("parse %s: %w", filepath.Join(baseDir, relPath), err)
	}
	for name, spec := range parsed.Types {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		spec.Name = name
		spec.ScopeRoot = scopeRoot
		if spec.Fields == nil {
			spec.Fields = map[string]TaskFieldSpec{}
		}
		dst[name] = spec
	}
	return nil
}

func loadBotsInto(baseDir, botsRelDir, scopeRoot string, reg *ScopeRegistry) error {
	resolvedBase, err := filepath.EvalSymlinks(baseDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	botsAbs := filepath.Join(resolvedBase, botsRelDir)
	info, err := os.Lstat(botsAbs)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat bots dir %s: %w", botsAbs, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("bots dir %q must be a real directory (symlinks rejected)", botsAbs)
	}

	entries, err := os.ReadDir(botsAbs)
	if err != nil {
		return fmt.Errorf("read bots dir %s: %w", botsAbs, err)
	}
	for _, entry := range entries {
		entryPath := filepath.Join(botsAbs, entry.Name())
		eInfo, err := os.Lstat(entryPath)
		if err != nil || eInfo.Mode()&os.ModeSymlink != 0 || !eInfo.IsDir() {
			continue
		}
		yamlRel := filepath.Join(botsRelDir, entry.Name(), "bot.yaml")
		b, err := readFileNoSymlink(resolvedBase, yamlRel, maxConfigFileBytes)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", filepath.Join(resolvedBase, yamlRel), err)
		}
		var spec BotSpec
		if err := yaml.Unmarshal(b, &spec); err != nil {
			return fmt.Errorf("parse %s: %w", filepath.Join(resolvedBase, yamlRel), err)
		}
		spec.ID = strings.TrimSpace(spec.ID)
		if spec.ID == "" {
			spec.ID = entry.Name()
		}
		if err := ValidateBotID(spec.ID); err != nil {
			return err
		}
		if _, dup := reg.Bots[spec.ID]; dup {
			return fmt.Errorf("duplicate bot id %q in %s", spec.ID, botsAbs)
		}
		if strings.TrimSpace(spec.Name) == "" {
			spec.Name = spec.ID
		}
		if strings.TrimSpace(spec.Workspace.Mode) == "" {
			spec.Workspace.Mode = WorkspaceReadOnly
		}
		if strings.TrimSpace(spec.Permissions.CLIPermission) == "" {
			spec.Permissions.CLIPermission = "default"
		}
		spec.ScopeRoot = scopeRoot
		spec.DirPath = entryPath
		spec.MemoryPath = filepath.Join(entryPath, "MEMORY.md")

		soulRel := filepath.Join(botsRelDir, entry.Name(), "SOUL.md")
		soulBytes, sErr := readFileNoSymlink(resolvedBase, soulRel, maxSoulFileBytes)
		if sErr != nil && !os.IsNotExist(sErr) {
			return fmt.Errorf("read %s: %w", filepath.Join(resolvedBase, soulRel), sErr)
		}
		if sErr == nil {
			spec.SoulMD = string(soulBytes)
		}
		reg.Bots[spec.ID] = spec
	}
	return nil
}

func validateJSONSafeValue(v any) error {
	switch x := v.(type) {
	case nil, bool, string, int, int64, uint64:
		return nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return fmt.Errorf("non-finite float %v not permitted in config", x)
		}
		return nil
	case []any:
		for _, elem := range x {
			if err := validateJSONSafeValue(elem); err != nil {
				return err
			}
		}
		return nil
	case []string:
		return nil
	case map[string]any:
		for _, val := range x {
			if err := validateJSONSafeValue(val); err != nil {
				return err
			}
		}
		return nil
	case map[any]any:
		return fmt.Errorf("non-string YAML map keys not permitted in config")
	default:
		return nil
	}
}

// ComputeBotConfigHash produces a deterministic SHA-256 hash covering all security-relevant
// Bot config fields, SOUL.md instructions, and referenced Task Type contracts.
// Fails closed with an error if any field cannot be canonically marshaled.
func ComputeBotConfigHash(bot BotSpec, soulMD string, referencedTypes map[string]TaskTypeSpec) (string, error) {
	for _, ts := range referencedTypes {
		for fn, fs := range ts.Fields {
			if err := validateJSONSafeValue(fs.Default); err != nil {
				return "", fmt.Errorf("task type %q field %q default: %w", ts.Name, fn, err)
			}
		}
	}
	for _, tr := range bot.Triggers {
		if err := validateJSONSafeValue(tr.Fields); err != nil {
			return "", fmt.Errorf("trigger %q fields: %w", tr.ID, err)
		}
	}

	sortedAccepts := append([]string(nil), bot.Accepts...)
	sort.Strings(sortedAccepts)
	sortedEmits := append([]string(nil), bot.Emits...)
	sort.Strings(sortedEmits)

	type hashEnvelope struct {
		ID          string                  `json:"id"`
		Name        string                  `json:"name"`
		Accepts     []string                `json:"accepts"`
		Emits       []string                `json:"emits"`
		Runtime     BotRuntimeSpec          `json:"runtime"`
		Workspace   BotWorkspaceSpec        `json:"workspace"`
		Permissions BotPermissionsSpec      `json:"permissions"`
		Gates       BotGatesSpec            `json:"gates"`
		Triggers    []CronTriggerSpec       `json:"triggers"`
		Budget      BotBudgetSpec           `json:"budget"`
		SoulMD      string                  `json:"soul_md"`
		Types       map[string]TaskTypeSpec `json:"types"`
	}
	env := hashEnvelope{
		ID:          bot.ID,
		Name:        bot.Name,
		Accepts:     sortedAccepts,
		Emits:       sortedEmits,
		Runtime:     bot.Runtime,
		Workspace:   bot.Workspace,
		Permissions: bot.Permissions,
		Gates:       bot.Gates,
		Triggers:    bot.Triggers,
		Budget:      bot.Budget,
		SoulMD:      soulMD,
		Types:       referencedTypes,
	}
	b, err := json.Marshal(env)
	if err != nil {
		return "", fmt.Errorf("marshal bot config hash: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}
