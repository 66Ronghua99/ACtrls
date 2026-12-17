import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import type { FileContentResponse } from "@hydra/protocol";
import {
  PREVIEWABLE_IMAGE_MIMES,
  PREVIEWABLE_PDF_MIME,
  SVG_MIME,
  buildFileTargetKey,
  classifyFilePreview,
  decodeBase64ToBlob,
  deriveFileViewerState,
  formatFileSize,
  getFileBasename,
  resolveScopedFile,
} from "../utils/mediaPreview.js";
import {
  MediaFilePreview,
  MediaFilePreviewView,
  bindMediaPreviewObjectUrl,
} from "./MediaFilePreview.js";

const SAMPLE_PNG_BASE64 = "iVBORw0KGgo="; // PNG 8-byte magic header: 89 50 4E 47 0D 0A 1A 0A
const SAMPLE_PDF_BASE64 = "JVBERi0xLjcK"; // "%PDF-1.7\n"

function makeFile(overrides: Partial<FileContentResponse>): FileContentResponse {
  return {
    path: "assets/sample.png",
    content: SAMPLE_PNG_BASE64,
    encoding: "base64",
    mime_type: "image/png",
    truncated: false,
    size: 2048,
    ...overrides,
  };
}

describe("mediaPreview utilities", () => {
  it("classifies allowlisted base64 images, PDFs, UTF-8 SVGs, Markdown, text, and rejects unrecognized base64 MIMEs", () => {
    for (const mime of PREVIEWABLE_IMAGE_MIMES) {
      expect(
        classifyFilePreview(
          makeFile({ encoding: "base64", mime_type: mime }),
          "assets/image.bin"
        )
      ).toBe("image");
    }

    // Case-insensitive and whitespace-trimmed MIME handling
    expect(
      classifyFilePreview(
        makeFile({ encoding: "base64", mime_type: "  IMAGE/WEBP " }),
        "assets/photo.webp"
      )
    ).toBe("image");

    expect(
      classifyFilePreview(
        makeFile({
          path: "docs/spec.pdf",
          content: SAMPLE_PDF_BASE64,
          encoding: "base64",
          mime_type: PREVIEWABLE_PDF_MIME,
        }),
        "docs/spec.pdf"
      )
    ).toBe("pdf");

    // Unrecognized or unsafe base64 MIME types must be rejected safely
    expect(
      classifyFilePreview(
        makeFile({ encoding: "base64", mime_type: "application/octet-stream" }),
        "bin/app"
      )
    ).toBe("unsupported_binary");
    expect(
      classifyFilePreview(
        makeFile({ encoding: "base64", mime_type: "text/html" }),
        "index.html"
      )
    ).toBe("unsupported_binary");
    expect(
      classifyFilePreview(
        makeFile({ encoding: "base64", mime_type: SVG_MIME }),
        "icon.svg"
      )
    ).toBe("unsupported_binary");
    expect(
      classifyFilePreview(
        makeFile({ encoding: "base64", mime_type: undefined }),
        "unknown.bin"
      )
    ).toBe("unsupported_binary");

    // UTF-8 SVG (by MIME or extension)
    expect(
      classifyFilePreview(
        makeFile({
          path: "icons/logo.svg",
          content: "<svg></svg>",
          encoding: "utf-8",
          mime_type: SVG_MIME,
        }),
        "icons/logo.svg"
      )
    ).toBe("svg");
    expect(
      classifyFilePreview(
        makeFile({
          path: "icons/logo.SVG",
          content: "<svg></svg>",
          encoding: undefined,
          mime_type: undefined,
        }),
        "icons/logo.SVG"
      )
    ).toBe("svg");

    // Markdown and plain text
    expect(
      classifyFilePreview(
        makeFile({
          path: "README.md",
          content: "# Hello",
          encoding: "utf-8",
          mime_type: "text/markdown",
        }),
        "README.md"
      )
    ).toBe("markdown");
    expect(
      classifyFilePreview(
        makeFile({
          path: "src/main.ts",
          content: "export const x = 1;",
          encoding: "utf-8",
          mime_type: "text/plain",
        }),
        "src/main.ts"
      )
    ).toBe("text");

    // Null file fallback
    expect(classifyFilePreview(null, "docs/guide.md")).toBe("markdown");
    expect(classifyFilePreview(null, "assets/icon.svg")).toBe("svg");
    expect(classifyFilePreview(null, "src/app.go")).toBe("text");
  });

  it("decodes base64 to Blob accurately and preserves MIME type", async () => {
    const blob = decodeBase64ToBlob(` ${SAMPLE_PNG_BASE64}\n`, "image/png");
    expect(blob.type).toBe("image/png");
    expect(blob.size).toBe(8);
    const bytes = new Uint8Array(await blob.arrayBuffer());
    expect(Array.from(bytes)).toEqual([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);

    expect(() => decodeBase64ToBlob("!!!not-valid-base64!!!", "image/png")).toThrow();
  });

  it("formats file sizes and extracts file basenames cleanly", () => {
    expect(formatFileSize(-10)).toBe("0 B");
    expect(formatFileSize(Number.NaN)).toBe("0 B");
    expect(formatFileSize(0)).toBe("0 B");
    expect(formatFileSize(512)).toBe("512 B");
    expect(formatFileSize(1024)).toBe("1.0 KB");
    expect(formatFileSize(12698)).toBe("12.4 KB");
    expect(formatFileSize(2_202_010)).toBe("2.1 MB");
    expect(formatFileSize(1_610_612_736)).toBe("1.5 GB");

    expect(getFileBasename("docs/diagrams/arch.png")).toBe("arch.png");
    expect(getFileBasename("assets\\icons\\logo.svg")).toBe("logo.svg");
    expect(getFileBasename("")).toBe("download");
  });
});

describe("MediaFilePreview object URL lifecycle", () => {
  it("creates and revokes Object URLs cleanly for images, SVGs, and PDFs", async () => {
    const createdBlobs: Blob[] = [];
    const createObjectURL = vi.fn((blob: Blob | MediaSource) => {
      createdBlobs.push(blob as Blob);
      return `blob:https://hydra.local/${createdBlobs.length}`;
    });
    const revokeObjectURL = vi.fn();
    const urlApi = { createObjectURL, revokeObjectURL };

    const onUrl = vi.fn();
    const onError = vi.fn();

    // Image
    const cleanupImg = bindMediaPreviewObjectUrl(
      makeFile({ encoding: "base64", mime_type: "image/png", content: SAMPLE_PNG_BASE64 }),
      "image",
      { onUrl, onError },
      urlApi
    );
    expect(createObjectURL).toHaveBeenCalledTimes(1);
    expect(createdBlobs[0].type).toBe("image/png");
    expect(onUrl).toHaveBeenLastCalledWith("blob:https://hydra.local/1");
    expect(onError).not.toHaveBeenCalled();

    cleanupImg();
    // Idempotent cleanup: revoking twice only revokes once
    cleanupImg();
    expect(revokeObjectURL).toHaveBeenCalledTimes(1);
    expect(revokeObjectURL).toHaveBeenCalledWith("blob:https://hydra.local/1");

    // SVG (UTF-8 blob with image/svg+xml)
    const svgContent = '<svg xmlns="http://www.w3.org/2000/svg"><circle r="10"/></svg>';
    const cleanupSvg = bindMediaPreviewObjectUrl(
      makeFile({
        path: "icon.svg",
        content: svgContent,
        encoding: "utf-8",
        mime_type: SVG_MIME,
      }),
      "svg",
      { onUrl, onError },
      urlApi
    );
    expect(createdBlobs[1].type).toBe(SVG_MIME);
    expect(await createdBlobs[1].text()).toBe(svgContent);
    cleanupSvg();
    expect(revokeObjectURL).toHaveBeenCalledWith("blob:https://hydra.local/2");

    // PDF
    const cleanupPdf = bindMediaPreviewObjectUrl(
      makeFile({
        path: "spec.pdf",
        content: SAMPLE_PDF_BASE64,
        encoding: "base64",
        mime_type: PREVIEWABLE_PDF_MIME,
      }),
      "pdf",
      { onUrl, onError },
      urlApi
    );
    expect(createdBlobs[2].type).toBe(PREVIEWABLE_PDF_MIME);
    expect(await createdBlobs[2].text()).toBe("%PDF-1.7\n");
    cleanupPdf();
    expect(revokeObjectURL).toHaveBeenCalledWith("blob:https://hydra.local/3");
  });

  it("reports decode errors without leaking Object URLs", () => {
    const createObjectURL = vi.fn(() => "blob:should-not-happen");
    const revokeObjectURL = vi.fn();
    const onUrl = vi.fn();
    const onError = vi.fn();

    const cleanup = bindMediaPreviewObjectUrl(
      makeFile({ content: "!!!bad-base64!!!", encoding: "base64", mime_type: "image/png" }),
      "image",
      { onUrl, onError },
      { createObjectURL, revokeObjectURL }
    );

    expect(onError).toHaveBeenCalledTimes(1);
    expect(onUrl).not.toHaveBeenCalled();
    expect(createObjectURL).not.toHaveBeenCalled();
    cleanup();
    expect(revokeObjectURL).not.toHaveBeenCalled();
  });
});

describe("MediaFilePreview rendering", () => {
  const noop = () => {};

  it("renders allowlisted images via <img> with Fit/100% zoom, natural dimensions, file size, and Download", () => {
    const html = renderToStaticMarkup(
      React.createElement(MediaFilePreviewView, {
        file: makeFile({ path: "assets/diagram.png", size: 12698 }),
        filePath: "assets/diagram.png",
        kind: "image",
        blobUrl: "blob:https://hydra.local/img-1",
        decodeErr: "",
        imgLoadErr: false,
        zoomMode: "fit",
        naturalSize: { width: 1280, height: 720 },
        onZoomChange: noop,
        onImageLoad: noop,
        onImageError: noop,
        onDownload: noop,
        onOpenNewTab: noop,
      })
    );

    expect(html).toContain('<img src="blob:https://hydra.local/img-1" alt="diagram.png"');
    expect(html).toContain("object-contain");
    expect(html).toContain("1280 × 720");
    expect(html).toContain("12.4 KB");
    expect(html).toContain("Fit");
    expect(html).toContain("100%");
    expect(html).toContain("Download");

    const actualHtml = renderToStaticMarkup(
      React.createElement(MediaFilePreviewView, {
        file: makeFile({ path: "assets/diagram.png", size: 12698 }),
        filePath: "assets/diagram.png",
        kind: "image",
        blobUrl: "blob:https://hydra.local/img-1",
        decodeErr: "",
        imgLoadErr: false,
        zoomMode: "actual",
        naturalSize: { width: 1280, height: 720 },
        onZoomChange: noop,
        onImageLoad: noop,
        onImageError: noop,
        onDownload: noop,
        onOpenNewTab: noop,
      })
    );
    expect(actualHtml).toContain("max-w-none");
  });

  it("renders SVG strictly via <img> and never injects raw SVG markup or scripts", () => {
    const maliciousSvg =
      '<svg id="untrusted-inline-svg" xmlns="http://www.w3.org/2000/svg"><script>alert("xss")</script></svg>';
    const svgFile = makeFile({
      path: "icons/untrusted.svg",
      content: maliciousSvg,
      encoding: "utf-8",
      mime_type: SVG_MIME,
      size: maliciousSvg.length,
    });

    const html = renderToStaticMarkup(
      React.createElement(MediaFilePreviewView, {
        file: svgFile,
        filePath: "icons/untrusted.svg",
        kind: "svg",
        blobUrl: "blob:https://hydra.local/svg-1",
        decodeErr: "",
        imgLoadErr: false,
        zoomMode: "fit",
        naturalSize: null,
        onZoomChange: noop,
        onImageLoad: noop,
        onImageError: noop,
        onDownload: noop,
        onOpenNewTab: noop,
      })
    );

    expect(html).toContain('<img src="blob:https://hydra.local/svg-1" alt="untrusted.svg"');
    expect(html).not.toContain("untrusted-inline-svg");
    expect(html).not.toContain("<script");
    expect(html).not.toContain('alert("xss")');

    // Stateful wrapper also never leaks raw SVG markup on initial render
    const ssrWrapperHtml = renderToStaticMarkup(
      React.createElement(MediaFilePreview, {
        file: svgFile,
        filePath: "icons/untrusted.svg",
        kind: "svg",
      })
    );
    expect(ssrWrapperHtml).not.toContain("untrusted-inline-svg");
    expect(ssrWrapperHtml).not.toContain("<script");
  });

  it("renders PDF via native <iframe> with Open in New Tab and Download controls", () => {
    const pdfFile = makeFile({
      path: "docs/architecture.pdf",
      content: SAMPLE_PDF_BASE64,
      encoding: "base64",
      mime_type: PREVIEWABLE_PDF_MIME,
      size: 2_202_010,
    });

    const html = renderToStaticMarkup(
      React.createElement(MediaFilePreviewView, {
        file: pdfFile,
        filePath: "docs/architecture.pdf",
        kind: "pdf",
        blobUrl: "blob:https://hydra.local/pdf-1",
        decodeErr: "",
        imgLoadErr: false,
        zoomMode: "fit",
        naturalSize: null,
        onZoomChange: noop,
        onImageLoad: noop,
        onImageError: noop,
        onDownload: noop,
        onOpenNewTab: noop,
      })
    );

    expect(html).toContain(
      '<iframe src="blob:https://hydra.local/pdf-1" title="docs/architecture.pdf"'
    );
    expect(html).toContain("Open in New Tab");
    expect(html).toContain("Download");
    expect(html).toContain("2.1 MB");
  });

  it("renders accessible error fallbacks on decode or image load failure", () => {
    const decodeErrHtml = renderToStaticMarkup(
      React.createElement(MediaFilePreviewView, {
        file: makeFile({ path: "assets/broken.png" }),
        filePath: "assets/broken.png",
        kind: "image",
        blobUrl: null,
        decodeErr: "Invalid base64 payload",
        imgLoadErr: false,
        zoomMode: "fit",
        naturalSize: null,
        onZoomChange: noop,
        onImageLoad: noop,
        onImageError: noop,
        onDownload: noop,
        onOpenNewTab: noop,
      })
    );
    expect(decodeErrHtml).toContain('role="alert"');
    expect(decodeErrHtml).toContain("Invalid base64 payload");

    const imgErrHtml = renderToStaticMarkup(
      React.createElement(MediaFilePreviewView, {
        file: makeFile({ path: "assets/corrupt.png" }),
        filePath: "assets/corrupt.png",
        kind: "image",
        blobUrl: "blob:https://hydra.local/bad-img",
        decodeErr: "",
        imgLoadErr: true,
        zoomMode: "fit",
        naturalSize: null,
        onZoomChange: noop,
        onImageLoad: noop,
        onImageError: noop,
        onDownload: noop,
        onOpenNewTab: noop,
      })
    );
    expect(imgErrHtml).toContain('role="alert"');
    expect(imgErrHtml).toContain("Failed to render image preview for corrupt.png");
    expect(imgErrHtml).toContain("Download");
  });
});

describe("File viewer stale-file target-key scoping", () => {
  const machineId = "machine-1";
  const projectPath = "/workspace/hydra";

  it("synchronously clears stale text/Markdown payloads when switching to an SVG file", () => {
    const markdownFile = makeFile({
      path: "README.md",
      content: "# Project Overview\nNot an SVG",
      encoding: "utf-8",
      mime_type: "text/markdown",
      size: 29,
    });
    const loadedFile = {
      key: buildFileTargetKey(machineId, projectPath, "README.md"),
      data: markdownFile,
    };

    const switched = deriveFileViewerState({
      loadedFile,
      machineId,
      projectPath,
      filePath: "icons/logo.svg",
      previewMode: true,
    });

    expect(switched.activeFile).toBeNull();
    expect(switched.previewKind).toBe("svg");
    expect(switched.showMediaPreview).toBe(false);
    expect(switched.isBinaryMedia).toBe(false);
  });

  it("synchronously clears stale binary image or PDF payloads when switching to another file", () => {
    const pngFile = makeFile({
      path: "assets/diagram.png",
      content: SAMPLE_PNG_BASE64,
      encoding: "base64",
      mime_type: "image/png",
      size: 1024 * 1024,
    });
    const loadedPng = {
      key: buildFileTargetKey(machineId, projectPath, "assets/diagram.png"),
      data: pngFile,
    };

    const switchedFromPng = deriveFileViewerState({
      loadedFile: loadedPng,
      machineId,
      projectPath,
      filePath: "src/main.ts",
      previewMode: true,
    });

    expect(switchedFromPng.activeFile).toBeNull();
    expect(switchedFromPng.previewKind).toBe("text");
    expect(switchedFromPng.isBinaryMedia).toBe(false);
    expect(switchedFromPng.isUnsupportedBinary).toBe(false);
    expect(switchedFromPng.showMediaPreview).toBe(false);

    const pdfFile = makeFile({
      path: "docs/spec.pdf",
      content: SAMPLE_PDF_BASE64,
      encoding: "base64",
      mime_type: PREVIEWABLE_PDF_MIME,
      size: 2_000_000,
    });
    const loadedPdf = {
      key: buildFileTargetKey(machineId, projectPath, "docs/spec.pdf"),
      data: pdfFile,
    };

    const switchedFromPdf = deriveFileViewerState({
      loadedFile: loadedPdf,
      machineId,
      projectPath,
      filePath: "assets/other.png",
      previewMode: true,
    });

    expect(switchedFromPdf.activeFile).toBeNull();
    expect(switchedFromPdf.isBinaryMedia).toBe(false);
    expect(switchedFromPdf.showMediaPreview).toBe(false);
  });

  it("invalidates scoped file state when machineId, projectPath, or selectedPath changes", () => {
    const pngFile = makeFile({ path: "assets/logo.png" });
    const loadedFile = {
      key: buildFileTargetKey("machine-a", "/repo-a", "assets/logo.png"),
      data: pngFile,
    };

    expect(resolveScopedFile(loadedFile, "machine-b", "/repo-a", "assets/logo.png")).toBeNull();
    expect(resolveScopedFile(loadedFile, "machine-a", "/repo-b", "assets/logo.png")).toBeNull();
    expect(resolveScopedFile(loadedFile, "machine-a", "/repo-a", "")).toBeNull();
    expect(resolveScopedFile(loadedFile, "machine-a", "/repo-a", "assets/logo.png")).toBe(pngFile);
  });

  it("preserves activeFile during same-target manual Reload and suppresses modal controls while loading", () => {
    const pngFile = makeFile({ path: "assets/diagram.png" });
    const loadedFile = {
      key: buildFileTargetKey(machineId, projectPath, "assets/diagram.png"),
      data: pngFile,
    };

    // FileViewerContent manual reload keeps displaying the same target smoothly
    const sameTargetReload = deriveFileViewerState({
      loadedFile,
      machineId,
      projectPath,
      filePath: "assets/diagram.png",
      previewMode: true,
    });
    expect(sameTargetReload.activeFile).toBe(pngFile);
    expect(sameTargetReload.isBinaryMedia).toBe(true);
    expect(sameTargetReload.showMediaPreview).toBe(true);

    // FileViewerModal suppresses header controls and preview whenever loadingFile is true
    const modalLoading = deriveFileViewerState({
      loadedFile,
      machineId,
      projectPath,
      filePath: "assets/diagram.png",
      previewMode: true,
      suppressWhileLoading: true,
    });
    expect(modalLoading.activeFile).toBeNull();
    expect(modalLoading.isBinaryMedia).toBe(false);
    expect(modalLoading.showMediaPreview).toBe(false);
  });
});
