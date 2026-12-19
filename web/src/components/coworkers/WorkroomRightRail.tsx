import React, { useEffect, useMemo, useState } from "react";
import {
  AlertTriangle,
  Folder,
  FolderGit2,
  FolderOpen,
  GitBranch,
  GitCompareArrows,
  Loader2,
  Pause,
  Play,
  RefreshCw,
  Square,
  Star,
  UserMinus,
  UserPlus,
  Users,
} from "lucide-react";
import {
  ActionAbortWorkroomMember,
  ActionInviteWorkroomMember,
  ActionPauseWorkroom,
  ActionRefreshWorkroomMember,
  ActionRemoveWorkroomMember,
  ActionResumeWorkroom,
  ActionSetWorkroomLead,
  type CoworkerSummary,
  type HydraClient,
  type VaultKeyManager,
  type WorkroomActionResponse,
  type WorkroomMember,
  type WorkroomMessage,
  type WorkroomSummary,
  type WorkroomWorkspaceMount,
} from "@hydra/protocol";
import { getAddressedMembersForMessage } from "./roomFeedHelpers.js";
import {
  coworkerCompositeKey,
  dispatchSignedCoworkerAction,
  formatCoworkerScopeLabel,
  formatWorkroomMemberStatus,
  getCoworkerColorToken,
  getCoworkerInitials,
  shortenPathLabel,
  workroomMemberStatusDotClass,
} from "./coworkerUtils.js";
import { useTranslation } from "../../i18n/index.js";

export function getInvitableCoworkers(
  available: ReadonlyArray<CoworkerSummary>,
  currentMembers: ReadonlyArray<Pick<WorkroomMember, "coworker_id">>
): CoworkerSummary[] {
  const existing = new Set(currentMembers.map((m) => m.coworker_id));
  return available.filter(
    (c) => c.trust_status === "trusted" && !existing.has(c.id)
  );
}

export function computeMemberUnreadCount(
  room: WorkroomSummary,
  member: WorkroomMember,
  messages?: ReadonlyArray<WorkroomMessage>
): number {
  const fromMessages = (messages ?? []).reduce((acc, msg) => {
    if (msg.id <= member.last_read_msg_id) return acc;
    const targets = getAddressedMembersForMessage(msg, room);
    return targets.some((t) => t.coworker_id === member.coworker_id) ? acc + 1 : acc;
  }, 0);
  return Math.max(member.unread_count ?? 0, fromMessages);
}

export interface WorkroomRightRailProps {
  client: HydraClient;
  vault: VaultKeyManager;
  machineId: string;
  workroom: WorkroomSummary;
  messages?: ReadonlyArray<WorkroomMessage>;
  availableCoworkers: ReadonlyArray<CoworkerSummary>;
  onInspectMember: (member: WorkroomMember) => void;
  onWorkroomUpdated?: (room: WorkroomSummary) => void;
  onBrowseWorkspace?: (mount: WorkroomWorkspaceMount) => void;
  onOpenWorkspaceDiff?: (mount: WorkroomWorkspaceMount) => void;
  onRequestUnlock: () => void;
}

export function WorkroomRightRail({
  client,
  vault,
  machineId,
  workroom,
  messages,
  availableCoworkers,
  onInspectMember,
  onWorkroomUpdated,
  onBrowseWorkspace,
  onOpenWorkspaceDiff,
  onRequestUnlock,
}: WorkroomRightRailProps) {
  const { t, locale } = useTranslation();
  const [inviteOpen, setInviteOpen] = useState(false);
  const [inviteId, setInviteId] = useState("");
  const [inviteAccess, setInviteAccess] = useState<"rw" | "ro">("rw");
  const [busyKey, setBusyKey] = useState<string | null>(null);
  const [error, setError] = useState("");

  useEffect(() => {
    setInviteOpen(false);
    setInviteId("");
    setError("");
  }, [workroom.id]);

  const invitable = useMemo(
    () => getInvitableCoworkers(availableCoworkers, workroom.members),
    [availableCoworkers, workroom.members]
  );

  const isArchived = workroom.status === "archived";

  const runAction = async (
    key: string,
    action: string,
    payload: unknown
  ): Promise<boolean> => {
    setBusyKey(key);
    setError("");
    const res = await dispatchSignedCoworkerAction<WorkroomActionResponse>({
      client,
      vault,
      machineId,
      action,
      payload,
      onRequestUnlock,
    });
    setBusyKey(null);
    if (res.locked) return false;
    if (!res.ok) {
      setError(res.error ?? t("coworkers.errActionFailed", { action }));
      return false;
    }
    if (res.payload?.workroom) {
      onWorkroomUpdated?.(res.payload.workroom);
    }
    return true;
  };

  const handleInvite = async () => {
    const selected =
      invitable.find((c) => coworkerCompositeKey(c) === inviteId) ?? invitable[0];
    if (!selected) return;
    const accessMap =
      workroom.workspaces.length > 0
        ? Object.fromEntries(workroom.workspaces.map((ws) => [ws.id, inviteAccess]))
        : undefined;
    const ok = await runAction("invite", ActionInviteWorkroomMember, {
      room_id: workroom.id,
      coworker_id: selected.id,
      scope_root: selected.scope_root || undefined,
      workspace_access: accessMap,
    });
    if (ok) {
      setInviteOpen(false);
      setInviteId("");
    }
  };

  return (
    <aside
      aria-label={t("rightRail.aria")}
      className="flex flex-col gap-3 rounded-2xl border border-line bg-surface p-3.5 h-full overflow-y-auto"
    >
      {error && (
        <div
          role="alert"
          className="rounded-lg border border-danger-line bg-danger-subtle px-2.5 py-2 text-[11px] text-danger flex items-start gap-1.5"
        >
          <AlertTriangle className="h-3.5 w-3.5 shrink-0 mt-0.5" />
          <span>{error}</span>
        </div>
      )}

      {/* Members Section */}
      <section className="flex flex-col gap-2">
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-1.5">
            <Users className="h-3.5 w-3.5 text-accent-text" />
            <h3 className="text-xs font-semibold text-fg">
              {t("rightRail.members", { count: workroom.members.length })}
            </h3>
          </div>
          {!isArchived && (
            <button
              type="button"
              onClick={() => setInviteOpen((o) => !o)}
              className="inline-flex items-center gap-1 rounded-md border border-line bg-canvas hover:bg-hover px-2 py-1 text-[11px] font-medium text-fg-secondary hover:text-fg transition"
            >
              <UserPlus className="h-3 w-3" />
              <span>{t("rightRail.inviteCoworker")}</span>
            </button>
          )}
        </div>

        {/* Inline Invite Picker */}
        {inviteOpen && !isArchived && (
          <div className="rounded-xl border border-line bg-canvas p-2.5 flex flex-col gap-2">
            {invitable.length === 0 ? (
              <p className="text-[11px] text-fg-muted">{t("rightRail.allInvited")}</p>
            ) : (
              <>
                <select
                  aria-label={t("rightRail.selectInviteAria")}
                  value={
                    inviteId &&
                    invitable.some((c) => coworkerCompositeKey(c) === inviteId)
                      ? inviteId
                      : invitable[0]
                        ? coworkerCompositeKey(invitable[0])
                        : ""
                  }
                  onChange={(e) => setInviteId(e.target.value)}
                  className="w-full rounded-lg border border-line bg-input px-2 py-1.5 text-xs text-fg focus:outline-none focus:border-accent-line"
                >
                  {invitable.map((c) => {
                    const key = coworkerCompositeKey(c);
                    const scopeSuffix = c.scope_root
                      ? ` [${formatCoworkerScopeLabel(c.scope_root, locale)}]`
                      : "";
                    return (
                      <option key={key} value={key}>
                        {c.name} (@{c.id}){scopeSuffix} · {c.runtime.cli}
                      </option>
                    );
                  })}
                </select>
                <div className="flex items-center justify-between gap-2">
                  <button
                    type="button"
                    onClick={() =>
                      setInviteAccess((prev) => (prev === "rw" ? "ro" : "rw"))
                    }
                    className={`rounded-md border px-2 py-1 font-mono text-[10.5px] font-medium ${
                      inviteAccess === "rw"
                        ? "border-info-line bg-info-subtle text-info"
                        : "border-line bg-elevated text-fg-secondary"
                    }`}
                  >
                    {t("rightRail.accessLabel", { mode: inviteAccess.toUpperCase() })}
                  </button>
                  <button
                    type="button"
                    disabled={busyKey === "invite"}
                    onClick={() => void handleInvite()}
                    className="inline-flex items-center gap-1 rounded-lg bg-accent hover:bg-accent-hover px-2.5 py-1 text-xs font-medium text-accent-fg disabled:opacity-50"
                  >
                    {busyKey === "invite" && (
                      <Loader2 className="h-3 w-3 animate-spin" />
                    )}
                    <span>{t("rightRail.addBtn")}</span>
                  </button>
                </div>
              </>
            )}
          </div>
        )}

        {/* Member List */}
        <div className="flex flex-col gap-2">
          {workroom.members.map((member) => {
            const isLead = workroom.lead_coworker_id === member.coworker_id;
            const token = getCoworkerColorToken(member.color, member.coworker_id);
            const isActiveRun =
              member.status === "running" || member.status === "waiting_input";
            const unreadCount = computeMemberUnreadCount(workroom, member, messages);
            const memberStatusLabel = formatWorkroomMemberStatus(member.status, locale);

            return (
              <div
                key={member.coworker_id}
                data-testid={`rail-member-${member.coworker_id}`}
                className="rounded-xl border border-line bg-canvas p-2.5 flex flex-col gap-2"
              >
                <div className="flex items-start justify-between gap-2">
                  <button
                    type="button"
                    onClick={() => onInspectMember(member)}
                    className="flex items-center gap-2 min-w-0 flex-1 text-left group"
                  >
                    <div className="relative shrink-0">
                      <div
                        className={`h-8 w-8 rounded-lg border flex items-center justify-center text-xs font-semibold ${token.avatar}`}
                      >
                        {member.avatar?.trim() ||
                          getCoworkerInitials(member.display_name, member.coworker_id)}
                      </div>
                      <span
                        title={t("rightRail.statusTitle", { status: memberStatusLabel })}
                        data-testid={`member-status-dot-${member.coworker_id}`}
                        className={`absolute -bottom-0.5 -right-0.5 h-2.5 w-2.5 rounded-full ring-2 ring-canvas ${workroomMemberStatusDotClass(
                          member.status
                        )}`}
                      />
                    </div>

                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-1 min-w-0">
                        <span className="text-xs font-semibold text-fg group-hover:text-accent-text truncate transition">
                          {member.display_name}
                        </span>
                        {isLead && (
                          <span
                            data-testid={`lead-badge-${member.coworker_id}`}
                            className="inline-flex items-center gap-0.5 rounded border border-accent-line bg-accent-subtle px-1 py-0.25 text-[9.5px] font-medium text-accent-text shrink-0"
                          >
                            <Star className="h-2.5 w-2.5 fill-current" />
                            <span>{t("rightRail.leadBadge")}</span>
                          </span>
                        )}
                      </div>
                      <div className="flex items-center gap-1.5 text-[10.5px] text-fg-muted truncate">
                        <span className="truncate">
                          @{member.coworker_id} · {memberStatusLabel}
                        </span>
                        {unreadCount > 0 && (
                          <span
                            data-testid={`member-unread-badge-${member.coworker_id}`}
                            className="shrink-0 rounded-full border border-warning-line bg-warning-subtle px-1.5 py-0.25 text-[9.5px] font-medium text-warning tabular-nums"
                          >
                            {isActiveRun
                              ? t("rightRail.queuedBadge", { count: unreadCount })
                              : t("rightRail.unreadBadge", { count: unreadCount })}
                          </span>
                        )}
                      </div>
                    </div>
                  </button>

                  {(() => {
                    const accessValues = member.workspace_access
                      ? Object.values(member.workspace_access)
                      : [];
                    const isRO =
                      accessValues.length > 0 && accessValues.every((v) => v === "ro");
                    const label = isRO ? "RO" : "RW";
                    return (
                      <span
                        className={`rounded border px-1.5 py-0.5 font-mono text-[10px] font-medium shrink-0 ${
                          !isRO
                            ? "border-info-line bg-info-subtle text-info"
                            : "border-line bg-elevated text-fg-secondary"
                        }`}
                      >
                        {label}
                      </span>
                    );
                  })()}
                </div>

                {member.last_error && (
                  <div className="rounded-md border border-danger-line bg-danger-subtle px-2 py-1 text-[10.5px] text-danger line-clamp-2">
                    {member.last_error}
                  </div>
                )}

                {!isArchived && (
                  <div className="flex flex-wrap items-center gap-1 pt-1 border-t border-line-subtle">
                    <button
                      type="button"
                      disabled={busyKey !== null}
                      onClick={() =>
                        void runAction(
                          `refresh-${member.coworker_id}`,
                          ActionRefreshWorkroomMember,
                          { room_id: workroom.id, coworker_id: member.coworker_id }
                        )
                      }
                      title={t("rightRail.refreshContextTitle")}
                      className="inline-flex items-center gap-1 rounded-md border border-line-subtle bg-surface hover:bg-hover px-1.5 py-0.5 text-[10px] text-fg-secondary hover:text-fg disabled:opacity-50"
                    >
                      <RefreshCw className="h-2.5 w-2.5" />
                      <span>{t("rightRail.refreshContext")}</span>
                    </button>

                    {isActiveRun && (
                      <button
                        type="button"
                        disabled={busyKey !== null}
                        onClick={() =>
                          void runAction(
                            `abort-${member.coworker_id}`,
                            ActionAbortWorkroomMember,
                            { room_id: workroom.id, coworker_id: member.coworker_id }
                          )
                        }
                        title={t("rightRail.abortTitle")}
                        className="inline-flex items-center gap-1 rounded-md border border-danger-line bg-danger-subtle px-1.5 py-0.5 text-[10px] font-medium text-danger disabled:opacity-50"
                      >
                        <Square className="h-2.5 w-2.5" />
                        <span>{t("rightRail.abort")}</span>
                      </button>
                    )}

                    {!isLead && workroom.members.length > 1 && (
                      <button
                        type="button"
                        disabled={busyKey !== null}
                        onClick={() =>
                          void runAction(
                            `lead-${member.coworker_id}`,
                            ActionSetWorkroomLead,
                            { room_id: workroom.id, lead_coworker_id: member.coworker_id }
                          )
                        }
                        title={t("rightRail.makeLeadTitle")}
                        className="inline-flex items-center gap-1 rounded-md border border-line-subtle bg-surface hover:bg-hover px-1.5 py-0.5 text-[10px] text-fg-secondary hover:text-fg disabled:opacity-50"
                      >
                        <Star className="h-2.5 w-2.5" />
                        <span>{t("rightRail.makeLead")}</span>
                      </button>
                    )}

                    {workroom.members.length > 1 && (
                      <button
                        type="button"
                        disabled={busyKey !== null}
                        onClick={() =>
                          void runAction(
                            `remove-${member.coworker_id}`,
                            ActionRemoveWorkroomMember,
                            { room_id: workroom.id, coworker_id: member.coworker_id }
                          )
                        }
                        title={t("rightRail.removeMemberTitle", { name: member.display_name })}
                        aria-label={t("rightRail.removeMemberTitle", { name: member.display_name })}
                        className="ml-auto inline-flex items-center gap-1 rounded-md border border-line-subtle bg-surface hover:bg-danger-subtle hover:border-danger-line hover:text-danger px-1.5 py-0.5 text-[10px] text-fg-muted disabled:opacity-50"
                      >
                        <UserMinus className="h-2.5 w-2.5" />
                        <span>{t("rightRail.remove")}</span>
                      </button>
                    )}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      </section>

      {/* Workspaces Section (0 / 1 / N) */}
      <section className="flex flex-col gap-2 pt-2 border-t border-line-subtle">
        <div className="flex items-center justify-between gap-2">
          <h3 className="text-xs font-semibold text-fg">
            {t("rightRail.workspaces", { count: workroom.workspaces.length })}
          </h3>
        </div>

        {workroom.workspaces.length === 0 ? (
          <div className="rounded-xl border border-dashed border-line bg-surface-subtle px-3 py-4 text-center text-[11px] text-fg-muted">
            {t("rightRail.noWorkspaces")}
          </div>
        ) : (
          <div className="flex flex-col gap-2">
            {workroom.workspaces.map((mount) => {
              const hasWorktree = Boolean(mount.git_worktree?.enabled);
              return (
                <div
                  key={mount.id}
                  data-testid={`rail-workspace-${mount.id}`}
                  className="rounded-xl border border-line bg-canvas p-2.5 flex flex-col gap-2"
                >
                  <div className="flex items-start justify-between gap-2">
                    <div className="flex items-start gap-2 min-w-0">
                      {hasWorktree ? (
                        <FolderGit2 className="h-4 w-4 text-accent-text shrink-0 mt-0.5" />
                      ) : (
                        <Folder className="h-4 w-4 text-fg-muted shrink-0 mt-0.5" />
                      )}
                      <div className="min-w-0">
                        <div className="flex items-center gap-1.5">
                          <span className="text-xs font-medium text-fg truncate">
                            {mount.label}
                          </span>
                          {mount.is_primary && (
                            <span className="rounded border border-accent-line bg-accent-subtle px-1 py-0.25 text-[9.5px] font-medium text-accent-text">
                              {t("rightRail.primaryBadge")}
                            </span>
                          )}
                        </div>
                        <div
                          title={mount.path}
                          className="font-mono text-[10px] text-fg-muted truncate"
                        >
                          {shortenPathLabel(mount.path)}
                        </div>
                      </div>
                    </div>

                    <span
                      className={`rounded border px-1.5 py-0.5 font-mono text-[10px] font-medium shrink-0 ${
                        mount.access === "rw"
                          ? "border-info-line bg-info-subtle text-info"
                          : "border-line bg-elevated text-fg-secondary"
                      }`}
                    >
                      {mount.access.toUpperCase()}
                    </span>
                  </div>

                  {hasWorktree && (
                    <div className="flex items-center gap-1 rounded-md border border-accent-line bg-accent-subtle/50 px-2 py-1 font-mono text-[10px] text-accent-text">
                      <GitBranch className="h-3 w-3 shrink-0" />
                      <span className="truncate">
                        {mount.git_worktree?.branch || "worktree"}
                      </span>
                    </div>
                  )}

                  {(onBrowseWorkspace || onOpenWorkspaceDiff) && (
                    <div className="flex items-center gap-1.5 pt-1 border-t border-line-subtle">
                      {onBrowseWorkspace && (
                        <button
                          type="button"
                          onClick={() => onBrowseWorkspace(mount)}
                          className="flex-1 inline-flex items-center justify-center gap-1 rounded-md border border-line bg-surface hover:bg-hover px-2 py-1 text-[11px] font-medium text-fg-secondary hover:text-fg transition"
                        >
                          <FolderOpen className="h-3 w-3" />
                          <span>{t("rightRail.browseFiles")}</span>
                        </button>
                      )}
                      {onOpenWorkspaceDiff && (
                        <button
                          type="button"
                          onClick={() => onOpenWorkspaceDiff(mount)}
                          className="flex-1 inline-flex items-center justify-center gap-1 rounded-md border border-line bg-surface hover:bg-hover px-2 py-1 text-[11px] font-medium text-fg-secondary hover:text-fg transition"
                        >
                          <GitCompareArrows className="h-3 w-3" />
                          <span>{t("rightRail.gitDiff")}</span>
                        </button>
                      )}
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        )}
      </section>

      {/* Room Controls Footer */}
      {!isArchived && (
        <section className="mt-auto pt-2 border-t border-line-subtle flex items-center justify-between gap-2 text-[11px] text-fg-muted">
          <span className="font-mono">
            {t("rightRail.turnsLabel", {
              current: workroom.autonomous_turns_since_owner,
              max: workroom.max_autonomous_turns,
            })}
          </span>
          {workroom.status === "paused" ? (
            <button
              type="button"
              disabled={busyKey !== null}
              onClick={() =>
                void runAction("resume-room", ActionResumeWorkroom, {
                  room_id: workroom.id,
                })
              }
              className="inline-flex items-center gap-1 rounded-md border border-line bg-surface hover:bg-hover px-2 py-1 text-[11px] font-medium text-fg-secondary hover:text-fg disabled:opacity-50"
            >
              <Play className="h-3 w-3" />
              <span>{t("workroom.action.resume")}</span>
            </button>
          ) : (
            <button
              type="button"
              disabled={busyKey !== null}
              onClick={() =>
                void runAction("pause-room", ActionPauseWorkroom, {
                  room_id: workroom.id,
                })
              }
              className="inline-flex items-center gap-1 rounded-md border border-line bg-surface hover:bg-hover px-2 py-1 text-[11px] font-medium text-fg-secondary hover:text-fg disabled:opacity-50"
            >
              <Pause className="h-3 w-3" />
              <span>{t("workroom.action.pause")}</span>
            </button>
          )}
        </section>
      )}
    </aside>
  );
}
