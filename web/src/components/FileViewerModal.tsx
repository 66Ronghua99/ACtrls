import React, { useCallback, useEffect, useRef, useState } from "react";
import type {
  HydraClient,
  FileContentResponse,
  FileTreeEntry,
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
  initialPath?: string;
  highlightStart?: number;
  highlightEnd?: number;
  onClose: () => void;
}

interface HighlightRange {
  start?: number;
  end?: number;
}

export function FileViewerModal({
  client,
  machineId,
  projectPath,
  initialPath,
  highlightStart,
  highlightEnd,
  onClose,
}: Props) {
  const { t } = useTranslation();
  const [treeMap, setTreeMap] = useState<Record<string, FileTreeEntry[]>>({});
  const [treeErr, setTreeErr] = useState("");
  const [loadingDirs, setLoadingDirs] = useState<Record<string, boolean>>({});
  const [expanded, setExpanded] = useState<Record<string, boolean>>({ ".": true });
  const [filter, setFilter] = useState("");
  const [drawerOpen, setDrawerOpen] = useState(!initialPath);
  const [selectedPath, setSelectedPath] = useState(initialPath ?? "");
  const [activeHighlight, setActiveHighlight] = useState<HighlightRange>({
    start: highlightStart,
    end: highlightEnd,
  });
  const [loadedFile, setLoadedFile] = useState<ScopedFileContent | null>(null);
  const [loadingFile, setLoadingFile] = useState(false);
  const [loadedErr, setLoadedErr] = useState<{ key: string; message: string } | null>(null);
  const [previewMode, setPreviewMode] = useState(highlightStart === undefined);
  const lineRef = useRef<HTMLDivElement | null>(null);
  const fileReqSeqRef = useRef(0);

  const loadDir = useCallback(
    async (relDir: string) => {
      setLoadingDirs((prev) => ({ ...prev, [relDir]: true }));
      setTreeErr("");
      try {
        const resp = await client.rpc<{ entries: FileTreeEntry[] }>(machineId, "file_tree", {
          project_path: projectPath,
          rel_dir: relDir,
          include_ignored: false,
        });
        if (resp.error) {
          setTreeErr(`${resp.error.code}: ${resp.error.message}`);
        } else if (resp.payload?.entries) {
          setTreeMap((m) => ({ ...m, [relDir]: resp.payload!.entries }));
        }
      } catch (err) {
        setTreeErr(err instanceof Error ? err.message : t("files.loadDirTreeFailed"));
      } finally {
        setLoadingDirs((prev) => ({ ...prev, [relDir]: false }));
      }
    },
    [client, machineId, projectPath, t]
  );

  const openFile = useCallback(
    async (relPath: string, nextHighlight?: HighlightRange) => {
      const reqId = ++fileReqSeqRef.current;
      const reqKey = buildFileTargetKey(machineId, projectPath, relPath);
      const range = nextHighlight ?? {};
      setSelectedPath(relPath);
      setActiveHighlight(range);
      setPreviewMode(range.start === undefined);
      setLoadedErr(null);
      setLoadingFile(true);
      setDrawerOpen(false);
      try {
        const resp = await client.rpc<FileContentResponse>(machineId, "file_read", {
          project_path: projectPath,
          path: relPath,
        });
        if (reqId !== fileReqSeqRef.current) return;
        if (resp.error) {
          setLoadedFile(null);
          setLoadedErr({ key: reqKey, message: `${resp.error.code}: ${resp.error.message}` });
        } else if (resp.payload) {
          setLoadedFile({ key: reqKey, data: resp.payload });
        }
      } catch (err) {
        if (reqId !== fileReqSeqRef.current) return;
        setLoadedFile(null);
        setLoadedErr({
          key: reqKey,
          message: err instanceof Error ? err.message : t("files.readFileFailed"),
        });
      } finally {
        if (reqId === fileReqSeqRef.current) {
          setLoadingFile(false);
        }
      }
    },
    [client, machineId, projectPath, t]
  );

  useEffect(() => {
    setTreeMap({});
    setExpanded({ ".": true });
    void loadDir(".");
    if (initialPath) {
      void openFile(initialPath, { start: highlightStart, end: highlightEnd });
    } else {
      setSelectedPath("");
      setActiveHighlight({});
      setLoadedFile(null);
      setLoadedErr(null);
      setDrawerOpen(true);
    }
  }, [machineId, projectPath, initialPath, highlightStart, highlightEnd, loadDir, openFile]);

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
    filePath: selectedPath,
    previewMode,
    suppressWhileLoading: loadingFile,
  });
  const activeFileErr = loadedErr?.key === targetKey ? loadedErr.message : "";

  useEffect(() => {
    if (lineRef.current) {
      lineRef.current.scrollIntoView({ block: "center" });
    }
  }, [activeFile, activeHighlight.start, previewMode]);

  useEffect(() => {
    const onKeyDown = (ev: KeyboardEvent) => {
      if (ev.key === "Escape") {
        onClose();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [onClose]);

  const toggleDir = (path: string) => {
    const next = !expanded[path];
    setExpanded((e) => ({ ...e, [path]: next }));
    if (next && !treeMap[path]) {
      void loadDir(path);
    }
  };

  const handlePreviewFileLink = (link: ParsedFileLink) => {
    void openFile(link.path, { start: link.startLine, end: link.endLine });
  };

  const renderTree = (dir: string, depth: number) => {
    const entries = (treeMap[dir] ?? []).filter(
      (e) => !filter || e.is_dir || e.name.toLowerCase().includes(filter.toLowerCase())
    );
    return entries.map((e) => (
      <div key={e.path}>
        <button
          type="button"
          onClick={() => (e.is_dir ? toggleDir(e.path) : void openFile(e.path))}
          style={{ paddingLeft: `${depth * 12 + 10}px` }}
          className={`w-full text-left py-1.5 pr-2 text-xs flex items-center gap-1.5 transition ${
            selectedPath === e.path
              ? "bg-accent-subtle text-accent-text font-medium"
              : "text-fg-secondary hover:bg-hover hover:text-fg"
          }`}
        >
          <span className="opacity-60">{e.is_dir ? (expanded[e.path] ? "▾" : "▸") : "•"}</span>
          <span className="truncate font-mono">{e.name}</span>
          {e.is_dir && loadingDirs[e.path] && (
            <span className="ml-auto text-[10px] text-fg-muted">...</span>
          )}
        </button>
        {e.is_dir && expanded[e.path] && renderTree(e.path, depth + 1)}
      </div>
    ));
  };

  const lines =
    activeFile && !isBinaryMedia && !isUnsupportedBinary ? activeFile.content.split("\n") : [];

  return (
    <div
      className="fixed inset-0 z-50 flex flex-col bg-canvas"
      role="dialog"
      aria-modal="true"
      aria-label={t("files.projectViewerAria")}
    >
      <header className="h-12 flex items-center justify-between gap-2 border-b border-line-subtle px-3 bg-surface-subtle">
        <div className="flex items-center gap-2 min-w-0">
          <button
            type="button"
            onClick={() => setDrawerOpen((d) => !d)}
            className="md:hidden rounded-lg border border-line bg-surface px-2.5 py-1 text-xs text-fg hover:bg-hover shrink-0 transition"
          >
            {t("files.title")}
          </button>
          <span className="truncate font-mono text-xs text-fg" title={selectedPath || projectPath}>
            {selectedPath || projectPath}
          </span>
          {!loadingFile && activeFile && (isBinaryMedia || isUnsupportedBinary) && (
            <span className="hidden sm:inline text-[11px] text-fg-muted tabular-nums shrink-0">
              {t("files.binaryMetaReadOnly", {
                mime: activeFile.mime_type || "application/octet-stream",
                size: formatFileSize(activeFile.size),
              })}
            </span>
          )}
        </div>
        <div className="flex items-center gap-2 shrink-0">
          {!loadingFile && isPreviewableText && activeFile && (
            <button
              type="button"
              onClick={() => setPreviewMode((p) => !p)}
              className="rounded-lg border border-line bg-surface px-2.5 py-1 text-xs text-fg-secondary hover:bg-hover hover:text-fg transition"
            >
              {previewMode ? t("files.raw") : t("files.preview")}
            </button>
          )}
          <button
            type="button"
            onClick={onClose}
            className="rounded-lg border border-line bg-elevated px-2.5 py-1 text-xs text-fg hover:bg-active transition"
          >
            {t("common.close")}
          </button>
        </div>
      </header>

      <div className="relative flex-1 flex min-h-0">
        {/* Mobile backdrop click-to-close */}
        {drawerOpen && (
          <div
            onClick={() => setDrawerOpen(false)}
            aria-hidden="true"
            className="absolute inset-0 z-10 bg-overlay md:hidden"
          />
        )}

        {/* Desktop persistent sidebar + Mobile slide-over drawer */}
        <aside
          className={`${
            drawerOpen ? "absolute inset-y-0 left-0 z-20 flex w-72 shadow-2xl" : "hidden"
          } md:static md:inset-auto md:z-auto md:flex md:w-64 border-r border-line-subtle bg-surface-subtle flex-col shrink-0`}
        >
          <div className="p-2 border-b border-line-subtle">
            <input
              type="text"
              placeholder={t("files.filterPlaceholder")}
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
              className="w-full rounded-lg bg-input border border-line px-2.5 py-1.5 text-xs text-fg placeholder:text-fg-faint focus:border-line-strong focus:outline-none"
            />
          </div>
          {treeErr && (
            <div
              role="alert"
              className="m-2 rounded border border-warning-line bg-warning-subtle px-2.5 py-2 text-[11px] text-warning"
            >
              {treeErr}
            </div>
          )}
          <div className="flex-1 overflow-y-auto py-1">
            {loadingDirs["."] && !treeMap["."] ? (
              <p className="px-3 py-2 text-xs text-fg-muted">{t("files.loadingProjectTree")}</p>
            ) : (
              renderTree(".", 0)
            )}
          </div>
        </aside>

        {/* Read-only file content pane */}
        <main
          className={`flex-1 min-h-0 bg-canvas ${
            showMediaPreview ? "flex flex-col overflow-hidden" : "overflow-auto p-3 md:p-5"
          }`}
        >
          {activeFileErr && (
            <div
              role="alert"
              className="rounded-lg border border-warning-line bg-warning-subtle p-3 text-xs text-warning"
            >
              {activeFileErr}
            </div>
          )}
          {loadingFile && (
            <p className="text-xs text-fg-muted">
              {t("files.loadingFile", { path: selectedPath })}
            </p>
          )}
          {!loadingFile && !activeFile && !activeFileErr && (
            <p className="text-xs text-fg-muted">{t("files.selectFilePrompt")}</p>
          )}
          {!loadingFile && activeFile && (
            <>
              {activeFile.truncated && (
                <div
                  className={`${
                    showMediaPreview ? "mx-3 mt-3 shrink-0" : "mb-3"
                  } rounded border border-warning-line bg-warning-subtle px-3 py-1.5 text-xs text-warning`}
                >
                  {t("files.truncatedModal")}
                </div>
              )}
              {isUnsupportedBinary ? (
                <div
                  role="alert"
                  className="rounded-lg border border-warning-line bg-warning-subtle p-3 text-xs text-warning"
                >
                  {t("files.unsupportedBinary", {
                    mime: activeFile.mime_type || t("files.unknownMime"),
                    size: formatFileSize(activeFile.size),
                  })}
                </div>
              ) : showMediaPreview ? (
                <div className="flex-1 min-h-0 flex flex-col">
                  <MediaFilePreview
                    key={`${targetKey}:${previewKind}`}
                    file={activeFile}
                    filePath={selectedPath}
                    kind={previewKind === "svg" ? "svg" : previewKind === "pdf" ? "pdf" : "image"}
                  />
                </div>
              ) : previewKind === "markdown" && previewMode ? (
                <div className="max-w-3xl">
                  <MarkdownContent
                    markdown={activeFile.content}
                    projectPath={projectPath}
                    onOpenFileLink={handlePreviewFileLink}
                  />
                </div>
              ) : (
                <div className="rounded-lg border border-line-subtle bg-code py-2 font-mono text-xs leading-5">
                  {lines.map((line, i) => {
                    const num = i + 1;
                    const highlighted =
                      activeHighlight.start !== undefined &&
                      num >= activeHighlight.start &&
                      num <= (activeHighlight.end ?? activeHighlight.start);
                    return (
                      <div
                        key={num}
                        ref={num === activeHighlight.start ? lineRef : undefined}
                        className={`flex gap-3 px-2 ${
                          highlighted ? "bg-accent-subtle border-l-2 border-accent" : ""
                        }`}
                      >
                        <span className="w-10 shrink-0 select-none text-right text-fg-faint">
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
        </main>
      </div>
    </div>
  );
}
