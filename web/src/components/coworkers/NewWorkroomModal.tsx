import React, { useMemo, useState } from "react";
import {
  AlertTriangle,
  Check,
  Folder,
  FolderGit2,
  FolderPlus,
  GitBranch,
  Info,
  Loader2,
  Plus,
  ShieldAlert,
  Star,
  Trash2,
  Users,
  X,
} from "lucide-react";
import {
  ActionCreateWorkroom,
  type CoworkerSummary,
  type CreateWorkroomRequest,
  type CreateWorkroomResponse,
  type DirListResponse,
  type HydraClient,
  type VaultKeyManager,
  type WorkroomMemberSpec,
  type WorkroomWorkspaceMount,
} from "@hydra/protocol";
import { DirectoryPicker } from "../DirectoryPicker.js";
import {
  coworkerCompositeKey,
  dispatchSignedCoworkerAction,
  getCoworkerColorToken,
  getCoworkerInitials,
  hasSingleCwdCli,
  shortenPathLabel,
  slugifyCoworkerId,
} from "./coworkerUtils.js";
import { useTranslation } from "../../i18n/index.js";

export interface WorkspaceMountDraft {
  id: string;
  path: string;
  label: string;
  access: "rw" | "ro";
  is_primary: boolean;
  isGitRepo: boolean;
  gitWorktreeEnabled: boolean;
  gitBaseRef: string;
}

export interface SelectedMemberDraft {
  coworker_id: string;
  scope_root: string;
  workspace_access: "rw" | "ro";
}

function baseName(p: string): string {
  const cleaned = p.replace(/\/+$/, "");
  if (!cleaned) return "root";
  const idx = cleaned.lastIndexOf("/");
  return idx >= 0 ? cleaned.slice(idx + 1) || "root" : cleaned;
}

export function normalizeWorkspacePath(rawPath: string): string {
  const trimmed = rawPath.trim();
  if (!trimmed) return "";
  const stripped = trimmed.replace(/\/+$/, "");
  return stripped || "/";
}

export function allocateUniqueWorkspaceId(
  existingIds: ReadonlyArray<string>,
  path: string
): string {
  const existing = new Set(existingIds);
  const base = slugifyCoworkerId(baseName(path)) || "ws";
  if (!existing.has(base)) {
    return base;
  }
  let counter = 2;
  while (existing.has(`${base}-${counter}`)) {
    counter += 1;
  }
  return `${base}-${counter}`;
}

export function appendWorkspaceMountDraft(
  prev: ReadonlyArray<WorkspaceMountDraft>,
  rawPath: string,
  isGitRepo: boolean
): WorkspaceMountDraft[] {
  const cleaned = normalizeWorkspacePath(rawPath);
  if (!cleaned) return [...prev];
  if (prev.some((w) => normalizeWorkspacePath(w.path) === cleaned)) {
    return [...prev];
  }
  const base = baseName(cleaned);
  const uniqueId = allocateUniqueWorkspaceId(
    prev.map((w) => w.id),
    cleaned
  );
  return [
    ...prev,
    {
      id: uniqueId,
      path: cleaned,
      label: base,
      access: "rw",
      is_primary: prev.length === 0,
      isGitRepo,
      gitWorktreeEnabled: false,
      gitBaseRef: "",
    },
  ];
}

function parentDir(p: string): string {
  const cleaned = p.replace(/\/+$/, "");
  const idx = cleaned.lastIndexOf("/");
  if (idx <= 0) return "/";
  return cleaned.slice(0, idx);
}

export function reconcileLeadSelection(
  selectedMemberIds: ReadonlyArray<string>,
  currentLeadId: string
): string {
  if (selectedMemberIds.length <= 1) {
    return "";
  }
  if (currentLeadId && selectedMemberIds.includes(currentLeadId)) {
    return currentLeadId;
  }
  return selectedMemberIds[0] ?? "";
}

export function shouldShowSingleCwdHint(
  selectedCoworkers: ReadonlyArray<Pick<CoworkerSummary, "runtime">>,
  workspaceCount: number
): boolean {
  if (workspaceCount <= 1) return false;
  return hasSingleCwdCli(selectedCoworkers.map((c) => c.runtime.cli));
}

export function normalizeWorkspaceMounts(
  drafts: ReadonlyArray<WorkspaceMountDraft>
): WorkroomWorkspaceMount[] {
  if (drafts.length === 0) return [];
  const hasPrimary = drafts.some((d) => d.is_primary);
  return drafts.map((d, idx) => {
    const isPrimary = hasPrimary ? d.is_primary : idx === 0;
    const mount: WorkroomWorkspaceMount = {
      id: d.id || `ws-${idx + 1}`,
      path: d.path.trim(),
      label: d.label.trim() || baseName(d.path),
      access: d.access,
      is_primary: isPrimary,
    };
    if (d.isGitRepo && d.gitWorktreeEnabled) {
      mount.git_worktree = {
        enabled: true,
        base_ref: d.gitBaseRef.trim() || undefined,
      };
    }
    return mount;
  });
}

export function buildCreateWorkroomPayload(opts: {
  title: string;
  goal: string;
  members: ReadonlyArray<SelectedMemberDraft>;
  leadCoworkerId: string;
  workspaces: ReadonlyArray<WorkspaceMountDraft>;
}): CreateWorkroomRequest {
  const normalizedWorkspaces = normalizeWorkspaceMounts(opts.workspaces);
  const memberSpecs: WorkroomMemberSpec[] = opts.members.map((m) => {
    const accessMap =
      normalizedWorkspaces.length > 0
        ? Object.fromEntries(normalizedWorkspaces.map((ws) => [ws.id, m.workspace_access]))
        : undefined;
    return {
      coworker_id: m.coworker_id,
      scope_root: m.scope_root || undefined,
      workspace_access: accessMap,
    };
  });
  const effectiveLead = reconcileLeadSelection(
    opts.members.map((m) => m.coworker_id),
    opts.leadCoworkerId
  );

  return {
    title: opts.title.trim(),
    goal: opts.goal.trim() || undefined,
    lead_coworker_id: effectiveLead || undefined,
    workspaces: normalizedWorkspaces.length > 0 ? normalizedWorkspaces : undefined,
    members: memberSpecs,
  };
}

async function probePathIsGitRepo(
  client: HydraClient,
  machineId: string,
  targetPath: string
): Promise<boolean> {
  const cleaned = targetPath.trim().replace(/\/+$/, "");
  if (!cleaned) return false;
  try {
    const parent = parentDir(cleaned);
    const resp = await client.rpc<DirListResponse>(machineId, "list_dirs", {
      path: parent,
      show_hidden: true,
    });
    if (!resp.error && resp.payload?.entries) {
      const match = resp.payload.entries.find(
        (e) => e.path.replace(/\/+$/, "") === cleaned
      );
      if (match) return Boolean(match.is_git_repo);
    }
    const selfResp = await client.rpc<DirListResponse>(machineId, "list_dirs", {
      path: cleaned,
      show_hidden: true,
    });
    if (!selfResp.error && selfResp.payload?.entries) {
      return selfResp.payload.entries.some((e) => e.name === ".git");
    }
  } catch {
    // non-fatal probe fallback
  }
  return false;
}

export interface NewWorkroomModalProps {
  client: HydraClient;
  vault: VaultKeyManager;
  machineId: string;
  coworkers: ReadonlyArray<CoworkerSummary>;
  recentPaths?: string[];
  initialMemberIds?: string[];
  initialWorkspaces?: WorkspaceMountDraft[];
  onClose: () => void;
  onCreated: (resp: CreateWorkroomResponse) => void;
  onRequestUnlock: () => void;
}

export function NewWorkroomModal({
  client,
  vault,
  machineId,
  coworkers,
  recentPaths = [],
  initialMemberIds = [],
  initialWorkspaces = [],
  onClose,
  onCreated,
  onRequestUnlock,
}: NewWorkroomModalProps) {
  const { t } = useTranslation();
  const [title, setTitle] = useState("");
  const [goal, setGoal] = useState("");
  const [selectedMembers, setSelectedMembers] = useState<SelectedMemberDraft[]>(() => {
    const initial: SelectedMemberDraft[] = [];
    for (const id of initialMemberIds) {
      const found = coworkers.find((c) => c.id === id && c.trust_status === "trusted");
      if (found) {
        initial.push({
          coworker_id: found.id,
          scope_root: found.scope_root,
          workspace_access: "rw",
        });
      }
    }
    return initial;
  });
  const [leadCoworkerId, setLeadCoworkerId] = useState<string>(() =>
    reconcileLeadSelection(
      initialMemberIds.filter((id) =>
        coworkers.some((c) => c.id === id && c.trust_status === "trusted")
      ),
      ""
    )
  );
  const [workspaces, setWorkspaces] = useState<WorkspaceMountDraft[]>(initialWorkspaces);
  const [pickerOpen, setPickerOpen] = useState(false);
  const [probingPath, setProbingPath] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState("");

  const selectedCoworkerObjects = useMemo(
    () =>
      selectedMembers
        .map((m) =>
          coworkers.find(
            (c) => c.id === m.coworker_id && c.scope_root === m.scope_root
          )
        )
        .filter((c): c is CoworkerSummary => Boolean(c)),
    [selectedMembers, coworkers]
  );

  const effectiveLeadId = useMemo(
    () =>
      reconcileLeadSelection(
        selectedMembers.map((m) => m.coworker_id),
        leadCoworkerId
      ),
    [selectedMembers, leadCoworkerId]
  );

  const showSingleCwdHint = useMemo(
    () => shouldShowSingleCwdHint(selectedCoworkerObjects, workspaces.length),
    [selectedCoworkerObjects, workspaces.length]
  );

  const toggleMember = (coworker: CoworkerSummary) => {
    if (coworker.trust_status !== "trusted") return;
    setSelectedMembers((prev) => {
      const exists = prev.some((m) => m.coworker_id === coworker.id);
      return exists
        ? prev.filter((m) => m.coworker_id !== coworker.id)
        : [
            ...prev,
            {
              coworker_id: coworker.id,
              scope_root: coworker.scope_root,
              workspace_access: "rw" as const,
            },
          ];
    });
  };

  const toggleMemberAccess = (coworkerId: string) => {
    setSelectedMembers((prev) =>
      prev.map((m) =>
        m.coworker_id === coworkerId
          ? { ...m, workspace_access: m.workspace_access === "rw" ? "ro" : "rw" }
          : m
      )
    );
  };

  const handleAddWorkspacePath = async (selectedPath: string) => {
    const cleaned = normalizeWorkspacePath(selectedPath);
    if (!cleaned) return;
    if (workspaces.some((w) => normalizeWorkspacePath(w.path) === cleaned)) {
      setPickerOpen(false);
      return;
    }
    setProbingPath(true);
    const isGitRepo = await probePathIsGitRepo(client, machineId, cleaned);
    setProbingPath(false);
    setWorkspaces((prev) => appendWorkspaceMountDraft(prev, cleaned, isGitRepo));
    setPickerOpen(false);
  };

  const setPrimaryWorkspace = (id: string) => {
    setWorkspaces((prev) => prev.map((w) => ({ ...w, is_primary: w.id === id })));
  };

  const toggleWorkspaceAccess = (id: string) => {
    setWorkspaces((prev) =>
      prev.map((w) =>
        w.id === id ? { ...w, access: w.access === "rw" ? "ro" : "rw" } : w
      )
    );
  };

  const toggleWorkspaceWorktree = (id: string) => {
    setWorkspaces((prev) =>
      prev.map((w) =>
        w.id === id && w.isGitRepo
          ? { ...w, gitWorktreeEnabled: !w.gitWorktreeEnabled }
          : w
      )
    );
  };

  const removeWorkspace = (id: string) => {
    setWorkspaces((prev) => {
      const next = prev.filter((w) => w.id !== id);
      if (next.length > 0 && !next.some((w) => w.is_primary)) {
        next[0] = { ...next[0]!, is_primary: true };
      }
      return next;
    });
  };

  const handleCreate = async () => {
    if (!title.trim()) {
      setError(t("newWorkroom.errTitleRequired"));
      return;
    }
    if (selectedMembers.length === 0) {
      setError(t("newWorkroom.errSelectMember"));
      return;
    }
    setSubmitting(true);
    setError("");
    const payload = buildCreateWorkroomPayload({
      title,
      goal,
      members: selectedMembers,
      leadCoworkerId: effectiveLeadId,
      workspaces,
    });
    const res = await dispatchSignedCoworkerAction<CreateWorkroomResponse>({
      client,
      vault,
      machineId,
      action: ActionCreateWorkroom,
      payload,
      onRequestUnlock,
    });
    setSubmitting(false);
    if (res.locked) return;
    if (!res.ok) {
      setError(res.error ?? t("newWorkroom.errCreate"));
      return;
    }
    if (res.payload) {
      onCreated(res.payload);
    }
    onClose();
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-overlay backdrop-blur-xs p-4"
      onClick={onClose}
    >
      <div
        role="dialog"
        aria-label={t("newWorkroom.title")}
        onClick={(e) => e.stopPropagation()}
        className="w-full max-w-2xl max-h-[90vh] rounded-2xl border border-line bg-surface shadow-2xl flex flex-col overflow-hidden"
      >
        {/* Header */}
        <div className="px-4 py-3 border-b border-line-subtle bg-surface-subtle flex items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <Users className="h-4 w-4 text-accent-text" />
            <h2 className="text-sm font-semibold text-fg">{t("newWorkroom.title")}</h2>
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label={t("newWorkroom.closeAria")}
            className="h-7 w-7 inline-flex items-center justify-center rounded-md text-fg-muted hover:bg-hover hover:text-fg"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        {/* Body */}
        <div className="flex-1 overflow-y-auto p-4 flex flex-col gap-4">
          {error && (
            <div
              role="alert"
              className="rounded-lg border border-danger-line bg-danger-subtle px-3 py-2 text-xs text-danger flex items-start gap-2"
            >
              <AlertTriangle className="h-3.5 w-3.5 shrink-0 mt-0.5" />
              <span>{error}</span>
            </div>
          )}

          {/* Title & Goal */}
          <div className="flex flex-col gap-3">
            <label className="flex flex-col gap-1">
              <span className="text-[11px] font-medium text-fg-secondary">
                {t("newWorkroom.fieldTitle")}
              </span>
              <input
                type="text"
                value={title}
                onChange={(e) => setTitle(e.target.value)}
                placeholder={t("newWorkroom.fieldTitlePlaceholder")}
                className="rounded-lg border border-line bg-input px-3 py-2 text-xs text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent-line"
              />
            </label>

            <label className="flex flex-col gap-1">
              <span className="text-[11px] font-medium text-fg-secondary">
                {t("newWorkroom.fieldGoal")}
              </span>
              <textarea
                value={goal}
                onChange={(e) => setGoal(e.target.value)}
                rows={3}
                placeholder={t("newWorkroom.fieldGoalPlaceholder")}
                className="rounded-lg border border-line bg-input px-3 py-2 text-xs text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent-line resize-y"
              />
            </label>
          </div>

          {/* Member Selector */}
          <section className="flex flex-col gap-2">
            <div className="flex items-center justify-between gap-2">
              <span className="text-xs font-semibold text-fg">
                {t("newWorkroom.selectCoworkers", { count: selectedMembers.length })}
              </span>
              {selectedMembers.length > 1 && effectiveLeadId && (
                <span className="inline-flex items-center gap-1 rounded-full border border-accent-line bg-accent-subtle px-2 py-0.5 text-[10.5px] font-medium text-accent-text">
                  <Star className="h-3 w-3 fill-current" />
                  <span>{t("workrooms.leadPrefix", { name: `@${effectiveLeadId}` })}</span>
                </span>
              )}
            </div>

            {coworkers.length === 0 ? (
              <div className="rounded-xl border border-dashed border-line bg-surface-subtle p-4 text-center text-xs text-fg-muted">
                {t("newWorkroom.noCoworkers")}
              </div>
            ) : (
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
                {coworkers.map((c) => {
                  const selected = selectedMembers.find((m) => m.coworker_id === c.id);
                  const isLead =
                    selectedMembers.length > 1 && effectiveLeadId === c.id;
                  const untrusted = c.trust_status !== "trusted";
                  const token = getCoworkerColorToken(c.color, c.id);

                  return (
                    <div
                      key={coworkerCompositeKey(c)}
                      data-testid={`workroom-member-option-${c.id}`}
                      className={`rounded-xl border p-2.5 flex items-center justify-between gap-2 transition ${
                        selected
                          ? "border-accent-line bg-accent-subtle/40"
                          : untrusted
                            ? "border-warning-line/60 bg-surface-subtle opacity-70"
                            : "border-line bg-canvas hover:bg-hover"
                      }`}
                    >
                      <button
                        type="button"
                        disabled={untrusted}
                        onClick={() => toggleMember(c)}
                        className="flex items-center gap-2 min-w-0 flex-1 text-left disabled:cursor-not-allowed"
                      >
                        <div
                          className={`h-7 w-7 rounded-lg border flex items-center justify-center text-xs font-semibold shrink-0 ${token.avatar}`}
                        >
                          {c.avatar?.trim() || getCoworkerInitials(c.name, c.id)}
                        </div>
                        <div className="min-w-0">
                          <div className="flex items-center gap-1">
                            <span className="text-xs font-medium text-fg truncate">
                              {c.name}
                            </span>
                            {selected && (
                              <Check className="h-3 w-3 text-accent-text shrink-0" />
                            )}
                          </div>
                          <div className="text-[10.5px] text-fg-muted truncate">
                            {c.runtime.cli} · {c.title}
                          </div>
                        </div>
                      </button>

                      {untrusted ? (
                        <span className="inline-flex items-center gap-1 rounded border border-warning-line bg-warning-subtle px-1.5 py-0.5 text-[10px] text-warning shrink-0">
                          <ShieldAlert className="h-2.5 w-2.5" />
                          {t("roster.needsTrust")}
                        </span>
                      ) : (
                        selected && (
                          <div className="flex items-center gap-1 shrink-0">
                            <button
                              type="button"
                              onClick={() => toggleMemberAccess(c.id)}
                              title={t("newWorkroom.toggleAccessTitle")}
                              className={`rounded border px-1.5 py-0.5 font-mono text-[10px] font-medium transition ${
                                selected.workspace_access === "rw"
                                  ? "border-info-line bg-info-subtle text-info"
                                  : "border-line bg-elevated text-fg-secondary"
                              }`}
                            >
                              {selected.workspace_access.toUpperCase()}
                            </button>
                            {selectedMembers.length > 1 && (
                              <button
                                type="button"
                                onClick={() => setLeadCoworkerId(c.id)}
                                title={
                                  isLead
                                    ? t("newWorkroom.roomLeadTitle")
                                    : t("newWorkroom.assignLeadTitle")
                                }
                                className={`inline-flex items-center gap-0.5 rounded border px-1.5 py-0.5 text-[10px] font-medium transition ${
                                  isLead
                                    ? "border-accent-line bg-accent-subtle text-accent-text"
                                    : "border-line bg-surface text-fg-muted hover:text-fg"
                                }`}
                              >
                                <Star
                                  className={`h-2.5 w-2.5 ${isLead ? "fill-current" : ""}`}
                                />
                                <span>
                                  {isLead ? t("rightRail.leadBadge") : t("newWorkroom.setLead")}
                                </span>
                              </button>
                            )}
                          </div>
                        )
                      )}
                    </div>
                  );
                })}
              </div>
            )}
          </section>

          {/* Optional Workspaces Mount List (0 / 1 / N) */}
          <section className="flex flex-col gap-2">
            <div className="flex items-center justify-between gap-2">
              <div>
                <h3 className="text-xs font-semibold text-fg">
                  {t("newWorkroom.workspacesHeading", { count: workspaces.length })}
                </h3>
                <p className="text-[11px] text-fg-muted">{t("newWorkroom.workspacesDesc")}</p>
              </div>
              <button
                type="button"
                onClick={() => setPickerOpen((o) => !o)}
                className="inline-flex items-center gap-1 rounded-lg border border-line bg-surface hover:bg-hover px-2.5 py-1.5 text-xs font-medium text-fg-secondary hover:text-fg transition shrink-0"
              >
                <FolderPlus className="h-3.5 w-3.5" />
                <span>{t("newWorkroom.mountDir")}</span>
              </button>
            </div>

            {probingPath && (
              <div className="flex items-center gap-1.5 text-[11px] text-fg-muted">
                <Loader2 className="h-3 w-3 animate-spin" />
                <span>{t("newWorkroom.checkingDir")}</span>
              </div>
            )}

            {pickerOpen && (
              <DirectoryPicker
                client={client}
                machineId={machineId}
                selectedPath={workspaces[workspaces.length - 1]?.path ?? ""}
                recentPaths={recentPaths}
                onSelectPath={(p) => void handleAddWorkspacePath(p)}
                onClose={() => setPickerOpen(false)}
              />
            )}

            {showSingleCwdHint && (
              <div
                data-testid="single-cwd-cli-hint"
                className="rounded-lg border border-info-line bg-info-subtle px-3 py-2 text-[11px] text-info flex items-start gap-2"
              >
                <Info className="h-3.5 w-3.5 shrink-0 mt-0.5" />
                <span>{t("newWorkroom.singleCwdHint")}</span>
              </div>
            )}

            {workspaces.length > 0 && (
              <div className="flex flex-col gap-2">
                {workspaces.map((ws) => (
                  <div
                    key={ws.id}
                    data-testid={`workspace-mount-${ws.id}`}
                    className="rounded-xl border border-line bg-canvas p-3 flex flex-col gap-2"
                  >
                    <div className="flex items-center justify-between gap-2">
                      <div className="flex items-center gap-2 min-w-0">
                        {ws.isGitRepo ? (
                          <FolderGit2 className="h-4 w-4 text-accent-text shrink-0" />
                        ) : (
                          <Folder className="h-4 w-4 text-fg-muted shrink-0" />
                        )}
                        <div className="min-w-0">
                          <div className="flex items-center gap-1.5">
                            <span className="text-xs font-medium text-fg truncate">
                              {ws.label}
                            </span>
                            {ws.is_primary && (
                              <span className="rounded border border-accent-line bg-accent-subtle px-1.5 py-0.5 text-[10px] font-medium text-accent-text">
                                {t("rightRail.primaryBadge")}
                              </span>
                            )}
                          </div>
                          <div
                            title={ws.path}
                            className="font-mono text-[10.5px] text-fg-muted truncate"
                          >
                            {shortenPathLabel(ws.path)}
                          </div>
                        </div>
                      </div>

                      <div className="flex items-center gap-1.5 shrink-0">
                        {!ws.is_primary && (
                          <button
                            type="button"
                            onClick={() => setPrimaryWorkspace(ws.id)}
                            className="rounded border border-line bg-surface hover:bg-hover px-1.5 py-0.5 text-[10px] text-fg-secondary"
                          >
                            {t("newWorkroom.setPrimary")}
                          </button>
                        )}
                        <button
                          type="button"
                          onClick={() => toggleWorkspaceAccess(ws.id)}
                          className={`rounded border px-1.5 py-0.5 font-mono text-[10px] font-medium ${
                            ws.access === "rw"
                              ? "border-info-line bg-info-subtle text-info"
                              : "border-line bg-elevated text-fg-secondary"
                          }`}
                        >
                          {ws.access.toUpperCase()}
                        </button>
                        <button
                          type="button"
                          onClick={() => removeWorkspace(ws.id)}
                          aria-label={t("newWorkroom.removeWorkspaceAria", { label: ws.label })}
                          className="h-6 w-6 inline-flex items-center justify-center rounded text-fg-muted hover:text-danger hover:bg-danger-subtle transition"
                        >
                          <Trash2 className="h-3.5 w-3.5" />
                        </button>
                      </div>
                    </div>

                    {/* Optional Git Worktree toggle — shown ONLY on Git repos, default unchecked */}
                    {ws.isGitRepo && (
                      <div className="flex flex-wrap items-center justify-between gap-2 pt-1.5 border-t border-line-subtle">
                        <label className="inline-flex items-center gap-2 text-[11px] text-fg-secondary cursor-pointer">
                          <input
                            type="checkbox"
                            checked={ws.gitWorktreeEnabled}
                            onChange={() => toggleWorkspaceWorktree(ws.id)}
                            className="rounded border-line accent-accent"
                          />
                          <GitBranch className="h-3 w-3 text-fg-muted" />
                          <span>{t("newWorkroom.isolateWorktree")}</span>
                        </label>

                        {ws.gitWorktreeEnabled && (
                          <input
                            type="text"
                            value={ws.gitBaseRef}
                            onChange={(e) =>
                              setWorkspaces((prev) =>
                                prev.map((item) =>
                                  item.id === ws.id
                                    ? { ...item, gitBaseRef: e.target.value }
                                    : item
                                )
                              )
                            }
                            placeholder={t("newWorkroom.baseRefPlaceholder")}
                            className="rounded-md border border-line bg-input px-2 py-1 font-mono text-[11px] text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent-line w-44"
                          />
                        )}
                      </div>
                    )}
                  </div>
                ))}
              </div>
            )}
          </section>
        </div>

        {/* Footer */}
        <div className="px-4 py-3 border-t border-line-subtle bg-surface-subtle flex items-center justify-end gap-2">
          <button
            type="button"
            onClick={onClose}
            className="rounded-lg border border-line bg-surface px-3 py-1.5 text-xs font-medium text-fg-secondary hover:bg-hover transition"
          >
            {t("common.cancel")}
          </button>
          <button
            type="button"
            disabled={submitting}
            onClick={() => void handleCreate()}
            className="inline-flex items-center gap-1.5 rounded-lg bg-accent hover:bg-accent-hover px-3.5 py-1.5 text-xs font-medium text-accent-fg disabled:opacity-50 transition"
          >
            {submitting ? (
              <Loader2 className="h-3.5 w-3.5 animate-spin" />
            ) : (
              <Plus className="h-3.5 w-3.5" />
            )}
            <span>{t("newWorkroom.create")}</span>
          </button>
        </div>
      </div>
    </div>
  );
}
