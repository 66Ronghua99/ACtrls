package coworker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/66Ronghua99/Hydra/internal/agent/fspolicy"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

func (m *Manager) fsPolicy() *fspolicy.Policy {
	if m.guard != nil {
		return m.guard.FSPolicy()
	}
	return nil
}

func (m *Manager) emitRosterUpdated(scopeRoot string) {
	if m.onEvent == nil || m.roster == nil {
		return
	}
	var scopes []string
	if strings.TrimSpace(scopeRoot) != "" {
		scopes = []string{scopeRoot}
	}
	list, err := m.roster.List(scopes)
	if err != nil {
		return
	}
	m.onEvent(protocol.EventCoworkerRosterUpdated, protocol.CoworkerRosterUpdatedEvent{
		MachineID: m.machineID,
		ScopeRoot: strings.TrimSpace(scopeRoot),
		Coworkers: list,
	})
}

func newWorkroomID() (string, error) {
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate workroom id: %w", err)
	}
	return "rm-" + hex.EncodeToString(raw[:]), nil
}

// --- Read RPC Service Methods ---

func (m *Manager) ListCoworkers(_ context.Context, req protocol.ListCoworkersRequest) (*protocol.ListCoworkersResponse, error) {
	var scopes []string
	if sr := strings.TrimSpace(req.ScopeRoot); sr != "" {
		scopes = []string{sr}
	}
	coworkers, err := m.roster.List(scopes)
	if err != nil {
		return nil, err
	}
	if coworkers == nil {
		coworkers = []protocol.CoworkerSummary{}
	}
	resp := &protocol.ListCoworkersResponse{
		MachineID: m.machineID,
		Coworkers: coworkers,
		DraftJobs: m.ListDraftJobs(),
	}
	if req.IncludeTemplates {
		resp.Templates = StarterTemplates()
	}
	return resp, nil
}

func (m *Manager) GetCoworker(_ context.Context, req protocol.GetCoworkerRequest) (*protocol.GetCoworkerResponse, error) {
	detail, err := m.roster.Get(req.ScopeRoot, req.ID)
	if err != nil {
		return nil, err
	}
	return &protocol.GetCoworkerResponse{Coworker: detail}, nil
}

func (m *Manager) ListWorkrooms(_ context.Context, req protocol.ListWorkroomsRequest) (*protocol.ListWorkroomsResponse, error) {
	rooms, needsBoss, err := m.store.ListWorkrooms(req.Status, req.IncludeArchived)
	if err != nil {
		return nil, err
	}
	if rooms == nil {
		rooms = []protocol.WorkroomSummary{}
	}
	return &protocol.ListWorkroomsResponse{
		MachineID:      m.machineID,
		Workrooms:      rooms,
		NeedsBossCount: needsBoss,
	}, nil
}

func (m *Manager) GetWorkroom(_ context.Context, req protocol.GetWorkroomRequest) (*protocol.GetWorkroomResponse, error) {
	room, err := m.store.GetWorkroom(req.RoomID)
	if err != nil {
		return nil, err
	}
	msgs, hasMore, err := m.store.ListMessages(req.RoomID, req.BeforeMsgID, req.AfterMsgID, req.Limit)
	if err != nil {
		return nil, err
	}
	if msgs == nil {
		msgs = []protocol.WorkroomMessage{}
	}
	return &protocol.GetWorkroomResponse{
		Workroom: room,
		Messages: msgs,
		HasMore:  hasMore,
	}, nil
}

// --- Write RPC Service Methods ---

func (m *Manager) CreateCoworker(_ context.Context, req protocol.CreateCoworkerRequest) (*protocol.CreateCoworkerResponse, error) {
	detail, err := m.roster.Create(req)
	if err != nil {
		return nil, err
	}
	m.emitRosterUpdated(detail.Summary.ScopeRoot)
	return &protocol.CreateCoworkerResponse{
		OK:       true,
		Coworker: detail,
	}, nil
}

func (m *Manager) UpdateCoworker(_ context.Context, req protocol.UpdateCoworkerRequest) (*protocol.UpdateCoworkerResponse, error) {
	if m.guard != nil && req.Runtime != nil {
		cli := strings.TrimSpace(req.Runtime.CLI)
		if cli == "" {
			if existing, err := m.roster.Get(req.ScopeRoot, req.ID); err == nil {
				cli = strings.TrimSpace(existing.Summary.Runtime.CLI)
			}
		}
		if cli != "" {
			if rpcErr := m.guard.ValidateModel(cli, req.Runtime.Model); rpcErr != nil {
				return nil, rpcErr
			}
			if rpcErr := m.guard.ValidateAgentMode(cli, req.Runtime.AgentMode); rpcErr != nil {
				return nil, rpcErr
			}
		}
	}
	detail, err := m.roster.Update(req)
	if err != nil {
		return nil, err
	}
	m.emitRosterUpdated(detail.Summary.ScopeRoot)
	return &protocol.UpdateCoworkerResponse{
		OK:       true,
		Coworker: detail,
	}, nil
}

func (m *Manager) DeleteCoworker(_ context.Context, req protocol.DeleteCoworkerRequest) (*protocol.DeleteCoworkerResponse, error) {
	normScope, err := NormalizeScopeRoot(req.ScopeRoot, m.fsPolicy())
	if err != nil {
		return nil, err
	}
	if err := m.roster.Delete(normScope, req.ID); err != nil {
		return nil, err
	}
	m.emitRosterUpdated(normScope)
	return &protocol.DeleteCoworkerResponse{OK: true}, nil
}

func (m *Manager) TrustCoworker(_ context.Context, req protocol.TrustCoworkerRequest) (*protocol.TrustCoworkerResponse, error) {
	summary, err := m.roster.Trust(req.ScopeRoot, req.ID, req.ConfigHash, req.Trusted)
	if err != nil {
		return nil, err
	}
	m.emitRosterUpdated(summary.ScopeRoot)
	return &protocol.TrustCoworkerResponse{
		OK:       true,
		Coworker: summary,
	}, nil
}

func (m *Manager) AIDraftCoworkerRPC(_ context.Context, req protocol.AIDraftCoworkerRequest) (*protocol.AIDraftCoworkerResponse, error) {
	job, err := m.StartAIDraftCoworker(req)
	if err != nil {
		return nil, err
	}
	return &protocol.AIDraftCoworkerResponse{
		OK:  true,
		Job: job,
	}, nil
}

func (m *Manager) CancelCoworkerDraftRPC(_ context.Context, req protocol.CancelCoworkerDraftRequest) (*protocol.CancelCoworkerDraftResponse, error) {
	job, err := m.CancelCoworkerDraft(req.JobID)
	if err != nil {
		return nil, err
	}
	return &protocol.CancelCoworkerDraftResponse{
		OK:  true,
		Job: job,
	}, nil
}

func (m *Manager) DismissCoworkerDraftRPC(_ context.Context, req protocol.DismissCoworkerDraftRequest) (*protocol.DismissCoworkerDraftResponse, error) {
	if err := m.DismissCoworkerDraft(req.JobID); err != nil {
		return nil, err
	}
	return &protocol.DismissCoworkerDraftResponse{OK: true}, nil
}

func (m *Manager) prepareWorkroomMounts(ctx context.Context, roomID string, mounts []protocol.WorkroomWorkspaceMount, existing []protocol.WorkroomWorkspaceMount) ([]protocol.WorkroomWorkspaceMount, []RemoveWorktreeOptions, error) {
	existingByID := make(map[string]protocol.WorkroomWorkspaceMount, len(existing))
	for _, ws := range existing {
		existingByID[ws.ID] = ws
	}

	seenIDs := make(map[string]struct{}, len(mounts))
	prepared := make([]protocol.WorkroomWorkspaceMount, 0, len(mounts))
	var createdWorktrees []RemoveWorktreeOptions

	cleanupCreated := func() {
		for _, opt := range createdWorktrees {
			_ = RemoveWorkroomWorktree(context.Background(), opt)
		}
	}

	policy := m.fsPolicy()
	for i, ws := range mounts {
		ws.ID = strings.TrimSpace(ws.ID)
		if ws.ID == "" {
			ws.ID = fmt.Sprintf("ws-%d", i+1)
		}
		if err := ValidateMountID(ws.ID); err != nil {
			cleanupCreated()
			return nil, nil, err
		}
		if _, dup := seenIDs[ws.ID]; dup {
			cleanupCreated()
			return nil, nil, fmt.Errorf("%w: duplicate workspace mount id %q", ErrInvalidInput, ws.ID)
		}
		seenIDs[ws.ID] = struct{}{}

		ws.Path = strings.TrimSpace(ws.Path)
		if ws.Path == "" || !filepath.IsAbs(ws.Path) {
			cleanupCreated()
			return nil, nil, fmt.Errorf("%w: workspace mount %q path must be absolute", ErrInvalidInput, ws.ID)
		}
		if m.guard != nil {
			if rpcErr := m.guard.ValidateCLIAndPath("", ws.Path); rpcErr != nil {
				cleanupCreated()
				return nil, nil, rpcErr
			}
		}
		ws.Path = filepath.Clean(ws.Path)
		ws.Access = strings.TrimSpace(ws.Access)
		if ws.Access == "" {
			ws.Access = WorkspaceAccessRW
		}
		if err := ValidateWorkspaceAccess(ws.Access); err != nil {
			cleanupCreated()
			return nil, nil, err
		}
		ws.Label = strings.TrimSpace(ws.Label)

		if ws.GitWorktree != nil && ws.GitWorktree.Enabled {
			prev, hasPrev := existingByID[ws.ID]
			if hasPrev && prev.GitWorktree != nil && prev.GitWorktree.Enabled && strings.TrimSpace(prev.GitWorktree.WorktreePath) != "" {
				ws.GitWorktree = &protocol.WorkroomGitWorktree{
					Enabled:      true,
					Branch:       prev.GitWorktree.Branch,
					BaseRef:      prev.GitWorktree.BaseRef,
					WorktreePath: prev.GitWorktree.WorktreePath,
				}
			} else {
				res, err := CreateWorkroomWorktree(ctx, CreateWorktreeOptions{
					GlobalDir: m.globalDir,
					RoomID:    roomID,
					MountID:   ws.ID,
					RepoPath:  ws.Path,
					Branch:    strings.TrimSpace(ws.GitWorktree.Branch),
					BaseRef:   strings.TrimSpace(ws.GitWorktree.BaseRef),
					Policy:    policy,
				})
				if err != nil {
					cleanupCreated()
					return nil, nil, err
				}
				ws.GitWorktree = &protocol.WorkroomGitWorktree{
					Enabled:      true,
					Branch:       res.Branch,
					BaseRef:      res.BaseRef,
					WorktreePath: res.WorktreePath,
				}
				createdWorktrees = append(createdWorktrees, RemoveWorktreeOptions{
					GlobalDir:    m.globalDir,
					RoomID:       roomID,
					MountID:      ws.ID,
					RepoPath:     ws.Path,
					WorktreePath: res.WorktreePath,
					Force:        true,
					Policy:       policy,
				})
			}
		}
		prepared = append(prepared, ws)
	}
	return prepared, createdWorktrees, nil
}

func (m *Manager) validateAndBuildMember(roomID string, spec protocol.WorkroomMemberInviteSpec) (protocol.WorkroomMember, error) {
	cowID := strings.TrimSpace(spec.CoworkerID)
	if err := ValidateCoworkerID(cowID); err != nil {
		return protocol.WorkroomMember{}, err
	}
	detail, err := m.roster.Get(spec.ScopeRoot, cowID)
	if err != nil {
		return protocol.WorkroomMember{}, err
	}
	if detail.Summary.TrustStatus != TrustStatusTrusted {
		return protocol.WorkroomMember{}, fmt.Errorf("%w: coworker %q is %s and must be trusted before joining a workroom", ErrUntrusted, cowID, detail.Summary.TrustStatus)
	}
	if m.guard != nil {
		if rpcErr := m.guard.ValidateCLIAndPath(detail.Summary.Runtime.CLI, ""); rpcErr != nil {
			return protocol.WorkroomMember{}, rpcErr
		}
		if rpcErr := m.guard.ValidateModel(detail.Summary.Runtime.CLI, detail.Summary.Runtime.Model); rpcErr != nil {
			return protocol.WorkroomMember{}, rpcErr
		}
		if rpcErr := m.guard.ValidateAgentMode(detail.Summary.Runtime.CLI, detail.Summary.Runtime.AgentMode); rpcErr != nil {
			return protocol.WorkroomMember{}, rpcErr
		}
	}
	access := make(map[string]string, len(spec.WorkspaceAccess))
	for k, v := range spec.WorkspaceAccess {
		v = strings.TrimSpace(v)
		if err := ValidateWorkspaceAccess(v); err != nil {
			return protocol.WorkroomMember{}, err
		}
		access[strings.TrimSpace(k)] = v
	}
	return protocol.WorkroomMember{
		RoomID:          roomID,
		CoworkerID:      detail.Summary.ID,
		ScopeRoot:       detail.Summary.ScopeRoot,
		DisplayName:     detail.Summary.Name,
		Title:           detail.Summary.Title,
		Avatar:          detail.Summary.Avatar,
		Color:           detail.Summary.Color,
		WorkspaceAccess: access,
		Status:          MemberStatusIdle,
	}, nil
}

func (m *Manager) CreateWorkroom(ctx context.Context, req protocol.CreateWorkroomRequest) (*protocol.CreateWorkroomResponse, error) {
	title := strings.TrimSpace(req.Title)
	if title == "" {
		return nil, fmt.Errorf("%w: title is required", ErrInvalidInput)
	}
	roomID, err := newWorkroomID()
	if err != nil {
		return nil, err
	}

	mounts, createdWorktrees, err := m.prepareWorkroomMounts(ctx, roomID, req.Workspaces, nil)
	if err != nil {
		return nil, err
	}
	cleanupWorktrees := func() {
		for _, opt := range createdWorktrees {
			_ = RemoveWorkroomWorktree(context.Background(), opt)
		}
	}

	members := make([]protocol.WorkroomMember, 0, len(req.Members))
	seenMembers := make(map[string]struct{}, len(req.Members))
	for _, spec := range req.Members {
		member, err := m.validateAndBuildMember(roomID, spec)
		if err != nil {
			cleanupWorktrees()
			return nil, err
		}
		if _, dup := seenMembers[member.CoworkerID]; dup {
			continue
		}
		seenMembers[member.CoworkerID] = struct{}{}
		members = append(members, member)
	}

	leadID := strings.TrimSpace(req.LeadCoworkerID)
	if leadID != "" {
		if _, ok := seenMembers[leadID]; !ok {
			cleanupWorktrees()
			return nil, fmt.Errorf("%w: lead_coworker_id %q must be one of the workroom members", ErrInvalidInput, leadID)
		}
	}

	room, err := m.store.CreateWorkroom(CreateWorkroomInput{
		ID:                 roomID,
		Title:              title,
		Goal:               strings.TrimSpace(req.Goal),
		LeadCoworkerID:     leadID,
		Workspaces:         mounts,
		Members:            members,
		MaxAutonomousTurns: req.MaxAutonomousTurns,
		SoftEscalateTurns:  req.SoftEscalateTurns,
	})
	if err != nil {
		cleanupWorktrees()
		return nil, err
	}

	m.emitWorkroomUpdated(room)
	return &protocol.CreateWorkroomResponse{
		OK:       true,
		Workroom: room,
	}, nil
}

func (m *Manager) UpdateWorkroom(ctx context.Context, req protocol.UpdateWorkroomRequest) (*protocol.UpdateWorkroomResponse, error) {
	room, err := m.store.GetWorkroom(req.RoomID)
	if err != nil {
		return nil, err
	}
	if room.Status == WorkroomStatusArchived {
		return nil, fmt.Errorf("%w: workroom %q is archived", ErrConflict, req.RoomID)
	}

	patch := WorkroomPatch{
		Title:              req.Title,
		Goal:               req.Goal,
		MaxAutonomousTurns: req.MaxAutonomousTurns,
		SoftEscalateTurns:  req.SoftEscalateTurns,
	}
	var createdWorktrees []RemoveWorktreeOptions
	if req.Workspaces != nil {
		mounts, created, err := m.prepareWorkroomMounts(ctx, room.ID, *req.Workspaces, room.Workspaces)
		if err != nil {
			return nil, err
		}
		createdWorktrees = created
		patch.Workspaces = &mounts
	}

	updated, err := m.store.UpdateWorkroom(room.ID, patch)
	if err != nil {
		for _, opt := range createdWorktrees {
			_ = RemoveWorkroomWorktree(context.Background(), opt)
		}
		return nil, err
	}

	m.emitWorkroomUpdated(updated)
	return &protocol.UpdateWorkroomResponse{
		OK:       true,
		Workroom: updated,
	}, nil
}

func (m *Manager) PostWorkroomMessage(ctx context.Context, req protocol.PostWorkroomMessageRequest) (*protocol.PostWorkroomMessageResponse, error) {
	msg, room, err := m.PostMessage(ctx, PostMessageInput{
		RoomID:      req.RoomID,
		SenderType:  SenderTypeOwner,
		SenderID:    "owner",
		Recipients:  req.Recipients,
		Kind:        req.Kind,
		RefMsgID:    req.RefMsgID,
		BodyMD:      req.BodyMD,
		Attachments: req.Attachments,
	})
	if err != nil {
		return nil, err
	}
	return &protocol.PostWorkroomMessageResponse{
		OK:       true,
		Message:  msg,
		Workroom: &room,
	}, nil
}

func (m *Manager) PauseWorkroom(ctx context.Context, req protocol.PauseWorkroomRequest) (*protocol.PauseWorkroomResponse, error) {
	room, err := m.store.GetWorkroom(req.RoomID)
	if err != nil {
		return nil, err
	}
	if room.Status == WorkroomStatusArchived {
		return nil, fmt.Errorf("%w: workroom %q is archived", ErrConflict, req.RoomID)
	}

	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = PauseReasonOwnerPaused
	}
	if err := ValidatePauseReason(reason); err != nil {
		return nil, err
	}
	status := WorkroomStatusPaused
	updated, err := m.store.UpdateWorkroom(room.ID, WorkroomPatch{
		Status:      &status,
		PauseReason: &reason,
	})
	if err != nil {
		return nil, err
	}

	for _, member := range updated.Members {
		if member.Status == MemberStatusRunning || member.Status == MemberStatusWaitingInput {
			_, _ = m.abortMemberInternal(ctx, room.ID, member.CoworkerID, false)
		}
	}

	refreshed, err := m.store.GetWorkroom(room.ID)
	if err != nil {
		refreshed = updated
	}
	m.emitWorkroomUpdated(refreshed)
	return &protocol.PauseWorkroomResponse{
		OK:       true,
		Workroom: refreshed,
	}, nil
}

func (m *Manager) ResumeWorkroom(ctx context.Context, req protocol.ResumeWorkroomRequest) (*protocol.ResumeWorkroomResponse, error) {
	room, err := m.store.GetWorkroom(req.RoomID)
	if err != nil {
		return nil, err
	}
	if room.Status == WorkroomStatusArchived {
		return nil, fmt.Errorf("%w: workroom %q is archived", ErrConflict, req.RoomID)
	}
	if m.isReadOnly() {
		return nil, fmt.Errorf("%w: machine is in read-only mode", ErrReadOnly)
	}

	status := WorkroomStatusActive
	noReason := PauseReasonNone
	zero := 0
	noAttention := false
	updated, err := m.store.UpdateWorkroom(room.ID, WorkroomPatch{
		Status:                    &status,
		PauseReason:               &noReason,
		AutonomousTurnsSinceOwner: &zero,
		NeedsOwnerAttention:       &noAttention,
	})
	if err != nil {
		return nil, err
	}
	falseVal := false
	_ = m.store.UpdateWorkroomRuntimeState(room.ID, &falseVal, &zero)

	if prompt := strings.TrimSpace(req.Prompt); prompt != "" {
		_, updatedAfterPost, err := m.PostMessage(ctx, PostMessageInput{
			RoomID:     room.ID,
			SenderType: SenderTypeOwner,
			SenderID:   "owner",
			Kind:       MessageKindMessage,
			BodyMD:     prompt,
		})
		if err != nil {
			return nil, err
		}
		return &protocol.ResumeWorkroomResponse{
			OK:       true,
			Workroom: updatedAfterPost,
		}, nil
	}

	m.emitWorkroomUpdated(updated)
	for _, member := range updated.Members {
		if member.Status == MemberStatusIdle {
			m.scheduleDelivery(updated.ID, member.CoworkerID, false)
		}
	}
	return &protocol.ResumeWorkroomResponse{
		OK:       true,
		Workroom: updated,
	}, nil
}

func (m *Manager) AcknowledgeWorkroom(_ context.Context, req protocol.AcknowledgeWorkroomRequest) (*protocol.AcknowledgeWorkroomResponse, error) {
	if m.isReadOnly() {
		return nil, fmt.Errorf("%w: machine is in read-only mode", ErrReadOnly)
	}
	room, err := m.store.GetWorkroom(req.RoomID)
	if err != nil {
		return nil, err
	}
	if room.Status == WorkroomStatusArchived {
		return nil, fmt.Errorf("%w: workroom %q is archived", ErrConflict, req.RoomID)
	}

	// Idempotent non-mutating dismissal: ONLY clear needs_owner_attention.
	// Never alter status, pause_reason, autonomous_turns_since_owner,
	// soft_escalated_at_turn, watchdog_nudged, or schedule member deliveries.
	updated := room
	if room.NeedsOwnerAttention {
		noAttention := false
		updated, err = m.store.UpdateWorkroom(room.ID, WorkroomPatch{
			NeedsOwnerAttention: &noAttention,
		})
		if err != nil {
			return nil, err
		}
	}

	m.emitWorkroomUpdated(updated)
	return &protocol.AcknowledgeWorkroomResponse{
		OK:       true,
		Workroom: updated,
	}, nil
}

func (m *Manager) validateWorkroomWorkspacesForUnarchive(ctx context.Context, room protocol.WorkroomSummary) error {
	policy := m.fsPolicy()
	for _, ws := range room.Workspaces {
		wsPath := strings.TrimSpace(ws.Path)
		cleanWSPath, err := validateRepoPath(wsPath, policy)
		if err != nil {
			return fmt.Errorf("%w: workspace %q path is invalid or outside allowed roots: %v", ErrConflict, ws.ID, err)
		}
		if m.guard != nil {
			if rpcErr := m.guard.ValidateCLIAndPath("", cleanWSPath); rpcErr != nil {
				return rpcErr
			}
		}
		info, err := os.Stat(cleanWSPath)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("%w: workspace %q directory no longer exists; cannot unarchive", ErrConflict, ws.ID)
		}

		if ws.GitWorktree != nil && ws.GitWorktree.Enabled {
			isRepo, repoErr := IsGitRepo(ctx, cleanWSPath, policy)
			if repoErr != nil || !isRepo {
				return fmt.Errorf("%w: workspace %q git repository is unavailable; cannot unarchive", ErrConflict, ws.ID)
			}
			wtPath := strings.TrimSpace(ws.GitWorktree.WorktreePath)
			if wtPath == "" {
				return fmt.Errorf("%w: managed worktree path for workspace %q is missing; cannot unarchive", ErrConflict, ws.ID)
			}
			validWT, wtErr := IsManagedWorkroomWorktree(ctx, m.globalDir, wtPath, policy)
			if wtErr != nil {
				return fmt.Errorf("%w: managed worktree for workspace %q failed validation (%v); cannot unarchive", ErrConflict, ws.ID, wtErr)
			}
			if !validWT {
				return fmt.Errorf("%w: managed worktree for workspace %q was removed or is no longer a valid git worktree; cannot unarchive", ErrConflict, ws.ID)
			}
		}
	}
	return nil
}

func (m *Manager) UnarchiveWorkroom(ctx context.Context, req protocol.UnarchiveWorkroomRequest) (*protocol.UnarchiveWorkroomResponse, error) {
	if m.isReadOnly() {
		return nil, fmt.Errorf("%w: machine is in read-only mode", ErrReadOnly)
	}
	room, err := m.store.GetWorkroom(req.RoomID)
	if err != nil {
		return nil, err
	}
	if room.Status != WorkroomStatusArchived {
		return nil, fmt.Errorf("%w: workroom %q is not archived (status=%s)", ErrConflict, req.RoomID, room.Status)
	}

	// Fail-closed: verify every mounted workspace and managed worktree still exists
	// and passes containment + fsPolicy + git validation BEFORE writing token file or mutating DB.
	if err := m.validateWorkroomWorkspacesForUnarchive(ctx, room); err != nil {
		return nil, err
	}

	roomToken, err := m.store.GetWorkroomToken(room.ID)
	if err != nil {
		return nil, fmt.Errorf("load workroom token: %w", err)
	}
	if strings.TrimSpace(roomToken) == "" {
		return nil, fmt.Errorf("%w: workroom %q token is missing", ErrConflict, room.ID)
	}

	if _, err := m.writeRoomTokenFile(room.ID, roomToken); err != nil {
		return nil, fmt.Errorf("restore workroom token file: %w", err)
	}

	// Restore to paused (owner_paused) with archived_at = 0 & needs_owner_attention = false.
	// Never set active, never wake members, never reset autonomous_turns_since_owner.
	status := WorkroomStatusPaused
	pauseReason := PauseReasonOwnerPaused
	noAttention := false
	zeroArchivedAt := int64(0)
	updated, err := m.store.UpdateWorkroom(room.ID, WorkroomPatch{
		Status:              &status,
		PauseReason:         &pauseReason,
		NeedsOwnerAttention: &noAttention,
		ArchivedAt:          &zeroArchivedAt,
	})
	if err != nil {
		m.CleanupRoomTokenFile(room.ID)
		return nil, err
	}

	m.emitWorkroomUpdated(updated)
	return &protocol.UnarchiveWorkroomResponse{
		OK:       true,
		Workroom: updated,
	}, nil
}

func (m *Manager) ArchiveWorkroom(ctx context.Context, req protocol.ArchiveWorkroomRequest) (*protocol.ArchiveWorkroomResponse, error) {
	room, err := m.store.GetWorkroom(req.RoomID)
	if err != nil {
		return nil, err
	}

	// Mark archived in SQLite FIRST so concurrent UDS sends, PostWorkroomMessage,
	// or in-flight turn completions immediately observe the archived state and
	// cannot append messages, recreate the token file, or schedule new deliveries
	// while cleanup is in progress.
	status := WorkroomStatusArchived
	noReason := PauseReasonNone
	noAttention := false
	now := time.Now().Unix()
	updated, err := m.store.UpdateWorkroom(room.ID, WorkroomPatch{
		Status:              &status,
		PauseReason:         &noReason,
		NeedsOwnerAttention: &noAttention,
		ArchivedAt:          &now,
	})
	if err != nil {
		return nil, err
	}

	for _, member := range room.Members {
		_, _ = m.abortMemberInternal(ctx, room.ID, member.CoworkerID, false)
		if m.rt != nil && member.SessionID != "" && member.SessionAgentType != "" {
			m.rt.CloseSession(ctx, member.SessionAgentType, member.SessionID)
		}
		mk := memberKey{roomID: room.ID, coworkerID: member.CoworkerID}
		m.mu.Lock()
		if st, ok := m.members[mk]; ok {
			delete(m.sessionIndex, st.sessionKey)
			delete(m.members, mk)
		}
		m.mu.Unlock()
	}

	m.clearEphemeralImagesForRoom(room.ID)
	m.CleanupRoomTokenFile(room.ID)

	if req.RemoveWorktrees {
		policy := m.fsPolicy()
		for _, ws := range room.Workspaces {
			if ws.GitWorktree != nil && ws.GitWorktree.Enabled {
				_ = RemoveWorkroomWorktree(ctx, RemoveWorktreeOptions{
					GlobalDir:    m.globalDir,
					RoomID:       room.ID,
					MountID:      ws.ID,
					RepoPath:     ws.Path,
					WorktreePath: ws.GitWorktree.WorktreePath,
					Force:        true,
					Policy:       policy,
				})
			}
		}
	}

	if latest, err := m.store.GetWorkroom(room.ID); err == nil {
		updated = latest
	}
	m.emitWorkroomUpdated(updated)
	return &protocol.ArchiveWorkroomResponse{
		OK:       true,
		Workroom: updated,
	}, nil
}

func (m *Manager) InviteWorkroomMember(_ context.Context, req protocol.InviteWorkroomMemberRequest) (*protocol.InviteWorkroomMemberResponse, error) {
	room, err := m.store.GetWorkroom(req.RoomID)
	if err != nil {
		return nil, err
	}
	if room.Status == WorkroomStatusArchived {
		return nil, fmt.Errorf("%w: workroom %q is archived", ErrConflict, req.RoomID)
	}

	memberSpec := protocol.WorkroomMemberInviteSpec{
		CoworkerID:      req.CoworkerID,
		ScopeRoot:       req.ScopeRoot,
		WorkspaceAccess: req.WorkspaceAccess,
	}
	member, err := m.validateAndBuildMember(room.ID, memberSpec)
	if err != nil {
		return nil, err
	}

	added, err := m.store.AddWorkroomMember(member)
	if err != nil {
		return nil, err
	}

	if req.SetAsLead {
		leadID := added.CoworkerID
		if _, err := m.store.UpdateWorkroom(room.ID, WorkroomPatch{LeadCoworkerID: &leadID}); err != nil {
			return nil, err
		}
	}

	updated, err := m.store.GetWorkroom(room.ID)
	if err != nil {
		return nil, err
	}
	m.emitWorkroomUpdated(updated)
	return &protocol.InviteWorkroomMemberResponse{
		OK:       true,
		Member:   added,
		Workroom: updated,
	}, nil
}

func (m *Manager) RemoveWorkroomMember(ctx context.Context, req protocol.RemoveWorkroomMemberRequest) (*protocol.RemoveWorkroomMemberResponse, error) {
	room, err := m.store.GetWorkroom(req.RoomID)
	if err != nil {
		return nil, err
	}
	if room.Status == WorkroomStatusArchived {
		return nil, fmt.Errorf("%w: workroom %q is archived", ErrConflict, req.RoomID)
	}

	member, err := m.store.GetWorkroomMember(room.ID, req.CoworkerID)
	if err != nil {
		return nil, err
	}

	_, _ = m.abortMemberInternal(ctx, room.ID, member.CoworkerID, false)
	if m.rt != nil && member.SessionID != "" && member.SessionAgentType != "" {
		m.rt.CloseSession(ctx, member.SessionAgentType, member.SessionID)
	}
	mk := memberKey{roomID: room.ID, coworkerID: member.CoworkerID}
	m.mu.Lock()
	if st, ok := m.members[mk]; ok {
		delete(m.sessionIndex, st.sessionKey)
		delete(m.members, mk)
	}
	m.mu.Unlock()

	m.releaseEphemeralImagesForMember(room.ID, member.CoworkerID)

	if err := m.store.RemoveWorkroomMember(room.ID, member.CoworkerID); err != nil {
		return nil, err
	}
	if room.LeadCoworkerID == member.CoworkerID {
		empty := ""
		_, _ = m.store.UpdateWorkroom(room.ID, WorkroomPatch{LeadCoworkerID: &empty})
	}

	updated, err := m.store.GetWorkroom(room.ID)
	if err != nil {
		return nil, err
	}
	m.emitWorkroomUpdated(updated)
	return &protocol.RemoveWorkroomMemberResponse{
		OK:       true,
		Workroom: updated,
	}, nil
}

func (m *Manager) SetWorkroomLead(_ context.Context, req protocol.SetWorkroomLeadRequest) (*protocol.SetWorkroomLeadResponse, error) {
	room, err := m.store.GetWorkroom(req.RoomID)
	if err != nil {
		return nil, err
	}
	if room.Status == WorkroomStatusArchived {
		return nil, fmt.Errorf("%w: workroom %q is archived", ErrConflict, req.RoomID)
	}

	leadID := strings.TrimSpace(req.LeadCoworkerID)
	if leadID != "" {
		if _, err := m.store.GetWorkroomMember(room.ID, leadID); err != nil {
			return nil, fmt.Errorf("%w: coworker %q is not a member of workroom %q", ErrNotFound, leadID, room.ID)
		}
	}

	updated, err := m.store.UpdateWorkroom(room.ID, WorkroomPatch{LeadCoworkerID: &leadID})
	if err != nil {
		return nil, err
	}
	m.emitWorkroomUpdated(updated)
	return &protocol.SetWorkroomLeadResponse{
		OK:       true,
		Workroom: updated,
	}, nil
}

func (m *Manager) RefreshWorkroomMember(ctx context.Context, req protocol.RefreshWorkroomMemberRequest) (*protocol.RefreshWorkroomMemberResponse, error) {
	summary := strings.TrimSpace(req.HandoffSummary)
	if summary == "" {
		summary = "Owner requested manual context refresh."
	}
	if err := m.RequestRefresh(ctx, req.RoomID, req.CoworkerID, summary, ""); err != nil {
		return nil, err
	}
	member, err := m.store.GetWorkroomMember(req.RoomID, req.CoworkerID)
	if err != nil {
		return nil, err
	}
	return &protocol.RefreshWorkroomMemberResponse{
		OK:     true,
		Member: member,
	}, nil
}

func (m *Manager) AbortWorkroomMember(ctx context.Context, req protocol.AbortWorkroomMemberRequest) (*protocol.AbortWorkroomMemberResponse, error) {
	member, err := m.AbortMember(ctx, req.RoomID, req.CoworkerID)
	if err != nil {
		return nil, err
	}
	return &protocol.AbortWorkroomMemberResponse{
		OK:     true,
		Member: member,
	}, nil
}

// ResolveAllowedWorkroomRoot reports whether resolvedPath (already symlink-resolved)
// lies within an existing managed Workroom worktree (<globalDir>/workroom-worktrees/<roomID>/<mountID>)
// or Workroom scratch directory (<globalDir>/workrooms/<roomID>/scratch), returning
// that workroom root directory for read-only file browsing.
func (m *Manager) ResolveAllowedWorkroomRoot(resolvedPath string) (string, bool) {
	if m == nil || m.store == nil || strings.TrimSpace(resolvedPath) == "" {
		return "", false
	}
	cleanTarget := filepath.Clean(resolvedPath)

	globalResolved := m.globalDir
	if eval, err := filepath.EvalSymlinks(m.globalDir); err == nil {
		globalResolved = filepath.Clean(eval)
	}

	// 1. Check <globalDir>/workroom-worktrees/<roomID>/<mountID>
	wtRoot := filepath.Join(globalResolved, workroomWorktreesDirName)
	if isPathWithin(wtRoot, cleanTarget) && cleanTarget != wtRoot {
		rel, err := filepath.Rel(wtRoot, cleanTarget)
		if err == nil {
			parts := strings.Split(filepath.ToSlash(rel), "/")
			if len(parts) >= 2 && ValidateRoomID(parts[0]) == nil && ValidateMountID(parts[1]) == nil {
				roomID := parts[0]
				mountID := parts[1]
				if _, err := m.store.GetWorkroom(roomID); err == nil {
					mountRoot := filepath.Join(wtRoot, roomID, mountID)
					if info, statErr := os.Stat(mountRoot); statErr == nil && info.IsDir() {
						return mountRoot, true
					}
				}
			}
		}
	}

	// 2. Check <globalDir>/workrooms/<roomID>/scratch
	roomsRoot := filepath.Join(globalResolved, "workrooms")
	if isPathWithin(roomsRoot, cleanTarget) && cleanTarget != roomsRoot {
		rel, err := filepath.Rel(roomsRoot, cleanTarget)
		if err == nil {
			parts := strings.Split(filepath.ToSlash(rel), "/")
			if len(parts) >= 2 && parts[1] == "scratch" && ValidateRoomID(parts[0]) == nil {
				roomID := parts[0]
				if _, err := m.store.GetWorkroom(roomID); err == nil {
					scratchRoot := filepath.Join(roomsRoot, roomID, "scratch")
					if info, statErr := os.Stat(scratchRoot); statErr == nil && info.IsDir() {
						return scratchRoot, true
					}
				}
			}
		}
	}

	return "", false
}
