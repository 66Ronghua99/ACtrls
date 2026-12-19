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
import type { FleetNodeProgress, FleetUpdateSnapshot } from "@hydra/protocol";
import { isRolloutInProgress } from "../../utils/systemUpdates.js";
import type { ReconnectState } from "./useHubReconnectMonitor.js";
import {
  DEFAULT_LOCALE,
  translate,
  useTranslation,
  type Locale,
  type MessageKey,
} from "../../i18n/index.js";

const ROLLOUT_STATUS_KEYS: Record<string, MessageKey> = {
  restarting_hub: "updates.rollout.status.restarting_hub",
  pending: "updates.rollout.status.pending",
  queued: "updates.rollout.status.queued",
  downloading: "updates.rollout.status.downloading",
  updating: "updates.rollout.status.updating",
  verifying: "updates.rollout.status.verifying",
  restarting: "updates.rollout.status.restarting",
  completed: "updates.rollout.status.completed",
  skipped: "updates.rollout.status.skipped",
  failed: "updates.rollout.status.failed",
  aborted: "updates.rollout.status.aborted",
  running: "updates.rollout.status.running",
};

const NODE_ROLE_KEYS: Record<string, MessageKey> = {
  hub: "updates.role.hub",
  agent: "updates.role.agent",
};

const ROLLOUT_CHANNEL_KEYS: Record<string, MessageKey> = {
  release: "updates.channel.release",
  dev: "updates.channel.dev",
};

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
      return "border-success-line bg-success-subtle text-success";
    case "downloading":
    case "updating":
    case "verifying":
    case "restarting":
    case "restarting_hub":
    case "running":
      return "border-accent-line bg-accent-subtle text-accent-text";
    case "skipped":
    case "aborted":
      return "border-warning-line bg-warning-subtle text-warning";
    case "failed":
      return "border-danger-line bg-danger-subtle text-danger";
    default:
      return "border-line bg-hover text-fg-muted";
  }
}

function rolloutStatusLabel(status: string, locale: Locale = DEFAULT_LOCALE): string {
  if (Object.hasOwn(ROLLOUT_STATUS_KEYS, status)) {
    return translate(locale, ROLLOUT_STATUS_KEYS[status]!);
  }
  return status;
}

function formatNodeRole(role: string, locale: Locale = DEFAULT_LOCALE): string {
  if (Object.hasOwn(NODE_ROLE_KEYS, role)) {
    return translate(locale, NODE_ROLE_KEYS[role]!);
  }
  return role;
}

function formatRolloutChannel(channel: string, locale: Locale = DEFAULT_LOCALE): string {
  if (Object.hasOwn(ROLLOUT_CHANNEL_KEYS, channel)) {
    return translate(locale, ROLLOUT_CHANNEL_KEYS[channel]!);
  }
  return channel;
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
  const { locale } = useTranslation();
  const spinning = isNodeSpinning(node.status);
  return (
    <div className="px-3.5 py-2.5 flex items-start justify-between gap-3">
      <div className="min-w-0">
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="text-xs font-semibold text-fg">{node.name}</span>
          <span className="rounded bg-elevated px-1.5 py-0.5 text-[10px] text-fg-muted uppercase">
            {formatNodeRole(node.role, locale)}
          </span>
          {(node.previous_version || node.target_version) && (
            <span className="text-[11px] font-mono text-fg-muted">
              {node.previous_version || "?"} → {node.target_version || "?"}
            </span>
          )}
        </div>
        {node.error && (
          <div className="mt-1 text-[11px] font-mono text-danger break-words">{node.error}</div>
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
        <span>{rolloutStatusLabel(node.status, locale)}</span>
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
  const { t, locale } = useTranslation();
  return (
    <div
      data-testid="fleet-rollout-progress"
      className="rounded-xl border border-accent-line bg-surface-subtle overflow-hidden"
    >
      <div className="px-3.5 py-2.5 border-b border-line-subtle bg-accent-subtle flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2 min-w-0">
          {isRolloutInProgress(rollout) || reconnectState.phase === "polling" ? (
            <Loader2 className="h-3.5 w-3.5 text-accent-text animate-spin shrink-0" />
          ) : rollout.status === "completed" ? (
            <CheckCircle2 className="h-3.5 w-3.5 text-success shrink-0" />
          ) : (
            <ShieldAlert className="h-3.5 w-3.5 text-warning shrink-0" />
          )}
          <span className="text-xs font-semibold text-fg">
            {t("updates.rollout.heading")}
            <code className="font-mono">{rollout.version}</code>
          </span>
          <span className="rounded bg-elevated px-1.5 py-0.5 text-[10px] text-fg-secondary">
            {formatRolloutChannel(rollout.channel, locale)}
          </span>
        </div>

        <div className="flex items-center gap-2">
          <span
            className={`rounded-md border px-2 py-0.5 text-[10.5px] font-medium ${rolloutStatusPillClass(
              rollout.status
            )}`}
          >
            {rolloutStatusLabel(rollout.status, locale)}
          </span>
          {!rolloutRunning && (
            <button
              type="button"
              onClick={onDismiss}
              className="text-[11px] text-fg-muted hover:text-fg transition"
            >
              {t("common.dismiss")}
            </button>
          )}
        </div>
      </div>

      <div className="divide-y divide-line-subtle bg-surface-subtle">
        {rollout.machines.map((m) => (
          <FleetProgressRow key={m.machine_id || m.name} node={m} />
        ))}
        {rollout.hub && <FleetProgressRow node={rollout.hub} />}
      </div>

      {/* Hub Reconnect / Reload Banner */}
      {reconnectState.phase === "polling" && (
        <div className="px-3.5 py-2.5 border-t border-line-subtle bg-accent-subtle flex items-center gap-2 text-xs text-accent-text">
          <Loader2 className="h-3.5 w-3.5 animate-spin shrink-0" />
          <span>
            {reconnectState.sawDisconnect
              ? t("updates.rollout.reconnecting", { attempts: reconnectState.attempts })
              : t("updates.rollout.waitingRestart", { attempts: reconnectState.attempts })}
          </span>
        </div>
      )}

      {reconnectState.phase === "verified" && (
        <div className="px-3.5 py-2.5 border-t border-success-line bg-success-subtle flex flex-wrap items-center justify-between gap-2 text-xs text-success">
          <div className="flex items-center gap-2 min-w-0">
            <CheckCircle2 className="h-4 w-4 text-success shrink-0" />
            <span>
              {t("updates.rollout.verifiedPrefix")}
              <code className="font-mono font-semibold">{reconnectState.version.version}</code>
              {reconnectState.version.short_commit
                ? ` (${reconnectState.version.short_commit})`
                : ""}
              {t("updates.rollout.verifiedSuffix")}
            </span>
          </div>
          <button
            type="button"
            onClick={() => window.location.reload()}
            className="h-7 inline-flex items-center gap-1.5 rounded-lg bg-success-solid hover:opacity-90 px-3 text-xs font-semibold text-fg dark:text-canvas transition shrink-0"
          >
            <RotateCw className="h-3.5 w-3.5" />
            <span>{t("updates.rollout.reloadWebUI")}</span>
          </button>
        </div>
      )}

      {reconnectState.phase === "rollback_suspected" && (
        <div className="px-3.5 py-2.5 border-t border-warning-line bg-warning-subtle flex flex-wrap items-center justify-between gap-2 text-xs text-warning">
          <div className="flex items-center gap-2 min-w-0">
            <AlertTriangle className="h-4 w-4 text-warning shrink-0" />
            <span>
              {t("updates.rollout.rollbackPrefix")}
              <code className="font-mono">{reconnectState.version.version}</code>
              {t("updates.rollout.rollbackExpected")}
              <code className="font-mono">{reconnectState.expectedVersion}</code>
              {t("updates.rollout.rollbackSuffix")}
            </span>
          </div>
          <button
            type="button"
            onClick={() => window.location.reload()}
            className="h-7 inline-flex items-center gap-1.5 rounded-lg border border-warning-line bg-surface hover:bg-hover px-2.5 text-xs font-medium text-warning transition shrink-0"
          >
            <RotateCw className="h-3.5 w-3.5" />
            <span>{t("updates.rollout.reloadWebUI")}</span>
          </button>
        </div>
      )}

      {reconnectState.phase === "timeout" && (
        <div className="px-3.5 py-2.5 border-t border-danger-line bg-danger-subtle flex flex-wrap items-center justify-between gap-2 text-xs text-danger">
          <span>{t("updates.rollout.timeout")}</span>
          <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={onRetryReconnect}
              className="h-7 inline-flex items-center gap-1 rounded-lg border border-line bg-surface px-2.5 text-xs text-fg-secondary hover:bg-hover hover:text-fg transition"
            >
              <RefreshCw className="h-3 w-3" />
              <span>{t("updates.rollout.retryConnection")}</span>
            </button>
            <button
              type="button"
              onClick={() => window.location.reload()}
              className="h-7 inline-flex items-center gap-1 rounded-lg bg-accent hover:bg-accent-hover px-2.5 text-xs font-semibold text-accent-fg transition"
            >
              <RotateCw className="h-3 w-3" />
              <span>{t("updates.rollout.reloadWebUI")}</span>
            </button>
          </div>
        </div>
      )}
    </div>
  );
}
