import React, { useEffect, useState } from "react";
import { Download, ExternalLink, Maximize2, Minimize2 } from "lucide-react";
import type { FileContentResponse } from "@hydra/protocol";
import {
  createMediaPreviewBlob,
  formatFileSize,
  getFileBasename,
  triggerBlobDownload,
  type MediaPreviewKind,
} from "../utils/mediaPreview.js";
import { DEFAULT_LOCALE, translate, useTranslation, type Locale } from "../i18n/index.js";

export type ImageZoomMode = "fit" | "actual";

export interface ImageDimensions {
  width: number;
  height: number;
}

export interface MediaFilePreviewProps {
  file: FileContentResponse;
  filePath: string;
  kind: MediaPreviewKind;
}

export interface MediaFilePreviewViewProps {
  file: FileContentResponse;
  filePath: string;
  kind: MediaPreviewKind;
  blobUrl: string | null;
  decodeErr: string;
  imgLoadErr: boolean;
  zoomMode: ImageZoomMode;
  naturalSize: ImageDimensions | null;
  onZoomChange: (mode: ImageZoomMode) => void;
  onImageLoad: (size: ImageDimensions) => void;
  onImageError: () => void;
  onDownload: () => void;
  onOpenNewTab: () => void;
}

const CHECKERBOARD_STYLE: React.CSSProperties = {
  backgroundImage:
    "linear-gradient(45deg, rgba(128, 128, 128, 0.08) 25%, transparent 25%), " +
    "linear-gradient(-45deg, rgba(128, 128, 128, 0.08) 25%, transparent 25%), " +
    "linear-gradient(45deg, transparent 75%, rgba(128, 128, 128, 0.08) 75%), " +
    "linear-gradient(-45deg, transparent 75%, rgba(128, 128, 128, 0.08) 75%)",
  backgroundSize: "16px 16px",
  backgroundPosition: "0 0, 0 8px, 8px -8px, -8px 0px",
};

export function bindMediaPreviewObjectUrl(
  file: FileContentResponse,
  kind: MediaPreviewKind,
  callbacks: {
    onUrl: (url: string) => void;
    onError: (message: string) => void;
  },
  urlApi: Pick<typeof URL, "createObjectURL" | "revokeObjectURL"> = URL,
  locale: Locale = DEFAULT_LOCALE
): () => void {
  let createdUrl: string | null = null;
  try {
    const blob = createMediaPreviewBlob(file, kind);
    createdUrl = urlApi.createObjectURL(blob);
    callbacks.onUrl(createdUrl);
  } catch (err) {
    if (createdUrl !== null) {
      urlApi.revokeObjectURL(createdUrl);
      createdUrl = null;
    }
    callbacks.onError(
      err instanceof Error ? err.message : translate(locale, "media.decodeFailed")
    );
    return () => {};
  }

  return () => {
    if (createdUrl !== null) {
      urlApi.revokeObjectURL(createdUrl);
      createdUrl = null;
    }
  };
}

export function MediaFilePreviewView({
  file,
  filePath,
  kind,
  blobUrl,
  decodeErr,
  imgLoadErr,
  zoomMode,
  naturalSize,
  onZoomChange,
  onImageLoad,
  onImageError,
  onDownload,
  onOpenNewTab,
}: MediaFilePreviewViewProps) {
  const { t } = useTranslation();
  const basename = getFileBasename(filePath);
  const formattedSize = formatFileSize(file.size);

  if (decodeErr) {
    return (
      <div className="p-4">
        <div
          role="alert"
          className="rounded-lg border border-warning-line bg-warning-subtle p-3 text-xs text-warning"
        >
          {t("media.unableToPreview", { name: basename, error: decodeErr })}
        </div>
      </div>
    );
  }

  if (kind === "pdf") {
    return (
      <div className="flex flex-col h-full min-h-0 bg-canvas">
        <div className="shrink-0 flex flex-wrap items-center justify-between gap-2 border-b border-line-subtle bg-surface-subtle px-3 py-1.5 text-[11px]">
          <div className="flex items-center gap-2 min-w-0 text-fg-muted">
            <span className="tabular-nums shrink-0">{formattedSize}</span>
            <span className="truncate">{t("media.pdfFallbackHint")}</span>
          </div>
          <div className="flex items-center gap-1.5 shrink-0">
            <button
              type="button"
              disabled={!blobUrl}
              onClick={onOpenNewTab}
              title={t("media.openPdfNewTabTitle")}
              className="h-6 inline-flex items-center gap-1 rounded-md border border-line bg-surface hover:bg-hover px-2 text-[11px] text-fg-secondary hover:text-fg disabled:opacity-40 transition"
            >
              <ExternalLink className="h-3 w-3" />
              <span>{t("media.openInNewTab")}</span>
            </button>
            <button
              type="button"
              disabled={!blobUrl}
              onClick={onDownload}
              title={t("media.downloadTitle", { name: basename })}
              className="h-6 inline-flex items-center gap-1 rounded-md border border-line bg-surface hover:bg-hover px-2 text-[11px] text-fg-secondary hover:text-fg disabled:opacity-40 transition"
            >
              <Download className="h-3 w-3" />
              <span>{t("media.download")}</span>
            </button>
          </div>
        </div>
        <div className="flex-1 min-h-0 flex flex-col">
          {blobUrl ? (
            <iframe
              src={blobUrl}
              title={filePath}
              className="w-full h-full flex-1 min-h-[60vh] border-0 bg-surface"
            />
          ) : (
            <p className="p-5 text-xs text-fg-muted">{t("media.preparingPdf")}</p>
          )}
        </div>
      </div>
    );
  }

  return (
    <div className="flex flex-col h-full min-h-0 bg-canvas">
      <div className="shrink-0 flex flex-wrap items-center justify-between gap-2 border-b border-line-subtle bg-surface-subtle px-3 py-1.5 text-[11px]">
        <div className="flex items-center gap-2 text-fg-muted tabular-nums">
          {naturalSize && (
            <span>
              {naturalSize.width} × {naturalSize.height}
            </span>
          )}
          {naturalSize && <span aria-hidden="true">·</span>}
          <span>{formattedSize}</span>
        </div>
        <div className="flex items-center gap-1.5">
          <div
            role="group"
            aria-label={t("media.imageZoomModeAria")}
            className="inline-flex items-center rounded-md border border-line bg-surface p-0.5"
          >
            <button
              type="button"
              aria-pressed={zoomMode === "fit"}
              onClick={() => onZoomChange("fit")}
              title={t("media.fitTitle")}
              className={`h-5 inline-flex items-center gap-1 rounded px-2 text-[11px] transition ${
                zoomMode === "fit"
                  ? "bg-accent-subtle text-accent-text font-medium"
                  : "text-fg-secondary hover:text-fg"
              }`}
            >
              <Minimize2 className="h-3 w-3" />
              <span>{t("media.fit")}</span>
            </button>
            <button
              type="button"
              aria-pressed={zoomMode === "actual"}
              onClick={() => onZoomChange("actual")}
              title={t("media.actualTitle")}
              className={`h-5 inline-flex items-center gap-1 rounded px-2 text-[11px] transition ${
                zoomMode === "actual"
                  ? "bg-accent-subtle text-accent-text font-medium"
                  : "text-fg-secondary hover:text-fg"
              }`}
            >
              <Maximize2 className="h-3 w-3" />
              <span>100%</span>
            </button>
          </div>
          <button
            type="button"
            disabled={!blobUrl}
            onClick={onDownload}
            title={t("media.downloadTitle", { name: basename })}
            className="h-6 inline-flex items-center gap-1 rounded-md border border-line bg-surface hover:bg-hover px-2 text-[11px] text-fg-secondary hover:text-fg disabled:opacity-40 transition"
          >
            <Download className="h-3 w-3" />
            <span>{t("media.download")}</span>
          </button>
        </div>
      </div>

      <div
        className={`flex-1 min-h-0 overflow-auto p-4 bg-surface-subtle ${
          zoomMode === "fit" ? "flex items-center justify-center" : "flex items-start justify-start"
        }`}
        style={CHECKERBOARD_STYLE}
      >
        {imgLoadErr ? (
          <div
            role="alert"
            className="rounded-lg border border-warning-line bg-warning-subtle p-3 text-xs text-warning"
          >
            {t("media.imageRenderFailed", { name: basename })}
          </div>
        ) : blobUrl ? (
          <img
            src={blobUrl}
            alt={basename}
            onLoad={(ev) => {
              const img = ev.currentTarget;
              if (img.naturalWidth > 0 && img.naturalHeight > 0) {
                onImageLoad({ width: img.naturalWidth, height: img.naturalHeight });
              }
            }}
            onError={onImageError}
            className={
              zoomMode === "fit"
                ? "max-w-full max-h-full w-auto h-auto object-contain rounded shadow-sm"
                : "max-w-none rounded shadow-sm"
            }
          />
        ) : (
          <p className="text-xs text-fg-muted">{t("media.preparingImage")}</p>
        )}
      </div>
    </div>
  );
}

export function MediaFilePreview({ file, filePath, kind }: MediaFilePreviewProps) {
  const { locale } = useTranslation();
  const [blobUrl, setBlobUrl] = useState<string | null>(null);
  const [decodeErr, setDecodeErr] = useState("");
  const [imgLoadErr, setImgLoadErr] = useState(false);
  const [zoomMode, setZoomMode] = useState<ImageZoomMode>("fit");
  const [naturalSize, setNaturalSize] = useState<ImageDimensions | null>(null);

  useEffect(() => {
    setBlobUrl(null);
    setDecodeErr("");
    setImgLoadErr(false);
    setNaturalSize(null);
    setZoomMode("fit");

    return bindMediaPreviewObjectUrl(
      file,
      kind,
      {
        onUrl: setBlobUrl,
        onError: setDecodeErr,
      },
      URL,
      locale
    );
  }, [file, kind, locale]);

  const handleDownload = () => {
    if (!blobUrl) return;
    triggerBlobDownload(blobUrl, filePath);
  };

  const handleOpenNewTab = () => {
    if (!blobUrl || typeof window === "undefined") return;
    window.open(blobUrl, "_blank", "noopener,noreferrer");
  };

  return (
    <MediaFilePreviewView
      file={file}
      filePath={filePath}
      kind={kind}
      blobUrl={blobUrl}
      decodeErr={decodeErr}
      imgLoadErr={imgLoadErr}
      zoomMode={zoomMode}
      naturalSize={naturalSize}
      onZoomChange={setZoomMode}
      onImageLoad={setNaturalSize}
      onImageError={() => setImgLoadErr(true)}
      onDownload={handleDownload}
      onOpenNewTab={handleOpenNewTab}
    />
  );
}
