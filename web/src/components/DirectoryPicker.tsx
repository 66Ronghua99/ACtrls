import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  ArrowUp,
  Check,
  ChevronRight,
  Eye,
  EyeOff,
  Folder,
  FolderGit2,
  HardDrive,
  Home,
  Loader2,
  Search,
} from "lucide-react";
import type { ACtrlsClient, DirEntry, DirListResponse } from "@actrls/protocol";
import { shortenPath } from "../views/sorting.js";

interface Props {
  client: ACtrlsClient;
  machineId: string;
  selectedPath: string;
  recentPaths: string[];
  onSelectPath: (path: string) => void;
  onClose?: () => void;
}

interface BreadcrumbPart {
  label: string;
  path: string;
}

export function buildBreadcrumbs(fullPath: string): BreadcrumbPart[] {
  const cleaned = fullPath.trim();
  if (!cleaned) return [];
  if (cleaned === "/") {
    return [{ label: "/", path: "/" }];
  }
  const parts = cleaned.split("/").filter(Boolean);
  const crumbs: BreadcrumbPart[] = [{ label: "/", path: "/" }];
  let acc = "";
  for (const part of parts) {
    acc += `/${part}`;
    crumbs.push({ label: part, path: acc });
  }
  return crumbs;
}

export function isPathWithinAnyRoot(path: string, roots: string[]): boolean {
  if (!path || roots.length === 0) return false;
  for (const rawRoot of roots) {
    const root = rawRoot === "/" ? "/" : rawRoot.replace(/\/+$/, "");
    if (!root) continue;
    if (root === "/") {
      if (path.startsWith("/")) return true;
      continue;
    }
    if (path === root || path.startsWith(root + "/")) {
      return true;
    }
  }
  return false;
}

function baseName(p: string): string {
  const cleaned = p.replace(/\/+$/, "");
  if (!cleaned) return "/";
  const idx = cleaned.lastIndexOf("/");
  return idx >= 0 ? cleaned.slice(idx + 1) : cleaned;
}

export function DirectoryPicker({
  client,
  machineId,
  selectedPath,
  recentPaths,
  onSelectPath,
  onClose,
}: Props) {
  const [currentPath, setCurrentPath] = useState("");
  const [parentPath, setParentPath] = useState("");
  const [homePath, setHomePath] = useState("");
  const [allowedRoots, setAllowedRoots] = useState<string[]>([]);
  const [entries, setEntries] = useState<DirEntry[]>([]);
  const [truncated, setTruncated] = useState(false);
  const [showHidden, setShowHidden] = useState(false);
  const [filter, setFilter] = useState("");
  const [loading, setLoading] = useState(false);
  const [err, setErr] = useState("");

  const reqSeqRef = useRef(0);

  const loadDir = useCallback(
    async (targetPath: string, hidden: boolean, fallbackToDefault = false) => {
      if (!machineId) return;
      const reqID = ++reqSeqRef.current;
      setLoading(true);
      setErr("");
      try {
        const resp = await client.rpc<DirListResponse>(machineId, "list_dirs", {
          path: targetPath,
          show_hidden: hidden,
        });
        if (reqSeqRef.current !== reqID) return;
        if (resp.error) {
          if (fallbackToDefault && targetPath !== "") {
            const fallbackResp = await client.rpc<DirListResponse>(machineId, "list_dirs", {
              path: "",
              show_hidden: hidden,
            });
            if (reqSeqRef.current !== reqID) return;
            if (!fallbackResp.error && fallbackResp.payload) {
              const d = fallbackResp.payload;
              setCurrentPath(d.current_path);
              setParentPath(d.parent_path || "");
              setHomePath(d.home_path || "");
              setAllowedRoots(d.allowed_roots ?? []);
              setEntries(d.entries ?? []);
              setTruncated(Boolean(d.truncated));
              setFilter("");
              return;
            }
            if (fallbackResp.error) {
              setErr(`${fallbackResp.error.code}: ${fallbackResp.error.message}`);
              return;
            }
          }
          setErr(`${resp.error.code}: ${resp.error.message}`);
          return;
        }
        const d = resp.payload;
        if (!d) {
          setErr("Empty response from agent-server");
          return;
        }
        setCurrentPath(d.current_path);
        setParentPath(d.parent_path || "");
        setHomePath(d.home_path || "");
        setAllowedRoots(d.allowed_roots ?? []);
        setEntries(d.entries ?? []);
        setTruncated(Boolean(d.truncated));
        setFilter("");
      } catch (e) {
        if (reqSeqRef.current !== reqID) return;
        setErr(e instanceof Error ? e.message : "Failed to browse directories");
      } finally {
        if (reqSeqRef.current === reqID) {
          setLoading(false);
        }
      }
    },
    [client, machineId]
  );

  useEffect(() => {
    setCurrentPath("");
    setParentPath("");
    setHomePath("");
    setAllowedRoots([]);
    setEntries([]);
    setTruncated(false);
    setFilter("");
    setErr("");
    void loadDir(selectedPath.trim(), showHidden, true);
    return () => {
      reqSeqRef.current += 1;
    };
    // Re-initialize only when machine changes; subsequent navigation uses explicit handlers.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [machineId]);

  const handleToggleHidden = () => {
    if (loading) return;
    const next = !showHidden;
    setShowHidden(next);
    void loadDir(currentPath || selectedPath.trim(), next, currentPath === "");
  };

  const breadcrumbs = useMemo(() => buildBreadcrumbs(currentPath), [currentPath]);

  const filteredEntries = useMemo(() => {
    const q = filter.trim().toLowerCase();
    if (!q) return entries;
    return entries.filter((e) => e.name.toLowerCase().includes(q));
  }, [entries, filter]);

  const handlePick = (path: string) => {
    onSelectPath(path);
    onClose?.();
  };

  return (
    <div className="rounded-xl border border-white/[0.08] bg-[#090A0D] overflow-hidden">
      {/* Quick Jumps: Home, Allowed Roots, Recent Projects */}
      <div className="px-2.5 py-2 border-b border-white/[0.06] flex flex-wrap items-center gap-1.5 bg-[#0D0F14]">
        {homePath && (
          <button
            type="button"
            onClick={() => void loadDir(homePath, showHidden)}
            className={`inline-flex items-center gap-1 rounded-md border px-2 py-1 text-[11px] transition ${
              currentPath === homePath
                ? "border-white/20 bg-white/[0.09] text-zinc-100"
                : "border-white/[0.07] bg-white/[0.02] text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-200"
            }`}
          >
            <Home className="h-3 w-3" />
            <span>Home</span>
          </button>
        )}
        {allowedRoots.map((root) => {
          if (root === homePath) return null;
          const label = root === "/" ? "/" : baseName(root);
          return (
            <button
              key={root}
              type="button"
              title={root}
              onClick={() => void loadDir(root, showHidden)}
              className={`inline-flex items-center gap-1 rounded-md border px-2 py-1 text-[11px] font-mono transition ${
                currentPath === root
                  ? "border-white/20 bg-white/[0.09] text-zinc-100"
                  : "border-white/[0.07] bg-white/[0.02] text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-200"
              }`}
            >
              <HardDrive className="h-3 w-3" />
              <span>{label}</span>
            </button>
          );
        })}
        {recentPaths.slice(0, 4).map((p) => (
          <button
            key={p}
            type="button"
            title={`Recent: ${p}`}
            onClick={() => handlePick(p)}
            className="inline-flex items-center gap-1 rounded-md border border-white/[0.06] bg-white/[0.02] hover:bg-white/[0.07] px-2 py-1 text-[11px] text-zinc-300 hover:text-zinc-100 transition max-w-[140px]"
          >
            <Folder className="h-3 w-3 text-zinc-500 shrink-0" />
            <span className="truncate">{baseName(p)}</span>
          </button>
        ))}
      </div>

      {/* Breadcrumbs + Up Button */}
      <div className="px-2 py-1.5 border-b border-white/[0.06] flex items-center gap-1.5">
        <button
          type="button"
          disabled={!parentPath || loading}
          onClick={() => parentPath && void loadDir(parentPath, showHidden)}
          title={parentPath ? `Up to ${parentPath}` : "At top level"}
          aria-label="Parent directory"
          className="h-6 w-6 shrink-0 inline-flex items-center justify-center rounded-md border border-white/[0.07] text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100 disabled:opacity-30 transition"
        >
          <ArrowUp className="h-3.5 w-3.5" />
        </button>
        <div className="flex-1 min-w-0 flex items-center gap-0.5 overflow-x-auto no-scrollbar text-[11px] font-mono">
          {breadcrumbs.length === 0 ? (
            <span className="text-zinc-500 px-1">Loading...</span>
          ) : (
            breadcrumbs.map((c, i) => {
              const isLast = i === breadcrumbs.length - 1;
              const isAllowedCrumb =
                allowedRoots.length === 0 || isPathWithinAnyRoot(c.path, allowedRoots);
              return (
                <React.Fragment key={c.path}>
                  {i > 0 && <ChevronRight className="h-3 w-3 text-zinc-600 shrink-0" />}
                  <button
                    type="button"
                    disabled={loading || !isAllowedCrumb}
                    onClick={() => isAllowedCrumb && void loadDir(c.path, showHidden)}
                    className={`px-1 py-0.5 rounded shrink-0 transition ${
                      isLast
                        ? "text-zinc-100 font-medium"
                        : isAllowedCrumb
                          ? "text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-200"
                          : "text-zinc-600 cursor-default"
                    }`}
                  >
                    {c.label}
                  </button>
                </React.Fragment>
              );
            })
          )}
        </div>
      </div>

      {/* Filter + Show Hidden Toggle */}
      <div className="px-2 py-1.5 border-b border-white/[0.05] flex items-center gap-1.5">
        <div className="relative flex-1 min-w-0">
          <Search className="h-3 w-3 text-zinc-500 absolute left-2 top-1/2 -translate-y-1/2 pointer-events-none" />
          <input
            type="text"
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
            placeholder="Filter folders..."
            aria-label="Filter folders"
            className="w-full rounded-md bg-[#111318] border border-white/[0.06] pl-6 pr-2 py-1 text-[11.5px] text-zinc-200 placeholder:text-zinc-600 focus:border-white/20 focus:outline-none"
          />
        </div>
        <button
          type="button"
          disabled={loading}
          onClick={handleToggleHidden}
          aria-pressed={showHidden}
          title={showHidden ? "Hide dot-folders" : "Show hidden dot-folders"}
          className={`h-7 px-2 shrink-0 inline-flex items-center gap-1 rounded-md border text-[11px] disabled:opacity-40 transition ${
            showHidden
              ? "border-white/20 bg-white/[0.09] text-zinc-100"
              : "border-white/[0.06] text-zinc-400 hover:text-zinc-200"
          }`}
        >
          {showHidden ? <Eye className="h-3 w-3" /> : <EyeOff className="h-3 w-3" />}
          <span>Hidden</span>
        </button>
      </div>

      {/* Folder List */}
      <div className="max-h-52 overflow-y-auto divide-y divide-white/[0.03]">
        {loading ? (
          <div className="py-6 flex items-center justify-center gap-2 text-xs text-zinc-500">
            <Loader2 className="h-3.5 w-3.5 animate-spin" />
            <span>Reading directories...</span>
          </div>
        ) : err ? (
          <div className="p-3 space-y-2">
            <p className="text-xs text-rose-300">{err}</p>
            <button
              type="button"
              onClick={() => void loadDir(homePath || "", showHidden, true)}
              className="rounded-md border border-white/[0.08] bg-white/[0.04] hover:bg-white/[0.08] px-2.5 py-1 text-[11px] text-zinc-200 transition"
            >
              Return to {homePath ? "Home" : "default folder"}
            </button>
          </div>
        ) : filteredEntries.length === 0 ? (
          <div className="py-6 text-center text-xs text-zinc-500">
            {filter.trim() ? `No folders matching "${filter.trim()}"` : "No subfolders here"}
          </div>
        ) : (
          filteredEntries.map((entry) => {
            const isSelected = selectedPath.trim() === entry.path;
            return (
              <div
                key={`${entry.name}:${entry.path}`}
                className={`group flex items-center gap-1 px-2 py-1 transition ${
                  isSelected ? "bg-white/[0.07]" : "hover:bg-white/[0.04]"
                }`}
              >
                <button
                  type="button"
                  onClick={() => void loadDir(entry.path, showHidden)}
                  className="flex-1 min-w-0 flex items-center gap-2 py-1 text-left"
                >
                  {entry.is_git_repo ? (
                    <FolderGit2 className="h-3.5 w-3.5 text-emerald-400/80 shrink-0" />
                  ) : (
                    <Folder className="h-3.5 w-3.5 text-zinc-500 shrink-0" />
                  )}
                  <span className="text-xs text-zinc-200 truncate">{entry.name}</span>
                  {entry.is_git_repo && (
                    <span className="rounded border border-emerald-500/25 bg-emerald-950/30 px-1 py-0.2 text-[9.5px] font-mono text-emerald-300/90 shrink-0">
                      git
                    </span>
                  )}
                </button>
                <button
                  type="button"
                  onClick={() => handlePick(entry.path)}
                  className="shrink-0 rounded-md border border-white/[0.07] bg-white/[0.03] hover:bg-zinc-100 hover:text-zinc-950 px-2 py-0.5 text-[10.5px] font-medium text-zinc-300 transition"
                >
                  Select
                </button>
              </div>
            );
          })
        )}
      </div>

      {/* Footer: Select Current Directory */}
      {currentPath && !err && (
        <div className="px-2.5 py-2 border-t border-white/[0.06] bg-[#0D0F14] flex items-center justify-between gap-2">
          <div className="min-w-0">
            <p className="text-[11px] font-mono text-zinc-400 truncate" title={currentPath}>
              {shortenPath(currentPath)}
            </p>
            {truncated && (
              <p className="text-[10px] text-amber-400/80">
                Showing first 500 folders; type a path to jump deeper.
              </p>
            )}
          </div>
          <button
            type="button"
            onClick={() => handlePick(currentPath)}
            className="shrink-0 inline-flex items-center gap-1 rounded-md bg-white/[0.1] hover:bg-white/[0.18] px-2.5 py-1 text-[11px] font-medium text-zinc-100 transition"
          >
            <Check className="h-3 w-3" />
            <span>Use This Folder</span>
          </button>
        </div>
      )}
    </div>
  );
}
