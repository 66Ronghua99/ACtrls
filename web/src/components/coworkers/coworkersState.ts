import type {
  SessionSummary,
  WorkroomMember,
  WorkroomMemberSession,
  WorkroomMemberStatusEvent,
  WorkroomMessage,
  WorkroomSummary,
  WorkroomWorkspaceMount,
} from "@hydra/protocol";

export type CoworkersSubView = "workrooms" | "roster";
export type WorkroomCenterPerspective = "feed" | "member";

export function resolveEffectiveWorkspacePath(mount?: WorkroomWorkspaceMount | null): string {
  if (!mount) return "";
  return mount.git_worktree?.worktree_path || mount.path || "";
}

export function getWorkroomPrimaryWorkspace(
  room?: WorkroomSummary | null
): WorkroomWorkspaceMount | null {
  if (!room || room.workspaces.length === 0) return null;
  return room.workspaces.find((w) => w.is_primary) ?? room.workspaces[0] ?? null;
}

export function buildMemberSessionSummary(opts: {
  machineId: string;
  workroom: WorkroomSummary;
  member: WorkroomMember;
  historicalSession?: WorkroomMemberSession | null;
}): SessionSummary | null {
  const { machineId, workroom, member, historicalSession } = opts;
  const sessionId = historicalSession?.session_id || member.session_id;
  const agentType = historicalSession?.session_agent_type || member.session_agent_type || "agy";
  if (!sessionId) return null;

  const primaryWs = getWorkroomPrimaryWorkspace(workroom);
  const projectPath = resolveEffectiveWorkspacePath(primaryWs);
  const projectName = primaryWs?.label || workroom.title || "Workroom";

  return {
    machine_id: machineId,
    agent_type: agentType,
    project_id: projectPath || `workroom:${workroom.id}`,
    project_name: projectName,
    project_path: projectPath,
    is_git_repo: Boolean(primaryWs?.git_worktree?.enabled),
    session_id: sessionId,
    title: `${member.display_name || member.coworker_id} · ${workroom.title}`,
    status: historicalSession ? "idle" : member.status,
    control_mode: "native",
    is_automated: true,
    is_bot: true,
    last_error: historicalSession ? undefined : member.last_error,
    last_content_seq: 0,
    last_read_seq: 0,
    has_unread: false,
    watched: false,
    last_completed_at: historicalSession?.ended_at || member.last_active_at || workroom.updated_at,
  };
}

export function mergeWorkroomInList(
  prev: ReadonlyArray<WorkroomSummary>,
  updated: WorkroomSummary
): WorkroomSummary[] {
  const idx = prev.findIndex((r) => r.id === updated.id);
  if (idx < 0) {
    return [updated, ...prev];
  }
  const next = [...prev];
  next[idx] = updated;
  return next;
}

export function applyMemberStatusToWorkroom(
  room: WorkroomSummary,
  ev: WorkroomMemberStatusEvent
): WorkroomSummary {
  if (room.id !== ev.room_id) return room;
  let changed = false;
  const nextMembers = room.members.map((m) => {
    if (m.coworker_id !== ev.coworker_id) return m;
    changed = true;
    return {
      ...m,
      status: ev.status,
      session_agent_type: ev.session_agent_type ?? m.session_agent_type,
      session_id: ev.session_id ?? m.session_id,
      last_error: ev.last_error !== undefined ? ev.last_error : m.last_error,
      last_active_at: ev.last_active_at ?? m.last_active_at,
    };
  });
  return changed ? { ...room, members: nextMembers } : room;
}

export function appendUniqueWorkroomMessage(
  prev: ReadonlyArray<WorkroomMessage>,
  msg: WorkroomMessage
): WorkroomMessage[] {
  if (prev.some((m) => m.id === msg.id)) {
    return [...prev];
  }
  return [...prev, msg].sort((a, b) => a.id - b.id);
}

export interface HistoricalMemberSessionOption {
  session: WorkroomMemberSession;
  /** 1-based chronological session number (Session #1 = oldest). */
  sessionNumber: number;
}

/**
 * Extracts pre-refresh historical sessions for a workroom member.
 * Backend `ListMemberSessions` returns all sessions ordered `started_at ASC`
 * (oldest first), including the active live session (`session_id === member.session_id`).
 * Excludes the active live session, assigns 1-based chronological numbers, and
 * returns options newest-first for the dropdown.
 */
export function getHistoricalMemberSessions(
  member?: Pick<WorkroomMember, "session_id" | "sessions"> | null
): HistoricalMemberSessionOption[] {
  const all = member?.sessions;
  if (!all || all.length === 0) return [];
  const activeSessionId = member.session_id;
  const historicalAsc = all.filter((s) => !activeSessionId || s.session_id !== activeSessionId);
  return historicalAsc
    .map((session, idx) => ({
      session,
      sessionNumber: idx + 1,
    }))
    .reverse();
}

export function markRoomMessageSeen(
  seenByRoom: Map<string, Set<number>>,
  roomId: string,
  messageId: number
): boolean {
  let seen = seenByRoom.get(roomId);
  if (!seen) {
    seen = new Set<number>();
    seenByRoom.set(roomId, seen);
  }
  if (seen.has(messageId)) {
    return false;
  }
  seen.add(messageId);
  return true;
}

export function applyWorkroomMessageToList(
  rooms: ReadonlyArray<WorkroomSummary>,
  roomId: string,
  message: Pick<WorkroomMessage, "created_at">,
  isNewMessage: boolean
): WorkroomSummary[] {
  return rooms.map((r) => {
    if (r.id !== roomId) return r;
    return {
      ...r,
      message_count: isNewMessage ? r.message_count + 1 : r.message_count,
      updated_at: Math.max(r.updated_at, message.created_at),
    };
  });
}
