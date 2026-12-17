import type { FileContentResponse } from "@hydra/protocol";

export const PREVIEWABLE_IMAGE_MIMES: ReadonlySet<string> = new Set([
  "image/png",
  "image/jpeg",
  "image/gif",
  "image/webp",
  "image/bmp",
  "image/x-icon",
  "image/avif",
]);

export const PREVIEWABLE_PDF_MIME = "application/pdf" as const;
export const SVG_MIME = "image/svg+xml" as const;

export type FilePreviewKind =
  | "image"
  | "pdf"
  | "svg"
  | "markdown"
  | "text"
  | "unsupported_binary";

export type MediaPreviewKind = "image" | "svg" | "pdf";

export interface ScopedFileContent {
  key: string;
  data: FileContentResponse;
}

export interface FileViewerState {
  targetKey: string;
  activeFile: FileContentResponse | null;
  previewKind: FilePreviewKind;
  isBinaryMedia: boolean;
  isUnsupportedBinary: boolean;
  isPreviewableText: boolean;
  showMediaPreview: boolean;
}

export function buildFileTargetKey(
  machineId: string,
  projectPath: string,
  filePath: string
): string {
  return `${machineId}\0${projectPath}\0${filePath}`;
}

export function resolveScopedFile(
  loaded: ScopedFileContent | null,
  machineId: string,
  projectPath: string,
  filePath: string
): FileContentResponse | null {
  if (!loaded || !filePath) {
    return null;
  }
  return loaded.key === buildFileTargetKey(machineId, projectPath, filePath)
    ? loaded.data
    : null;
}

export function deriveFileViewerState(params: {
  loadedFile: ScopedFileContent | null;
  machineId: string;
  projectPath: string;
  filePath: string;
  previewMode: boolean;
  suppressWhileLoading?: boolean;
}): FileViewerState {
  const {
    loadedFile,
    machineId,
    projectPath,
    filePath,
    previewMode,
    suppressWhileLoading = false,
  } = params;
  const targetKey = buildFileTargetKey(machineId, projectPath, filePath);
  const activeFile = suppressWhileLoading
    ? null
    : resolveScopedFile(loadedFile, machineId, projectPath, filePath);
  const previewKind = classifyFilePreview(activeFile, filePath);
  const isBinaryMedia = previewKind === "image" || previewKind === "pdf";
  const isUnsupportedBinary = previewKind === "unsupported_binary";
  const isPreviewableText = previewKind === "markdown" || previewKind === "svg";
  const showMediaPreview =
    activeFile !== null && (isBinaryMedia || (previewKind === "svg" && previewMode));

  return {
    targetKey,
    activeFile,
    previewKind,
    isBinaryMedia,
    isUnsupportedBinary,
    isPreviewableText,
    showMediaPreview,
  };
}

export function classifyFilePreview(
  file: FileContentResponse | null,
  filePath: string
): FilePreviewKind {
  const normalizedMime = file?.mime_type?.trim().toLowerCase() ?? "";
  const lowerPath = filePath.trim().toLowerCase();

  if (file?.encoding === "base64") {
    if (PREVIEWABLE_IMAGE_MIMES.has(normalizedMime)) {
      return "image";
    }
    if (normalizedMime === PREVIEWABLE_PDF_MIME) {
      return "pdf";
    }
    return "unsupported_binary";
  }

  if (normalizedMime === SVG_MIME || lowerPath.endsWith(".svg")) {
    return "svg";
  }
  if (lowerPath.endsWith(".md")) {
    return "markdown";
  }
  return "text";
}

export function decodeBase64ToBlob(base64: string, mimeType: string): Blob {
  const cleaned = /\s/.test(base64) ? base64.replace(/\s+/g, "") : base64;
  const binary = atob(cleaned);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) {
    bytes[i] = binary.charCodeAt(i);
  }
  return new Blob([bytes], { type: mimeType });
}

export function createMediaPreviewBlob(
  file: FileContentResponse,
  kind: MediaPreviewKind
): Blob {
  if (kind === "svg") {
    return new Blob([file.content], { type: SVG_MIME });
  }
  if (kind === "pdf") {
    return decodeBase64ToBlob(file.content, PREVIEWABLE_PDF_MIME);
  }
  const normalizedMime = file.mime_type?.trim().toLowerCase() ?? "";
  if (!PREVIEWABLE_IMAGE_MIMES.has(normalizedMime)) {
    throw new Error(`Unsupported image MIME type: ${normalizedMime || "unknown"}`);
  }
  return decodeBase64ToBlob(file.content, normalizedMime);
}

export function formatFileSize(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) {
    return "0 B";
  }
  if (bytes < 1024) {
    return `${Math.round(bytes)} B`;
  }
  const kb = bytes / 1024;
  if (kb < 1024) {
    return `${kb.toFixed(1)} KB`;
  }
  const mb = kb / 1024;
  if (mb < 1024) {
    return `${mb.toFixed(1)} MB`;
  }
  const gb = mb / 1024;
  return `${gb.toFixed(1)} GB`;
}

export function getFileBasename(filePath: string): string {
  const normalized = filePath.replace(/\\/g, "/");
  const segments = normalized.split("/").filter(Boolean);
  return segments.length > 0 ? segments[segments.length - 1] : "download";
}

export function triggerBlobDownload(blobUrl: string, filePath: string): void {
  if (typeof document === "undefined") return;
  const anchor = document.createElement("a");
  anchor.href = blobUrl;
  anchor.download = getFileBasename(filePath);
  anchor.rel = "noopener noreferrer";
  anchor.style.display = "none";
  document.body.appendChild(anchor);
  try {
    anchor.click();
  } finally {
    anchor.remove();
  }
}
