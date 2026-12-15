import React from "react";
import { AlertCircle, ArrowRight, X } from "lucide-react";
import { MAX_APPROVAL_TOASTS, type TaskApprovalToastItem } from "./tasks/tasksUtils.js";

export type { TaskApprovalToastItem };

interface Props {
  toasts: ReadonlyArray<TaskApprovalToastItem>;
  onViewTasks: (toast: TaskApprovalToastItem) => void;
  onDismiss: (id: string) => void;
}

export function TaskApprovalToast({ toasts, onViewTasks, onDismiss }: Props) {
  const visible = toasts.slice(0, MAX_APPROVAL_TOASTS);
  if (visible.length === 0) return null;

  return (
    <div
      role="region"
      aria-live="polite"
      aria-label="Task approval notifications"
      className="pointer-events-none fixed top-14 right-3 left-3 sm:left-auto sm:w-96 z-40 flex flex-col gap-2"
    >
      {visible.map((toast) => (
        <div
          key={toast.id}
          role="status"
          data-testid={`task-approval-toast-${toast.id}`}
          className="pointer-events-auto rounded-xl border border-amber-500/35 bg-[#12141B]/95 backdrop-blur-md p-3 shadow-2xl space-y-2"
        >
          <div className="flex items-start justify-between gap-2">
            <div className="flex items-center gap-1.5 min-w-0">
              <AlertCircle className="h-3.5 w-3.5 text-amber-400 shrink-0" aria-hidden="true" />
              <span className="rounded bg-amber-500/15 px-1.5 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-amber-300 shrink-0">
                {toast.label}
              </span>
              {toast.subtitle && (
                <span className="text-[11px] text-zinc-400 truncate">{toast.subtitle}</span>
              )}
            </div>
            <button
              type="button"
              onClick={() => onDismiss(toast.id)}
              aria-label="Dismiss notification"
              title="Dismiss"
              className="h-5 w-5 inline-flex items-center justify-center rounded-md text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100 transition shrink-0"
            >
              <X className="h-3.5 w-3.5" />
            </button>
          </div>

          <div className="space-y-0.5">
            <p className="text-xs font-semibold text-zinc-100 line-clamp-1">{toast.title}</p>
            {toast.detail && (
              <p className="text-[11px] text-zinc-400 line-clamp-2">{toast.detail}</p>
            )}
          </div>

          <div className="flex items-center justify-end">
            <button
              type="button"
              onClick={() => onViewTasks(toast)}
              className="inline-flex items-center gap-1 rounded-lg border border-amber-500/35 bg-amber-500/15 hover:bg-amber-500/25 px-2.5 py-1 text-[11px] font-medium text-amber-200 transition"
            >
              <span>View Tasks</span>
              <ArrowRight className="h-3 w-3" aria-hidden="true" />
            </button>
          </div>
        </div>
      ))}
    </div>
  );
}
