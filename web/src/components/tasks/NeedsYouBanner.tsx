import React from "react";
import { Layers, ShieldAlert } from "lucide-react";
import {
  ActionApproveTaskGroup,
  type TaskAskItem,
  type TaskGroupSummary,
  type TaskSummary,
} from "@actrls/protocol";
import { statusBadgeClass } from "../TaskDetailDrawer.js";
import { formatContextChips } from "./tasksUtils.js";

export interface NeedsYouBannerProps {
  asks: TaskAskItem[];
  pendingGroups: TaskGroupSummary[];
  allTasks: TaskSummary[];
  taskById: Map<string, TaskSummary>;
  busyAction: boolean;
  onSelectTask: (taskId: string) => void;
  onSignedAction: (action: string, payload: unknown) => void | Promise<void>;
}

export function NeedsYouBanner({
  asks,
  pendingGroups,
  allTasks,
  taskById,
  busyAction,
  onSelectTask,
  onSignedAction,
}: NeedsYouBannerProps) {
  const totalCount = asks.length + pendingGroups.length;
  if (totalCount === 0) return null;

  return (
    <div
      data-testid="needs-you-banner"
      className="rounded-xl border border-amber-500/35 bg-amber-950/20 p-3 space-y-2.5"
    >
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-2 text-xs font-semibold text-amber-200">
          <ShieldAlert className="h-4 w-4 text-amber-400" />
          <span>Needs You ({totalCount})</span>
        </div>
        <span className="text-[11px] text-amber-300/70">Ed25519 Owner decision required</span>
      </div>

      {pendingGroups.length > 0 && (
        <div className="space-y-2">
          {pendingGroups.map((group) => {
            const chips = formatContextChips(group.context);
            const memberTasks = allTasks
              .filter((t) => t.task_group_id === group.id)
              .slice()
              .sort((a, b) => a.created_at - b.created_at || a.id.localeCompare(b.id));
            const botLimitsEntries = group.bot_limits
              ? Object.entries(group.bot_limits).sort(([a], [b]) => a.localeCompare(b))
              : [];
            return (
              <div
                key={group.id}
                data-testid={`pending-group-${group.id}`}
                className="rounded-lg border border-amber-500/30 bg-[#0D0F14]/90 p-3 space-y-2.5"
              >
                <div className="flex flex-wrap items-start justify-between gap-2">
                  <div className="min-w-0 flex-1 space-y-1">
                    <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
                      <span className="inline-flex items-center gap-1 rounded bg-amber-500/15 border border-amber-500/30 px-1.5 py-0.5 font-mono text-[10px] text-amber-300">
                        <Layers className="h-3 w-3" />
                        pending_approval
                      </span>
                      {group.project_name && (
                        <span className="rounded bg-white/[0.06] px-1.5 py-0.5 text-[10px] text-zinc-300">
                          {group.project_name}
                        </span>
                      )}
                      <span className="text-xs font-semibold text-zinc-100">{group.title}</span>
                      <span className="font-mono text-[10.5px] text-zinc-500">{group.id}</span>
                    </div>
                    {group.description && (
                      <p className="text-xs text-zinc-300">{group.description}</p>
                    )}
                    {(chips.length > 0 || botLimitsEntries.length > 0) && (
                      <div className="flex flex-wrap items-center gap-1.5 pt-0.5">
                        {chips.map((c) => (
                          <span
                            key={c.key}
                            className="rounded border border-white/[0.08] bg-white/[0.04] px-1.5 py-0.5 font-mono text-[10.5px] text-sky-200"
                          >
                            {c.key}: {c.value}
                          </span>
                        ))}
                        {botLimitsEntries.map(([botId, limit]) => (
                          <span
                            key={botId}
                            className="rounded border border-indigo-500/25 bg-indigo-500/10 px-1.5 py-0.5 font-mono text-[10.5px] text-indigo-200"
                          >
                            limit {botId}={limit}
                          </span>
                        ))}
                      </div>
                    )}
                  </div>

                  <div className="flex items-center gap-1.5 shrink-0">
                    <button
                      type="button"
                      disabled={busyAction}
                      onClick={() =>
                        void onSignedAction(ActionApproveTaskGroup, {
                          task_group_id: group.id,
                          decision: "approve",
                        })
                      }
                      className="h-7 rounded-md bg-emerald-600 hover:bg-emerald-500 px-3 text-xs font-medium text-white disabled:opacity-50"
                    >
                      Approve Group
                    </button>
                    <button
                      type="button"
                      disabled={busyAction}
                      onClick={() =>
                        void onSignedAction(ActionApproveTaskGroup, {
                          task_group_id: group.id,
                          decision: "cancel",
                        })
                      }
                      className="h-7 rounded-md border border-rose-500/30 bg-rose-500/10 hover:bg-rose-500/20 px-2.5 text-xs text-rose-200 disabled:opacity-50"
                    >
                      Cancel
                    </button>
                  </div>
                </div>

                {/* Full preview of staged member tasks & dependencies */}
                <div className="rounded-lg border border-white/[0.06] bg-[#0A0C10] p-2 space-y-1">
                  <div className="text-[10px] font-medium uppercase tracking-wider text-zinc-500">
                    Staged Tasks ({memberTasks.length || group.counts.total})
                  </div>
                  {memberTasks.length === 0 ? (
                    <div className="text-[11px] text-zinc-400">
                      {group.counts.total} task{group.counts.total === 1 ? "" : "s"} in this group.
                    </div>
                  ) : (
                    <div className="space-y-1">
                      {memberTasks.map((mt) => (
                        <button
                          key={mt.id}
                          type="button"
                          onClick={() => onSelectTask(mt.id)}
                          className="w-full flex flex-wrap items-center justify-between gap-2 rounded-md border border-white/[0.05] bg-[#12151E] hover:bg-white/[0.04] px-2.5 py-1.5 text-left transition"
                        >
                          <div className="min-w-0 flex-1 space-y-0.5">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <span className="font-mono text-[10px] text-zinc-500">{mt.id}</span>
                              <span className="rounded bg-white/[0.05] px-1.5 py-0.5 font-mono text-[10px] text-indigo-300">
                                {mt.type}
                              </span>
                              <span className="text-xs text-zinc-100 truncate">{mt.title}</span>
                            </div>
                            {mt.depends_on && mt.depends_on.length > 0 && (
                              <div className="text-[10.5px] text-violet-300/90 font-mono">
                                depends on:{" "}
                                {mt.depends_on
                                  .map((depId) => {
                                    const dep = taskById.get(depId);
                                    return dep ? `${depId} (${dep.title})` : depId;
                                  })
                                  .join(", ")}
                                {mt.depends_mode === "chain" ? " [chain]" : ""}
                              </div>
                            )}
                          </div>
                          <span
                            className={`rounded border px-1.5 py-0.5 text-[10px] ${statusBadgeClass(
                              mt.status
                            )}`}
                          >
                            {mt.status}
                          </span>
                        </button>
                      ))}
                    </div>
                  )}
                </div>
              </div>
            );
          })}
        </div>
      )}

      {asks.length > 0 && (
        <div className="space-y-1.5">
          {asks.map((ask) => {
            const t = taskById.get(ask.task_id);
            return (
              <div
                key={ask.id}
                className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-amber-500/20 bg-[#0D0F14]/80 px-3 py-2"
              >
                <button
                  type="button"
                  onClick={() => onSelectTask(ask.task_id)}
                  className="min-w-0 flex-1 text-left"
                >
                  <div className="flex items-center gap-1.5 text-[11px] text-amber-300">
                    <span className="font-mono">{ask.kind}</span>
                    {t?.project_name && (
                      <span className="rounded bg-white/[0.06] px-1.5 py-0.5 text-[10px] text-zinc-300">
                        {t.project_name}
                      </span>
                    )}
                    <span className="text-zinc-200 font-medium truncate">
                      {t?.title || ask.task_id}
                    </span>
                  </div>
                  <p className="text-xs text-zinc-300 truncate mt-0.5">{ask.prompt}</p>
                </button>
                <div className="flex items-center gap-1.5 shrink-0">
                  {ask.kind === "gate_exhausted" ? (
                    <button
                      type="button"
                      disabled={busyAction}
                      onClick={() =>
                        void onSignedAction("resolve_task_ask", {
                          ask_id: ask.id,
                          decision: "retry",
                        })
                      }
                      className="h-6 rounded-md bg-emerald-600 hover:bg-emerald-500 px-2.5 text-[11px] font-medium text-white disabled:opacity-50"
                    >
                      Retry
                    </button>
                  ) : (
                    <button
                      type="button"
                      disabled={busyAction}
                      onClick={() =>
                        void onSignedAction("resolve_task_ask", {
                          ask_id: ask.id,
                          decision: ask.kind === "human_finish" ? "acknowledge" : "approve",
                        })
                      }
                      className="h-6 rounded-md bg-emerald-600 hover:bg-emerald-500 px-2.5 text-[11px] font-medium text-white disabled:opacity-50"
                    >
                      {ask.kind === "human_finish" ? "Acknowledge" : "Approve"}
                    </button>
                  )}
                  {(ask.kind === "approval_complete" || ask.kind === "bot_question") && (
                    <button
                      type="button"
                      disabled={busyAction}
                      onClick={() =>
                        void onSignedAction("resolve_task_ask", {
                          ask_id: ask.id,
                          decision: "reject",
                        })
                      }
                      className="h-6 rounded-md border border-amber-500/30 bg-amber-500/15 hover:bg-amber-500/25 px-2 text-[11px] text-amber-200 disabled:opacity-50"
                    >
                      Reject
                    </button>
                  )}
                  <button
                    type="button"
                    disabled={busyAction}
                    onClick={() =>
                      void onSignedAction("resolve_task_ask", {
                        ask_id: ask.id,
                        decision: "cancel",
                      })
                    }
                    className="h-6 rounded-md border border-rose-500/30 bg-rose-500/10 hover:bg-rose-500/20 px-2 text-[11px] text-rose-200 disabled:opacity-50"
                  >
                    Cancel
                  </button>
                </div>
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}
