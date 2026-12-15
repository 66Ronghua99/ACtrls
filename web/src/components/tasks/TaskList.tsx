import React, { useState } from "react";
import { ArrowRight, ChevronDown, ChevronRight, Clock, GitBranch, Lock } from "lucide-react";
import type { TaskSummary } from "@actrls/protocol";
import {
  formatWaitingReason,
  statusBadgeClass,
  waitingReasonBadgeClass,
} from "../TaskDetailDrawer.js";
import { groupTasksByRoot } from "./tasksUtils.js";

export function WaitingReasonPill({ task }: { task: TaskSummary }) {
  if (task.status !== "ready") return null;
  const waiting = formatWaitingReason(task.waiting_reason);
  if (!waiting) return null;
  return (
    <span
      data-testid="waiting-reason-badge"
      title={waiting.label}
      className={`inline-flex items-center gap-1 rounded-md border px-1.5 py-0.5 text-[10px] font-medium max-w-[200px] truncate ${waitingReasonBadgeClass(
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
  const botId = t.assigned_bot_id || t.target_bot_id;
  const rowTooltip = `[${t.id}] ${t.title}`;
  return (
    <button
      type="button"
      onClick={() => onSelectTask(t.id)}
      title={rowTooltip}
      className="w-full flex items-center justify-between gap-2 rounded-lg border border-white/[0.07] bg-[#13161F] hover:bg-white/[0.05] px-2.5 py-1.5 text-left transition"
    >
      <div className="min-w-0 flex-1 flex items-center gap-2">
        <span className="shrink-0 rounded bg-white/[0.05] px-1.5 py-0.5 font-mono text-[10px] text-indigo-300">
          {t.type}
        </span>
        <span
          title={rowTooltip}
          className="text-xs font-medium text-zinc-100 truncate flex-1 min-w-0"
        >
          {t.title}
        </span>
        {(botId || t.branch_name) && (
          <span className="hidden sm:inline-flex items-center gap-2 shrink-0 text-[10.5px] text-zinc-400">
            {botId && (
              <span className="font-mono text-zinc-400 truncate max-w-[110px]">@{botId}</span>
            )}
            {t.branch_name && (
              <span
                title={t.branch_name}
                className="inline-flex items-center gap-1 font-mono text-sky-300/90 max-w-[140px]"
              >
                <GitBranch className="h-2.5 w-2.5 shrink-0" />
                <span className="truncate">{t.branch_name}</span>
              </span>
            )}
          </span>
        )}
      </div>
      <div className="flex items-center justify-end gap-1.5 shrink-0">
        <WaitingReasonPill task={t} />
        {(t.open_ask_count ?? 0) > 0 && (
          <span className="rounded-full bg-amber-500/20 border border-amber-500/35 px-1.5 py-0.5 text-[10px] font-semibold text-amber-300">
            Needs You
          </span>
        )}
        <span
          className={`rounded-md border px-1.5 py-0.5 text-[10px] font-medium ${statusBadgeClass(
            t.status
          )}`}
        >
          {t.status}
        </span>
      </div>
    </button>
  );
}

export interface TaskChainRowProps {
  rootId: string;
  items: TaskSummary[];
  expanded: boolean;
  onToggleExpand: () => void;
  onSelectTask: (taskId: string) => void;
}

export function TaskChainRow({
  rootId,
  items,
  expanded,
  onToggleExpand,
  onSelectTask,
}: TaskChainRowProps) {
  const head = items[0];
  const waitingStep = items.find(
    (step) => step.status === "ready" && Boolean(formatWaitingReason(step.waiting_reason))
  );
  const chainHasNeedsYou = items.some(
    (step) => (step.open_ask_count ?? 0) > 0 || step.status === "needs_you"
  );

  return (
    <div
      data-testid={`task-chain-${rootId}`}
      className="rounded-lg border border-white/[0.08] bg-[#10131C]"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 px-2.5 py-1.5">
        <div className="min-w-0 flex-1 flex items-center gap-1.5">
          <button
            type="button"
            aria-expanded={expanded}
            aria-label={expanded ? `Collapse chain ${head.title}` : `Expand chain ${head.title}`}
            onClick={onToggleExpand}
            className="h-5 w-5 inline-flex items-center justify-center rounded text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-200 shrink-0"
          >
            {expanded ? (
              <ChevronDown className="h-3.5 w-3.5" />
            ) : (
              <ChevronRight className="h-3.5 w-3.5" />
            )}
          </button>
          <button
            type="button"
            onClick={() => onSelectTask(head.id)}
            title={`[${rootId}] ${head.title} (${items.length} steps)`}
            className="min-w-0 flex-1 text-left"
          >
            <span className="block text-xs font-medium text-zinc-100 truncate hover:text-indigo-200 transition">
              {head.title}
            </span>
          </button>
        </div>

        {/* Chain attention badges & pipeline step chips */}
        <div className="flex flex-wrap items-center justify-end gap-1 shrink-0">
          {waitingStep && <WaitingReasonPill task={waitingStep} />}
          {chainHasNeedsYou && (
            <span className="rounded-full bg-amber-500/20 border border-amber-500/35 px-1.5 py-0.5 text-[10px] font-semibold text-amber-300">
              Needs You
            </span>
          )}
          {items.map((step, idx) => (
            <React.Fragment key={step.id}>
              {idx > 0 && <ArrowRight className="h-2.5 w-2.5 text-zinc-600 shrink-0" />}
              <button
                type="button"
                aria-label={`${step.type}: ${step.title} (${step.status})`}
                title={`[${step.id}] ${step.title} (${step.status})`}
                onClick={() => onSelectTask(step.id)}
                className={`rounded border px-1.5 py-0.5 text-[10px] font-mono transition hover:brightness-110 ${statusBadgeClass(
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

      {expanded && (
        <div data-testid={`task-chain-steps-${rootId}`} className="px-2 pb-2 pt-0.5">
          <div className="space-y-1 pl-2 ml-2 border-l border-white/[0.07]">
            {items.map((t) => (
              <TaskRow key={t.id} task={t} onSelectTask={onSelectTask} />
            ))}
          </div>
        </div>
      )}
    </div>
  );
}

export interface TaskListProps {
  tasks: TaskSummary[];
  causalMode: boolean;
  onSelectTask: (taskId: string) => void;
}

export function TaskList({ tasks, causalMode, onSelectTask }: TaskListProps) {
  const [expandedChains, setExpandedChains] = useState<Record<string, boolean>>({});

  if (tasks.length === 0) {
    return (
      <div className="rounded-xl border border-dashed border-white/[0.08] p-8 text-center text-xs text-zinc-500">
        No tasks match this filter yet. Click <strong>New Task</strong> or dispatch from any
        coding session via <code className="font-mono text-zinc-300">actrl task create</code>.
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
    <div className="space-y-1.5">
      {chains.map(({ rootId, items }) => {
        if (items.length === 1) {
          return <TaskRow key={items[0].id} task={items[0]} onSelectTask={onSelectTask} />;
        }
        return (
          <TaskChainRow
            key={rootId}
            rootId={rootId}
            items={items}
            expanded={Boolean(expandedChains[rootId])}
            onToggleExpand={() =>
              setExpandedChains((prev) => ({ ...prev, [rootId]: !prev[rootId] }))
            }
            onSelectTask={onSelectTask}
          />
        );
      })}
    </div>
  );
}
