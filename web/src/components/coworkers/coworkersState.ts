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

/**
 * Monotonically merges a WorkroomSummary returned in an HTTP PostWorkroomMessageResponse
 * onto existing live client state. Because `deliverTurn` runs asynchronously and pushes
 * WebSocket events (`workroom.member_status`, `workroom.updated`, `workroom.message`)
 * that can arrive before the HTTP RPC response, this prevents an older HTTP snapshot
 * from regressing any member whose watermark (`last_read_msg_id`) already advanced,
 * or regressing room message_count / needs_owner_attention when newer events arrived.
 */
export function mergePostMessageWorkroomSnapshot(
  prev: WorkroomSummary | null | undefined,
  incoming: WorkroomSummary
): WorkroomSummary {
  if (!prev || prev.id !== incoming.id) {
    return incoming;
  }
  const prevById = new Map(prev.members.map((m) => [m.coworker_id, m]));
  let anyMemberAdvanced = false;
  const mergedMembers = incoming.members.map((inc) => {
    const cur = prevById.get(inc.coworker_id);
    if (!cur) return inc;
    if (cur.last_read_msg_id > inc.last_read_msg_id) {
      anyMemberAdvanced = true;
      return cur;
    }
    if (
      cur.last_read_msg_id === inc.last_read_msg_id &&
      cur.status === "waiting_input" &&
      inc.status === "running"
    ) {
      anyMemberAdvanced = true;
      return cur;
    }
    return {
      ...inc,
      sessions: inc.sessions ?? cur.sessions,
    };
  });
  const hasNewerRoomState =
    anyMemberAdvanced ||
    prev.message_count > incoming.message_count ||
    prev.updated_at > incoming.updated_at;
  return {
    ...incoming,
    members: mergedMembers,
    message_count: Math.max(prev.message_count, incoming.message_count),
    updated_at: Math.max(prev.updated_at, incoming.updated_at),
    needs_owner_attention: hasNewerRoomState
      ? prev.needs_owner_attention || incoming.needs_owner_attention
      : incoming.needs_owner_attention,
  };
}

export function applyMemberStatusToWorkroom(
  room: WorkroomSummary,
  ev: WorkroomMemberStatusEvent
): WorkroomSummary {
  if (room.id !== ev.room_id || !ev.member?.coworker_id) return room;
  let changed = false;
  const nextMembers = room.members.map((m) => {
    if (m.coworker_id !== ev.member.coworker_id) return m;
    changed = true;
    return {
      ...m,
      ...ev.member,
      unread_count: ev.member.unread_count ?? 0,
      sessions: ev.member.sessions ?? m.sessions,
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
