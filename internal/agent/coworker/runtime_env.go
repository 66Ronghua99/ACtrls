package coworker

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func (m *Manager) resolveRuntimeWorkspaces(room protocol.WorkroomSummary, member protocol.WorkroomMember, cli string) (primaryDir string, additionalDirs []string, isMemberRO bool, scratchDir string, err error) {
	if len(room.Workspaces) == 0 {
		scratchDir = filepath.Join(m.globalDir, "workrooms", room.ID, "scratch")
		if mkErr := os.MkdirAll(scratchDir, 0o700); mkErr != nil {
			return "", nil, false, "", fmt.Errorf("create room scratch dir: %w", mkErr)
		}
		return scratchDir, nil, false, scratchDir, nil
	}

	primaryIdx := 0
	for i, ws := range room.Workspaces {
		if ws.IsPrimary {
			primaryIdx = i
			break
		}
	}

	primaryWS := room.Workspaces[primaryIdx]
	primaryDir = effectiveMountPath(primaryWS)
	if primaryDir == "" {
		return "", nil, false, "", fmt.Errorf("%w: primary workspace mount path is empty", ErrInvalidInput)
	}

	// Member is read-only if all mounted workspaces are effectively "ro" for this member.
	anyRW := false
	for _, ws := range room.Workspaces {
		if effectiveMemberMountAccess(ws, member) == WorkspaceAccessRW {
			anyRW = true
			break
		}
	}
	isMemberRO = !anyRW

	cliLower := strings.ToLower(strings.TrimSpace(cli))
	switch cliLower {
	case "codex":
		// For codex, pass all effectively rw mounts as writableRoots.
		for _, ws := range room.Workspaces {
			if effectiveMemberMountAccess(ws, member) == WorkspaceAccessRW {
				if p := effectiveMountPath(ws); p != "" {
					additionalDirs = append(additionalDirs, p)
				}
			}
		}
	case "agy":
		// For agy, pass secondary mount paths as --add-dir metadata.
		for i, ws := range room.Workspaces {
			if i == primaryIdx {
				continue
			}
			if p := effectiveMountPath(ws); p != "" {
				additionalDirs = append(additionalDirs, p)
			}
		}
	}
	return primaryDir, additionalDirs, isMemberRO, "", nil
}

func (m *Manager) buildRuntimePatch(detail protocol.CoworkerDetail, cli string, isMemberRO bool, additionalDirs []string) runtime.ConfigPatch {
	patch := runtime.ConfigPatch{
		UseBotBroker:   true,
		AdditionalDirs: additionalDirs,
	}

	if model := strings.TrimSpace(detail.Summary.Runtime.Model); model != "" {
		if m.guard == nil || m.guard.ValidateModel(cli, model) == nil {
			patch.Model = &model
		}
	}
	if effort := strings.TrimSpace(detail.Summary.Runtime.Effort); effort != "" {
		patch.Effort = &effort
	}
	if agentMode := strings.TrimSpace(detail.Summary.Runtime.AgentMode); agentMode != "" {
		if m.guard == nil || m.guard.ValidateAgentMode(cli, agentMode) == nil {
			patch.AgentMode = &agentMode
		}
	}

	if isMemberRO {
		roPerm := "read-only"
		patch.PermissionMode = &roPerm
		patch.AutoApproveTools = false
		patch.ToolApprovalMode = runtime.ToolApprovalNone
		if patch.AgentMode != nil && strings.EqualFold(strings.TrimSpace(*patch.AgentMode), "auto") {
			patch.AgentMode = nil
		}
		return patch
	}

	switch detail.Summary.Permissions.CLIPermission {
	case PermissionFullAccess:
		if m.guard == nil || m.guard.AllowFullAccess(cli) {
			full := PermissionFullAccess
			patch.PermissionMode = &full
			patch.AutoApproveTools = true
			patch.ToolApprovalMode = runtime.ToolApprovalAll
		} else {
			def := PermissionDefault
			patch.PermissionMode = &def
			patch.AutoApproveTools = true
			patch.ToolApprovalMode = runtime.ToolApprovalAll
		}
	case PermissionWorkspaceWrite:
		def := PermissionDefault
		patch.PermissionMode = &def
		patch.AutoApproveTools = true
		patch.ToolApprovalMode = runtime.ToolApprovalAll
	default:
		def := PermissionDefault
		patch.PermissionMode = &def
	}
	return patch
}

func primaryWorkspaceDir(room protocol.WorkroomSummary) string {
	if len(room.Workspaces) == 0 {
		return ""
	}
	for _, ws := range room.Workspaces {
		if ws.IsPrimary {
			return effectiveMountPath(ws)
		}
	}
	return effectiveMountPath(room.Workspaces[0])
}

func (m *Manager) roomTokenDir() string {
	return filepath.Join(m.globalDir, "workrooms", "_tokens")
}

// writeRoomTokenFile writes a 0600 per-room token file inside a 0700 directory,
// refusing symlinks at both the directory and leaf file level.
func (m *Manager) writeRoomTokenFile(roomID, token string) (string, error) {
	if err := ValidateRoomID(roomID); err != nil {
		return "", err
	}
	workroomsDir := filepath.Join(m.globalDir, "workrooms")
	if err := ensureDirNoSymlink(workroomsDir); err != nil {
		return "", err
	}
	tokenDir := m.roomTokenDir()
	if err := ensureDirNoSymlink(tokenDir); err != nil {
		return "", err
	}
	target := filepath.Join(tokenDir, roomID+".tok")
	if info, err := os.Lstat(target); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return "", fmt.Errorf("symlink or non-regular token file not permitted at %q", target)
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}

	tmp, err := os.CreateTemp(tokenDir, ".tok-*")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if _, err := tmp.WriteString(token + "\n"); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	_ = os.Chmod(target, 0o600)
	return target, nil
}

// CleanupRoomTokenFile removes a workroom's local UDS token file if present.
func (m *Manager) CleanupRoomTokenFile(roomID string) {
	if ValidateRoomID(roomID) != nil {
		return
	}
	target := filepath.Join(m.roomTokenDir(), roomID+".tok")
	if fi, err := os.Lstat(target); err == nil && fi.Mode().IsRegular() {
		_ = os.Remove(target)
	}
}

func (m *Manager) cleanupStaleRoomTokenFiles(keepRoomIDs map[string]bool) {
	dir := m.roomTokenDir()
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".tok") {
			continue
		}
		roomID := strings.TrimSuffix(name, ".tok")
		if keepRoomIDs[roomID] {
			continue
		}
		full := filepath.Join(dir, name)
		if fi, statErr := os.Lstat(full); statErr == nil && fi.Mode().IsRegular() {
			_ = os.Remove(full)
		}
	}
}

func ensureDirNoSymlink(dir string) error {
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink directory not permitted at %q", dir)
		}
		if !info.IsDir() {
			return fmt.Errorf("expected directory at %q", dir)
		}
		_ = os.Chmod(dir, 0o700)
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(dir, 0o700)
	return nil
}

// IsCoworkerSession reports whether (agentType, sessionID) belongs to a Coworker
// Workroom member or an ephemeral AI Coworker draft session so watcher.Manager
// keeps it classified as an automated/bot session out of the human Inbox & Projects.
func (m *Manager) IsCoworkerSession(agentType, sessionID string) bool {
	if m == nil {
		return false
	}
	agentType = strings.TrimSpace(agentType)
	sessionID = strings.TrimSpace(sessionID)
	if agentType == "" || sessionID == "" {
		return false
	}
	key := runtime.SessionKey{AgentType: agentType, SessionID: sessionID}
	m.mu.Lock()
	_, inRoom := m.sessionIndex[key]
	_, inDraft := m.draftSessions[key]
	_, knownDraft := m.knownDraftSessions[key]
	_, inKnown := m.knownSessions[key]
	hydrated := m.knownSessionsHydrated
	m.mu.Unlock()
	if inRoom || inDraft || knownDraft || inKnown {
		return true
	}
	if hydrated || m.store == nil {
		return false
	}
	// Fallback before Start() if a caller queries IsCoworkerSession prior to hydration:
	// hydrate once so subsequent calls remain O(1) with zero SQLite overhead.
	m.hydrateKnownSessions()
	m.mu.Lock()
	_, inKnown = m.knownSessions[key]
	m.mu.Unlock()
	return inKnown
}

func (m *Manager) recordKnownSession(agentType, sessionID string) {
	if m == nil {
		return
	}
	agentType = strings.TrimSpace(agentType)
	sessionID = strings.TrimSpace(sessionID)
	if agentType == "" || sessionID == "" {
		return
	}
	key := runtime.SessionKey{AgentType: agentType, SessionID: sessionID}
	m.mu.Lock()
	if m.knownSessions == nil {
		m.knownSessions = make(map[runtime.SessionKey]struct{})
	}
	m.knownSessions[key] = struct{}{}
	m.mu.Unlock()
}

func (m *Manager) hydrateKnownSessions() {
	if m == nil || m.store == nil {
		return
	}
	pairs, err := m.store.ListAllKnownSessions()
	if err != nil {
		return
	}
	m.mu.Lock()
	if m.knownSessions == nil {
		m.knownSessions = make(map[runtime.SessionKey]struct{}, len(pairs))
	}
	for _, p := range pairs {
		m.knownSessions[runtime.SessionKey{AgentType: p[0], SessionID: p[1]}] = struct{}{}
	}
	m.knownSessionsHydrated = true
	m.mu.Unlock()
}

func computeInternalRoots(globalDir string) []string {
	trimmed := strings.TrimSpace(globalDir)
	if trimmed == "" {
		return nil
	}
	cleanGlobal := filepath.Clean(trimmed)
	roots := []string{
		filepath.Join(cleanGlobal, "workrooms"),
		filepath.Join(cleanGlobal, workroomWorktreesDirName),
	}
	if eval, err := filepath.EvalSymlinks(cleanGlobal); err == nil {
		resolvedGlobal := filepath.Clean(eval)
		if resolvedGlobal != cleanGlobal {
			roots = append(roots,
				filepath.Join(resolvedGlobal, "workrooms"),
				filepath.Join(resolvedGlobal, workroomWorktreesDirName),
			)
		}
	}
	return roots
}

// IsInternalPath reports whether projectPath lies inside Hydra's internal Coworker
// workspace directories (<globalDir>/workrooms/ or <globalDir>/workroom-worktrees/).
func (m *Manager) IsInternalPath(projectPath string) bool {
	if m == nil || strings.TrimSpace(projectPath) == "" || len(m.internalRoots) == 0 {
		return false
	}
	cleanTarget := filepath.Clean(projectPath)
	for _, root := range m.internalRoots {
		if isPathWithin(root, cleanTarget) {
			return true
		}
	}
	// Only resolve symlinks if cleanTarget could plausibly be a symlinked alias
	// to our globalDir (skip EvalSymlinks for normal non-symlinked project paths
	// when cleanTarget's parent directory is clearly unrelated, or check Lstat).
	if eval, err := filepath.EvalSymlinks(cleanTarget); err == nil {
		resolvedTarget := filepath.Clean(eval)
		if resolvedTarget != cleanTarget {
			for _, root := range m.internalRoots {
				if isPathWithin(root, resolvedTarget) {
					return true
				}
			}
		}
	}
	return false
}

func shellQuoteArg(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '/' || c == '.' || c == '_' || c == '-' || c == ':' || c == '+' || c == '@' {
			continue
		}
		safe = false
		break
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func isExecutableFile(p string) bool {
	if strings.TrimSpace(p) == "" || strings.ContainsAny(p, "\n\r\x00") {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
}

// resolveHydraBinary locates a runnable absolute path to the `hydra` CLI binary
// (preferring a sibling next to the running agent-server binary, then exec.LookPath,
// then common user/system bin dirs) and shell-quotes it if needed. Returning an
// absolute path prevents `command not found: hydra` inside CLI subshells whose PATH
// omits ~/.local/bin or the agent-server install directory.
func resolveHydraBinary(override string) string {
	if trimmed := strings.TrimSpace(override); trimmed != "" {
		return shellQuoteArg(trimmed)
	}
	var candidates []string
	if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "hydra"))
	}
	if found, err := exec.LookPath("hydra"); err == nil && strings.TrimSpace(found) != "" {
		if abs, err := filepath.Abs(found); err == nil {
			candidates = append(candidates, abs)
		} else {
			candidates = append(candidates, found)
		}
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		candidates = append(candidates, filepath.Join(home, ".local", "bin", "hydra"))
	}
	candidates = append(candidates, "/opt/homebrew/bin/hydra", "/usr/local/bin/hydra")

	for _, c := range candidates {
		if abs, err := filepath.Abs(c); err == nil {
			c = abs
		} else {
			c = filepath.Clean(c)
		}
		if isExecutableFile(c) {
			return shellQuoteArg(c)
		}
	}
	return "hydra"
}

func (m *Manager) coworkerCLIPrefixForMember(roomID, coworkerID, tokenFilePath string) string {
	return formatCoworkerCLIPrefix(m.hydraBin, m.sockPath, roomID, coworkerID, tokenFilePath)
}

// ManagedWorkspaceDirs returns the managed Workroom worktree and scratch base directories
// for registering with watcher.Manager so Member Live View can read transcripts and
// resolve pending runtime interactions inside isolated Workroom worktrees/scratch dirs.
func (m *Manager) ManagedWorkspaceDirs() []string {
	if m == nil || strings.TrimSpace(m.globalDir) == "" {
		return nil
	}
	return []string{
		filepath.Join(m.globalDir, workroomWorktreesDirName),
		filepath.Join(m.globalDir, "workrooms"),
	}
}

// LookupCoworkerSession resolves the effective working directory and owning project root
// for an active or historical Workroom member session so watcher.Manager can safely
// inspect transcripts and live runtime interactions while enforcing allowed_roots on the
// mounted repository root.
func (m *Manager) LookupCoworkerSession(agentType, sessionID string) (workDir, projectRoot string, ok bool) {
	if m == nil || m.store == nil {
		return "", "", false
	}
	agentType = strings.TrimSpace(agentType)
	sessionID = strings.TrimSpace(sessionID)
	if agentType == "" || sessionID == "" {
		return "", "", false
	}
	key := runtime.SessionKey{AgentType: agentType, SessionID: sessionID}
	var roomID string
	m.mu.Lock()
	if mk, exists := m.sessionIndex[key]; exists {
		roomID = mk.roomID
	}
	m.mu.Unlock()

	if roomID == "" {
		var found bool
		var err error
		roomID, found, err = m.store.LookupMemberSessionRoom(agentType, sessionID)
		if err != nil || !found || roomID == "" {
			return "", "", false
		}
	}
	room, err := m.store.GetWorkroom(roomID)
	if err != nil {
		return "", "", false
	}
	if len(room.Workspaces) == 0 {
		return filepath.Join(m.globalDir, "workrooms", room.ID, "scratch"), "", true
	}
	primary := room.Workspaces[0]
	for _, ws := range room.Workspaces {
		if ws.IsPrimary {
			primary = ws
			break
		}
	}
	return effectiveMountPath(primary), strings.TrimSpace(primary.Path), true
}
