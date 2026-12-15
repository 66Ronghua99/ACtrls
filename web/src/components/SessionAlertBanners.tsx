import React from "react";
import { AlertTriangle, Loader2, RefreshCw, Square } from "lucide-react";
import type { LiveActivity } from "@actrls/protocol";
import { formatRelativeTime } from "../views/sorting.js";
import { formatSilenceDuration, type StallState } from "../utils/stallDetection.js";

export interface SessionAlertBannersProps {
  showTerminalError: boolean;
  errorMessage: string;
  errorAt?: number;
  onContinue: () => void;
  onDismissError: () => void;
  dismissBusy?: boolean;
  hasPendingInteractions: boolean;
  liveActivity: LiveActivity | null;
  stallState: StallState;
  abortBusy: boolean;
  onAbort: () => void;
}

export function SessionAlertBanners({
  showTerminalError,
  errorMessage,
  errorAt,
  onContinue,
  onDismissError,
  dismissBusy = false,
  hasPendingInteractions,
  liveActivity,
  stallState,
  abortBusy,
  onAbort,
}: SessionAlertBannersProps) {
  return (
    <>
      {/* Prominent terminal error card with recovery actions */}
      {showTerminalError && (
        <div
          role="alert"
          data-testid="session-error-banner"
          className="rounded-xl border border-rose-500/35 bg-rose-950/35 px-3.5 py-2.5 space-y-2"
        >
          <div className="flex items-start justify-between gap-2">
            <div className="flex items-start gap-2 min-w-0">
              <AlertTriangle className="h-4 w-4 text-rose-400 shrink-0 mt-0.5" />
              <div className="min-w-0 space-y-0.5">
                <div className="flex items-center gap-2 flex-wrap">
                  <span className="text-xs font-semibold text-rose-200">Agent interrupted</span>
                  {errorAt && errorAt > 0 && (
                    <span className="text-[11px] tabular-nums text-rose-300/70">
                      {formatRelativeTime(errorAt)}
                    </span>
                  )}
                </div>
                <p className="text-[11.5px] font-mono text-rose-200/90 break-words leading-relaxed">
                  {errorMessage}
                </p>
              </div>
            </div>
          </div>
          <div className="flex items-center justify-end gap-2">
            <button
              type="button"
              onClick={onContinue}
              className="inline-flex items-center gap-1.5 rounded-lg border border-rose-400/35 bg-rose-500/20 hover:bg-rose-500/30 px-2.5 py-1 text-[11.5px] font-medium text-rose-100 transition"
            >
              <RefreshCw className="h-3 w-3" />
              <span>Continue</span>
            </button>
            <button
              type="button"
              disabled={dismissBusy}
              onClick={onDismissError}
              data-testid="session-dismiss-error-button"
              className="rounded-lg px-2 py-1 text-[11.5px] text-rose-300/80 hover:text-white disabled:opacity-50 transition"
            >
              {dismissBusy ? "Dismissing..." : "Dismiss"}
            </button>
          </div>
        </div>
      )}

      {/* Live retrying or silent-stall warning bar, or lightweight activity bar */}
      {!hasPendingInteractions && liveActivity?.phase === "retrying" ? (
        <div
          role="status"
          data-testid="session-retrying-banner"
          className="rounded-lg border border-amber-500/35 bg-amber-950/35 px-3 py-2 text-[11.5px] text-amber-200 flex items-center justify-between gap-2"
        >
          <span className="inline-flex items-center gap-2 min-w-0">
            <RefreshCw className="h-3.5 w-3.5 animate-spin text-amber-400 shrink-0" />
            <span className="truncate font-medium">
              {liveActivity.label || "Network error, retrying..."}
              {stallState.level !== "none"
                ? ` (${formatSilenceDuration(stallState.silentSec)})`
                : ""}
            </span>
          </span>
          <button
            type="button"
            disabled={abortBusy}
            onClick={onAbort}
            className="shrink-0 min-w-[58px] inline-flex items-center justify-center gap-1 rounded-md border border-amber-400/35 bg-amber-900/50 hover:bg-amber-800/60 disabled:opacity-50 px-2 py-1 text-[11px] font-medium text-amber-100 transition"
          >
            <Square className="h-2.5 w-2.5 shrink-0 fill-current" />
            <span>{abortBusy ? "..." : "Stop"}</span>
          </button>
        </div>
      ) : !hasPendingInteractions && stallState.level !== "none" ? (
        <div
          role="status"
          data-testid="session-stall-banner"
          className={`rounded-lg border px-3 py-2 text-[11.5px] flex items-center justify-between gap-2 ${
            stallState.level === "critical"
              ? "border-rose-500/40 bg-rose-950/35 text-rose-200"
              : "border-amber-500/35 bg-amber-950/35 text-amber-200"
          }`}
        >
          <span className="inline-flex items-center gap-2 min-w-0">
            <AlertTriangle
              className={`h-3.5 w-3.5 shrink-0 ${
                stallState.level === "critical" ? "text-rose-400" : "text-amber-400"
              }`}
            />
            <span className="truncate">
              No activity for {formatSilenceDuration(stallState.silentSec)} — agent may be stalled
              or retrying over network
            </span>
          </span>
          <button
            type="button"
            disabled={abortBusy}
            onClick={onAbort}
            className={`shrink-0 min-w-[58px] inline-flex items-center justify-center gap-1 rounded-md border disabled:opacity-50 px-2 py-1 text-[11px] font-medium transition ${
              stallState.level === "critical"
                ? "border-rose-400/40 bg-rose-900/50 hover:bg-rose-800/60 text-rose-100"
                : "border-amber-400/35 bg-amber-900/50 hover:bg-amber-800/60 text-amber-100"
            }`}
          >
            <Square className="h-2.5 w-2.5 shrink-0 fill-current" />
            <span>{abortBusy ? "..." : "Stop"}</span>
          </button>
        </div>
      ) : (
        liveActivity &&
        liveActivity.phase !== "idle" &&
        liveActivity.phase !== "error" &&
        !hasPendingInteractions && (
          <div className="flex items-center gap-1.5 px-1 text-[11.5px] text-zinc-400">
            <Loader2 className="h-3 w-3 animate-spin text-sky-400 shrink-0" />
            <span className="truncate">{liveActivity.label || "Working..."}</span>
          </div>
        )
      )}
    </>
  );
}
