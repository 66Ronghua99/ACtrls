import React from "react";
import {
  Archive,
  ChevronDown,
  ChevronRight,
  GitBranch,
  Layers,
  Pause,
  Play,
  Plus,
  XCircle,
} from "lucide-react";
import {
  ActionApproveTaskGroup,
  ActionArchiveTaskGroup,
  ActionCancelTaskGroup,
  ActionUpdateTaskGroup,
  type TaskGroupSummary,
  type TaskSummary,
} from "@hydra/protocol";
import {
  formatTaskGroupContext,
  formatTaskGroupStatus,
  hasNonTerminalGroupTasks,
  taskGroupStatusBadgeClass,
} from "./tasksUtils.js";
import { useTranslation } from "../../i18n/index.js";

export interface TaskGroupCardProps {
  group: TaskGroupSummary;
  tasks: TaskSummary[];
  collapsed: boolean;
  busyAction: boolean;
  confirmingCancel?: boolean;
  onConfirmCancelChange?: (confirming: boolean) => void;
  onToggleCollapse: () => void;
  onSignedAction: (action: string, payload: unknown) => void | Promise<void>;
  onAddTask?: () => void;
  renderTasks: (tasks: TaskSummary[]) => React.ReactNode;
}

export function TaskGroupCard({
  group,
  tasks,
  collapsed,
  busyAction,
  confirmingCancel = false,
  onConfirmCancelChange,
  onToggleCollapse,
  onSignedAction,
  onAddTask,
  renderTasks,
}: TaskGroupCardProps) {
  const { t, locale } = useTranslation();
  const { branchLabel, otherChips } = formatTaskGroupContext(group.context);
  const completed = group.counts.completed ?? 0;
  const total = group.counts.total ?? tasks.length;
  const running = (group.counts.running ?? 0) + (group.counts.gate_checking ?? 0);
  const needsYou = group.counts.needs_you ?? 0;
  const failed = group.counts.failed ?? 0;
  const pct = total > 0 ? Math.min(100, Math.round((completed / total) * 100)) : 0;
  const archiveBlocked = hasNonTerminalGroupTasks(group.counts);

  return (
    <div
      data-testid={`task-group-card-${group.id}`}
      className="rounded-xl border border-line bg-surface overflow-hidden"
    >
      <div className="px-2.5 py-1.5 sm:px-3 sm:py-2 space-y-1.5 bg-surface-subtle">
        <div className="flex flex-col sm:flex-row sm:items-center sm:justify-between gap-1.5 sm:gap-2">
          <button
            type="button"
            aria-expanded={!collapsed}
            title={`${group.title} (${group.id})`}
            onClick={onToggleCollapse}
            className="w-full sm:w-auto sm:flex-1 min-w-0 overflow-hidden flex items-center gap-1.5 text-left"
          >
            {collapsed ? (
              <ChevronRight className="h-3.5 w-3.5 text-fg-muted shrink-0" />
            ) : (
              <ChevronDown className="h-3.5 w-3.5 text-fg-muted shrink-0" />
            )}
            <Layers className="h-3.5 w-3.5 text-accent-text shrink-0" />
            <span className="text-xs font-semibold text-fg truncate">{group.title}</span>
            <span
              className={`shrink-0 rounded-md border px-1.5 py-0.5 text-[10px] font-medium ${taskGroupStatusBadgeClass(
                group.status
              )}`}
            >
              {formatTaskGroupStatus(group.status, locale)}
            </span>
          </button>

          <div className="flex flex-wrap items-center gap-1 max-w-full sm:shrink-0">
            {onAddTask && group.status !== "archived" && (
              <button
                type="button"
                onClick={onAddTask}
                className="h-6 inline-flex items-center gap-1 rounded-md border border-line bg-surface hover:bg-hover px-2 text-[10.5px] text-fg-secondary"
              >
                <Plus className="h-3 w-3" />
                <span>{t("tasks.group.addTask")}</span>
              </button>
            )}
            {group.status === "active" && (
              <button
                type="button"
                disabled={busyAction}
                onClick={() =>
                  void onSignedAction(ActionUpdateTaskGroup, {
                    task_group_id: group.id,
                    status: "paused",
                  })
                }
                className="h-6 inline-flex items-center gap-1 rounded-md border border-warning-line bg-warning-subtle hover:opacity-90 px-2 text-[10.5px] font-medium text-warning disabled:opacity-50"
              >
                <Pause className="h-3 w-3" />
                <span>{t("tasks.group.pause")}</span>
              </button>
            )}
            {group.status === "paused" && (
              <button
                type="button"
                disabled={busyAction}
                onClick={() =>
                  void onSignedAction(ActionUpdateTaskGroup, {
                    task_group_id: group.id,
                    status: "active",
                  })
                }
                className="h-6 inline-flex items-center gap-1 rounded-md border border-success-line bg-success-subtle hover:opacity-90 px-2 text-[10.5px] font-medium text-success disabled:opacity-50"
              >
                <Play className="h-3 w-3" />
                <span>{t("tasks.group.resume")}</span>
              </button>
            )}
            {(group.status === "draft" || group.status === "pending_approval") && (
              <button
                type="button"
                disabled={busyAction}
                onClick={() =>
                  void onSignedAction(ActionApproveTaskGroup, {
                    task_group_id: group.id,
                    decision: "approve",
                  })
                }
                className="h-6 inline-flex items-center gap-1 rounded-md bg-success-solid hover:opacity-90 px-2 text-[10.5px] font-medium text-accent-fg disabled:opacity-50"
              >
                <span>{t("tasks.group.approve")}</span>
              </button>
            )}
            {group.status !== "archived" && (
              <>
                {confirmingCancel ? (
                  <div className="inline-flex items-center gap-1 rounded-md border border-danger-line bg-danger-subtle px-1.5 py-0.5 text-[10.5px] text-danger">
                    <span>{t("tasks.group.cancelAllPrompt")}</span>
                    <button
                      type="button"
                      disabled={busyAction}
                      onClick={() => {
                        onConfirmCancelChange?.(false);
                        void onSignedAction(ActionCancelTaskGroup, {
                          task_group_id: group.id,
                          reason: "Cancelled by owner",
                        });
                      }}
                      className="rounded bg-danger-solid hover:opacity-90 px-1.5 py-0.5 text-[10px] font-medium text-accent-fg disabled:opacity-50"
                    >
                      {t("tasks.group.confirmCancel")}
                    </button>
                    <button
                      type="button"
                      onClick={() => onConfirmCancelChange?.(false)}
                      className="text-fg-muted hover:text-fg px-1"
                    >
                      {t("tasks.group.keep")}
                    </button>
                  </div>
                ) : (
                  <button
                    type="button"
                    disabled={busyAction}
                    onClick={() => {
                      if (onConfirmCancelChange) {
                        onConfirmCancelChange(true);
                      } else {
                        void onSignedAction(ActionCancelTaskGroup, {
                          task_group_id: group.id,
                          reason: "Cancelled by owner",
                        });
                      }
                    }}
                    className="h-6 inline-flex items-center gap-1 rounded-md border border-danger-line bg-danger-subtle hover:opacity-90 px-2 text-[10.5px] text-danger disabled:opacity-50"
                  >
                    <XCircle className="h-3 w-3" />
                    <span>{t("common.cancel")}</span>
                  </button>
                )}
                <button
                  type="button"
                  disabled={busyAction || archiveBlocked}
                  title={
                    archiveBlocked
                      ? t("tasks.group.archiveBlockedTitle")
                      : t("tasks.group.archiveTitle")
                  }
                  onClick={() =>
                    void onSignedAction(ActionArchiveTaskGroup, {
                      task_group_id: group.id,
                    })
                  }
                  className="h-6 inline-flex items-center gap-1 rounded-md border border-line bg-surface hover:bg-hover px-2 text-[10.5px] text-fg-secondary disabled:opacity-40 disabled:cursor-not-allowed"
                >
                  <Archive className="h-3 w-3" />
                  <span>{t("tasks.group.archive")}</span>
                </button>
              </>
            )}
          </div>
        </div>

        {group.description && (
          <p title={group.description} className="text-[11px] text-fg-muted line-clamp-1">
            {group.description}
          </p>
        )}

        {/* Context chips & rollup progress counts */}
        <div className="flex flex-wrap items-center justify-between gap-2 text-[10.5px]">
          <div className="min-w-0 max-w-full flex flex-wrap items-center gap-1.5">
            {branchLabel && (
              <span
                title={branchLabel}
                className="min-w-0 max-w-full inline-flex items-center gap-1 rounded border border-line bg-surface px-1.5 py-0.5 font-mono text-[10px] text-info"
              >
                <GitBranch className="h-2.5 w-2.5 shrink-0 text-info" />
                <span className="max-w-full truncate">{branchLabel}</span>
              </span>
            )}
            {otherChips.map((c) => (
              <span
                key={c.key}
                className="max-w-full truncate rounded border border-line bg-surface px-1.5 py-0.5 font-mono text-[10px] text-info"
              >
                {c.key}: {c.value}
              </span>
            ))}
          </div>

          <div className="flex flex-wrap items-center gap-1.5 text-[10px]">
            <span
              title={t("tasks.group.completedOfTotal", { completed, total })}
              className="font-mono text-fg-secondary tabular-nums"
            >
              {completed}/{total}
            </span>
            {running > 0 && (
              <span className="rounded bg-info-subtle border border-info-line px-1.5 py-0.5 text-info tabular-nums">
                {t("tasks.group.runShort", { count: running })}
              </span>
            )}
            {needsYou > 0 && (
              <span className="rounded bg-warning-subtle border border-warning-line px-1.5 py-0.5 text-warning tabular-nums">
                {t("tasks.group.askShort", { count: needsYou })}
              </span>
            )}
            {failed > 0 && (
              <span className="rounded bg-danger-subtle border border-danger-line px-1.5 py-0.5 text-danger tabular-nums">
                {t("tasks.group.failShort", { count: failed })}
              </span>
            )}
          </div>
        </div>

        {total > 0 && (
          <div className="h-1 w-full rounded-full bg-elevated overflow-hidden">
            <div
              className="h-full bg-success-solid transition-all"
              style={{ width: `${pct}%` }}
            />
          </div>
        )}
      </div>

      {!collapsed && (
        <div className="p-2 border-t border-line-subtle">
          {tasks.length === 0 ? (
            <div className="text-xs text-fg-muted text-center py-2.5">
              {t("tasks.group.noMatchingTasks")}
            </div>
          ) : (
            renderTasks(tasks)
          )}
        </div>
      )}
    </div>
  );
}

export interface TaskGroupsAndStandaloneSectionProps {
  groups: TaskGroupSummary[];
  tasks: TaskSummary[];
  hasActiveFilter: boolean;
  collapsedGroups: Record<string, boolean>;
  confirmCancelGroupId?: string | null;
  busyAction: boolean;
  onConfirmCancelGroupChange?: (groupId: string | null) => void;
  onToggleCollapse: (groupId: string) => void;
  onSignedAction: (action: string, payload: unknown) => void | Promise<void>;
  onAddTaskToGroup?: (group: TaskGroupSummary) => void;
  renderTasks: (tasks: TaskSummary[]) => React.ReactNode;
}

export function TaskGroupsAndStandaloneSection({
  groups,
  tasks,
  hasActiveFilter,
  collapsedGroups,
  confirmCancelGroupId,
  busyAction,
  onConfirmCancelGroupChange,
  onToggleCollapse,
  onSignedAction,
  onAddTaskToGroup,
  renderTasks,
}: TaskGroupsAndStandaloneSectionProps) {
  const { t } = useTranslation();
  const tasksByGroup = new Map<string, TaskSummary[]>();
  const standaloneTasks: TaskSummary[] = [];
  for (const t of tasks) {
    if (t.task_group_id) {
      const arr = tasksByGroup.get(t.task_group_id) ?? [];
      arr.push(t);
      tasksByGroup.set(t.task_group_id, arr);
    } else {
      standaloneTasks.push(t);
    }
  }

  const knownGroupIds = new Set(groups.map((g) => g.id));
  const visibleGroups: Array<{ group: TaskGroupSummary; items: TaskSummary[] }> = [];
  for (const g of groups) {
    const items = tasksByGroup.get(g.id) ?? [];
    if (hasActiveFilter && items.length === 0) continue;
    visibleGroups.push({ group: g, items });
  }

  // Keep tasks whose group is archived/unlisted attached to a fallback card instead of dropping them.
  for (const [gid, items] of tasksByGroup.entries()) {
    if (knownGroupIds.has(gid)) continue;
    const completed = items.filter((x) => x.status === "completed").length;
    const running = items.filter((x) => x.status === "running" || x.status === "gate_checking").length;
    const needsYou = items.filter((x) => x.status === "needs_you").length;
    visibleGroups.push({
      group: {
        id: gid,
        project_root: items[0]?.project_root ?? "",
        project_name: items[0]?.project_name,
        title: t("tasks.group.fallbackTitle", { id: gid }),
        status: "archived",
        counts: {
          total: items.length,
          completed,
          running,
          needs_you: needsYou,
        },
        created_by: "",
        created_at: items[0]?.created_at ?? 0,
        updated_at: items[0]?.updated_at ?? 0,
      },
      items,
    });
  }

  if (visibleGroups.length === 0 && standaloneTasks.length === 0) {
    return <>{renderTasks([])}</>;
  }

  return (
    <div className="space-y-3">
      {visibleGroups.length > 0 && (
        <div className="space-y-2">
          {visibleGroups.map(({ group, items }) => (
            <TaskGroupCard
              key={group.id}
              group={group}
              tasks={items}
              collapsed={Boolean(collapsedGroups[group.id])}
              confirmingCancel={confirmCancelGroupId === group.id}
              onConfirmCancelChange={
                onConfirmCancelGroupChange
                  ? (confirming) => onConfirmCancelGroupChange(confirming ? group.id : null)
                  : undefined
              }
              busyAction={busyAction}
              onToggleCollapse={() => onToggleCollapse(group.id)}
              onSignedAction={onSignedAction}
              onAddTask={onAddTaskToGroup ? () => onAddTaskToGroup(group) : undefined}
              renderTasks={renderTasks}
            />
          ))}
        </div>
      )}

      {standaloneTasks.length > 0 && (
        <div data-testid="standalone-tasks-section" className="space-y-2">
          <div className="flex items-center justify-between">
            <h3 className="text-[11px] font-semibold uppercase tracking-wider text-fg-muted">
              {t("tasks.group.standaloneHeading", { count: standaloneTasks.length })}
            </h3>
          </div>
          {renderTasks(standaloneTasks)}
        </div>
      )}
    </div>
  );
}
