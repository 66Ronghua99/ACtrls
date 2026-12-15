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
} from "@actrls/protocol";
import { taskGroupStatusBadgeClass } from "../TaskDetailDrawer.js";
import { formatTaskGroupContext, hasNonTerminalGroupTasks } from "./tasksUtils.js";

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
      className="rounded-xl border border-white/[0.09] bg-[#10131C] overflow-hidden"
    >
      <div className="px-3 py-2 space-y-1.5 bg-[#121622]/70">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <button
            type="button"
            aria-expanded={!collapsed}
            title={`${group.title} (${group.id})`}
            onClick={onToggleCollapse}
            className="min-w-0 flex-1 flex items-center gap-1.5 text-left"
          >
            {collapsed ? (
              <ChevronRight className="h-3.5 w-3.5 text-zinc-400 shrink-0" />
            ) : (
              <ChevronDown className="h-3.5 w-3.5 text-zinc-400 shrink-0" />
            )}
            <Layers className="h-3.5 w-3.5 text-indigo-400 shrink-0" />
            <span className="text-xs font-semibold text-zinc-100 truncate">{group.title}</span>
            <span
              className={`shrink-0 rounded-md border px-1.5 py-0.5 text-[10px] font-medium ${taskGroupStatusBadgeClass(
                group.status
              )}`}
            >
              {group.status}
            </span>
          </button>

          <div className="flex flex-wrap items-center gap-1 shrink-0">
            {onAddTask && group.status !== "archived" && (
              <button
                type="button"
                onClick={onAddTask}
                className="h-6 inline-flex items-center gap-1 rounded-md border border-white/[0.08] bg-white/[0.03] hover:bg-white/[0.08] px-2 text-[10.5px] text-zinc-200"
              >
                <Plus className="h-3 w-3" />
                <span>Task</span>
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
                className="h-6 inline-flex items-center gap-1 rounded-md border border-amber-500/30 bg-amber-500/10 hover:bg-amber-500/20 px-2 text-[10.5px] font-medium text-amber-200 disabled:opacity-50"
              >
                <Pause className="h-3 w-3" />
                <span>Pause</span>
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
                className="h-6 inline-flex items-center gap-1 rounded-md border border-emerald-500/30 bg-emerald-500/15 hover:bg-emerald-500/25 px-2 text-[10.5px] font-medium text-emerald-200 disabled:opacity-50"
              >
                <Play className="h-3 w-3" />
                <span>Resume</span>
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
                className="h-6 inline-flex items-center gap-1 rounded-md bg-emerald-600 hover:bg-emerald-500 px-2 text-[10.5px] font-medium text-white disabled:opacity-50"
              >
                <span>Approve</span>
              </button>
            )}
            {group.status !== "archived" && (
              <>
                {confirmingCancel ? (
                  <div className="inline-flex items-center gap-1 rounded-md border border-rose-500/35 bg-rose-950/35 px-1.5 py-0.5 text-[10.5px] text-rose-200">
                    <span>Cancel all tasks?</span>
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
                      className="rounded bg-rose-600 hover:bg-rose-500 px-1.5 py-0.5 text-[10px] font-medium text-white disabled:opacity-50"
                    >
                      Confirm Cancel
                    </button>
                    <button
                      type="button"
                      onClick={() => onConfirmCancelChange?.(false)}
                      className="text-zinc-400 hover:text-zinc-200 px-1"
                    >
                      Keep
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
                    className="h-6 inline-flex items-center gap-1 rounded-md border border-rose-500/30 bg-rose-500/10 hover:bg-rose-500/20 px-2 text-[10.5px] text-rose-200 disabled:opacity-50"
                  >
                    <XCircle className="h-3 w-3" />
                    <span>Cancel</span>
                  </button>
                )}
                <button
                  type="button"
                  disabled={busyAction || archiveBlocked}
                  title={
                    archiveBlocked
                      ? "Finish or cancel active/queued tasks before archiving this group"
                      : "Archive this task group"
                  }
                  onClick={() =>
                    void onSignedAction(ActionArchiveTaskGroup, {
                      task_group_id: group.id,
                    })
                  }
                  className="h-6 inline-flex items-center gap-1 rounded-md border border-white/[0.08] bg-white/[0.03] hover:bg-white/[0.08] px-2 text-[10.5px] text-zinc-300 disabled:opacity-40 disabled:cursor-not-allowed"
                >
                  <Archive className="h-3 w-3" />
                  <span>Archive</span>
                </button>
              </>
            )}
          </div>
        </div>

        {group.description && (
          <p title={group.description} className="text-[11px] text-zinc-400 line-clamp-1">
            {group.description}
          </p>
        )}

        {/* Context chips & rollup progress counts */}
        <div className="flex flex-wrap items-center justify-between gap-2 text-[10.5px]">
          <div className="flex flex-wrap items-center gap-1.5">
            {branchLabel && (
              <span
                title={branchLabel}
                className="inline-flex items-center gap-1 rounded border border-white/[0.08] bg-white/[0.04] px-1.5 py-0.5 font-mono text-[10px] text-sky-200"
              >
                <GitBranch className="h-2.5 w-2.5 shrink-0 text-sky-400" />
                <span>{branchLabel}</span>
              </span>
            )}
            {otherChips.map((c) => (
              <span
                key={c.key}
                className="rounded border border-white/[0.08] bg-white/[0.04] px-1.5 py-0.5 font-mono text-[10px] text-sky-200"
              >
                {c.key}: {c.value}
              </span>
            ))}
          </div>

          <div className="flex flex-wrap items-center gap-1.5 text-[10px]">
            <span
              title={`${completed} of ${total} completed`}
              className="font-mono text-zinc-300 tabular-nums"
            >
              {completed}/{total}
            </span>
            {running > 0 && (
              <span className="rounded bg-sky-500/15 border border-sky-500/25 px-1.5 py-0.5 text-sky-300 tabular-nums">
                {running} run
              </span>
            )}
            {needsYou > 0 && (
              <span className="rounded bg-amber-500/15 border border-amber-500/30 px-1.5 py-0.5 text-amber-300 tabular-nums">
                {needsYou} ask
              </span>
            )}
            {failed > 0 && (
              <span className="rounded bg-rose-500/15 border border-rose-500/25 px-1.5 py-0.5 text-rose-300 tabular-nums">
                {failed} fail
              </span>
            )}
          </div>
        </div>

        {total > 0 && (
          <div className="h-1 w-full rounded-full bg-white/[0.06] overflow-hidden">
            <div
              className="h-full bg-emerald-500/70 transition-all"
              style={{ width: `${pct}%` }}
            />
          </div>
        )}
      </div>

      {!collapsed && (
        <div className="p-2 border-t border-white/[0.06]">
          {tasks.length === 0 ? (
            <div className="text-xs text-zinc-500 text-center py-2.5">
              No matching tasks in this group.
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
        title: `Task Group ${gid}`,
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
            <h3 className="text-[11px] font-semibold uppercase tracking-wider text-zinc-400">
              Standalone Tasks ({standaloneTasks.length})
            </h3>
          </div>
          {renderTasks(standaloneTasks)}
        </div>
      )}
    </div>
  );
}
