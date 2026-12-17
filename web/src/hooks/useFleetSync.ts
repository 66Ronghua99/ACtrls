import { useCallback, useEffect, useRef, useState } from "react";
import {
  EventSessionQueueUpdated,
  type HydraClient,
  type MachineInfo,
  type SessionQueueUpdatedEvent,
  type SessionReboundEvent,
  type SessionSummary,
  type WireFrame,
} from "@hydra/protocol";
import { classifyGlobalTaskEvent } from "../components/tasks/tasksUtils.js";
import { patchSessionsQueueCount } from "../utils/promptQueue.js";
import { sessionCompositeKey } from "../views/sorting.js";

export interface StreamMachineCapabilities {
  tmux_available?: boolean;
  tasks_needs_you?: number;
}

export interface ReboundEventState {
  oldKey: string;
  next: SessionSummary;
  seq: number;
}

export interface QueueCountUpdate {
  machineId: string;
  agentType: string;
  sessionId: string;
  queuedPromptCount: number;
}

export function isFullSessionSummary(v: unknown): v is SessionSummary {
  if (!v || typeof v !== "object") return false;
  const o = v as Record<string, unknown>;
  return (
    typeof o.session_id === "string" &&
    o.session_id.length > 0 &&
    typeof o.agent_type === "string" &&
    o.agent_type.length > 0 &&
    typeof o.project_id === "string" &&
    typeof o.status === "string" &&
    typeof o.last_content_seq === "number"
  );
}

/**
 * Preserve runtime capabilities (mode, tmux_available) from previous machine
 * snapshots while streaming fresh summaries so toggles never flicker off.
 */
export function mergeMachineCapabilities(
  incoming: ReadonlyArray<MachineInfo>,
  previous: ReadonlyArray<MachineInfo>
): MachineInfo[] {
  const prevByID = new Map(previous.map((m) => [m.machine_id, m]));
  return incoming.map((m) => {
    const prev = prevByID.get(m.machine_id);
    if (!prev || !m.online) return m;
    return {
      ...m,
      mode: m.mode ?? prev.mode,
      tmux_available: m.tmux_available ?? prev.tmux_available,
    };
  });
}

export function reduceSessionUpdated(
  prev: Record<string, SessionSummary[]>,
  frameMachineId: string | undefined,
  payload: unknown
): { next: Record<string, SessionSummary[]>; handled: boolean } {
  if (isFullSessionSummary(payload)) {
    const targetMachineId = payload.machine_id || frameMachineId;
    if (!targetMachineId) return { next: prev, handled: false };
    const normalized: SessionSummary = { ...payload, machine_id: targetMachineId };
    const list = prev[targetMachineId] ?? [];
    const idx = list.findIndex(
      (item) =>
        item.agent_type === normalized.agent_type && item.session_id === normalized.session_id
    );
    const nextList =
      idx >= 0
        ? list.map((item, i) => (i === idx ? normalized : item))
        : [normalized, ...list];
    return { next: { ...prev, [targetMachineId]: nextList }, handled: true };
  }
  if (payload && typeof payload === "object" && frameMachineId) {
    const patch = payload as {
      agent_type?: unknown;
      session_id?: unknown;
      pinned?: unknown;
    };
    if (
      typeof patch.agent_type === "string" &&
      typeof patch.session_id === "string" &&
      typeof patch.pinned === "boolean"
    ) {
      const list = prev[frameMachineId];
      const exists = Boolean(
        list?.some(
          (item) => item.agent_type === patch.agent_type && item.session_id === patch.session_id
        )
      );
      if (!exists || !list) return { next: prev, handled: false };
      return {
        next: {
          ...prev,
          [frameMachineId]: list.map((item) =>
            item.agent_type === patch.agent_type && item.session_id === patch.session_id
              ? { ...item, pinned: patch.pinned as boolean }
              : item
          ),
        },
        handled: true,
      };
    }
  }
  return { next: prev, handled: false };
}

export function reduceMachineStatus(
  prev: MachineInfo[],
  frameMachineId: string | undefined,
  payload: unknown
): { next: MachineInfo[]; handled: boolean; cameOnline: boolean } {
  if (!payload || typeof payload !== "object") {
    return { next: prev, handled: false, cameOnline: false };
  }
  const p = payload as { machine_id?: unknown; online?: unknown; mode?: unknown };
  const targetId =
    typeof p.machine_id === "string" && p.machine_id ? p.machine_id : frameMachineId;
  if (!targetId) {
    return { next: prev, handled: false, cameOnline: false };
  }
  const hasOnline = typeof p.online === "boolean";
  const hasMode = p.mode === "control" || p.mode === "readonly";
  if (!hasOnline && !hasMode) {
    return { next: prev, handled: false, cameOnline: false };
  }
  const next = prev.map((m) =>
    m.machine_id === targetId
      ? {
          ...m,
          ...(hasOnline ? { online: p.online as boolean } : {}),
          ...(hasMode ? { mode: p.mode as "control" | "readonly" } : {}),
        }
      : m
  );
  return { next, handled: true, cameOnline: hasOnline && p.online === true };
}

export function reduceSessionRebound(
  prev: Record<string, SessionSummary[]>,
  oldSessionKey: string,
  nextSummary: SessionSummary
): Record<string, SessionSummary[]> {
  const newKey = sessionCompositeKey(nextSummary);
  const machineId = nextSummary.machine_id;
  const existing = prev[machineId] ?? [];
  const filtered = existing.filter(
    (s) => sessionCompositeKey(s) !== oldSessionKey && sessionCompositeKey(s) !== newKey
  );
  return {
    ...prev,
    [machineId]: [nextSummary, ...filtered],
  };
}

export interface FleetSyncSessionDeps {
  client: Pick<HydraClient, "loadCachedSnapshot" | "connectWS">;
  getSessions: () => Record<string, SessionSummary[]>;
  applyCachedSnapshot: (cached: {
    machines: MachineInfo[];
    sessions_by_machine: Record<string, SessionSummary[]>;
  }) => void;
  refreshAll: () => Promise<void>;
  scheduleRefresh: () => void;
  incrementSyncGeneration: () => void;
  applySessionUpdatedEvent: (frameMachineId: string | undefined, payload: unknown) => boolean;
  applyMachineStatusEvent: (frameMachineId: string | undefined, payload: unknown) => boolean;
  applySessionQueueUpdatedEvent: (frameMachineId: string | undefined, payload: unknown) => void;
  handleSessionRebound: (oldSessionKey: string, nextSummary: SessionSummary) => void;
  onTaskNeedsYouEvent?: (machineId: string, frame: WireFrame) => void;
  onStopCleanup: () => void;
  reconcileIntervalMs?: number;
}

/**
 * Starts the active fleet WebSocket, cache hydration, visibility/online listeners,
 * and periodic reconciliation timer, returning an idempotent teardown closure.
 */
export function startFleetSyncSession(deps: FleetSyncSessionDeps): () => void {
  let cancelled = false;

  void (async () => {
    try {
      const cached = await deps.client.loadCachedSnapshot();
      if (!cancelled && cached) {
        deps.applyCachedSnapshot(cached);
      }
    } catch {
      // ignore cache read errors
    }
    if (!cancelled) {
      void deps.refreshAll();
    }
  })();

  const triggerFullResync = () => {
    if (cancelled) return;
    deps.incrementSyncGeneration();
    void deps.refreshAll();
  };

  const disconnect = deps.client.connectWS(
    (frame) => {
      if (cancelled) return;
      if (frame.type !== "event") return;
      if (frame.action === "session.updated") {
        if (deps.applySessionUpdatedEvent(frame.machine_id, frame.payload)) {
          return;
        }
      } else if (frame.action === "session.rebound") {
        const ev = frame.payload as Partial<SessionReboundEvent> | undefined;
        if (
          ev &&
          typeof ev.machine_id === "string" &&
          typeof ev.agent_type === "string" &&
          typeof ev.old_session_id === "string" &&
          ev.summary &&
          typeof ev.summary.session_id === "string"
        ) {
          const oldKey = `${ev.machine_id}:${ev.agent_type}:${ev.old_session_id}`;
          deps.handleSessionRebound(oldKey, ev.summary);
          return;
        }
      } else if (frame.action === "machine.status") {
        const cameOnline = deps.applyMachineStatusEvent(frame.machine_id, frame.payload);
        if (!cameOnline) {
          return;
        }
      } else if (frame.action === EventSessionQueueUpdated) {
        deps.applySessionQueueUpdatedEvent(frame.machine_id, frame.payload);
        return;
      } else if (
        frame.action === "session.live_update" ||
        frame.action === "session.interaction_requested" ||
        frame.action === "session.interaction_resolved" ||
        frame.action === "system.fleet_update"
      ) {
        // Delivered directly to active view/modal subscribers via client.subscribeEvent;
        // avoid redundant full refreshes on high-frequency progress frames.
        return;
      } else if (frame.action === "session.turn_completed") {
        // session.updated already delivered the state transition; only fallback-refresh
        // if the session is not yet present locally.
        const p = frame.payload as { agent_type?: string; session_id?: string } | undefined;
        const mid = frame.machine_id;
        if (
          mid &&
          p?.agent_type &&
          p?.session_id &&
          (deps.getSessions()[mid] ?? []).some(
            (s) => s.agent_type === p.agent_type && s.session_id === p.session_id
          )
        ) {
          return;
        }
      } else {
        const globalTaskEvent = classifyGlobalTaskEvent(frame.action);
        if (globalTaskEvent === "ignore") {
          return;
        }
        if (globalTaskEvent === "needs_you_refresh") {
          const targetMachineId =
            frame.machine_id ||
            (frame.payload &&
            typeof frame.payload === "object" &&
            typeof (frame.payload as { machine_id?: unknown }).machine_id === "string"
              ? (frame.payload as { machine_id: string }).machine_id
              : "");
          deps.onTaskNeedsYouEvent?.(targetMachineId, frame);
          return;
        }
      }
      deps.scheduleRefresh();
    },
    triggerFullResync
  );

  const onVisibilityChange = () => {
    if (typeof document !== "undefined" && document.visibilityState === "visible") {
      triggerFullResync();
    }
  };
  const onOnline = () => {
    triggerFullResync();
  };
  if (typeof document !== "undefined") {
    document.addEventListener("visibilitychange", onVisibilityChange);
  }
  if (typeof window !== "undefined") {
    window.addEventListener("online", onOnline);
  }

  const reconcileTimer = setInterval(() => {
    if (cancelled) return;
    if (typeof document === "undefined" || document.visibilityState === "visible") {
      void deps.refreshAll();
    }
  }, deps.reconcileIntervalMs ?? 30_000);

  return () => {
    if (cancelled) return;
    cancelled = true;
    disconnect();
    clearInterval(reconcileTimer);
    if (typeof document !== "undefined") {
      document.removeEventListener("visibilitychange", onVisibilityChange);
    }
    if (typeof window !== "undefined") {
      window.removeEventListener("online", onOnline);
    }
    deps.onStopCleanup();
  };
}

export interface UseFleetSyncOptions {
  client: HydraClient;
  authenticated: boolean;
  onMachinesPruned?: (validIds: ReadonlySet<string>) => void;
  onStreamMachineCaps?: (machineId: string, caps: StreamMachineCapabilities | undefined) => void;
  onTaskNeedsYouEvent?: (machineId: string, frame: WireFrame) => void;
  onQueueCountUpdated?: (update: QueueCountUpdate) => void;
  onSessionReboundApplied?: (
    oldSessionKey: string,
    newSessionKey: string,
    nextSummary: SessionSummary
  ) => void;
  onRefreshError?: (message: string) => void;
  onCleanupBeforeResync?: () => void;
}

export interface UseFleetSyncResult {
  machines: MachineInfo[];
  machinesRef: React.MutableRefObject<MachineInfo[]>;
  sessionsByMachine: Record<string, SessionSummary[]>;
  setSessionsByMachine: React.Dispatch<React.SetStateAction<Record<string, SessionSummary[]>>>;
  syncGeneration: number;
  reboundEvent: ReboundEventState | null;
  refreshAll: () => Promise<void>;
  scheduleRefresh: () => void;
  handleSessionChanged: () => void;
  handleSessionRebound: (oldSessionKey: string, nextSummary: SessionSummary) => void;
  reset: () => void;
}

export function useFleetSync(options: UseFleetSyncOptions): UseFleetSyncResult {
  const { client, authenticated } = options;

  const callbacksRef = useRef(options);
  callbacksRef.current = options;

  const [machines, setMachines] = useState<MachineInfo[]>([]);
  const [sessionsByMachine, setSessionsByMachine] = useState<Record<string, SessionSummary[]>>({});
  const [syncGeneration, setSyncGeneration] = useState(0);
  const [reboundEvent, setReboundEvent] = useState<ReboundEventState | null>(null);

  const machinesRef = useRef<MachineInfo[]>([]);
  machinesRef.current = machines;

  const sessionsRef = useRef<Record<string, SessionSummary[]>>({});
  sessionsRef.current = sessionsByMachine;

  const reboundSeqRef = useRef(0);
  const refreshEpochRef = useRef(0);
  const refreshInFlightRef = useRef(false);
  const refreshQueuedEpochRef = useRef<number | null>(null);
  const debounceTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const streamAbortRef = useRef<AbortController | null>(null);
  const stopActiveSyncRef = useRef<(() => void) | null>(null);

  const refreshAll = useCallback(async () => {
    const epoch = refreshEpochRef.current;
    if (refreshInFlightRef.current) {
      refreshQueuedEpochRef.current = epoch;
      return;
    }
    refreshInFlightRef.current = true;
    const abortCtrl = new AbortController();
    streamAbortRef.current = abortCtrl;

    try {
      const ms = await client.listMachines(abortCtrl.signal);
      if (abortCtrl.signal.aborted || epoch !== refreshEpochRef.current) return;

      let latestMachines = mergeMachineCapabilities(ms, machinesRef.current);
      const nextSessions: Record<string, SessionSummary[]> = { ...sessionsRef.current };
      const validIds = new Set(ms.map((m) => m.machine_id));
      for (const id of Object.keys(nextSessions)) {
        if (!validIds.has(id)) {
          delete nextSessions[id];
        }
      }
      callbacksRef.current.onMachinesPruned?.(validIds);

      setMachines(latestMachines);
      setSessionsByMachine(nextSessions);

      await client.streamSessions((machineId, mode, list, caps) => {
        if (abortCtrl.signal.aborted || epoch !== refreshEpochRef.current) return;
        const normalizedMode = mode === "readonly" ? "readonly" : "control";
        latestMachines = latestMachines.map((m) =>
          m.machine_id === machineId
            ? {
                ...m,
                mode: normalizedMode,
                tmux_available: caps?.tmux_available,
              }
            : m
        );
        nextSessions[machineId] = list;
        setMachines(latestMachines);
        setSessionsByMachine({ ...nextSessions });
        callbacksRef.current.onStreamMachineCaps?.(machineId, caps);
      }, abortCtrl.signal);

      if (!abortCtrl.signal.aborted && epoch === refreshEpochRef.current) {
        await client
          .saveCachedSnapshot({
            updated_at: Date.now(),
            machines: latestMachines,
            sessions_by_machine: nextSessions,
          })
          .catch(() => {
            // IndexedDB unavailable or blocked
          });
      }
    } catch (e) {
      if (!abortCtrl.signal.aborted && epoch === refreshEpochRef.current) {
        callbacksRef.current.onRefreshError?.(
          e instanceof Error ? e.message : "Failed to refresh machines"
        );
      }
    } finally {
      if (streamAbortRef.current === abortCtrl) {
        streamAbortRef.current = null;
      }
      refreshInFlightRef.current = false;
      const queuedEpoch = refreshQueuedEpochRef.current;
      if (queuedEpoch !== null) {
        refreshQueuedEpochRef.current = null;
        if (queuedEpoch === refreshEpochRef.current) {
          void refreshAll();
        }
      }
    }
  }, [client]);

  const scheduleRefresh = useCallback(() => {
    if (debounceTimerRef.current !== null) {
      return;
    }
    debounceTimerRef.current = setTimeout(() => {
      debounceTimerRef.current = null;
      void refreshAll();
    }, 250);
  }, [refreshAll]);

  const applySessionUpdatedEvent = useCallback(
    (frameMachineId: string | undefined, payload: unknown): boolean => {
      const check = reduceSessionUpdated(sessionsRef.current, frameMachineId, payload);
      if (!check.handled) return false;
      setSessionsByMachine((prev) => reduceSessionUpdated(prev, frameMachineId, payload).next);
      return true;
    },
    []
  );

  const applyMachineStatusEvent = useCallback(
    (frameMachineId: string | undefined, payload: unknown): boolean => {
      const check = reduceMachineStatus(machinesRef.current, frameMachineId, payload);
      if (!check.handled) return false;
      setMachines((prev) => reduceMachineStatus(prev, frameMachineId, payload).next);
      return check.cameOnline;
    },
    []
  );

  const applySessionQueueUpdatedEvent = useCallback(
    (frameMachineId: string | undefined, payload: unknown) => {
      if (!payload || typeof payload !== "object") return;
      const ev = payload as Partial<SessionQueueUpdatedEvent>;
      const targetMachineId =
        typeof ev.machine_id === "string" && ev.machine_id ? ev.machine_id : frameMachineId;
      if (
        !targetMachineId ||
        typeof ev.agent_type !== "string" ||
        !ev.agent_type ||
        typeof ev.session_id !== "string" ||
        !ev.session_id
      ) {
        return;
      }
      const nextCount = Array.isArray(ev.queued_prompts) ? ev.queued_prompts.length : 0;
      setSessionsByMachine((prev) => patchSessionsQueueCount(prev, frameMachineId, payload));
      callbacksRef.current.onQueueCountUpdated?.({
        machineId: targetMachineId,
        agentType: ev.agent_type,
        sessionId: ev.session_id,
        queuedPromptCount: nextCount,
      });
    },
    []
  );

  const handleSessionChanged = useCallback(() => {
    void refreshAll();
  }, [refreshAll]);

  const handleSessionRebound = useCallback((oldSessionKey: string, nextSummary: SessionSummary) => {
    const newKey = sessionCompositeKey(nextSummary);
    setSessionsByMachine((prev) => reduceSessionRebound(prev, oldSessionKey, nextSummary));
    callbacksRef.current.onSessionReboundApplied?.(oldSessionKey, newKey, nextSummary);
    reboundSeqRef.current += 1;
    setReboundEvent({ oldKey: oldSessionKey, next: nextSummary, seq: reboundSeqRef.current });
  }, []);

  const reset = useCallback(() => {
    stopActiveSyncRef.current?.();
    refreshEpochRef.current += 1;
    refreshQueuedEpochRef.current = null;
    if (debounceTimerRef.current !== null) {
      clearTimeout(debounceTimerRef.current);
      debounceTimerRef.current = null;
    }
    streamAbortRef.current?.abort();
    machinesRef.current = [];
    sessionsRef.current = {};
    setMachines([]);
    setSessionsByMachine({});
    setReboundEvent(null);
  }, []);

  useEffect(() => {
    if (!authenticated) return;
    refreshEpochRef.current += 1;

    const stopSession = startFleetSyncSession({
      client,
      getSessions: () => sessionsRef.current,
      applyCachedSnapshot: (cached) => {
        setMachines((prev) => (prev.length === 0 ? cached.machines : prev));
        setSessionsByMachine((prev) =>
          Object.keys(prev).length === 0 ? cached.sessions_by_machine : prev
        );
      },
      refreshAll,
      scheduleRefresh,
      incrementSyncGeneration: () => setSyncGeneration((n) => n + 1),
      applySessionUpdatedEvent,
      applyMachineStatusEvent,
      applySessionQueueUpdatedEvent,
      handleSessionRebound,
      onTaskNeedsYouEvent: (machineId, frame) => {
        callbacksRef.current.onTaskNeedsYouEvent?.(machineId, frame);
      },
      onStopCleanup: () => {
        refreshEpochRef.current += 1;
        if (debounceTimerRef.current !== null) {
          clearTimeout(debounceTimerRef.current);
          debounceTimerRef.current = null;
        }
        callbacksRef.current.onCleanupBeforeResync?.();
        refreshQueuedEpochRef.current = null;
        streamAbortRef.current?.abort();
      },
    });

    const stopActiveSync = () => {
      if (stopActiveSyncRef.current === stopActiveSync) {
        stopActiveSyncRef.current = null;
      }
      stopSession();
    };
    stopActiveSyncRef.current = stopActiveSync;

    return stopActiveSync;
  }, [
    authenticated,
    client,
    refreshAll,
    scheduleRefresh,
    applySessionUpdatedEvent,
    applySessionQueueUpdatedEvent,
    applyMachineStatusEvent,
    handleSessionRebound,
  ]);

  return {
    machines,
    machinesRef,
    sessionsByMachine,
    setSessionsByMachine,
    syncGeneration,
    reboundEvent,
    refreshAll,
    scheduleRefresh,
    handleSessionChanged,
    handleSessionRebound,
    reset,
  };
}
