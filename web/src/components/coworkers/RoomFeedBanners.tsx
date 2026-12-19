import React from "react";
import {
  AlertTriangle,
  Archive,
  Check,
  CheckCircle2,
  Loader2,
  PauseCircle,
  Play,
  RotateCcw,
  X,
} from "lucide-react";
import type { WorkroomSummary } from "@hydra/protocol";
import type { TranslateFn } from "../../i18n/index.js";

export type WorkroomBannerActionKind =
  | "acknowledge"
  | "resume"
  | "archive"
  | "unarchive";

export interface RoomFeedBannersProps {
  workroom: WorkroomSummary;
  showActionBanner: boolean;
  isArchived: boolean;
  writesDisabled: boolean;
  bannerBusy: WorkroomBannerActionKind | null;
  bannerError: string;
  t: TranslateFn;
  onBannerAction: (kind: WorkroomBannerActionKind) => void;
  onDismissBannerError: () => void;
}

export function RoomFeedBanners({
  workroom,
  showActionBanner,
  isArchived,
  writesDisabled,
  bannerBusy,
  bannerError,
  t,
  onBannerAction,
  onDismissBannerError,
}: RoomFeedBannersProps) {
  const showContinueAction =
    workroom.status === "paused" || workroom.status === "completed";

  return (
    <>
      {/* Needs-Boss / Completion / Paused Action Banner */}
      {showActionBanner && (
        <div
          data-testid="workroom-action-banner"
          className={`px-4 py-3 border-b flex flex-col gap-2 ${
            workroom.status === "completed"
              ? "border-success-line bg-success-subtle"
              : "border-warning-line bg-warning-subtle"
          }`}
        >
          <div className="flex flex-wrap items-start justify-between gap-2">
            <div className="flex items-start gap-2 min-w-0 flex-1">
              {workroom.status === "completed" ? (
                <CheckCircle2 className="h-4 w-4 text-success shrink-0 mt-0.5" />
              ) : workroom.pause_reason === "owner_paused" ? (
                <PauseCircle className="h-4 w-4 text-warning shrink-0 mt-0.5" />
              ) : (
                <AlertTriangle className="h-4 w-4 text-warning shrink-0 mt-0.5" />
              )}
              <div className="min-w-0">
                <div
                  className={`text-xs font-semibold ${
                    workroom.status === "completed" ? "text-success" : "text-warning"
                  }`}
                >
                  {workroom.status === "completed"
                    ? t("feed.banner.completedTitle")
                    : workroom.pause_reason === "hard_fuse"
                      ? t("feed.banner.hardFuseTitle", {
                          current: workroom.autonomous_turns_since_owner,
                          max: workroom.max_autonomous_turns,
                        })
                      : workroom.pause_reason === "owner_paused"
                        ? t("feed.banner.pausedTitle")
                        : workroom.pause_reason === "readonly_mode"
                          ? t("feed.banner.readOnlyTitle")
                          : t("feed.banner.needsBossTitle")}
                </div>
                {workroom.completion_summary ? (
                  <p className="text-[11px] text-fg-secondary mt-0.5 leading-relaxed">
                    {workroom.completion_summary}
                  </p>
                ) : workroom.pause_reason === "hard_fuse" ? (
                  <p className="text-[11px] text-fg-secondary mt-0.5">
                    {t("feed.banner.hardFuseDesc")}
                  </p>
                ) : (
                  <p className="text-[11px] text-fg-secondary mt-0.5">
                    {t("feed.banner.defaultDesc")}
                  </p>
                )}
              </div>
            </div>

            <div className="flex items-center gap-1.5 shrink-0">
              {workroom.needs_owner_attention && (
                <button
                  type="button"
                  data-testid="workroom-acknowledge-btn"
                  disabled={bannerBusy !== null || writesDisabled}
                  onClick={() => onBannerAction("acknowledge")}
                  title={t("feed.banner.acknowledgeTitle")}
                  className="inline-flex items-center gap-1 rounded-lg border border-line bg-surface hover:bg-hover px-2.5 py-1.5 text-xs font-medium text-fg disabled:opacity-50 transition"
                >
                  {bannerBusy === "acknowledge" ? (
                    <Loader2 className="h-3 w-3 animate-spin" />
                  ) : (
                    <Check className="h-3 w-3" />
                  )}
                  <span>{t("feed.banner.acknowledge")}</span>
                </button>
              )}
              {showContinueAction && (
                <button
                  type="button"
                  data-testid="workroom-continue-btn"
                  disabled={bannerBusy !== null || writesDisabled}
                  onClick={() => onBannerAction("resume")}
                  className="inline-flex items-center gap-1 rounded-lg bg-accent hover:bg-accent-hover px-2.5 py-1.5 text-xs font-medium text-accent-fg disabled:opacity-50 transition"
                >
                  {bannerBusy === "resume" ? (
                    <Loader2 className="h-3 w-3 animate-spin" />
                  ) : (
                    <Play className="h-3 w-3" />
                  )}
                  <span>{t("feed.banner.continue")}</span>
                </button>
              )}
              <button
                type="button"
                data-testid="workroom-archive-btn"
                disabled={bannerBusy !== null || writesDisabled}
                onClick={() => onBannerAction("archive")}
                className="inline-flex items-center gap-1 rounded-lg border border-line bg-surface hover:bg-hover px-2.5 py-1.5 text-xs font-medium text-fg-secondary disabled:opacity-50 transition"
              >
                {bannerBusy === "archive" ? (
                  <Loader2 className="h-3 w-3 animate-spin" />
                ) : (
                  <Archive className="h-3 w-3" />
                )}
                <span>{t("workroom.action.archive")}</span>
              </button>
            </div>
          </div>
        </div>
      )}

      {/* Archived Banner with Unarchive Action */}
      {isArchived && (
        <div
          data-testid="workroom-archived-banner"
          className="px-4 py-3 border-b border-line bg-surface-subtle flex flex-wrap items-center justify-between gap-2"
        >
          <div className="flex items-start gap-2 min-w-0 flex-1">
            <Archive className="h-4 w-4 text-fg-muted shrink-0 mt-0.5" />
            <div className="min-w-0">
              <div className="text-xs font-semibold text-fg">
                {t("feed.banner.archivedTitle")}
              </div>
              <p className="text-[11px] text-fg-muted mt-0.5">
                {t("feed.banner.archivedDesc")}
              </p>
            </div>
          </div>
          <button
            type="button"
            data-testid="workroom-unarchive-btn"
            disabled={bannerBusy !== null || writesDisabled}
            onClick={() => onBannerAction("unarchive")}
            title={t("feed.banner.unarchiveTitle")}
            className="inline-flex items-center gap-1 rounded-lg border border-line bg-surface hover:bg-hover px-2.5 py-1.5 text-xs font-medium text-fg disabled:opacity-50 transition shrink-0"
          >
            {bannerBusy === "unarchive" ? (
              <Loader2 className="h-3 w-3 animate-spin" />
            ) : (
              <RotateCcw className="h-3 w-3" />
            )}
            <span>{t("workroom.action.unarchive")}</span>
          </button>
        </div>
      )}

      {/* In-place Top Banner Action Error */}
      {bannerError && (
        <div
          role="alert"
          data-testid="workroom-banner-error"
          className="px-4 py-2 border-b border-danger-line bg-danger-subtle flex items-center justify-between gap-2 text-xs text-danger"
        >
          <span className="min-w-0 break-words">{bannerError}</span>
          <button
            type="button"
            onClick={onDismissBannerError}
            aria-label={t("feed.banner.dismissErrorAria")}
            className="h-5 w-5 inline-flex items-center justify-center rounded hover:bg-hover shrink-0"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      )}
    </>
  );
}
