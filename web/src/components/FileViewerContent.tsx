import React, { useCallback, useEffect, useRef, useState } from "react";
import { Check, Code2, Copy, Eye, Plus, RefreshCw } from "lucide-react";
import type {
  HydraClient,
  FileContentResponse,
  ParsedFileLink,
} from "@hydra/protocol";
import { MarkdownContent } from "./MarkdownContent.js";
import { MediaFilePreview } from "./MediaFilePreview.js";
import {
  buildFileTargetKey,
  deriveFileViewerState,
  formatFileSize,
  type ScopedFileContent,
} from "../utils/mediaPreview.js";
import { useTranslation } from "../i18n/index.js";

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
  const { t } = useTranslation();
  const [loadedFile, setLoadedFile] = useState<ScopedFileContent | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadedErr, setLoadedErr] = useState<{ key: string; message: string } | null>(null);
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

  const {
    targetKey,
    activeFile,
    previewKind,
    isBinaryMedia,
    isUnsupportedBinary,
    isPreviewableText,
    showMediaPreview,
  } = deriveFileViewerState({
    loadedFile,
    machineId,
    projectPath,
    filePath,
    previewMode,
  });
  const activeErr = loadedErr?.key === targetKey ? loadedErr.message : "";

  const loadFile = useCallback(async () => {
    const reqId = ++reqSeqRef.current;
    const reqKey = buildFileTargetKey(machineId, projectPath, filePath);
    setLoading(true);
    setLoadedErr(null);
    try {
      const resp = await client.rpc<FileContentResponse>(machineId, "file_read", {
        project_path: projectPath,
        path: filePath,
      });
      if (reqId !== reqSeqRef.current) return;
      if (resp.error) {
        setLoadedFile(null);
        setLoadedErr({ key: reqKey, message: `${resp.error.code}: ${resp.error.message}` });
      } else if (resp.payload) {
        setLoadedFile({ key: reqKey, data: resp.payload });
      }
    } catch (e) {
      if (reqId !== reqSeqRef.current) return;
      setLoadedFile(null);
      setLoadedErr({
        key: reqKey,
        message: e instanceof Error ? e.message : t("files.readFileFailed"),
      });
    } finally {
      if (reqId === reqSeqRef.current) {
        setLoading(false);
      }
    }
  }, [client, machineId, projectPath, filePath, t]);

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
  }, [activeFile, highlightStart, isPreviewableText, previewMode, isBinaryMedia, isUnsupportedBinary]);

  const copyContent = async () => {
    if (!activeFile || isBinaryMedia || isUnsupportedBinary) return;
    try {
      await navigator.clipboard.writeText(activeFile.content);
      setCopied(true);
      setTimeout(() => setCopied(false), 1500);
    } catch {
      // ignore clipboard errors
    }
  };

  const lines =
    activeFile && !isBinaryMedia && !isUnsupportedBinary ? activeFile.content.split("\n") : [];

  return (
    <div className="flex flex-col h-full bg-canvas">
      {/* Compact Read-Only File Sub-Header */}
      <div className="h-9 shrink-0 flex items-center justify-between gap-2 border-b border-line-subtle bg-surface-subtle px-3 text-[11px]">
        <div className="flex items-center gap-2 min-w-0">
          <span className="font-mono text-fg truncate" title={filePath}>
            {filePath}
          </span>
          {activeFile && (
            <span className="text-fg-muted tabular-nums shrink-0">
              {isBinaryMedia || isUnsupportedBinary
                ? t("files.binaryMetaReadOnly", {
                    mime: activeFile.mime_type || "application/octet-stream",
                    size: formatFileSize(activeFile.size),
                  })
                : t("files.linesReadOnly", { count: lines.length })}
            </span>
          )}
        </div>
        <div className="flex items-center gap-1 shrink-0">
          {isPreviewableText && activeFile && (
            <button
              type="button"
              onClick={() => setPreviewMode((p) => !p)}
              title={
                previewMode
                  ? t("files.viewRawTitle", {
                      kind: previewKind === "svg" ? "SVG" : "Markdown",
                    })
                  : t("files.previewRenderedTitle", {
                      kind: previewKind === "svg" ? "SVG" : "Markdown",
                    })
              }
              className="h-6 inline-flex items-center gap-1 rounded-md border border-line bg-surface hover:bg-hover px-2 text-[11px] text-fg-secondary hover:text-fg transition"
            >
              {previewMode ? <Code2 className="h-3 w-3" /> : <Eye className="h-3 w-3" />}
              <span>{previewMode ? t("files.raw") : t("files.preview")}</span>
            </button>
          )}
          {activeFile && onAttachToChat && !isBinaryMedia && !isUnsupportedBinary && (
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
                  ? t("files.attachRangeToChat", {
                      path: filePath,
                      range: `${highlightStart}${highlightEnd && highlightEnd > highlightStart ? `-L${highlightEnd}` : ""}`,
                    })
                  : t("files.attachFileToChat", { path: filePath })
              }
              className="h-6 inline-flex items-center gap-1 rounded-md border border-accent-line bg-accent-subtle hover:bg-surface px-2 text-[11px] text-accent-text transition"
            >
              {attached ? <Check className="h-3 w-3 text-success" /> : <Plus className="h-3 w-3" />}
              <span>{attached ? t("files.added") : t("files.attach")}</span>
            </button>
          )}
          {activeFile && !isBinaryMedia && !isUnsupportedBinary && (
            <button
              type="button"
              onClick={() => void copyContent()}
              title={t("files.copyFileContent")}
              className="h-6 inline-flex items-center gap-1 rounded-md border border-line bg-surface hover:bg-hover px-2 text-[11px] text-fg-secondary hover:text-fg transition"
            >
              {copied ? <Check className="h-3 w-3 text-success" /> : <Copy className="h-3 w-3" />}
              <span>{copied ? t("files.copiedShort") : t("common.copy")}</span>
            </button>
          )}
          <button
            type="button"
            disabled={loading}
            onClick={() => void loadFile()}
            title={t("files.reloadFile")}
            aria-label={t("files.reloadFile")}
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
        {activeErr && (
          <div className="p-4">
            <div
              role="alert"
              className="rounded-lg border border-warning-line bg-warning-subtle p-3 text-xs text-warning font-mono"
            >
              {activeErr}
            </div>
          </div>
        )}
        {loading && !activeFile && !activeErr && (
          <p className="p-5 text-xs text-fg-muted">
            {t("files.loadingFile", { path: filePath })}
          </p>
        )}
        {activeFile && (
          <>
            {activeFile.truncated && (
              <div className="mx-4 mt-3 shrink-0 rounded-lg border border-warning-line bg-warning-subtle px-3 py-1.5 text-xs text-warning">
                {t("files.truncatedTab")}
              </div>
            )}
            {isUnsupportedBinary ? (
              <div className="p-4">
                <div
                  role="alert"
                  className="rounded-lg border border-warning-line bg-warning-subtle p-3 text-xs text-warning"
                >
                  {t("files.unsupportedBinary", {
                    mime: activeFile.mime_type || t("files.unknownMime"),
                    size: formatFileSize(activeFile.size),
                  })}
                </div>
              </div>
            ) : showMediaPreview ? (
              <div className="flex-1 min-h-0 flex flex-col">
                <MediaFilePreview
                  key={`${targetKey}:${previewKind}`}
                  file={activeFile}
                  filePath={filePath}
                  kind={previewKind === "svg" ? "svg" : previewKind === "pdf" ? "pdf" : "image"}
                />
              </div>
            ) : previewKind === "markdown" && previewMode ? (
              <div className="max-w-[68ch] mx-auto px-5 py-6">
                <MarkdownContent
                  markdown={activeFile.content}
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
