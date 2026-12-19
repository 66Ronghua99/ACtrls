package coworker

import (
	"fmt"
	"os"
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
	m.mu.Unlock()
	if inRoom || inDraft || knownDraft {
		return true
	}
	if m.store != nil {
		if ok, err := m.store.IsKnownSession(agentType, sessionID); err == nil && ok {
			return true
		}
	}
	return false
}

// IsInternalPath reports whether projectPath lies inside Hydra's internal Coworker
// workspace directories (<globalDir>/workrooms/ or <globalDir>/workroom-worktrees/).
func (m *Manager) IsInternalPath(projectPath string) bool {
	if m == nil || strings.TrimSpace(projectPath) == "" || strings.TrimSpace(m.globalDir) == "" {
		return false
	}
	cleanTarget := filepath.Clean(projectPath)
	resolvedTarget := cleanTarget
	if eval, err := filepath.EvalSymlinks(cleanTarget); err == nil {
		resolvedTarget = filepath.Clean(eval)
	}
	cleanGlobal := filepath.Clean(m.globalDir)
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
	for _, root := range roots {
		if isPathWithin(root, cleanTarget) || isPathWithin(root, resolvedTarget) {
			return true
		}
	}
	return false
}
