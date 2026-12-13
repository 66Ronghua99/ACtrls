import { describe, expect, it } from "vitest";
import {
  arrayBufferToBase64,
  fileDraftKey,
  formatAttachmentBytes,
  isAllowedImageMime,
  toProtocolAttachments,
} from "./imageAttachment.js";

describe("imageAttachment utilities", () => {
  it("validates allowed image MIME types", () => {
    expect(isAllowedImageMime("image/png")).toBe(true);
    expect(isAllowedImageMime("IMAGE/JPEG")).toBe(true);
    expect(isAllowedImageMime("image/webp")).toBe(true);
    expect(isAllowedImageMime("image/gif")).toBe(true);
    expect(isAllowedImageMime("image/svg+xml")).toBe(false);
    expect(isAllowedImageMime("application/pdf")).toBe(false);
  });

  it("encodes ArrayBuffer to standard base64", () => {
    const bytes = new Uint8Array([0x89, 0x50, 0x4e, 0x47]).buffer;
    expect(arrayBufferToBase64(bytes)).toBe("iVBORw==");
  });

  it("builds stable file draft keys and protocol attachments", () => {
    expect(fileDraftKey("src/a.ts")).toBe("src/a.ts");
    expect(fileDraftKey("src/a.ts", 10)).toBe("src/a.ts#L10");
    expect(fileDraftKey("src/a.ts", 10, 25)).toBe("src/a.ts#L10-L25");
    expect(formatAttachmentBytes(512)).toBe("512 B");
    expect(formatAttachmentBytes(4096)).toBe("4 KB");
    expect(formatAttachmentBytes(1.5 * 1024 * 1024)).toBe("1.5 MB");

    const out = toProtocolAttachments(
      [
        {
          id: "i1",
          name: "shot.png",
          mimeType: "image/png",
          dataBase64: "iVBORw==",
          sizeBytes: 4,
          previewUrl: "blob:test",
        },
      ],
      [
        { id: "f1", path: "src/app.ts", startLine: 10, endLine: 20 },
        { id: "f2", path: "README.md" },
      ]
    );
    expect(out).toEqual([
      { type: "image", mime_type: "image/png", data_base64: "iVBORw==", name: "shot.png" },
      { type: "project_file", path: "src/app.ts", start_line: 10, end_line: 20 },
      { type: "project_file", path: "README.md" },
    ]);
  });
});
