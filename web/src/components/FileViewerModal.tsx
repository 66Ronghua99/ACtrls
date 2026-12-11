import React, { useCallback, useEffect, useRef, useState } from "react";
import type {
  ACtrlsClient,
  FileContentResponse,
  FileTreeEntry,
  ParsedFileLink,
} from "@actrls/protocol";
import { MarkdownContent } from "./MarkdownContent.js";

interface Props {
  client: ACtrlsClient;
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
  const [file, setFile] = useState<FileContentResponse | null>(null);
  const [loadingFile, setLoadingFile] = useState(false);
  const [fileErr, setFileErr] = useState("");
  const [mdPreview, setMdPreview] = useState(highlightStart === undefined);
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
        setTreeErr(err instanceof Error ? err.message : "Failed to load directory tree");
      } finally {
        setLoadingDirs((prev) => ({ ...prev, [relDir]: false }));
      }
    },
    [client, machineId, projectPath]
  );

  const openFile = useCallback(
    async (relPath: string, nextHighlight?: HighlightRange) => {
      const reqId = ++fileReqSeqRef.current;
      const range = nextHighlight ?? {};
      setSelectedPath(relPath);
      setActiveHighlight(range);
      setMdPreview(range.start === undefined);
      setFileErr("");
      setLoadingFile(true);
      setDrawerOpen(false);
      try {
        const resp = await client.rpc<FileContentResponse>(machineId, "file_read", {
          project_path: projectPath,
          path: relPath,
        });
        if (reqId !== fileReqSeqRef.current) return;
        if (resp.error) {
          setFile(null);
          setFileErr(`${resp.error.code}: ${resp.error.message}`);
        } else if (resp.payload) {
          setFile(resp.payload);
        }
      } catch (err) {
        if (reqId !== fileReqSeqRef.current) return;
        setFile(null);
        setFileErr(err instanceof Error ? err.message : "Failed to read file");
      } finally {
        if (reqId === fileReqSeqRef.current) {
          setLoadingFile(false);
        }
      }
    },
    [client, machineId, projectPath]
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
      setFile(null);
      setDrawerOpen(true);
    }
  }, [machineId, projectPath, initialPath, highlightStart, highlightEnd, loadDir, openFile]);

  useEffect(() => {
    if (lineRef.current) {
      lineRef.current.scrollIntoView({ block: "center" });
    }
  }, [file, activeHighlight.start, mdPreview]);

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
          className={`w-full text-left py-1.5 pr-2 text-xs flex items-center gap-1.5 hover:bg-slate-800 ${
            selectedPath === e.path ? "bg-sky-950/70 text-sky-300" : "text-slate-300"
          }`}
        >
          <span className="opacity-60">{e.is_dir ? (expanded[e.path] ? "▾" : "▸") : "•"}</span>
          <span className="truncate font-mono">{e.name}</span>
          {e.is_dir && loadingDirs[e.path] && (
            <span className="ml-auto text-[10px] text-slate-500">...</span>
          )}
        </button>
        {e.is_dir && expanded[e.path] && renderTree(e.path, depth + 1)}
      </div>
    ));
  };

  const isMarkdown = selectedPath.toLowerCase().endsWith(".md");
  const lines = file ? file.content.split("\n") : [];

  return (
    <div
      className="fixed inset-0 z-50 flex flex-col bg-[#090A0D]"
      role="dialog"
      aria-modal="true"
      aria-label="Project File Viewer"
    >
      <header className="h-12 flex items-center justify-between gap-2 border-b border-white/[0.06] px-3 bg-[#0D0F14]">
        <div className="flex items-center gap-2 min-w-0">
          <button
            type="button"
            onClick={() => setDrawerOpen((d) => !d)}
            className="md:hidden rounded-lg border border-white/[0.08] px-2.5 py-1 text-xs text-zinc-200 hover:bg-white/[0.05] shrink-0"
          >
            Files
          </button>
          <span className="truncate font-mono text-xs text-zinc-200" title={selectedPath || projectPath}>
            {selectedPath || projectPath}
          </span>
        </div>
        <div className="flex items-center gap-2 shrink-0">
          {isMarkdown && file && (
            <button
              type="button"
              onClick={() => setMdPreview((p) => !p)}
              className="rounded-lg border border-white/[0.08] px-2.5 py-1 text-xs text-zinc-300 hover:text-zinc-100"
            >
              {mdPreview ? "Raw" : "Preview"}
            </button>
          )}
          <button
            type="button"
            onClick={onClose}
            className="rounded-lg border border-white/[0.08] bg-[#171A21] px-2.5 py-1 text-xs text-zinc-200 hover:bg-white/[0.1]"
          >
            Close
          </button>
        </div>
      </header>

      <div className="relative flex-1 flex min-h-0">
        {/* Mobile backdrop click-to-close */}
        {drawerOpen && (
          <div
            onClick={() => setDrawerOpen(false)}
            aria-hidden="true"
            className="absolute inset-0 z-10 bg-black/60 md:hidden"
          />
        )}

        {/* Desktop persistent sidebar + Mobile slide-over drawer */}
        <aside
          className={`${
            drawerOpen ? "absolute inset-y-0 left-0 z-20 flex w-72 shadow-2xl" : "hidden"
          } md:static md:inset-auto md:z-auto md:flex md:w-64 border-r border-white/[0.06] bg-[#0D0F14] flex-col shrink-0`}
        >
          <div className="p-2 border-b border-white/[0.06]">
            <input
              type="text"
              placeholder="Filter files..."
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
              className="w-full rounded-lg bg-[#090A0D] border border-white/[0.08] px-2.5 py-1.5 text-xs text-zinc-100 focus:border-white/25 focus:outline-none"
            />
          </div>
          {treeErr && (
            <div
              role="alert"
              className="m-2 rounded border border-amber-700 bg-amber-950/50 px-2.5 py-2 text-[11px] text-amber-200"
            >
              {treeErr}
            </div>
          )}
          <div className="flex-1 overflow-y-auto py-1">
            {loadingDirs["."] && !treeMap["."] ? (
              <p className="px-3 py-2 text-xs text-slate-500">Loading project tree...</p>
            ) : (
              renderTree(".", 0)
            )}
          </div>
        </aside>

        {/* Read-only file content pane */}
        <main className="flex-1 overflow-auto p-3 md:p-5">
          {fileErr && (
            <div
              role="alert"
              className="rounded-lg border border-amber-700 bg-amber-950/40 p-3 text-xs text-amber-200"
            >
              {fileErr}
            </div>
          )}
          {loadingFile && (
            <p className="text-xs text-slate-400">Loading {selectedPath}...</p>
          )}
          {!loadingFile && !file && !fileErr && (
            <p className="text-xs text-slate-500">
              Select a file from the project tree to inspect (read-only).
            </p>
          )}
          {!loadingFile && file && (
            <>
              {file.truncated && (
                <div className="mb-3 rounded bg-amber-950/60 border border-amber-700 px-3 py-1.5 text-xs text-amber-200">
                  File exceeds 1 MiB limit; showing first 1 MiB.
                </div>
              )}
              {isMarkdown && mdPreview ? (
                <div className="max-w-3xl">
                  <MarkdownContent
                    markdown={file.content}
                    projectPath={projectPath}
                    onOpenFileLink={handlePreviewFileLink}
                  />
                </div>
              ) : (
                <div className="font-mono text-xs leading-5">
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
                          highlighted ? "bg-amber-500/20 border-l-2 border-amber-400" : ""
                        }`}
                      >
                        <span className="w-10 shrink-0 select-none text-right text-slate-600">
                          {num}
                        </span>
                        <span className="whitespace-pre-wrap break-all text-slate-200">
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
