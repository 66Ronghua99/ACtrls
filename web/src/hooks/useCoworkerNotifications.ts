import { useCallback, useEffect, useRef, useState } from "react";
import {
  EventCoworkerRosterUpdated,
  EventWorkroomMemberStatus,
  EventWorkroomMessage,
  EventWorkroomUpdated,
  type HydraClient,
  type WireFrame,
  type WorkroomSummary,
  type WorkroomUpdatedEvent,
} from "@hydra/protocol";

export function countNeedsBossWorkrooms(
  rooms: ReadonlyArray<Pick<WorkroomSummary, "status" | "needs_owner_attention">>
): number {
  let count = 0;
  for (const room of rooms) {
    if (room.status !== "archived" && Boolean(room.needs_owner_attention)) {
      count += 1;
    }
  }
  return count;
}

export function buildAttentionMapFromWorkrooms(
  rooms: ReadonlyArray<Pick<WorkroomSummary, "id" | "status" | "needs_owner_attention">>
): Record<string, boolean> {
  const next: Record<string, boolean> = {};
  for (const room of rooms) {
    if (room.status !== "archived" && Boolean(room.needs_owner_attention)) {
      next[room.id] = true;
    }
  }
  return next;
}

export function applyWorkroomUpdatedAttentionMap(
  prev: Readonly<Record<string, boolean>>,
  room: Pick<WorkroomSummary, "id" | "status" | "needs_owner_attention">
): Record<string, boolean> {
  if (!room.id) return { ...prev };
  const needsBoss = room.status !== "archived" && Boolean(room.needs_owner_attention);
  const had = Boolean(prev[room.id]);
  if (needsBoss === had) {
    return { ...prev };
  }
  const next: Record<string, boolean> = { ...prev };
  if (needsBoss) {
    next[room.id] = true;
  } else {
    delete next[room.id];
  }
  return next;
}

export function countAttentionMap(map: Readonly<Record<string, boolean>>): number {
  let count = 0;
  for (const val of Object.values(map)) {
    if (val) count += 1;
  }
  return count;
}

/**
 * Anti-noise contract: routine internal coworker messages, member status pulses,
 * and roster updates NEVER increment owner badges or fire toasts.
 * Only `workroom.updated` frames carrying `needs_owner_attention` may update the badge.
 */
export function isCoworkerBadgeEvent(action?: string): boolean {
  return action === EventWorkroomUpdated;
}

export function isCoworkerAntiNoiseIgnoredEvent(action?: string): boolean {
  return (
    action === EventWorkroomMessage ||
    action === EventWorkroomMemberStatus ||
    action === EventCoworkerRosterUpdated
  );
}

export function applyCoworkerWireFrameToAttentionState(
  prevByMachine: Readonly<Record<string, Record<string, boolean>>>,
  frame: WireFrame
): {
  changed: boolean;
  machineId?: string;
  nextByMachine: Record<string, Record<string, boolean>>;
  nextCount?: number;
} {
  if (frame.type !== "event") {
    return { changed: false, nextByMachine: { ...prevByMachine } };
  }
  if (isCoworkerAntiNoiseIgnoredEvent(frame.action) || !isCoworkerBadgeEvent(frame.action)) {
    return { changed: false, nextByMachine: { ...prevByMachine } };
  }
  const payload = frame.payload as WorkroomUpdatedEvent | undefined;
  const room = payload?.workroom;
  const machineId = payload?.machine_id || frame.machine_id;
  if (!machineId || !room || !room.id) {
    return { changed: false, nextByMachine: { ...prevByMachine } };
  }

  const prevMap = prevByMachine[machineId] ?? {};
  const prevCount = countAttentionMap(prevMap);
  const nextMap = applyWorkroomUpdatedAttentionMap(prevMap, room);
  const nextCount = countAttentionMap(nextMap);

  const nextByMachine: Record<string, Record<string, boolean>> = {
    ...prevByMachine,
    [machineId]: nextMap,
  };
  return {
    changed: nextCount !== prevCount || Object.keys(nextMap).length !== Object.keys(prevMap).length,
    machineId,
    nextByMachine,
    nextCount,
  };
}

export function pruneCoworkersNeedsBossByValidMachines(
  prev: Record<string, number>,
  validIds: ReadonlySet<string>
): Record<string, number> {
  let changed = false;
  const next: Record<string, number> = {};
  for (const [id, count] of Object.entries(prev)) {
    if (validIds.has(id)) {
      next[id] = count;
    } else {
      changed = true;
    }
  }
  return changed ? next : prev;
}

export interface UseCoworkerNotificationsOptions {
  client: HydraClient;
  authenticated: boolean;
  activeMachineId: string | null;
  activeMachineOnline: boolean;
  syncGeneration: number;
}

export interface UseCoworkerNotificationsResult {
  coworkersNeedsBossByMachine: Record<string, number>;
  refreshMachineNeedsBoss: (machineId: string) => Promise<void>;
  handleCoworkersNeedsBossCountChange: (
    machineId: string,
    count: number,
    rooms?: ReadonlyArray<Pick<WorkroomSummary, "id" | "status" | "needs_owner_attention">>
  ) => void;
  pruneRemovedMachines: (validIds: ReadonlySet<string>) => void;
  reset: () => void;
}

export function useCoworkerNotifications(
  options: UseCoworkerNotificationsOptions
): UseCoworkerNotificationsResult {
  const { client, authenticated, activeMachineId, activeMachineOnline, syncGeneration } = options;

  const [coworkersNeedsBossByMachine, setCoworkersNeedsBossByMachine] = useState<
    Record<string, number>
  >({});

  const epochRef = useRef(0);
  const reqSeqRef = useRef<Record<string, number>>({});
  const attentionByMachineRef = useRef<Record<string, Record<string, boolean>>>({});

  const reset = useCallback(() => {
    epochRef.current += 1;
    reqSeqRef.current = {};
    attentionByMachineRef.current = {};
    setCoworkersNeedsBossByMachine({});
  }, []);

  useEffect(() => {
    return () => {
      epochRef.current += 1;
    };
  }, []);

  const refreshMachineNeedsBoss = useCallback(
    async (machineId: string) => {
      if (!machineId) return;
      const epoch = epochRef.current;
      const seq = (reqSeqRef.current[machineId] ?? 0) + 1;
      reqSeqRef.current[machineId] = seq;
      try {
        const resp = await client.listWorkrooms(machineId, { include_archived: false });
        if (epoch !== epochRef.current || seq !== reqSeqRef.current[machineId]) {
          return;
        }
        if (resp.error || !resp.payload) return;
        const rooms = resp.payload.workrooms ?? [];
        const map = buildAttentionMapFromWorkrooms(rooms);
        attentionByMachineRef.current[machineId] = map;
        const count = countAttentionMap(map);
        setCoworkersNeedsBossByMachine((prev) =>
          prev[machineId] === count ? prev : { ...prev, [machineId]: count }
        );
      } catch {
        // Fail silently on transient offline/RPC errors
      }
    },
    [client]
  );

  const handleCoworkersNeedsBossCountChange = useCallback(
    (
      machineId: string,
      count: number,
      rooms?: ReadonlyArray<Pick<WorkroomSummary, "id" | "status" | "needs_owner_attention">>
    ) => {
      if (!machineId) return;
      reqSeqRef.current[machineId] = (reqSeqRef.current[machineId] ?? 0) + 1;
      let resolvedCount = Math.max(0, Math.floor(count));
      if (rooms) {
        const map = buildAttentionMapFromWorkrooms(rooms);
        attentionByMachineRef.current[machineId] = map;
        resolvedCount = countAttentionMap(map);
      }
      setCoworkersNeedsBossByMachine((prev) =>
        prev[machineId] === resolvedCount ? prev : { ...prev, [machineId]: resolvedCount }
      );
    },
    []
  );

  const pruneRemovedMachines = useCallback((validIds: ReadonlySet<string>) => {
    for (const id of Object.keys(reqSeqRef.current)) {
      if (!validIds.has(id)) {
        delete reqSeqRef.current[id];
      }
    }
    for (const id of Object.keys(attentionByMachineRef.current)) {
      if (!validIds.has(id)) {
        delete attentionByMachineRef.current[id];
      }
    }
    setCoworkersNeedsBossByMachine((prev) =>
      pruneCoworkersNeedsBossByValidMachines(prev, validIds)
    );
  }, []);

  // Subscribe to WS events for real-time anti-noise badge updates
  useEffect(() => {
    if (!authenticated) return;
    return client.subscribeEvent((frame) => {
      const result = applyCoworkerWireFrameToAttentionState(
        attentionByMachineRef.current,
        frame
      );
      if (!result.machineId) return;
      attentionByMachineRef.current = result.nextByMachine;
      if (result.nextCount !== undefined) {
        const mid = result.machineId;
        const count = result.nextCount;
        setCoworkersNeedsBossByMachine((prev) =>
          prev[mid] === count ? prev : { ...prev, [mid]: count }
        );
      }
    });
  }, [client, authenticated]);

  // Initial & reconnect fetch for active machine
  useEffect(() => {
    if (!authenticated || !activeMachineId || !activeMachineOnline) return;
    void refreshMachineNeedsBoss(activeMachineId);
  }, [authenticated, activeMachineId, activeMachineOnline, syncGeneration, refreshMachineNeedsBoss]);

  return {
    coworkersNeedsBossByMachine,
    refreshMachineNeedsBoss,
    handleCoworkersNeedsBossCountChange,
    pruneRemovedMachines,
    reset,
  };
}
