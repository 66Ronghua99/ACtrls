package runtime

import (
	"encoding/json"
	"path/filepath"
	"strings"
)

// EvaluateACPReadOnlyPermission decides whether an ACP session/request_permission tool call
// is safe to auto-approve under ToolApprovalReadOnly. It fails closed: write/edit/delete tools
// and non-allowlisted shell commands are rejected.
func EvaluateACPReadOnlyPermission(title, kind string, rawInput json.RawMessage) (bool, string) {
	normKind := strings.ToLower(strings.TrimSpace(kind))
	normTitle := normalizeToolIdentifier(title)

	// Explicitly deny any write/mutation ACP kind or tool name first.
	switch normKind {
	case "edit", "delete", "move":
		return false, "write tool kind forbidden in readonly-auto mode"
	}
	if isExplicitWriteToolName(normTitle) {
		return false, "write tool forbidden in readonly-auto mode"
	}

	// Shell / command execution must pass strict command allowlist inspection.
	cmdStr, hasCmd := extractCommandFromRawInput(rawInput)
	if normKind == "execute" || hasCmd || isShellToolName(normTitle) {
		if !hasCmd {
			return false, "missing command payload in readonly-auto mode"
		}
		if IsReadOnlyAutoApprovedCommand(cmdStr) {
			return true, "allowlisted read-only/verification command"
		}
		return false, "command not in readonly-auto allowlist"
	}

	// Pure read/search/think ACP kinds or known read-only tool names.
	switch normKind {
	case "read", "search", "think":
		return true, "read-only tool kind"
	}
	if isExplicitReadToolName(normTitle) {
		return true, "read-only tool"
	}

	return false, "unrecognized tool forbidden in readonly-auto mode"
}

func normalizeToolIdentifier(s string) string {
	return strings.NewReplacer("_", "", "-", "", " ", "", ".", "").Replace(strings.ToLower(strings.TrimSpace(s)))
}

func isExplicitWriteToolName(norm string) bool {
	if norm == "" {
		return false
	}
	for _, w := range []string{
		"writefile", "editfile", "createfile", "deletefile", "removefile",
		"replacefilecontent", "multireplacefilecontent", "applypatch", "patchfile",
		"appendfile", "notebookedit", "writetofile", "savefile", "mkdir",
	} {
		if norm == w || strings.Contains(norm, w) {
			return true
		}
	}
	return norm == "write" || norm == "edit" || norm == "patch"
}

func isExplicitReadToolName(norm string) bool {
	if norm == "" {
		return false
	}
	for _, r := range []string{
		"readfile", "viewfile", "viewfileoutline", "viewcodeitem",
		"listdir", "listdirectory", "grepsearch", "findbyname", "glob",
		"searchfiles", "read", "grep", "ls",
	} {
		if norm == r {
			return true
		}
	}
	return false
}

func isShellToolName(norm string) bool {
	if norm == "" {
		return false
	}
	for _, sh := range []string{"runcommand", "bash", "shell", "terminal", "execcommand", "commandexecution"} {
		if norm == sh || strings.Contains(norm, sh) {
			return true
		}
	}
	return norm == "exec" || norm == "command"
}

func extractCommandFromRawInput(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil {
		return "", false
	}
	return extractCommandFromRawMap(obj)
}

func extractCommandFromRawMap(obj map[string]any) (string, bool) {
	for _, k := range []string{"command", "CommandLine", "cmd"} {
		if v, ok := obj[k]; ok {
			if s, okStr := v.(string); okStr && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s), true
			}
		}
	}
	return "", false
}

// IsReadOnlyAutoApprovedCommand conservatively validates a shell command line for
// non-interactive read-only bots (git inspection, repository test/lint/build verification,
// safe read utilities, and Hydra task-reporting CLI calls).
func IsReadOnlyAutoApprovedCommand(cmd string) bool {
	if strings.ContainsAny(cmd, "\x00\r") {
		return false
	}
	cmd = strings.TrimSpace(cmd)
	if cmd == "" {
		return false
	}
	segments, ok := splitShellSegments(cmd)
	if !ok || len(segments) == 0 {
		return false
	}
	for _, seg := range segments {
		if !isReadOnlySegment(seg) {
			return false
		}
	}
	return true
}

// splitShellSegments tokenizes a shell command into pipeline/boolean segments separated by
// `&&`, `||`, or `|`, rejecting unsafe metacharacters (`;`, backticks, `$(...)`, process
// substitution, background `&`, and non-benign redirections).
func splitShellSegments(cmd string) ([][]string, bool) {
	var (
		segments [][]string
		curSeg   []string
		curTok   strings.Builder
		inTok    bool
		inSingle bool
		inDouble bool
		escaped  bool
	)

	flushTok := func() {
		if inTok {
			curSeg = append(curSeg, curTok.String())
			curTok.Reset()
			inTok = false
		}
	}
	flushSeg := func() bool {
		flushTok()
		if len(curSeg) == 0 {
			return false
		}
		segments = append(segments, curSeg)
		curSeg = nil
		return true
	}

	for i := 0; i < len(cmd); i++ {
		ch := cmd[i]
		if ch == '\x00' || ch == '\r' {
			return nil, false
		}
		if escaped {
			// Reject backslash-newline continuations (both unquoted and inside double quotes)
			// so shell line-joining cannot splice operators or `$`+`(` command substitutions.
			if ch == '\n' {
				return nil, false
			}
			curTok.WriteByte(ch)
			inTok = true
			escaped = false
			continue
		}
		if inSingle {
			if ch == '\'' {
				inSingle = false
			} else {
				curTok.WriteByte(ch)
			}
			inTok = true
			continue
		}
		if inDouble {
			if ch == '\\' {
				escaped = true
				inTok = true
				continue
			}
			if ch == '"' {
				inDouble = false
				inTok = true
				continue
			}
			if ch == '`' {
				return nil, false
			}
			if ch == '$' && i+1 < len(cmd) && cmd[i+1] == '(' {
				return nil, false
			}
			curTok.WriteByte(ch)
			inTok = true
			continue
		}

		// Outside quotes
		switch ch {
		case '\\':
			escaped = true
			inTok = true
		case '\'':
			inSingle = true
			inTok = true
		case '"':
			inDouble = true
			inTok = true
		case ' ', '\t':
			flushTok()
		case '\n', ';', '`':
			return nil, false
		case '$':
			if i+1 < len(cmd) && (cmd[i+1] == '(' || cmd[i+1] == '\'') {
				return nil, false
			}
			curTok.WriteByte(ch)
			inTok = true
		case '(':
			return nil, false
		case ')':
			return nil, false
		case '<':
			// Reject input redirection / heredocs / process substitution.
			return nil, false
		case '>':
			// Allow ONLY harmless `2>&1`, `2>/dev/null`, `>/dev/null`, `1>/dev/null`.
			if !consumeBenignRedirect(cmd, &i, &curTok, &inTok) {
				return nil, false
			}
		case '&':
			if i+1 < len(cmd) && cmd[i+1] == '&' {
				if !flushSeg() {
					return nil, false
				}
				i++
				continue
			}
			// Reject background execution `&` and `&>`.
			return nil, false
		case '|':
			if i+1 < len(cmd) && cmd[i+1] == '|' {
				if !flushSeg() {
					return nil, false
				}
				i++
				continue
			}
			if !flushSeg() {
				return nil, false
			}
		default:
			curTok.WriteByte(ch)
			inTok = true
		}
	}

	if inSingle || inDouble || escaped {
		return nil, false
	}
	if !flushSeg() {
		return nil, false
	}
	return segments, true
}

// consumeBenignRedirect checks whether `>` at cmd[*idx] is strictly one of:
// `2>&1`, `2>/dev/null`, `1>/dev/null`, or `>/dev/null` (dropping the fd prefix if buffered).
func consumeBenignRedirect(cmd string, idx *int, curTok *strings.Builder, inTok *bool) bool {
	if *inTok {
		prefix := curTok.String()
		if prefix != "1" && prefix != "2" {
			return false
		}
		curTok.Reset()
		*inTok = false
	}
	rest := cmd[*idx:]
	for _, allowed := range []string{">&1", ">/dev/null"} {
		if strings.HasPrefix(rest, allowed) {
			end := *idx + len(allowed)
			if end == len(cmd) || cmd[end] == ' ' || cmd[end] == '\t' || cmd[end] == '|' || cmd[end] == '&' {
				*idx = end - 1
				return true
			}
		}
	}
	return false
}

var allowedReadOnlyEnvVars = map[string]bool{
	"CGO_ENABLED":          true,
	"GOOS":                 true,
	"GOARCH":               true,
	"CI":                   true,
	"NO_COLOR":             true,
	"TZ":                   true,
	"GOWORK":               true,
	"HYDRA_SOCK":           true,
	"HYDRA_RUN_TOKEN_FILE": true,
	"ACTRL_SOCK":           true,
	"ACTRL_RUN_TOKEN_FILE": true,
}

func isReadOnlySegment(tokens []string) bool {
	// Strip leading safe KEY=VALUE environment variable assignments.
	idx := 0
	for idx < len(tokens) {
		tok := tokens[idx]
		eq := strings.IndexByte(tok, '=')
		if eq <= 0 {
			break
		}
		key := tok[:eq]
		if !allowedReadOnlyEnvVars[key] {
			return false
		}
		idx++
	}
	if idx >= len(tokens) {
		return false
	}
	args := tokens[idx:]
	if strings.ContainsAny(args[0], "\n\r\x00") {
		return false
	}
	bin := filepath.Base(args[0])
	// Reject explicit path execution of unknown binaries except standard /usr/bin /bin /opt/homebrew/bin /usr/local/bin.
	if strings.Contains(args[0], "/") {
		dir := filepath.Dir(args[0])
		switch dir {
		case "/bin", "/usr/bin", "/usr/local/bin", "/opt/homebrew/bin":
		default:
			if bin != "hydra" && bin != "actrl" && bin != "go" && bin != "git" && bin != "pnpm" && bin != "npm" {
				return false
			}
		}
	}

	switch bin {
	case "git":
		return isAllowedReadOnlyGit(args[1:])
	case "hydra", "actrl":
		return isAllowedReadOnlyHydra(args[1:])
	case "go":
		return isAllowedReadOnlyGo(args[1:])
	case "pnpm", "npm", "yarn":
		return isAllowedReadOnlyNodePkgMgr(args[1:])
	case "pytest", "mypy", "ruff":
		return isAllowedReadOnlyPythonTool(bin, args[1:])
	case "cargo":
		return isAllowedReadOnlyCargo(args[1:])
	case "tsc":
		return hasFlag(args[1:], "--noEmit")
	case "sed":
		return isAllowedReadOnlySed(args[1:])
	case "find":
		return isAllowedReadOnlyFind(args[1:])
	case "ls", "pwd", "cat", "head", "tail", "wc", "sort", "uniq", "cut", "tr",
		"rg", "grep", "egrep", "fgrep", "diff", "stat", "file", "which",
		"true", "false", "echo", "printf", "basename", "dirname", "realpath", "jq":
		return true
	default:
		return false
	}
}

func isAllowedReadOnlyGit(args []string) bool {
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "-C" || a == "--git-dir" || a == "--work-tree" {
			i += 2
			continue
		}
		if a == "--no-pager" || a == "--no-optional-locks" || a == "--literal-pathspecs" || a == "-P" {
			i++
			continue
		}
		if strings.HasPrefix(a, "--git-dir=") || strings.HasPrefix(a, "--work-tree=") {
			i++
			continue
		}
		// Explicitly block `-c` / `--config-env` (can inject core.fsmonitor / diff.external / pager commands).
		if strings.HasPrefix(a, "-") {
			return false
		}
		break
	}
	if i >= len(args) {
		return false
	}
	sub := args[i]
	rest := args[i+1:]

	// Block `--ext-diff` / `--output=` on diff/log/show.
	for _, r := range rest {
		if r == "--ext-diff" || strings.HasPrefix(r, "--output=") || r == "--output" {
			return false
		}
	}

	switch sub {
	case "status", "diff", "log", "show", "rev-parse", "merge-base",
		"ls-files", "ls-tree", "cat-file", "describe", "shortlog",
		"blame", "name-rev", "rev-list", "grep", "for-each-ref",
		"diff-tree", "diff-index", "diff-files":
		return true
	case "branch":
		for _, r := range rest {
			switch {
			case r == "-a", r == "--all", r == "-r", r == "--remotes",
				r == "-l", r == "--list", r == "--show-current",
				r == "-v", r == "-vv", r == "--verbose",
				r == "--merged", r == "--no-merged", r == "--contains", r == "--no-contains":
			default:
				return false
			}
		}
		return true
	case "tag":
		if len(rest) == 0 {
			return true
		}
		for _, r := range rest {
			if r != "-l" && r != "--list" && !strings.HasPrefix(r, "--sort=") && strings.HasPrefix(r, "-") {
				return false
			}
		}
		return hasFlag(rest, "-l") || hasFlag(rest, "--list")
	default:
		return false
	}
}

func isAllowedReadOnlyHydra(args []string) bool {
	i := 0
	for i < len(args) {
		a := args[i]
		switch {
		case a == "--sock" || a == "--token-file" || a == "--token":
			i += 2
		case strings.HasPrefix(a, "--sock=") || strings.HasPrefix(a, "--token-file=") || strings.HasPrefix(a, "--token="):
			i++
		case a == "--json":
			i++
		case strings.HasPrefix(a, "-"):
			return false
		default:
			goto cmdCheck
		}
	}
cmdCheck:
	if i+1 >= len(args) {
		return false
	}
	group := args[i]
	sub := args[i+1]
	switch group {
	case "task":
		switch sub {
		case "progress", "emit", "ask", "complete", "status", "trace", "list", "metrics":
			return true
		}
	case "bot":
		switch sub {
		case "list", "validate", "memory":
			return true
		}
	case "task-type":
		return sub == "list"
	case "worktree":
		return sub == "list"
	}
	return false
}

func isAllowedReadOnlyGo(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "env":
		// Reject mutating flags (`-w`, `-u`) that write global Go env files outside the worktree.
		for _, a := range args[1:] {
			if a == "-w" || a == "-u" || strings.HasPrefix(a, "-w=") || strings.HasPrefix(a, "-u=") || strings.Contains(a, "=") {
				return false
			}
		}
		return true
	case "test", "vet", "list", "version", "doc":
		// Reject flags that execute arbitrary binaries or write output files into the worktree.
		for _, a := range args[1:] {
			for _, bad := range []string{"-exec", "-toolexec", "-o", "-c", "-coverprofile", "-cpuprofile", "-memprofile", "-blockprofile", "-mutexprofile", "-trace"} {
				if a == bad || strings.HasPrefix(a, bad+"=") {
					return false
				}
			}
		}
		return true
	default:
		return false
	}
}

func isAllowedReadOnlyNodePkgMgr(args []string) bool {
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "--dir" || a == "-C" || a == "--prefix" || a == "--filter" || a == "-F" {
			i += 2
			continue
		}
		if strings.HasPrefix(a, "--dir=") || strings.HasPrefix(a, "--prefix=") || strings.HasPrefix(a, "--filter=") {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			return false
		}
		break
	}
	if i >= len(args) {
		return false
	}
	sub := args[i]
	if sub == "run" {
		if i+1 >= len(args) {
			return false
		}
		sub = args[i+1]
	}
	switch sub {
	case "test", "build", "lint", "typecheck", "check":
		return true
	default:
		return false
	}
}

func isAllowedReadOnlyPythonTool(bin string, args []string) bool {
	switch bin {
	case "pytest", "mypy":
		return true
	case "ruff":
		if len(args) == 0 || args[0] != "check" {
			return false
		}
		for _, a := range args[1:] {
			if a == "--fix" || a == "--unsafe-fixes" {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func isAllowedReadOnlyCargo(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "test", "check":
		return true
	case "clippy":
		for _, a := range args[1:] {
			if a == "--fix" || a == "--allow-dirty" || a == "--allow-staged" {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func isAllowedReadOnlySed(args []string) bool {
	// Require `-n` and strictly allow simple line-range print expressions (no `-i`, no `w`/`e` commands).
	hasN := false
	exprSeen := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-n" || a == "--quiet" || a == "--silent" {
			hasN = true
			continue
		}
		if a == "-e" {
			if i+1 >= len(args) {
				return false
			}
			i++
			if !isSafeSedPrintExpr(args[i]) {
				return false
			}
			exprSeen = true
			continue
		}
		if strings.HasPrefix(a, "-") {
			return false
		}
		if !exprSeen {
			if !isSafeSedPrintExpr(a) {
				return false
			}
			exprSeen = true
		}
	}
	return hasN && exprSeen
}

func isSafeSedPrintExpr(expr string) bool {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return false
	}
	for _, r := range expr {
		if (r >= '0' && r <= '9') || r == ',' || r == '$' || r == ';' || r == 'p' || r == ' ' || r == '\t' {
			continue
		}
		return false
	}
	return strings.ContainsRune(expr, 'p')
}

func isAllowedReadOnlyFind(args []string) bool {
	for _, a := range args {
		switch a {
		case "-exec", "-execdir", "-ok", "-okdir", "-delete", "-fprint", "-fprint0", "-fprintf", "-fls":
			return false
		}
	}
	return true
}

func hasFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag {
			return true
		}
	}
	return false
}
