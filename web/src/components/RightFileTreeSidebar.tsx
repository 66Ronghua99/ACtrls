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
import type { HydraClient, FileTreeEntry } from "@hydra/protocol";
import type { ActiveProjectContext } from "../workbench/types.js";
import { shortenPath } from "../views/sorting.js";
import { useTranslation } from "../i18n/index.js";

interface Props {
  client: HydraClient;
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
  const { t } = useTranslation();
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
        setErr(e instanceof Error ? e.message : t("files.loadTreeFailed"));
      } finally {
        if (epoch === projectEpochRef.current) {
          setLoadingDirs((prev) => ({ ...prev, [relDir]: false }));
        }
      }
    },
    [client, machineId, projectPath, t]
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
                ? "bg-active text-fg font-medium"
                : "text-fg-secondary hover:bg-hover hover:text-fg"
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
                  <span className="text-fg-faint shrink-0">
                    {expanded[e.path] ? (
                      <ChevronDown className="h-3 w-3" />
                    ) : (
                      <ChevronRight className="h-3 w-3" />
                    )}
                  </span>
                  {expanded[e.path] ? (
                    <FolderOpen className="h-3.5 w-3.5 text-fg-muted shrink-0" />
                  ) : (
                    <Folder className="h-3.5 w-3.5 text-fg-faint shrink-0" />
                  )}
                </>
              ) : (
                <>
                  <span className="w-3 shrink-0" />
                  {isMd ? (
                    <FileText className="h-3.5 w-3.5 text-accent-text shrink-0" />
                  ) : (
                    <FileCode2 className="h-3.5 w-3.5 text-fg-faint shrink-0" />
                  )}
                </>
              )}
              <span className="truncate font-mono text-[11.5px]">{e.name}</span>
              {e.is_dir && loadingDirs[e.path] && (
                <span className="ml-auto text-[10px] text-fg-muted">...</span>
              )}
            </button>
            {!e.is_dir && onAttachFile && (
              <button
                type="button"
                onClick={() => onAttachFile(e.path)}
                title={t("files.addToChatContext")}
                aria-label={t("files.addNamedToChatAria", { name: e.name })}
                className="opacity-0 group-hover:opacity-100 focus:opacity-100 p-1 rounded text-accent-text hover:bg-accent-subtle transition shrink-0"
              >
                <Plus className="h-3 w-3" />
              </button>
            )}
            {!e.is_dir && (
              <button
                type="button"
                onClick={() => onOpenFile(e.path, "side")}
                title={t("files.openInSidePane")}
                aria-label={t("files.openNamedToSideAria", { name: e.name })}
                className="opacity-0 group-hover:opacity-100 focus:opacity-100 p-1 rounded text-fg-muted hover:bg-hover hover:text-fg transition shrink-0"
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
      aria-label={t("files.projectTreeAria")}
      className="w-64 lg:w-72 shrink-0 h-full border-l border-line-subtle bg-surface-subtle flex flex-col select-none"
    >
      {/* Header */}
      <div className="h-9 px-3 flex items-center justify-between gap-2 border-b border-line-subtle shrink-0">
        <div className="flex items-center gap-1.5 min-w-0">
          <span className="text-[11px] font-semibold uppercase tracking-wider text-fg-muted truncate">
            {t("files.title")}
          </span>
          {project && (
            <span className="text-[11px] text-fg-muted truncate">· {project.projectName}</span>
          )}
        </div>
        <div className="flex items-center gap-0.5 shrink-0">
          {project && (
            <>
              <button
                type="button"
                onClick={onOpenDiff}
                title={t("files.openDiffTab")}
                aria-label={t("files.openDiffTab")}
                className="h-6 w-6 inline-flex items-center justify-center rounded text-fg-muted hover:bg-hover hover:text-fg transition"
              >
                <GitCompare className="h-3.5 w-3.5" />
              </button>
              <button
                type="button"
                onClick={() => void loadDir(".")}
                title={t("files.refreshAria")}
                aria-label={t("files.refreshAria")}
                className="h-6 w-6 inline-flex items-center justify-center rounded text-fg-muted hover:bg-hover hover:text-fg transition"
              >
                <RefreshCw className={`h-3 w-3 ${loadingDirs["."] ? "animate-spin" : ""}`} />
              </button>
            </>
          )}
          <button
            type="button"
            onClick={onClose}
            title={t("files.collapseSidebar")}
            aria-label={t("files.closeTreeAria")}
            className="h-6 w-6 inline-flex items-center justify-center rounded text-fg-muted hover:bg-hover hover:text-fg transition"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      </div>

      {!project ? (
        <div className="p-3 space-y-2.5">
          <p className="text-xs text-fg-muted leading-relaxed">{t("files.noProjectSelected")}</p>
          {availableProjects.length > 0 && (
            <div className="space-y-1">
              {availableProjects.map((p) => (
                <button
                  key={`${p.machineId}:${p.projectPath}`}
                  type="button"
                  onClick={() => onSelectProject(p)}
                  className="w-full text-left rounded-lg border border-line-subtle bg-surface hover:bg-hover px-2.5 py-2 transition"
                >
                  <div className="text-xs font-medium text-fg truncate">{p.projectName}</div>
                  <div className="text-[10.5px] font-mono text-fg-muted truncate">
                    {shortenPath(p.projectPath)}
                  </div>
                </button>
              ))}
            </div>
          )}
        </div>
      ) : (
        <>
          <div className="px-2.5 py-2 border-b border-line-subtle space-y-1.5 shrink-0">
            <div className="text-[10.5px] font-mono text-fg-muted truncate" title={project.projectPath}>
              {shortenPath(project.projectPath)}
            </div>
            <input
              type="text"
              placeholder={t("files.filterPlaceholder")}
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
              className="w-full rounded-md bg-input border border-line px-2 py-1 text-xs text-fg placeholder:text-fg-faint focus:border-line-strong focus:outline-none"
            />
          </div>

          {err && (
            <div
              role="alert"
              className="m-2 rounded-lg border border-warning-line bg-warning-subtle px-2.5 py-2 text-[11px] text-warning font-mono"
            >
              {err}
            </div>
          )}

          <div className="flex-1 min-h-0 overflow-y-auto py-1">
            {loadingDirs["."] && !treeMap["."] ? (
              <p className="px-3 py-2 text-xs text-fg-muted">{t("files.loadingProjectFiles")}</p>
            ) : (
              renderTree(".", 0)
            )}
          </div>
        </>
      )}
    </aside>
  );
}
