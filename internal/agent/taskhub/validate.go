package taskhub

import (
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/66Ronghua99/Hydra/internal/agent/config"
	"github.com/66Ronghua99/Hydra/internal/agent/guard"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

// ValidateRegistry checks task types, CLI policies, cron schedules, and cycle/max_hops safety.
func ValidateRegistry(reg *ScopeRegistry, cfg *config.Config) ValidationReport {
	rep := ValidationReport{
		Valid:   true,
		BotErrs: make(map[string]string),
	}
	if reg == nil {
		return rep
	}

	enabledCLIs := make(map[string]bool)
	if cfg != nil {
		for _, c := range cfg.EnabledCLIs {
			enabledCLIs[strings.TrimSpace(c)] = true
		}
	}

	addBotErr := func(botID, msg string) {
		rep.Valid = false
		rep.Errors = append(rep.Errors, fmt.Sprintf("bot %q: %s", botID, msg))
		if prev := rep.BotErrs[botID]; prev != "" {
			rep.BotErrs[botID] = prev + "; " + msg
		} else {
			rep.BotErrs[botID] = msg
		}
	}

	acceptOwners := make(map[string][]string)
	botIDs := make([]string, 0, len(reg.Bots))
	for id := range reg.Bots {
		botIDs = append(botIDs, id)
	}
	sort.Strings(botIDs)

	for _, id := range botIDs {
		bot := reg.Bots[id]
		if len(bot.Accepts) == 0 && len(bot.Triggers) == 0 {
			addBotErr(id, "must declare at least one accepts task type or cron trigger")
		}
		for _, t := range bot.Accepts {
			if t == DefaultTaskTypeFinish {
				addBotErr(id, fmt.Sprintf("task type %q is reserved for Human consumption and cannot be accepted by a bot", DefaultTaskTypeFinish))
				continue
			}
			if _, ok := reg.TaskTypes[t]; !ok {
				addBotErr(id, fmt.Sprintf("accepts unknown task type %q", t))
			}
			acceptOwners[t] = append(acceptOwners[t], id)
		}
		for _, t := range bot.Emits {
			if _, ok := reg.TaskTypes[t]; !ok {
				addBotErr(id, fmt.Sprintf("emits unknown task type %q", t))
			}
		}
		switch bot.Workspace.Mode {
		case WorkspaceNone, WorkspaceReadOnly, WorkspaceInheritWorktree, WorkspaceWorktree, WorkspaceBranchWorktree, WorkspaceDirect:
		default:
			addBotErr(id, fmt.Sprintf("invalid workspace.mode %q", bot.Workspace.Mode))
		}
		if (bot.Workspace.Mode == WorkspaceWorktree || bot.Workspace.Mode == WorkspaceInheritWorktree || bot.Workspace.Mode == WorkspaceBranchWorktree) && reg.ScopeRoot != "" && !reg.IsGitRepo {
			addBotErr(id, fmt.Sprintf("workspace.mode=%s requires a Git repository project", bot.Workspace.Mode))
		}
		if bot.Workspace.BranchField != "" {
			if err := ValidateFieldIdentifier(bot.Workspace.BranchField); err != nil {
				addBotErr(id, fmt.Sprintf("workspace.branch_field: %v", err))
			}
		}
		if bot.Workspace.CreateFromField != "" {
			if err := ValidateFieldIdentifier(bot.Workspace.CreateFromField); err != nil {
				addBotErr(id, fmt.Sprintf("workspace.create_from_field: %v", err))
			}
		}
		switch bot.Permissions.CLIPermission {
		case CLIPermDefault, CLIPermReadOnlyAuto, CLIPermWorkspaceWrite, CLIPermFullAccess:
		default:
			addBotErr(id, fmt.Sprintf("invalid cli_permission %q", bot.Permissions.CLIPermission))
		}
		cli := strings.TrimSpace(bot.Runtime.CLI)
		if cli == "" {
			addBotErr(id, "runtime.cli is required")
		} else if cfg != nil && len(enabledCLIs) > 0 && !enabledCLIs[cli] {
			addBotErr(id, fmt.Sprintf("runtime.cli %q is not in agent-server enabled_clis", cli))
		}
		if cfg != nil && cli != "" {
			pol := cfg.CLIPolicies[cli]
			if bot.Permissions.CLIPermission == "full-access" && !pol.AllowFullAccess {
				addBotErr(id, fmt.Sprintf("cli_permission=full-access disallowed by cli_policies[%q]", cli))
			}
			if bot.Runtime.AgentMode != "" && guard.IsFullAccessAgentMode(bot.Runtime.AgentMode) && !pol.AllowFullAccess {
				addBotErr(id, fmt.Sprintf("runtime.agent_mode %q requires allow_full_access in cli_policies[%q]", bot.Runtime.AgentMode, cli))
			}
			if bot.Runtime.Model != "" && len(pol.AllowedModels) > 0 {
				allowed := false
				for _, am := range pol.AllowedModels {
					if am == bot.Runtime.Model {
						allowed = true
						break
					}
				}
				if !allowed {
					addBotErr(id, fmt.Sprintf("runtime.model %q is not in cli_policies[%q].allowed_models", bot.Runtime.Model, cli))
				}
			}
		}
		switch strings.ToLower(strings.TrimSpace(bot.Budget.RetryStrategy)) {
		case "", RetryStrategyResume, RetryStrategyFresh:
		default:
			addBotErr(id, fmt.Sprintf("invalid budget.retry_strategy %q (expected resume | fresh)", bot.Budget.RetryStrategy))
		}
		for i, lk := range bot.Budget.Locks {
			if err := ValidateLockTemplate(lk.Key); err != nil {
				addBotErr(id, fmt.Sprintf("budget.locks[%d]: %v", i, err))
			}
			if lk.Limit < 0 {
				addBotErr(id, fmt.Sprintf("budget.locks[%d]: limit must be >= 0 (got %d)", i, lk.Limit))
			}
		}
		for _, tr := range bot.Triggers {
			if strings.TrimSpace(tr.ID) == "" {
				addBotErr(id, "cron trigger missing id")
			}
			if _, err := ParseCron(tr.Schedule); err != nil {
				addBotErr(id, fmt.Sprintf("cron trigger %q invalid schedule: %v", tr.ID, err))
			}
			if tr.TaskType == DefaultTaskTypeFinish {
				addBotErr(id, fmt.Sprintf("cron trigger %q cannot target reserved %q task type directly", tr.ID, DefaultTaskTypeFinish))
			} else if _, ok := reg.TaskTypes[tr.TaskType]; !ok {
				addBotErr(id, fmt.Sprintf("cron trigger %q references unknown task_type %q", tr.ID, tr.TaskType))
			}
		}
	}

	// Warn on ambiguous accepts owners or dead-end emits.
	for t, owners := range acceptOwners {
		if len(owners) > 1 {
			sort.Strings(owners)
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("task type %q accepted by multiple bots (%s); consider pinning --bot", t, strings.Join(owners, ", ")))
		}
	}
	for _, id := range botIDs {
		bot := reg.Bots[id]
		for _, t := range bot.Emits {
			if t == DefaultTaskTypeFinish {
				continue
			}
			if len(acceptOwners[t]) == 0 {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("bot %q emits %q which has no consumer bot in this scope", id, t))
			}
		}
	}

	// Detect cycles in bot->bot graph and enforce max_hops > 0 on all bots in a cycle.
	cyclicBots := findCyclicBots(reg)
	for _, id := range cyclicBots {
		bot := reg.Bots[id]
		if bot.Budget.MaxHops <= 0 {
			addBotErr(id, "participates in a cyclic emits->accepts loop and must set budget.max_hops > 0")
		}
	}
	sort.Strings(rep.Warnings)
	return rep
}

// BuildBotGroups clusters Bots into weak connected components over the `accepts <-> emits` graph.
func BuildBotGroups(reg *ScopeRegistry) []BotGroup {
	if reg == nil || len(reg.Bots) == 0 {
		return nil
	}

	botIDs := make([]string, 0, len(reg.Bots))
	for id := range reg.Bots {
		botIDs = append(botIDs, id)
	}
	sort.Strings(botIDs)

	// Map taskType -> accepting bots and emitting bots.
	acceptors := make(map[string][]string)
	emitters := make(map[string][]string)
	for _, id := range botIDs {
		b := reg.Bots[id]
		for _, t := range b.Accepts {
			acceptors[t] = append(acceptors[t], id)
		}
		for _, t := range b.Emits {
			emitters[t] = append(emitters[t], id)
		}
	}

	// Build undirected adjacency between bots sharing any task type (via emits/accepts or shared accepts).
	adj := make(map[string]map[string]bool, len(botIDs))
	for _, id := range botIDs {
		adj[id] = make(map[string]bool)
	}
	for t, acc := range acceptors {
		for _, a := range acc {
			for _, b := range acc {
				if a != b {
					adj[a][b] = true
					adj[b][a] = true
				}
			}
			for _, e := range emitters[t] {
				if a != e {
					adj[a][e] = true
					adj[e][a] = true
				}
			}
		}
	}

	visited := make(map[string]bool, len(botIDs))
	cyclicSet := make(map[string]bool)
	for _, cid := range findCyclicBots(reg) {
		cyclicSet[cid] = true
	}

	var groups []BotGroup
	for _, start := range botIDs {
		if visited[start] {
			continue
		}
		queue := []string{start}
		visited[start] = true
		var comp []string
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			comp = append(comp, cur)
			nexts := make([]string, 0, len(adj[cur]))
			for nb := range adj[cur] {
				nexts = append(nexts, nb)
			}
			sort.Strings(nexts)
			for _, nb := range nexts {
				if !visited[nb] {
					visited[nb] = true
					queue = append(queue, nb)
				}
			}
		}
		sort.Strings(comp)

		compSet := make(map[string]bool, len(comp))
		emittedInComp := make(map[string]bool)
		acceptedInComp := make(map[string]bool)
		hasCycle := false
		for _, bid := range comp {
			compSet[bid] = true
			if cyclicSet[bid] {
				hasCycle = true
			}
			b := reg.Bots[bid]
			for _, t := range b.Accepts {
				acceptedInComp[t] = true
			}
			for _, t := range b.Emits {
				emittedInComp[t] = true
			}
		}

		// Entry types: accepted by a bot in this group and not emitted by another bot in the group.
		// If every type is in a cycle (e.g. A<->B), fall back to all accepted types sorted.
		var entryTypes []string
		for t := range acceptedInComp {
			if !emittedInComp[t] {
				entryTypes = append(entryTypes, t)
			}
		}
		if len(entryTypes) == 0 {
			for t := range acceptedInComp {
				entryTypes = append(entryTypes, t)
			}
		}
		sort.Strings(entryTypes)

		// Build directed edges for UI visualization.
		var edges []protocol.BotGroupEdge
		edgeSeen := make(map[string]bool)
		addEdge := func(from, typ, to string) {
			k := from + "|" + typ + "|" + to
			if edgeSeen[k] {
				return
			}
			edgeSeen[k] = true
			edges = append(edges, protocol.BotGroupEdge{FromBotID: from, TaskType: typ, ToBotID: to})
		}
		for _, t := range entryTypes {
			for _, to := range acceptors[t] {
				if compSet[to] {
					addEdge("", t, to)
				}
			}
		}
		for _, bid := range comp {
			b := reg.Bots[bid]
			for _, t := range b.Emits {
				if t == DefaultTaskTypeFinish {
					addEdge(bid, t, HumanConsumerID)
					continue
				}
				targets := acceptors[t]
				matched := false
				for _, to := range targets {
					if compSet[to] {
						addEdge(bid, t, to)
						matched = true
					}
				}
				if !matched {
					addEdge(bid, t, "")
				}
			}
		}

		groupID := "grp-" + comp[0]
		if len(entryTypes) > 0 {
			groupID = "grp-" + strings.ReplaceAll(entryTypes[0], ".", "-")
		}
		groupName := strings.Join(comp, " → ")
		if len(comp) == 1 {
			groupName = reg.Bots[comp[0]].Name
		} else if len(entryTypes) > 0 {
			groupName = fmt.Sprintf("%s (%d bots)", entryTypes[0], len(comp))
		}

		groups = append(groups, BotGroup{
			ID:         groupID,
			ScopeRoot:  reg.ScopeRoot,
			Name:       groupName,
			EntryTypes: entryTypes,
			BotIDs:     comp,
			Edges:      edges,
			HasCycle:   hasCycle,
		})
	}
	return groups
}

func findCyclicBots(reg *ScopeRegistry) []string {
	acceptors := make(map[string][]string)
	for id, b := range reg.Bots {
		for _, t := range b.Accepts {
			acceptors[t] = append(acceptors[t], id)
		}
	}
	dir := make(map[string][]string)
	for id, b := range reg.Bots {
		seen := make(map[string]bool)
		for _, t := range b.Emits {
			for _, dst := range acceptors[t] {
				if !seen[dst] {
					seen[dst] = true
					dir[id] = append(dir[id], dst)
				}
			}
		}
		sort.Strings(dir[id])
	}

	// A bot is in a cycle iff it can reach itself in >= 1 directed step.
	var cyclic []string
	for start := range reg.Bots {
		visited := make(map[string]bool)
		queue := append([]string(nil), dir[start]...)
		found := false
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			if cur == start {
				found = true
				break
			}
			if visited[cur] {
				continue
			}
			visited[cur] = true
			queue = append(queue, dir[cur]...)
		}
		if found {
			cyclic = append(cyclic, start)
		}
	}
	sort.Strings(cyclic)
	return cyclic
}

// ValidateTaskFields validates and applies defaults for typed task fields.
func ValidateTaskFields(spec TaskTypeSpec, input map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(input)+len(spec.Fields))
	for k, v := range input {
		out[k] = v
	}

	for name, fspec := range spec.Fields {
		val, exists := out[name]
		if !exists || val == nil || val == "" {
			if fspec.Default != nil {
				out[name] = fspec.Default
				continue
			}
			if fspec.Required {
				return nil, fmt.Errorf("missing required field %q for task type %q", name, spec.Name)
			}
			continue
		}
		coerced, err := validateFieldValue(name, fspec, val)
		if err != nil {
			return nil, err
		}
		out[name] = coerced
	}
	return out, nil
}

func validateFieldValue(name string, fspec TaskFieldSpec, val any) (any, error) {
	switch fspec.Type {
	case "", "string":
		s, ok := val.(string)
		if !ok {
			return nil, fmt.Errorf("field %q must be string", name)
		}
		return s, nil
	case "path":
		s, ok := val.(string)
		if !ok {
			return nil, fmt.Errorf("field %q must be path string", name)
		}
		return filepath.Clean(s), nil
	case "number":
		switch v := val.(type) {
		case float64, int, int64:
			return v, nil
		case string:
			f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil {
				return nil, fmt.Errorf("field %q must be number", name)
			}
			return f, nil
		default:
			return nil, fmt.Errorf("field %q must be number", name)
		}
	case "boolean":
		switch v := val.(type) {
		case bool:
			return v, nil
		case string:
			b, err := strconv.ParseBool(strings.TrimSpace(v))
			if err != nil {
				return nil, fmt.Errorf("field %q must be boolean", name)
			}
			return b, nil
		default:
			return nil, fmt.Errorf("field %q must be boolean", name)
		}
	case "enum":
		s, ok := val.(string)
		if !ok {
			return nil, fmt.Errorf("field %q must be enum string", name)
		}
		for _, allowed := range fspec.Values {
			if s == allowed {
				return s, nil
			}
		}
		return nil, fmt.Errorf("field %q=%q not in allowed values %v", name, s, fspec.Values)
	case "string[]":
		switch v := val.(type) {
		case []string:
			return v, nil
		case []any:
			out := make([]string, 0, len(v))
			for _, item := range v {
				s, ok := item.(string)
				if !ok {
					return nil, fmt.Errorf("field %q elements must be strings", name)
				}
				out = append(out, s)
			}
			return out, nil
		case string:
			parts := strings.Split(v, ",")
			out := make([]string, 0, len(parts))
			for _, p := range parts {
				p = strings.TrimSpace(p)
				if p != "" {
					out = append(out, p)
				}
			}
			return out, nil
		default:
			return nil, fmt.Errorf("field %q must be string[]", name)
		}
	default:
		return val, nil
	}
}
