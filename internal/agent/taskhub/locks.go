package taskhub

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var (
	lockPlaceholderRe     = regexp.MustCompile(`\{\{([a-zA-Z0-9_.-]+)\}\}`)
	lockPlaceholderExprRe = regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`)
	validFieldIdentRe     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
)

// ResolvedLock represents a concrete cross-bot resource lock key and its effective concurrency limit.
type ResolvedLock struct {
	Key   string
	Limit int
}

// TaskLockResolutionError is returned when a candidate task fails lock template or implicit lock resolution.
type TaskLockResolutionError struct {
	TaskID      string
	TaskType    string
	TargetBotID string
	BotID       string
	Err         error
}

func (e *TaskLockResolutionError) Error() string {
	return fmt.Sprintf("resolve locks for task %s (bot %s): %v", e.TaskID, e.BotID, e.Err)
}

func (e *TaskLockResolutionError) Unwrap() error {
	return e.Err
}

// ValidateFieldIdentifier checks whether a configured workspace field name is a safe identifier.
func ValidateFieldIdentifier(name string) error {
	if !validFieldIdentRe.MatchString(name) {
		return fmt.Errorf("invalid field identifier %q (must match %s)", name, validFieldIdentRe.String())
	}
	return nil
}

// ValidateLockTemplate validates a declarative resource lock key template against the strict placeholder allowlist.
func ValidateLockTemplate(tmpl string) error {
	if strings.TrimSpace(tmpl) == "" {
		return fmt.Errorf("lock key template must not be empty")
	}
	if strings.ContainsAny(tmpl, "\r\n\x00") {
		return fmt.Errorf("lock key template %q contains control characters", tmpl)
	}

	cur := 0
	for cur < len(tmpl) {
		openIdx := strings.Index(tmpl[cur:], "{{")
		closeIdx := strings.Index(tmpl[cur:], "}}")
		if closeIdx >= 0 && (openIdx < 0 || closeIdx < openIdx) {
			return fmt.Errorf("malformed lock template %q: unmatched }}", tmpl)
		}
		if openIdx < 0 {
			if strings.ContainsAny(tmpl[cur:], "{}") {
				return fmt.Errorf("malformed lock template %q: stray brace", tmpl)
			}
			break
		}

		prefix := tmpl[cur : cur+openIdx]
		if strings.ContainsAny(prefix, "{}") {
			return fmt.Errorf("malformed lock template %q: stray brace", tmpl)
		}

		exprStart := cur + openIdx + 2
		relClose := strings.Index(tmpl[exprStart:], "}}")
		if relClose < 0 {
			return fmt.Errorf("malformed lock template %q: unclosed {{", tmpl)
		}
		expr := tmpl[exprStart : exprStart+relClose]
		if !lockPlaceholderExprRe.MatchString(expr) {
			return fmt.Errorf("malformed lock template placeholder {{%s}}", expr)
		}
		if err := validateLockPlaceholderExpr(expr); err != nil {
			return err
		}
		cur = exprStart + relClose + 2
	}

	return nil
}

func validateLockPlaceholderExpr(expr string) error {
	switch expr {
	case "task.task_group_id", "task.project_root", "task.type", "task.id":
		return nil
	}
	if strings.HasPrefix(expr, "fields.") {
		ident := strings.TrimPrefix(expr, "fields.")
		if validFieldIdentRe.MatchString(ident) {
			return nil
		}
		return fmt.Errorf("invalid lock field placeholder %q", expr)
	}
	return fmt.Errorf("unknown lock template placeholder %q", expr)
}

func formatPrimitiveValue(ident string, val any) (string, error) {
	switch v := val.(type) {
	case string:
		return strings.TrimSpace(v), nil
	case bool:
		return strconv.FormatBool(v), nil
	case int:
		return strconv.Itoa(v), nil
	case int8:
		return strconv.FormatInt(int64(v), 10), nil
	case int16:
		return strconv.FormatInt(int64(v), 10), nil
	case int32:
		return strconv.FormatInt(int64(v), 10), nil
	case int64:
		return strconv.FormatInt(v, 10), nil
	case uint:
		return strconv.FormatUint(uint64(v), 10), nil
	case uint8:
		return strconv.FormatUint(uint64(v), 10), nil
	case uint16:
		return strconv.FormatUint(uint64(v), 10), nil
	case uint32:
		return strconv.FormatUint(uint64(v), 10), nil
	case uint64:
		return strconv.FormatUint(v, 10), nil
	case float32:
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return "", fmt.Errorf("lock field %q has non-finite float value", ident)
		}
		if math.Trunc(f) == f && math.Abs(f) < 1e15 {
			return strconv.FormatInt(int64(f), 10), nil
		}
		return strconv.FormatFloat(f, 'g', -1, 32), nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return "", fmt.Errorf("lock field %q has non-finite float value", ident)
		}
		if math.Trunc(v) == v && math.Abs(v) < 1e15 {
			return strconv.FormatInt(int64(v), 10), nil
		}
		return strconv.FormatFloat(v, 'g', -1, 64), nil
	case json.Number:
		return strings.TrimSpace(v.String()), nil
	default:
		return "", fmt.Errorf("lock field %q must be a primitive string/number/bool, got %T", ident, val)
	}
}

func lookupPrimitiveField(ident string, taskFields, groupCtx map[string]any) (string, error) {
	if val, ok := taskFields[ident]; ok && val != nil {
		s, err := formatPrimitiveValue(ident, val)
		if err != nil {
			return "", err
		}
		if s != "" {
			return s, nil
		}
	}
	if val, ok := groupCtx[ident]; ok && val != nil {
		s, err := formatPrimitiveValue(ident, val)
		if err != nil {
			return "", err
		}
		if s != "" {
			return s, nil
		}
	}
	return "", nil
}

func lookupStringField(ident string, taskFields, groupCtx map[string]any) string {
	if val, ok := taskFields[ident]; ok && val != nil {
		if s, ok := val.(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	if val, ok := groupCtx[ident]; ok && val != nil {
		if s, ok := val.(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

// ResolveTargetBranch resolves the target branch and optional create_from ref for a branch_worktree bot
// by inspecting task.Fields first and falling back to groupCtx.
func ResolveTargetBranch(bot BotSpec, task Task, groupCtx map[string]any) (targetBranch, createFrom string) {
	branchField := strings.TrimSpace(bot.Workspace.BranchField)
	if branchField != "" {
		targetBranch = lookupStringField(branchField, task.Fields, groupCtx)
	} else {
		targetBranch = lookupStringField("target_branch", task.Fields, groupCtx)
		if targetBranch == "" {
			targetBranch = lookupStringField("base_branch", task.Fields, groupCtx)
		}
	}

	if cf := strings.TrimSpace(bot.Workspace.CreateFromField); cf != "" {
		createFrom = lookupStringField(cf, task.Fields, groupCtx)
	}
	return targetBranch, createFrom
}

func renderLockTemplate(tmpl string, task Task, groupCtx map[string]any) (string, error) {
	if err := ValidateLockTemplate(tmpl); err != nil {
		return "", err
	}

	var resolveErr error
	rendered := lockPlaceholderRe.ReplaceAllStringFunc(tmpl, func(match string) string {
		if resolveErr != nil {
			return match
		}
		expr := match[2 : len(match)-2]
		var val string
		switch expr {
		case "task.task_group_id":
			val = strings.TrimSpace(task.TaskGroupID)
		case "task.project_root":
			val = strings.TrimSpace(task.ProjectRoot)
		case "task.type":
			val = strings.TrimSpace(task.Type)
		case "task.id":
			val = strings.TrimSpace(task.ID)
		default:
			if strings.HasPrefix(expr, "fields.") {
				ident := strings.TrimPrefix(expr, "fields.")
				var err error
				val, err = lookupPrimitiveField(ident, task.Fields, groupCtx)
				if err != nil {
					resolveErr = err
					return match
				}
			} else {
				resolveErr = fmt.Errorf("unknown lock template placeholder %q", expr)
				return match
			}
		}
		if val == "" {
			resolveErr = fmt.Errorf("lock template %q placeholder {{%s}} resolved to empty value", tmpl, expr)
			return match
		}
		return val
	})
	if resolveErr != nil {
		return "", resolveErr
	}
	rendered = strings.TrimSpace(rendered)
	if rendered == "" {
		return "", fmt.Errorf("lock template %q resolved to empty key", tmpl)
	}
	if strings.ContainsAny(rendered, "\r\n\x00") {
		return "", fmt.Errorf("lock template %q resolved to key with control characters", tmpl)
	}
	return rendered, nil
}

// ResolveTaskLocks resolves all declarative (budget.locks) and implicit (workspace.mode) resource locks
// for a task run, merging duplicate keys with the strictest min(limit).
// Fails closed if any placeholder is invalid, non-primitive, or resolves to an empty string.
func ResolveTaskLocks(bot BotSpec, task Task, groupCtx map[string]any) ([]ResolvedLock, error) {
	byKey := make(map[string]int)
	mergeLock := func(key string, limit int) {
		if limit <= 0 {
			limit = 1
		}
		if prev, exists := byKey[key]; !exists || limit < prev {
			byKey[key] = limit
		}
	}

	for i, spec := range bot.Budget.Locks {
		if spec.Limit < 0 {
			return nil, fmt.Errorf("budget.locks[%d] has negative limit %d", i, spec.Limit)
		}
		key, err := renderLockTemplate(spec.Key, task, groupCtx)
		if err != nil {
			return nil, err
		}
		mergeLock(key, spec.EffectiveLimit())
	}

	wsMode := bot.Workspace.Mode
	if task.PermissionGrant != nil && strings.TrimSpace(task.PermissionGrant.WorkspaceMode) != "" {
		wsMode = strings.TrimSpace(task.PermissionGrant.WorkspaceMode)
	}
	switch wsMode {
	case WorkspaceBranchWorktree:
		targetBranch, _ := ResolveTargetBranch(bot, task, groupCtx)
		if targetBranch == "" {
			return nil, fmt.Errorf("workspace.mode=%s requires a non-empty target branch", WorkspaceBranchWorktree)
		}
		if err := validateGitRef(targetBranch); err != nil {
			return nil, fmt.Errorf("workspace.mode=%s invalid target branch: %w", WorkspaceBranchWorktree, err)
		}
		mergeLock("git-branch:"+targetBranch, 1)
	case WorkspaceDirect:
		root := strings.TrimSpace(task.ProjectRoot)
		if root == "" {
			root = "global"
		}
		mergeLock("workspace-direct:"+root, 1)
	}

	if len(byKey) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]ResolvedLock, 0, len(keys))
	for _, k := range keys {
		out = append(out, ResolvedLock{Key: k, Limit: byKey[k]})
	}
	return out, nil
}
