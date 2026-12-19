import React from "react";
import { AlertTriangle, MessageSquare, Plus, Star, Users } from "lucide-react";
import type { WorkroomSummary } from "@hydra/protocol";
import {
  formatRelativeTime,
  formatWorkroomMemberStatus,
  getCoworkerColorToken,
  getCoworkerInitials,
  groupWorkroomsByAttention,
  workroomStatusBadgeClass,
} from "./coworkerUtils.js";
import { useTranslation, type MessageKey } from "../../i18n/index.js";

const WORKROOM_STATUS_KEYS: Record<string, MessageKey> = {
  active: "workrooms.status.active",
  paused: "workrooms.status.paused",
  completed: "workrooms.status.completed",
  archived: "workrooms.status.archived",
};

export interface WorkroomsListRailProps {
  workrooms: ReadonlyArray<WorkroomSummary>;
  groupedWorkrooms: ReturnType<typeof groupWorkroomsByAttention>;
  selectedWorkroomId: string | null;
  writesDisabled: boolean;
  onSelectWorkroom: (roomId: string) => void;
  onNewWorkroom: () => void;
}

export function WorkroomsListRail({
  workrooms,
  groupedWorkrooms,
  selectedWorkroomId,
  writesDisabled,
  onSelectWorkroom,
  onNewWorkroom,
}: WorkroomsListRailProps) {
  const { t, locale } = useTranslation();

  const renderWorkroomCard = (room: WorkroomSummary) => {
    const isSelected = room.id === selectedWorkroomId;
    const leadMember = room.lead_coworker_id
      ? room.members.find((m) => m.coworker_id === room.lead_coworker_id)
      : null;

    return (
      <button
        key={room.id}
        type="button"
        data-testid={`workroom-item-${room.id}`}
        onClick={() => onSelectWorkroom(room.id)}
        className={`w-full text-left rounded-xl border p-2.5 transition space-y-1.5 ${
          isSelected
            ? "border-accent-line bg-active text-fg"
            : room.needs_owner_attention && room.status !== "archived"
              ? "border-warning-line bg-warning-subtle/40 hover:bg-warning-subtle/70 text-fg"
              : "border-line-subtle bg-surface hover:bg-hover text-fg-secondary"
        }`}
      >
        <div className="flex items-start justify-between gap-1.5">
          <div className="flex items-center gap-1.5 min-w-0">
            <span
              aria-hidden="true"
              className={`h-2 w-2 rounded-full shrink-0 ${
                room.needs_owner_attention && room.status !== "archived"
                  ? "bg-warning-solid animate-pulse"
                  : room.status === "active"
                    ? "bg-info-solid"
                    : room.status === "completed"
                      ? "bg-success-solid"
                      : "bg-fg-faint"
              }`}
            />
            <span className="text-xs font-semibold truncate">{room.title}</span>
          </div>
          <span className="text-[10px] tabular-nums text-fg-muted shrink-0">
            {formatRelativeTime(room.updated_at || room.created_at, Date.now(), locale)}
          </span>
        </div>

        <div className="flex flex-wrap items-center gap-1">
          {leadMember && (
            <span className="inline-flex items-center gap-0.5 rounded border border-warning-line bg-warning-subtle px-1.5 py-0.25 text-[10px] font-medium text-warning">
              <Star className="h-2.5 w-2.5 fill-current" />
              <span>
                {t("workrooms.leadPrefix", {
                  name: leadMember.display_name || leadMember.coworker_id,
                })}
              </span>
            </span>
          )}
          <span
            className={`inline-flex items-center rounded border px-1.5 py-0.25 text-[10px] font-medium ${workroomStatusBadgeClass(
              room.status,
              room.needs_owner_attention
            )}`}
          >
            {room.needs_owner_attention && room.status !== "archived"
              ? t("workrooms.group.needsBoss")
              : Object.hasOwn(WORKROOM_STATUS_KEYS, room.status)
                ? t(WORKROOM_STATUS_KEYS[room.status]!)
                : room.status}
          </span>
        </div>

        <div className="flex items-center justify-between gap-2 pt-0.5">
          <div className="flex items-center -space-x-1 overflow-hidden">
            {room.members.slice(0, 5).map((m) => {
              const token = getCoworkerColorToken(m.color, m.coworker_id);
              return (
                <span
                  key={m.coworker_id}
                  title={t("workrooms.memberTooltip", {
                    name: m.display_name || m.coworker_id,
                    status: formatWorkroomMemberStatus(m.status, locale),
                  })}
                  className={`inline-flex h-5 w-5 items-center justify-center rounded-full border text-[9px] font-semibold ${token.avatar}`}
                >
                  {m.avatar || getCoworkerInitials(m.display_name, m.coworker_id)}
                </span>
              );
            })}
            {room.members.length > 5 && (
              <span className="inline-flex h-5 w-5 items-center justify-center rounded-full border border-line bg-elevated text-[9px] font-medium text-fg-muted">
                +{room.members.length - 5}
              </span>
            )}
          </div>
          <span className="inline-flex items-center gap-1 text-[10px] text-fg-muted tabular-nums">
            <MessageSquare className="h-2.5 w-2.5" />
            {room.message_count}
          </span>
        </div>
      </button>
    );
  };

  return (
    <div className="flex flex-col h-full">
      <div className="flex items-center justify-between px-3 py-2.5 border-b border-line-subtle shrink-0">
        <span className="text-[11px] font-semibold uppercase tracking-wider text-fg-muted">
          {t("workrooms.listHeader", { count: workrooms.length })}
        </span>
        <button
          type="button"
          onClick={onNewWorkroom}
          disabled={writesDisabled}
          className="inline-flex items-center gap-1 rounded-md border border-line bg-surface hover:bg-hover disabled:opacity-40 px-2 py-1 text-[11px] font-medium text-fg transition"
        >
          <Plus className="h-3 w-3" />
          <span>{t("workrooms.newShort")}</span>
        </button>
      </div>

      <div className="flex-1 overflow-y-auto p-2.5 space-y-4">
        {workrooms.length === 0 ? (
          <div className="rounded-xl border border-dashed border-line bg-surface p-4 text-center space-y-2">
            <Users className="h-5 w-5 text-fg-muted mx-auto" />
            <p className="text-xs font-medium text-fg">{t("workrooms.emptyTitle")}</p>
            <p className="text-[11px] text-fg-muted">{t("workrooms.emptyDesc")}</p>
            <button
              type="button"
              onClick={onNewWorkroom}
              disabled={writesDisabled}
              className="inline-flex items-center gap-1.5 rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 px-3 py-1.5 text-xs font-medium text-accent-fg transition"
            >
              <Plus className="h-3.5 w-3.5" />
              <span>{t("coworkers.newWorkroom")}</span>
            </button>
          </div>
        ) : (
          <>
            {groupedWorkrooms.needsBoss.length > 0 && (
              <section
                aria-label={t("workrooms.group.needsBossAria")}
                data-testid="workroom-group-needs-boss"
                className="space-y-1.5"
              >
                <div className="px-1 flex items-center justify-between text-[10.5px] font-semibold uppercase tracking-wider text-warning">
                  <span className="inline-flex items-center gap-1">
                    <AlertTriangle className="h-3 w-3" />
                    <span>{t("workrooms.group.needsBoss")}</span>
                  </span>
                  <span className="tabular-nums">{groupedWorkrooms.needsBoss.length}</span>
                </div>
                <div className="space-y-1.5">
                  {groupedWorkrooms.needsBoss.map(renderWorkroomCard)}
                </div>
              </section>
            )}

            {groupedWorkrooms.active.length > 0 && (
              <section
                aria-label={t("workrooms.group.activeAria")}
                data-testid="workroom-group-active"
                className="space-y-1.5"
              >
                <div className="px-1 flex items-center justify-between text-[10.5px] font-semibold uppercase tracking-wider text-fg-muted">
                  <span>{t("workrooms.group.active")}</span>
                  <span className="tabular-nums">{groupedWorkrooms.active.length}</span>
                </div>
                <div className="space-y-1.5">
                  {groupedWorkrooms.active.map(renderWorkroomCard)}
                </div>
              </section>
            )}

            {groupedWorkrooms.pausedArchived.length > 0 && (
              <section
                aria-label={t("workrooms.group.archivedAria")}
                data-testid="workroom-group-archived"
                className="space-y-1.5"
              >
                <div className="px-1 flex items-center justify-between text-[10.5px] font-semibold uppercase tracking-wider text-fg-muted">
                  <span>{t("workrooms.group.archived")}</span>
                  <span className="tabular-nums">{groupedWorkrooms.pausedArchived.length}</span>
                </div>
                <div className="space-y-1.5 opacity-80">
                  {groupedWorkrooms.pausedArchived.map(renderWorkroomCard)}
                </div>
              </section>
            )}
          </>
        )}
      </div>
    </div>
  );
}
