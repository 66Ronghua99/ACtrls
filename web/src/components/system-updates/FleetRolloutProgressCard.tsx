import React from "react";
import {
  AlertTriangle,
  CheckCircle2,
  Loader2,
  RefreshCw,
  RotateCw,
  ShieldAlert,
  XCircle,
} from "lucide-react";
import type { FleetNodeProgress, FleetUpdateSnapshot } from "@actrls/protocol";
import { isRolloutInProgress } from "../../utils/systemUpdates.js";
import type { ReconnectState } from "./useHubReconnectMonitor.js";

export interface FleetRolloutProgressCardProps {
  rollout: FleetUpdateSnapshot;
  reconnectState: ReconnectState;
  rolloutRunning: boolean;
  onDismiss: () => void;
  onRetryReconnect: () => void;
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

export function FleetRolloutProgressCard({
  rollout,
  reconnectState,
  rolloutRunning,
  onDismiss,
  onRetryReconnect,
}: FleetRolloutProgressCardProps) {
  return (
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
              onClick={onDismiss}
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
              onClick={onRetryReconnect}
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
  );
}
