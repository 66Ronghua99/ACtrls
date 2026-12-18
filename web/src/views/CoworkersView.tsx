import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  AlertTriangle,
  Archive,
  ArrowLeft,
  History,
  Info,
  Loader2,
  Menu,
  MessageSquare,
  Pause,
  Play,
  Plus,
  RefreshCw,
  Send,
  Settings2,
  ShieldAlert,
  SlidersHorizontal,
  Square,
  Star,
  UserPlus,
  Users,
  WifiOff,
  X,
} from "lucide-react";
import {
  ActionAbortWorkroomMember,
  ActionArchiveWorkroom,
  ActionPauseWorkroom,
  ActionPostWorkroomMessage,
  ActionRefreshWorkroomMember,
  ActionResumeWorkroom,
  ActionUpdateWorkroom,
  EventCoworkerRosterUpdated,
  EventWorkroomMemberStatus,
  EventWorkroomMessage,
  EventWorkroomUpdated,
  type CoworkerDetail,
  type CoworkerRosterUpdatedEvent,
  type CoworkerSummary,
  type CoworkerTemplate,
  type HydraClient,
  type MachineInfo,
  type ParsedFileLink,
  type PostWorkroomMessageRequest,
  type PostWorkroomMessageResponse,
  type SessionSummary,
  type UpdateWorkroomRequest,
  type UpdateWorkroomResponse,
  type VaultKeyManager,
  type WorkroomActionResponse,
  type WorkroomMember,
  type WorkroomMemberSession,
  type WorkroomMemberStatusEvent,
  type WorkroomMessage,
  type WorkroomMessageEvent,
  type WorkroomSummary,
  type WorkroomUpdatedEvent,
  type WorkroomWorkspaceMount,
} from "@hydra/protocol";
import { CoworkerProfileDrawer } from "../components/coworkers/CoworkerProfileDrawer.js";
import { NewWorkroomModal } from "../components/coworkers/NewWorkroomModal.js";
import { RecruitCoworkerModal } from "../components/coworkers/RecruitCoworkerModal.js";
import { RoomFeedPanel } from "../components/coworkers/RoomFeedPanel.js";
import { TeamRosterPanel } from "../components/coworkers/TeamRosterPanel.js";
import { WorkroomRightRail } from "../components/coworkers/WorkroomRightRail.js";
import {
  coworkerCompositeKey,
  dispatchSignedCoworkerAction,
  formatRelativeTime,
  getCoworkerColorToken,
  getCoworkerInitials,
  groupWorkroomsByAttention,
  workroomMemberStatusDotClass,
  workroomStatusBadgeClass,
} from "../components/coworkers/coworkerUtils.js";
import { FileViewerModal } from "../components/FileViewerModal.js";
import { GitDiffModal } from "../components/GitDiffModal.js";
import { countNeedsBossWorkrooms } from "../hooks/useCoworkerNotifications.js";
import { SessionChatView } from "./SessionChatView.js";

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

export interface CoworkersViewProps {
  client: HydraClient;
  vault: VaultKeyManager;
  machines: MachineInfo[];
  selectedMachineId: string | null;
  onRequestUnlock: () => void;
  onNeedsBossCountChange?: (
    machineId: string,
    count: number,
    rooms?: ReadonlyArray<WorkroomSummary>
  ) => void;
  onBrowseWorkspace?: (opts: {
    machineId: string;
    mount: WorkroomWorkspaceMount;
    effectivePath: string;
  }) => void;
  onOpenWorkspaceDiff?: (opts: {
    machineId: string;
    mount: WorkroomWorkspaceMount;
    effectivePath: string;
  }) => void;
  onOpenFileLink?: (opts: {
    machineId: string;
    projectPath: string;
    projectName: string;
    link: ParsedFileLink;
  }) => void;
  syncGeneration?: number;
  mobileBottomPad?: boolean;
  // Optional initial state props for deterministic SSR / unit tests
  initialSubView?: CoworkersSubView;
  initialWorkrooms?: WorkroomSummary[];
  initialCoworkers?: CoworkerSummary[];
  initialSelectedWorkroomId?: string | null;
  initialMessages?: WorkroomMessage[];
  initialPerspective?: WorkroomCenterPerspective;
  initialInspectedMemberId?: string | null;
}

export function CoworkersView({
  client,
  vault,
  machines,
  selectedMachineId,
  onRequestUnlock,
  onNeedsBossCountChange,
  onBrowseWorkspace,
  onOpenWorkspaceDiff,
  onOpenFileLink,
  syncGeneration = 0,
  mobileBottomPad = false,
  initialSubView = "workrooms",
  initialWorkrooms,
  initialCoworkers,
  initialSelectedWorkroomId,
  initialMessages,
  initialPerspective = "feed",
  initialInspectedMemberId = null,
}: CoworkersViewProps) {
  const activeMachine = useMemo(() => {
    if (machines.length === 0) return null;
    if (selectedMachineId) {
      const found = machines.find((m) => m.machine_id === selectedMachineId);
      if (found) return found;
    }
    return machines.find((m) => m.online) ?? machines[0] ?? null;
  }, [machines, selectedMachineId]);

  const activeMachineId = activeMachine?.machine_id ?? "";
  const isOnline = Boolean(activeMachine?.online);
  const isReadOnly = activeMachine?.mode === "readonly";
  const writesDisabled = !isOnline || isReadOnly;

  const [subView, setSubView] = useState<CoworkersSubView>(initialSubView);
  const [workrooms, setWorkrooms] = useState<WorkroomSummary[]>(initialWorkrooms ?? []);
  const [coworkers, setCoworkers] = useState<CoworkerSummary[]>(initialCoworkers ?? []);
  const [templates, setTemplates] = useState<CoworkerTemplate[]>([]);
  const [loading, setLoading] = useState(
    initialWorkrooms === undefined && initialCoworkers === undefined
  );
  const [error, setError] = useState("");

  const [selectedWorkroomId, setSelectedWorkroomId] = useState<string | null>(
    () => initialSelectedWorkroomId ?? initialWorkrooms?.[0]?.id ?? null
  );
  const [selectedWorkroomDetail, setSelectedWorkroomDetail] = useState<WorkroomSummary | null>(
    () => {
      const targetId = initialSelectedWorkroomId ?? initialWorkrooms?.[0]?.id;
      return initialWorkrooms?.find((r) => r.id === targetId) ?? null;
    }
  );
  const [messages, setMessages] = useState<WorkroomMessage[]>(initialMessages ?? []);
  const [hasMoreMessages, setHasMoreMessages] = useState(false);
  const [loadingRoom, setLoadingRoom] = useState(false);
  const [loadingMoreMessages, setLoadingMoreMessages] = useState(false);

  const [perspective, setPerspective] = useState<WorkroomCenterPerspective>(initialPerspective);
  const [inspectedMemberId, setInspectedMemberId] = useState<string | null>(
    initialInspectedMemberId
  );
  const [selectedHistorySessionId, setSelectedHistorySessionId] = useState<string>("live");

  const [selectedRosterKey, setSelectedRosterKey] = useState<string | null>(null);
  const [showNewWorkroomModal, setShowNewWorkroomModal] = useState(false);
  const [newWorkroomInitialMemberIds, setNewWorkroomInitialMemberIds] = useState<string[]>([]);
  const [showRecruitModal, setShowRecruitModal] = useState(false);

  // Mobile responsive drawers
  const [mobileLeftOpen, setMobileLeftOpen] = useState(false);
  const [mobileRightOpen, setMobileRightOpen] = useState(false);

  // Inline room action state & settings editor
  const [roomActionBusy, setRoomActionBusy] = useState<string | null>(null);
  const [roomActionErr, setRoomActionErr] = useState("");
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [settingsTitle, setSettingsTitle] = useState("");
  const [settingsGoal, setSettingsGoal] = useState("");
  const [settingsMaxTurns, setSettingsMaxTurns] = useState("20");
  const [settingsSoftTurns, setSettingsSoftTurns] = useState("10");
  const [savingSettings, setSavingSettings] = useState(false);

  // Fallback quick-message composer when a member has not started a session yet
  const [memberWakeDraft, setMemberWakeDraft] = useState("");
  const [memberWakeSending, setMemberWakeSending] = useState(false);

  // Mobile / standalone FileViewer & GitDiff modals
  const [inlineFileModal, setInlineFileModal] = useState<{
    projectPath: string;
    filePath?: string;
    highlightStart?: number;
    highlightEnd?: number;
  } | null>(null);
  const [inlineDiffModal, setInlineDiffModal] = useState<{
    projectPath: string;
  } | null>(null);

  const onNeedsBossCountChangeRef = useRef(onNeedsBossCountChange);
  onNeedsBossCountChangeRef.current = onNeedsBossCountChange;
  const selectedWorkroomIdRef = useRef(selectedWorkroomId);
  selectedWorkroomIdRef.current = selectedWorkroomId;
  const unmountedRef = useRef(false);
  const loadAllSeqRef = useRef(0);
  const loadRoomSeqRef = useRef(0);
  const loadMoreSeqRef = useRef(0);
  const workroomsInitializedForMachineRef = useRef<string | null>(
    initialWorkrooms !== undefined ? activeMachineId : null
  );
  const seenMessageIdsByRoomRef = useRef<Map<string, Set<number>>>(
    (() => {
      const map = new Map<string, Set<number>>();
      if (initialMessages) {
        for (const msg of initialMessages) {
          markRoomMessageSeen(map, msg.room_id, msg.id);
        }
      }
      return map;
    })()
  );

  useEffect(() => {
    unmountedRef.current = false;
    return () => {
      unmountedRef.current = true;
    };
  }, []);

  const recordSeenMessages = useCallback(
    (roomId: string, list: ReadonlyArray<Pick<WorkroomMessage, "id">>) => {
      for (const msg of list) {
        markRoomMessageSeen(seenMessageIdsByRoomRef.current, roomId, msg.id);
      }
    },
    []
  );

  const groupedWorkrooms = useMemo(() => groupWorkroomsByAttention(workrooms), [workrooms]);
  const needsBossCount = useMemo(() => countNeedsBossWorkrooms(workrooms), [workrooms]);
  const untrustedCoworkerCount = useMemo(
    () => coworkers.filter((c) => c.trust_status !== "trusted").length,
    [coworkers]
  );

  const selectedWorkroom = useMemo(() => {
    if (!selectedWorkroomId) return null;
    if (selectedWorkroomDetail && selectedWorkroomDetail.id === selectedWorkroomId) {
      return selectedWorkroomDetail;
    }
    return workrooms.find((r) => r.id === selectedWorkroomId) ?? null;
  }, [selectedWorkroomId, selectedWorkroomDetail, workrooms]);

  const inspectedMember = useMemo(() => {
    if (!selectedWorkroom) return null;
    if (inspectedMemberId) {
      const found = selectedWorkroom.members.find((m) => m.coworker_id === inspectedMemberId);
      if (found) return found;
    }
    return selectedWorkroom.members[0] ?? null;
  }, [selectedWorkroom, inspectedMemberId]);

  const historicalMemberSessions = useMemo(
    () => getHistoricalMemberSessions(inspectedMember),
    [inspectedMember]
  );

  const selectedHistoricalSession = useMemo(() => {
    if (!inspectedMember || selectedHistorySessionId === "live") return null;
    return (
      historicalMemberSessions.find((item) => item.session.session_id === selectedHistorySessionId)
        ?.session ?? null
    );
  }, [inspectedMember, historicalMemberSessions, selectedHistorySessionId]);

  const memberSessionSummary = useMemo(() => {
    if (!activeMachineId || !selectedWorkroom || !inspectedMember) return null;
    return buildMemberSessionSummary({
      machineId: activeMachineId,
      workroom: selectedWorkroom,
      member: inspectedMember,
      historicalSession: selectedHistoricalSession,
    });
  }, [activeMachineId, selectedWorkroom, inspectedMember, selectedHistoricalSession]);

  const selectedRosterCoworker = useMemo(() => {
    if (!selectedRosterKey) return null;
    return coworkers.find((c) => coworkerCompositeKey(c) === selectedRosterKey) ?? null;
  }, [coworkers, selectedRosterKey]);

  // Notify parent of Needs Boss count outside state updaters (React 19 / StrictMode safe)
  useEffect(() => {
    if (!activeMachineId) return;
    if (workroomsInitializedForMachineRef.current !== activeMachineId) return;
    onNeedsBossCountChangeRef.current?.(
      activeMachineId,
      countNeedsBossWorkrooms(workrooms),
      workrooms
    );
  }, [activeMachineId, workrooms]);

  const loadAll = useCallback(async () => {
    const seq = ++loadAllSeqRef.current;
    if (!activeMachineId || !isOnline) {
      setLoading(false);
      return;
    }
    setLoading(true);
    setError("");
    try {
      const [roomsResp, rosterResp] = await Promise.all([
        client.listWorkrooms(activeMachineId, { include_archived: true }),
        client.listCoworkers(activeMachineId, { include_templates: true }),
      ]);
      if (unmountedRef.current || loadAllSeqRef.current !== seq) return;
      if (roomsResp.error) {
        setError(roomsResp.error.message);
      } else if (roomsResp.payload) {
        const nextRooms = roomsResp.payload.workrooms ?? [];
        workroomsInitializedForMachineRef.current = activeMachineId;
        setWorkrooms(nextRooms);
        setSelectedWorkroomId((prev) => {
          if (prev && nextRooms.some((r) => r.id === prev)) return prev;
          const ordered = groupWorkroomsByAttention(nextRooms);
          return (
            ordered.needsBoss[0]?.id ??
            ordered.active[0]?.id ??
            ordered.pausedArchived[0]?.id ??
            null
          );
        });
      }
      if (!rosterResp.error && rosterResp.payload) {
        setCoworkers(rosterResp.payload.coworkers ?? []);
        if (rosterResp.payload.templates) {
          setTemplates(rosterResp.payload.templates);
        }
      }
    } catch (e: unknown) {
      if (unmountedRef.current || loadAllSeqRef.current !== seq) return;
      setError(e instanceof Error ? e.message : "Failed to load coworkers");
    } finally {
      if (!unmountedRef.current && loadAllSeqRef.current === seq) {
        setLoading(false);
      }
    }
  }, [client, activeMachineId, isOnline]);

  const loadWorkroomDetail = useCallback(
    async (roomId: string) => {
      const seq = ++loadRoomSeqRef.current;
      loadMoreSeqRef.current += 1;
      setLoadingMoreMessages(false);
      if (!activeMachineId || !isOnline || !roomId) {
        setLoadingRoom(false);
        return;
      }
      setLoadingRoom(true);
      setRoomActionErr("");
      try {
        const resp = await client.getWorkroom(activeMachineId, { room_id: roomId, limit: 80 });
        if (
          unmountedRef.current ||
          loadRoomSeqRef.current !== seq ||
          selectedWorkroomIdRef.current !== roomId
        ) {
          return;
        }
        if (resp.error) {
          setRoomActionErr(resp.error.message);
        } else if (resp.payload) {
          const loadedMsgs = resp.payload.messages ?? [];
          recordSeenMessages(roomId, loadedMsgs);
          workroomsInitializedForMachineRef.current = activeMachineId;
          setSelectedWorkroomDetail(resp.payload.workroom);
          setMessages(loadedMsgs);
          setHasMoreMessages(Boolean(resp.payload.has_more));
          setWorkrooms((prev) => mergeWorkroomInList(prev, resp.payload!.workroom));
        }
      } catch (e: unknown) {
        if (
          unmountedRef.current ||
          loadRoomSeqRef.current !== seq ||
          selectedWorkroomIdRef.current !== roomId
        ) {
          return;
        }
        setRoomActionErr(e instanceof Error ? e.message : "Failed to load workroom");
      } finally {
        if (
          !unmountedRef.current &&
          loadRoomSeqRef.current === seq &&
          selectedWorkroomIdRef.current === roomId
        ) {
          setLoadingRoom(false);
        }
      }
    },
    [client, activeMachineId, isOnline, recordSeenMessages]
  );

  const handleLoadMoreMessages = useCallback(async () => {
    const roomId = selectedWorkroomId;
    if (!activeMachineId || !roomId || loadingMoreMessages || messages.length === 0) {
      return;
    }
    const oldestId = messages[0]?.id;
    if (!oldestId) return;
    const seq = ++loadMoreSeqRef.current;
    setLoadingMoreMessages(true);
    try {
      const resp = await client.getWorkroom(activeMachineId, {
        room_id: roomId,
        before_msg_id: oldestId,
        limit: 80,
      });
      if (
        unmountedRef.current ||
        loadMoreSeqRef.current !== seq ||
        selectedWorkroomIdRef.current !== roomId
      ) {
        return;
      }
      if (!resp.error && resp.payload) {
        const older = resp.payload.messages ?? [];
        recordSeenMessages(roomId, older);
        setMessages((prev) => {
          const seen = new Set(prev.map((m) => m.id));
          const merged = [...older.filter((m) => !seen.has(m.id)), ...prev];
          return merged.sort((a, b) => a.id - b.id);
        });
        setHasMoreMessages(Boolean(resp.payload.has_more));
      }
    } finally {
      if (
        !unmountedRef.current &&
        loadMoreSeqRef.current === seq &&
        selectedWorkroomIdRef.current === roomId
      ) {
        setLoadingMoreMessages(false);
      }
    }
  }, [client, activeMachineId, selectedWorkroomId, loadingMoreMessages, messages, recordSeenMessages]);

  // Initial load on machine change / reconnect
  useEffect(() => {
    if (initialWorkrooms !== undefined || initialCoworkers !== undefined) {
      return;
    }
    void loadAll();
  }, [loadAll, syncGeneration, initialWorkrooms, initialCoworkers]);

  // Load selected workroom messages & member detail
  useEffect(() => {
    if (!selectedWorkroomId) {
      setSelectedWorkroomDetail(null);
      setMessages([]);
      setHasMoreMessages(false);
      return;
    }
    if (initialMessages !== undefined && selectedWorkroomId === initialSelectedWorkroomId) {
      return;
    }
    void loadWorkroomDetail(selectedWorkroomId);
  }, [selectedWorkroomId, loadWorkroomDetail, initialMessages, initialSelectedWorkroomId]);

  // Reset history selector when switching inspected member or room
  useEffect(() => {
    setSelectedHistorySessionId("live");
    setMemberWakeDraft("");
  }, [selectedWorkroomId, inspectedMemberId]);

  // Real-time WebSocket subscriptions
  useEffect(() => {
    if (!activeMachineId) return;
    return client.subscribeEvent((frame) => {
      if (frame.type !== "event") return;
      const frameMachineId =
        (frame.payload as { machine_id?: string } | undefined)?.machine_id || frame.machine_id;
      if (frameMachineId && frameMachineId !== activeMachineId) return;

      if (frame.action === EventCoworkerRosterUpdated) {
        const payload = frame.payload as CoworkerRosterUpdatedEvent | undefined;
        if (payload?.coworkers) {
          setCoworkers(payload.coworkers);
        }
        return;
      }

      if (frame.action === EventWorkroomUpdated) {
        const payload = frame.payload as WorkroomUpdatedEvent | undefined;
        if (!payload?.workroom) return;
        const updatedRoom = payload.workroom;
        workroomsInitializedForMachineRef.current = activeMachineId;
        setWorkrooms((prev) => mergeWorkroomInList(prev, updatedRoom));
        if (selectedWorkroomIdRef.current === updatedRoom.id) {
          setSelectedWorkroomDetail(updatedRoom);
        }
        return;
      }

      if (frame.action === EventWorkroomMessage) {
        const payload = frame.payload as WorkroomMessageEvent | undefined;
        if (!payload?.message || !payload.room_id) return;
        const isNewMessage = markRoomMessageSeen(
          seenMessageIdsByRoomRef.current,
          payload.room_id,
          payload.message.id
        );
        if (selectedWorkroomIdRef.current === payload.room_id) {
          setMessages((prev) => appendUniqueWorkroomMessage(prev, payload.message));
        }
        setWorkrooms((prev) =>
          applyWorkroomMessageToList(prev, payload.room_id, payload.message, isNewMessage)
        );
        return;
      }

      if (frame.action === EventWorkroomMemberStatus) {
        const payload = frame.payload as WorkroomMemberStatusEvent | undefined;
        if (!payload?.room_id || !payload.coworker_id) return;
        setWorkrooms((prev) => prev.map((r) => applyMemberStatusToWorkroom(r, payload)));
        setSelectedWorkroomDetail((prev) =>
          prev ? applyMemberStatusToWorkroom(prev, payload) : prev
        );
      }
    });
  }, [client, activeMachineId]);

  const handleWorkroomUpdated = useCallback(
    (updated: WorkroomSummary) => {
      workroomsInitializedForMachineRef.current = activeMachineId;
      setWorkrooms((prev) => mergeWorkroomInList(prev, updated));
      if (selectedWorkroomIdRef.current === updated.id) {
        setSelectedWorkroomDetail(updated);
      }
    },
    [activeMachineId]
  );

  const handleMessagePosted = useCallback(
    (resp: PostWorkroomMessageResponse) => {
      if (resp.message) {
        markRoomMessageSeen(
          seenMessageIdsByRoomRef.current,
          resp.message.room_id,
          resp.message.id
        );
        if (selectedWorkroomIdRef.current === resp.message.room_id) {
          setMessages((prev) => appendUniqueWorkroomMessage(prev, resp.message));
        }
      }
      if (resp.workroom) {
        handleWorkroomUpdated(resp.workroom);
      }
    },
    [handleWorkroomUpdated]
  );

  const handleSelectWorkroom = useCallback((roomId: string) => {
    if (roomId !== selectedWorkroomIdRef.current) {
      loadRoomSeqRef.current += 1;
      loadMoreSeqRef.current += 1;
      setSelectedWorkroomDetail(null);
      setMessages([]);
      setHasMoreMessages(false);
      setLoadingMoreMessages(false);
      setRoomActionErr("");
    }
    setSelectedWorkroomId(roomId);
    setPerspective("feed");
    setInspectedMemberId(null);
    setSettingsOpen(false);
    setMobileLeftOpen(false);
  }, []);

  const handleInspectMember = useCallback((member: WorkroomMember) => {
    setInspectedMemberId(member.coworker_id);
    setPerspective("member");
    setSelectedHistorySessionId("live");
    setMobileRightOpen(false);
  }, []);

  const runRoomLifecycleAction = async (
    key: string,
    action: string,
    payload: unknown
  ): Promise<boolean> => {
    if (!activeMachineId) return false;
    setRoomActionBusy(key);
    setRoomActionErr("");
    const res = await dispatchSignedCoworkerAction<WorkroomActionResponse>({
      client,
      vault,
      machineId: activeMachineId,
      action,
      payload,
      onRequestUnlock,
    });
    setRoomActionBusy(null);
    if (res.locked) return false;
    if (!res.ok) {
      setRoomActionErr(res.error ?? `Action ${action} failed`);
      return false;
    }
    if (res.payload?.workroom) {
      handleWorkroomUpdated(res.payload.workroom);
    }
    return true;
  };

  const openRoomSettings = () => {
    if (!selectedWorkroom) return;
    setSettingsTitle(selectedWorkroom.title);
    setSettingsGoal(selectedWorkroom.goal ?? "");
    setSettingsMaxTurns(String(selectedWorkroom.max_autonomous_turns || 20));
    setSettingsSoftTurns(String(selectedWorkroom.soft_escalate_turns || 10));
    setSettingsOpen(true);
  };

  const handleSaveRoomSettings = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!selectedWorkroom || !activeMachineId) return;
    setSavingSettings(true);
    setRoomActionErr("");
    const payload: UpdateWorkroomRequest = {
      room_id: selectedWorkroom.id,
      title: settingsTitle.trim() || selectedWorkroom.title,
      goal: settingsGoal.trim(),
      max_autonomous_turns: Math.max(1, parseInt(settingsMaxTurns, 10) || 20),
      soft_escalate_turns: Math.max(1, parseInt(settingsSoftTurns, 10) || 10),
    };
    const res = await dispatchSignedCoworkerAction<UpdateWorkroomResponse>({
      client,
      vault,
      machineId: activeMachineId,
      action: ActionUpdateWorkroom,
      payload,
      onRequestUnlock,
    });
    setSavingSettings(false);
    if (res.locked) return;
    if (!res.ok) {
      setRoomActionErr(res.error ?? "Failed to update workroom settings");
      return;
    }
    if (res.payload?.workroom) {
      handleWorkroomUpdated(res.payload.workroom);
    }
    setSettingsOpen(false);
  };

  const handleSendToInspectedMember = useCallback(
    async (text: string): Promise<{ ok: boolean; error?: string; locked?: boolean }> => {
      if (!activeMachineId || !selectedWorkroom || !inspectedMember) {
        return { ok: false, error: "No member selected" };
      }
      const payload: PostWorkroomMessageRequest = {
        room_id: selectedWorkroom.id,
        recipients: [inspectedMember.coworker_id],
        body_md: text,
      };
      const res = await dispatchSignedCoworkerAction<PostWorkroomMessageResponse>({
        client,
        vault,
        machineId: activeMachineId,
        action: ActionPostWorkroomMessage,
        payload,
        onRequestUnlock,
      });
      if (res.ok && res.payload) {
        handleMessagePosted(res.payload);
      }
      return { ok: res.ok, error: res.error, locked: res.locked };
    },
    [activeMachineId, selectedWorkroom, inspectedMember, client, vault, onRequestUnlock, handleMessagePosted]
  );

  const handleBrowseWorkspaceMount = useCallback(
    (mount: WorkroomWorkspaceMount) => {
      if (!activeMachineId) return;
      const effectivePath = resolveEffectiveWorkspacePath(mount);
      if (!effectivePath) return;
      if (onBrowseWorkspace) {
        onBrowseWorkspace({ machineId: activeMachineId, mount, effectivePath });
      } else {
        setInlineFileModal({ projectPath: effectivePath });
      }
    },
    [activeMachineId, onBrowseWorkspace]
  );

  const handleOpenWorkspaceMountDiff = useCallback(
    (mount: WorkroomWorkspaceMount) => {
      if (!activeMachineId) return;
      const effectivePath = resolveEffectiveWorkspacePath(mount);
      if (!effectivePath) return;
      if (onOpenWorkspaceDiff) {
        onOpenWorkspaceDiff({ machineId: activeMachineId, mount, effectivePath });
      } else {
        setInlineDiffModal({ projectPath: effectivePath });
      }
    },
    [activeMachineId, onOpenWorkspaceDiff]
  );

  const handleOpenFeedFileLink = useCallback(
    (link: ParsedFileLink) => {
      if (!activeMachineId || !selectedWorkroom) return;
      const primary = getWorkroomPrimaryWorkspace(selectedWorkroom);
      const projectPath = resolveEffectiveWorkspacePath(primary);
      if (!projectPath) return;
      if (onOpenFileLink) {
        onOpenFileLink({
          machineId: activeMachineId,
          projectPath,
          projectName: primary?.label || selectedWorkroom.title,
          link,
        });
      } else {
        setInlineFileModal({
          projectPath,
          filePath: link.path,
          highlightStart: link.startLine,
          highlightEnd: link.endLine,
        });
      }
    },
    [activeMachineId, selectedWorkroom, onOpenFileLink]
  );

  const renderWorkroomCard = (room: WorkroomSummary) => {
    const isSelected = room.id === selectedWorkroomId;
    const leadMember = room.lead_coworker_id
      ? room.members.find((m) => m.coworker_id === room.lead_coworker_id)
      : null;

    return (
      <button
        key={room.id}
        type="button"
        data-testid={`workroom-item-${room.id}`}
        onClick={() => handleSelectWorkroom(room.id)}
        className={`w-full text-left rounded-xl border p-2.5 transition space-y-1.5 ${
          isSelected
            ? "border-accent-line bg-active text-fg"
            : room.needs_owner_attention && room.status !== "archived"
              ? "border-warning-line bg-warning-subtle/40 hover:bg-warning-subtle/70 text-fg"
              : "border-line-subtle bg-surface hover:bg-hover text-fg-secondary"
        }`}
      >
        <div className="flex items-start justify-between gap-1.5">
          <div className="flex items-center gap-1.5 min-w-0">
            <span
              aria-hidden="true"
              className={`h-2 w-2 rounded-full shrink-0 ${
                room.needs_owner_attention && room.status !== "archived"
                  ? "bg-warning-solid animate-pulse"
                  : room.status === "active"
                    ? "bg-info-solid"
                    : room.status === "completed"
                      ? "bg-success-solid"
                      : "bg-fg-faint"
              }`}
            />
            <span className="text-xs font-semibold truncate">{room.title}</span>
          </div>
          <span className="text-[10px] tabular-nums text-fg-muted shrink-0">
            {formatRelativeTime(room.updated_at || room.created_at)}
          </span>
        </div>

        <div className="flex flex-wrap items-center gap-1">
          {leadMember && (
            <span className="inline-flex items-center gap-0.5 rounded border border-warning-line bg-warning-subtle px-1.5 py-0.25 text-[10px] font-medium text-warning">
              <Star className="h-2.5 w-2.5 fill-current" />
              <span>Lead: {leadMember.display_name || leadMember.coworker_id}</span>
            </span>
          )}
          <span
            className={`inline-flex items-center rounded border px-1.5 py-0.25 text-[10px] font-medium ${workroomStatusBadgeClass(
              room.status,
              room.needs_owner_attention
            )}`}
          >
            {room.needs_owner_attention && room.status !== "archived"
              ? "Needs Boss"
              : room.status}
          </span>
        </div>

        <div className="flex items-center justify-between gap-2 pt-0.5">
          <div className="flex items-center -space-x-1 overflow-hidden">
            {room.members.slice(0, 5).map((m) => {
              const token = getCoworkerColorToken(m.color, m.coworker_id);
              return (
                <span
                  key={m.coworker_id}
                  title={`${m.display_name || m.coworker_id} (${m.status})`}
                  className={`inline-flex h-5 w-5 items-center justify-center rounded-full border text-[9px] font-semibold ${token.avatar}`}
                >
                  {m.avatar || getCoworkerInitials(m.display_name, m.coworker_id)}
                </span>
              );
            })}
            {room.members.length > 5 && (
              <span className="inline-flex h-5 w-5 items-center justify-center rounded-full border border-line bg-elevated text-[9px] font-medium text-fg-muted">
                +{room.members.length - 5}
              </span>
            )}
          </div>
          <span className="inline-flex items-center gap-1 text-[10px] text-fg-muted tabular-nums">
            <MessageSquare className="h-2.5 w-2.5" />
            {room.message_count}
          </span>
        </div>
      </button>
    );
  };

  const renderLeftRailContent = () => (
    <div className="flex flex-col h-full">
      <div className="flex items-center justify-between px-3 py-2.5 border-b border-line-subtle shrink-0">
        <span className="text-[11px] font-semibold uppercase tracking-wider text-fg-muted">
          Workrooms ({workrooms.length})
        </span>
        <button
          type="button"
          onClick={() => {
            setNewWorkroomInitialMemberIds([]);
            setShowNewWorkroomModal(true);
            setMobileLeftOpen(false);
          }}
          disabled={!isOnline || isReadOnly}
          className="inline-flex items-center gap-1 rounded-md border border-line bg-surface hover:bg-hover disabled:opacity-40 px-2 py-1 text-[11px] font-medium text-fg transition"
        >
          <Plus className="h-3 w-3" />
          <span>New</span>
        </button>
      </div>

      <div className="flex-1 overflow-y-auto p-2.5 space-y-4">
        {workrooms.length === 0 ? (
          <div className="rounded-xl border border-dashed border-line bg-surface p-4 text-center space-y-2">
            <Users className="h-5 w-5 text-fg-muted mx-auto" />
            <p className="text-xs font-medium text-fg">No workrooms yet</p>
            <p className="text-[11px] text-fg-muted">
              Spin up a shared workroom with one or more coworkers to collaborate across workspaces.
            </p>
            <button
              type="button"
              onClick={() => {
                setNewWorkroomInitialMemberIds([]);
                setShowNewWorkroomModal(true);
              }}
              disabled={!isOnline || isReadOnly}
              className="inline-flex items-center gap-1.5 rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 px-3 py-1.5 text-xs font-medium text-accent-fg transition"
            >
              <Plus className="h-3.5 w-3.5" />
              <span>New Workroom</span>
            </button>
          </div>
        ) : (
          <>
            {groupedWorkrooms.needsBoss.length > 0 && (
              <section aria-label="Needs Boss workrooms" data-testid="workroom-group-needs-boss" className="space-y-1.5">
                <div className="px-1 flex items-center justify-between text-[10.5px] font-semibold uppercase tracking-wider text-warning">
                  <span className="inline-flex items-center gap-1">
                    <AlertTriangle className="h-3 w-3" />
                    <span>Needs Boss</span>
                  </span>
                  <span className="tabular-nums">{groupedWorkrooms.needsBoss.length}</span>
                </div>
                <div className="space-y-1.5">
                  {groupedWorkrooms.needsBoss.map(renderWorkroomCard)}
                </div>
              </section>
            )}

            {groupedWorkrooms.active.length > 0 && (
              <section aria-label="Active workrooms" data-testid="workroom-group-active" className="space-y-1.5">
                <div className="px-1 flex items-center justify-between text-[10.5px] font-semibold uppercase tracking-wider text-fg-muted">
                  <span>Active</span>
                  <span className="tabular-nums">{groupedWorkrooms.active.length}</span>
                </div>
                <div className="space-y-1.5">
                  {groupedWorkrooms.active.map(renderWorkroomCard)}
                </div>
              </section>
            )}

            {groupedWorkrooms.pausedArchived.length > 0 && (
              <section aria-label="Paused and Archived workrooms" data-testid="workroom-group-archived" className="space-y-1.5">
                <div className="px-1 flex items-center justify-between text-[10.5px] font-semibold uppercase tracking-wider text-fg-muted">
                  <span>Paused / Archived</span>
                  <span className="tabular-nums">{groupedWorkrooms.pausedArchived.length}</span>
                </div>
                <div className="space-y-1.5 opacity-80">
                  {groupedWorkrooms.pausedArchived.map(renderWorkroomCard)}
                </div>
              </section>
            )}
          </>
        )}
      </div>
    </div>
  );

  // Empty state: no machines enrolled
  if (machines.length === 0) {
    return (
      <div
        data-testid="coworkers-no-machines"
        className={`h-full flex items-center justify-center p-6 ${mobileBottomPad ? "pb-24" : ""}`}
      >
        <div className="max-w-md w-full rounded-2xl border border-line bg-surface p-6 text-center space-y-3">
          <div className="mx-auto h-10 w-10 rounded-xl border border-line bg-elevated flex items-center justify-center">
            <Users className="h-5 w-5 text-accent-text" />
          </div>
          <h1 className="text-base font-semibold text-fg">Coworkers</h1>
          <p className="text-xs text-fg-muted leading-relaxed">
            No machines are enrolled yet. Enroll a machine first to recruit AI coworkers and launch
            multi-workspace Workrooms.
          </p>
        </div>
      </div>
    );
  }

  return (
    <div
      data-testid="coworkers-view"
      className={`h-full flex flex-col bg-canvas text-fg overflow-hidden ${
        mobileBottomPad ? "pb-14" : ""
      }`}
    >
      {/* Top Bar */}
      <header className="shrink-0 border-b border-line-subtle bg-surface-subtle px-3 py-2 flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2.5 min-w-0">
          {subView === "workrooms" && (
            <button
              type="button"
              onClick={() => setMobileLeftOpen(true)}
              aria-label="Open workrooms list"
              data-testid="mobile-workrooms-drawer-btn"
              className="md:hidden h-8 w-8 inline-flex items-center justify-center rounded-lg border border-line bg-surface text-fg-secondary hover:bg-hover transition"
            >
              <Menu className="h-4 w-4" />
            </button>
          )}
          <div className="flex items-center gap-2 min-w-0">
            <Users className="h-4 w-4 text-accent-text shrink-0" />
            <h1 className="text-sm font-semibold text-fg truncate">Coworkers</h1>
          </div>

          {/* Segmented Sub-View Switcher */}
          <div
            role="tablist"
            aria-label="Coworkers sections"
            className="inline-flex items-center rounded-lg border border-line-subtle bg-canvas p-0.5"
          >
            <button
              type="button"
              role="tab"
              aria-selected={subView === "workrooms"}
              data-testid="coworkers-tab-workrooms"
              onClick={() => setSubView("workrooms")}
              className={`inline-flex items-center gap-1.5 rounded-md px-2.5 py-1 text-xs font-medium transition ${
                subView === "workrooms"
                  ? "bg-surface text-fg shadow-xs"
                  : "text-fg-muted hover:text-fg-secondary"
              }`}
            >
              <span>Workrooms</span>
              {needsBossCount > 0 && (
                <span
                  data-testid="coworkers-subview-needs-boss-badge"
                  className="tabular-nums rounded-full bg-warning-subtle px-1.5 py-0.25 text-[10px] font-semibold text-warning"
                >
                  {needsBossCount}
                </span>
              )}
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={subView === "roster"}
              data-testid="coworkers-tab-roster"
              onClick={() => setSubView("roster")}
              className={`inline-flex items-center gap-1.5 rounded-md px-2.5 py-1 text-xs font-medium transition ${
                subView === "roster"
                  ? "bg-surface text-fg shadow-xs"
                  : "text-fg-muted hover:text-fg-secondary"
              }`}
            >
              <span>Team Roster</span>
              {untrustedCoworkerCount > 0 && (
                <span className="tabular-nums rounded-full bg-warning-subtle px-1.5 py-0.25 text-[10px] font-semibold text-warning">
                  {untrustedCoworkerCount}
                </span>
              )}
            </button>
          </div>
        </div>

        {/* Right Actions */}
        <div className="flex items-center gap-1.5 shrink-0">
          <button
            type="button"
            onClick={() => void loadAll()}
            disabled={loading || !isOnline}
            title="Refresh coworkers and workrooms"
            aria-label="Refresh coworkers"
            className="h-7 w-7 inline-flex items-center justify-center rounded-lg border border-line bg-surface hover:bg-hover disabled:opacity-40 text-fg-secondary transition"
          >
            <RefreshCw className={`h-3.5 w-3.5 ${loading ? "animate-spin" : ""}`} />
          </button>

          {subView === "workrooms" ? (
            <button
              type="button"
              data-testid="btn-new-workroom"
              onClick={() => {
                setNewWorkroomInitialMemberIds([]);
                setShowNewWorkroomModal(true);
              }}
              disabled={!isOnline || isReadOnly}
              className="h-7 inline-flex items-center gap-1 rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 px-2.5 text-xs font-medium text-accent-fg transition"
            >
              <Plus className="h-3.5 w-3.5" />
              <span className="hidden sm:inline">New Workroom</span>
              <span className="sm:hidden">Room</span>
            </button>
          ) : (
            <button
              type="button"
              data-testid="btn-recruit-coworker"
              onClick={() => setShowRecruitModal(true)}
              disabled={!isOnline || isReadOnly}
              className="h-7 inline-flex items-center gap-1 rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 px-2.5 text-xs font-medium text-accent-fg transition"
            >
              <UserPlus className="h-3.5 w-3.5" />
              <span className="hidden sm:inline">Recruit Coworker</span>
              <span className="sm:hidden">Recruit</span>
            </button>
          )}
        </div>
      </header>

      {/* Machine Status Banners */}
      {!isOnline && activeMachine && (
        <div
          role="status"
          data-testid="coworkers-offline-banner"
          className="shrink-0 flex items-center gap-2 border-b border-warning-line bg-warning-subtle px-3 py-2 text-xs text-warning"
        >
          <WifiOff className="h-3.5 w-3.5 shrink-0" />
          <span>
            Machine <strong className="font-semibold">{activeMachine.name}</strong> is offline.
            Reconnect the daemon to sync workrooms and coworkers.
          </span>
        </div>
      )}

      {isOnline && isReadOnly && activeMachine && (
        <div
          role="status"
          data-testid="coworkers-readonly-banner"
          className="shrink-0 flex items-center gap-2 border-b border-warning-line bg-warning-subtle px-3 py-2 text-xs text-warning"
        >
          <ShieldAlert className="h-3.5 w-3.5 shrink-0" />
          <span>
            Machine <strong className="font-semibold">{activeMachine.name}</strong> is in Read-Only
            mode. Switch to Control mode to send messages or modify coworkers.
          </span>
        </div>
      )}

      {error && (
        <div
          role="alert"
          className="shrink-0 flex items-center justify-between gap-2 border-b border-danger-line bg-danger-subtle px-3 py-2 text-xs text-danger"
        >
          <span>{error}</span>
          <button
            type="button"
            onClick={() => setError("")}
            className="text-danger hover:opacity-80"
            aria-label="Dismiss error"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      )}

      {/* Main Content */}
      {subView === "roster" ? (
        <div className="flex-1 min-h-0 overflow-y-auto p-3 sm:p-4">
          <div className="max-w-6xl mx-auto">
            <TeamRosterPanel
              coworkers={coworkers}
              loading={loading}
              error={error || undefined}
              selectedCoworkerKey={selectedRosterKey}
              onSelectCoworker={(c) => setSelectedRosterKey(coworkerCompositeKey(c))}
              onRecruitClick={() => setShowRecruitModal(true)}
              onStartWorkroomWith={(c) => {
                setNewWorkroomInitialMemberIds([c.id]);
                setShowNewWorkroomModal(true);
              }}
            />
          </div>
        </div>
      ) : (
        /* 3-Pane Workrooms Layout */
        <div className="flex-1 min-h-0 flex overflow-hidden relative">
          {/* Desktop Left Rail */}
          <aside
            aria-label="Workrooms rail"
            data-testid="workrooms-left-rail"
            className="hidden md:flex flex-col w-68 shrink-0 border-r border-line-subtle bg-surface-subtle overflow-hidden"
          >
            {renderLeftRailContent()}
          </aside>

          {/* Mobile Left Drawer */}
          {mobileLeftOpen && (
            <div className="md:hidden fixed inset-0 z-40 flex">
              <div
                className="fixed inset-0 bg-black/50"
                onClick={() => setMobileLeftOpen(false)}
                aria-hidden="true"
              />
              <aside
                aria-label="Workrooms mobile drawer"
                className="relative z-10 w-72 max-w-[85vw] h-full bg-surface-subtle border-r border-line flex flex-col"
              >
                <div className="flex items-center justify-between px-3 py-2 border-b border-line-subtle">
                  <span className="text-xs font-semibold text-fg">Workrooms</span>
                  <button
                    type="button"
                    onClick={() => setMobileLeftOpen(false)}
                    aria-label="Close workrooms drawer"
                    className="p-1 rounded-md text-fg-muted hover:text-fg"
                  >
                    <X className="h-4 w-4" />
                  </button>
                </div>
                <div className="flex-1 min-h-0 overflow-hidden">{renderLeftRailContent()}</div>
              </aside>
            </div>
          )}

          {/* Center Stage */}
          <main className="flex-1 min-w-0 flex flex-col h-full overflow-hidden bg-canvas">
            {!selectedWorkroom ? (
              <div className="flex-1 flex items-center justify-center p-6">
                <div className="max-w-sm text-center space-y-2.5">
                  <MessageSquare className="h-6 w-6 text-fg-muted mx-auto" />
                  <p className="text-sm font-medium text-fg">Select or create a Workroom</p>
                  <p className="text-xs text-fg-muted">
                    Workrooms give a team of AI coworkers shared workspaces, persistent memory, and
                    an autonomous Room Lead.
                  </p>
                  <button
                    type="button"
                    onClick={() => {
                      setNewWorkroomInitialMemberIds([]);
                      setShowNewWorkroomModal(true);
                    }}
                    disabled={!isOnline || isReadOnly}
                    className="inline-flex items-center gap-1.5 rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 px-3 py-1.5 text-xs font-medium text-accent-fg transition"
                  >
                    <Plus className="h-3.5 w-3.5" />
                    <span>New Workroom</span>
                  </button>
                </div>
              </div>
            ) : (
              <>
                {/* Center Stage Header: Perspective Switcher + Room Controls */}
                <div className="shrink-0 border-b border-line-subtle bg-surface px-3 py-2 flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2 min-w-0">
                    {/* Dual Perspective Switcher */}
                    <div
                      role="tablist"
                      aria-label="Workroom perspective"
                      className="inline-flex items-center rounded-lg border border-line-subtle bg-surface-subtle p-0.5"
                    >
                      <button
                        type="button"
                        role="tab"
                        aria-selected={perspective === "feed"}
                        data-testid="perspective-tab-feed"
                        onClick={() => setPerspective("feed")}
                        className={`rounded-md px-2.5 py-1 text-xs font-medium transition ${
                          perspective === "feed"
                            ? "bg-surface text-fg shadow-xs"
                            : "text-fg-muted hover:text-fg-secondary"
                        }`}
                      >
                        Room Feed
                      </button>
                      <button
                        type="button"
                        role="tab"
                        aria-selected={perspective === "member"}
                        data-testid="perspective-tab-member"
                        disabled={selectedWorkroom.members.length === 0}
                        onClick={() => {
                          if (!inspectedMemberId && selectedWorkroom.members[0]) {
                            setInspectedMemberId(selectedWorkroom.members[0].coworker_id);
                          }
                          setPerspective("member");
                        }}
                        className={`inline-flex items-center gap-1 rounded-md px-2.5 py-1 text-xs font-medium disabled:opacity-40 transition ${
                          perspective === "member"
                            ? "bg-surface text-fg shadow-xs"
                            : "text-fg-muted hover:text-fg-secondary"
                        }`}
                      >
                        <span>
                          {inspectedMember
                            ? `@${inspectedMember.coworker_id} Live View`
                            : "Member View"}
                        </span>
                      </button>
                    </div>

                    <span className="hidden sm:inline text-xs font-medium text-fg-secondary truncate">
                      {selectedWorkroom.title}
                    </span>
                  </div>

                  {/* Quick Room Lifecycle & Mobile Info Drawer Controls */}
                  <div className="flex items-center gap-1.5 shrink-0">
                    {selectedWorkroom.status === "active" && (
                      <button
                        type="button"
                        disabled={roomActionBusy !== null || writesDisabled}
                        onClick={() =>
                          void runRoomLifecycleAction("pause", ActionPauseWorkroom, {
                            room_id: selectedWorkroom.id,
                          })
                        }
                        title="Pause autonomous turns"
                        className="h-7 inline-flex items-center gap-1 rounded-lg border border-line bg-surface hover:bg-hover disabled:opacity-40 px-2 text-[11px] font-medium text-fg-secondary transition"
                      >
                        <Pause className="h-3 w-3" />
                        <span className="hidden sm:inline">Pause</span>
                      </button>
                    )}
                    {(selectedWorkroom.status === "paused" ||
                      selectedWorkroom.status === "completed") && (
                      <button
                        type="button"
                        disabled={roomActionBusy !== null || writesDisabled}
                        onClick={() =>
                          void runRoomLifecycleAction("resume", ActionResumeWorkroom, {
                            room_id: selectedWorkroom.id,
                          })
                        }
                        title="Resume workroom"
                        className="h-7 inline-flex items-center gap-1 rounded-lg border border-success-line bg-success-subtle hover:opacity-90 disabled:opacity-40 px-2 text-[11px] font-medium text-success transition"
                      >
                        <Play className="h-3 w-3" />
                        <span className="hidden sm:inline">Resume</span>
                      </button>
                    )}
                    {selectedWorkroom.status !== "archived" && (
                      <button
                        type="button"
                        disabled={roomActionBusy !== null || writesDisabled}
                        onClick={() =>
                          void runRoomLifecycleAction("archive", ActionArchiveWorkroom, {
                            room_id: selectedWorkroom.id,
                          })
                        }
                        title="Archive workroom"
                        className="h-7 inline-flex items-center gap-1 rounded-lg border border-line bg-surface hover:bg-hover disabled:opacity-40 px-2 text-[11px] font-medium text-fg-muted transition"
                      >
                        <Archive className="h-3 w-3" />
                        <span className="hidden sm:inline">Archive</span>
                      </button>
                    )}
                    <button
                      type="button"
                      disabled={writesDisabled}
                      onClick={openRoomSettings}
                      title="Workroom settings"
                      aria-label="Workroom settings"
                      className="h-7 w-7 inline-flex items-center justify-center rounded-lg border border-line bg-surface hover:bg-hover disabled:opacity-40 text-fg-muted hover:text-fg transition"
                    >
                      <Settings2 className="h-3.5 w-3.5" />
                    </button>
                    <button
                      type="button"
                      onClick={() => setMobileRightOpen(true)}
                      aria-label="Open room members and workspaces"
                      data-testid="mobile-right-rail-btn"
                      className="lg:hidden h-7 w-7 inline-flex items-center justify-center rounded-lg border border-line bg-surface hover:bg-hover text-fg-secondary transition"
                    >
                      <SlidersHorizontal className="h-3.5 w-3.5" />
                    </button>
                  </div>
                </div>

                {roomActionErr && (
                  <div
                    role="alert"
                    className="shrink-0 flex items-center justify-between gap-2 border-b border-danger-line bg-danger-subtle px-3 py-1.5 text-xs text-danger"
                  >
                    <span>{roomActionErr}</span>
                    <button
                      type="button"
                      onClick={() => setRoomActionErr("")}
                      aria-label="Dismiss room error"
                    >
                      <X className="h-3.5 w-3.5" />
                    </button>
                  </div>
                )}

                {/* Inline Workroom Settings Drawer/Bar */}
                {settingsOpen && (
                  <form
                    onSubmit={(e) => void handleSaveRoomSettings(e)}
                    className="shrink-0 border-b border-line bg-surface-subtle px-3 py-2.5 space-y-2"
                  >
                    <div className="flex items-center justify-between">
                      <span className="text-xs font-semibold text-fg">Workroom Settings</span>
                      <button
                        type="button"
                        onClick={() => setSettingsOpen(false)}
                        className="text-fg-muted hover:text-fg"
                        aria-label="Close settings"
                      >
                        <X className="h-3.5 w-3.5" />
                      </button>
                    </div>
                    <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
                      <label className="space-y-1">
                        <span className="text-[11px] text-fg-muted">Title</span>
                        <input
                          type="text"
                          value={settingsTitle}
                          onChange={(e) => setSettingsTitle(e.target.value)}
                          className="w-full rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg focus:outline-none focus:border-line-strong"
                        />
                      </label>
                      <label className="space-y-1">
                        <span className="text-[11px] text-fg-muted">Goal</span>
                        <input
                          type="text"
                          value={settingsGoal}
                          onChange={(e) => setSettingsGoal(e.target.value)}
                          className="w-full rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg focus:outline-none focus:border-line-strong"
                        />
                      </label>
                      <label className="space-y-1">
                        <span className="text-[11px] text-fg-muted">Soft Escalate Turns</span>
                        <input
                          type="number"
                          min={1}
                          value={settingsSoftTurns}
                          onChange={(e) => setSettingsSoftTurns(e.target.value)}
                          className="w-full rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg focus:outline-none focus:border-line-strong"
                        />
                      </label>
                      <label className="space-y-1">
                        <span className="text-[11px] text-fg-muted">Max Autonomous Turns</span>
                        <input
                          type="number"
                          min={1}
                          value={settingsMaxTurns}
                          onChange={(e) => setSettingsMaxTurns(e.target.value)}
                          className="w-full rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg focus:outline-none focus:border-line-strong"
                        />
                      </label>
                    </div>
                    <div className="flex justify-end gap-1.5">
                      <button
                        type="button"
                        onClick={() => setSettingsOpen(false)}
                        className="rounded-lg border border-line bg-surface px-2.5 py-1 text-xs text-fg-secondary hover:bg-hover"
                      >
                        Cancel
                      </button>
                      <button
                        type="submit"
                        disabled={savingSettings || writesDisabled}
                        className="inline-flex items-center gap-1 rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 px-3 py-1 text-xs font-medium text-accent-fg"
                      >
                        {savingSettings && <Loader2 className="h-3 w-3 animate-spin" />}
                        <span>Save Settings</span>
                      </button>
                    </div>
                  </form>
                )}

                {/* Center Body: Room Feed OR Live Member View */}
                {perspective === "feed" ? (
                  <div className="flex-1 min-h-0 overflow-hidden p-2 sm:p-3">
                    {loadingRoom && messages.length === 0 ? (
                      <div className="h-full flex items-center justify-center text-xs text-fg-muted gap-2">
                        <Loader2 className="h-4 w-4 animate-spin" />
                        <span>Loading workroom feed…</span>
                      </div>
                    ) : (
                      <div className="h-full overflow-hidden">
                        <RoomFeedPanel
                          client={client}
                          vault={vault}
                          machineId={activeMachineId}
                          workroom={selectedWorkroom}
                          messages={messages}
                          hasMore={hasMoreMessages}
                          loadingMore={loadingMoreMessages}
                          onLoadMore={() => void handleLoadMoreMessages()}
                          onMessagePosted={handleMessagePosted}
                          onWorkroomUpdated={handleWorkroomUpdated}
                          onOpenFileLink={handleOpenFeedFileLink}
                          onRequestUnlock={onRequestUnlock}
                        />
                      </div>
                    )}
                  </div>
                ) : (
                  /* Member View (Live Session Inspection reusing SessionChatView) */
                  <div
                    data-testid="coworkers-member-view"
                    className="flex-1 min-h-0 flex flex-col overflow-hidden"
                  >
                    {/* Member View Control Bar */}
                    {inspectedMember && (
                      <div className="shrink-0 border-b border-line-subtle bg-surface-subtle px-3 py-2 flex flex-wrap items-center justify-between gap-2">
                        <div className="flex items-center gap-2 min-w-0">
                          <button
                            type="button"
                            onClick={() => setPerspective("feed")}
                            className="inline-flex items-center gap-1 rounded-md border border-line bg-surface hover:bg-hover px-2 py-1 text-[11px] font-medium text-fg-secondary transition"
                          >
                            <ArrowLeft className="h-3 w-3" />
                            <span>Feed</span>
                          </button>

                          <span
                            className={`h-2 w-2 rounded-full shrink-0 ${workroomMemberStatusDotClass(
                              inspectedMember.status
                            )}`}
                          />
                          <select
                            aria-label="Inspect workroom member"
                            value={inspectedMember.coworker_id}
                            onChange={(e) => setInspectedMemberId(e.target.value)}
                            className="rounded-lg border border-line bg-input px-2 py-1 text-xs font-medium text-fg focus:outline-none"
                          >
                            {selectedWorkroom.members.map((m) => (
                              <option key={m.coworker_id} value={m.coworker_id}>
                                @{m.coworker_id} ({m.display_name || m.coworker_id})
                              </option>
                            ))}
                          </select>

                          {selectedWorkroom.lead_coworker_id === inspectedMember.coworker_id && (
                            <span className="inline-flex items-center gap-0.5 rounded border border-warning-line bg-warning-subtle px-1.5 py-0.5 text-[10px] font-medium text-warning">
                              <Star className="h-2.5 w-2.5 fill-current" />
                              Lead
                            </span>
                          )}
                        </div>

                        <div className="flex items-center gap-1.5 flex-wrap">
                          {/* Session History Selector for Pre-Refresh Sessions */}
                          {historicalMemberSessions.length > 0 && (
                            <label className="inline-flex items-center gap-1 text-[11px] text-fg-muted">
                              <History className="h-3 w-3 shrink-0" />
                              <select
                                aria-label="Member session history"
                                data-testid="member-session-history-select"
                                value={selectedHistorySessionId}
                                onChange={(e) => setSelectedHistorySessionId(e.target.value)}
                                className="rounded-md border border-line bg-input px-2 py-1 text-[11px] text-fg focus:outline-none"
                              >
                                <option value="live">Current live session</option>
                                {historicalMemberSessions.map(({ session: s, sessionNumber }) => (
                                  <option key={s.session_id} value={s.session_id}>
                                    Session #{sessionNumber} ·{" "}
                                    {formatRelativeTime(s.ended_at || s.started_at)}
                                  </option>
                                ))}
                              </select>
                            </label>
                          )}

                          {inspectedMember.status === "running" && (
                            <button
                              type="button"
                              data-testid="member-view-abort-btn"
                              disabled={roomActionBusy !== null || writesDisabled}
                              onClick={() =>
                                void runRoomLifecycleAction(
                                  `abort:${inspectedMember.coworker_id}`,
                                  ActionAbortWorkroomMember,
                                  {
                                    room_id: selectedWorkroom.id,
                                    coworker_id: inspectedMember.coworker_id,
                                  }
                                )
                              }
                              className="h-7 inline-flex items-center gap-1 rounded-lg border border-danger-line bg-danger-subtle hover:opacity-90 disabled:opacity-40 px-2 text-[11px] font-medium text-danger transition"
                            >
                              <Square className="h-3 w-3" />
                              <span>Abort</span>
                            </button>
                          )}

                          {selectedWorkroom.status !== "archived" && (
                            <button
                              type="button"
                              data-testid="member-view-refresh-btn"
                              disabled={roomActionBusy !== null || writesDisabled}
                              onClick={() =>
                                void runRoomLifecycleAction(
                                  `refresh:${inspectedMember.coworker_id}`,
                                  ActionRefreshWorkroomMember,
                                  {
                                    room_id: selectedWorkroom.id,
                                    coworker_id: inspectedMember.coworker_id,
                                  }
                                )
                              }
                              className="h-7 inline-flex items-center gap-1 rounded-lg border border-line bg-surface hover:bg-hover disabled:opacity-40 px-2 text-[11px] font-medium text-fg-secondary transition"
                            >
                              <RefreshCw className="h-3 w-3" />
                              <span>Refresh Context</span>
                            </button>
                          )}
                        </div>
                      </div>
                    )}

                    {/* Historical Handoff Summary Banner */}
                    {selectedHistoricalSession && (
                      <div className="shrink-0 border-b border-info-line bg-info-subtle px-3 py-1.5 text-[11px] text-info flex items-center gap-2">
                        <Info className="h-3.5 w-3.5 shrink-0" />
                        <span className="truncate">
                          Viewing archived pre-refresh session
                          {selectedHistoricalSession.handoff_summary
                            ? ` — Handoff: ${selectedHistoricalSession.handoff_summary}`
                            : ""}
                        </span>
                      </div>
                    )}

                    {/* Live SessionChatView or Pending-Start Prompt */}
                    {memberSessionSummary ? (
                      <div className="flex-1 min-h-0 overflow-hidden">
                        <SessionChatView
                          key={`${memberSessionSummary.machine_id}:${memberSessionSummary.agent_type}:${memberSessionSummary.session_id}`}
                          client={client}
                          vault={vault}
                          session={memberSessionSummary}
                          machine={activeMachine}
                          pinnedSessions={[]}
                          embeddedInTab={true}
                          onBack={() => setPerspective("feed")}
                          onSelectSession={() => {}}
                          onTogglePin={() => {}}
                          onRequestUnlock={onRequestUnlock}
                          onSessionChanged={() => {
                            if (selectedWorkroomId) {
                              void loadWorkroomDetail(selectedWorkroomId);
                            }
                          }}
                          syncGeneration={syncGeneration}
                          onOpenFileLinkTab={(link) => handleOpenFeedFileLink(link)}
                          onOpenFilesPanel={() => {
                            const primary = getWorkroomPrimaryWorkspace(selectedWorkroom);
                            if (primary) handleBrowseWorkspaceMount(primary);
                          }}
                          onOpenDiffTab={() => {
                            const primary = getWorkroomPrimaryWorkspace(selectedWorkroom);
                            if (primary) handleOpenWorkspaceMountDiff(primary);
                          }}
                          onCustomSendPrompt={handleSendToInspectedMember}
                          composerDisabled={
                            Boolean(selectedHistoricalSession) ||
                            selectedWorkroom.status === "archived" ||
                            writesDisabled
                          }
                          composerPlaceholder={
                            selectedHistoricalSession
                              ? "Viewing archived pre-refresh session (read-only)"
                              : selectedWorkroom.status === "archived"
                                ? "Workroom is archived"
                                : !isOnline
                                  ? "Machine is offline"
                                  : isReadOnly
                                    ? "Machine is in read-only mode"
                                    : `Message @${inspectedMember?.coworker_id ?? "member"} in this workroom… (⌘↵ / Ctrl↵ to send)`
                          }
                        />
                      </div>
                    ) : (
                      <div className="flex-1 flex items-center justify-center p-6">
                        <div className="max-w-md w-full rounded-2xl border border-line bg-surface p-5 space-y-3">
                          <p className="text-xs font-semibold text-fg">
                            @{inspectedMember?.coworker_id} has not started a session yet
                          </p>
                          <p className="text-[11px] text-fg-muted">
                            Send a message addressed to @{inspectedMember?.coworker_id} to start
                            their persistent workroom session.
                          </p>
                          <form
                            onSubmit={(e) => {
                              e.preventDefault();
                              if (!memberWakeDraft.trim() || memberWakeSending) return;
                              setMemberWakeSending(true);
                              void handleSendToInspectedMember(memberWakeDraft.trim()).then(
                                (res) => {
                                  setMemberWakeSending(false);
                                  if (res.ok) {
                                    setMemberWakeDraft("");
                                  } else if (res.error) {
                                    setRoomActionErr(res.error);
                                  }
                                }
                              );
                            }}
                            className="flex gap-2"
                          >
                            <input
                              type="text"
                              value={memberWakeDraft}
                              onChange={(e) => setMemberWakeDraft(e.target.value)}
                              disabled={selectedWorkroom.status === "archived" || writesDisabled}
                              placeholder={`Send instructions to @${inspectedMember?.coworker_id}…`}
                              className="flex-1 rounded-lg border border-line bg-input px-3 py-1.5 text-xs text-fg focus:outline-none focus:border-line-strong"
                            />
                            <button
                              type="submit"
                              disabled={
                                !memberWakeDraft.trim() ||
                                memberWakeSending ||
                                selectedWorkroom.status === "archived" ||
                                writesDisabled
                              }
                              className="inline-flex items-center gap-1 rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 px-3 py-1.5 text-xs font-medium text-accent-fg transition"
                            >
                              <Send className="h-3.5 w-3.5" />
                              <span>Send</span>
                            </button>
                          </form>
                        </div>
                      </div>
                    )}
                  </div>
                )}
              </>
            )}
          </main>

          {/* Desktop Right Rail */}
          {selectedWorkroom && (
            <aside
              aria-label="Workroom members and workspaces"
              data-testid="workrooms-right-rail"
              className="hidden lg:flex flex-col w-76 shrink-0 border-l border-line-subtle bg-surface-subtle overflow-y-auto p-2.5"
            >
              <WorkroomRightRail
                client={client}
                vault={vault}
                machineId={activeMachineId}
                workroom={selectedWorkroom}
                availableCoworkers={coworkers}
                onInspectMember={handleInspectMember}
                onWorkroomUpdated={handleWorkroomUpdated}
                onBrowseWorkspace={handleBrowseWorkspaceMount}
                onOpenWorkspaceDiff={handleOpenWorkspaceMountDiff}
                onRequestUnlock={onRequestUnlock}
              />
            </aside>
          )}

          {/* Mobile / Tablet Right Drawer */}
          {mobileRightOpen && selectedWorkroom && (
            <div className="lg:hidden fixed inset-0 z-40 flex justify-end">
              <div
                className="fixed inset-0 bg-black/50"
                onClick={() => setMobileRightOpen(false)}
                aria-hidden="true"
              />
              <aside
                aria-label="Workroom info drawer"
                className="relative z-10 w-80 max-w-[90vw] h-full bg-surface-subtle border-l border-line flex flex-col"
              >
                <div className="flex items-center justify-between px-3 py-2 border-b border-line-subtle">
                  <span className="text-xs font-semibold text-fg">Members & Workspaces</span>
                  <button
                    type="button"
                    onClick={() => setMobileRightOpen(false)}
                    aria-label="Close room info drawer"
                    className="p-1 rounded-md text-fg-muted hover:text-fg"
                  >
                    <X className="h-4 w-4" />
                  </button>
                </div>
                <div className="flex-1 overflow-y-auto p-2.5">
                  <WorkroomRightRail
                    client={client}
                    vault={vault}
                    machineId={activeMachineId}
                    workroom={selectedWorkroom}
                    availableCoworkers={coworkers}
                    onInspectMember={handleInspectMember}
                    onWorkroomUpdated={handleWorkroomUpdated}
                    onBrowseWorkspace={handleBrowseWorkspaceMount}
                    onOpenWorkspaceDiff={handleOpenWorkspaceMountDiff}
                    onRequestUnlock={onRequestUnlock}
                  />
                </div>
              </aside>
            </div>
          )}
        </div>
      )}

      {/* Team Roster Profile Drawer */}
      {selectedRosterCoworker && activeMachineId && (
        <CoworkerProfileDrawer
          client={client}
          vault={vault}
          machineId={activeMachineId}
          coworker={selectedRosterCoworker}
          onClose={() => setSelectedRosterKey(null)}
          onUpdated={(detail: CoworkerDetail) => {
            setCoworkers((prev) =>
              prev.map((c) =>
                coworkerCompositeKey(c) === coworkerCompositeKey(detail.summary)
                  ? detail.summary
                  : c
              )
            );
          }}
          onDeleted={(coworkerId, scopeRoot) => {
            const removedKey = `${scopeRoot || ""}::${coworkerId}`;
            setCoworkers((prev) => prev.filter((c) => coworkerCompositeKey(c) !== removedKey));
            setSelectedRosterKey(null);
          }}
          onTrusted={(summary) => {
            setCoworkers((prev) =>
              prev.map((c) =>
                coworkerCompositeKey(c) === coworkerCompositeKey(summary) ? summary : c
              )
            );
          }}
          onRequestUnlock={onRequestUnlock}
        />
      )}

      {/* New Workroom Modal */}
      {showNewWorkroomModal && activeMachineId && (
        <NewWorkroomModal
          client={client}
          vault={vault}
          machineId={activeMachineId}
          coworkers={coworkers}
          initialMemberIds={newWorkroomInitialMemberIds}
          onClose={() => setShowNewWorkroomModal(false)}
          onCreated={(resp) => {
            setShowNewWorkroomModal(false);
            if (resp.workroom) {
              workroomsInitializedForMachineRef.current = activeMachineId;
              setWorkrooms((prev) => mergeWorkroomInList(prev, resp.workroom));
              setSelectedWorkroomDetail(resp.workroom);
              setSelectedWorkroomId(resp.workroom.id);
              if (resp.initial_message) {
                markRoomMessageSeen(
                  seenMessageIdsByRoomRef.current,
                  resp.workroom.id,
                  resp.initial_message.id
                );
              }
              setMessages(resp.initial_message ? [resp.initial_message] : []);
              setHasMoreMessages(false);
              setSubView("workrooms");
              setPerspective("feed");
            }
          }}
          onRequestUnlock={onRequestUnlock}
        />
      )}

      {/* Recruit Coworker Modal */}
      {showRecruitModal && activeMachineId && (
        <RecruitCoworkerModal
          client={client}
          vault={vault}
          machineId={activeMachineId}
          templates={templates}
          onClose={() => setShowRecruitModal(false)}
          onCreated={(detail) => {
            setShowRecruitModal(false);
            setCoworkers((prev) => {
              const key = coworkerCompositeKey(detail.summary);
              const exists = prev.some((c) => coworkerCompositeKey(c) === key);
              return exists
                ? prev.map((c) => (coworkerCompositeKey(c) === key ? detail.summary : c))
                : [detail.summary, ...prev];
            });
            setSubView("roster");
            setSelectedRosterKey(coworkerCompositeKey(detail.summary));
          }}
          onRequestUnlock={onRequestUnlock}
        />
      )}

      {/* Inline File Viewer & Git Diff Modals (used on mobile / when parent doesn't supply workbench callbacks) */}
      {inlineFileModal && activeMachineId && (
        <FileViewerModal
          client={client}
          machineId={activeMachineId}
          projectPath={inlineFileModal.projectPath}
          initialPath={inlineFileModal.filePath}
          highlightStart={inlineFileModal.highlightStart}
          highlightEnd={inlineFileModal.highlightEnd}
          onClose={() => setInlineFileModal(null)}
        />
      )}
      {inlineDiffModal && activeMachineId && (
        <GitDiffModal
          client={client}
          machineId={activeMachineId}
          projectPath={inlineDiffModal.projectPath}
          onClose={() => setInlineDiffModal(null)}
        />
      )}
    </div>
  );
}
