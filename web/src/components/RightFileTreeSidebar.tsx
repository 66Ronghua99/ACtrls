import React, { useCallback, useEffect, useRef, useState } from "react";
import {
  ChevronDown,
  ChevronRight,
  Columns2,
  FileCode2,
  FileText,
  Folder,
  FolderOpen,
  GitCompare,
  Plus,
  RefreshCw,
  X,
} from "lucide-react";
import type { ACtrlsClient, FileTreeEntry } from "@actrls/protocol";
import type { ActiveProjectContext } from "../workbench/types.js";
import { shortenPath } from "../views/sorting.js";

interface Props {
  client: ACtrlsClient;
  project: ActiveProjectContext | null;
  availableProjects: ActiveProjectContext[];
  selectedFilePath: string | null;
  onSelectProject: (proj: ActiveProjectContext) => void;
  onOpenFile: (filePath: string, target: "active" | "side") => void;
  onAttachFile?: (filePath: string) => void;
  onOpenDiff: () => void;
  onClose: () => void;
}

export function RightFileTreeSidebar({
  client,
  project,
  availableProjects,
  selectedFilePath,
  onSelectProject,
  onOpenFile,
  onAttachFile,
  onOpenDiff,
  onClose,
}: Props) {
  const [treeMap, setTreeMap] = useState<Record<string, FileTreeEntry[]>>({});
  const [expanded, setExpanded] = useState<Record<string, boolean>>({ ".": true });
  const [loadingDirs, setLoadingDirs] = useState<Record<string, boolean>>({});
  const [filter, setFilter] = useState("");
  const [err, setErr] = useState("");
  const projectEpochRef = useRef(0);

  const machineId = project?.machineId ?? "";
  const projectPath = project?.projectPath ?? "";

  const loadDir = useCallback(
    async (relDir: string) => {
      if (!machineId || !projectPath) return;
      const epoch = projectEpochRef.current;
      setLoadingDirs((prev) => ({ ...prev, [relDir]: true }));
      setErr("");
      try {
        const resp = await client.rpc<{ entries: FileTreeEntry[] }>(machineId, "file_tree", {
          project_path: projectPath,
          rel_dir: relDir,
          include_ignored: false,
        });
        if (epoch !== projectEpochRef.current) return;
        if (resp.error) {
          setErr(`${resp.error.code}: ${resp.error.message}`);
        } else if (resp.payload?.entries) {
          setTreeMap((m) => ({ ...m, [relDir]: resp.payload!.entries }));
        }
      } catch (e) {
        if (epoch !== projectEpochRef.current) return;
        setErr(e instanceof Error ? e.message : "Failed to load file tree");
      } finally {
        if (epoch === projectEpochRef.current) {
          setLoadingDirs((prev) => ({ ...prev, [relDir]: false }));
        }
      }
    },
    [client, machineId, projectPath]
  );

  useEffect(() => {
    projectEpochRef.current += 1;
    setTreeMap({});
    setExpanded({ ".": true });
    setLoadingDirs({});
    setFilter("");
    setErr("");
    if (machineId && projectPath) {
      void loadDir(".");
    }
  }, [machineId, projectPath, loadDir]);

  const toggleDir = (path: string) => {
    const next = !expanded[path];
    setExpanded((e) => ({ ...e, [path]: next }));
    if (next && !treeMap[path]) {
      void loadDir(path);
    }
  };

  const renderTree = (dir: string, depth: number) => {
    const entries = (treeMap[dir] ?? []).filter(
      (e) => !filter || e.is_dir || e.name.toLowerCase().includes(filter.toLowerCase())
    );
    return entries.map((e) => {
      const isSelected = !e.is_dir && selectedFilePath === e.path;
      const isMd = !e.is_dir && e.name.toLowerCase().endsWith(".md");
      return (
        <div key={e.path}>
          <div
            className={`group flex items-center pr-1.5 transition ${
              isSelected
                ? "bg-white/[0.08] text-zinc-100"
                : "text-zinc-300 hover:bg-white/[0.04] hover:text-zinc-100"
            }`}
          >
            <button
              type="button"
              onClick={() => (e.is_dir ? toggleDir(e.path) : onOpenFile(e.path, "active"))}
              style={{ paddingLeft: `${depth * 12 + 10}px` }}
              className="flex-1 min-w-0 flex items-center gap-1.5 py-1.5 text-left text-xs"
            >
              {e.is_dir ? (
                <>
                  <span className="text-zinc-500 shrink-0">
                    {expanded[e.path] ? (
                      <ChevronDown className="h-3 w-3" />
                    ) : (
                      <ChevronRight className="h-3 w-3" />
                    )}
                  </span>
                  {expanded[e.path] ? (
                    <FolderOpen className="h-3.5 w-3.5 text-zinc-400 shrink-0" />
                  ) : (
                    <Folder className="h-3.5 w-3.5 text-zinc-500 shrink-0" />
                  )}
                </>
              ) : (
                <>
                  <span className="w-3 shrink-0" />
                  {isMd ? (
                    <FileText className="h-3.5 w-3.5 text-indigo-400/80 shrink-0" />
                  ) : (
                    <FileCode2 className="h-3.5 w-3.5 text-zinc-500 shrink-0" />
                  )}
                </>
              )}
              <span className="truncate font-mono text-[11.5px]">{e.name}</span>
              {e.is_dir && loadingDirs[e.path] && (
                <span className="ml-auto text-[10px] text-zinc-500">...</span>
              )}
            </button>
            {!e.is_dir && onAttachFile && (
              <button
                type="button"
                onClick={() => onAttachFile(e.path)}
                title="Add file to chat context"
                aria-label={`Add ${e.name} to chat context`}
                className="opacity-0 group-hover:opacity-100 focus:opacity-100 p-1 rounded text-sky-400/80 hover:bg-sky-500/15 hover:text-sky-300 transition shrink-0"
              >
                <Plus className="h-3 w-3" />
              </button>
            )}
            {!e.is_dir && (
              <button
                type="button"
                onClick={() => onOpenFile(e.path, "side")}
                title="Open in side split pane"
                aria-label={`Open ${e.name} to side`}
                className="opacity-0 group-hover:opacity-100 focus:opacity-100 p-1 rounded text-zinc-400 hover:bg-white/[0.08] hover:text-zinc-100 transition shrink-0"
              >
                <Columns2 className="h-3 w-3" />
              </button>
            )}
          </div>
          {e.is_dir && expanded[e.path] && renderTree(e.path, depth + 1)}
        </div>
      );
    });
  };

  return (
    <aside
      aria-label="Project File Tree"
      className="w-64 lg:w-72 shrink-0 h-full border-l border-white/[0.06] bg-[#0D0F14] flex flex-col select-none"
    >
      {/* Header */}
      <div className="h-9 px-3 flex items-center justify-between gap-2 border-b border-white/[0.06] shrink-0">
        <div className="flex items-center gap-1.5 min-w-0">
          <span className="text-[11px] font-semibold uppercase tracking-wider text-zinc-400 truncate">
            Files
          </span>
          {project && (
            <span className="text-[11px] text-zinc-500 truncate">· {project.projectName}</span>
          )}
        </div>
        <div className="flex items-center gap-0.5 shrink-0">
          {project && (
            <>
              <button
                type="button"
                onClick={onOpenDiff}
                title="Open Git Diff tab"
                aria-label="Open Git Diff tab"
                className="h-6 w-6 inline-flex items-center justify-center rounded text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100 transition"
              >
                <GitCompare className="h-3.5 w-3.5" />
              </button>
              <button
                type="button"
                onClick={() => void loadDir(".")}
                title="Refresh file tree"
                aria-label="Refresh file tree"
                className="h-6 w-6 inline-flex items-center justify-center rounded text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100 transition"
              >
                <RefreshCw className={`h-3 w-3 ${loadingDirs["."] ? "animate-spin" : ""}`} />
              </button>
            </>
          )}
          <button
            type="button"
            onClick={onClose}
            title="Collapse File Tree (Cmd/Ctrl+Shift+E)"
            aria-label="Close File Tree"
            className="h-6 w-6 inline-flex items-center justify-center rounded text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100 transition"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      </div>

      {!project ? (
        <div className="p-3 space-y-2.5">
          <p className="text-xs text-zinc-500 leading-relaxed">
            Open a session or select a project below to inspect its read-only file tree.
          </p>
          {availableProjects.length > 0 && (
            <div className="space-y-1">
              {availableProjects.map((p) => (
                <button
                  key={`${p.machineId}:${p.projectPath}`}
                  type="button"
                  onClick={() => onSelectProject(p)}
                  className="w-full text-left rounded-lg border border-white/[0.06] bg-[#111318] hover:bg-[#171A21] px-2.5 py-2 transition"
                >
                  <div className="text-xs font-medium text-zinc-200 truncate">{p.projectName}</div>
                  <div className="text-[10.5px] font-mono text-zinc-500 truncate">
                    {shortenPath(p.projectPath)}
                  </div>
                </button>
              ))}
            </div>
          )}
        </div>
      ) : (
        <>
          <div className="px-2.5 py-2 border-b border-white/[0.06] space-y-1.5 shrink-0">
            <div className="text-[10.5px] font-mono text-zinc-500 truncate" title={project.projectPath}>
              {shortenPath(project.projectPath)}
            </div>
            <input
              type="text"
              placeholder="Filter files..."
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
              className="w-full rounded-md bg-[#090A0D] border border-white/[0.08] px-2 py-1 text-xs text-zinc-100 placeholder:text-zinc-600 focus:border-white/25 focus:outline-none"
            />
          </div>

          {err && (
            <div
              role="alert"
              className="m-2 rounded-lg border border-amber-500/30 bg-amber-950/30 px-2.5 py-2 text-[11px] text-amber-200 font-mono"
            >
              {err}
            </div>
          )}

          <div className="flex-1 min-h-0 overflow-y-auto py-1">
            {loadingDirs["."] && !treeMap["."] ? (
              <p className="px-3 py-2 text-xs text-zinc-500">Loading project files...</p>
            ) : (
              renderTree(".", 0)
            )}
          </div>
        </>
      )}
    </aside>
  );
}
