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
import type { QueuedPromptView } from "@actrls/protocol";
import { formatQueuePauseReason } from "../utils/promptQueue.js";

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
  if (items.length === 0) {
    return null;
  }

  const formattedReason = formatQueuePauseReason(pauseReason);
  const pausedBannerText = formattedReason
    ? `Queue paused: ${formattedReason}`
    : "Queue paused";

  return (
    <section
      aria-label="Queued messages"
      data-testid="queued-prompts-dock"
      className={`rounded-xl border bg-[#111318] overflow-hidden ${
        paused ? "border-amber-500/35" : "border-white/[0.08]"
      }`}
    >
      {/* Header strip */}
      <div
        className={`flex flex-wrap items-center justify-between gap-2 px-3 py-1.5 border-b border-white/[0.06] ${
          paused ? "bg-amber-950/30" : "bg-[#171A21]/85"
        }`}
      >
        <div className="inline-flex items-center gap-1.5 text-[11.5px] font-medium">
          {paused ? (
            <PauseCircle className="h-3.5 w-3.5 text-amber-400 shrink-0" />
          ) : (
            <ListOrdered className="h-3.5 w-3.5 text-sky-400 shrink-0" />
          )}
          <span className={paused ? "text-amber-200" : "text-sky-200"}>
            Queued ({items.length})
          </span>
        </div>

        {paused && (
          <div
            role="status"
            data-testid="queued-prompts-paused-banner"
            className="inline-flex items-center gap-1.5 rounded-md border border-amber-500/35 bg-amber-950/45 px-2 py-0.5 text-[11px] font-medium text-amber-200 max-w-full"
          >
            <span className="truncate">{pausedBannerText}</span>
          </div>
        )}
      </div>

      {/* FIFO queue items */}
      <div className="divide-y divide-white/[0.05] max-h-48 overflow-y-auto">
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

          const insertLabel = !isActiveTurn && paused ? "Send now" : "Insert";
          const insertTitle =
            disabled && disabledReason
              ? disabledReason
              : isDispatching
                ? "Sending message..."
                : isActiveTurn
                  ? "Stop current turn and send this message immediately"
                  : "Send this queued message now";
          const cancelTitle =
            disabled && disabledReason
              ? disabledReason
              : isDispatching
                ? "Cannot cancel while sending"
                : "Cancel queued message";

          return (
            <div
              key={item.queue_id}
              data-testid={`queued-prompt-item-${item.queue_id}`}
              className="flex items-start justify-between gap-2.5 px-3 py-2 bg-[#111318] hover:bg-[#171A21]/60 transition"
            >
              <div className="min-w-0 flex-1 space-y-1">
                <div className="flex items-start gap-2 min-w-0">
                  <span className="mt-0.5 inline-flex items-center justify-center rounded border border-white/[0.08] bg-[#171A21] px-1.5 py-0.5 text-[10px] font-mono text-zinc-400 tabular-nums shrink-0">
                    #{idx + 1}
                  </span>
                  {displayPreview ? (
                    <p
                      title={fullText || undefined}
                      className="text-xs text-zinc-200 line-clamp-2 break-words leading-snug min-w-0"
                    >
                      {displayPreview}
                    </p>
                  ) : (
                    <p className="text-xs italic text-zinc-400 leading-snug">
                      (Attachment only)
                    </p>
                  )}
                </div>

                {hasAttachmentSummary && (
                  <div className="flex flex-wrap items-center gap-1.5 pl-7">
                    {imageCount > 0 && (
                      <span className="inline-flex items-center gap-1 rounded-md border border-white/[0.08] bg-[#171A21] px-1.5 py-0.5 text-[10.5px] text-zinc-300">
                        <Image className="h-3 w-3 text-sky-400/80 shrink-0" />
                        <span>{imageCount === 1 ? "1 image" : `${imageCount} images`}</span>
                      </span>
                    )}
                    {filePaths.map((filePath, fileIdx) => (
                      <span
                        key={`${filePath}-${fileIdx}`}
                        title={`@${filePath}`}
                        className="inline-flex items-center gap-1 rounded-md border border-sky-500/25 bg-sky-500/10 px-1.5 py-0.5 text-[10.5px] font-mono text-sky-200 max-w-[200px]"
                      >
                        <FileCode2 className="h-3 w-3 text-sky-400 shrink-0" />
                        <span className="truncate">@{filePath}</span>
                      </span>
                    ))}
                    {fallbackAttachmentCount > 0 && (
                      <span className="inline-flex items-center gap-1 rounded-md border border-white/[0.08] bg-[#171A21] px-1.5 py-0.5 text-[10.5px] text-zinc-300">
                        <Paperclip className="h-3 w-3 text-zinc-400 shrink-0" />
                        <span>
                          {fallbackAttachmentCount === 1
                            ? "1 attachment"
                            : `${fallbackAttachmentCount} attachments`}
                        </span>
                      </span>
                    )}
                  </div>
                )}
              </div>

              <div className="flex items-center gap-1.5 shrink-0">
                {isDispatching && (
                  <span
                    data-testid={`queued-prompt-dispatching-${item.queue_id}`}
                    className="inline-flex items-center gap-1 px-1.5 text-[11px] font-medium text-sky-300"
                  >
                    <Loader2 className="h-3 w-3 animate-spin shrink-0" />
                    <span>Sending...</span>
                  </span>
                )}
                <button
                  type="button"
                  data-testid={`queued-prompt-insert-${item.queue_id}`}
                  disabled={actionDisabled}
                  onClick={() => onInsert(item.queue_id)}
                  title={insertTitle}
                  className={`inline-flex items-center gap-1 rounded-md border px-2 py-1 text-[11px] font-medium disabled:opacity-40 transition ${
                    paused && !isActiveTurn
                      ? "border-amber-400/35 bg-amber-900/40 hover:bg-amber-800/50 text-amber-100"
                      : "border-sky-400/30 bg-sky-950/45 hover:bg-sky-900/55 text-sky-100"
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
                  aria-label="Cancel queued message"
                  title={cancelTitle}
                  className="inline-flex h-6 w-6 items-center justify-center rounded-md border border-white/[0.08] bg-[#171A21] hover:bg-rose-950/50 hover:border-rose-500/35 hover:text-rose-200 text-zinc-400 disabled:opacity-40 transition"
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
