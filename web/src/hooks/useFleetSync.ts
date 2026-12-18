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

export interface PendingPinOverrides {
  get(sessionKey: string): boolean | undefined;
  has(sessionKey: string): boolean;
  readonly size: number;
}

export function applyPendingPinOverridesToList(
  list: SessionSummary[],
  overrides?: PendingPinOverrides
): SessionSummary[] {
  if (!overrides || overrides.size === 0) return list;
  let changed = false;
  const next = list.map((item) => {
    const key = sessionCompositeKey(item);
    if (!overrides.has(key)) return item;
    const desired = Boolean(overrides.get(key));
    if (Boolean(item.pinned) === desired) return item;
    changed = true;
    return { ...item, pinned: desired };
  });
  return changed ? next : list;
}

export interface PinMutationControllerDeps {
  getCurrentRefreshSeq: () => number;
  getActiveRefreshSeq: () => number | null;
  sendSetPin: (
    session: SessionSummary,
    pinned: boolean
  ) => Promise<{ error?: { code: string; message: string } }>;
  applyOptimistic: (session: SessionSummary, pinned: boolean) => void;
  onError: (message: string) => void;
  onRevert: () => void;
  graceMs?: number;
}

interface PendingPinEntry {
  pinned: boolean;
  serverPinned: boolean;
  inFlight: boolean;
  settledAtRefreshSeq: number | null;
  graceExpired: boolean;
}

export interface PinMutationController {
  toggle: (session: SessionSummary) => Promise<void>;
  getOverridesForEvent: () => PendingPinOverrides;
  getOverridesForRefresh: (refreshSeq: number) => PendingPinOverrides;
  onRefreshComplete: (refreshSeq: number) => void;
  reset: () => void;
}

/**
 * Serializes per-session `set_pin` mutations and shields optimistic pin state
 * from stale WS `session.updated` events and in-flight `streamSessions` chunks
 * that were captured before the pin change settled on the agent.
 */
export function createPinMutationController(
  deps: PinMutationControllerDeps
): PinMutationController {
  const graceMs = deps.graceMs ?? 1500;
  let generation = 0;
  const entries = new Map<string, PendingPinEntry>();
  const queued = new Map<string, { session: SessionSummary; pinned: boolean }>();
  const timers = new Map<string, ReturnType<typeof setTimeout>>();

  const clearTimer = (key: string) => {
    const t = timers.get(key);
    if (t !== undefined) {
      clearTimeout(t);
      timers.delete(key);
    }
  };

  const maybePruneEntry = (key: string) => {
    const entry = entries.get(key);
    if (!entry || entry.inFlight || !entry.graceExpired) return;
    const activeRefreshSeq = deps.getActiveRefreshSeq();
    if (
      activeRefreshSeq !== null &&
      entry.settledAtRefreshSeq !== null &&
      activeRefreshSeq <= entry.settledAtRefreshSeq
    ) {
      return;
    }
    entries.delete(key);
  };

  const buildOverridesView = (predicate: (entry: PendingPinEntry) => boolean): PendingPinOverrides => {
    const map = new Map<string, boolean>();
    for (const [key, entry] of entries) {
      if (predicate(entry)) {
        map.set(key, entry.pinned);
      }
    }
    return map;
  };

  const toggle = async (session: SessionSummary): Promise<void> => {
    const key = sessionCompositeKey(session);
    const existing = entries.get(key);
    const currentPinned = existing ? existing.pinned : Boolean(session.pinned);
    const serverPinned = existing ? existing.serverPinned : Boolean(session.pinned);
    const nextPinned = !currentPinned;

    clearTimer(key);
    entries.set(key, {
      pinned: nextPinned,
      serverPinned,
      inFlight: true,
      settledAtRefreshSeq: null,
      graceExpired: false,
    });
    queued.set(key, { session, pinned: nextPinned });
    deps.applyOptimistic(session, nextPinned);

    if (existing?.inFlight) {
      return;
    }

    const myGen = generation;
    let lastSession = session;
    let lastError: string | null = null;
    try {
      while (myGen === generation && queued.has(key)) {
        const target = queued.get(key)!;
        queued.delete(key);
        lastSession = target.session;
        try {
          const resp = await deps.sendSetPin(target.session, target.pinned);
          if (myGen !== generation) return;
          if (resp.error) {
            lastError = `${resp.error.code}: ${resp.error.message}`;
          } else {
            lastError = null;
            const cur = entries.get(key);
            if (cur) {
              cur.serverPinned = target.pinned;
            }
          }
        } catch (e) {
          if (myGen !== generation) return;
          lastError = e instanceof Error ? e.message : "Failed to update pin";
        }
      }
    } finally {
      if (myGen !== generation) return;
      const cur = entries.get(key);
      if (cur) {
        if (lastError !== null) {
          clearTimer(key);
          const revertTo = cur.serverPinned;
          entries.delete(key);
          deps.applyOptimistic(lastSession, revertTo);
          deps.onError(lastError);
          deps.onRevert();
        } else {
          cur.inFlight = false;
          cur.settledAtRefreshSeq = deps.getCurrentRefreshSeq();
          cur.graceExpired = false;
          clearTimer(key);
          const timer = setTimeout(() => {
            if (myGen !== generation) return;
            timers.delete(key);
            const latest = entries.get(key);
            if (latest && !latest.inFlight) {
              latest.graceExpired = true;
              maybePruneEntry(key);
            }
          }, graceMs);
          timers.set(key, timer);
        }
      }
    }
  };

  return {
    toggle,
    getOverridesForEvent: () => buildOverridesView(() => true),
    getOverridesForRefresh: (refreshSeq: number) =>
      buildOverridesView(
        (entry) =>
          entry.inFlight ||
          (entry.settledAtRefreshSeq !== null && entry.settledAtRefreshSeq >= refreshSeq)
      ),
    onRefreshComplete: () => {
      for (const key of Array.from(entries.keys())) {
        maybePruneEntry(key);
      }
    },
    reset: () => {
      generation += 1;
      for (const timer of timers.values()) {
        clearTimeout(timer);
      }
      timers.clear();
      entries.clear();
      queued.clear();
    },
  };
}

export function reduceSessionUpdated(
  prev: Record<string, SessionSummary[]>,
  frameMachineId: string | undefined,
  payload: unknown,
  pendingPinOverrides?: PendingPinOverrides
): { next: Record<string, SessionSummary[]>; handled: boolean } {
  if (isFullSessionSummary(payload)) {
    const targetMachineId = payload.machine_id || frameMachineId;
    if (!targetMachineId) return { next: prev, handled: false };
    let normalized: SessionSummary = { ...payload, machine_id: targetMachineId };
    if (pendingPinOverrides && pendingPinOverrides.size > 0) {
      const key = sessionCompositeKey(normalized);
      if (pendingPinOverrides.has(key)) {
        normalized = { ...normalized, pinned: Boolean(pendingPinOverrides.get(key)) };
      }
    }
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
      const key = `${frameMachineId}:${patch.agent_type}:${patch.session_id}`;
      const effectivePinned =
        pendingPinOverrides && pendingPinOverrides.has(key)
          ? Boolean(pendingPinOverrides.get(key))
          : (patch.pinned as boolean);
      return {
        next: {
          ...prev,
          [frameMachineId]: list.map((item) =>
            item.agent_type === patch.agent_type && item.session_id === patch.session_id
              ? { ...item, pinned: effectivePinned }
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
  onPinError?: (message: string) => void;
  onPinOptimistic?: (session: SessionSummary, pinned: boolean) => void;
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
  togglePin: (session: SessionSummary) => Promise<void>;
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
  const refreshSeqRef = useRef(0);
  const activeRefreshSeqRef = useRef<number | null>(null);
  const refreshInFlightRef = useRef(false);
  const refreshQueuedEpochRef = useRef<number | null>(null);
  const debounceTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const streamAbortRef = useRef<AbortController | null>(null);
  const stopActiveSyncRef = useRef<(() => void) | null>(null);
  const refreshAllRef = useRef<() => Promise<void>>(async () => {});

  const pinControllerRef = useRef<PinMutationController | null>(null);
  if (pinControllerRef.current === null) {
    pinControllerRef.current = createPinMutationController({
      getCurrentRefreshSeq: () => refreshSeqRef.current,
      getActiveRefreshSeq: () => activeRefreshSeqRef.current,
      sendSetPin: (session, pinned) =>
        callbacksRef.current.client.rpc(session.machine_id, "set_pin", {
          agent: session.agent_type,
          session_id: session.session_id,
          pinned,
        }),
      applyOptimistic: (session, pinned) => {
        const curList = sessionsRef.current[session.machine_id];
        if (curList) {
          sessionsRef.current = {
            ...sessionsRef.current,
            [session.machine_id]: curList.map((item) =>
              item.agent_type === session.agent_type && item.session_id === session.session_id
                ? { ...item, pinned }
                : item
            ),
          };
        }
        setSessionsByMachine((prev) => {
          const list = prev[session.machine_id];
          if (!list) return prev;
          return {
            ...prev,
            [session.machine_id]: list.map((item) =>
              item.agent_type === session.agent_type && item.session_id === session.session_id
                ? { ...item, pinned }
                : item
            ),
          };
        });
        callbacksRef.current.onPinOptimistic?.(session, pinned);
      },
      onError: (message) => {
        callbacksRef.current.onPinError?.(message);
      },
      onRevert: () => {
        void refreshAllRef.current();
      },
    });
  }

  const refreshAll = useCallback(async () => {
    const epoch = refreshEpochRef.current;
    if (refreshInFlightRef.current) {
      refreshQueuedEpochRef.current = epoch;
      return;
    }
    refreshInFlightRef.current = true;
    const myRefreshSeq = ++refreshSeqRef.current;
    activeRefreshSeqRef.current = myRefreshSeq;
    const abortCtrl = new AbortController();
    streamAbortRef.current = abortCtrl;

    try {
      const ms = await client.listMachines(abortCtrl.signal);
      if (abortCtrl.signal.aborted || epoch !== refreshEpochRef.current) return;

      const latestMachines = mergeMachineCapabilities(ms, machinesRef.current);
      const validIds = new Set(ms.map((m) => m.machine_id));
      callbacksRef.current.onMachinesPruned?.(validIds);

      machinesRef.current = latestMachines;
      setMachines(latestMachines);
      const prunedSessionsRef: Record<string, SessionSummary[]> = {};
      for (const [id, list] of Object.entries(sessionsRef.current)) {
        if (validIds.has(id)) {
          prunedSessionsRef[id] = list;
        }
      }
      sessionsRef.current = prunedSessionsRef;
      setSessionsByMachine((prev) => {
        let changed = false;
        const pruned: Record<string, SessionSummary[]> = {};
        for (const [id, list] of Object.entries(prev)) {
          if (validIds.has(id)) {
            pruned[id] = list;
          } else {
            changed = true;
          }
        }
        return changed ? pruned : prev;
      });

      await client.streamSessions((machineId, mode, list, caps) => {
        if (abortCtrl.signal.aborted || epoch !== refreshEpochRef.current) return;
        const normalizedMode: "control" | "readonly" =
          mode === "readonly" ? "readonly" : "control";
        const mergedList = applyPendingPinOverridesToList(
          list,
          pinControllerRef.current?.getOverridesForRefresh(myRefreshSeq)
        );
        machinesRef.current = machinesRef.current.map((m) =>
          m.machine_id === machineId
            ? {
                ...m,
                mode: normalizedMode,
                tmux_available: caps?.tmux_available,
              }
            : m
        );
        setMachines((prev) =>
          prev.map((m) =>
            m.machine_id === machineId
              ? {
                  ...m,
                  mode: normalizedMode,
                  tmux_available: caps?.tmux_available,
                }
              : m
          )
        );
        sessionsRef.current = { ...sessionsRef.current, [machineId]: mergedList };
        setSessionsByMachine((prev) => ({ ...prev, [machineId]: mergedList }));
        callbacksRef.current.onStreamMachineCaps?.(machineId, caps);
      }, abortCtrl.signal);

      if (!abortCtrl.signal.aborted && epoch === refreshEpochRef.current) {
        await client
          .saveCachedSnapshot({
            updated_at: Date.now(),
            machines: machinesRef.current,
            sessions_by_machine: sessionsRef.current,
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
      if (activeRefreshSeqRef.current === myRefreshSeq) {
        activeRefreshSeqRef.current = null;
      }
      pinControllerRef.current?.onRefreshComplete(myRefreshSeq);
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
  refreshAllRef.current = refreshAll;

  const togglePin = useCallback(async (session: SessionSummary) => {
    await pinControllerRef.current?.toggle(session);
  }, []);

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
      const overrides = pinControllerRef.current?.getOverridesForEvent();
      const check = reduceSessionUpdated(sessionsRef.current, frameMachineId, payload, overrides);
      if (!check.handled) return false;
      sessionsRef.current = check.next;
      setSessionsByMachine(
        (prev) =>
          reduceSessionUpdated(
            prev,
            frameMachineId,
            payload,
            pinControllerRef.current?.getOverridesForEvent()
          ).next
      );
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
    pinControllerRef.current?.reset();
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
        pinControllerRef.current?.reset();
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
    togglePin,
    handleSessionChanged,
    handleSessionRebound,
    reset,
  };
}
