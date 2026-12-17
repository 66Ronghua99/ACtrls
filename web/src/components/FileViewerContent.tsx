import React, { useCallback, useEffect, useRef, useState } from "react";
import { Check, Code2, Copy, Eye, Plus, RefreshCw } from "lucide-react";
import type {
  HydraClient,
  FileContentResponse,
  ParsedFileLink,
} from "@hydra/protocol";
import { MarkdownContent } from "./MarkdownContent.js";
import { MediaFilePreview } from "./MediaFilePreview.js";
import { classifyFilePreview, formatFileSize } from "../utils/mediaPreview.js";

interface Props {
  client: HydraClient;
  machineId: string;
  projectPath: string;
  filePath: string;
  highlightStart?: number;
  highlightEnd?: number;
  onOpenFileLink: (link: ParsedFileLink) => void;
  onAttachToChat?: (filePath: string, startLine?: number, endLine?: number) => void;
}

export function FileViewerContent({
  client,
  machineId,
  projectPath,
  filePath,
  highlightStart,
  highlightEnd,
  onOpenFileLink,
  onAttachToChat,
}: Props) {
  const [file, setFile] = useState<FileContentResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [err, setErr] = useState("");
  const [previewMode, setPreviewMode] = useState(highlightStart === undefined);
  const [copied, setCopied] = useState(false);
  const [attached, setAttached] = useState(false);

  const lineRef = useRef<HTMLDivElement | null>(null);
  const reqSeqRef = useRef(0);
  const attachedTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(() => {
    return () => {
      if (attachedTimerRef.current !== null) {
        clearTimeout(attachedTimerRef.current);
      }
    };
  }, []);

  const previewKind = classifyFilePreview(file, filePath);
  const isBinaryMedia = previewKind === "image" || previewKind === "pdf";
  const isUnsupportedBinary = previewKind === "unsupported_binary";
  const isPreviewableText = previewKind === "markdown" || previewKind === "svg";
  const showMediaPreview =
    file !== null && (isBinaryMedia || (previewKind === "svg" && previewMode));

  const loadFile = useCallback(async () => {
    const reqId = ++reqSeqRef.current;
    setLoading(true);
    setErr("");
    try {
      const resp = await client.rpc<FileContentResponse>(machineId, "file_read", {
        project_path: projectPath,
        path: filePath,
      });
      if (reqId !== reqSeqRef.current) return;
      if (resp.error) {
        setFile(null);
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else if (resp.payload) {
        setFile(resp.payload);
      }
    } catch (e) {
      if (reqId !== reqSeqRef.current) return;
      setFile(null);
      setErr(e instanceof Error ? e.message : "Failed to read file");
    } finally {
      if (reqId === reqSeqRef.current) {
        setLoading(false);
      }
    }
  }, [client, machineId, projectPath, filePath]);

  useEffect(() => {
    setPreviewMode(highlightStart === undefined);
  }, [filePath, highlightStart]);

  useEffect(() => {
    void loadFile();
  }, [loadFile]);

  useEffect(() => {
    if (
      lineRef.current &&
      (!isPreviewableText || !previewMode) &&
      !isBinaryMedia &&
      !isUnsupportedBinary
    ) {
      lineRef.current.scrollIntoView({ block: "center" });
    }
  }, [file, highlightStart, isPreviewableText, previewMode, isBinaryMedia, isUnsupportedBinary]);

  const copyContent = async () => {
    if (!file || isBinaryMedia || isUnsupportedBinary) return;
    try {
      await navigator.clipboard.writeText(file.content);
      setCopied(true);
      setTimeout(() => setCopied(false), 1500);
    } catch {
      // ignore clipboard errors
    }
  };

  const lines = file && !isBinaryMedia && !isUnsupportedBinary ? file.content.split("\n") : [];

  return (
    <div className="flex flex-col h-full bg-canvas">
      {/* Compact Read-Only File Sub-Header */}
      <div className="h-9 shrink-0 flex items-center justify-between gap-2 border-b border-line-subtle bg-surface-subtle px-3 text-[11px]">
        <div className="flex items-center gap-2 min-w-0">
          <span className="font-mono text-fg truncate" title={filePath}>
            {filePath}
          </span>
          {file && (
            <span className="text-fg-muted tabular-nums shrink-0">
              {isBinaryMedia || isUnsupportedBinary
                ? `${file.mime_type || "application/octet-stream"} · ${formatFileSize(file.size)} · Read-only`
                : `${lines.length} lines · Read-only`}
            </span>
          )}
        </div>
        <div className="flex items-center gap-1 shrink-0">
          {isPreviewableText && file && (
            <button
              type="button"
              onClick={() => setPreviewMode((p) => !p)}
              title={
                previewMode
                  ? `View raw ${previewKind === "svg" ? "SVG" : "Markdown"} source`
                  : `Preview rendered ${previewKind === "svg" ? "SVG" : "Markdown"}`
              }
              className="h-6 inline-flex items-center gap-1 rounded-md border border-line bg-surface hover:bg-hover px-2 text-[11px] text-fg-secondary hover:text-fg transition"
            >
              {previewMode ? <Code2 className="h-3 w-3" /> : <Eye className="h-3 w-3" />}
              <span>{previewMode ? "Raw" : "Preview"}</span>
            </button>
          )}
          {file && onAttachToChat && !isBinaryMedia && !isUnsupportedBinary && (
            <button
              type="button"
              onClick={() => {
                onAttachToChat(filePath, highlightStart, highlightEnd);
                setAttached(true);
                if (attachedTimerRef.current !== null) {
                  clearTimeout(attachedTimerRef.current);
                }
                attachedTimerRef.current = setTimeout(() => {
                  attachedTimerRef.current = null;
                  setAttached(false);
                }, 1500);
              }}
              title={
                highlightStart
                  ? `Attach ${filePath}:L${highlightStart}${highlightEnd && highlightEnd > highlightStart ? `-L${highlightEnd}` : ""} to chat`
                  : `Attach ${filePath} to chat context`
              }
              className="h-6 inline-flex items-center gap-1 rounded-md border border-accent-line bg-accent-subtle hover:bg-surface px-2 text-[11px] text-accent-text transition"
            >
              {attached ? <Check className="h-3 w-3 text-success" /> : <Plus className="h-3 w-3" />}
              <span>{attached ? "Added" : "Attach"}</span>
            </button>
          )}
          {file && !isBinaryMedia && !isUnsupportedBinary && (
            <button
              type="button"
              onClick={() => void copyContent()}
              title="Copy file content"
              className="h-6 inline-flex items-center gap-1 rounded-md border border-line bg-surface hover:bg-hover px-2 text-[11px] text-fg-secondary hover:text-fg transition"
            >
              {copied ? <Check className="h-3 w-3 text-success" /> : <Copy className="h-3 w-3" />}
              <span>{copied ? "Copied" : "Copy"}</span>
            </button>
          )}
          <button
            type="button"
            disabled={loading}
            onClick={() => void loadFile()}
            title="Reload file"
            aria-label="Reload file"
            className="h-6 w-6 inline-flex items-center justify-center rounded-md border border-line bg-surface hover:bg-hover text-fg-muted hover:text-fg disabled:opacity-40 transition"
          >
            <RefreshCw className={`h-3 w-3 ${loading ? "animate-spin" : ""}`} />
          </button>
        </div>
      </div>

      {/* Scrollable File Body */}
      <div
        className={`flex-1 min-h-0 ${
          showMediaPreview ? "flex flex-col overflow-hidden" : "overflow-auto"
        }`}
      >
        {err && (
          <div className="p-4">
            <div
              role="alert"
              className="rounded-lg border border-warning-line bg-warning-subtle p-3 text-xs text-warning font-mono"
            >
              {err}
            </div>
          </div>
        )}
        {loading && !file && !err && (
          <p className="p-5 text-xs text-fg-muted">Loading {filePath}...</p>
        )}
        {file && (
          <>
            {file.truncated && (
              <div className="mx-4 mt-3 shrink-0 rounded-lg border border-warning-line bg-warning-subtle px-3 py-1.5 text-xs text-warning">
                File exceeds 1 MiB read-only cap; displaying first 1 MiB.
              </div>
            )}
            {isUnsupportedBinary ? (
              <div className="p-4">
                <div
                  role="alert"
                  className="rounded-lg border border-warning-line bg-warning-subtle p-3 text-xs text-warning"
                >
                  Unsupported binary file ({file.mime_type || "unknown MIME type"},{" "}
                  {formatFileSize(file.size)}). Preview is disabled for safety.
                </div>
              </div>
            ) : showMediaPreview ? (
              <div className="flex-1 min-h-0 flex flex-col">
                <MediaFilePreview
                  key={`${filePath}:${previewKind}`}
                  file={file}
                  filePath={filePath}
                  kind={previewKind === "svg" ? "svg" : previewKind === "pdf" ? "pdf" : "image"}
                />
              </div>
            ) : previewKind === "markdown" && previewMode ? (
              <div className="max-w-[68ch] mx-auto px-5 py-6">
                <MarkdownContent
                  markdown={file.content}
                  projectPath={projectPath}
                  onOpenFileLink={onOpenFileLink}
                />
              </div>
            ) : (
              <div className="min-h-full bg-code py-3 font-mono text-xs leading-5">
                {lines.map((line, i) => {
                  const num = i + 1;
                  const highlighted =
                    highlightStart !== undefined &&
                    num >= highlightStart &&
                    num <= (highlightEnd ?? highlightStart);
                  return (
                    <div
                      key={num}
                      ref={num === highlightStart ? lineRef : undefined}
                      className={`flex gap-4 px-3 ${
                        highlighted ? "bg-accent-subtle border-l-2 border-accent" : ""
                      }`}
                    >
                      <span className="w-10 shrink-0 select-none text-right tabular-nums text-fg-faint">
                        {num}
                      </span>
                      <span className="whitespace-pre-wrap break-all text-code-fg">
                        {line || " "}
                      </span>
                    </div>
                  );
                })}
              </div>
            )}
          </>
        )}
      </div>
    </div>
  );
}
