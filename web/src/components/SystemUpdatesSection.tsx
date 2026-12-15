import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ArrowUpCircle, Loader2, RefreshCw, Server } from "lucide-react";
import type {
  ACtrlsClient,
  FleetUpdateSnapshot,
  MachineInfo,
  NetworkAccelConfigView,
  SessionSummary,
  SystemUpdatesResponse,
  UpdateNodeStatus,
  VaultKeyManager,
} from "@actrls/protocol";
import {
  buildSignedFleetUpdateRequest,
  countActiveSessions,
  defaultFleetSelection,
  extractFleetUpdateSnapshot,
  formatTargetSummary,
  hasFleetUpdateAvailable,
  isNodeSelectable,
  isRolloutInProgress,
  mergeRolloutSnapshot,
  reconcileRolloutMachines,
  shortCommit,
  type FleetSelection,
  type RolloutSnapshotSource,
  type UpdateTab,
} from "../utils/systemUpdates.js";
import { FleetRolloutProgressCard } from "./system-updates/FleetRolloutProgressCard.js";
import { FleetTargetsChecklist } from "./system-updates/FleetTargetsChecklist.js";
import { UpdateAccelerationPanel } from "./system-updates/UpdateAccelerationPanel.js";
import { UpdateChannelDetails } from "./system-updates/UpdateChannelDetails.js";
import {
  useHubReconnectMonitor,
  type ReconnectState,
} from "./system-updates/useHubReconnectMonitor.js";

export type { ReconnectState, UpdateTab };

export interface SystemUpdatesSectionProps {
  client: ACtrlsClient;
  vault: VaultKeyManager;
  machines: MachineInfo[];
  sessions: SessionSummary[];
  onRequestUnlock: () => void;
  onReleaseStatusChange?: (available: boolean, resp?: SystemUpdatesResponse) => void;
  onFleetUpdated?: () => void;
  initialTab?: UpdateTab;
  initialReleaseData?: SystemUpdatesResponse | null;
  initialDevData?: SystemUpdatesResponse | null;
  initialRollout?: FleetUpdateSnapshot | null;
  initialHubNetworkConfig?: NetworkAccelConfigView | null;
  initialMachineNetworkConfigs?: Record<string, NetworkAccelConfigView>;
}

interface ChannelState {
  data: SystemUpdatesResponse | null;
  loading: boolean;
  error: string;
}

export function SystemUpdatesSection({
  client,
  vault,
  machines,
  sessions,
  onRequestUnlock,
  onReleaseStatusChange,
  onFleetUpdated,
  initialTab = "release",
  initialReleaseData = null,
  initialDevData = null,
  initialRollout = null,
  initialHubNetworkConfig = null,
  initialMachineNetworkConfigs,
}: SystemUpdatesSectionProps) {
  const [activeTab, setActiveTab] = useState<UpdateTab>(initialTab);
  const [channels, setChannels] = useState<Record<UpdateTab, ChannelState>>(() => ({
    release: { data: initialReleaseData, loading: false, error: "" },
    dev: { data: initialDevData, loading: false, error: "" },
  }));
  const [submitErr, setSubmitErr] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [continueOnAgentError, setContinueOnAgentError] = useState(true);

  const [selectionByTab, setSelectionByTab] = useState<Record<UpdateTab, FleetSelection>>(() => ({
    release: defaultFleetSelection(initialReleaseData),
    dev: defaultFleetSelection(initialDevData),
  }));

  const [rollout, setRollout] = useState<FleetUpdateSnapshot | null>(
    () =>
      initialRollout ??
      initialReleaseData?.active_rollout ??
      initialDevData?.active_rollout ??
      null
  );

  const releaseLoadedRef = useRef(Boolean(initialReleaseData));
  const rolloutCheckRef = useRef(Boolean(initialRollout));
  const reqSeqRef = useRef<Record<UpdateTab, number>>({ release: 0, dev: 0 });
  const onReleaseStatusChangeRef = useRef(onReleaseStatusChange);
  onReleaseStatusChangeRef.current = onReleaseStatusChange;
  const onFleetUpdatedRef = useRef(onFleetUpdated);
  onFleetUpdatedRef.current = onFleetUpdated;
  const activeTabRef = useRef(activeTab);
  activeTabRef.current = activeTab;
  const rolloutRef = useRef<FleetUpdateSnapshot | null>(rollout);
  rolloutRef.current = rollout;
  const submittingRef = useRef(false);
  const onHubReconnectedRef = useRef<() => void>(() => {});

  const reconcileRollout = useCallback(
    (rolloutId: string, transform: (prev: FleetUpdateSnapshot) => FleetUpdateSnapshot) => {
      if (rolloutRef.current && rolloutRef.current.rollout_id === rolloutId) {
        rolloutRef.current = transform(rolloutRef.current);
      }
      setRollout((prev) => {
        if (!prev || prev.rollout_id !== rolloutId) return prev;
        return transform(prev);
      });
    },
    []
  );

  const handleHubReconnected = useCallback(() => {
    onHubReconnectedRef.current();
  }, []);

  const { reconnectState, resetReconnect, retryReconnect } = useHubReconnectMonitor({
    client,
    rollout,
    onReconcileRollout: reconcileRollout,
    onReconnected: handleHubReconnected,
  });

  const applyRolloutSnapshot = useCallback(
    (snap: FleetUpdateSnapshot, source: RolloutSnapshotSource) => {
      const prevSnap = rolloutRef.current;
      const merged = mergeRolloutSnapshot(prevSnap, snap, source);
      if (prevSnap && merged.rollout_id !== prevSnap.rollout_id) {
        resetReconnect();
      }
      rolloutRef.current = merged;
      setRollout((prev) => mergeRolloutSnapshot(prev, snap, source));
    },
    [resetReconnect]
  );

  const loadChannelUpdates = useCallback(
    async (channel: UpdateTab, refresh: boolean) => {
      const seq = ++reqSeqRef.current[channel];
      setChannels((prev) => ({
        ...prev,
        [channel]: { ...prev[channel], loading: true, error: "" },
      }));
      try {
        const resp = await client.getSystemUpdates(channel, refresh);
        if (seq !== reqSeqRef.current[channel]) return;
        if (channel === "release") {
          releaseLoadedRef.current = true;
        }
        setChannels((prev) => ({
          ...prev,
          [channel]: { ...prev[channel], data: resp },
        }));
        setSelectionByTab((prev) => ({
          ...prev,
          [channel]: defaultFleetSelection(resp),
        }));
        if (channel === "release") {
          onReleaseStatusChangeRef.current?.(hasFleetUpdateAvailable(resp), resp);
        }
        if (resp.active_rollout) {
          applyRolloutSnapshot(resp.active_rollout, "poll");
        }
      } catch (e) {
        if (seq !== reqSeqRef.current[channel]) return;
        const fallback =
          channel === "release"
            ? "Failed to check release updates"
            : "Failed to check dev updates";
        setChannels((prev) => ({
          ...prev,
          [channel]: { ...prev[channel], error: e instanceof Error ? e.message : fallback },
        }));
      } finally {
        if (seq === reqSeqRef.current[channel]) {
          setChannels((prev) => ({
            ...prev,
            [channel]: { ...prev[channel], loading: false },
          }));
        }
      }
    },
    [client, applyRolloutSnapshot]
  );

  onHubReconnectedRef.current = () => {
    onFleetUpdatedRef.current?.();
    void loadChannelUpdates("release", true);
    if (activeTabRef.current === "dev") {
      void loadChannelUpdates("dev", true);
    }
  };

  // Auto-fetch Release tab on open (Dev tab NEVER auto-fetches).
  useEffect(() => {
    if (activeTab === "release" && !releaseLoadedRef.current) {
      releaseLoadedRef.current = true;
      void loadChannelUpdates("release", false);
    }
  }, [activeTab, loadChannelUpdates]);

  // Restore any active/recent fleet rollout snapshot on mount.
  useEffect(() => {
    if (rolloutCheckRef.current) return;
    rolloutCheckRef.current = true;
    let cancelled = false;
    void client
      .getFleetUpdateStatus()
      .then((snap) => {
        if (cancelled || !snap) return;
        applyRolloutSnapshot(snap, "poll");
      })
      .catch(() => {
        // ignore transient status errors
      });
    return () => {
      cancelled = true;
    };
  }, [client, applyRolloutSnapshot]);

  // Subscribe to live system.fleet_update WS events.
  useEffect(() => {
    return client.subscribeEvent((frame) => {
      const snap = extractFleetUpdateSnapshot(frame);
      if (!snap) return;
      applyRolloutSnapshot(snap, "ws");
    });
  }, [client, applyRolloutSnapshot]);

  const releaseState = channels.release;
  const devState = channels.dev;
  const activeChannel = channels[activeTab];
  const activeData = activeChannel.data;
  const selection = selectionByTab[activeTab];
  const rolloutRunning =
    (isRolloutInProgress(rollout) &&
      reconnectState.phase !== "timeout" &&
      reconnectState.phase !== "rollback_suspected" &&
      reconnectState.phase !== "verified") ||
    reconnectState.phase === "polling";

  const activeSessionCount = useMemo(() => countActiveSessions(sessions), [sessions]);
  const onlineMachineCount = useMemo(() => machines.filter((m) => m.online).length, [machines]);
  const hubSummaryNode: UpdateNodeStatus | null =
    releaseState.data?.hub ?? devState.data?.hub ?? null;

  const toggleHubSelection = () => {
    if (!activeData || !isNodeSelectable(activeData.hub) || rolloutRunning) return;
    setSelectionByTab((prev) => ({
      ...prev,
      [activeTab]: { ...prev[activeTab], selectHub: !prev[activeTab].selectHub },
    }));
  };

  const toggleMachineSelection = (machineId: string) => {
    if (!activeData || rolloutRunning) return;
    const node = activeData.machines.find((m) => m.machine_id === machineId);
    if (!node || !isNodeSelectable(node)) return;
    setSelectionByTab((prev) => {
      const cur = prev[activeTab].selectedMachineIds;
      const next = cur.includes(machineId)
        ? cur.filter((id) => id !== machineId)
        : [...cur, machineId];
      return {
        ...prev,
        [activeTab]: { ...prev[activeTab], selectedMachineIds: next },
      };
    });
  };

  const selectedCount = (selection.selectHub ? 1 : 0) + selection.selectedMachineIds.length;
  const targetSummary = formatTargetSummary(
    selection.selectHub,
    selection.selectedMachineIds.length
  );

  const handleStartFleetUpdate = async () => {
    if (
      submittingRef.current ||
      !activeData?.available ||
      !activeData.manifest ||
      selectedCount === 0 ||
      rolloutRunning
    ) {
      return;
    }
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }

    submittingRef.current = true;
    setSubmitting(true);
    setSubmitErr("");
    resetReconnect();
    try {
      const req = await buildSignedFleetUpdateRequest({
        vault,
        channel: activeTab,
        manifest: activeData.manifest,
        hub: activeData.hub,
        machines: activeData.machines,
        selectHub: selection.selectHub,
        selectedMachineIds: selection.selectedMachineIds,
        continueOnAgentError,
      });
      const snap = await client.startFleetUpdate(req);
      applyRolloutSnapshot(snap, "start");
    } catch (e) {
      setSubmitErr(e instanceof Error ? e.message : "Failed to start fleet update");
    } finally {
      submittingRef.current = false;
      setSubmitting(false);
    }
  };

  const handleDismissRollout = () => {
    rolloutRef.current = null;
    setRollout(null);
    resetReconnect();
  };

  const displayRollout = useMemo(
    () => reconcileRolloutMachines(rollout, machines),
    [rollout, machines]
  );

  const releaseUpdateAvail = hasFleetUpdateAvailable(releaseState.data);
  const devUpdateAvail = hasFleetUpdateAvailable(devState.data);

  return (
    <div className="flex-1 min-h-0 flex flex-col">
      {/* Section Header + Channel Tabs */}
      <div className="shrink-0 flex flex-wrap items-center justify-between gap-2 border-b border-white/[0.06] px-5 py-3 bg-[#0D0F14]/60">
        <div className="inline-flex items-center rounded-lg border border-white/[0.08] bg-[#090A0D] p-0.5">
          {(["release", "dev"] as const).map((tab) => {
            const isRelease = tab === "release";
            const hasDot = isRelease ? releaseUpdateAvail : devUpdateAvail;
            return (
              <button
                key={tab}
                type="button"
                role="tab"
                aria-selected={activeTab === tab}
                onClick={() => setActiveTab(tab)}
                className={`${
                  isRelease ? "relative " : ""
                }h-7 px-3 rounded-md text-xs font-medium transition inline-flex items-center gap-1.5 ${
                  activeTab === tab
                    ? "bg-white/[0.1] text-zinc-100 shadow-xs"
                    : "text-zinc-400 hover:text-zinc-200"
                }`}
              >
                <span>{isRelease ? "Release" : "Dev"}</span>
                {hasDot && (
                  <span
                    aria-hidden="true"
                    className={`h-1.5 w-1.5 rounded-full ${
                      isRelease ? "bg-amber-400" : "bg-sky-400"
                    }`}
                  />
                )}
              </button>
            );
          })}
        </div>

        <div className="flex items-center gap-2">
          {hubSummaryNode && (
            <span className="text-[11px] font-mono text-zinc-400 hidden sm:inline">
              Hub {hubSummaryNode.version || "dev-local"}
              {hubSummaryNode.channel ? ` (${hubSummaryNode.channel})` : ""} ·{" "}
              {onlineMachineCount}/{machines.length} machines online
            </span>
          )}
          {activeTab === "release" && (
            <button
              type="button"
              disabled={releaseState.loading || submitting}
              onClick={() => void loadChannelUpdates("release", true)}
              title="Refresh Release updates"
              aria-label="Refresh Release updates"
              className="h-7 px-2 inline-flex items-center gap-1.5 rounded-lg border border-white/[0.08] text-[11px] text-zinc-400 hover:bg-white/[0.05] hover:text-zinc-100 disabled:opacity-40 transition"
            >
              <RefreshCw className={`h-3 w-3 ${releaseState.loading ? "animate-spin" : ""}`} />
              <span>Refresh</span>
            </button>
          )}
        </div>
      </div>

      {/* Scrollable Body */}
      <div className="flex-1 min-h-0 overflow-y-auto px-5 py-4 space-y-4">
        {/* Current Fleet Banner */}
        {hubSummaryNode && (
          <div className="rounded-xl border border-white/[0.07] bg-[#0D0F14] px-3.5 py-2.5 flex flex-wrap items-center justify-between gap-2 text-xs">
            <div className="flex flex-wrap items-center gap-2 min-w-0">
              <Server className="h-3.5 w-3.5 text-indigo-400 shrink-0" />
              <span className="font-semibold text-zinc-100">Current Hub:</span>
              <code className="font-mono text-zinc-200">{hubSummaryNode.version || "dev-local"}</code>
              {hubSummaryNode.channel && (
                <span className="rounded bg-white/[0.07] px-1.5 py-0.5 text-[10px] text-zinc-300">
                  {hubSummaryNode.channel}
                </span>
              )}
              {hubSummaryNode.commit && (
                <code className="font-mono text-[11px] text-zinc-500">
                  {shortCommit(hubSummaryNode.commit)}
                </code>
              )}
              {hubSummaryNode.os && hubSummaryNode.arch && (
                <span className="text-[11px] text-zinc-500 font-mono">
                  {hubSummaryNode.os}/{hubSummaryNode.arch}
                </span>
              )}
            </div>
            <span className="text-[11px] text-zinc-400 tabular-nums">
              {onlineMachineCount}/{machines.length} machine{machines.length === 1 ? "" : "s"} online
            </span>
          </div>
        )}

        {/* Active / Recent Fleet Rollout Progress */}
        {displayRollout && (
          <FleetRolloutProgressCard
            rollout={displayRollout}
            reconnectState={reconnectState}
            rolloutRunning={rolloutRunning}
            onDismiss={handleDismissRollout}
            onRetryReconnect={retryReconnect}
          />
        )}

        {/* Errors */}
        {activeChannel.error && (
          <div
            role="alert"
            className="rounded-xl border border-rose-500/30 bg-rose-950/40 px-3.5 py-2.5 text-xs text-rose-200 font-mono break-words"
          >
            {activeChannel.error}
          </div>
        )}
        {submitErr && (
          <div
            role="alert"
            className="rounded-xl border border-rose-500/30 bg-rose-950/40 px-3.5 py-2.5 text-xs text-rose-200 font-mono break-words"
          >
            {submitErr}
          </div>
        )}

        {/* Channel Details Area */}
        <UpdateChannelDetails
          activeTab={activeTab}
          releaseData={releaseState.data}
          releaseLoading={releaseState.loading}
          releaseUpdateAvailable={releaseUpdateAvail}
          devData={devState.data}
          devLoading={devState.loading}
          devUpdateAvailable={devUpdateAvail}
          onCheckDevUpdates={() => void loadChannelUpdates("dev", true)}
        />

        {/* Fleet Checklist (Hub + Machines) */}
        {activeData?.available && activeData.manifest && (
          <FleetTargetsChecklist
            manifestVersion={activeData.manifest.version}
            hub={activeData.hub}
            machines={activeData.machines}
            selection={selection}
            activeSessionCount={activeSessionCount}
            rolloutRunning={rolloutRunning}
            continueOnAgentError={continueOnAgentError}
            onToggleHub={toggleHubSelection}
            onToggleMachine={toggleMachineSelection}
            onContinueOnAgentErrorChange={setContinueOnAgentError}
          />
        )}

        {/* Update Acceleration — Hub & Machines */}
        <UpdateAccelerationPanel
          client={client}
          vault={vault}
          machines={machines}
          onRequestUnlock={onRequestUnlock}
          initialHubNetworkConfig={initialHubNetworkConfig}
          initialMachineNetworkConfigs={initialMachineNetworkConfigs}
        />
      </div>

      {/* Section Footer */}
      <div className="shrink-0 flex flex-wrap items-center justify-between gap-2 border-t border-white/[0.07] bg-[#0D0F14] px-5 py-3">
        <div className="text-[11px] text-zinc-500">
          Every node independently verifies your Owner Ed25519 signature &amp; SHA-256 digest.
        </div>

        <button
          type="button"
          disabled={
            !activeData?.available ||
            !activeData.manifest ||
            selectedCount === 0 ||
            submitting ||
            rolloutRunning ||
            activeChannel.loading
          }
          onClick={() => void handleStartFleetUpdate()}
          className="h-8 inline-flex items-center gap-1.5 rounded-lg bg-indigo-500 hover:bg-indigo-400 disabled:opacity-40 px-3.5 text-xs font-semibold text-white transition"
        >
          {submitting ? (
            <Loader2 className="h-3.5 w-3.5 animate-spin" />
          ) : (
            <ArrowUpCircle className="h-3.5 w-3.5" />
          )}
          <span>
            {submitting
              ? "Signing & Starting..."
              : targetSummary
              ? `Update Selected (${targetSummary})`
              : "Update Selected"}
          </span>
        </button>
      </div>
    </div>
  );
}
