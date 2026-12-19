import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  AlertTriangle,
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
  X,
} from "lucide-react";
import type { HydraClient, DirEntry, DirListResponse } from "@hydra/protocol";
import { shortenPath } from "../views/sorting.js";
import { useTranslation } from "../i18n/index.js";

interface Props {
  client: HydraClient;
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

export function UnrestrictedRootWarningBanner({ onDismiss }: { onDismiss: () => void }) {
  const { t } = useTranslation();
  return (
    <div
      role="alert"
      data-testid="unrestricted-root-warning"
      className="px-2.5 py-2 border-b border-warning-line bg-warning-subtle flex items-start justify-between gap-2 text-[11px] text-warning"
    >
      <div className="flex items-start gap-1.5 min-w-0">
        <AlertTriangle className="h-3.5 w-3.5 shrink-0 mt-0.5" />
        <p className="leading-snug">
          {t("dirPicker.unrestrictedPrefix")}
          <code className="font-mono bg-code-inline text-code-fg px-1 rounded">/</code>
          {t("dirPicker.unrestrictedMid1")}
          <code className="font-mono bg-code-inline text-code-fg px-1 rounded">allowed_roots</code>
          {t("dirPicker.unrestrictedMid2")}
          <code className="font-mono bg-code-inline text-code-fg px-1 rounded">allowed_roots</code>
          {t("dirPicker.unrestrictedMid3")}
          <code className="font-mono bg-code-inline text-code-fg px-1 rounded">
            ~/.hydra/config.yaml
          </code>
          {t("dirPicker.unrestrictedSuffix")}
        </p>
      </div>
      <button
        type="button"
        onClick={onDismiss}
        aria-label={t("dirPicker.dismissWarningAria")}
        title={t("dirPicker.dismissWarningTitle")}
        className="h-5 w-5 shrink-0 inline-flex items-center justify-center rounded hover:bg-hover text-warning"
      >
        <X className="h-3.5 w-3.5" />
      </button>
    </div>
  );
}

export function DirectoryPicker({
  client,
  machineId,
  selectedPath,
  recentPaths,
  onSelectPath,
  onClose,
}: Props) {
  const { t } = useTranslation();
  const [currentPath, setCurrentPath] = useState("");
  const [parentPath, setParentPath] = useState("");
  const [homePath, setHomePath] = useState("");
  const [allowedRoots, setAllowedRoots] = useState<string[]>([]);
  const [entries, setEntries] = useState<DirEntry[]>([]);
  const [truncated, setTruncated] = useState(false);
  const [unrestrictedRootWarning, setUnrestrictedRootWarning] = useState(false);
  const [warningDismissed, setWarningDismissed] = useState(false);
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
              setUnrestrictedRootWarning(Boolean(d.unrestricted_root_warning));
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
          setErr(t("dirPicker.emptyResponse"));
          return;
        }
        setCurrentPath(d.current_path);
        setParentPath(d.parent_path || "");
        setHomePath(d.home_path || "");
        setAllowedRoots(d.allowed_roots ?? []);
        setEntries(d.entries ?? []);
        setTruncated(Boolean(d.truncated));
        setUnrestrictedRootWarning(Boolean(d.unrestricted_root_warning));
        setFilter("");
      } catch (e) {
        if (reqSeqRef.current !== reqID) return;
        setErr(e instanceof Error ? e.message : t("dirPicker.browseFailed"));
      } finally {
        if (reqSeqRef.current === reqID) {
          setLoading(false);
        }
      }
    },
    [client, machineId, t]
  );

  useEffect(() => {
    setCurrentPath("");
    setParentPath("");
    setHomePath("");
    setAllowedRoots([]);
    setEntries([]);
    setTruncated(false);
    setUnrestrictedRootWarning(false);
    setWarningDismissed(false);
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
    <div className="rounded-xl border border-line bg-canvas overflow-hidden">
      {unrestrictedRootWarning && !warningDismissed && (
        <UnrestrictedRootWarningBanner onDismiss={() => setWarningDismissed(true)} />
      )}
      {/* Quick Jumps: Home, Allowed Roots, Recent Projects */}
      <div className="px-2.5 py-2 border-b border-line-subtle flex flex-wrap items-center gap-1.5 bg-surface-subtle">
        {homePath && (
          <button
            type="button"
            onClick={() => void loadDir(homePath, showHidden)}
            className={`inline-flex items-center gap-1 rounded-md border px-2 py-1 text-[11px] transition ${
              currentPath === homePath
                ? "border-line-strong bg-active text-fg"
                : "border-line-subtle bg-surface text-fg-muted hover:bg-hover hover:text-fg"
            }`}
          >
            <Home className="h-3 w-3" />
            <span>{t("dirPicker.home")}</span>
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
                  ? "border-line-strong bg-active text-fg"
                  : "border-line-subtle bg-surface text-fg-muted hover:bg-hover hover:text-fg"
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
            title={t("dirPicker.recentTooltip", { path: p })}
            onClick={() => handlePick(p)}
            className="inline-flex items-center gap-1 rounded-md border border-line-subtle bg-surface hover:bg-hover px-2 py-1 text-[11px] text-fg-secondary hover:text-fg transition max-w-[140px]"
          >
            <Folder className="h-3 w-3 text-fg-faint shrink-0" />
            <span className="truncate">{baseName(p)}</span>
          </button>
        ))}
      </div>

      {/* Breadcrumbs + Up Button */}
      <div className="px-2 py-1.5 border-b border-line-subtle flex items-center gap-1.5">
        <button
          type="button"
          disabled={!parentPath || loading}
          onClick={() => parentPath && void loadDir(parentPath, showHidden)}
          title={parentPath ? t("dirPicker.upTo", { path: parentPath }) : t("dirPicker.atTopLevel")}
          aria-label={t("dirPicker.parentDirAria")}
          className="h-6 w-6 shrink-0 inline-flex items-center justify-center rounded-md border border-line-subtle text-fg-muted hover:bg-hover hover:text-fg disabled:opacity-30 transition"
        >
          <ArrowUp className="h-3.5 w-3.5" />
        </button>
        <div className="flex-1 min-w-0 flex items-center gap-0.5 overflow-x-auto no-scrollbar text-[11px] font-mono">
          {breadcrumbs.length === 0 ? (
            <span className="text-fg-muted px-1">{t("common.loading")}</span>
          ) : (
            breadcrumbs.map((c, i) => {
              const isLast = i === breadcrumbs.length - 1;
              const isAllowedCrumb =
                allowedRoots.length === 0 || isPathWithinAnyRoot(c.path, allowedRoots);
              return (
                <React.Fragment key={c.path}>
                  {i > 0 && <ChevronRight className="h-3 w-3 text-fg-faint shrink-0" />}
                  <button
                    type="button"
                    disabled={loading || !isAllowedCrumb}
                    onClick={() => isAllowedCrumb && void loadDir(c.path, showHidden)}
                    className={`px-1 py-0.5 rounded shrink-0 transition ${
                      isLast
                        ? "text-fg font-medium"
                        : isAllowedCrumb
                          ? "text-fg-muted hover:bg-hover hover:text-fg"
                          : "text-fg-faint cursor-default"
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
      <div className="px-2 py-1.5 border-b border-line-subtle flex items-center gap-1.5">
        <div className="relative flex-1 min-w-0">
          <Search className="h-3 w-3 text-fg-faint absolute left-2 top-1/2 -translate-y-1/2 pointer-events-none" />
          <input
            type="text"
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
            placeholder={t("dirPicker.filterPlaceholder")}
            aria-label={t("dirPicker.filterAria")}
            className="w-full rounded-md bg-input border border-line pl-6 pr-2 py-1 text-[11.5px] text-fg placeholder:text-fg-faint focus:border-line-strong focus:outline-none"
          />
        </div>
        <button
          type="button"
          disabled={loading}
          onClick={handleToggleHidden}
          aria-pressed={showHidden}
          title={showHidden ? t("dirPicker.hideDotFolders") : t("dirPicker.showDotFolders")}
          className={`h-7 px-2 shrink-0 inline-flex items-center gap-1 rounded-md border text-[11px] disabled:opacity-40 transition ${
            showHidden
              ? "border-line-strong bg-active text-fg"
              : "border-line-subtle text-fg-muted hover:text-fg"
          }`}
        >
          {showHidden ? <Eye className="h-3 w-3" /> : <EyeOff className="h-3 w-3" />}
          <span>{t("dirPicker.hidden")}</span>
        </button>
      </div>

      {/* Folder List */}
      <div className="max-h-52 overflow-y-auto divide-y divide-line-subtle">
        {loading ? (
          <div className="py-6 flex items-center justify-center gap-2 text-xs text-fg-muted">
            <Loader2 className="h-3.5 w-3.5 animate-spin" />
            <span>{t("dirPicker.readingDirs")}</span>
          </div>
        ) : err ? (
          <div className="p-3 space-y-2">
            <p className="text-xs text-danger">{err}</p>
            <button
              type="button"
              onClick={() => void loadDir(homePath || "", showHidden, true)}
              className="rounded-md border border-line bg-surface hover:bg-hover px-2.5 py-1 text-[11px] text-fg transition"
            >
              {homePath ? t("dirPicker.returnHome") : t("dirPicker.returnDefault")}
            </button>
          </div>
        ) : filteredEntries.length === 0 ? (
          <div className="py-6 text-center text-xs text-fg-muted">
            {filter.trim()
              ? t("dirPicker.noMatching", { query: filter.trim() })
              : t("dirPicker.noSubfolders")}
          </div>
        ) : (
          filteredEntries.map((entry) => {
            const isSelected = selectedPath.trim() === entry.path;
            return (
              <div
                key={`${entry.name}:${entry.path}`}
                className={`group flex items-center gap-1 px-2 py-1 transition ${
                  isSelected ? "bg-active" : "hover:bg-hover"
                }`}
              >
                <button
                  type="button"
                  onClick={() => void loadDir(entry.path, showHidden)}
                  className="flex-1 min-w-0 flex items-center gap-2 py-1 text-left"
                >
                  {entry.is_git_repo ? (
                    <FolderGit2 className="h-3.5 w-3.5 text-success shrink-0" />
                  ) : (
                    <Folder className="h-3.5 w-3.5 text-fg-faint shrink-0" />
                  )}
                  <span className="text-xs text-fg truncate">{entry.name}</span>
                  {entry.is_git_repo && (
                    <span className="rounded border border-success-line bg-success-subtle px-1 py-0.2 text-[9.5px] font-mono text-success shrink-0">
                      {t("dirPicker.gitRepoBadge")}
                    </span>
                  )}
                </button>
                <button
                  type="button"
                  onClick={() => handlePick(entry.path)}
                  className="shrink-0 rounded-md border border-line bg-surface hover:bg-accent hover:text-accent-fg hover:border-transparent px-2 py-0.5 text-[10.5px] font-medium text-fg-secondary transition"
                >
                  {t("dirPicker.select")}
                </button>
              </div>
            );
          })
        )}
      </div>

      {/* Footer: Select Current Directory */}
      {currentPath && !err && (
        <div className="px-2.5 py-2 border-t border-line-subtle bg-surface-subtle flex items-center justify-between gap-2">
          <div className="min-w-0">
            <p className="text-[11px] font-mono text-fg-muted truncate" title={currentPath}>
              {shortenPath(currentPath)}
            </p>
            {truncated && (
              <p className="text-[10px] text-warning">{t("dirPicker.truncatedHint")}</p>
            )}
          </div>
          <button
            type="button"
            onClick={() => handlePick(currentPath)}
            className="shrink-0 inline-flex items-center gap-1 rounded-md bg-accent hover:bg-accent-hover px-2.5 py-1 text-[11px] font-medium text-accent-fg transition"
          >
            <Check className="h-3 w-3" />
            <span>{t("dirPicker.useThisFolder")}</span>
          </button>
        </div>
      )}
    </div>
  );
}
