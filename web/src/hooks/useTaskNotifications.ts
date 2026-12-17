import { useCallback, useEffect, useRef, useState } from "react";
import {
  ActionListTaskGroups,
  type HydraClient,
  type ListTaskGroupsResponse,
  type ListTasksResponse,
  type WireFrame,
} from "@hydra/protocol";
import type { TaskApprovalToastItem } from "../components/TaskApprovalToast.js";
import {
  APPROVAL_TOAST_TTL_MS,
  computeNeedsYouCount,
  enqueueTaskApprovalToast,
  extractTaskApprovalToast,
  shouldSuppressTaskApprovalToast,
} from "../components/tasks/tasksUtils.js";

export function normalizeStreamNeedsYouCount(raw: unknown): number | null {
  if (typeof raw !== "number" || !Number.isFinite(raw)) {
    return null;
  }
  return Math.max(0, Math.floor(raw));
}

export function pruneNeedsYouByValidMachines(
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

export function partitionToastsByValidMachines(
  toasts: ReadonlyArray<TaskApprovalToastItem>,
  validIds: ReadonlySet<string>
): { kept: TaskApprovalToastItem[]; removedIds: string[] } {
  const kept: TaskApprovalToastItem[] = [];
  const removedIds: string[] = [];
  for (const toast of toasts) {
    if (validIds.has(toast.machineId)) {
      kept.push(toast);
    } else {
      removedIds.push(toast.id);
    }
  }
  return { kept, removedIds };
}

export interface TaskToastVisibilityContext {
  activeMachineId: string | null;
  isDesktop: boolean;
  mobileNavSection: string;
  hasMobileActiveSession: boolean;
}

export interface UseTaskNotificationsOptions {
  client: HydraClient;
  authenticated: boolean;
  activeMachineId: string | null;
  activeMachineOnline: boolean;
  syncGeneration: number;
  getMachineName: (machineId: string) => string | undefined;
  getToastContext: () => TaskToastVisibilityContext;
}

export interface UseTaskNotificationsResult {
  tasksNeedsYouByMachine: Record<string, number>;
  approvalToasts: TaskApprovalToastItem[];
  refreshMachineNeedsYou: (machineId: string) => Promise<void>;
  scheduleMachineNeedsYouRefresh: (machineId: string) => void;
  handleTasksNeedsYouCountChange: (machineId: string, count: number) => void;
  syncStreamNeedsYou: (machineId: string, streamCount: number | undefined) => void;
  pruneRemovedMachines: (validIds: ReadonlySet<string>) => void;
  handleLiveTaskNotification: (frame: WireFrame) => void;
  dismissApprovalToast: (id: string) => void;
  setDesktopTasksVisible: (visible: boolean) => void;
  clearNeedsYouTimers: () => void;
  reset: () => void;
}

export function useTaskNotifications(
  options: UseTaskNotificationsOptions
): UseTaskNotificationsResult {
  const { client, authenticated, activeMachineId, activeMachineOnline, syncGeneration } = options;

  const [tasksNeedsYouByMachine, setTasksNeedsYouByMachine] = useState<Record<string, number>>({});
  const [approvalToasts, setApprovalToasts] = useState<TaskApprovalToastItem[]>([]);

  const optionsRef = useRef(options);
  optionsRef.current = options;

  const epochRef = useRef(0);
  const desktopTasksVisibleRef = useRef(false);
  const machinesWithStreamNeedsYouRef = useRef<Set<string>>(new Set());
  const needsYouReqSeqRef = useRef<Record<string, number>>({});
  const needsYouTimersRef = useRef<Map<string, ReturnType<typeof setTimeout>>>(new Map());

  const toastQueueRef = useRef<TaskApprovalToastItem[]>([]);
  const seenToastIdsRef = useRef<Set<string>>(new Set());
  const toastTimersRef = useRef<Map<string, ReturnType<typeof setTimeout>>>(new Map());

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

  const reset = useCallback(() => {
    epochRef.current += 1;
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
      epochRef.current += 1;
      clearNeedsYouTimers();
      clearToastTimers();
    };
  }, [clearNeedsYouTimers, clearToastTimers]);

  const refreshMachineNeedsYou = useCallback(
    async (machineId: string) => {
      if (!machineId) return;
      const epoch = epochRef.current;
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
        if (epoch !== epochRef.current || seq !== needsYouReqSeqRef.current[machineId]) {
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

  const syncStreamNeedsYou = useCallback(
    (machineId: string, streamCount: number | undefined) => {
      const count = normalizeStreamNeedsYouCount(streamCount);
      if (count !== null) {
        machinesWithStreamNeedsYouRef.current.add(machineId);
        needsYouReqSeqRef.current[machineId] = (needsYouReqSeqRef.current[machineId] ?? 0) + 1;
        setTasksNeedsYouByMachine((prev) =>
          prev[machineId] === count ? prev : { ...prev, [machineId]: count }
        );
      } else {
        machinesWithStreamNeedsYouRef.current.delete(machineId);
      }
    },
    []
  );

  const pruneRemovedMachines = useCallback((validIds: ReadonlySet<string>) => {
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
    const { kept, removedIds } = partitionToastsByValidMachines(toastQueueRef.current, validIds);
    if (removedIds.length > 0) {
      for (const removedId of removedIds) {
        const timer = toastTimersRef.current.get(removedId);
        if (timer !== undefined) {
          clearTimeout(timer);
          toastTimersRef.current.delete(removedId);
        }
      }
      toastQueueRef.current = kept;
      setApprovalToasts(kept);
    }
    setTasksNeedsYouByMachine((prev) => pruneNeedsYouByValidMachines(prev, validIds));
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
    const toast = extractTaskApprovalToast(frame, (mid) =>
      optionsRef.current.getMachineName(mid)
    );
    if (!toast) return;
    const ctx = optionsRef.current.getToastContext();
    if (
      shouldSuppressTaskApprovalToast({
        eventMachineId: toast.machineId,
        activeMachineId: ctx.activeMachineId,
        isDesktop: ctx.isDesktop,
        desktopTasksVisible: desktopTasksVisibleRef.current,
        mobileNavSection: ctx.mobileNavSection,
        hasMobileActiveSession: ctx.hasMobileActiveSession,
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

  const setDesktopTasksVisible = useCallback((visible: boolean) => {
    desktopTasksVisibleRef.current = visible;
  }, []);

  // Backward-compatible fallback for older agent-server binaries that omit tasks_needs_you
  // from list_sessions_summary.
  useEffect(() => {
    if (!authenticated || !activeMachineId || !activeMachineOnline) return;
    if (machinesWithStreamNeedsYouRef.current.has(activeMachineId)) return;
    void refreshMachineNeedsYou(activeMachineId);
  }, [authenticated, activeMachineId, activeMachineOnline, syncGeneration, refreshMachineNeedsYou]);

  return {
    tasksNeedsYouByMachine,
    approvalToasts,
    refreshMachineNeedsYou,
    scheduleMachineNeedsYouRefresh,
    handleTasksNeedsYouCountChange,
    syncStreamNeedsYou,
    pruneRemovedMachines,
    handleLiveTaskNotification,
    dismissApprovalToast,
    setDesktopTasksVisible,
    clearNeedsYouTimers,
    reset,
  };
}
