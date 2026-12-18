import React, { useState } from "react";
import { ChevronDown, ChevronUp, Layers, ShieldAlert } from "lucide-react";
import {
  ActionApproveTaskGroup,
  type TaskAskItem,
  type TaskGroupSummary,
  type TaskSummary,
} from "@hydra/protocol";
import { formatContextChips, statusBadgeClass } from "./tasksUtils.js";
import { InteractionCard } from "../InteractionCard.js";
import { buildRuntimeInteractionResolvePayload } from "../TaskDetailDrawer.js";

export interface NeedsYouBannerProps {
  asks: TaskAskItem[];
  pendingGroups: TaskGroupSummary[];
  allTasks: TaskSummary[];
  taskById: Map<string, TaskSummary>;
  busyAction: boolean;
  onSelectTask: (taskId: string) => void;
  onSignedAction: (action: string, payload: unknown) => void | Promise<void>;
  compactCollapsible?: boolean;
  defaultExpanded?: boolean;
}

export function formatNeedsYouBreakdown(pendingGroupCount: number, askCount: number): string {
  const parts: string[] = [];
  if (pendingGroupCount > 0) {
    parts.push(`${pendingGroupCount} ${pendingGroupCount === 1 ? "group" : "groups"}`);
  }
  if (askCount > 0) {
    parts.push(`${askCount} ${askCount === 1 ? "ask" : "asks"}`);
  }
  return parts.join(" · ");
}

function renderNeedsYouBody({
  asks,
  pendingGroups,
  allTasks,
  taskById,
  busyAction,
  onSelectTask,
  onSignedAction,
}: Omit<NeedsYouBannerProps, "compactCollapsible" | "defaultExpanded">) {
  return (
    <>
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
                className="rounded-lg border border-warning-line bg-surface p-3 space-y-2.5"
              >
                <div className="flex flex-col sm:flex-row sm:items-start sm:justify-between gap-2">
                  <div className="w-full sm:w-auto min-w-0 sm:flex-1 space-y-1">
                    <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
                      <span className="inline-flex items-center gap-1 rounded bg-warning-subtle border border-warning-line px-1.5 py-0.5 font-mono text-[10px] text-warning">
                        <Layers className="h-3 w-3" />
                        pending_approval
                      </span>
                      {group.project_name && (
                        <span className="rounded bg-elevated px-1.5 py-0.5 text-[10px] text-fg-secondary">
                          {group.project_name}
                        </span>
                      )}
                      <span className="text-xs font-semibold text-fg">{group.title}</span>
                      <span className="font-mono text-[10.5px] text-fg-muted">{group.id}</span>
                    </div>
                    {group.description && (
                      <p className="text-xs text-fg-secondary">{group.description}</p>
                    )}
                    {(chips.length > 0 || botLimitsEntries.length > 0) && (
                      <div className="flex flex-wrap items-center gap-1.5 pt-0.5">
                        {chips.map((c) => (
                          <span
                            key={c.key}
                            className="rounded border border-line bg-surface-subtle px-1.5 py-0.5 font-mono text-[10.5px] text-info"
                          >
                            {c.key}: {c.value}
                          </span>
                        ))}
                        {botLimitsEntries.map(([botId, limit]) => (
                          <span
                            key={botId}
                            className="rounded border border-accent-line bg-accent-subtle px-1.5 py-0.5 font-mono text-[10.5px] text-accent-text"
                          >
                            limit {botId}={limit}
                          </span>
                        ))}
                      </div>
                    )}
                  </div>

                  <div className="flex items-center justify-end sm:justify-start gap-1.5 shrink-0">
                    <button
                      type="button"
                      disabled={busyAction}
                      onClick={() =>
                        void onSignedAction(ActionApproveTaskGroup, {
                          task_group_id: group.id,
                          decision: "approve",
                        })
                      }
                      className="h-7 rounded-md bg-success-solid hover:opacity-90 px-3 text-xs font-medium text-accent-fg disabled:opacity-50"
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
                      className="h-7 rounded-md border border-danger-line bg-danger-subtle hover:opacity-90 px-2.5 text-xs text-danger disabled:opacity-50"
                    >
                      Cancel
                    </button>
                  </div>
                </div>

                {/* Full preview of staged member tasks & dependencies */}
                <div className="rounded-lg border border-line-subtle bg-surface-subtle p-2 space-y-1">
                  <div className="text-[10px] font-medium uppercase tracking-wider text-fg-muted">
                    Staged Tasks ({memberTasks.length || group.counts.total})
                  </div>
                  {memberTasks.length === 0 ? (
                    <div className="text-[11px] text-fg-muted">
                      {group.counts.total} task{group.counts.total === 1 ? "" : "s"} in this group.
                    </div>
                  ) : (
                    <div className="space-y-1">
                      {memberTasks.map((mt) => (
                        <button
                          key={mt.id}
                          type="button"
                          onClick={() => onSelectTask(mt.id)}
                          className="w-full flex flex-wrap items-center justify-between gap-2 rounded-md border border-line-subtle bg-surface hover:bg-hover px-2.5 py-1.5 text-left transition"
                        >
                          <div className="min-w-0 flex-1 space-y-0.5">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <span className="font-mono text-[10px] text-fg-muted">{mt.id}</span>
                              <span className="rounded bg-accent-subtle px-1.5 py-0.5 font-mono text-[10px] text-accent-text">
                                {mt.type}
                              </span>
                              <span className="text-xs text-fg truncate">{mt.title}</span>
                            </div>
                            {mt.depends_on && mt.depends_on.length > 0 && (
                              <div className="text-[10.5px] text-accent-text font-mono">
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
            if (ask.kind === "runtime_interaction" && ask.interaction) {
              const interaction = ask.interaction;
              return (
                <div
                  key={ask.id}
                  data-testid={`runtime-interaction-banner-ask-${ask.id}`}
                  className="rounded-lg border border-warning-line bg-surface p-2.5 space-y-2"
                >
                  <button
                    type="button"
                    onClick={() => onSelectTask(ask.task_id)}
                    className="w-full min-w-0 text-left"
                  >
                    <div className="flex items-center gap-1.5 text-[11px] text-warning">
                      <span className="font-mono">{ask.kind}</span>
                      {t?.project_name && (
                        <span className="rounded bg-elevated px-1.5 py-0.5 text-[10px] text-fg-secondary">
                          {t.project_name}
                        </span>
                      )}
                      <span className="text-fg font-medium truncate">
                        {t?.title || ask.task_id}
                      </span>
                    </div>
                  </button>
                  <InteractionCard
                    interactions={[interaction]}
                    submittingId={busyAction ? interaction.interaction_id : null}
                    onRespond={(payload) =>
                      void onSignedAction(
                        "resolve_task_ask",
                        buildRuntimeInteractionResolvePayload(ask.id, interaction.kind, payload)
                      )
                    }
                  />
                </div>
              );
            }
            const isRemoteFetchAsk =
              ask.kind === "bot_question" && ask.context?.reason === "remote_fetch_failed";
            return (
              <div
                key={ask.id}
                className="flex flex-col sm:flex-row sm:items-center sm:justify-between gap-2 rounded-lg border border-warning-line bg-surface px-3 py-2"
              >
                <button
                  type="button"
                  onClick={() => onSelectTask(ask.task_id)}
                  className="w-full sm:w-auto min-w-0 sm:flex-1 text-left"
                >
                  <div className="flex items-center gap-1.5 text-[11px] text-warning">
                    <span className="font-mono">{ask.kind}</span>
                    {t?.project_name && (
                      <span className="rounded bg-elevated px-1.5 py-0.5 text-[10px] text-fg-secondary">
                        {t.project_name}
                      </span>
                    )}
                    <span className="text-fg font-medium truncate">
                      {t?.title || ask.task_id}
                    </span>
                  </div>
                  <p className="text-xs text-fg-secondary truncate mt-0.5">{ask.prompt}</p>
                </button>
                <div className="flex flex-wrap items-center justify-end sm:justify-start gap-1.5 shrink-0">
                  {isRemoteFetchAsk ? (
                    <>
                      <button
                        type="button"
                        disabled={busyAction}
                        onClick={() =>
                          void onSignedAction("resolve_task_ask", {
                            ask_id: ask.id,
                            decision: "retry",
                          })
                        }
                        className="h-6 rounded-md bg-success-solid hover:opacity-90 px-2.5 text-[11px] font-medium text-accent-fg disabled:opacity-50"
                      >
                        Retry Remote
                      </button>
                      <button
                        type="button"
                        disabled={busyAction}
                        onClick={() =>
                          void onSignedAction("resolve_task_ask", {
                            ask_id: ask.id,
                            decision: "approve",
                          })
                        }
                        className="h-6 rounded-md border border-accent-line bg-accent-subtle hover:opacity-90 px-2.5 text-[11px] font-medium text-accent-text disabled:opacity-50"
                      >
                        Use Local Branch
                      </button>
                      <button
                        type="button"
                        disabled={busyAction}
                        onClick={() =>
                          void onSignedAction("resolve_task_ask", {
                            ask_id: ask.id,
                            decision: "cancel",
                          })
                        }
                        className="h-6 rounded-md border border-danger-line bg-danger-subtle hover:opacity-90 px-2 text-[11px] text-danger disabled:opacity-50"
                      >
                        Cancel
                      </button>
                    </>
                  ) : (
                    <>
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
                          className="h-6 rounded-md bg-success-solid hover:opacity-90 px-2.5 text-[11px] font-medium text-accent-fg disabled:opacity-50"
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
                          className="h-6 rounded-md bg-success-solid hover:opacity-90 px-2.5 text-[11px] font-medium text-accent-fg disabled:opacity-50"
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
                          className="h-6 rounded-md border border-warning-line bg-warning-subtle hover:opacity-90 px-2 text-[11px] text-warning disabled:opacity-50"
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
                        className="h-6 rounded-md border border-danger-line bg-danger-subtle hover:opacity-90 px-2 text-[11px] text-danger disabled:opacity-50"
                      >
                        Cancel
                      </button>
                    </>
                  )}
                </div>
              </div>
            );
          })}
        </div>
      )}
    </>
  );
}

export interface CompactNeedsYouBannerViewProps
  extends Omit<NeedsYouBannerProps, "compactCollapsible" | "defaultExpanded"> {
  expanded: boolean;
  onToggleExpanded: () => void;
}

export function CompactNeedsYouBannerView({
  asks,
  pendingGroups,
  allTasks,
  taskById,
  busyAction,
  onSelectTask,
  onSignedAction,
  expanded,
  onToggleExpanded,
}: CompactNeedsYouBannerViewProps) {
  const totalCount = asks.length + pendingGroups.length;
  if (totalCount === 0) return null;

  const breakdown = formatNeedsYouBreakdown(pendingGroups.length, asks.length);

  if (!expanded) {
    return (
      <div
        data-testid="needs-you-banner"
        data-compact="true"
        data-expanded="false"
        className="shrink-0 rounded-xl border border-warning-line bg-warning-subtle px-3 py-2 flex items-center justify-between gap-2"
      >
        <div className="flex items-center gap-2 min-w-0">
          <ShieldAlert className="h-4 w-4 text-warning shrink-0" />
          <span className="text-xs font-semibold text-warning shrink-0">
            Needs You ({totalCount})
          </span>
          {breakdown && (
            <span className="text-[11px] text-warning/80 truncate">{breakdown}</span>
          )}
        </div>
        <button
          type="button"
          data-testid="needs-you-toggle-btn"
          aria-expanded={false}
          onClick={onToggleExpanded}
          className="h-6 inline-flex items-center gap-1 rounded-md border border-warning-line bg-surface hover:bg-hover px-2.5 text-[11px] font-medium text-warning shrink-0 transition"
        >
          <span>Expand</span>
          <ChevronDown className="h-3.5 w-3.5" />
        </button>
      </div>
    );
  }

  return (
    <div
      data-testid="needs-you-banner"
      data-compact="true"
      data-expanded="true"
      className="shrink-0 rounded-xl border border-warning-line bg-warning-subtle p-3 space-y-2.5 max-h-72 overflow-y-auto"
    >
      <div className="flex items-center justify-between gap-2">
        <div className="flex items-center gap-2 min-w-0 text-xs font-semibold text-warning">
          <ShieldAlert className="h-4 w-4 text-warning shrink-0" />
          <span className="shrink-0">Needs You ({totalCount})</span>
          {breakdown && (
            <span className="text-[11px] font-normal text-warning/80 truncate">{breakdown}</span>
          )}
        </div>
        <div className="flex items-center gap-2 shrink-0">
          <span className="hidden sm:inline text-[11px] text-warning/80">
            Ed25519 Owner decision required
          </span>
          <button
            type="button"
            data-testid="needs-you-toggle-btn"
            aria-expanded={true}
            onClick={onToggleExpanded}
            className="h-6 inline-flex items-center gap-1 rounded-md border border-warning-line bg-surface hover:bg-hover px-2.5 text-[11px] font-medium text-warning transition"
          >
            <span>Collapse</span>
            <ChevronUp className="h-3.5 w-3.5" />
          </button>
        </div>
      </div>

      {renderNeedsYouBody({
        asks,
        pendingGroups,
        allTasks,
        taskById,
        busyAction,
        onSelectTask,
        onSignedAction,
      })}
    </div>
  );
}

function CompactNeedsYouBanner({
  defaultExpanded = false,
  ...rest
}: Omit<NeedsYouBannerProps, "compactCollapsible">) {
  const [expanded, setExpanded] = useState(defaultExpanded);
  return (
    <CompactNeedsYouBannerView
      {...rest}
      expanded={expanded}
      onToggleExpanded={() => setExpanded((v) => !v)}
    />
  );
}

export function NeedsYouBanner({
  asks,
  pendingGroups,
  allTasks,
  taskById,
  busyAction,
  onSelectTask,
  onSignedAction,
  compactCollapsible = false,
  defaultExpanded = false,
}: NeedsYouBannerProps) {
  const totalCount = asks.length + pendingGroups.length;
  if (totalCount === 0) return null;

  if (compactCollapsible) {
    return (
      <CompactNeedsYouBanner
        asks={asks}
        pendingGroups={pendingGroups}
        allTasks={allTasks}
        taskById={taskById}
        busyAction={busyAction}
        onSelectTask={onSelectTask}
        onSignedAction={onSignedAction}
        defaultExpanded={defaultExpanded}
      />
    );
  }

  return (
    <div
      data-testid="needs-you-banner"
      className="rounded-xl border border-warning-line bg-warning-subtle p-3 space-y-2.5"
    >
      <div className="flex items-center justify-between gap-2">
        <div className="flex items-center gap-2 text-xs font-semibold text-warning shrink-0">
          <ShieldAlert className="h-4 w-4 text-warning shrink-0" />
          <span>Needs You ({totalCount})</span>
        </div>
        <span className="hidden sm:inline text-[11px] text-warning/80">
          Ed25519 Owner decision required
        </span>
      </div>

      {renderNeedsYouBody({
        asks,
        pendingGroups,
        allTasks,
        taskById,
        busyAction,
        onSelectTask,
        onSignedAction,
      })}
    </div>
  );
}
