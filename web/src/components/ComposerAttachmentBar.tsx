import React from "react";
import { FileCode2, X } from "lucide-react";
import {
  formatAttachmentBytes,
  type ComposerFileDraft,
  type ComposerImageDraft,
} from "../utils/imageAttachment.js";
import { useTranslation } from "../i18n/index.js";

interface Props {
  images: ComposerImageDraft[];
  files: ComposerFileDraft[];
  disabled?: boolean;
  onRemoveImage: (id: string) => void;
  onRemoveFile: (id: string) => void;
}

export function ComposerAttachmentBar({
  images,
  files,
  disabled = false,
  onRemoveImage,
  onRemoveFile,
}: Props) {
  const { t } = useTranslation();
  if (images.length === 0 && files.length === 0) return null;

  return (
    <div
      className="flex flex-wrap items-center gap-2 px-0.5 pb-1"
      aria-label={t("chat.attachments.aria")}
    >
      {images.map((img) => (
        <div
          key={img.id}
          className="group relative flex items-center gap-2 rounded-lg border border-line bg-elevated p-1 pr-6 max-w-[200px]"
        >
          {img.previewUrl ? (
            <img
              src={img.previewUrl}
              alt={img.name}
              className="h-10 w-10 rounded-md object-cover border border-line-subtle shrink-0 bg-surface-subtle"
            />
          ) : (
            <div className="h-10 w-10 rounded-md bg-hover shrink-0" />
          )}
          <div className="min-w-0 leading-tight">
            <div className="truncate text-[11px] text-fg" title={img.name}>
              {img.name}
            </div>
            <div className="text-[10px] text-fg-muted tabular-nums">
              {formatAttachmentBytes(img.sizeBytes)}
            </div>
          </div>
          <button
            type="button"
            disabled={disabled}
            onClick={() => onRemoveImage(img.id)}
            aria-label={t("chat.attachments.removeAria", { name: img.name })}
            className="absolute right-1 top-1 h-4 w-4 inline-flex items-center justify-center rounded-full border border-line bg-surface text-fg-muted hover:bg-active hover:text-fg disabled:opacity-40 transition"
          >
            <X className="h-2.5 w-2.5" />
          </button>
        </div>
      ))}

      {files.map((f) => {
        const lineLabel =
          f.startLine && f.startLine > 0
            ? f.endLine && f.endLine > f.startLine
              ? `:L${f.startLine}-L${f.endLine}`
              : `:L${f.startLine}`
            : "";
        return (
          <div
            key={f.id}
            className="inline-flex items-center gap-1.5 rounded-lg border border-accent-line bg-accent-subtle px-2 py-1 text-[11.5px] text-accent-text max-w-[260px]"
            title={`${f.path}${lineLabel}`}
          >
            <FileCode2 className="h-3.5 w-3.5 text-accent-text shrink-0" />
            <span className="truncate font-mono">
              @{f.path}
              {lineLabel && <span className="opacity-80">{lineLabel}</span>}
            </span>
            <button
              type="button"
              disabled={disabled}
              onClick={() => onRemoveFile(f.id)}
              aria-label={t("chat.attachments.removeAria", { name: f.path })}
              className="ml-0.5 rounded p-0.5 text-accent-text hover:bg-hover hover:text-fg disabled:opacity-40 transition shrink-0"
            >
              <X className="h-3 w-3" />
            </button>
          </div>
        );
      })}
    </div>
  );
}
