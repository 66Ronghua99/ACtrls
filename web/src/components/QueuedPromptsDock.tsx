import React from "react";
import {
  CornerDownLeft,
  FileCode2,
  Image,
  ListOrdered,
  Loader2,
  Paperclip,
  PauseCircle,
  X,
} from "lucide-react";
import type { QueuedPromptView } from "@hydra/protocol";
import { formatQueuePauseReason } from "../utils/promptQueue.js";
import { useTranslation } from "../i18n/index.js";

export interface QueuedPromptsDockProps {
  items: readonly QueuedPromptView[];
  paused: boolean;
  pauseReason?: string;
  isActiveTurn: boolean;
  busyIds?: ReadonlySet<string>;
  disabled?: boolean;
  disabledReason?: string;
  onInsert: (queueId: string) => void;
  onCancel: (queueId: string) => void;
}

export function QueuedPromptsDock({
  items,
  paused,
  pauseReason,
  isActiveTurn,
  busyIds,
  disabled = false,
  disabledReason,
  onInsert,
  onCancel,
}: QueuedPromptsDockProps) {
  const { t, locale } = useTranslation();
  if (items.length === 0) {
    return null;
  }

  const formattedReason = formatQueuePauseReason(pauseReason, locale);
  const pausedBannerText = formattedReason
    ? t("chat.queueDock.pausedWithReason", { reason: formattedReason })
    : t("chat.queueDock.pausedBanner");

  return (
    <section
      aria-label={t("chat.queueDock.aria")}
      data-testid="queued-prompts-dock"
      className={`rounded-xl border bg-surface overflow-hidden ${
        paused ? "border-warning-line" : "border-line"
      }`}
    >
      {/* Header strip */}
      <div
        className={`flex flex-wrap items-center justify-between gap-2 px-3 py-1.5 border-b border-line-subtle ${
          paused ? "bg-warning-subtle" : "bg-surface-subtle"
        }`}
      >
        <div className="inline-flex items-center gap-1.5 text-[11.5px] font-medium">
          {paused ? (
            <PauseCircle className="h-3.5 w-3.5 text-warning shrink-0" />
          ) : (
            <ListOrdered className="h-3.5 w-3.5 text-info shrink-0" />
          )}
          <span className={paused ? "text-warning" : "text-info"}>
            {t("chat.queueDock.count", { count: items.length })}
          </span>
        </div>

        {paused && (
          <div
            role="status"
            data-testid="queued-prompts-paused-banner"
            className="inline-flex items-center gap-1.5 rounded-md border border-warning-line bg-warning-subtle px-2 py-0.5 text-[11px] font-medium text-warning max-w-full"
          >
            <span className="truncate">{pausedBannerText}</span>
          </div>
        )}
      </div>

      {/* FIFO queue items */}
      <div className="divide-y divide-line-subtle max-h-48 overflow-y-auto">
        {items.map((item, idx) => {
          const isDispatching = item.state === "dispatching";
          const isBusy = Boolean(busyIds?.has(item.queue_id));
          const actionDisabled = disabled || isDispatching || isBusy;
          const displayPreview = (item.preview || item.text || "").trim();
          const fullText = (item.text || item.preview || "").trim();
          const imageCount = item.image_count ?? 0;
          const filePaths = Array.isArray(item.file_paths)
            ? item.file_paths.filter((p) => typeof p === "string" && p.trim().length > 0)
            : [];
          const fallbackAttachmentCount =
            imageCount === 0 && filePaths.length === 0 ? (item.attachment_count ?? 0) : 0;
          const hasAttachmentSummary =
            imageCount > 0 || filePaths.length > 0 || fallbackAttachmentCount > 0;

          const insertLabel =
            !isActiveTurn && paused ? t("chat.queueDock.sendNow") : t("chat.queueDock.insert");
          const insertTitle =
            disabled && disabledReason
              ? disabledReason
              : isDispatching
                ? t("chat.queueDock.sendingMsg")
                : isActiveTurn
                  ? t("chat.queueDock.insertActiveTitle")
                  : t("chat.queueDock.insertPausedTitle");
          const cancelTitle =
            disabled && disabledReason
              ? disabledReason
              : isDispatching
                ? t("chat.queueDock.cancelSendingTitle")
                : t("chat.queueDock.cancelTitle");

          return (
            <div
              key={item.queue_id}
              data-testid={`queued-prompt-item-${item.queue_id}`}
              className="flex items-start justify-between gap-2 sm:gap-2.5 px-2.5 sm:px-3 py-2 bg-surface hover:bg-hover transition"
            >
              <div className="min-w-0 flex-1 space-y-1">
                <div className="flex items-start gap-2 min-w-0">
                  <span className="mt-0.5 inline-flex items-center justify-center rounded border border-line bg-elevated px-1.5 py-0.5 text-[10px] font-mono text-fg-muted tabular-nums shrink-0">
                    #{idx + 1}
                  </span>
                  {displayPreview ? (
                    <p
                      title={fullText || undefined}
                      className="text-xs text-fg line-clamp-2 break-words leading-snug min-w-0"
                    >
                      {displayPreview}
                    </p>
                  ) : (
                    <p className="text-xs italic text-fg-muted leading-snug">
                      {t("chat.queueDock.attachmentOnly")}
                    </p>
                  )}
                </div>

                {hasAttachmentSummary && (
                  <div className="flex flex-wrap items-center gap-1.5 pl-7">
                    {imageCount > 0 && (
                      <span className="inline-flex items-center gap-1 rounded-md border border-line bg-elevated px-1.5 py-0.5 text-[10.5px] text-fg-secondary">
                        <Image className="h-3 w-3 text-info shrink-0" />
                        <span>
                          {imageCount === 1
                            ? t("chat.queueDock.oneImage")
                            : t("chat.queueDock.manyImages", { count: imageCount })}
                        </span>
                      </span>
                    )}
                    {filePaths.map((filePath, fileIdx) => (
                      <span
                        key={`${filePath}-${fileIdx}`}
                        title={`@${filePath}`}
                        className="inline-flex items-center gap-1 rounded-md border border-info-line bg-info-subtle px-1.5 py-0.5 text-[10.5px] font-mono text-info max-w-[200px]"
                      >
                        <FileCode2 className="h-3 w-3 text-info shrink-0" />
                        <span className="truncate">@{filePath}</span>
                      </span>
                    ))}
                    {fallbackAttachmentCount > 0 && (
                      <span className="inline-flex items-center gap-1 rounded-md border border-line bg-elevated px-1.5 py-0.5 text-[10.5px] text-fg-secondary">
                        <Paperclip className="h-3 w-3 text-fg-muted shrink-0" />
                        <span>
                          {fallbackAttachmentCount === 1
                            ? t("chat.queueDock.oneAttachment")
                            : t("chat.queueDock.manyAttachments", {
                                count: fallbackAttachmentCount,
                              })}
                        </span>
                      </span>
                    )}
                  </div>
                )}
              </div>

              <div className="flex items-center gap-1 sm:gap-1.5 shrink-0">
                {isDispatching && (
                  <span
                    role="status"
                    data-testid={`queued-prompt-dispatching-${item.queue_id}`}
                    title={t("common.sending")}
                    className="inline-flex items-center gap-1 px-1 sm:px-1.5 text-[11px] font-medium text-info"
                  >
                    <Loader2 className="h-3 w-3 animate-spin shrink-0" aria-hidden="true" />
                    <span className="sr-only sm:not-sr-only">{t("common.sending")}</span>
                  </span>
                )}
                <button
                  type="button"
                  data-testid={`queued-prompt-insert-${item.queue_id}`}
                  disabled={actionDisabled}
                  onClick={() => onInsert(item.queue_id)}
                  title={insertTitle}
                  className={`inline-flex items-center gap-1 rounded-md border px-1.5 sm:px-2 py-1 text-[11px] font-medium disabled:opacity-40 transition ${
                    paused && !isActiveTurn
                      ? "border-warning-line bg-warning-subtle hover:opacity-90 text-warning"
                      : "border-info-line bg-info-subtle hover:opacity-90 text-info"
                  }`}
                >
                  {isBusy ? (
                    <Loader2 className="h-3 w-3 animate-spin shrink-0" />
                  ) : (
                    <CornerDownLeft className="h-3 w-3 shrink-0" />
                  )}
                  <span>{insertLabel}</span>
                </button>
                <button
                  type="button"
                  data-testid={`queued-prompt-cancel-${item.queue_id}`}
                  disabled={actionDisabled}
                  onClick={() => onCancel(item.queue_id)}
                  aria-label={t("chat.queueDock.cancelTitle")}
                  title={cancelTitle}
                  className="inline-flex h-6 w-6 items-center justify-center rounded-md border border-line bg-elevated hover:bg-danger-subtle hover:border-danger-line hover:text-danger text-fg-muted disabled:opacity-40 transition"
                >
                  <X className="h-3.5 w-3.5" />
                </button>
              </div>
            </div>
          );
        })}
      </div>
    </section>
  );
}
