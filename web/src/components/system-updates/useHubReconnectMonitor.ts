import { useCallback, useEffect, useRef, useState } from "react";
import type {
  ACtrlsClient,
  FleetUpdateSnapshot,
  SystemVersionResponse,
} from "@actrls/protocol";
import { versionMatchesTarget } from "../../utils/systemUpdates.js";

export type ReconnectState =
  | { phase: "idle" }
  | { phase: "polling"; attempts: number; sawDisconnect: boolean }
  | { phase: "verified"; version: SystemVersionResponse }
  | { phase: "rollback_suspected"; version: SystemVersionResponse; expectedVersion: string }
  | { phase: "timeout" };

export const HUB_RECONNECT_GRACE_MS = 2500;
export const HUB_RECONNECT_POLL_MS = 1500;
export const HUB_RECONNECT_MAX_ATTEMPTS = 60;

export function buildHubRestartKey(
  rollout: FleetUpdateSnapshot | null,
  reconnectNonce: number
): string | null {
  if (!rollout) return null;
  if (rollout.status !== "restarting_hub" && rollout.hub?.status !== "restarting") {
    return null;
  }
  return `${rollout.rollout_id}:${rollout.version}:${rollout.commit ?? ""}:${rollout.channel}:${reconnectNonce}`;
}

export function applyVerifiedRolloutSnapshot(
  prev: FleetUpdateSnapshot,
  nowUnixSec = Math.floor(Date.now() / 1000)
): FleetUpdateSnapshot {
  const anyAgentFailed = prev.machines.some((m) => m.status === "failed");
  const nowUnix = Math.max(prev.updated_at, nowUnixSec);
  return {
    ...prev,
    status: anyAgentFailed ? "failed" : "completed",
    updated_at: nowUnix,
    hub: prev.hub
      ? { ...prev.hub, status: "completed", error: "", updated_at: nowUnix }
      : prev.hub,
  };
}

export function applyRollbackRolloutSnapshot(
  prev: FleetUpdateSnapshot,
  actualVersion: string,
  expectedVersion: string,
  nowUnixSec = Math.floor(Date.now() / 1000)
): FleetUpdateSnapshot {
  const nowUnix = Math.max(prev.updated_at, nowUnixSec);
  return {
    ...prev,
    status: "failed",
    updated_at: nowUnix,
    hub: prev.hub
      ? {
          ...prev.hub,
          status: "failed",
          error: `Reconnected on ${actualVersion} instead of ${expectedVersion} (automatic rollback suspected)`,
          updated_at: nowUnix,
        }
      : prev.hub,
  };
}

export interface UseHubReconnectMonitorOptions {
  client: ACtrlsClient;
  rollout: FleetUpdateSnapshot | null;
  onReconcileRollout: (
    rolloutId: string,
    transform: (prev: FleetUpdateSnapshot) => FleetUpdateSnapshot
  ) => void;
  onReconnected: () => void;
}

export interface UseHubReconnectMonitorResult {
  reconnectState: ReconnectState;
  resetReconnect: () => void;
  retryReconnect: () => void;
}

export function useHubReconnectMonitor({
  client,
  rollout,
  onReconcileRollout,
  onReconnected,
}: UseHubReconnectMonitorOptions): UseHubReconnectMonitorResult {
  const [reconnectState, setReconnectState] = useState<ReconnectState>({ phase: "idle" });
  const [reconnectNonce, setReconnectNonce] = useState(0);

  const rolloutSnapshotRef = useRef<FleetUpdateSnapshot | null>(rollout);
  rolloutSnapshotRef.current = rollout;
  const onReconcileRolloutRef = useRef(onReconcileRollout);
  onReconcileRolloutRef.current = onReconcileRollout;
  const onReconnectedRef = useRef(onReconnected);
  onReconnectedRef.current = onReconnected;

  const resetReconnect = useCallback(() => {
    setReconnectState({ phase: "idle" });
  }, []);

  const retryReconnect = useCallback(() => {
    setReconnectNonce((n) => n + 1);
  }, []);

  // Poll /healthz + /api/system/version when Hub enters restarting state.
  const hubRestartKey = buildHubRestartKey(rollout, reconnectNonce);

  useEffect(() => {
    const activeRollout = rolloutSnapshotRef.current;
    if (!hubRestartKey || !activeRollout) return;
    const targetVersion = activeRollout.version;
    const targetCommit = activeRollout.commit;
    const targetChannel = activeRollout.channel;
    const rolloutId = activeRollout.rollout_id;

    let cancelled = false;
    let timer: ReturnType<typeof setTimeout> | null = null;
    const abortCtrl = new AbortController();
    let sawDisconnect = false;
    let attempts = 0;

    setReconnectState({ phase: "polling", attempts: 0, sawDisconnect: false });

    const finishReconnect = (
      nextState: ReconnectState,
      transform: (prev: FleetUpdateSnapshot) => FleetUpdateSnapshot
    ) => {
      setReconnectState(nextState);
      onReconcileRolloutRef.current(rolloutId, transform);
      onReconnectedRef.current();
    };

    const step = async () => {
      if (cancelled) return;
      attempts += 1;
      setReconnectState({ phase: "polling", attempts, sawDisconnect });

      const healthy = await client.checkHealthz(abortCtrl.signal);
      if (cancelled) return;

      if (!healthy) {
        sawDisconnect = true;
        setReconnectState({ phase: "polling", attempts, sawDisconnect });
      } else {
        try {
          const ver = await client.getSystemVersion(abortCtrl.signal);
          if (cancelled) return;
          if (versionMatchesTarget(ver, targetVersion, targetCommit, targetChannel)) {
            finishReconnect(
              { phase: "verified", version: ver },
              (prev) => applyVerifiedRolloutSnapshot(prev)
            );
            return;
          }
          if (sawDisconnect) {
            finishReconnect(
              {
                phase: "rollback_suspected",
                version: ver,
                expectedVersion: targetVersion,
              },
              (prev) => applyRollbackRolloutSnapshot(prev, ver.version, targetVersion)
            );
            return;
          }
        } catch {
          if (cancelled) return;
          sawDisconnect = true;
        }
      }

      if (cancelled) return;
      if (attempts >= HUB_RECONNECT_MAX_ATTEMPTS) {
        setReconnectState({ phase: "timeout" });
        return;
      }
      timer = setTimeout(() => {
        void step();
      }, HUB_RECONNECT_POLL_MS);
    };

    // Brief grace delay matching Hub's 2s flush window before restart.
    timer = setTimeout(() => {
      void step();
    }, HUB_RECONNECT_GRACE_MS);

    return () => {
      cancelled = true;
      abortCtrl.abort();
      if (timer !== null) clearTimeout(timer);
    };
  }, [hubRestartKey, client]);

  return { reconnectState, resetReconnect, retryReconnect };
}
