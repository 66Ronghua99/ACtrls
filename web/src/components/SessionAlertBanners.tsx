import React from "react";
import { AlertTriangle, Info, Loader2, RefreshCw, Square } from "lucide-react";
import type { LiveActivity, TurnOutcome } from "@hydra/protocol";
import { formatRelativeTime } from "../views/sorting.js";
import { formatSilenceDuration, type StallState } from "../utils/stallDetection.js";
import { translate, useTranslation, type Locale } from "../i18n/index.js";

export interface SessionAlertBannersProps {
  showTerminalError: boolean;
  errorMessage: string;
  errorAt?: number;
  lastOutcome?: TurnOutcome | null;
  status?: string;
  streamTruncated?: boolean;
  streamDegraded?: boolean;
  streamDegradedReason?: string;
  onContinue: () => void;
  onDismissError: () => void;
  dismissBusy?: boolean;
  hasPendingInteractions: boolean;
  liveActivity: LiveActivity | null;
  stallState: StallState;
  abortBusy: boolean;
  onAbort: () => void;
}

interface OutcomePresentation {
  title: string;
  badge?: string;
  message: string;
  tone: "danger" | "warning";
}

function describeTurnOutcome(
  lastOutcome: TurnOutcome | null | undefined,
  errorMessage: string,
  locale: Locale = "en"
): OutcomePresentation {
  const stopReason = lastOutcome?.stop_reason?.trim() || "";
  const state = lastOutcome?.state;
  const trimmedErr = errorMessage.trim() || lastOutcome?.error?.trim() || "";

  if (state === "truncated" || stopReason === "max_tokens" || stopReason === "incomplete") {
    return {
      title: translate(locale, "chat.alert.truncatedTitle"),
      badge: stopReason || "max_tokens",
      message: trimmedErr || translate(locale, "chat.alert.truncatedDefault"),
      tone: "warning",
    };
  }

  if (stopReason === "refusal") {
    return {
      title: translate(locale, "chat.alert.refusedTitle"),
      badge: "refusal",
      message: trimmedErr || translate(locale, "chat.alert.refusedDefault"),
      tone: "danger",
    };
  }

  if (stopReason === "cancel_timeout") {
    return {
      title: translate(locale, "chat.alert.interruptedTitle"),
      badge: "cancel_timeout",
      message: trimmedErr || translate(locale, "chat.alert.cancelTimeoutDefault"),
      tone: "danger",
    };
  }

  if (state === "interrupted") {
    return {
      title: translate(locale, "chat.alert.interruptedTitle"),
      badge: stopReason || undefined,
      message: trimmedErr || translate(locale, "chat.alert.interruptedDefault"),
      tone: "danger",
    };
  }

  return {
    title: translate(locale, "chat.alert.interruptedTitle"),
    badge: stopReason && stopReason !== "error" ? stopReason : undefined,
    message: trimmedErr || translate(locale, "chat.alert.unexpectedDefault"),
    tone: "danger",
  };
}

export function SessionAlertBanners({
  showTerminalError,
  errorMessage,
  errorAt,
  lastOutcome = null,
  status,
  streamTruncated = false,
  streamDegraded = false,
  streamDegradedReason = "",
  onContinue,
  onDismissError,
  dismissBusy = false,
  hasPendingInteractions,
  liveActivity,
  stallState,
  abortBusy,
  onAbort,
}: SessionAlertBannersProps) {
  const { t, locale } = useTranslation();
  const outcomeView = showTerminalError
    ? describeTurnOutcome(lastOutcome, errorMessage, locale)
    : null;
  const isWarningTone = outcomeView?.tone === "warning";
  const bannerTime = errorAt && errorAt > 0 ? errorAt : lastOutcome?.occurred_at;

  return (
    <>
      {/* Prominent terminal error / abnormal TurnOutcome card with recovery actions */}
      {showTerminalError && outcomeView && (
        <div
          role="alert"
          data-testid="session-error-banner"
          className={`rounded-xl border px-3.5 py-2.5 space-y-2 ${
            isWarningTone
              ? "border-warning-line bg-warning-subtle"
              : "border-danger-line bg-danger-subtle"
          }`}
        >
          <div className="flex items-start justify-between gap-2">
            <div className="flex items-start gap-2 min-w-0">
              <AlertTriangle
                className={`h-4 w-4 shrink-0 mt-0.5 ${
                  isWarningTone ? "text-warning" : "text-danger"
                }`}
              />
              <div className="min-w-0 space-y-0.5">
                <div className="flex items-center gap-2 flex-wrap">
                  <span
                    className={`text-xs font-semibold ${
                      isWarningTone ? "text-warning" : "text-danger"
                    }`}
                  >
                    {outcomeView.title}
                  </span>
                  {outcomeView.badge && (
                    <span
                      data-testid="session-outcome-badge"
                      className={`rounded border px-1.5 py-0.5 font-mono text-[10px] leading-none ${
                        isWarningTone
                          ? "border-warning-line bg-surface/70 text-warning"
                          : "border-danger-line bg-surface/70 text-danger"
                      }`}
                    >
                      {outcomeView.badge}
                    </span>
                  )}
                  {bannerTime && bannerTime > 0 && (
                    <span
                      className={`text-[11px] tabular-nums ${
                        isWarningTone ? "text-warning/75" : "text-danger/75"
                      }`}
                    >
                      {formatRelativeTime(bannerTime, Date.now(), locale)}
                    </span>
                  )}
                </div>
                <p
                  className={`text-[11.5px] font-mono break-words leading-relaxed ${
                    isWarningTone ? "text-warning" : "text-danger"
                  }`}
                >
                  {outcomeView.message}
                </p>
              </div>
            </div>
          </div>
          <div className="flex items-center justify-end gap-2">
            <button
              type="button"
              onClick={onContinue}
              className={`inline-flex items-center gap-1.5 rounded-lg border bg-surface hover:bg-hover px-2.5 py-1 text-[11.5px] font-medium transition ${
                isWarningTone
                  ? "border-warning-line text-warning"
                  : "border-danger-line text-danger"
              }`}
            >
              <RefreshCw className="h-3 w-3" />
              <span>{t("chat.alert.continue")}</span>
            </button>
            <button
              type="button"
              disabled={dismissBusy}
              onClick={onDismissError}
              data-testid="session-dismiss-error-button"
              className={`rounded-lg px-2 py-1 text-[11.5px] disabled:opacity-50 transition ${
                isWarningTone
                  ? "text-warning/80 hover:text-warning"
                  : "text-danger/80 hover:text-danger"
              }`}
            >
              {dismissBusy ? t("chat.alert.dismissing") : t("common.dismiss")}
            </button>
          </div>
        </div>
      )}

      {/* Subtle inline notices for live stream truncation or degraded replay */}
      {streamTruncated && (
        <div
          role="status"
          data-testid="session-stream-truncated-notice"
          className="flex items-center gap-1.5 rounded-lg border border-warning-line bg-warning-subtle px-2.5 py-1.5 text-[11px] text-warning"
        >
          <Info className="h-3.5 w-3.5 shrink-0" />
          <span>{t("chat.alert.streamTruncated")}</span>
        </div>
      )}

      {streamDegraded && (
        <div
          role="status"
          data-testid="session-stream-degraded-notice"
          title={streamDegradedReason || undefined}
          className="flex items-center gap-1.5 rounded-lg border border-info-line bg-info-subtle px-2.5 py-1.5 text-[11px] text-info"
        >
          <Info className="h-3.5 w-3.5 shrink-0" />
          <span>{t("chat.alert.streamDegraded")}</span>
        </div>
      )}

      {/* Non-blocking background task indicator (e.g. agy background work after main turn) */}
      {status === "background_running" && !hasPendingInteractions && (
        <div
          role="status"
          data-testid="session-background-running-pill"
          className="inline-flex items-center gap-1.5 rounded-full border border-info-line bg-info-subtle px-2.5 py-1 text-[11px] font-medium text-info"
        >
          <span className="h-1.5 w-1.5 rounded-full bg-info-solid animate-pulse shrink-0" />
          <span>{t("chat.alert.backgroundRunning")}</span>
        </div>
      )}

      {/* Live retrying or silent-stall warning bar, or lightweight activity bar */}
      {!hasPendingInteractions && liveActivity?.phase === "retrying" ? (
        <div
          role="status"
          data-testid="session-retrying-banner"
          className="rounded-lg border border-warning-line bg-warning-subtle px-3 py-2 text-[11.5px] text-warning flex items-center justify-between gap-2"
        >
          <span className="inline-flex items-center gap-2 min-w-0">
            <RefreshCw className="h-3.5 w-3.5 animate-spin text-warning shrink-0" />
            <span className="truncate font-medium">
              {liveActivity.label || t("chat.alert.retryingDefault")}
              {stallState.level !== "none"
                ? ` (${formatSilenceDuration(stallState.silentSec, locale)})`
                : ""}
            </span>
          </span>
          <button
            type="button"
            disabled={abortBusy}
            onClick={onAbort}
            className="shrink-0 min-w-[58px] inline-flex items-center justify-center gap-1 rounded-md border border-warning-line bg-surface hover:bg-hover disabled:opacity-50 px-2 py-1 text-[11px] font-medium text-warning transition"
          >
            <Square className="h-2.5 w-2.5 shrink-0 fill-current" />
            <span>{abortBusy ? "..." : t("chat.header.stop")}</span>
          </button>
        </div>
      ) : !hasPendingInteractions && stallState.level !== "none" ? (
        <div
          role="status"
          data-testid="session-stall-banner"
          className={`rounded-lg border px-3 py-2 text-[11.5px] flex items-center justify-between gap-2 ${
            stallState.level === "critical"
              ? "border-danger-line bg-danger-subtle text-danger"
              : "border-warning-line bg-warning-subtle text-warning"
          }`}
        >
          <span className="inline-flex items-center gap-2 min-w-0">
            <AlertTriangle
              className={`h-3.5 w-3.5 shrink-0 ${
                stallState.level === "critical" ? "text-danger" : "text-warning"
              }`}
            />
            <span className="truncate">
              {t("chat.alert.stallMessage", {
                duration: formatSilenceDuration(stallState.silentSec, locale),
              })}
            </span>
          </span>
          <button
            type="button"
            disabled={abortBusy}
            onClick={onAbort}
            className={`shrink-0 min-w-[58px] inline-flex items-center justify-center gap-1 rounded-md border bg-surface hover:bg-hover disabled:opacity-50 px-2 py-1 text-[11px] font-medium transition ${
              stallState.level === "critical"
                ? "border-danger-line text-danger"
                : "border-warning-line text-warning"
            }`}
          >
            <Square className="h-2.5 w-2.5 shrink-0 fill-current" />
            <span>{abortBusy ? "..." : t("chat.header.stop")}</span>
          </button>
        </div>
      ) : (
        liveActivity &&
        liveActivity.phase !== "idle" &&
        liveActivity.phase !== "error" &&
        liveActivity.phase !== "waiting_input" &&
        !hasPendingInteractions && (
          <div className="flex items-center gap-1.5 px-1 text-[11.5px] text-fg-muted">
            <Loader2 className="h-3 w-3 animate-spin text-info shrink-0" />
            <span className="truncate">{liveActivity.label || t("chat.alert.workingDefault")}</span>
          </div>
        )
      )}
    </>
  );
}
