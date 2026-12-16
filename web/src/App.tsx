import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Bot, FolderKanban, Inbox as InboxIcon, KeyRound, Lock, LogOut } from "lucide-react";
import {
  ActionListTaskGroups,
  EventSessionQueueUpdated,
  HydraClient,
  VaultKeyManager,
  type ListTaskGroupsResponse,
  type ListTasksResponse,
  type MachineInfo,
  type MachineSkillsStatusResponse,
  type SessionQueueUpdatedEvent,
  type SessionReboundEvent,
  type SessionSummary,
  type WireFrame,
} from "@hydra/protocol";
import { LoginView } from "./components/LoginView.js";
import { VaultUnlockModal } from "./components/VaultUnlockModal.js";
import { NewSessionModal } from "./components/NewSessionModal.js";
import { SettingsModal, type SettingsSection } from "./components/SettingsModal.js";
import { DesktopWorkbench } from "./components/DesktopWorkbench.js";
import { GlobalMachineSelector } from "./components/GlobalMachineSelector.js";
import { TaskApprovalToast, type TaskApprovalToastItem } from "./components/TaskApprovalToast.js";
import {
  APPROVAL_TOAST_TTL_MS,
  classifyGlobalTaskEvent,
  computeNeedsYouCount,
  enqueueTaskApprovalToast,
  extractTaskApprovalToast,
  shouldSuppressTaskApprovalToast,
} from "./components/tasks/tasksUtils.js";
import { hasFleetUpdateAvailable } from "./utils/systemUpdates.js";
import { patchSessionsQueueCount } from "./utils/promptQueue.js";
import { InboxView } from "./views/InboxView.js";
import { WorkspaceView } from "./views/WorkspaceView.js";
import { ProjectDetailView } from "./views/ProjectDetailView.js";
import { SessionChatView } from "./views/SessionChatView.js";
import { TasksView } from "./views/TasksView.js";
import {
  filterActionableInbox,
  filterPinnedSessions,
  sessionCompositeKey,
} from "./views/sorting.js";
import {
  closeProjectNav,
  closeSessionNav,
  initialNavState,
  openProjectNav,
  openSessionNav,
  parseNavFromHash,
  serializeNavToHash,
  toggleProjectExpandedNav,
  type ReturnTarget,
  type WorkspaceNavState,
} from "./views/workspaceState.js";

interface EnrollModalState {
  command: string;
  fingerprint: string;
  expiresAt: number;
}

interface NewSessionDefaults {
  machineId?: string;
  projectPath?: string;
  agent?: string;
}

function useIsDesktop(): boolean {
  const [isDesktop, setIsDesktop] = useState<boolean>(() =>
    typeof window !== "undefined" ? window.matchMedia("(min-width: 1024px)").matches : false
  );

  useEffect(() => {
    if (typeof window === "undefined") return;
    const mq = window.matchMedia("(min-width: 1024px)");
    const update = () => setIsDesktop(mq.matches);
    update();
    mq.addEventListener("change", update);
    return () => mq.removeEventListener("change", update);
  }, []);

  return isDesktop;
}

function isFullSessionSummary(v: unknown): v is SessionSummary {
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

export function App() {
  const client = useMemo(() => new HydraClient(), []);
  const vault = useMemo(() => new VaultKeyManager(), []);
  const isDesktop = useIsDesktop();

  const [authMeta, setAuthMeta] = useState<{ vault_salt: string; owner_pubkey: string } | null>(
    null
  );
  const [checkedAuth, setCheckedAuth] = useState(false);
  const [unlocked, setUnlocked] = useState(false);
  const [showUnlock, setShowUnlock] = useState(false);
  const [settingsModalSection, setSettingsModalSection] = useState<SettingsSection | null>(null);
  const [releaseUpdateAvailable, setReleaseUpdateAvailable] = useState(false);
  const [skillsNeedsUpdateByMachine, setSkillsNeedsUpdateByMachine] = useState<
    Record<string, boolean>
  >({});
  const [enrollModal, setEnrollModal] = useState<EnrollModalState | null>(null);
  const [copiedEnroll, setCopiedEnroll] = useState(false);
  const [newSessionDefaults, setNewSessionDefaults] = useState<NewSessionDefaults | null>(null);
  const [createdSessionForDesktop, setCreatedSessionForDesktop] = useState<SessionSummary | null>(
    null
  );
  const [reboundEvent, setReboundEvent] = useState<{
    oldKey: string;
    next: SessionSummary;
    seq: number;
  } | null>(null);
  const reboundSeqRef = useRef(0);

  const [nav, setNav] = useState<WorkspaceNavState>(() =>
    typeof window !== "undefined" ? parseNavFromHash(window.location.hash) : initialNavState()
  );
  const [machines, setMachines] = useState<MachineInfo[]>([]);
  const [sessionsByMachine, setSessionsByMachine] = useState<Record<string, SessionSummary[]>>({});
  const [fallbackActiveSession, setFallbackActiveSession] = useState<SessionSummary | null>(null);
  const [bannerErr, setBannerErr] = useState("");
  const [syncGeneration, setSyncGeneration] = useState(0);
  const [tasksNeedsYouByMachine, setTasksNeedsYouByMachine] = useState<Record<string, number>>({});
  const [approvalToasts, setApprovalToasts] = useState<TaskApprovalToastItem[]>([]);
  const [externalOpenTasksSeq, setExternalOpenTasksSeq] = useState(0);

  const sessionsRef = useRef<Record<string, SessionSummary[]>>({});
  sessionsRef.current = sessionsByMachine;

  const machinesRef = useRef<MachineInfo[]>([]);
  machinesRef.current = machines;

  const isDesktopRef = useRef(isDesktop);
  isDesktopRef.current = isDesktop;

  const navSectionRef = useRef(nav.section);
  navSectionRef.current = nav.section;

  const activeMachineIdRef = useRef<string | null>(null);
  const syncedActiveSessionRef = useRef<SessionSummary | null>(null);
  const desktopTasksVisibleRef = useRef(false);

  const machinesWithStreamNeedsYouRef = useRef<Set<string>>(new Set());
  const needsYouReqSeqRef = useRef<Record<string, number>>({});
  const needsYouTimersRef = useRef<Map<string, ReturnType<typeof setTimeout>>>(new Map());

  const toastQueueRef = useRef<TaskApprovalToastItem[]>([]);
  const seenToastIdsRef = useRef<Set<string>>(new Set());
  const toastTimersRef = useRef<Map<string, ReturnType<typeof setTimeout>>>(new Map());

  const mainScrollRef = useRef<HTMLDivElement | null>(null);
  const savedScrollTopRef = useRef<Record<string, number>>({});
  const prevMainViewKeyRef = useRef<string>("");
  const fromHistoryEventRef = useRef<boolean>(false);
  const prevStructuralKeyRef = useRef<string>("");

  const refreshEpochRef = useRef(0);
  const refreshInFlightRef = useRef(false);
  const refreshQueuedEpochRef = useRef<number | null>(null);
  const debounceTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const streamAbortRef = useRef<AbortController | null>(null);

  const clearNeedsYouTimers = useCallback(() => {
    for (const timer of needsYouTimersRef.current.values()) {
      clearTimeout(timer);
    }
    needsYouTimersRef.current.clear();
  }, []);

  const clearToastTimers = useCallback(() => {
    for (const timer of toastTimersRef.current.values()) {
      clearTimeout(timer);
    }
    toastTimersRef.current.clear();
  }, []);

  const resetTaskNotificationsState = useCallback(() => {
    clearNeedsYouTimers();
    clearToastTimers();
    machinesWithStreamNeedsYouRef.current.clear();
    needsYouReqSeqRef.current = {};
    seenToastIdsRef.current.clear();
    toastQueueRef.current = [];
    desktopTasksVisibleRef.current = false;
    setTasksNeedsYouByMachine({});
    setApprovalToasts([]);
  }, [clearNeedsYouTimers, clearToastTimers]);

  useEffect(() => {
    return () => {
      clearNeedsYouTimers();
      clearToastTimers();
    };
  }, [clearNeedsYouTimers, clearToastTimers]);

  const refreshMachineNeedsYou = useCallback(
    async (machineId: string) => {
      if (!machineId) return;
      const epoch = refreshEpochRef.current;
      const seq = (needsYouReqSeqRef.current[machineId] ?? 0) + 1;
      needsYouReqSeqRef.current[machineId] = seq;
      try {
        const [tResp, tgResp] = await Promise.all([
          client.rpc<ListTasksResponse>(machineId, "list_tasks", {
            scope: "all",
            status: "needs_you",
            limit: 1,
          }),
          client.rpc<ListTaskGroupsResponse>(machineId, ActionListTaskGroups, {
            scope: "all",
            status: "pending_approval",
          }),
        ]);
        if (epoch !== refreshEpochRef.current || seq !== needsYouReqSeqRef.current[machineId]) {
          return;
        }
        if (tResp.error || !tResp.payload) return;
        if (
          tgResp.error &&
          tgResp.error.code !== "ERR_BAD_REQUEST" &&
          tgResp.error.code !== "ERR_NOT_FOUND"
        ) {
          return;
        }
        const count = computeNeedsYouCount(
          tResp.payload.open_asks ?? [],
          tgResp.payload?.groups ?? []
        );
        setTasksNeedsYouByMachine((prev) =>
          prev[machineId] === count ? prev : { ...prev, [machineId]: count }
        );
      } catch {
        // Fail silently on transient offline/RPC errors
      }
    },
    [client]
  );

  const scheduleMachineNeedsYouRefresh = useCallback(
    (machineId: string) => {
      if (!machineId) return;
      const existing = needsYouTimersRef.current.get(machineId);
      if (existing !== undefined) {
        clearTimeout(existing);
      }
      const timer = setTimeout(() => {
        needsYouTimersRef.current.delete(machineId);
        void refreshMachineNeedsYou(machineId);
      }, 250);
      needsYouTimersRef.current.set(machineId, timer);
    },
    [refreshMachineNeedsYou]
  );

  const handleTasksNeedsYouCountChange = useCallback((machineId: string, count: number) => {
    if (!machineId) return;
    needsYouReqSeqRef.current[machineId] = (needsYouReqSeqRef.current[machineId] ?? 0) + 1;
    setTasksNeedsYouByMachine((prev) =>
      prev[machineId] === count ? prev : { ...prev, [machineId]: count }
    );
  }, []);

  const dismissApprovalToast = useCallback((id: string) => {
    const timer = toastTimersRef.current.get(id);
    if (timer !== undefined) {
      clearTimeout(timer);
      toastTimersRef.current.delete(id);
    }
    const updated = toastQueueRef.current.filter((item) => item.id !== id);
    toastQueueRef.current = updated;
    setApprovalToasts(updated);
  }, []);

  const handleLiveTaskNotification = useCallback((frame: WireFrame) => {
    const toast = extractTaskApprovalToast(
      frame,
      (mid) => machinesRef.current.find((m) => m.machine_id === mid)?.name
    );
    if (!toast) return;
    if (
      shouldSuppressTaskApprovalToast({
        eventMachineId: toast.machineId,
        activeMachineId: activeMachineIdRef.current,
        isDesktop: isDesktopRef.current,
        desktopTasksVisible: desktopTasksVisibleRef.current,
        mobileNavSection: navSectionRef.current,
        hasMobileActiveSession: Boolean(syncedActiveSessionRef.current),
      })
    ) {
      return;
    }

    const { accepted, next, evictedIds } = enqueueTaskApprovalToast(
      toastQueueRef.current,
      seenToastIdsRef.current,
      toast
    );
    if (!accepted) return;

    for (const evictedId of evictedIds) {
      const evictedTimer = toastTimersRef.current.get(evictedId);
      if (evictedTimer !== undefined) {
        clearTimeout(evictedTimer);
        toastTimersRef.current.delete(evictedId);
      }
    }

    toastQueueRef.current = next;
    setApprovalToasts(next);

    const timer = setTimeout(() => {
      toastTimersRef.current.delete(toast.id);
      const remaining = toastQueueRef.current.filter((item) => item.id !== toast.id);
      toastQueueRef.current = remaining;
      setApprovalToasts(remaining);
    }, APPROVAL_TOAST_TTL_MS);
    toastTimersRef.current.set(toast.id, timer);
  }, []);

  const handleDesktopTasksVisibleChange = useCallback((visible: boolean) => {
    desktopTasksVisibleRef.current = visible;
  }, []);

  // Sync mobile navigation state to URL hash using pushState for structural view transitions
  // (so Android hardware Back steps cleanly out of chat -> project -> workspace).
  useEffect(() => {
    if (typeof window === "undefined" || isDesktop) return;
    const nextHash = serializeNavToHash(nav);
    const structuralKey = [
      nav.section,
      nav.focusedProject ? `${nav.focusedProject.machineId}:${nav.focusedProject.projectId}` : "",
      nav.activeSessionKey ?? "",
    ].join("|");

    if (fromHistoryEventRef.current) {
      fromHistoryEventRef.current = false;
      prevStructuralKeyRef.current = structuralKey;
      return;
    }

    const isInitial = prevStructuralKeyRef.current === "";
    const isStructuralChange = !isInitial && prevStructuralKeyRef.current !== structuralKey;
    prevStructuralKeyRef.current = structuralKey;

    if (window.location.hash !== nextHash) {
      if (isStructuralChange) {
        window.history.pushState(null, "", nextHash);
      } else {
        window.history.replaceState(null, "", nextHash);
      }
    }
  }, [nav, isDesktop]);

  useEffect(() => {
    if (typeof window === "undefined" || isDesktop) return;
    const onHistoryNav = () => {
      fromHistoryEventRef.current = true;
      setNav(parseNavFromHash(window.location.hash));
    };
    window.addEventListener("popstate", onHistoryNav);
    window.addEventListener("hashchange", onHistoryNav);
    return () => {
      window.removeEventListener("popstate", onHistoryNav);
      window.removeEventListener("hashchange", onHistoryNav);
    };
  }, [isDesktop]);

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

      // Preserve runtime capabilities (mode, tmux_available)
      // from previous machine chunks while streaming fresh summaries so toggles never flicker off.
      const prevByID = new Map(machinesRef.current.map((m) => [m.machine_id, m]));
      let latestMachines = ms.map((m) => {
        const prev = prevByID.get(m.machine_id);
        if (!prev || !m.online) return m;
        return {
          ...m,
          mode: m.mode ?? prev.mode,
          tmux_available: m.tmux_available ?? prev.tmux_available,
        };
      });
      const nextSessions: Record<string, SessionSummary[]> = { ...sessionsRef.current };
      const validIds = new Set(ms.map((m) => m.machine_id));
      for (const id of Object.keys(nextSessions)) {
        if (!validIds.has(id)) {
          delete nextSessions[id];
        }
      }
      for (const id of Array.from(machinesWithStreamNeedsYouRef.current)) {
        if (!validIds.has(id)) {
          machinesWithStreamNeedsYouRef.current.delete(id);
        }
      }
      for (const id of Object.keys(needsYouReqSeqRef.current)) {
        if (!validIds.has(id)) {
          delete needsYouReqSeqRef.current[id];
        }
      }
      for (const [id, timer] of Array.from(needsYouTimersRef.current.entries())) {
        if (!validIds.has(id)) {
          clearTimeout(timer);
          needsYouTimersRef.current.delete(id);
        }
      }
      if (toastQueueRef.current.some((t) => !validIds.has(t.machineId))) {
        const remainingToasts: TaskApprovalToastItem[] = [];
        for (const t of toastQueueRef.current) {
          if (validIds.has(t.machineId)) {
            remainingToasts.push(t);
          } else {
            const timer = toastTimersRef.current.get(t.id);
            if (timer !== undefined) {
              clearTimeout(timer);
              toastTimersRef.current.delete(t.id);
            }
          }
        }
        toastQueueRef.current = remainingToasts;
        setApprovalToasts(remainingToasts);
      }
      setTasksNeedsYouByMachine((prev) => {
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
      });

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
        if (typeof caps?.tasks_needs_you === "number") {
          const count = Math.max(0, Math.floor(caps.tasks_needs_you));
          machinesWithStreamNeedsYouRef.current.add(machineId);
          needsYouReqSeqRef.current[machineId] = (needsYouReqSeqRef.current[machineId] ?? 0) + 1;
          setTasksNeedsYouByMachine((prev) =>
            prev[machineId] === count ? prev : { ...prev, [machineId]: count }
          );
        } else {
          machinesWithStreamNeedsYouRef.current.delete(machineId);
        }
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
        setBannerErr(e instanceof Error ? e.message : "Failed to refresh machines");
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
      if (isFullSessionSummary(payload)) {
        const targetMachineId = payload.machine_id || frameMachineId;
        if (!targetMachineId) return false;
        const normalized: SessionSummary = { ...payload, machine_id: targetMachineId };
        setSessionsByMachine((prev) => {
          const list = prev[targetMachineId] ?? [];
          const idx = list.findIndex(
            (item) =>
              item.agent_type === normalized.agent_type &&
              item.session_id === normalized.session_id
          );
          const nextList =
            idx >= 0
              ? list.map((item, i) => (i === idx ? normalized : item))
              : [normalized, ...list];
          return { ...prev, [targetMachineId]: nextList };
        });
        return true;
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
          const currentList = sessionsRef.current[frameMachineId];
          const exists = Boolean(
            currentList?.some(
              (item) =>
                item.agent_type === patch.agent_type &&
                item.session_id === patch.session_id
            )
          );
          if (!exists) return false;
          setSessionsByMachine((prev) => {
            const list = prev[frameMachineId];
            if (!list) return prev;
            return {
              ...prev,
              [frameMachineId]: list.map((item) =>
                item.agent_type === patch.agent_type &&
                item.session_id === patch.session_id
                  ? { ...item, pinned: patch.pinned as boolean }
                  : item
              ),
            };
          });
          return true;
        }
      }
      return false;
    },
    []
  );

  const applyMachineStatusEvent = useCallback(
    (frameMachineId: string | undefined, payload: unknown): boolean => {
      if (!payload || typeof payload !== "object") return false;
      const p = payload as { machine_id?: unknown; online?: unknown; mode?: unknown };
      const targetId =
        typeof p.machine_id === "string" && p.machine_id ? p.machine_id : frameMachineId;
      if (!targetId) return false;
      const hasOnline = typeof p.online === "boolean";
      const hasMode = p.mode === "control" || p.mode === "readonly";
      if (!hasOnline && !hasMode) return false;
      setMachines((prev) =>
        prev.map((m) =>
          m.machine_id === targetId
            ? {
                ...m,
                ...(hasOnline ? { online: p.online as boolean } : {}),
                ...(hasMode ? { mode: p.mode as "control" | "readonly" } : {}),
              }
            : m
        )
      );
      return hasOnline && p.online === true;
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
      setFallbackActiveSession((prev) =>
        prev &&
        prev.machine_id === targetMachineId &&
        prev.agent_type === ev.agent_type &&
        prev.session_id === ev.session_id &&
        (prev.queued_prompt_count ?? 0) !== nextCount
          ? { ...prev, queued_prompt_count: nextCount }
          : prev
      );
    },
    []
  );

  const handleSessionChanged = useCallback(() => {
    void refreshAll();
  }, [refreshAll]);

  const handleSessionRebound = useCallback((oldSessionKey: string, nextSummary: SessionSummary) => {
    const newKey = sessionCompositeKey(nextSummary);
    const machineId = nextSummary.machine_id;
    setSessionsByMachine((prev) => {
      const existing = prev[machineId] ?? [];
      const filtered = existing.filter(
        (s) => sessionCompositeKey(s) !== oldSessionKey && sessionCompositeKey(s) !== newKey
      );
      return {
        ...prev,
        [machineId]: [nextSummary, ...filtered],
      };
    });
    setFallbackActiveSession((prev) =>
      prev && sessionCompositeKey(prev) === oldSessionKey ? nextSummary : prev
    );
    setNav((prev) =>
      prev.activeSessionKey === oldSessionKey ? { ...prev, activeSessionKey: newKey } : prev
    );
    reboundSeqRef.current += 1;
    setReboundEvent({ oldKey: oldSessionKey, next: nextSummary, seq: reboundSeqRef.current });
  }, []);

  const handleUnauthorized = useCallback(() => {
    refreshEpochRef.current += 1;
    refreshQueuedEpochRef.current = null;
    if (debounceTimerRef.current !== null) {
      clearTimeout(debounceTimerRef.current);
      debounceTimerRef.current = null;
    }
    streamAbortRef.current?.abort();
    resetTaskNotificationsState();
    void client.clearCachedSnapshot().catch(() => {});
    void vault.lock(false).catch(() => {});
    setUnlocked(false);
    setShowUnlock(false);
    setSettingsModalSection(null);
    setReleaseUpdateAvailable(false);
    setEnrollModal(null);
    setNewSessionDefaults(null);
    setFallbackActiveSession(null);
    setCreatedSessionForDesktop(null);
    setNav(initialNavState());
    setMachines([]);
    setSessionsByMachine({});
    setBannerErr("");
    setAuthMeta(null);
  }, [client, vault, resetTaskNotificationsState]);

  useEffect(() => {
    client.setOnUnauthorized(handleUnauthorized);
    return () => {
      client.setOnUnauthorized(undefined);
    };
  }, [client, handleUnauthorized]);

  useEffect(() => {
    let cancelled = false;
    void (async () => {
      try {
        const me = await client.me();
        if (cancelled) return;
        setAuthMeta(me);
        if (me) {
          const loaded = await vault.tryLoadPersisted(me.owner_pubkey).catch(() => false);
          if (!cancelled) setUnlocked(loaded);
        }
      } catch {
        if (!cancelled) setAuthMeta(null);
      } finally {
        if (!cancelled) setCheckedAuth(true);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [client, vault]);

  useEffect(() => {
    if (!authMeta) return;
    let cancelled = false;
    refreshEpochRef.current += 1;

    void (async () => {
      try {
        const cached = await client.loadCachedSnapshot();
        if (!cancelled && cached) {
          setMachines((prev) => (prev.length === 0 ? cached.machines : prev));
          setSessionsByMachine((prev) =>
            Object.keys(prev).length === 0 ? cached.sessions_by_machine : prev
          );
        }
      } catch {
        // ignore cache read errors
      }
      if (!cancelled) {
        void refreshAll();
      }
    })();

    const triggerFullResync = () => {
      if (cancelled) return;
      setSyncGeneration((n) => n + 1);
      void refreshAll();
    };

    const disconnect = client.connectWS(
      (frame) => {
        if (frame.type !== "event") return;
        if (frame.action === "session.updated") {
          if (applySessionUpdatedEvent(frame.machine_id, frame.payload)) {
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
            handleSessionRebound(oldKey, ev.summary);
            return;
          }
        } else if (frame.action === "machine.status") {
          const cameOnline = applyMachineStatusEvent(frame.machine_id, frame.payload);
          if (!cameOnline) {
            return;
          }
        } else if (frame.action === EventSessionQueueUpdated) {
          applySessionQueueUpdatedEvent(frame.machine_id, frame.payload);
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
            (sessionsRef.current[mid] ?? []).some(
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
            if (targetMachineId) {
              scheduleMachineNeedsYouRefresh(targetMachineId);
            }
            handleLiveTaskNotification(frame);
            return;
          }
        }
        scheduleRefresh();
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
      if (typeof document === "undefined" || document.visibilityState === "visible") {
        void refreshAll();
      }
    }, 30_000);

    return () => {
      cancelled = true;
      refreshEpochRef.current += 1;
      disconnect();
      clearInterval(reconcileTimer);
      if (typeof document !== "undefined") {
        document.removeEventListener("visibilitychange", onVisibilityChange);
      }
      if (typeof window !== "undefined") {
        window.removeEventListener("online", onOnline);
      }
      if (debounceTimerRef.current !== null) {
        clearTimeout(debounceTimerRef.current);
        debounceTimerRef.current = null;
      }
      clearNeedsYouTimers();
      refreshQueuedEpochRef.current = null;
      streamAbortRef.current?.abort();
    };
  }, [
    authMeta,
    client,
    refreshAll,
    scheduleRefresh,
    applySessionUpdatedEvent,
    applySessionQueueUpdatedEvent,
    applyMachineStatusEvent,
    handleSessionRebound,
    scheduleMachineNeedsYouRefresh,
    handleLiveTaskNotification,
    clearNeedsYouTimers,
  ]);

  const allSessions = useMemo(
    () => Object.values(sessionsByMachine).flat(),
    [sessionsByMachine]
  );

  const activeMachine = useMemo(() => {
    if (machines.length === 0) return null;
    if (nav.selectedMachineId) {
      const found = machines.find((m) => m.machine_id === nav.selectedMachineId);
      if (found) return found;
    }
    return machines.find((m) => m.online) ?? machines[0];
  }, [machines, nav.selectedMachineId]);

  const activeMachineId = activeMachine?.machine_id ?? null;
  activeMachineIdRef.current = activeMachineId;

  const activeTasksNeedsYouCount = activeMachineId
    ? (tasksNeedsYouByMachine[activeMachineId] ?? 0)
    : 0;

  const machineSessions = useMemo(
    () => (activeMachineId ? sessionsByMachine[activeMachineId] ?? [] : []),
    [sessionsByMachine, activeMachineId]
  );

  const unreadByMachine = useMemo(() => {
    const counts: Record<string, number> = {};
    for (const s of allSessions) {
      if (
        !s.is_bot &&
        !s.is_automated &&
        (s.has_unread || s.status === "waiting_input" || s.status === "error")
      ) {
        counts[s.machine_id] = (counts[s.machine_id] ?? 0) + 1;
      }
    }
    return counts;
  }, [allSessions]);

  const actionableCount = useMemo(
    () => filterActionableInbox(machineSessions).length,
    [machineSessions]
  );

  const pinnedSessions = useMemo(
    () => filterPinnedSessions(machineSessions),
    [machineSessions]
  );

  // Backward-compatible fallback for older agent-server binaries that omit tasks_needs_you
  // from list_sessions_summary.
  useEffect(() => {
    if (!authMeta || !activeMachineId || !activeMachine?.online) return;
    if (machinesWithStreamNeedsYouRef.current.has(activeMachineId)) return;
    void refreshMachineNeedsYou(activeMachineId);
  }, [authMeta, activeMachineId, activeMachine?.online, syncGeneration, refreshMachineNeedsYou]);

  const handleActiveTasksNeedsYouCountChange = useCallback(
    (count: number) => {
      if (activeMachineId) {
        handleTasksNeedsYouCountChange(activeMachineId, count);
      }
    },
    [activeMachineId, handleTasksNeedsYouCountChange]
  );

  useEffect(() => {
    if (!authMeta || !activeMachineId || !activeMachine?.online) return;
    let cancelled = false;
    void client
      .rpc<MachineSkillsStatusResponse>(activeMachineId, "get_machine_skills_status", {})
      .then((resp) => {
        if (cancelled || resp.error || !resp.payload) return;
        setSkillsNeedsUpdateByMachine((prev) => ({
          ...prev,
          [activeMachineId]: Boolean(resp.payload?.needs_update),
        }));
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [authMeta, client, activeMachineId, activeMachine?.online, syncGeneration]);

  const activeMachineSkillsNeedsUpdate = activeMachineId
    ? Boolean(skillsNeedsUpdateByMachine[activeMachineId])
    : false;

  // Background Release update poll: once on authenticated load and every 30 minutes.
  // Fails silently on network/GitHub errors without nagging the user.
  useEffect(() => {
    if (!authMeta) {
      setReleaseUpdateAvailable(false);
      return;
    }
    let cancelled = false;
    let activeAbort: AbortController | null = null;

    const checkRelease = () => {
      activeAbort?.abort();
      const ctrl = new AbortController();
      activeAbort = ctrl;
      void client
        .getSystemUpdates("release", false, ctrl.signal)
        .then((resp) => {
          if (cancelled || ctrl.signal.aborted) return;
          setReleaseUpdateAvailable(hasFleetUpdateAvailable(resp));
        })
        .catch(() => {
          // Fail silently on transient network or GitHub API errors
        });
    };

    checkRelease();
    const timer = setInterval(checkRelease, 30 * 60 * 1000);
    return () => {
      cancelled = true;
      clearInterval(timer);
      activeAbort?.abort();
    };
  }, [authMeta, client]);

  const openSettings = useCallback(
    (section?: SettingsSection) => {
      if (section) {
        setSettingsModalSection(section);
        return;
      }
      if (releaseUpdateAvailable && (!activeMachine || !activeMachineSkillsNeedsUpdate)) {
        setSettingsModalSection("system_updates");
        return;
      }
      setSettingsModalSection("machine_skills");
    },
    [releaseUpdateAvailable, activeMachine, activeMachineSkillsNeedsUpdate]
  );

  const handleSelectMachine = useCallback((id: string) => {
    setNav((prev) => ({
      ...prev,
      selectedMachineId: id,
      focusedProject:
        prev.focusedProject && prev.focusedProject.machineId !== id
          ? null
          : prev.focusedProject,
    }));
  }, []);

  const syncedActiveSession = useMemo(() => {
    if (!nav.activeSessionKey) return null;
    const match = allSessions.find((s) => sessionCompositeKey(s) === nav.activeSessionKey);
    if (match) return match;
    if (fallbackActiveSession && sessionCompositeKey(fallbackActiveSession) === nav.activeSessionKey) {
      return fallbackActiveSession;
    }
    return null;
  }, [allSessions, nav.activeSessionKey, fallbackActiveSession]);
  syncedActiveSessionRef.current = syncedActiveSession;

  // Preserve & restore scroll positions on mobile when navigating between lists and SessionChatView.
  const currentMainViewKey = syncedActiveSession
    ? `chat:${nav.activeSessionKey}`
    : nav.section === "inbox"
      ? `inbox:${activeMachineId ?? "default"}`
      : nav.section === "tasks"
        ? `tasks:${activeMachineId ?? "default"}`
        : nav.focusedProject
          ? `project:${nav.focusedProject.machineId}:${nav.focusedProject.projectId}`
          : `workspace:${activeMachineId ?? "default"}`;

  const saveCurrentScroll = useCallback(() => {
    const el = mainScrollRef.current;
    if (el && prevMainViewKeyRef.current && !prevMainViewKeyRef.current.startsWith("chat:")) {
      savedScrollTopRef.current[prevMainViewKeyRef.current] = el.scrollTop;
    }
  }, []);

  const handleViewToastTasks = useCallback(
    (toast: TaskApprovalToastItem) => {
      dismissApprovalToast(toast.id);
      if (isDesktopRef.current) {
        handleSelectMachine(toast.machineId);
        setExternalOpenTasksSeq((n) => n + 1);
      } else {
        saveCurrentScroll();
        setFallbackActiveSession(null);
        setNav((prev) => ({
          ...prev,
          selectedMachineId: toast.machineId,
          focusedProject:
            prev.focusedProject && prev.focusedProject.machineId !== toast.machineId
              ? null
              : prev.focusedProject,
          activeSessionKey: null,
          section: "tasks",
        }));
      }
    },
    [dismissApprovalToast, handleSelectMachine, saveCurrentScroll]
  );

  useEffect(() => {
    if (isDesktop) return;
    prevMainViewKeyRef.current = currentMainViewKey;
    const el = mainScrollRef.current;
    if (!el || currentMainViewKey.startsWith("chat:")) return;
    const saved = savedScrollTopRef.current[currentMainViewKey] ?? 0;
    requestAnimationFrame(() => {
      if (mainScrollRef.current) {
        mainScrollRef.current.scrollTop = saved;
      }
    });
  }, [currentMainViewKey, isDesktop]);

  const handleSelectSession = useCallback(
    (s: SessionSummary, source: ReturnTarget) => {
      saveCurrentScroll();
      setFallbackActiveSession(s);
      setNav((prev) => openSessionNav(prev, s, source));
    },
    [saveCurrentScroll]
  );

  const handleBackFromSession = useCallback(() => {
    setNav((prev) => closeSessionNav(prev));
  }, []);

  const handleLoggedIn = async (meta: { vault_salt: string; owner_pubkey: string }) => {
    setBannerErr("");
    setAuthMeta(meta);
    const loaded = await vault.tryLoadPersisted(meta.owner_pubkey).catch(() => false);
    setUnlocked(loaded);
  };

  const handleLogout = async () => {
    refreshEpochRef.current += 1;
    streamAbortRef.current?.abort();
    if (debounceTimerRef.current !== null) {
      clearTimeout(debounceTimerRef.current);
      debounceTimerRef.current = null;
    }
    refreshQueuedEpochRef.current = null;
    resetTaskNotificationsState();
    try {
      await client.logout();
    } catch {
      // proceed with local lock & logout
    }
    await client.clearCachedSnapshot().catch(() => {});
    await vault.lock(true).catch(() => {});
    setUnlocked(false);
    setShowUnlock(false);
    setSettingsModalSection(null);
    setReleaseUpdateAvailable(false);
    setEnrollModal(null);
    setNewSessionDefaults(null);
    setFallbackActiveSession(null);
    setCreatedSessionForDesktop(null);
    setNav(initialNavState());
    setMachines([]);
    setSessionsByMachine({});
    setBannerErr("");
    setAuthMeta(null);
  };

  const toggleMachineMode = async (machineId: string, nextMode: "control" | "readonly") => {
    if (!vault.isUnlocked()) {
      setShowUnlock(true);
      return;
    }
    setBannerErr("");
    try {
      const signed = await vault.signWriteEnvelope(machineId, "set_machine_mode", {
        mode: nextMode,
      });
      const resp = await client.rpc(machineId, "set_machine_mode", signed);
      if (resp.error) {
        setBannerErr(`${resp.error.code}: ${resp.error.message}`);
        return;
      }
      await refreshAll();
    } catch (e) {
      setBannerErr(e instanceof Error ? e.message : "Failed to switch machine mode");
    }
  };

  const handleTogglePin = async (session: SessionSummary) => {
    const nextPinned = !session.pinned;
    setBannerErr("");
    setSessionsByMachine((prev) => {
      const list = prev[session.machine_id];
      if (!list) return prev;
      return {
        ...prev,
        [session.machine_id]: list.map((item) =>
          item.agent_type === session.agent_type && item.session_id === session.session_id
            ? { ...item, pinned: nextPinned }
            : item
        ),
      };
    });
    try {
      const resp = await client.rpc(session.machine_id, "set_pin", {
        agent: session.agent_type,
        session_id: session.session_id,
        pinned: nextPinned,
      });
      if (resp.error) {
        setBannerErr(`${resp.error.code}: ${resp.error.message}`);
        void refreshAll();
      } else {
        void refreshAll();
      }
    } catch (e) {
      setBannerErr(e instanceof Error ? e.message : "Failed to update pin");
      void refreshAll();
    }
  };

  const handleDismissError = useCallback(
    async (session: SessionSummary): Promise<string | null> => {
      setBannerErr("");
      const prevStatus = session.status;
      const prevLastError = session.last_error;
      const prevLastErrorAt = session.last_error_at;

      const clearErrorFields = (item: SessionSummary): SessionSummary =>
        item.status === "error"
          ? { ...item, status: "idle", last_error: undefined, last_error_at: undefined }
          : item;

      setSessionsByMachine((prev) => {
        const list = prev[session.machine_id];
        if (!list) return prev;
        return {
          ...prev,
          [session.machine_id]: list.map((item) =>
            item.agent_type === session.agent_type && item.session_id === session.session_id
              ? clearErrorFields(item)
              : item
          ),
        };
      });
      setFallbackActiveSession((prev) =>
        prev &&
        prev.machine_id === session.machine_id &&
        prev.agent_type === session.agent_type &&
        prev.session_id === session.session_id
          ? clearErrorFields(prev)
          : prev
      );

      const revertOnError = (msg: string): string => {
        const restore = (item: SessionSummary): SessionSummary =>
          item.status === "idle"
            ? {
                ...item,
                status: prevStatus,
                last_error: prevLastError,
                last_error_at: prevLastErrorAt,
              }
            : item;
        setSessionsByMachine((prev) => {
          const list = prev[session.machine_id];
          if (!list) return prev;
          return {
            ...prev,
            [session.machine_id]: list.map((item) =>
              item.agent_type === session.agent_type && item.session_id === session.session_id
                ? restore(item)
                : item
            ),
          };
        });
        setFallbackActiveSession((prev) =>
          prev &&
          prev.machine_id === session.machine_id &&
          prev.agent_type === session.agent_type &&
          prev.session_id === session.session_id
            ? restore(prev)
            : prev
        );
        setBannerErr(msg);
        return msg;
      };

      try {
        const resp = await client.dismissError(
          session.machine_id,
          session.agent_type,
          session.session_id
        );
        if (resp.error) {
          return revertOnError(`${resp.error.code}: ${resp.error.message}`);
        }
        return null;
      } catch (e) {
        return revertOnError(e instanceof Error ? e.message : "Failed to dismiss error");
      }
    },
    [client]
  );

  const openAddMachine = async () => {
    setBannerErr("");
    try {
      const res = await client.createPairingToken();
      setCopiedEnroll(false);
      setEnrollModal({
        command: res.enroll_command,
        fingerprint: res.owner_fingerprint,
        expiresAt: res.expires_at,
      });
    } catch (e) {
      setBannerErr(e instanceof Error ? e.message : "Failed to create pairing token");
    }
  };

  const toggleUnlock = () => {
    if (unlocked) {
      void vault
        .lock(true)
        .catch(() => {})
        .then(() => setUnlocked(false));
    } else {
      setShowUnlock(true);
    }
  };

  if (!checkedAuth) {
    return (
      <div className="h-dvh flex items-center justify-center bg-canvas text-xs text-fg-muted">
        Loading...
      </div>
    );
  }
  if (!authMeta) {
    return <LoginView client={client} onLoggedIn={(m) => void handleLoggedIn(m)} />;
  }

  const focusedMachineObj = nav.focusedProject
    ? machines.find((m) => m.machine_id === nav.focusedProject?.machineId) ?? null
    : null;
  const onlineCount = machines.filter((m) => m.online).length;

  return (
    <>
      {isDesktop ? (
        /* Desktop (>= 1024px): Global Header + Orca / VS Code 3-zone Workbench */
        <DesktopWorkbench
          client={client}
          vault={vault}
          machines={machines}
          sessions={allSessions}
          actionableCount={actionableCount}
          selectedMachineId={activeMachineId}
          expandedProjectIds={nav.expandedProjectIds}
          unlocked={unlocked}
          bannerErr={bannerErr}
          onDismissBannerErr={() => setBannerErr("")}
          onSelectMachine={handleSelectMachine}
          onToggleExpandProject={(mId, pId) =>
            setNav((prev) => toggleProjectExpandedNav(prev, mId, pId))
          }
          onTogglePin={(s) => void handleTogglePin(s)}
          onDismissError={handleDismissError}
          onToggleMode={(id, mode) => void toggleMachineMode(id, mode)}
          onOpenAddMachine={() => void openAddMachine()}
          onOpenSettings={openSettings}
          skillsNeedsUpdate={activeMachineSkillsNeedsUpdate}
          releaseUpdateAvailable={releaseUpdateAvailable}
          onOpenNewSession={(opts) => setNewSessionDefaults(opts ?? {})}
          onToggleUnlock={toggleUnlock}
          onRequestUnlock={() => setShowUnlock(true)}
          onLogout={() => void handleLogout()}
          onSessionChanged={handleSessionChanged}
          onSessionRebound={handleSessionRebound}
          reboundEvent={reboundEvent}
          syncGeneration={syncGeneration}
          externalOpenSession={createdSessionForDesktop}
          onConsumeExternalOpenSession={() => setCreatedSessionForDesktop(null)}
          tasksNeedsYouCount={activeTasksNeedsYouCount}
          tasksNeedsYouByMachine={tasksNeedsYouByMachine}
          onTasksNeedsYouCountChange={handleTasksNeedsYouCountChange}
          onTasksVisibleChange={handleDesktopTasksVisibleChange}
          externalOpenTasksSeq={externalOpenTasksSeq}
        />
      ) : (
        /* Mobile (< 1024px): Global Header + Standalone Full-Screen Pages */
        <div className="h-dvh flex flex-col bg-canvas text-fg overflow-hidden">
          {!syncedActiveSession && (
            <header className="h-12 shrink-0 border-b border-line-subtle bg-surface-subtle px-2.5 sm:px-3 flex items-center justify-between gap-1.5 sm:gap-2 z-30">
              <div className="flex items-center gap-1.5 sm:gap-2 min-w-0 flex-1">
                <div className="flex items-center gap-1.5 shrink-0">
                  <span
                    className={`h-2 w-2 rounded-full shrink-0 ${
                      onlineCount > 0 ? "bg-success-solid" : "bg-fg-faint"
                    }`}
                  />
                  <span className="text-[13px] font-semibold tracking-tight text-fg">
                    Hydra
                  </span>
                </div>
                <span className="h-4 w-px bg-line shrink-0" aria-hidden="true" />
                <GlobalMachineSelector
                  machines={machines}
                  activeMachine={activeMachine}
                  unreadByMachine={unreadByMachine}
                  tasksNeedsYouByMachine={tasksNeedsYouByMachine}
                  onSelectMachine={handleSelectMachine}
                  onToggleMode={(id, mode) => void toggleMachineMode(id, mode)}
                  onOpenAddMachine={() => void openAddMachine()}
                  onOpenSettings={() => openSettings()}
                  skillsNeedsUpdate={activeMachineSkillsNeedsUpdate}
                  releaseUpdateAvailable={releaseUpdateAvailable}
                  compact
                />
              </div>
              <div className="flex items-center gap-1 sm:gap-1.5 shrink-0">
                <button
                  type="button"
                  onClick={toggleUnlock}
                  aria-label={unlocked ? "Signing Key Unlocked" : "Unlock Signing Key"}
                  title={unlocked ? "Signing Key Unlocked" : "Unlock Signing Key"}
                  className={`h-7 sm:h-8 inline-flex items-center justify-center gap-1 rounded-lg border px-1.5 sm:px-2.5 text-[11px] font-medium transition ${
                    unlocked
                      ? "border-success-line bg-success-subtle text-success"
                      : "border-warning-line bg-warning-subtle text-warning"
                  }`}
                >
                  {unlocked ? <KeyRound className="h-3.5 w-3.5" /> : <Lock className="h-3.5 w-3.5" />}
                  <span className="hidden sm:inline">{unlocked ? "Unlocked" : "Unlock"}</span>
                </button>
                <button
                  type="button"
                  onClick={() => void handleLogout()}
                  aria-label="Logout"
                  className="h-7 w-7 sm:h-8 sm:w-8 inline-flex items-center justify-center rounded-lg border border-line text-fg-muted hover:bg-hover hover:text-fg transition"
                >
                  <LogOut className="h-3.5 w-3.5" />
                </button>
              </div>
            </header>
          )}

          {bannerErr && (
            <div role="alert" className="shrink-0 px-3 pt-2.5">
              <div className="max-w-3xl mx-auto rounded-lg border border-danger-line bg-danger-subtle px-3 py-2 text-xs text-danger flex items-center justify-between gap-2">
                <span className="font-mono break-all">{bannerErr}</span>
                <button
                  type="button"
                  onClick={() => setBannerErr("")}
                  className="text-[11px] text-danger hover:text-fg shrink-0 transition"
                >
                  Dismiss
                </button>
              </div>
            </div>
          )}

          {syncedActiveSession ? (
            <div className="flex-1 min-h-0 overflow-hidden">
              <SessionChatView
                client={client}
                vault={vault}
                session={syncedActiveSession}
                machine={
                  machines.find((m) => m.machine_id === syncedActiveSession.machine_id) ?? null
                }
                pinnedSessions={pinnedSessions}
                onBack={handleBackFromSession}
                onSelectSession={(s) => handleSelectSession(s, nav.returnTo)}
                onTogglePin={(s) => void handleTogglePin(s)}
                onDismissError={handleDismissError}
                onRequestUnlock={() => setShowUnlock(true)}
                onSessionChanged={handleSessionChanged}
                onSessionRebound={handleSessionRebound}
                syncGeneration={syncGeneration}
              />
            </div>
          ) : (
            <main
              ref={mainScrollRef}
              className={`flex-1 min-h-0 ${
                nav.section === "tasks" ? "overflow-hidden" : "overflow-y-auto pb-20"
              }`}
            >
              {nav.section === "inbox" ? (
                <InboxView
                  machines={machines}
                  sessions={machineSessions}
                  activeSessionKey={nav.activeSessionKey}
                  onSelectSession={(s) => handleSelectSession(s, "inbox")}
                  onTogglePin={(s) => void handleTogglePin(s)}
                  onDismissError={handleDismissError}
                />
              ) : nav.section === "tasks" ? (
                <TasksView
                  key={activeMachineId ?? "none"}
                  client={client}
                  vault={vault}
                  machines={machines}
                  selectedMachineId={activeMachineId}
                  onRequestUnlock={() => setShowUnlock(true)}
                  onNeedsYouCountChange={handleActiveTasksNeedsYouCountChange}
                  onOpenMachineSettings={() => openSettings("machine_skills")}
                  skillsNeedsUpdate={activeMachineSkillsNeedsUpdate}
                  onOpenBotSession={(opts) => {
                    const sKey = `${opts.machineId}:${opts.agentType}:${opts.sessionId}`;
                    const existing = allSessions.find((s) => sessionCompositeKey(s) === sKey);
                    const target: SessionSummary = existing ?? {
                      machine_id: opts.machineId,
                      agent_type: opts.agentType,
                      project_id: opts.projectPath || "bot-task",
                      project_name:
                        opts.projectPath.split("/").filter(Boolean).pop() || "Bot Task",
                      project_path: opts.projectPath,
                      is_git_repo: true,
                      session_id: opts.sessionId,
                      title: opts.title,
                      status: opts.status ?? "idle",
                      control_mode: "managed",
                      is_automated: true,
                      is_bot: true,
                      last_content_seq: 0,
                      last_read_seq: 0,
                      has_unread: false,
                      watched: false,
                      last_completed_at: Math.floor(Date.now() / 1000),
                    };
                    setFallbackActiveSession(target);
                    handleSelectSession(target, "tasks");
                  }}
                />
              ) : nav.focusedProject ? (
                <ProjectDetailView
                  machine={focusedMachineObj}
                  sessions={allSessions}
                  machineId={nav.focusedProject.machineId}
                  projectId={nav.focusedProject.projectId}
                  agentFilter={nav.agentFilter}
                  showAutomated={nav.showAutomated}
                  activeSessionKey={nav.activeSessionKey}
                  onBack={() => {
                    saveCurrentScroll();
                    setNav((prev) => closeProjectNav(prev));
                  }}
                  onChangeAgentFilter={(agent) =>
                    setNav((prev) => ({ ...prev, agentFilter: agent }))
                  }
                  onToggleShowAutomated={() =>
                    setNav((prev) => ({ ...prev, showAutomated: !prev.showAutomated }))
                  }
                  onSelectSession={(s) => handleSelectSession(s, "project")}
                  onTogglePin={(s) => void handleTogglePin(s)}
                  onOpenNewSession={(opts) => setNewSessionDefaults(opts)}
                />
              ) : (
                <WorkspaceView
                  machines={machines}
                  sessions={machineSessions}
                  selectedMachineId={activeMachineId}
                  expandedProjectIds={nav.expandedProjectIds}
                  activeSessionKey={nav.activeSessionKey}
                  onToggleExpandProject={(mId, pId) =>
                    setNav((prev) => toggleProjectExpandedNav(prev, mId, pId))
                  }
                  onOpenProjectHistory={(mId, pId) => {
                    saveCurrentScroll();
                    setNav((prev) => openProjectNav(prev, mId, pId));
                  }}
                  onSelectSession={(s) => handleSelectSession(s, "workspace")}
                  onTogglePin={(s) => void handleTogglePin(s)}
                  onOpenAddMachine={() => void openAddMachine()}
                  onOpenNewSession={(opts) => setNewSessionDefaults(opts ?? {})}
                />
              )}
            </main>
          )}

          {!syncedActiveSession && (
            <nav
              aria-label="Primary navigation"
              className="fixed bottom-0 left-0 right-0 z-30 border-t border-line-subtle bg-surface-subtle/95 backdrop-blur safe-nav-pb"
            >
              <div className="grid grid-cols-3 px-2 pt-1.5">
                <button
                  type="button"
                  onClick={() => {
                    saveCurrentScroll();
                    setNav((prev) => ({ ...prev, section: "inbox" }));
                  }}
                  className={`h-11 flex flex-col items-center justify-center gap-0.5 rounded-lg text-[11px] font-medium transition ${
                    nav.section === "inbox" ? "text-fg" : "text-fg-muted"
                  }`}
                >
                  <span className="relative">
                    <InboxIcon className="h-4 w-4" />
                    {actionableCount > 0 && (
                      <span className="absolute -top-1.5 -right-3 min-w-[16px] h-4 rounded-full bg-success-solid px-1 text-[9.5px] font-bold text-fg dark:text-canvas flex items-center justify-center tabular-nums">
                        {actionableCount > 99 ? "99+" : actionableCount}
                      </span>
                    )}
                  </span>
                  <span>Inbox</span>
                </button>
                <button
                  type="button"
                  onClick={() => {
                    saveCurrentScroll();
                    setNav((prev) => ({ ...prev, section: "workspace" }));
                  }}
                  className={`h-11 flex flex-col items-center justify-center gap-0.5 rounded-lg text-[11px] font-medium transition ${
                    nav.section === "workspace" ? "text-fg" : "text-fg-muted"
                  }`}
                >
                  <FolderKanban className="h-4 w-4" />
                  <span>Workspace</span>
                </button>
                <button
                  type="button"
                  onClick={() => {
                    saveCurrentScroll();
                    setNav((prev) => ({ ...prev, section: "tasks" }));
                  }}
                  className={`h-11 flex flex-col items-center justify-center gap-0.5 rounded-lg text-[11px] font-medium transition ${
                    nav.section === "tasks" ? "text-fg" : "text-fg-muted"
                  }`}
                >
                  <span className="relative">
                    <Bot className="h-4 w-4" />
                    {activeTasksNeedsYouCount > 0 && (
                      <span className="absolute -top-1.5 -right-3 min-w-[16px] h-4 rounded-full bg-warning-solid px-1 text-[9.5px] font-bold text-fg dark:text-canvas flex items-center justify-center tabular-nums">
                        {activeTasksNeedsYouCount > 99 ? "99+" : activeTasksNeedsYouCount}
                      </span>
                    )}
                  </span>
                  <span>Tasks</span>
                </button>
              </div>
            </nav>
          )}
        </div>
      )}

      {/* Floating Task Approval / Needs You Toasts */}
      <TaskApprovalToast
        toasts={approvalToasts}
        onViewTasks={handleViewToastTasks}
        onDismiss={dismissApprovalToast}
      />

      {/* Shared Modals */}
      {newSessionDefaults && (
        <NewSessionModal
          client={client}
          vault={vault}
          machines={machines}
          sessions={allSessions}
          defaultMachineId={newSessionDefaults.machineId ?? activeMachineId ?? undefined}
          defaultProjectPath={newSessionDefaults.projectPath}
          defaultAgent={newSessionDefaults.agent}
          onClose={() => setNewSessionDefaults(null)}
          onRequestUnlock={() => setShowUnlock(true)}
          onCreated={(created) => {
            setNewSessionDefaults(null);
            handleSessionChanged();
            if (created && created.session_id) {
              if (isDesktop) {
                setCreatedSessionForDesktop(created);
              } else {
                handleSelectSession(created, nav.focusedProject ? "project" : "workspace");
              }
            }
          }}
        />
      )}

      {settingsModalSection && (
        <SettingsModal
          client={client}
          vault={vault}
          machines={machines}
          activeMachine={activeMachine}
          sessions={allSessions}
          initialSection={settingsModalSection}
          skillsNeedsUpdate={activeMachineSkillsNeedsUpdate}
          releaseUpdateAvailable={releaseUpdateAvailable}
          onToggleMode={(id, mode) => void toggleMachineMode(id, mode)}
          onRequestUnlock={() => setShowUnlock(true)}
          onSkillsStatusUpdated={(machineId, st) => {
            setSkillsNeedsUpdateByMachine((prev) => ({
              ...prev,
              [machineId]: Boolean(st.needs_update),
            }));
          }}
          onReleaseStatusChange={(avail) => setReleaseUpdateAvailable(avail)}
          onFleetUpdated={() => void refreshAll()}
          onClose={() => setSettingsModalSection(null)}
        />
      )}

      {showUnlock && (
        <VaultUnlockModal
          vault={vault}
          vaultSalt={authMeta.vault_salt}
          ownerPubKey={authMeta.owner_pubkey}
          onUnlocked={() => {
            setUnlocked(true);
            setShowUnlock(false);
          }}
          onClose={() => setShowUnlock(false)}
        />
      )}

      {enrollModal && (
        <div
          className="fixed inset-0 z-50 flex items-end sm:items-center justify-center bg-overlay backdrop-blur-xs p-0 sm:p-4"
          role="dialog"
          aria-modal="true"
          aria-label="Enroll New Machine"
        >
          <div className="w-full sm:max-w-lg rounded-t-2xl sm:rounded-2xl border border-line bg-surface p-5 space-y-3 shadow-2xl safe-pb">
            <h3 className="text-sm font-semibold tracking-tight text-fg">
              Enroll New Machine (10-min one-time token)
            </h3>
            <p className="text-[11px] text-fg-muted font-mono break-all">
              Owner key fingerprint: {enrollModal.fingerprint}
            </p>
            <pre className="rounded-lg border border-line-subtle bg-code p-3 text-xs font-mono text-code-fg overflow-x-auto whitespace-pre-wrap break-all">
              {enrollModal.command}
            </pre>
            <div className="flex justify-end gap-2 pt-1">
              <button
                type="button"
                onClick={() => {
                  void navigator.clipboard
                    .writeText(enrollModal.command)
                    .then(() => {
                      setCopiedEnroll(true);
                      setTimeout(() => setCopiedEnroll(false), 1500);
                    })
                    .catch(() => {});
                }}
                className="rounded-lg bg-accent hover:bg-accent-hover px-3.5 py-2 text-xs font-semibold text-accent-fg transition"
              >
                {copiedEnroll ? "Copied!" : "Copy Command"}
              </button>
              <button
                type="button"
                onClick={() => setEnrollModal(null)}
                className="rounded-lg border border-line hover:bg-hover px-3.5 py-2 text-xs text-fg-secondary hover:text-fg transition"
              >
                Close
              </button>
            </div>
          </div>
        </div>
      )}
    </>
  );
}
