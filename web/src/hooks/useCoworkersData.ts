import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  EventCoworkerDraftJobUpdated,
  EventCoworkerRosterUpdated,
  EventWorkroomMemberStatus,
  EventWorkroomMessage,
  EventWorkroomUpdated,
  type CoworkerDraftJob,
  type CoworkerDraftJobEvent,
  type CoworkerRosterUpdatedEvent,
  type CoworkerSummary,
  type CoworkerTemplate,
  type CreateWorkroomResponse,
  type HydraClient,
  type PostWorkroomMessageResponse,
  type WireFrame,
  type WorkroomMemberStatusEvent,
  type WorkroomMessage,
  type WorkroomMessageEvent,
  type WorkroomSummary,
  type WorkroomUpdatedEvent,
} from "@hydra/protocol";
import {
  appendUniqueWorkroomMessage,
  applyMemberStatusToWorkroom,
  applyWorkroomMessageToList,
  markRoomMessageSeen,
  mergePostMessageWorkroomSnapshot,
  mergeWorkroomInList,
} from "../components/coworkers/coworkersState.js";
import { groupWorkroomsByAttention } from "../components/coworkers/coworkerUtils.js";
import { countNeedsBossWorkrooms } from "./useCoworkerNotifications.js";

export function pickDefaultWorkroomId(
  prevSelectedId: string | null,
  nextRooms: ReadonlyArray<WorkroomSummary>
): string | null {
  if (prevSelectedId && nextRooms.some((r) => r.id === prevSelectedId)) {
    return prevSelectedId;
  }
  const ordered = groupWorkroomsByAttention(nextRooms);
  return (
    ordered.needsBoss[0]?.id ??
    ordered.active[0]?.id ??
    ordered.pausedArchived[0]?.id ??
    null
  );
}

export function mergeOlderWorkroomMessages(
  prev: ReadonlyArray<WorkroomMessage>,
  older: ReadonlyArray<WorkroomMessage>
): WorkroomMessage[] {
  const seen = new Set(prev.map((m) => m.id));
  const merged = [...older.filter((m) => !seen.has(m.id)), ...prev];
  return merged.sort((a, b) => a.id - b.id);
}

export function upsertDraftJobInList(
  prev: ReadonlyArray<CoworkerDraftJob>,
  job: CoworkerDraftJob,
  removed = false
): CoworkerDraftJob[] {
  const without = prev.filter((item) => item.job_id !== job.job_id);
  if (removed || job.status === "cancelled" || job.status === "completed") {
    return without;
  }
  return [job, ...without].sort((a, b) => b.started_at - a.started_at);
}

export interface CoworkersEventHandlers {
  getSelectedWorkroomId: () => string | null;
  seenMessageIdsByRoom: Map<string, Set<number>>;
  markWorkroomsInitialized: (machineId: string) => void;
  setCoworkers: (coworkers: CoworkerSummary[]) => void;
  setDraftJobs?: (updater: (prev: CoworkerDraftJob[]) => CoworkerDraftJob[]) => void;
  onDraftJobCompleted?: (coworker: CoworkerSummary) => void;
  setWorkrooms: (updater: (prev: WorkroomSummary[]) => WorkroomSummary[]) => void;
  setSelectedWorkroomDetail: (
    updater:
      | WorkroomSummary
      | null
      | ((prev: WorkroomSummary | null) => WorkroomSummary | null)
  ) => void;
  setMessages: (updater: (prev: WorkroomMessage[]) => WorkroomMessage[]) => void;
}

export function dispatchCoworkersEventFrame(
  frame: WireFrame,
  activeMachineId: string,
  handlers: CoworkersEventHandlers
): boolean {
  if (frame.type !== "event") return false;
  const frameMachineId =
    (frame.payload as { machine_id?: string } | undefined)?.machine_id || frame.machine_id;
  if (frameMachineId && frameMachineId !== activeMachineId) return false;

  if (frame.action === EventCoworkerRosterUpdated) {
    const payload = frame.payload as CoworkerRosterUpdatedEvent | undefined;
    if (payload?.coworkers) {
      handlers.setCoworkers(payload.coworkers);
      return true;
    }
    return false;
  }

  if (frame.action === EventCoworkerDraftJobUpdated) {
    const payload = frame.payload as CoworkerDraftJobEvent | undefined;
    if (!payload?.job?.job_id) return false;
    handlers.setDraftJobs?.((prev) =>
      upsertDraftJobInList(prev, payload.job, Boolean(payload.removed))
    );
    if (payload.job.status === "completed" && payload.job.coworker) {
      handlers.onDraftJobCompleted?.(payload.job.coworker);
    }
    return true;
  }

  if (frame.action === EventWorkroomUpdated) {
    const payload = frame.payload as WorkroomUpdatedEvent | undefined;
    if (!payload?.workroom) return false;
    const updatedRoom = payload.workroom;
    handlers.markWorkroomsInitialized(activeMachineId);
    handlers.setWorkrooms((prev) => mergeWorkroomInList(prev, updatedRoom));
    if (handlers.getSelectedWorkroomId() === updatedRoom.id) {
      handlers.setSelectedWorkroomDetail(updatedRoom);
    }
    return true;
  }

  if (frame.action === EventWorkroomMessage) {
    const payload = frame.payload as WorkroomMessageEvent | undefined;
    if (!payload?.message || !payload.room_id) return false;
    const isNewMessage = markRoomMessageSeen(
      handlers.seenMessageIdsByRoom,
      payload.room_id,
      payload.message.id
    );
    if (handlers.getSelectedWorkroomId() === payload.room_id) {
      handlers.setMessages((prev) => appendUniqueWorkroomMessage(prev, payload.message));
    }
    handlers.setWorkrooms((prev) =>
      applyWorkroomMessageToList(prev, payload.room_id, payload.message, isNewMessage)
    );
    return true;
  }

  if (frame.action === EventWorkroomMemberStatus) {
    const payload = frame.payload as WorkroomMemberStatusEvent | undefined;
    if (!payload?.room_id || !payload.member?.coworker_id) return false;
    handlers.setWorkrooms((prev) => prev.map((r) => applyMemberStatusToWorkroom(r, payload)));
    handlers.setSelectedWorkroomDetail((prev) =>
      prev ? applyMemberStatusToWorkroom(prev, payload) : prev
    );
    return true;
  }

  return false;
}

export interface CoworkersLoadRefs {
  unmountedRef: { current: boolean };
  loadAllSeqRef: { current: number };
  loadRoomSeqRef: { current: number };
  loadMoreSeqRef: { current: number };
  selectedWorkroomIdRef: { current: string | null };
  workroomsInitializedForMachineRef: { current: string | null };
}

export async function fetchCoworkersSnapshot(opts: {
  client: Pick<HydraClient, "listWorkrooms" | "listCoworkers">;
  activeMachineId: string;
  isOnline: boolean;
  refs: Pick<
    CoworkersLoadRefs,
    "unmountedRef" | "loadAllSeqRef" | "workroomsInitializedForMachineRef"
  >;
  setLoading: (loading: boolean) => void;
  setError: (err: string) => void;
  setWorkrooms: (rooms: WorkroomSummary[]) => void;
  setSelectedWorkroomId: (updater: (prev: string | null) => string | null) => void;
  setCoworkers: (coworkers: CoworkerSummary[]) => void;
  setTemplates: (templates: CoworkerTemplate[]) => void;
  setDraftJobs?: (jobs: CoworkerDraftJob[]) => void;
}): Promise<void> {
  const {
    client,
    activeMachineId,
    isOnline,
    refs,
    setLoading,
    setError,
    setWorkrooms,
    setSelectedWorkroomId,
    setCoworkers,
    setTemplates,
    setDraftJobs,
  } = opts;
  const seq = ++refs.loadAllSeqRef.current;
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
    if (refs.unmountedRef.current || refs.loadAllSeqRef.current !== seq) return;
    if (roomsResp.error) {
      setError(roomsResp.error.message);
    } else if (roomsResp.payload) {
      const nextRooms = roomsResp.payload.workrooms ?? [];
      refs.workroomsInitializedForMachineRef.current = activeMachineId;
      setWorkrooms(nextRooms);
      setSelectedWorkroomId((prev) => pickDefaultWorkroomId(prev, nextRooms));
    }
    if (!rosterResp.error && rosterResp.payload) {
      setCoworkers(rosterResp.payload.coworkers ?? []);
      if (rosterResp.payload.templates) {
        setTemplates(rosterResp.payload.templates);
      }
      setDraftJobs?.(rosterResp.payload.draft_jobs ?? []);
    }
  } catch (e: unknown) {
    if (refs.unmountedRef.current || refs.loadAllSeqRef.current !== seq) return;
    setError(e instanceof Error ? e.message : "Failed to load coworkers");
  } finally {
    if (!refs.unmountedRef.current && refs.loadAllSeqRef.current === seq) {
      setLoading(false);
    }
  }
}

export async function fetchWorkroomDetail(opts: {
  client: Pick<HydraClient, "getWorkroom">;
  activeMachineId: string;
  isOnline: boolean;
  roomId: string;
  refs: Pick<
    CoworkersLoadRefs,
    | "unmountedRef"
    | "loadRoomSeqRef"
    | "loadMoreSeqRef"
    | "selectedWorkroomIdRef"
    | "workroomsInitializedForMachineRef"
  >;
  recordSeenMessages: (roomId: string, list: ReadonlyArray<Pick<WorkroomMessage, "id">>) => void;
  setLoadingRoom: (loading: boolean) => void;
  setLoadingMoreMessages: (loading: boolean) => void;
  setRoomActionErr: (err: string) => void;
  setSelectedWorkroomDetail: (room: WorkroomSummary | null) => void;
  setMessages: (messages: WorkroomMessage[]) => void;
  setHasMoreMessages: (hasMore: boolean) => void;
  setWorkrooms: (updater: (prev: WorkroomSummary[]) => WorkroomSummary[]) => void;
}): Promise<void> {
  const {
    client,
    activeMachineId,
    isOnline,
    roomId,
    refs,
    recordSeenMessages,
    setLoadingRoom,
    setLoadingMoreMessages,
    setRoomActionErr,
    setSelectedWorkroomDetail,
    setMessages,
    setHasMoreMessages,
    setWorkrooms,
  } = opts;
  const seq = ++refs.loadRoomSeqRef.current;
  refs.loadMoreSeqRef.current += 1;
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
      refs.unmountedRef.current ||
      refs.loadRoomSeqRef.current !== seq ||
      refs.selectedWorkroomIdRef.current !== roomId
    ) {
      return;
    }
    if (resp.error) {
      setRoomActionErr(resp.error.message);
    } else if (resp.payload) {
      const loadedMsgs = resp.payload.messages ?? [];
      recordSeenMessages(roomId, loadedMsgs);
      refs.workroomsInitializedForMachineRef.current = activeMachineId;
      setSelectedWorkroomDetail(resp.payload.workroom);
      setMessages(loadedMsgs);
      setHasMoreMessages(Boolean(resp.payload.has_more));
      setWorkrooms((prev) => mergeWorkroomInList(prev, resp.payload!.workroom));
    }
  } catch (e: unknown) {
    if (
      refs.unmountedRef.current ||
      refs.loadRoomSeqRef.current !== seq ||
      refs.selectedWorkroomIdRef.current !== roomId
    ) {
      return;
    }
    setRoomActionErr(e instanceof Error ? e.message : "Failed to load workroom");
  } finally {
    if (
      !refs.unmountedRef.current &&
      refs.loadRoomSeqRef.current === seq &&
      refs.selectedWorkroomIdRef.current === roomId
    ) {
      setLoadingRoom(false);
    }
  }
}

export async function fetchOlderWorkroomMessages(opts: {
  client: Pick<HydraClient, "getWorkroom">;
  activeMachineId: string;
  roomId: string | null;
  loadingMoreMessages: boolean;
  messages: ReadonlyArray<WorkroomMessage>;
  refs: Pick<CoworkersLoadRefs, "unmountedRef" | "loadMoreSeqRef" | "selectedWorkroomIdRef">;
  recordSeenMessages: (roomId: string, list: ReadonlyArray<Pick<WorkroomMessage, "id">>) => void;
  setLoadingMoreMessages: (loading: boolean) => void;
  setMessages: (updater: (prev: WorkroomMessage[]) => WorkroomMessage[]) => void;
  setHasMoreMessages: (hasMore: boolean) => void;
}): Promise<void> {
  const {
    client,
    activeMachineId,
    roomId,
    loadingMoreMessages,
    messages,
    refs,
    recordSeenMessages,
    setLoadingMoreMessages,
    setMessages,
    setHasMoreMessages,
  } = opts;
  if (!activeMachineId || !roomId || loadingMoreMessages || messages.length === 0) {
    return;
  }
  const oldestId = messages[0]?.id;
  if (!oldestId) return;
  const seq = ++refs.loadMoreSeqRef.current;
  setLoadingMoreMessages(true);
  try {
    const resp = await client.getWorkroom(activeMachineId, {
      room_id: roomId,
      before_msg_id: oldestId,
      limit: 80,
    });
    if (
      refs.unmountedRef.current ||
      refs.loadMoreSeqRef.current !== seq ||
      refs.selectedWorkroomIdRef.current !== roomId
    ) {
      return;
    }
    if (!resp.error && resp.payload) {
      const older = resp.payload.messages ?? [];
      recordSeenMessages(roomId, older);
      setMessages((prev) => mergeOlderWorkroomMessages(prev, older));
      setHasMoreMessages(Boolean(resp.payload.has_more));
    }
  } finally {
    if (
      !refs.unmountedRef.current &&
      refs.loadMoreSeqRef.current === seq &&
      refs.selectedWorkroomIdRef.current === roomId
    ) {
      setLoadingMoreMessages(false);
    }
  }
}

export interface UseCoworkersDataOptions {
  client: HydraClient;
  activeMachineId: string;
  isOnline: boolean;
  syncGeneration: number;
  onNeedsBossCountChange?: (
    machineId: string,
    count: number,
    rooms?: ReadonlyArray<WorkroomSummary>
  ) => void;
  onDraftJobCompleted?: (coworker: CoworkerSummary) => void;
  initialWorkrooms?: WorkroomSummary[];
  initialCoworkers?: CoworkerSummary[];
  initialSelectedWorkroomId?: string | null;
  initialMessages?: WorkroomMessage[];
}

export function useCoworkersData({
  client,
  activeMachineId,
  isOnline,
  syncGeneration,
  onNeedsBossCountChange,
  onDraftJobCompleted,
  initialWorkrooms,
  initialCoworkers,
  initialSelectedWorkroomId,
  initialMessages,
}: UseCoworkersDataOptions) {
  const [workrooms, setWorkrooms] = useState<WorkroomSummary[]>(initialWorkrooms ?? []);
  const [coworkers, setCoworkers] = useState<CoworkerSummary[]>(initialCoworkers ?? []);
  const [templates, setTemplates] = useState<CoworkerTemplate[]>([]);
  const [draftJobs, setDraftJobs] = useState<CoworkerDraftJob[]>([]);
  const [loading, setLoading] = useState(
    initialWorkrooms === undefined && initialCoworkers === undefined
  );
  const [error, setError] = useState("");
  const [roomActionErr, setRoomActionErr] = useState("");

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

  const onNeedsBossCountChangeRef = useRef(onNeedsBossCountChange);
  onNeedsBossCountChangeRef.current = onNeedsBossCountChange;
  const onDraftJobCompletedRef = useRef(onDraftJobCompleted);
  onDraftJobCompletedRef.current = onDraftJobCompleted;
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
    await fetchCoworkersSnapshot({
      client,
      activeMachineId,
      isOnline,
      refs: {
        unmountedRef,
        loadAllSeqRef,
        workroomsInitializedForMachineRef,
      },
      setLoading,
      setError,
      setWorkrooms,
      setSelectedWorkroomId,
      setCoworkers,
      setTemplates,
      setDraftJobs,
    });
  }, [client, activeMachineId, isOnline]);

  const loadWorkroomDetail = useCallback(
    async (roomId: string) => {
      await fetchWorkroomDetail({
        client,
        activeMachineId,
        isOnline,
        roomId,
        refs: {
          unmountedRef,
          loadRoomSeqRef,
          loadMoreSeqRef,
          selectedWorkroomIdRef,
          workroomsInitializedForMachineRef,
        },
        recordSeenMessages,
        setLoadingRoom,
        setLoadingMoreMessages,
        setRoomActionErr,
        setSelectedWorkroomDetail,
        setMessages,
        setHasMoreMessages,
        setWorkrooms,
      });
    },
    [client, activeMachineId, isOnline, recordSeenMessages]
  );

  const handleLoadMoreMessages = useCallback(async () => {
    await fetchOlderWorkroomMessages({
      client,
      activeMachineId,
      roomId: selectedWorkroomId,
      loadingMoreMessages,
      messages,
      refs: {
        unmountedRef,
        loadMoreSeqRef,
        selectedWorkroomIdRef,
      },
      recordSeenMessages,
      setLoadingMoreMessages,
      setMessages,
      setHasMoreMessages,
    });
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

  // Real-time WebSocket subscriptions
  useEffect(() => {
    if (!activeMachineId) return;
    return client.subscribeEvent((frame) => {
      dispatchCoworkersEventFrame(frame, activeMachineId, {
        getSelectedWorkroomId: () => selectedWorkroomIdRef.current,
        seenMessageIdsByRoom: seenMessageIdsByRoomRef.current,
        markWorkroomsInitialized: (machineId) => {
          workroomsInitializedForMachineRef.current = machineId;
        },
        setCoworkers,
        setDraftJobs,
        onDraftJobCompleted: (coworker) => {
          onDraftJobCompletedRef.current?.(coworker);
        },
        setWorkrooms,
        setSelectedWorkroomDetail,
        setMessages,
      });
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
        const incoming = resp.workroom;
        workroomsInitializedForMachineRef.current = activeMachineId;
        setWorkrooms((prev) => {
          const existing = prev.find((r) => r.id === incoming.id);
          return mergeWorkroomInList(
            prev,
            mergePostMessageWorkroomSnapshot(existing, incoming)
          );
        });
        if (selectedWorkroomIdRef.current === incoming.id) {
          setSelectedWorkroomDetail((prev) =>
            mergePostMessageWorkroomSnapshot(prev, incoming)
          );
        }
      }
    },
    [activeMachineId]
  );

  const handleWorkroomCreated = useCallback(
    (resp: CreateWorkroomResponse) => {
      if (!resp.workroom) return;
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
    },
    [activeMachineId]
  );

  const selectWorkroom = useCallback((roomId: string) => {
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
  }, []);

  return {
    workrooms,
    coworkers,
    setCoworkers,
    templates,
    draftJobs,
    setDraftJobs,
    loading,
    error,
    setError,
    roomActionErr,
    setRoomActionErr,
    selectedWorkroomId,
    selectedWorkroom,
    messages,
    hasMoreMessages,
    loadingRoom,
    loadingMoreMessages,
    groupedWorkrooms,
    needsBossCount,
    untrustedCoworkerCount,
    loadAll,
    loadWorkroomDetail,
    handleLoadMoreMessages,
    handleWorkroomUpdated,
    handleMessagePosted,
    handleWorkroomCreated,
    selectWorkroom,
  };
}
