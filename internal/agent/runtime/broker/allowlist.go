package broker

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
)

type agentSpec struct {
	defaultBinary string
	baseArgs      []string
}

var allowedAgentSpecs = map[string]agentSpec{
	"agy":       {defaultBinary: "agy", baseArgs: []string{"acp"}},
	"omp":       {defaultBinary: "omp", baseArgs: []string{"acp"}},
	"kimi-code": {defaultBinary: "kimi", baseArgs: []string{"acp"}},
	"codex":     {defaultBinary: "codex", baseArgs: []string{"app-server", "--stdio"}},
}

var allowedEnvOverrideKeys = map[string]struct{}{
	"HYDRA_SOCK":  {},
	"ACTRL_SOCK":  {},
	"HTTP_PROXY":  {},
	"HTTPS_PROXY": {},
	"ALL_PROXY":   {},
	"NO_PROXY":    {},
	"http_proxy":  {},
	"https_proxy": {},
	"all_proxy":   {},
	"no_proxy":    {},
}

type resolvedSpawnSpec struct {
	ProcID       string
	AgentType    string
	AppDataDir   string
	Binary       string
	Args         []string
	EnvOverrides []string
}

// resolveSpawnSpec loads <configDir>/config.yaml and strictly validates the requested
// CLI agent type, binary path, broker-constructed arguments, isolated app-data-dir,
// and environment overrides.
func resolveSpawnSpec(configDir, geminiDir string, req EnsureProcRequest) (resolvedSpawnSpec, error) {
	agentType := strings.TrimSpace(req.AgentType)
	spec, ok := allowedAgentSpecs[agentType]
	if !ok {
		return resolvedSpawnSpec{}, fmt.Errorf("disallowed agent_type %q", req.AgentType)
	}

	cfgDir := strings.TrimSpace(configDir)
	if cfgDir == "" {
		cfgDir = config.DefaultConfigDir()
	}
	cfgPath := filepath.Join(cfgDir, "config.yaml")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return resolvedSpawnSpec{}, fmt.Errorf("load broker config %s: %w", cfgPath, err)
	}
	if !isCLIEnabled(cfg.EnabledCLIs, agentType) {
		return resolvedSpawnSpec{}, fmt.Errorf("agent_type %q is not enabled in enabled_clis", agentType)
	}

	policy := cfg.CLIPolicies[agentType]
	if policy.DisableNativeRuntime {
		return resolvedSpawnSpec{}, fmt.Errorf("native runtime is disabled for %q in config.yaml", agentType)
	}

	binary := strings.TrimSpace(policy.BinaryPath)
	if binary == "" {
		binary = spec.defaultBinary
	}
	if err := validateBinary(binary); err != nil {
		return resolvedSpawnSpec{}, fmt.Errorf("invalid binary for %q: %w", agentType, err)
	}

	cleanAppDataDir, args, err := resolveAndValidateArgs(agentType, spec.baseArgs, req.AppDataDir, geminiDir)
	if err != nil {
		return resolvedSpawnSpec{}, err
	}

	canonicalID := ProcID(agentType, cleanAppDataDir)
	if reqID := strings.TrimSpace(req.ProcID); reqID != "" && reqID != canonicalID {
		return resolvedSpawnSpec{}, fmt.Errorf("proc_id %q does not match canonical %q", req.ProcID, canonicalID)
	}

	envOverrides, err := validateEnvOverrides(agentType, req.EnvOverrides)
	if err != nil {
		return resolvedSpawnSpec{}, err
	}

	return resolvedSpawnSpec{
		ProcID:       canonicalID,
		AgentType:    agentType,
		AppDataDir:   cleanAppDataDir,
		Binary:       binary,
		Args:         args,
		EnvOverrides: envOverrides,
	}, nil
}

func isCLIEnabled(enabled []string, agentType string) bool {
	if len(enabled) == 0 {
		return false
	}
	for _, item := range enabled {
		if strings.TrimSpace(item) == agentType {
			return true
		}
	}
	return false
}

func validateBinary(bin string) error {
	if bin == "" || strings.ContainsAny(bin, "\x00\r\n") {
		return fmt.Errorf("binary path must be non-empty and free of control characters")
	}
	if filepath.IsAbs(bin) || strings.ContainsRune(bin, filepath.Separator) {
		info, err := os.Stat(bin)
		if err != nil {
			return err
		}
		if info.IsDir() || info.Mode()&0o111 == 0 {
			return fmt.Errorf("%q is not an executable file", bin)
		}
		return nil
	}
	if _, err := exec.LookPath(bin); err != nil {
		return err
	}
	return nil
}

func resolveAndValidateArgs(agentType string, baseArgs []string, rawAppDataDir, geminiDirOverride string) (string, []string, error) {
	args := append([]string(nil), baseArgs...)
	trimmed := strings.TrimSpace(rawAppDataDir)
	if trimmed == "" {
		return "", args, nil
	}
	if agentType != "agy" {
		return "", nil, fmt.Errorf("%s does not support app_data_dir", agentType)
	}
	if strings.ContainsRune(trimmed, 0) {
		return "", nil, fmt.Errorf("app_data_dir contains NUL byte")
	}
	clean := filepath.Clean(trimmed)
	if !filepath.IsAbs(clean) {
		return "", nil, fmt.Errorf("app_data_dir must be absolute: %q", rawAppDataDir)
	}

	info, err := os.Lstat(clean)
	if err != nil {
		return "", nil, fmt.Errorf("app_data_dir unavailable: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", nil, fmt.Errorf("app_data_dir must be a real directory (not a symlink): %q", clean)
	}

	geminiDir := strings.TrimSpace(geminiDirOverride)
	if geminiDir == "" {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return "", nil, fmt.Errorf("resolve home directory for agy app_data_dir: %w", err)
		}
		geminiDir = filepath.Join(home, ".gemini")
	}
	cleanGemini := filepath.Clean(geminiDir)

	if err := rejectSymlinkComponentsAfterCommonPrefix(cleanGemini, clean); err != nil {
		return "", nil, err
	}

	rel, err := filepath.Rel(cleanGemini, clean)
	if err != nil || strings.TrimSpace(rel) == "" || rel == "." || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) ||
		strings.HasPrefix(rel, "-") || filepath.IsAbs(rel) || strings.ContainsRune(rel, 0) {
		return "", nil, fmt.Errorf("invalid relative agy --app-data-dir for %q", clean)
	}

	return clean, append(args, "--app-data-dir", rel), nil
}

// rejectSymlinkComponentsAfterCommonPrefix rejects any symlink along the path
// components of target that diverge from base, catching intermediate symlinks
// without tripping on OS root aliases such as macOS /var -> /private/var when
// both base and target share that prefix.
func rejectSymlinkComponentsAfterCommonPrefix(base, target string) error {
	sep := string(filepath.Separator)
	baseParts := strings.Split(strings.TrimPrefix(filepath.Clean(base), sep), sep)
	targetParts := strings.Split(strings.TrimPrefix(filepath.Clean(target), sep), sep)

	common := 0
	for common < len(baseParts) && common < len(targetParts) && baseParts[common] == targetParts[common] {
		common++
	}
	cur := sep
	if common > 0 {
		cur = filepath.Join(append([]string{sep}, targetParts[:common]...)...)
	}
	for i := common; i < len(targetParts); i++ {
		if targetParts[i] == "" {
			continue
		}
		cur = filepath.Join(cur, targetParts[i])
		info, err := os.Lstat(cur)
		if err != nil {
			return fmt.Errorf("app_data_dir component unavailable: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("app_data_dir contains symlink component: %q", cur)
		}
	}
	return nil
}

const maxSSHConnectionEnvLen = 128

func validateEnvOverrides(agentType string, overrides []string) ([]string, error) {
	if len(overrides) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(overrides))
	for _, kv := range overrides {
		if strings.ContainsRune(kv, 0) {
			return nil, fmt.Errorf("env_overrides contains NUL byte")
		}
		idx := strings.IndexByte(kv, '=')
		if idx <= 0 {
			return nil, fmt.Errorf("invalid env_override format %q: expected KEY=VALUE", kv)
		}
		key := kv[:idx]
		val := kv[idx+1:]
		if key == "SSH_CONNECTION" {
			if agentType != "agy" {
				return nil, fmt.Errorf("disallowed env_override key %q for agent_type %q", key, agentType)
			}
			if len(val) > maxSSHConnectionEnvLen {
				return nil, fmt.Errorf("env_override %q exceeds maximum length (%d bytes)", key, maxSSHConnectionEnvLen)
			}
			for _, r := range val {
				if unicode.IsControl(r) {
					return nil, fmt.Errorf("env_override %q contains control characters", key)
				}
			}
			out = append(out, kv)
			continue
		}
		if _, ok := allowedEnvOverrideKeys[key]; !ok {
			return nil, fmt.Errorf("disallowed env_override key %q", key)
		}
		out = append(out, kv)
	}
	return out, nil
}

var currentGOOS = runtime.GOOS

// defaultAgentEnvOverrides returns safe, platform-default environment entries
// injected by the broker itself when neither baseEnv nor explicit overrides
// already provide them.
func defaultAgentEnvOverrides(agentType string, baseEnv, overrides []string) []string {
	if currentGOOS != "linux" || agentType != "agy" {
		return nil
	}
	if hasNonEmptyEnvKey(overrides, "SSH_CONNECTION") || hasNonEmptyEnvKey(baseEnv, "SSH_CONNECTION") {
		return nil
	}
	return []string{DefaultAgyLinuxSSHConnectionEnv}
}

func hasNonEmptyEnvKey(entries []string, key string) bool {
	prefix := key + "="
	found := false
	for _, kv := range entries {
		if strings.HasPrefix(kv, prefix) {
			found = strings.TrimSpace(kv[len(prefix):]) != ""
		}
	}
	return found
}

func mergeEnv(base, overrides []string) []string {
	result := make([]string, 0, len(base)+len(overrides))
	indexByKey := make(map[string]int, len(base)+len(overrides))
	apply := func(entries []string) {
		for _, kv := range entries {
			idx := strings.IndexByte(kv, '=')
			if idx <= 0 {
				continue
			}
			key := kv[:idx]
			if pos, exists := indexByKey[key]; exists {
				result[pos] = kv
			} else {
				indexByKey[key] = len(result)
				result = append(result, kv)
			}
		}
	}
	apply(base)
	apply(overrides)
	return result
}
