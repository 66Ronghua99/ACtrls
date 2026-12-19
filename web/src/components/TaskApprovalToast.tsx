import React from "react";
import { AlertCircle, ArrowRight, X } from "lucide-react";
import { MAX_APPROVAL_TOASTS, type TaskApprovalToastItem } from "./tasks/tasksUtils.js";
import { useTranslation } from "../i18n/index.js";

export type { TaskApprovalToastItem };

interface Props {
  toasts: ReadonlyArray<TaskApprovalToastItem>;
  onViewTasks: (toast: TaskApprovalToastItem) => void;
  onDismiss: (id: string) => void;
}

export function TaskApprovalToast({ toasts, onViewTasks, onDismiss }: Props) {
  const { t } = useTranslation();
  const visible = toasts.slice(0, MAX_APPROVAL_TOASTS);
  if (visible.length === 0) return null;

  const localizeLabel = (raw: string) => {
    if (raw === "Needs You") return t("tasks.toast.labelNeedsYou");
    if (raw === "Approval Needed") return t("tasks.toast.labelApprovalNeeded");
    return raw;
  };
  const localizeTitle = (raw: string) => {
    if (raw === "Bot needs your input") return t("tasks.toast.defaultAskTitle");
    if (raw === "Task Group") return t("tasks.toast.defaultGroupTitle");
    return raw;
  };
  const localizeDetail = (raw: string) => {
    if (raw === "Task group ready for your approval") return t("tasks.toast.defaultGroupDetail");
    return raw;
  };

  return (
    <div
      role="region"
      aria-live="polite"
      aria-label={t("tasks.toast.regionAria")}
      className="pointer-events-none fixed top-14 right-3 left-3 sm:left-auto sm:w-96 z-40 flex flex-col gap-2"
    >
      {visible.map((toast) => (
        <div
          key={toast.id}
          role="status"
          data-testid={`task-approval-toast-${toast.id}`}
          className="pointer-events-auto rounded-xl border border-warning-line bg-surface/95 backdrop-blur-md p-3 shadow-2xl space-y-2"
        >
          <div className="flex items-start justify-between gap-2">
            <div className="flex items-center gap-1.5 min-w-0">
              <AlertCircle className="h-3.5 w-3.5 text-warning shrink-0" aria-hidden="true" />
              <span className="rounded bg-warning-subtle px-1.5 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-warning shrink-0">
                {localizeLabel(toast.label)}
              </span>
              {toast.subtitle && (
                <span className="text-[11px] text-fg-muted truncate">{toast.subtitle}</span>
              )}
            </div>
            <button
              type="button"
              onClick={() => onDismiss(toast.id)}
              aria-label={t("tasks.toast.dismissAria")}
              title={t("common.dismiss")}
              className="h-5 w-5 inline-flex items-center justify-center rounded-md text-fg-muted hover:bg-hover hover:text-fg transition shrink-0"
            >
              <X className="h-3.5 w-3.5" />
            </button>
          </div>

          <div className="space-y-0.5">
            <p className="text-xs font-semibold text-fg line-clamp-1">
              {localizeTitle(toast.title)}
            </p>
            {toast.detail && (
              <p className="text-[11px] text-fg-muted line-clamp-2">
                {localizeDetail(toast.detail)}
              </p>
            )}
          </div>

          <div className="flex items-center justify-end">
            <button
              type="button"
              onClick={() => onViewTasks(toast)}
              className="inline-flex items-center gap-1 rounded-lg border border-warning-line bg-warning-subtle hover:opacity-90 px-2.5 py-1 text-[11px] font-medium text-warning transition"
            >
              <span>{t("tasks.toast.viewWorkflow")}</span>
              <ArrowRight className="h-3 w-3" aria-hidden="true" />
            </button>
          </div>
        </div>
      ))}
    </div>
  );
}
