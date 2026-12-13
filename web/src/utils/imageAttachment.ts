import type {
  PromptAttachment,
  PromptImageAttachment,
  PromptProjectFileAttachment,
} from "@actrls/protocol";

export const ALLOWED_IMAGE_MIMES = [
  "image/png",
  "image/jpeg",
  "image/webp",
  "image/gif",
] as const;

export type AllowedImageMime = (typeof ALLOWED_IMAGE_MIMES)[number];

export const MAX_PROMPT_IMAGES = 4;
export const MAX_SINGLE_IMAGE_BYTES = 2 * 1024 * 1024;
export const MAX_TOTAL_IMAGE_BYTES = 6 * 1024 * 1024;
export const MAX_PROMPT_FILES = 10;

const IMAGE_COMPRESS_THRESHOLD_BYTES = Math.floor(1.5 * 1024 * 1024);
const IMAGE_MAX_EDGE_PX = 2048;

export interface ComposerImageDraft {
  id: string;
  name: string;
  mimeType: AllowedImageMime;
  dataBase64: string;
  sizeBytes: number;
  previewUrl: string;
}

export interface ComposerFileDraft {
  id: string;
  path: string;
  startLine?: number;
  endLine?: number;
}

export function isAllowedImageMime(mime: string): mime is AllowedImageMime {
  const norm = mime.trim().toLowerCase();
  return (ALLOWED_IMAGE_MIMES as readonly string[]).includes(norm);
}

export function formatAttachmentBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${Math.round(bytes / 1024)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

export function fileDraftKey(path: string, startLine?: number, endLine?: number): string {
  const clean = path.trim();
  if (startLine && startLine > 0) {
    return endLine && endLine > startLine
      ? `${clean}#L${startLine}-L${endLine}`
      : `${clean}#L${startLine}`;
  }
  return clean;
}

export function arrayBufferToBase64(buf: ArrayBuffer): string {
  const bytes = new Uint8Array(buf);
  const chunkSize = 0x8000;
  let binary = "";
  for (let i = 0; i < bytes.length; i += chunkSize) {
    const sub = bytes.subarray(i, Math.min(i + chunkSize, bytes.length));
    binary += String.fromCharCode(...sub);
  }
  return btoa(binary);
}

export function revokeImageDraft(draft: ComposerImageDraft): void {
  if (draft.previewUrl && typeof URL !== "undefined" && typeof URL.revokeObjectURL === "function") {
    URL.revokeObjectURL(draft.previewUrl);
  }
}

export function revokeImageDrafts(drafts: ComposerImageDraft[]): void {
  for (const d of drafts) {
    revokeImageDraft(d);
  }
}

export function toProtocolAttachments(
  images: ComposerImageDraft[],
  files: ComposerFileDraft[]
): PromptAttachment[] {
  const out: PromptAttachment[] = [];
  for (const img of images) {
    const item: PromptImageAttachment = {
      type: "image",
      mime_type: img.mimeType,
      data_base64: img.dataBase64,
      ...(img.name ? { name: img.name } : {}),
    };
    out.push(item);
  }
  for (const f of files) {
    const item: PromptProjectFileAttachment = {
      type: "project_file",
      path: f.path,
      ...(f.startLine && f.startLine > 0 ? { start_line: f.startLine } : {}),
      ...(f.startLine && f.endLine && f.endLine >= f.startLine ? { end_line: f.endLine } : {}),
    };
    out.push(item);
  }
  return out;
}

async function loadImageElement(blob: Blob): Promise<HTMLImageElement> {
  const url = URL.createObjectURL(blob);
  try {
    return await new Promise<HTMLImageElement>((resolve, reject) => {
      const img = new Image();
      img.onload = () => resolve(img);
      img.onerror = () => reject(new Error("Failed to decode image"));
      img.src = url;
    });
  } finally {
    URL.revokeObjectURL(url);
  }
}

async function canvasToBlob(
  canvas: HTMLCanvasElement,
  mimeType: AllowedImageMime,
  quality?: number
): Promise<Blob | null> {
  return new Promise((resolve) => {
    canvas.toBlob((blob) => resolve(blob), mimeType, quality);
  });
}

async function maybeCompressImage(
  file: File,
  originalMime: AllowedImageMime
): Promise<{ blob: Blob; mimeType: AllowedImageMime }> {
  // Preserve animated/small GIFs as-is when within the 2 MiB hard cap.
  if (originalMime === "image/gif") {
    if (file.size <= MAX_SINGLE_IMAGE_BYTES) {
      return { blob: file, mimeType: "image/gif" };
    }
    throw new Error(`GIF "${file.name || "image"}" exceeds the 2 MB single-image limit.`);
  }

  if (typeof document === "undefined") {
    if (file.size > MAX_SINGLE_IMAGE_BYTES) {
      throw new Error(`Image "${file.name || "image"}" exceeds the 2 MB single-image limit.`);
    }
    return { blob: file, mimeType: originalMime };
  }

  const img = await loadImageElement(file);
  const maxDim = Math.max(img.naturalWidth, img.naturalHeight);
  const needsResize = maxDim > IMAGE_MAX_EDGE_PX;
  const needsCompress = file.size > IMAGE_COMPRESS_THRESHOLD_BYTES;

  if (!needsResize && !needsCompress && file.size <= MAX_SINGLE_IMAGE_BYTES) {
    return { blob: file, mimeType: originalMime };
  }

  const scale = needsResize ? IMAGE_MAX_EDGE_PX / maxDim : 1;
  const targetW = Math.max(1, Math.round(img.naturalWidth * scale));
  const targetH = Math.max(1, Math.round(img.naturalHeight * scale));

  const canvas = document.createElement("canvas");
  canvas.width = targetW;
  canvas.height = targetH;
  const ctx = canvas.getContext("2d");
  if (!ctx) {
    if (file.size <= MAX_SINGLE_IMAGE_BYTES) {
      return { blob: file, mimeType: originalMime };
    }
    throw new Error("Canvas 2D context unavailable for image compression.");
  }
  ctx.drawImage(img, 0, 0, targetW, targetH);

  // Try WebP first (good compression + preserves alpha), then JPEG as fallback.
  const targetMimes: AllowedImageMime[] =
    originalMime === "image/jpeg" ? ["image/jpeg", "image/webp"] : ["image/webp", "image/jpeg"];
  const qualities = [0.85, 0.72, 0.6];

  let smallest: { blob: Blob; mimeType: AllowedImageMime } | null = null;
  for (const candidateMime of targetMimes) {
    for (const q of qualities) {
      const encoded = await canvasToBlob(canvas, candidateMime, q);
      if (!encoded) continue;
      // Verify browser actually encoded the requested MIME (some browsers fall back to PNG for WebP).
      const actualMime = isAllowedImageMime(encoded.type) ? encoded.type : candidateMime;
      if (!smallest || encoded.size < smallest.blob.size) {
        smallest = { blob: encoded, mimeType: actualMime };
      }
      if (encoded.size <= MAX_SINGLE_IMAGE_BYTES) {
        return { blob: encoded, mimeType: actualMime };
      }
    }
  }

  if (smallest && smallest.blob.size <= MAX_SINGLE_IMAGE_BYTES) {
    return smallest;
  }
  throw new Error(
    `Image "${file.name || "image"}" is still over 2 MB after compression. Try a smaller image.`
  );
}

/**
 * Validates and optionally downscales/compresses an image File for inline base64 transmission.
 */
export async function processImageFile(file: File): Promise<ComposerImageDraft> {
  const rawMime = (file.type || "").trim().toLowerCase();
  if (!isAllowedImageMime(rawMime)) {
    throw new Error(
      `Unsupported image format "${file.type || file.name}". Allowed: PNG, JPEG, WebP, GIF.`
    );
  }
  if (file.size === 0) {
    throw new Error(`Image "${file.name || "image"}" is empty.`);
  }

  const { blob, mimeType } = await maybeCompressImage(file, rawMime);
  if (blob.size > MAX_SINGLE_IMAGE_BYTES) {
    throw new Error(`Image "${file.name || "image"}" exceeds the 2 MB limit.`);
  }
  const buf = await blob.arrayBuffer();
  const dataBase64 = arrayBufferToBase64(buf);
  const previewUrl =
    typeof URL !== "undefined" && typeof URL.createObjectURL === "function"
      ? URL.createObjectURL(blob)
      : "";
  const id =
    typeof crypto !== "undefined" && typeof crypto.randomUUID === "function"
      ? crypto.randomUUID()
      : `img-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`;

  return {
    id,
    name: file.name || `image.${mimeType.split("/")[1] || "png"}`,
    mimeType,
    dataBase64,
    sizeBytes: blob.size,
    previewUrl,
  };
}
