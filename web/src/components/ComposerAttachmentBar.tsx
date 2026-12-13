import React from "react";
import { FileCode2, X } from "lucide-react";
import {
  formatAttachmentBytes,
  type ComposerFileDraft,
  type ComposerImageDraft,
} from "../utils/imageAttachment.js";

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
  if (images.length === 0 && files.length === 0) return null;

  return (
    <div
      className="flex flex-wrap items-center gap-2 px-0.5 pb-1"
      aria-label="Prompt attachments"
    >
      {images.map((img) => (
        <div
          key={img.id}
          className="group relative flex items-center gap-2 rounded-lg border border-white/[0.1] bg-[#141720] p-1 pr-6 max-w-[200px]"
        >
          {img.previewUrl ? (
            <img
              src={img.previewUrl}
              alt={img.name}
              className="h-10 w-10 rounded-md object-cover border border-white/[0.06] shrink-0 bg-black/40"
            />
          ) : (
            <div className="h-10 w-10 rounded-md bg-white/[0.06] shrink-0" />
          )}
          <div className="min-w-0 leading-tight">
            <div className="truncate text-[11px] text-zinc-200" title={img.name}>
              {img.name}
            </div>
            <div className="text-[10px] text-zinc-500 tabular-nums">
              {formatAttachmentBytes(img.sizeBytes)}
            </div>
          </div>
          <button
            type="button"
            disabled={disabled}
            onClick={() => onRemoveImage(img.id)}
            aria-label={`Remove ${img.name}`}
            className="absolute right-1 top-1 h-4 w-4 inline-flex items-center justify-center rounded-full bg-zinc-900/90 text-zinc-400 hover:bg-zinc-700 hover:text-white disabled:opacity-40 transition"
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
            className="inline-flex items-center gap-1.5 rounded-lg border border-sky-500/25 bg-sky-500/10 px-2 py-1 text-[11.5px] text-sky-200 max-w-[260px]"
            title={`${f.path}${lineLabel}`}
          >
            <FileCode2 className="h-3.5 w-3.5 text-sky-400 shrink-0" />
            <span className="truncate font-mono">
              @{f.path}
              {lineLabel && <span className="text-sky-300/80">{lineLabel}</span>}
            </span>
            <button
              type="button"
              disabled={disabled}
              onClick={() => onRemoveFile(f.id)}
              aria-label={`Remove ${f.path}`}
              className="ml-0.5 rounded p-0.5 text-sky-300/70 hover:bg-sky-400/20 hover:text-white disabled:opacity-40 transition shrink-0"
            >
              <X className="h-3 w-3" />
            </button>
          </div>
        );
      })}
    </div>
  );
}
