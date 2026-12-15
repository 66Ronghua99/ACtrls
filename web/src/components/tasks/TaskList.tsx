import React from "react";
import { ArrowRight, Clock, GitBranch, Lock } from "lucide-react";
import type { TaskSummary } from "@actrls/protocol";
import { formatWaitingReason } from "../TaskDetailDrawer.js";
import {
  groupTasksByRoot,
  statusBadgeClass,
  waitingReasonBadgeClass,
} from "./tasksUtils.js";

export function WaitingReasonPill({ task }: { task: TaskSummary }) {
  if (task.status !== "ready") return null;
  const waiting = formatWaitingReason(task.waiting_reason);
  if (!waiting) return null;
  return (
    <span
      data-testid="waiting-reason-badge"
      title={waiting.label}
      className={`inline-flex items-center gap-1 rounded-md border px-1.5 py-0.5 text-[10px] font-medium max-w-[220px] truncate ${waitingReasonBadgeClass(
        waiting.kind
      )}`}
    >
      {waiting.kind === "lock" ? (
        <Lock className="h-2.5 w-2.5 shrink-0" />
      ) : (
        <Clock className="h-2.5 w-2.5 shrink-0" />
      )}
      <span className="truncate">{waiting.label}</span>
    </span>
  );
}

export interface TaskRowProps {
  task: TaskSummary;
  onSelectTask: (taskId: string) => void;
}

export function TaskRow({ task: t, onSelectTask }: TaskRowProps) {
  return (
    <button
      type="button"
      onClick={() => onSelectTask(t.id)}
      className="w-full flex items-center justify-between gap-3 rounded-xl border border-line-subtle bg-surface hover:bg-hover px-3 py-2.5 text-left transition"
    >
      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="font-mono text-[10.5px] text-fg-muted">{t.id}</span>
          <span className="rounded bg-accent-subtle px-1.5 py-0.5 font-mono text-[10.5px] text-accent-text">
            {t.type}
          </span>
          <span className="text-xs font-medium text-fg truncate">{t.title}</span>
        </div>
        <div className="flex flex-wrap items-center gap-2 mt-1 text-[11px] text-fg-muted">
          <span>Bot: {t.assigned_bot_id || t.target_bot_id || "pending"}</span>
          {t.assigned_cli && <span className="font-mono">({t.assigned_cli})</span>}
          {t.branch_name && (
            <span className="inline-flex items-center gap-1 font-mono text-info">
              <GitBranch className="h-3 w-3" />
              {t.branch_name}
            </span>
          )}
        </div>
      </div>
      <div className="flex flex-wrap items-center justify-end gap-1.5 shrink-0">
        <WaitingReasonPill task={t} />
        {(t.open_ask_count ?? 0) > 0 && (
          <span className="rounded-full bg-warning-subtle border border-warning-line px-1.5 py-0.5 text-[10px] font-semibold text-warning">
            Needs You
          </span>
        )}
        <span
          className={`rounded-md border px-2 py-0.5 text-[10.5px] font-medium ${statusBadgeClass(
            t.status
          )}`}
        >
          {t.status}
        </span>
      </div>
    </button>
  );
}

export interface TaskListProps {
  tasks: TaskSummary[];
  causalMode: boolean;
  onSelectTask: (taskId: string) => void;
}

export function TaskList({ tasks, causalMode, onSelectTask }: TaskListProps) {
  if (tasks.length === 0) {
    return (
      <div className="rounded-xl border border-dashed border-line p-8 text-center text-xs text-fg-muted">
        No tasks match this filter yet. Click <strong>New Task</strong> or dispatch from any
        coding session via <code className="font-mono text-code-fg bg-code-inline px-1 rounded">actrl task create</code>.
      </div>
    );
  }

  if (!causalMode) {
    return (
      <div className="space-y-1.5">
        {tasks.map((t) => (
          <TaskRow key={t.id} task={t} onSelectTask={onSelectTask} />
        ))}
      </div>
    );
  }

  const chains = groupTasksByRoot(tasks);
  return (
    <div className="space-y-2.5">
      {chains.map(({ rootId, items }) => {
        const head = items[0];
        return (
          <div
            key={rootId}
            className="rounded-xl border border-line bg-surface-subtle p-3 space-y-2"
          >
            <div className="flex flex-wrap items-center justify-between gap-2">
              <button
                type="button"
                onClick={() => onSelectTask(head.id)}
                className="text-left min-w-0 flex-1"
              >
                <div className="text-xs font-semibold text-fg truncate">{head.title}</div>
                <div className="text-[10.5px] text-fg-muted font-mono">
                  chain {rootId} · {items.length} step{items.length > 1 ? "s" : ""}
                </div>
              </button>
              {/* Pipeline progress chips */}
              <div className="flex flex-wrap items-center gap-1">
                {items.length === 1 && <WaitingReasonPill task={head} />}
                {items.map((step, idx) => (
                  <React.Fragment key={step.id}>
                    {idx > 0 && <ArrowRight className="h-3 w-3 text-fg-faint" />}
                    <button
                      type="button"
                      onClick={() => onSelectTask(step.id)}
                      className={`rounded-md border px-2 py-0.5 text-[10.5px] font-mono transition hover:opacity-90 ${statusBadgeClass(
                        step.status
                      )}`}
                    >
                      {step.type}
                      {step.status === "completed"
                        ? " ✓"
                        : step.status === "running"
                        ? " ●"
                        : ""}
                    </button>
                  </React.Fragment>
                ))}
              </div>
            </div>
            {items.length > 1 && (
              <div className="space-y-1 pl-2 border-l border-line">
                {items.map((t) => (
                  <TaskRow key={t.id} task={t} onSelectTask={onSelectTask} />
                ))}
              </div>
            )}
          </div>
        );
      })}
    </div>
  );
}
