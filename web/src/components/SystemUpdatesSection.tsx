import React, { useCallback, useEffect, useId, useMemo, useRef, useState } from "react";
import ReactMarkdown, { type Components } from "react-markdown";
import remarkGfm from "remark-gfm";
import {
  AlertTriangle,
  ArrowUpCircle,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  ExternalLink,
  GitCommitHorizontal,
  Globe,
  Loader2,
  RefreshCw,
  RotateCw,
  Server,
  ShieldAlert,
  Sparkles,
  Wrench,
  XCircle,
} from "lucide-react";
import type {
  ACtrlsClient,
  FleetNodeProgress,
  FleetUpdateSnapshot,
  MachineInfo,
  NetworkAccelConfigView,
  ReleaseCommit,
  SessionSummary,
  SystemUpdatesResponse,
  SystemVersionResponse,
  UpdateNodeStatus,
  VaultKeyManager,
} from "@actrls/protocol";
import { NetworkAccelCard } from "./NetworkAccelCard.js";
import {
  buildSignedFleetUpdateRequest,
  countActiveSessions,
  defaultFleetSelection,
  extractFleetUpdateSnapshot,
  formatTargetSummary,
  groupReleaseCommits,
  hasFleetUpdateAvailable,
  isNodeSelectable,
  isRolloutInProgress,
  isValidExternalHttpUrl,
  mergeRolloutSnapshot,
  versionMatchesTarget,
  type FleetSelection,
  type RolloutSnapshotSource,
} from "../utils/systemUpdates.js";

export type UpdateTab = "release" | "dev";

export type ReconnectState =
  | { phase: "idle" }
  | { phase: "polling"; attempts: number; sawDisconnect: boolean }
  | { phase: "verified"; version: SystemVersionResponse }
  | { phase: "rollback_suspected"; version: SystemVersionResponse; expectedVersion: string }
  | { phase: "timeout" };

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

const REMARK_PLUGINS = [remarkGfm];

const RELEASE_NOTES_COMPONENTS: Components = {
  h1: ({ children }) => <h1 className="text-sm font-semibold text-zinc-100 mt-2 mb-1">{children}</h1>,
  h2: ({ children }) => <h2 className="text-xs font-semibold text-zinc-100 mt-2.5 mb-1">{children}</h2>,
  h3: ({ children }) => <h3 className="text-xs font-medium text-zinc-200 mt-2 mb-0.5">{children}</h3>,
  p: ({ children }) => <p className="text-xs text-zinc-300 leading-relaxed">{children}</p>,
  ul: ({ children }) => <ul className="list-disc pl-4 space-y-1 text-xs text-zinc-300">{children}</ul>,
  ol: ({ children }) => <ol className="list-decimal pl-4 space-y-1 text-xs text-zinc-300">{children}</ol>,
  code: ({ children }) => (
    <code className="rounded bg-white/[0.07] border border-white/[0.06] px-1 py-0.5 font-mono text-[11px] text-zinc-200">
      {children}
    </code>
  ),
  a: ({ href, children }) =>
    isValidExternalHttpUrl(href) ? (
      <a
        href={href}
        target="_blank"
        rel="noopener noreferrer"
        className="text-sky-400 underline hover:text-sky-300"
      >
        {children}
      </a>
    ) : (
      <span className="text-zinc-400">{children}</span>
    ),
  img: ({ alt }) => (alt ? <span className="text-zinc-400">[{alt}]</span> : null),
};

function safeUrlTransform(url: string): string {
  return isValidExternalHttpUrl(url) ? url.trim() : "";
}

function formatIsoTime(raw: string | undefined): string {
  if (!raw) return "";
  const d = new Date(raw);
  if (Number.isNaN(d.getTime())) return raw;
  return d.toISOString().replace("T", " ").slice(0, 16) + " UTC";
}

function shortCommit(commit: string | undefined, fallback?: string): string {
  if (fallback?.trim()) return fallback.trim();
  const c = commit?.trim() ?? "";
  return c.length > 7 ? c.slice(0, 7) : c;
}

function rolloutStatusPillClass(status: string): string {
  switch (status) {
    case "completed":
      return "border-emerald-500/30 bg-emerald-500/15 text-emerald-300";
    case "downloading":
    case "updating":
    case "verifying":
    case "restarting":
    case "restarting_hub":
    case "running":
      return "border-indigo-500/35 bg-indigo-500/15 text-indigo-200";
    case "skipped":
    case "aborted":
      return "border-amber-500/30 bg-amber-500/15 text-amber-300";
    case "failed":
      return "border-rose-500/30 bg-rose-500/15 text-rose-300";
    default:
      return "border-white/[0.1] bg-white/[0.04] text-zinc-400";
  }
}

function rolloutStatusLabel(status: string): string {
  switch (status) {
    case "restarting_hub":
      return "Restarting Hub";
    case "pending":
      return "Pending";
    case "queued":
      return "Queued";
    case "downloading":
      return "Downloading";
    case "updating":
      return "Updating";
    case "verifying":
      return "Verifying";
    case "restarting":
      return "Restarting";
    case "completed":
      return "Completed";
    case "skipped":
      return "Skipped";
    case "failed":
      return "Failed";
    case "aborted":
      return "Aborted";
    case "running":
      return "Running";
    default:
      return status;
  }
}

function isNodeSpinning(status: string): boolean {
  return (
    status === "downloading" ||
    status === "updating" ||
    status === "verifying" ||
    status === "restarting"
  );
}

function CommitGroupBlock({
  title,
  badgeClass,
  commits,
}: {
  title: string;
  badgeClass: string;
  commits: ReleaseCommit[];
}) {
  if (commits.length === 0) return null;
  return (
    <div className="space-y-1.5">
      <div className="flex items-center gap-2">
        <span className={`rounded-md border px-2 py-0.5 text-[10.5px] font-semibold ${badgeClass}`}>
          {title}
        </span>
        <span className="text-[11px] text-zinc-500 tabular-nums">{commits.length}</span>
      </div>
      <ul className="rounded-xl border border-white/[0.07] bg-[#0D0F14] divide-y divide-white/[0.05]">
        {commits.map((c, idx) => (
          <li
            key={`${c.sha}-${idx}`}
            className="px-3 py-2 flex items-start justify-between gap-2.5 text-xs"
          >
            <div className="min-w-0 flex items-start gap-2">
              <code className="shrink-0 rounded bg-white/[0.06] px-1.5 py-0.5 font-mono text-[10.5px] text-zinc-400">
                {shortCommit(c.sha)}
              </code>
              <span className="text-zinc-200 break-words leading-snug">{c.subject}</span>
            </div>
            {c.date && (
              <span className="shrink-0 text-[10.5px] text-zinc-500 font-mono hidden sm:inline">
                {c.date.slice(0, 10)}
              </span>
            )}
          </li>
        ))}
      </ul>
    </div>
  );
}

function FleetProgressRow({ node }: { node: FleetNodeProgress }) {
  const spinning = isNodeSpinning(node.status);
  return (
    <div className="px-3.5 py-2.5 flex items-start justify-between gap-3">
      <div className="min-w-0">
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="text-xs font-semibold text-zinc-100">{node.name}</span>
          <span className="rounded bg-white/[0.07] px-1.5 py-0.5 text-[10px] text-zinc-400 uppercase">
            {node.role}
          </span>
          {(node.previous_version || node.target_version) && (
            <span className="text-[11px] font-mono text-zinc-400">
              {node.previous_version || "?"} → {node.target_version || "?"}
            </span>
          )}
        </div>
        {node.error && (
          <div className="mt-1 text-[11px] font-mono text-rose-300 break-words">{node.error}</div>
        )}
      </div>

      <span
        className={`shrink-0 inline-flex items-center gap-1.5 rounded-md border px-2 py-0.5 text-[10.5px] font-medium ${rolloutStatusPillClass(
          node.status
        )}`}
      >
        {spinning && <Loader2 className="h-3 w-3 animate-spin" />}
        {node.status === "completed" && <CheckCircle2 className="h-3 w-3" />}
        {node.status === "failed" && <XCircle className="h-3 w-3" />}
        <span>{rolloutStatusLabel(node.status)}</span>
      </span>
    </div>
  );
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
  const accelMachineSelectId = useId();
  const [activeTab, setActiveTab] = useState<UpdateTab>(initialTab);
  const [accelOpen, setAccelOpen] = useState(true);
  const [hubNetConfig, setHubNetConfig] = useState<NetworkAccelConfigView | null>(
    initialHubNetworkConfig
  );
  const [machineNetConfigs, setMachineNetConfigs] = useState<
    Record<string, NetworkAccelConfigView>
  >(() => (initialMachineNetworkConfigs ? { ...initialMachineNetworkConfigs } : {}));
  const [releaseData, setReleaseData] = useState<SystemUpdatesResponse | null>(initialReleaseData);
  const [devData, setDevData] = useState<SystemUpdatesResponse | null>(initialDevData);
  const [releaseLoading, setReleaseLoading] = useState(false);
  const [devLoading, setDevLoading] = useState(false);
  const [releaseErr, setReleaseErr] = useState("");
  const [devErr, setDevErr] = useState("");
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
  const [reconnectState, setReconnectState] = useState<ReconnectState>({ phase: "idle" });
  const [reconnectNonce, setReconnectNonce] = useState(0);

  const releaseLoadedRef = useRef(Boolean(initialReleaseData));
  const rolloutCheckRef = useRef(Boolean(initialRollout));
  const releaseReqSeqRef = useRef(0);
  const devReqSeqRef = useRef(0);
  const onReleaseStatusChangeRef = useRef(onReleaseStatusChange);
  onReleaseStatusChangeRef.current = onReleaseStatusChange;
  const onFleetUpdatedRef = useRef(onFleetUpdated);
  onFleetUpdatedRef.current = onFleetUpdated;
  const activeTabRef = useRef(activeTab);
  activeTabRef.current = activeTab;
  const rolloutRef = useRef<FleetUpdateSnapshot | null>(rollout);
  rolloutRef.current = rollout;
  const submittingRef = useRef(false);

  const applyRolloutSnapshot = useCallback(
    (snap: FleetUpdateSnapshot, source: RolloutSnapshotSource) => {
      const prevSnap = rolloutRef.current;
      const merged = mergeRolloutSnapshot(prevSnap, snap, source);
      if (prevSnap && merged.rollout_id !== prevSnap.rollout_id) {
        setReconnectState({ phase: "idle" });
      }
      rolloutRef.current = merged;
      setRollout((prev) => mergeRolloutSnapshot(prev, snap, source));
    },
    []
  );

  const loadReleaseUpdates = useCallback(
    async (refresh = false) => {
      const seq = ++releaseReqSeqRef.current;
      setReleaseLoading(true);
      setReleaseErr("");
      try {
        const resp = await client.getSystemUpdates("release", refresh);
        if (seq !== releaseReqSeqRef.current) return;
        releaseLoadedRef.current = true;
        setReleaseData(resp);
        setSelectionByTab((prev) => ({
          ...prev,
          release: defaultFleetSelection(resp),
        }));
        onReleaseStatusChangeRef.current?.(hasFleetUpdateAvailable(resp), resp);
        if (resp.active_rollout) {
          applyRolloutSnapshot(resp.active_rollout, "poll");
        }
      } catch (e) {
        if (seq !== releaseReqSeqRef.current) return;
        setReleaseErr(e instanceof Error ? e.message : "Failed to check release updates");
      } finally {
        if (seq === releaseReqSeqRef.current) {
          setReleaseLoading(false);
        }
      }
    },
    [client, applyRolloutSnapshot]
  );

  const loadDevUpdates = useCallback(async () => {
    const seq = ++devReqSeqRef.current;
    setDevLoading(true);
    setDevErr("");
    try {
      const resp = await client.getSystemUpdates("dev", true);
      if (seq !== devReqSeqRef.current) return;
      setDevData(resp);
      setSelectionByTab((prev) => ({
        ...prev,
        dev: defaultFleetSelection(resp),
      }));
      if (resp.active_rollout) {
        applyRolloutSnapshot(resp.active_rollout, "poll");
      }
    } catch (e) {
      if (seq !== devReqSeqRef.current) return;
      setDevErr(e instanceof Error ? e.message : "Failed to check dev updates");
    } finally {
      if (seq === devReqSeqRef.current) {
        setDevLoading(false);
      }
    }
  }, [client, applyRolloutSnapshot]);

  // Auto-fetch Release tab on open (Dev tab NEVER auto-fetches).
  useEffect(() => {
    if (activeTab === "release" && !releaseLoadedRef.current) {
      releaseLoadedRef.current = true;
      void loadReleaseUpdates(false);
    }
  }, [activeTab, loadReleaseUpdates]);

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

  // Poll /healthz + /api/system/version when Hub enters restarting state.
  const hubRestartKey =
    rollout && (rollout.status === "restarting_hub" || rollout.hub?.status === "restarting")
      ? `${rollout.rollout_id}:${rollout.version}:${rollout.commit ?? ""}:${rollout.channel}:${reconnectNonce}`
      : null;

  useEffect(() => {
    if (!hubRestartKey || !rollout) return;
    const targetVersion = rollout.version;
    const targetCommit = rollout.commit;
    const targetChannel = rollout.channel;
    const rolloutId = rollout.rollout_id;

    let cancelled = false;
    let timer: ReturnType<typeof setTimeout> | null = null;
    const abortCtrl = new AbortController();
    let sawDisconnect = false;
    let attempts = 0;
    const maxAttempts = 60;

    setReconnectState({ phase: "polling", attempts: 0, sawDisconnect: false });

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
            setReconnectState({ phase: "verified", version: ver });
            const buildVerified = (prev: FleetUpdateSnapshot): FleetUpdateSnapshot => {
              const anyAgentFailed = prev.machines.some((m) => m.status === "failed");
              const nowUnix = Math.max(prev.updated_at, Math.floor(Date.now() / 1000));
              return {
                ...prev,
                status: anyAgentFailed ? "failed" : "completed",
                updated_at: nowUnix,
                hub: prev.hub
                  ? { ...prev.hub, status: "completed", error: "", updated_at: nowUnix }
                  : prev.hub,
              };
            };
            if (rolloutRef.current && rolloutRef.current.rollout_id === rolloutId) {
              rolloutRef.current = buildVerified(rolloutRef.current);
            }
            setRollout((prev) => {
              if (!prev || prev.rollout_id !== rolloutId) return prev;
              return buildVerified(prev);
            });
            onFleetUpdatedRef.current?.();
            void loadReleaseUpdates(true);
            if (activeTabRef.current === "dev") {
              void loadDevUpdates();
            }
            return;
          }
          if (sawDisconnect) {
            setReconnectState({
              phase: "rollback_suspected",
              version: ver,
              expectedVersion: targetVersion,
            });
            const buildRollback = (prev: FleetUpdateSnapshot): FleetUpdateSnapshot => {
              const nowUnix = Math.max(prev.updated_at, Math.floor(Date.now() / 1000));
              return {
                ...prev,
                status: "failed",
                updated_at: nowUnix,
                hub: prev.hub
                  ? {
                      ...prev.hub,
                      status: "failed",
                      error: `Reconnected on ${ver.version} instead of ${targetVersion} (automatic rollback suspected)`,
                      updated_at: nowUnix,
                    }
                  : prev.hub,
              };
            };
            if (rolloutRef.current && rolloutRef.current.rollout_id === rolloutId) {
              rolloutRef.current = buildRollback(rolloutRef.current);
            }
            setRollout((prev) => {
              if (!prev || prev.rollout_id !== rolloutId) return prev;
              return buildRollback(prev);
            });
            onFleetUpdatedRef.current?.();
            void loadReleaseUpdates(true);
            if (activeTabRef.current === "dev") {
              void loadDevUpdates();
            }
            return;
          }
        } catch {
          sawDisconnect = true;
        }
      }

      if (attempts >= maxAttempts) {
        setReconnectState({ phase: "timeout" });
        return;
      }
      timer = setTimeout(() => {
        void step();
      }, 1500);
    };

    // Brief grace delay matching Hub's 2s flush window before restart.
    timer = setTimeout(() => {
      void step();
    }, 2500);

    return () => {
      cancelled = true;
      abortCtrl.abort();
      if (timer !== null) clearTimeout(timer);
    };
  }, [hubRestartKey, client, loadReleaseUpdates, loadDevUpdates]);

  const activeData = activeTab === "release" ? releaseData : devData;
  const activeLoading = activeTab === "release" ? releaseLoading : devLoading;
  const activeErr = activeTab === "release" ? releaseErr : devErr;
  const selection = selectionByTab[activeTab];
  const rolloutRunning =
    (isRolloutInProgress(rollout) &&
      reconnectState.phase !== "timeout" &&
      reconnectState.phase !== "rollback_suspected" &&
      reconnectState.phase !== "verified") ||
    reconnectState.phase === "polling";

  const activeSessionCount = useMemo(() => countActiveSessions(sessions), [sessions]);
  const onlineMachineCount = useMemo(
    () => machines.filter((m) => m.online).length,
    [machines]
  );

  const orderedAccelMachines = useMemo(() => {
    const online = machines.filter((m) => m.online);
    const offline = machines.filter((m) => !m.online);
    return [...online, ...offline];
  }, [machines]);

  const [selectedAccelMachineId, setSelectedAccelMachineId] = useState<string>(
    () => orderedAccelMachines[0]?.machine_id ?? ""
  );

  useEffect(() => {
    if (
      selectedAccelMachineId &&
      orderedAccelMachines.some((m) => m.machine_id === selectedAccelMachineId)
    ) {
      return;
    }
    setSelectedAccelMachineId(orderedAccelMachines[0]?.machine_id ?? "");
  }, [orderedAccelMachines, selectedAccelMachineId]);

  const selectedAccelMachine = useMemo(
    () =>
      orderedAccelMachines.find((m) => m.machine_id === selectedAccelMachineId) ??
      orderedAccelMachines[0] ??
      null,
    [orderedAccelMachines, selectedAccelMachineId]
  );

  const hubSummaryNode: UpdateNodeStatus | null = releaseData?.hub ?? devData?.hub ?? null;

  const groupedDevCommits = useMemo(
    () => groupReleaseCommits(devData?.commits_since_current),
    [devData?.commits_since_current]
  );
  const devCommitCount =
    groupedDevCommits.feat.length +
    groupedDevCommits.fix.length +
    groupedDevCommits.other.length;

  const toggleHubSelection = () => {
    if (!activeData || !isNodeSelectable(activeData.hub) || rolloutRunning) return;
    setSelectionByTab((prev) => ({
      ...prev,
      [activeTab]: {
        ...prev[activeTab],
        selectHub: !prev[activeTab].selectHub,
      },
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
        [activeTab]: {
          ...prev[activeTab],
          selectedMachineIds: next,
        },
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
    setReconnectState({ phase: "idle" });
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

  const releaseUpdateAvail = hasFleetUpdateAvailable(releaseData);
  const devUpdateAvail = hasFleetUpdateAvailable(devData);

  return (
    <div className="flex-1 min-h-0 flex flex-col">
      {/* Section Header + Channel Tabs */}
      <div className="shrink-0 flex flex-wrap items-center justify-between gap-2 border-b border-white/[0.06] px-5 py-3 bg-[#0D0F14]/60">
        <div className="inline-flex items-center rounded-lg border border-white/[0.08] bg-[#090A0D] p-0.5">
          <button
            type="button"
            role="tab"
            aria-selected={activeTab === "release"}
            onClick={() => setActiveTab("release")}
            className={`relative h-7 px-3 rounded-md text-xs font-medium transition inline-flex items-center gap-1.5 ${
              activeTab === "release"
                ? "bg-white/[0.1] text-zinc-100 shadow-xs"
                : "text-zinc-400 hover:text-zinc-200"
            }`}
          >
            <span>Release</span>
            {releaseUpdateAvail && (
              <span
                aria-hidden="true"
                className="h-1.5 w-1.5 rounded-full bg-amber-400"
              />
            )}
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={activeTab === "dev"}
            onClick={() => setActiveTab("dev")}
            className={`h-7 px-3 rounded-md text-xs font-medium transition inline-flex items-center gap-1.5 ${
              activeTab === "dev"
                ? "bg-white/[0.1] text-zinc-100 shadow-xs"
                : "text-zinc-400 hover:text-zinc-200"
            }`}
          >
            <span>Dev</span>
            {devUpdateAvail && (
              <span
                aria-hidden="true"
                className="h-1.5 w-1.5 rounded-full bg-sky-400"
              />
            )}
          </button>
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
              disabled={releaseLoading || submitting}
              onClick={() => void loadReleaseUpdates(true)}
              title="Refresh Release updates"
              aria-label="Refresh Release updates"
              className="h-7 px-2 inline-flex items-center gap-1.5 rounded-lg border border-white/[0.08] text-[11px] text-zinc-400 hover:bg-white/[0.05] hover:text-zinc-100 disabled:opacity-40 transition"
            >
              <RefreshCw className={`h-3 w-3 ${releaseLoading ? "animate-spin" : ""}`} />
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
        {rollout && (
          <div
            data-testid="fleet-rollout-progress"
            className="rounded-xl border border-indigo-500/30 bg-indigo-950/15 overflow-hidden"
          >
            <div className="px-3.5 py-2.5 border-b border-white/[0.07] bg-[#0D0F14]/80 flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2 min-w-0">
                {isRolloutInProgress(rollout) || reconnectState.phase === "polling" ? (
                  <Loader2 className="h-3.5 w-3.5 text-indigo-400 animate-spin shrink-0" />
                ) : rollout.status === "completed" ? (
                  <CheckCircle2 className="h-3.5 w-3.5 text-emerald-400 shrink-0" />
                ) : (
                  <ShieldAlert className="h-3.5 w-3.5 text-amber-400 shrink-0" />
                )}
                <span className="text-xs font-semibold text-zinc-100">
                  Fleet Rollout · <code className="font-mono">{rollout.version}</code>
                </span>
                <span className="rounded bg-white/[0.07] px-1.5 py-0.5 text-[10px] text-zinc-300">
                  {rollout.channel}
                </span>
              </div>

              <div className="flex items-center gap-2">
                <span
                  className={`rounded-md border px-2 py-0.5 text-[10.5px] font-medium ${rolloutStatusPillClass(
                    rollout.status
                  )}`}
                >
                  {rolloutStatusLabel(rollout.status)}
                </span>
                {!rolloutRunning && (
                  <button
                    type="button"
                    onClick={() => {
                      rolloutRef.current = null;
                      setRollout(null);
                      setReconnectState({ phase: "idle" });
                    }}
                    className="text-[11px] text-zinc-400 hover:text-zinc-200 transition"
                  >
                    Dismiss
                  </button>
                )}
              </div>
            </div>

            <div className="divide-y divide-white/[0.05] bg-[#0D0F14]/50">
              {rollout.machines.map((m) => (
                <FleetProgressRow key={m.machine_id || m.name} node={m} />
              ))}
              {rollout.hub && <FleetProgressRow node={rollout.hub} />}
            </div>

            {/* Hub Reconnect / Reload Banner */}
            {reconnectState.phase === "polling" && (
              <div className="px-3.5 py-2.5 border-t border-white/[0.07] bg-indigo-950/30 flex items-center gap-2 text-xs text-indigo-200">
                <Loader2 className="h-3.5 w-3.5 animate-spin shrink-0" />
                <span>
                  {reconnectState.sawDisconnect
                    ? `Hub is restarting… waiting for /healthz reconnect (attempt ${reconnectState.attempts})`
                    : `Waiting for Hub restart to complete (check ${reconnectState.attempts})…`}
                </span>
              </div>
            )}

            {reconnectState.phase === "verified" && (
              <div className="px-3.5 py-2.5 border-t border-emerald-500/25 bg-emerald-950/35 flex flex-wrap items-center justify-between gap-2 text-xs text-emerald-200">
                <div className="flex items-center gap-2 min-w-0">
                  <CheckCircle2 className="h-4 w-4 text-emerald-400 shrink-0" />
                  <span>
                    Hub reconnected on{" "}
                    <code className="font-mono font-semibold">{reconnectState.version.version}</code>
                    {reconnectState.version.short_commit
                      ? ` (${reconnectState.version.short_commit})`
                      : ""}
                    . Reload to load the updated Web UI.
                  </span>
                </div>
                <button
                  type="button"
                  onClick={() => window.location.reload()}
                  className="h-7 inline-flex items-center gap-1.5 rounded-lg bg-emerald-500 hover:bg-emerald-400 px-3 text-xs font-semibold text-zinc-950 transition shrink-0"
                >
                  <RotateCw className="h-3.5 w-3.5" />
                  <span>Reload Web UI</span>
                </button>
              </div>
            )}

            {reconnectState.phase === "rollback_suspected" && (
              <div className="px-3.5 py-2.5 border-t border-amber-500/30 bg-amber-950/35 flex flex-wrap items-center justify-between gap-2 text-xs text-amber-200">
                <div className="flex items-center gap-2 min-w-0">
                  <AlertTriangle className="h-4 w-4 text-amber-400 shrink-0" />
                  <span>
                    Hub reconnected on{" "}
                    <code className="font-mono">{reconnectState.version.version}</code> (expected{" "}
                    <code className="font-mono">{reconnectState.expectedVersion}</code>). Automatic
                    rollback may have occurred — inspect Hub logs.
                  </span>
                </div>
                <button
                  type="button"
                  onClick={() => window.location.reload()}
                  className="h-7 inline-flex items-center gap-1.5 rounded-lg border border-amber-500/40 bg-amber-500/15 hover:bg-amber-500/25 px-2.5 text-xs font-medium text-amber-100 transition shrink-0"
                >
                  <RotateCw className="h-3.5 w-3.5" />
                  <span>Reload Web UI</span>
                </button>
              </div>
            )}

            {reconnectState.phase === "timeout" && (
              <div className="px-3.5 py-2.5 border-t border-rose-500/30 bg-rose-950/35 flex flex-wrap items-center justify-between gap-2 text-xs text-rose-200">
                <span>Timed out waiting for Hub to reconnect after restart.</span>
                <div className="flex items-center gap-2">
                  <button
                    type="button"
                    onClick={() => setReconnectNonce((n) => n + 1)}
                    className="h-7 inline-flex items-center gap-1 rounded-lg border border-white/15 px-2.5 text-xs text-zinc-200 hover:bg-white/[0.06] transition"
                  >
                    <RefreshCw className="h-3 w-3" />
                    <span>Retry Connection</span>
                  </button>
                  <button
                    type="button"
                    onClick={() => window.location.reload()}
                    className="h-7 inline-flex items-center gap-1 rounded-lg bg-zinc-100 hover:bg-white px-2.5 text-xs font-semibold text-zinc-950 transition"
                  >
                    <RotateCw className="h-3 w-3" />
                    <span>Reload Web UI</span>
                  </button>
                </div>
              </div>
            )}
          </div>
        )}

        {/* Errors */}
        {activeErr && (
          <div
            role="alert"
            className="rounded-xl border border-rose-500/30 bg-rose-950/40 px-3.5 py-2.5 text-xs text-rose-200 font-mono break-words"
          >
            {activeErr}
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
        {activeTab === "release" ? (
          releaseLoading && !releaseData ? (
            <div className="rounded-xl border border-white/[0.06] bg-[#0D0F14] p-6 text-center text-xs text-zinc-400 flex items-center justify-center gap-2">
              <Loader2 className="h-3.5 w-3.5 animate-spin" />
              <span>Checking latest official Release...</span>
            </div>
          ) : !releaseData ? (
            <div className="rounded-xl border border-white/[0.06] bg-[#0D0F14] p-6 text-center text-xs text-zinc-500">
              Release metadata unavailable. Click Refresh to retry.
            </div>
          ) : !releaseData.available || !releaseData.manifest ? (
            <div className="rounded-xl border border-dashed border-white/[0.09] bg-[#0D0F14] p-6 text-center space-y-1.5">
              <div className="text-xs font-semibold text-zinc-200">
                No Official Release Published Yet
              </div>
              <p className="text-[11.5px] text-zinc-500">
                No formal GitHub Release manifest was found for this repository. You can switch to
                the Dev tab to check rolling development builds.
              </p>
            </div>
          ) : (
            <div className="rounded-xl border border-white/[0.07] bg-[#0D0F14] p-4 space-y-3">
              <div className="flex flex-wrap items-start justify-between gap-2">
                <div className="space-y-0.5">
                  <div className="flex flex-wrap items-center gap-2">
                    <Sparkles className="h-3.5 w-3.5 text-indigo-400 shrink-0" />
                    <span className="text-sm font-semibold text-zinc-100 font-mono">
                      {releaseData.manifest.version}
                    </span>
                    <span
                      className={`rounded-md border px-2 py-0.5 text-[10.5px] font-medium ${
                        releaseUpdateAvail
                          ? "border-amber-500/35 bg-amber-500/15 text-amber-300"
                          : "border-emerald-500/30 bg-emerald-500/15 text-emerald-300"
                      }`}
                    >
                      {releaseUpdateAvail ? "Update available" : "Up to date"}
                    </span>
                  </div>
                  <div className="text-[11px] text-zinc-500 font-mono">
                    {releaseData.manifest.built_at && formatIsoTime(releaseData.manifest.built_at)}
                    {releaseData.manifest.commit
                      ? ` · ${shortCommit(
                          releaseData.manifest.commit,
                          releaseData.manifest.short_commit
                        )}`
                      : ""}
                  </div>
                </div>

                {isValidExternalHttpUrl(releaseData.manifest.release_url) && (
                  <a
                    href={releaseData.manifest.release_url}
                    target="_blank"
                    rel="noopener noreferrer"
                    className="inline-flex items-center gap-1 rounded-lg border border-white/[0.08] bg-white/[0.03] hover:bg-white/[0.07] px-2.5 py-1 text-[11px] text-zinc-300 hover:text-zinc-100 transition"
                  >
                    <span>Release Page</span>
                    <ExternalLink className="h-3 w-3" />
                  </a>
                )}
              </div>

              {releaseData.manifest.notes?.trim() ? (
                <div
                  data-testid="release-notes"
                  className="rounded-lg border border-white/[0.06] bg-[#090A0D] p-3 space-y-1.5 max-h-56 overflow-y-auto"
                >
                  <ReactMarkdown
                    remarkPlugins={REMARK_PLUGINS}
                    urlTransform={safeUrlTransform}
                    components={RELEASE_NOTES_COMPONENTS}
                  >
                    {releaseData.manifest.notes}
                  </ReactMarkdown>
                </div>
              ) : (
                <p className="text-xs text-zinc-500">No release notes provided for this version.</p>
              )}
            </div>
          )
        ) : (
          /* Dev Tab — Strictly Manual Check Only */
          !devData && !devLoading ? (
            <div className="rounded-xl border border-dashed border-white/[0.1] bg-[#0D0F14] p-6 text-center space-y-3">
              <div className="inline-flex h-9 w-9 items-center justify-center rounded-xl border border-sky-500/25 bg-sky-500/10 text-sky-300 mx-auto">
                <Wrench className="h-4 w-4" />
              </div>
              <div className="space-y-1">
                <h3 className="text-xs font-semibold text-zinc-100">
                  Rolling Development Builds (`dev-latest`)
                </h3>
                <p className="text-[11.5px] text-zinc-400 max-w-md mx-auto leading-relaxed">
                  Dev pre-releases are never polled in the background. Query on demand to inspect
                  the latest commits on <code className="font-mono text-zinc-300">dev</code> and
                  optionally update your fleet.
                </p>
              </div>
              <button
                type="button"
                onClick={() => void loadDevUpdates()}
                className="h-8 inline-flex items-center gap-1.5 rounded-lg bg-sky-500/20 border border-sky-400/35 hover:bg-sky-500/30 px-3.5 text-xs font-semibold text-sky-200 transition"
              >
                <GitCommitHorizontal className="h-3.5 w-3.5" />
                <span>Check Latest Dev Updates</span>
              </button>
            </div>
          ) : devLoading && !devData ? (
            <div className="rounded-xl border border-white/[0.06] bg-[#0D0F14] p-6 text-center text-xs text-zinc-400 flex items-center justify-center gap-2">
              <Loader2 className="h-3.5 w-3.5 animate-spin" />
              <span>Fetching latest dev build metadata...</span>
            </div>
          ) : !devData?.available || !devData.manifest ? (
            <div className="rounded-xl border border-dashed border-white/[0.09] bg-[#0D0F14] p-6 text-center space-y-3">
              <div className="text-xs font-semibold text-zinc-200">
                No Dev Pre-Release Published Yet
              </div>
              <p className="text-[11.5px] text-zinc-500">
                No <code className="font-mono">dev-latest</code> manifest was found yet.
              </p>
              <button
                type="button"
                disabled={devLoading}
                onClick={() => void loadDevUpdates()}
                className="h-7 inline-flex items-center gap-1.5 rounded-lg border border-white/[0.1] bg-white/[0.04] hover:bg-white/[0.08] px-3 text-xs text-zinc-200 transition"
              >
                <RefreshCw className={`h-3 w-3 ${devLoading ? "animate-spin" : ""}`} />
                <span>Check Latest Dev Updates</span>
              </button>
            </div>
          ) : (
            <div className="rounded-xl border border-white/[0.07] bg-[#0D0F14] p-4 space-y-3">
              <div className="flex flex-wrap items-start justify-between gap-2">
                <div className="space-y-0.5">
                  <div className="flex flex-wrap items-center gap-2">
                    <GitCommitHorizontal className="h-3.5 w-3.5 text-sky-400 shrink-0" />
                    <span className="text-sm font-semibold text-zinc-100 font-mono">
                      {devData.manifest.version}
                    </span>
                    <span
                      className={`rounded-md border px-2 py-0.5 text-[10.5px] font-medium ${
                        devUpdateAvail
                          ? "border-sky-500/35 bg-sky-500/15 text-sky-300"
                          : "border-emerald-500/30 bg-emerald-500/15 text-emerald-300"
                      }`}
                    >
                      {devUpdateAvail ? "Update available" : "Up to date"}
                    </span>
                  </div>
                  <div className="text-[11px] text-zinc-500 font-mono">
                    {devData.manifest.built_at && formatIsoTime(devData.manifest.built_at)}
                    {devData.manifest.commit
                      ? ` · ${shortCommit(devData.manifest.commit, devData.manifest.short_commit)}`
                      : ""}
                    {devData.manifest.base_tag ? ` · base ${devData.manifest.base_tag}` : ""}
                  </div>
                </div>

                <div className="flex items-center gap-1.5">
                  {isValidExternalHttpUrl(devData.manifest.release_url) && (
                    <a
                      href={devData.manifest.release_url}
                      target="_blank"
                      rel="noopener noreferrer"
                      className="inline-flex items-center gap-1 rounded-lg border border-white/[0.08] bg-white/[0.03] hover:bg-white/[0.07] px-2.5 py-1 text-[11px] text-zinc-300 hover:text-zinc-100 transition"
                    >
                      <span>Pre-Release</span>
                      <ExternalLink className="h-3 w-3" />
                    </a>
                  )}
                  <button
                    type="button"
                    disabled={devLoading}
                    onClick={() => void loadDevUpdates()}
                    className="inline-flex items-center gap-1 rounded-lg border border-white/[0.08] bg-white/[0.03] hover:bg-white/[0.07] px-2.5 py-1 text-[11px] text-zinc-300 hover:text-zinc-100 disabled:opacity-40 transition"
                  >
                    <RefreshCw className={`h-3 w-3 ${devLoading ? "animate-spin" : ""}`} />
                    <span>Check Again</span>
                  </button>
                </div>
              </div>

              {devCommitCount > 0 ? (
                <div data-testid="dev-commits" className="space-y-3 max-h-64 overflow-y-auto pr-0.5">
                  <CommitGroupBlock
                    title="Features (feat)"
                    badgeClass="border-emerald-500/30 bg-emerald-500/15 text-emerald-300"
                    commits={groupedDevCommits.feat}
                  />
                  <CommitGroupBlock
                    title="Fixes (fix)"
                    badgeClass="border-amber-500/30 bg-amber-500/15 text-amber-300"
                    commits={groupedDevCommits.fix}
                  />
                  <CommitGroupBlock
                    title="Other"
                    badgeClass="border-white/[0.12] bg-white/[0.05] text-zinc-300"
                    commits={groupedDevCommits.other}
                  />
                </div>
              ) : (
                <div className="rounded-lg border border-white/[0.06] bg-[#090A0D] px-3 py-2.5 text-xs text-zinc-400 flex items-center gap-2">
                  <CheckCircle2 className="h-3.5 w-3.5 text-emerald-400 shrink-0" />
                  <span>
                    {devUpdateAvail
                      ? "Hub already matches this dev commit; one or more connected machines can still be updated below."
                      : "Up to date — no new commits since your currently running build."}
                  </span>
                </div>
              )}
            </div>
          )
        )}

        {/* Fleet Checklist (Hub + Machines) */}
        {activeData?.available && activeData.manifest && (
          <div className="space-y-2.5">
            <div className="flex items-center justify-between gap-2">
              <div className="text-xs font-semibold text-zinc-100">
                Fleet Targets (Agents First → Hub Last)
              </div>
              <span className="text-[11px] text-zinc-500">
                Target: <code className="font-mono text-zinc-300">{activeData.manifest.version}</code>
              </span>
            </div>

            {activeSessionCount > 0 && (
              <div
                data-testid="active-sessions-warning"
                className="rounded-xl border border-amber-500/30 bg-amber-950/25 px-3.5 py-2.5 text-xs text-amber-200 flex items-start gap-2"
              >
                <AlertTriangle className="h-4 w-4 text-amber-400 shrink-0 mt-0.5" />
                <span>
                  {activeSessionCount} active session{activeSessionCount === 1 ? "" : "s"} currently
                  running or waiting for input. Updating will briefly restart selected nodes.
                </span>
              </div>
            )}

            <div className="rounded-xl border border-white/[0.07] bg-[#0D0F14] divide-y divide-white/[0.05]">
              {/* Hub Row */}
              {(() => {
                const hub = activeData.hub;
                const selectable = isNodeSelectable(hub);
                const checked = selectable && selection.selectHub;
                const reason = !selectable
                  ? hub.ineligible_reason || "No matching Hub artifact"
                  : "";
                return (
                  <label
                    className={`flex items-start justify-between gap-3 px-3.5 py-3 transition ${
                      selectable
                        ? checked
                          ? "bg-indigo-500/[0.06] cursor-pointer"
                          : "hover:bg-white/[0.02] cursor-pointer"
                        : "opacity-65 cursor-not-allowed"
                    }`}
                  >
                    <div className="flex items-start gap-2.5 min-w-0">
                      <input
                        type="checkbox"
                        checked={checked}
                        disabled={!selectable || rolloutRunning}
                        onChange={toggleHubSelection}
                        aria-label="Select Hub for update"
                        className="mt-0.5 h-3.5 w-3.5 rounded border-white/20 bg-zinc-900 accent-indigo-500 shrink-0"
                      />
                      <div className="min-w-0">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span className="h-2 w-2 rounded-full bg-emerald-400 shrink-0" />
                          <span className="text-xs font-semibold text-zinc-100">
                            {hub.name || "Hub"}
                          </span>
                          <span className="rounded bg-indigo-500/20 border border-indigo-500/30 px-1.5 py-0.5 text-[10px] font-medium text-indigo-300">
                            hub
                          </span>
                          {hub.os && hub.arch && (
                            <span className="text-[10.5px] font-mono text-zinc-500">
                              {hub.os}/{hub.arch}
                            </span>
                          )}
                        </div>
                        <div className="text-[11px] font-mono text-zinc-400 mt-0.5">
                          {hub.version || "dev-local"}
                          {hub.channel ? ` · ${hub.channel}` : ""}
                          {hub.commit ? ` · ${shortCommit(hub.commit)}` : ""}
                        </div>
                      </div>
                    </div>

                    <div className="shrink-0 text-right">
                      {!selectable ? (
                        <span className="inline-block rounded-md border border-white/[0.1] bg-white/[0.04] px-2 py-0.5 text-[10.5px] text-zinc-400">
                          {reason}
                        </span>
                      ) : hub.update_available ? (
                        <span className="inline-block rounded-md border border-amber-500/35 bg-amber-500/15 px-2 py-0.5 text-[10.5px] font-medium text-amber-300">
                          Update available
                        </span>
                      ) : (
                        <span className="inline-block rounded-md border border-emerald-500/30 bg-emerald-500/15 px-2 py-0.5 text-[10.5px] font-medium text-emerald-300">
                          Up to date
                        </span>
                      )}
                    </div>
                  </label>
                );
              })()}

              {/* Machine Rows */}
              {activeData.machines.map((m) => {
                const selectable = isNodeSelectable(m) && Boolean(m.machine_id);
                const checked =
                  selectable && Boolean(m.machine_id && selection.selectedMachineIds.includes(m.machine_id));
                const reason = !selectable
                  ? m.ineligible_reason || "No matching agent artifact"
                  : "";
                return (
                  <label
                    key={m.machine_id || m.name}
                    className={`flex items-start justify-between gap-3 px-3.5 py-3 transition ${
                      selectable
                        ? checked
                          ? "bg-indigo-500/[0.06] cursor-pointer"
                          : "hover:bg-white/[0.02] cursor-pointer"
                        : "opacity-65 cursor-not-allowed"
                    }`}
                  >
                    <div className="flex items-start gap-2.5 min-w-0">
                      <input
                        type="checkbox"
                        checked={checked}
                        disabled={!selectable || rolloutRunning}
                        onChange={() => m.machine_id && toggleMachineSelection(m.machine_id)}
                        aria-label={`Select ${m.name} for update`}
                        className="mt-0.5 h-3.5 w-3.5 rounded border-white/20 bg-zinc-900 accent-indigo-500 shrink-0"
                      />
                      <div className="min-w-0">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span
                            className={`h-2 w-2 rounded-full shrink-0 ${
                              m.online ? "bg-emerald-400" : "bg-zinc-600"
                            }`}
                          />
                          <span className="text-xs font-semibold text-zinc-100">{m.name}</span>
                          {!m.online && (
                            <span className="rounded bg-white/[0.06] px-1.5 py-0.5 text-[10px] text-zinc-400">
                              offline
                            </span>
                          )}
                          {m.online && m.mode && (
                            <span
                              className={`rounded px-1.5 py-0.5 text-[10px] font-medium ${
                                m.mode === "readonly"
                                  ? "bg-amber-500/15 text-amber-300"
                                  : "bg-white/[0.07] text-zinc-300"
                              }`}
                            >
                              {m.mode}
                            </span>
                          )}
                          {m.os && (
                            <span className="text-[10.5px] font-mono text-zinc-500">
                              {m.os}
                              {m.arch ? `/${m.arch}` : ""}
                            </span>
                          )}
                        </div>
                        <div className="text-[11px] font-mono text-zinc-400 mt-0.5">
                          {m.online ? (
                            <>
                              {m.version || "unknown"}
                              {m.channel ? ` · ${m.channel}` : ""}
                              {m.commit ? ` · ${shortCommit(m.commit)}` : ""}
                            </>
                          ) : (
                            "Offline — reconnect agent to inspect version"
                          )}
                        </div>
                      </div>
                    </div>

                    <div className="shrink-0 text-right">
                      {!selectable ? (
                        <span className="inline-block rounded-md border border-white/[0.1] bg-white/[0.04] px-2 py-0.5 text-[10.5px] text-zinc-400">
                          {reason}
                        </span>
                      ) : m.update_available ? (
                        <span className="inline-block rounded-md border border-amber-500/35 bg-amber-500/15 px-2 py-0.5 text-[10.5px] font-medium text-amber-300">
                          Update available
                        </span>
                      ) : (
                        <span className="inline-block rounded-md border border-emerald-500/30 bg-emerald-500/15 px-2 py-0.5 text-[10.5px] font-medium text-emerald-300">
                          Up to date
                        </span>
                      )}
                    </div>
                  </label>
                );
              })}
            </div>

            {/* Continue on agent error toggle */}
            <label className="flex items-center gap-2.5 rounded-xl border border-white/[0.07] bg-[#0D0F14] px-3.5 py-2.5 cursor-pointer">
              <input
                type="checkbox"
                checked={continueOnAgentError}
                disabled={rolloutRunning}
                onChange={(e) => setContinueOnAgentError(e.target.checked)}
                className="h-3.5 w-3.5 rounded border-white/20 bg-zinc-900 accent-indigo-500 shrink-0"
              />
              <span className="text-xs text-zinc-300">
                Continue updating remaining nodes &amp; Hub if an agent fails
              </span>
            </label>
          </div>
        )}

        {/* Update Acceleration — Hub & Machines */}
        <div
          data-testid="update-acceleration-section"
          className="rounded-xl border border-white/[0.07] bg-[#0D0F14]/70 overflow-hidden"
        >
          <button
            type="button"
            aria-expanded={accelOpen}
            onClick={() => setAccelOpen((prev) => !prev)}
            className="w-full px-3.5 py-2.5 flex items-center justify-between gap-2 text-left hover:bg-white/[0.02] transition"
          >
            <div className="flex items-center gap-2 min-w-0">
              <Globe className="h-3.5 w-3.5 text-indigo-400 shrink-0" />
              <span className="text-xs font-semibold text-zinc-100">
                Update Acceleration — Hub &amp; Machines
              </span>
            </div>
            <div className="flex items-center gap-2 shrink-0 text-[11px] text-zinc-400">
              <span>
                Hub + {onlineMachineCount} online machine{onlineMachineCount === 1 ? "" : "s"}
              </span>
              {accelOpen ? (
                <ChevronDown className="h-3.5 w-3.5" />
              ) : (
                <ChevronRight className="h-3.5 w-3.5" />
              )}
            </div>
          </button>

          {accelOpen && (
            <div className="border-t border-white/[0.06] p-3.5 space-y-3 bg-[#090A0D]/50">
              <NetworkAccelCard
                target="hub"
                client={client}
                vault={vault}
                onRequestUnlock={onRequestUnlock}
                initialConfig={hubNetConfig}
                onConfigSaved={(cfg) => setHubNetConfig(cfg)}
              />

              {orderedAccelMachines.length > 0 ? (
                <div className="space-y-2">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <label
                      htmlFor={accelMachineSelectId}
                      className="text-[11.5px] font-medium text-zinc-300 flex items-center gap-1.5"
                    >
                      <Server className="h-3 w-3 text-indigo-400 shrink-0" />
                      <span>Machine Acceleration</span>
                    </label>
                    <select
                      id={accelMachineSelectId}
                      aria-label="Select machine for network acceleration"
                      value={selectedAccelMachine?.machine_id ?? ""}
                      onChange={(e) => setSelectedAccelMachineId(e.target.value)}
                      className="h-7 rounded-lg border border-white/[0.1] bg-[#111318] px-2 text-xs text-zinc-100 focus:border-indigo-500/60 focus:outline-none max-w-full"
                    >
                      {orderedAccelMachines.map((m) => (
                        <option key={m.machine_id} value={m.machine_id}>
                          {m.name}
                          {!m.online
                            ? " (offline)"
                            : m.mode === "readonly"
                            ? " (read-only)"
                            : " (online)"}
                        </option>
                      ))}
                    </select>
                  </div>

                  {selectedAccelMachine && (
                    <NetworkAccelCard
                      key={selectedAccelMachine.machine_id}
                      target="machine"
                      client={client}
                      vault={vault}
                      machine={selectedAccelMachine}
                      onRequestUnlock={onRequestUnlock}
                      initialConfig={machineNetConfigs[selectedAccelMachine.machine_id] ?? null}
                      onConfigSaved={(cfg) =>
                        setMachineNetConfigs((prev) => ({
                          ...prev,
                          [selectedAccelMachine.machine_id]: cfg,
                        }))
                      }
                      title={`Machine Acceleration — ${selectedAccelMachine.name}`}
                    />
                  )}
                </div>
              ) : (
                <div className="rounded-lg border border-dashed border-white/[0.08] px-3 py-2.5 text-xs text-zinc-500">
                  No machines enrolled yet. Enroll a machine to configure per-machine proxy or
                  mirror acceleration.
                </div>
              )}
            </div>
          )}
        </div>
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
            activeLoading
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
