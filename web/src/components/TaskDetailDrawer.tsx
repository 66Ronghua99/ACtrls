import React, { useEffect, useRef, useState } from "react";
import {
  AlertTriangle,
  ArrowRight,
  Bot,
  CheckCircle2,
  Clock,
  ExternalLink,
  FileCode2,
  GitBranch,
  Layers,
  Lock,
  Play,
  RotateCcw,
  ShieldAlert,
  ShieldCheck,
  Terminal,
  X,
  XCircle,
} from "lucide-react";
import type {
  HydraClient,
  SessionSummary,
  TaskDetailResponse,
  TaskEventItem,
  VaultKeyManager,
} from "@hydra/protocol";
import {
  formatPermissionVerdict,
  formatTaskAskKind,
  formatTaskEventKind,
  formatTaskStatus,
  statusBadgeClass,
  taskGroupStatusBadgeClass,
  waitingReasonBadgeClass,
  type WaitingReasonKind,
} from "./tasks/tasksUtils.js";
import { InteractionCard, type InteractionAnswerPayload } from "./InteractionCard.js";
import { DEFAULT_LOCALE, translate, useTranslation, type Locale } from "../i18n/index.js";

export { statusBadgeClass, taskGroupStatusBadgeClass, waitingReasonBadgeClass };

export function buildRuntimeInteractionResolvePayload(
  askId: string,
  interactionKind: string,
  payload: InteractionAnswerPayload
): Record<string, unknown> {
  const isQuestionCancel = interactionKind === "question" && payload.decision === "cancel";
  const out: Record<string, unknown> = {
    ask_id: askId,
    decision: payload.decision ?? "submit_answers",
  };
  if (payload.decision && !isQuestionCancel) {
    out.option_id = payload.decision;
  }
  if (payload.answers) {
    out.answers = payload.answers;
  }
  if (payload.custom_texts) {
    out.custom_texts = payload.custom_texts;
  }
  return out;
}

export function deriveBotSessionStatus(
  runStatus?: string,
  taskStatus?: string
): SessionSummary["status"] {
  if (runStatus === "running") {
    if (!taskStatus || taskStatus === "running" || taskStatus === "gate_checking") {
      return "running";
    }
  }
  if (runStatus === "failed" || runStatus === "interrupted") {
    return "error";
  }
  return "idle";
}

interface Props {
  client: HydraClient;
  vault: VaultKeyManager;
  machineId: string;
  taskId: string;
  onClose: () => void;
  onSelectTask: (taskId: string) => void;
  onOpenBotSession: (opts: {
    machineId: string;
    agentType: string;
    sessionId: string;
    projectPath: string;
    title: string;
    status?: SessionSummary["status"];
  }) => void;
  onRequestUnlock: () => void;
  onMutated: () => void;
}

export function canResumeTask(
  taskStatus: string,
  taskType: string,
  runs: ReadonlyArray<{ session_id?: string }>
): boolean {
  return (
    taskStatus !== "running" &&
    taskStatus !== "gate_checking" &&
    taskStatus !== "ready" &&
    taskType !== "finish" &&
    runs.some((r) => Boolean(r.session_id))
  );
}

export interface WaitingReasonMeta {
  label: string;
  kind: WaitingReasonKind;
}

export function formatWaitingReason(
  reason?: string,
  locale: Locale = DEFAULT_LOCALE
): WaitingReasonMeta | null {
  const raw = (reason ?? "").trim();
  if (!raw) return null;
  if (raw.startsWith("waiting_lock:")) {
    return {
      label: translate(locale, "tasks.waiting.lock", {
        lock: raw.slice("waiting_lock:".length),
      }),
      kind: "lock",
    };
  }
  if (raw.startsWith("lock:")) {
    return {
      label: translate(locale, "tasks.waiting.lock", {
        lock: raw.slice("lock:".length),
      }),
      kind: "lock",
    };
  }
  if (raw === "waiting_dependencies") {
    return { label: translate(locale, "tasks.waiting.deps"), kind: "deps" };
  }
  if (raw === "waiting_group_paused") {
    return { label: translate(locale, "tasks.waiting.groupPaused"), kind: "group" };
  }
  if (raw === "waiting_group_limit") {
    return { label: translate(locale, "tasks.waiting.groupLimit"), kind: "group" };
  }
  if (raw === "waiting_group_approval") {
    return { label: translate(locale, "tasks.waiting.groupApproval"), kind: "group" };
  }
  return { label: raw, kind: "other" };
}

export function TaskDetailWaitingCallout({
  task,
}: {
  task: TaskDetailResponse["task"];
}) {
  const { t, locale } = useTranslation();
  if (task.status !== "ready") return null;
  const waiting = formatWaitingReason(task.waiting_reason, locale);
  if (!waiting) return null;
  return (
    <div
      data-testid="task-waiting-callout"
      className={`rounded-xl border px-3 py-2.5 flex items-start gap-2.5 text-xs ${waitingReasonBadgeClass(
        waiting.kind
      )}`}
    >
      {waiting.kind === "lock" ? (
        <Lock className="h-4 w-4 shrink-0 mt-0.5" />
      ) : (
        <Clock className="h-4 w-4 shrink-0 mt-0.5" />
      )}
      <div className="min-w-0 flex-1 space-y-0.5">
        <div className="font-semibold">{waiting.label}</div>
        <div className="text-[11px] opacity-85">
          {t("tasks.waiting.calloutPrefix")}
          <span className="font-mono">{formatTaskStatus("ready", locale)}</span>
          {t("tasks.waiting.calloutSuffix")}
          {waiting.kind === "deps" && task.depends_on && task.depends_on.length > 0 && (
            <span className="ml-1 font-mono">
              {t("tasks.waiting.depsInline", {
                deps: task.depends_on.join(", "),
                chain: task.depends_mode === "chain" ? t("tasks.waiting.depsChainSuffix") : "",
              })}
            </span>
          )}
        </div>
      </div>
    </div>
  );
}

export function TaskGroupBadge({ taskGroupId }: { taskGroupId?: string }) {
  if (!taskGroupId) return null;
  return (
    <span
      data-testid="task-group-badge"
      className="inline-flex items-center gap-1 rounded border border-accent-line bg-accent-subtle px-1.5 py-0.5 font-mono text-[10.5px] text-accent-text"
    >
      <Layers className="h-3 w-3 shrink-0" />
      {taskGroupId}
    </span>
  );
}

export type GateEventStatus = "passed" | "failed" | "skipped";

export function classifyGateEvent(g: TaskEventItem): GateEventStatus {
  if (g.detail?.skipped === true) return "skipped";
  if (typeof g.detail?.passed === "boolean") {
    return g.detail.passed ? "passed" : "failed";
  }
  if (typeof g.detail?.exit_code === "number") {
    return g.detail.exit_code === 0 ? "passed" : "failed";
  }
  return "failed";
}

export interface PermissionDecisionDetail {
  toolTitle?: string;
  toolKind?: string;
  verdict?: string;
  optionId?: string;
  reason?: string;
}

function readDetailString(detail: Record<string, unknown> | undefined, key: string): string | undefined {
  const val = detail?.[key];
  if (typeof val !== "string") return undefined;
  const trimmed = val.trim();
  return trimmed.length > 0 ? trimmed : undefined;
}

export function extractPermissionDecision(ev: TaskEventItem): PermissionDecisionDetail | null {
  if (ev.kind !== "permission.decision") return null;
  const d = ev.detail;
  const parsed: PermissionDecisionDetail = {
    toolTitle: readDetailString(d, "tool_title"),
    toolKind: readDetailString(d, "tool_kind"),
    verdict: readDetailString(d, "verdict"),
    optionId: readDetailString(d, "option_id"),
    reason: readDetailString(d, "reason"),
  };
  if (
    !parsed.toolTitle &&
    !parsed.toolKind &&
    !parsed.verdict &&
    !parsed.optionId &&
    !parsed.reason
  ) {
    return null;
  }
  return parsed;
}

export function permissionVerdictTone(verdict?: string): "allow" | "deny" | "other" {
  const v = (verdict ?? "").trim().toLowerCase();
  if (
    v === "allow" ||
    v === "allowed" ||
    v === "approve" ||
    v === "approved" ||
    v === "auto_approved" ||
    v === "auto-approved"
  ) {
    return "allow";
  }
  if (
    v === "deny" ||
    v === "denied" ||
    v === "reject" ||
    v === "rejected" ||
    v === "cancel" ||
    v === "cancelled"
  ) {
    return "deny";
  }
  return "other";
}

function permissionVerdictBadgeClass(verdict?: string): string {
  const tone = permissionVerdictTone(verdict);
  if (tone === "allow") return "border-success-line bg-success-subtle text-success";
  if (tone === "deny") return "border-danger-line bg-danger-subtle text-danger";
  return "border-warning-line bg-warning-subtle text-warning";
}

function eventIcon(ev: TaskEventItem) {
  switch (ev.kind) {
    case "command":
      return <Terminal className="h-3.5 w-3.5 text-info shrink-0" />;
    case "file":
      return <FileCode2 className="h-3.5 w-3.5 text-accent-text shrink-0" />;
    case "gate": {
      const status = classifyGateEvent(ev);
      if (status === "skipped") return <Clock className="h-3.5 w-3.5 text-info shrink-0" />;
      if (status === "passed") return <CheckCircle2 className="h-3.5 w-3.5 text-success shrink-0" />;
      return <XCircle className="h-3.5 w-3.5 text-danger shrink-0" />;
    }
    case "permission.decision": {
      const tone = permissionVerdictTone(readDetailString(ev.detail, "verdict"));
      if (tone === "allow") return <ShieldCheck className="h-3.5 w-3.5 text-success shrink-0" />;
      if (tone === "deny") return <ShieldAlert className="h-3.5 w-3.5 text-danger shrink-0" />;
      return <ShieldCheck className="h-3.5 w-3.5 text-warning shrink-0" />;
    }
    case "ask":
      return <AlertTriangle className="h-3.5 w-3.5 text-warning shrink-0" />;
    case "error":
      return <XCircle className="h-3.5 w-3.5 text-danger shrink-0" />;
    case "emit":
      return <ArrowRight className="h-3.5 w-3.5 text-accent-text shrink-0" />;
    default:
      return <Clock className="h-3.5 w-3.5 text-fg-muted shrink-0" />;
  }
}

function formatTime(unixSec?: number, locale: Locale = DEFAULT_LOCALE): string {
  if (!unixSec) return "";
  try {
    return new Date(unixSec * 1000).toLocaleTimeString(locale, {
      hour: "2-digit",
      minute: "2-digit",
      second: "2-digit",
    });
  } catch {
    return "";
  }
}

export function TaskDetailDrawer({
  client,
  vault,
  machineId,
  taskId,
  onClose,
  onSelectTask,
  onOpenBotSession,
  onRequestUnlock,
  onMutated,
}: Props) {
  const { t, locale } = useTranslation();
  const [detail, setDetail] = useState<TaskDetailResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const [noteByAsk, setNoteByAsk] = useState<Record<string, string>>({});
  const [expandedEventIds, setExpandedEventIds] = useState<Record<number, boolean>>({});
  const reqSeqRef = useRef(0);

  const loadDetail = async () => {
    const seq = ++reqSeqRef.current;
    setLoading(true);
    setErr("");
    try {
      const resp = await client.rpc<TaskDetailResponse>(machineId, "get_task_detail", {
        task_id: taskId,
      });
      if (seq !== reqSeqRef.current) return;
      if (resp.error) {
        setErr(resp.error.message);
      } else if (resp.payload) {
        setDetail(resp.payload);
      }
    } catch (e) {
      if (seq !== reqSeqRef.current) return;
      setErr(e instanceof Error ? e.message : t("tasks.detail.loadFailed"));
    } finally {
      if (seq === reqSeqRef.current) {
        setLoading(false);
      }
    }
  };

  useEffect(() => {
    void loadDetail();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [machineId, taskId]);

  const sendSigned = async (action: string, payload: unknown) => {
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setBusy(true);
    setErr("");
    try {
      const env = await vault.signWriteEnvelope(machineId, action, payload);
      const resp = await client.rpc(machineId, action, env);
      if (resp.error) {
        setErr(resp.error.message);
        return;
      }
      await loadDetail();
      onMutated();
    } catch (e) {
      setErr(e instanceof Error ? e.message : t("tasks.detail.actionFailed"));
    } finally {
      setBusy(false);
    }
  };

  const latestSessionRun = detail?.runs
    .slice()
    .reverse()
    .find((r) => r.session_id && r.agent_type);

  const openAsks = (detail?.asks ?? []).filter((a) => a.status === "open");
  const gateEvents = (detail?.events ?? []).filter((e) => e.kind === "gate");

  return (
    <div
      className="fixed inset-0 z-50 flex justify-end bg-overlay backdrop-blur-xs"
      onClick={onClose}
    >
      <div
        role="dialog"
        aria-label={t("tasks.detail.dialogAria")}
        onClick={(e) => e.stopPropagation()}
        className="w-full max-w-2xl h-full bg-surface border-l border-line flex flex-col overflow-hidden shadow-2xl"
      >
        {/* Header */}
        <div className="px-3 sm:px-4 py-2.5 sm:py-3 border-b border-line-subtle flex items-center justify-between gap-2 shrink-0 bg-surface-subtle">
          <div className="min-w-0 flex-1">
            <div className="flex flex-wrap items-center gap-2">
              <span className="font-mono text-[11px] text-fg-muted">{taskId}</span>
              {detail && (
                <span
                  className={`inline-flex items-center rounded-md border px-1.5 py-0.5 text-[10.5px] font-medium ${statusBadgeClass(
                    detail.task.status
                  )}`}
                >
                  {formatTaskStatus(detail.task.status, locale)}
                </span>
              )}
              {detail && (
                <span className="rounded border border-line-subtle bg-elevated px-1.5 py-0.5 font-mono text-[10.5px] text-fg-secondary">
                  {detail.task.type}
                </span>
              )}
              {detail && <TaskGroupBadge taskGroupId={detail.task.task_group_id} />}
            </div>
            <h2 className="text-sm font-semibold text-fg truncate mt-0.5">
              {detail?.task.title ?? t("tasks.detail.loadingTitle")}
            </h2>
          </div>
          <div className="flex items-center gap-1.5 shrink-0">
            {latestSessionRun && (
              <button
                type="button"
                onClick={() =>
                  onOpenBotSession({
                    machineId,
                    agentType: latestSessionRun.agent_type,
                    sessionId: latestSessionRun.session_id!,
                    projectPath:
                      latestSessionRun.worktree_path || detail?.task.project_root || "",
                    title: `${detail?.task.assigned_bot_id || t("tasks.detail.botFallbackName")} · ${detail?.task.title || taskId}`,
                    status: deriveBotSessionStatus(latestSessionRun.status, detail?.task.status),
                  })
                }
                aria-label={t("tasks.detail.openBotSession")}
                title={t("tasks.detail.openBotSession")}
                className="h-7 inline-flex items-center gap-1 rounded-md border border-accent-line bg-accent-subtle hover:opacity-90 px-2 sm:px-2.5 text-xs font-medium text-accent-text transition"
              >
                <ExternalLink className="h-3 w-3 shrink-0" />
                <span className="sm:hidden">{t("tasks.detail.sessionShort")}</span>
                <span className="hidden sm:inline">{t("tasks.detail.openBotSession")}</span>
              </button>
            )}
            <button
              type="button"
              onClick={onClose}
              aria-label={t("tasks.detail.closeAria")}
              className="h-7 w-7 inline-flex items-center justify-center rounded-md text-fg-muted hover:bg-hover hover:text-fg"
            >
              <X className="h-4 w-4" />
            </button>
          </div>
        </div>

        {/* Body */}
        <div className="flex-1 overflow-y-auto p-4 space-y-4">
          {err && (
            <div className="rounded-lg border border-danger-line bg-danger-subtle px-3 py-2 text-xs text-danger">
              {err}
            </div>
          )}

          {loading && !detail && (
            <div className="text-xs text-fg-muted py-8 text-center">
              {t("tasks.detail.loadingBody")}
            </div>
          )}

          {detail && (
            <>
              {/* Open Needs You Asks */}
              {openAsks.length > 0 && (
                <div className="space-y-2">
                  {openAsks.map((ask) => {
                    if (ask.kind === "runtime_interaction" && ask.interaction) {
                      const interaction = ask.interaction;
                      return (
                        <div
                          key={ask.id}
                          data-testid={`runtime-interaction-ask-${ask.id}`}
                          className="rounded-xl border border-warning-line bg-warning-subtle p-3 space-y-2.5"
                        >
                          <div className="flex items-center gap-2 text-xs font-semibold text-warning">
                            <ShieldAlert className="h-4 w-4 text-warning shrink-0" />
                            <span>
                              {t("tasks.detail.needsYouKind", {
                                kind: formatTaskAskKind(ask.kind, locale),
                              })}
                            </span>
                          </div>
                          <InteractionCard
                            interactions={[interaction]}
                            submittingId={busy ? interaction.interaction_id : null}
                            onRespond={(payload) =>
                              void sendSigned(
                                "resolve_task_ask",
                                buildRuntimeInteractionResolvePayload(
                                  ask.id,
                                  interaction.kind,
                                  payload
                                )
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
                      className="rounded-xl border border-warning-line bg-warning-subtle p-3 space-y-2.5"
                    >
                      <div className="flex items-center gap-2 text-xs font-semibold text-warning">
                        <ShieldAlert className="h-4 w-4 text-warning shrink-0" />
                        <span>
                          {t("tasks.detail.needsYouKind", {
                            kind: formatTaskAskKind(ask.kind, locale),
                          })}
                        </span>
                      </div>
                      <p className="text-xs text-fg whitespace-pre-wrap">{ask.prompt}</p>
                      <input
                        type="text"
                        placeholder={t("tasks.detail.feedbackPlaceholder")}
                        value={noteByAsk[ask.id] ?? ""}
                        onChange={(e) =>
                          setNoteByAsk((prev) => ({ ...prev, [ask.id]: e.target.value }))
                        }
                        className="w-full rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg placeholder:text-fg-faint focus:outline-none focus:border-warning-line"
                      />
                      <div className="flex flex-wrap gap-2">
                        {isRemoteFetchAsk ? (
                          <>
                            <button
                              type="button"
                              disabled={busy}
                              onClick={() =>
                                void sendSigned("resolve_task_ask", {
                                  ask_id: ask.id,
                                  decision: "retry",
                                  note: noteByAsk[ask.id] ?? "",
                                })
                              }
                              className="h-7 rounded-md bg-success-solid hover:opacity-90 px-3 text-xs font-medium text-accent-fg disabled:opacity-50"
                            >
                              {t("tasks.detail.retryRemote")}
                            </button>
                            <button
                              type="button"
                              disabled={busy}
                              onClick={() =>
                                void sendSigned("resolve_task_ask", {
                                  ask_id: ask.id,
                                  decision: "approve",
                                  note: noteByAsk[ask.id] ?? "",
                                })
                              }
                              className="h-7 rounded-md border border-accent-line bg-accent-subtle hover:opacity-90 px-3 text-xs font-medium text-accent-text disabled:opacity-50"
                            >
                              {t("tasks.detail.useLocalBranch")}
                            </button>
                            <button
                              type="button"
                              disabled={busy}
                              onClick={() =>
                                void sendSigned("resolve_task_ask", {
                                  ask_id: ask.id,
                                  decision: "cancel",
                                  note: noteByAsk[ask.id] ?? "",
                                })
                              }
                              className="h-7 rounded-md border border-danger-line bg-danger-subtle hover:opacity-90 px-3 text-xs font-medium text-danger disabled:opacity-50"
                            >
                              {t("common.cancel")}
                            </button>
                          </>
                        ) : (
                          <>
                            {ask.kind === "gate_exhausted" ? (
                              <button
                                type="button"
                                disabled={busy}
                                onClick={() =>
                                  void sendSigned("resolve_task_ask", {
                                    ask_id: ask.id,
                                    decision: "retry",
                                    note: noteByAsk[ask.id] ?? "",
                                  })
                                }
                                className="h-7 rounded-md bg-success-solid hover:opacity-90 px-3 text-xs font-medium text-accent-fg disabled:opacity-50"
                              >
                                {t("tasks.detail.retryTask")}
                              </button>
                            ) : (
                              <button
                                type="button"
                                disabled={busy}
                                onClick={() =>
                                  void sendSigned("resolve_task_ask", {
                                    ask_id: ask.id,
                                    decision: ask.kind === "human_finish" ? "acknowledge" : "approve",
                                    note: noteByAsk[ask.id] ?? "",
                                  })
                                }
                                className="h-7 rounded-md bg-success-solid hover:opacity-90 px-3 text-xs font-medium text-accent-fg disabled:opacity-50"
                              >
                                {ask.kind === "human_finish"
                                  ? t("tasks.detail.acknowledge")
                                  : t("tasks.detail.approve")}
                              </button>
                            )}
                            {(ask.kind === "approval_complete" || ask.kind === "bot_question") && (
                              <button
                                type="button"
                                disabled={busy}
                                onClick={() =>
                                  void sendSigned("resolve_task_ask", {
                                    ask_id: ask.id,
                                    decision: "reject",
                                    note: noteByAsk[ask.id] ?? "",
                                  })
                                }
                                className="h-7 rounded-md border border-warning-line bg-surface hover:bg-hover px-3 text-xs font-medium text-warning disabled:opacity-50"
                              >
                                {ask.kind === "approval_complete"
                                  ? t("tasks.detail.rejectRetry")
                                  : t("tasks.detail.reject")}
                              </button>
                            )}
                            <button
                              type="button"
                              disabled={busy}
                              onClick={() =>
                                void sendSigned("resolve_task_ask", {
                                  ask_id: ask.id,
                                  decision: "cancel",
                                  note: noteByAsk[ask.id] ?? "",
                                })
                              }
                              className="h-7 rounded-md border border-danger-line bg-danger-subtle hover:opacity-90 px-3 text-xs font-medium text-danger disabled:opacity-50"
                            >
                              {t("tasks.detail.cancelTask")}
                            </button>
                          </>
                        )}
                      </div>
                    </div>
                    );
                  })}
                </div>
              )}

              {/* Waiting Reason Callout */}
              <TaskDetailWaitingCallout task={detail.task} />

              {/* Decision Summary Card */}
              <div className="rounded-xl border border-line-subtle bg-elevated p-3.5 space-y-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex flex-wrap items-center gap-2 text-xs text-fg-secondary">
                    <span className="inline-flex items-center gap-1">
                      <Bot className="h-3.5 w-3.5 text-fg-muted" />
                      <strong>
                        {detail.task.assigned_bot_id ||
                          detail.task.target_bot_id ||
                          t("tasks.detail.unassigned")}
                      </strong>
                    </span>
                    {detail.task.assigned_cli && (
                      <span className="font-mono text-[11px] text-fg-muted">
                        ({detail.task.assigned_cli})
                      </span>
                    )}
                    {detail.task.branch_name && (
                      <span className="inline-flex items-center gap-1 rounded border border-line-subtle bg-surface px-1.5 py-0.5 font-mono text-[11px] text-info">
                        <GitBranch className="h-3 w-3" />
                        {detail.task.branch_name}
                      </span>
                    )}
                  </div>
                  <div className="flex items-center gap-1.5">
                    {detail.task.status === "ready" && detail.task.type !== "finish" && (
                      <span
                        title={
                          formatWaitingReason(detail.task.waiting_reason, locale)?.label ??
                          t("tasks.detail.queuedTitle")
                        }
                        className="h-6 inline-flex items-center gap-1 rounded border border-accent-line bg-accent-subtle px-2 text-[11px] font-medium text-accent-text"
                      >
                        <Clock className="h-3 w-3" />
                        {t("tasks.detail.queued")}
                      </span>
                    )}
                    {canResumeTask(detail.task.status, detail.task.type, detail.runs) && (
                      <button
                        type="button"
                        disabled={busy}
                        title={t("tasks.detail.resumeTitle")}
                        onClick={() =>
                          void sendSigned("resume_task", { task_id: detail.task.id })
                        }
                        className="h-6 inline-flex items-center gap-1 rounded border border-success-line bg-success-subtle hover:opacity-90 px-2 text-[11px] font-medium text-success disabled:opacity-50"
                      >
                        <Play className="h-3 w-3" />
                        {t("tasks.detail.resume")}
                      </button>
                    )}
                    {detail.task.status !== "running" &&
                      detail.task.status !== "gate_checking" &&
                      detail.task.type !== "finish" && (
                        <button
                          type="button"
                          disabled={busy}
                          title={t("tasks.detail.retryTitle")}
                          onClick={() =>
                            void sendSigned("retry_task", { task_id: detail.task.id })
                          }
                          className="h-6 inline-flex items-center gap-1 rounded border border-line bg-surface hover:bg-hover px-2 text-[11px] text-fg-secondary disabled:opacity-50"
                        >
                          <RotateCcw className="h-3 w-3" />
                          {t("common.retry")}
                        </button>
                      )}
                    {detail.task.status !== "completed" &&
                      detail.task.status !== "cancelled" && (
                        <button
                          type="button"
                          disabled={busy}
                          onClick={() =>
                            void sendSigned("cancel_task", {
                              task_id: detail.task.id,
                              reason: "Cancelled by owner",
                            })
                          }
                          className="h-6 inline-flex items-center gap-1 rounded border border-danger-line bg-danger-subtle hover:opacity-90 px-2 text-[11px] text-danger"
                        >
                          <XCircle className="h-3 w-3" />
                          {t("common.cancel")}
                        </button>
                      )}
                  </div>
                </div>

                {detail.task.result_summary && (
                  <div className="rounded-lg bg-success-subtle border border-success-line px-3 py-2 text-xs text-success whitespace-pre-wrap">
                    {detail.task.result_summary}
                  </div>
                )}

                {detail.task.deliverables && Object.keys(detail.task.deliverables).length > 0 && (
                  <div className="flex flex-wrap gap-1.5">
                    {Object.entries(detail.task.deliverables).map(([k, v]) => {
                      let safeHref: string | null = null;
                      try {
                        const parsed = new URL(v.trim());
                        if (parsed.protocol === "http:" || parsed.protocol === "https:") {
                          safeHref = parsed.toString();
                        }
                      } catch {
                        safeHref = null;
                      }
                      return (
                        <span
                          key={k}
                          className="inline-flex items-center gap-1 rounded-md border border-line bg-surface px-2 py-0.5 text-[11px] text-fg"
                        >
                          <span className="text-fg-muted">{k}:</span>
                          {safeHref ? (
                            <a
                              href={safeHref}
                              target="_blank"
                              rel="noopener noreferrer"
                              className="text-accent-text underline"
                            >
                              {v}
                            </a>
                          ) : (
                            <span className="font-mono">{v}</span>
                          )}
                        </span>
                      );
                    })}
                  </div>
                )}

                {gateEvents.length > 0 && (
                  <div className="flex flex-wrap gap-1.5 pt-1 border-t border-line-subtle">
                    {gateEvents.map((g) => {
                      const gateStatus = classifyGateEvent(g);
                      const badgeClass =
                        gateStatus === "skipped"
                          ? "border-info-line bg-info-subtle text-info"
                          : gateStatus === "passed"
                            ? "border-success-line bg-success-subtle text-success"
                            : "border-danger-line bg-danger-subtle text-danger";
                      return (
                        <span
                          key={g.id}
                          data-gate-status={gateStatus}
                          className={`inline-flex items-center gap-1 rounded-md border px-2 py-0.5 text-[11px] ${badgeClass}`}
                        >
                          {gateStatus === "skipped" ? (
                            <Clock className="h-3 w-3" />
                          ) : gateStatus === "passed" ? (
                            <CheckCircle2 className="h-3 w-3" />
                          ) : (
                            <XCircle className="h-3 w-3" />
                          )}
                          {g.summary}
                        </span>
                      );
                    })}
                  </div>
                )}

                {detail.fields && Object.keys(detail.fields).length > 0 && (
                  <div className="text-[11px] text-fg-muted space-y-1 pt-1 border-t border-line-subtle">
                    <div className="font-medium text-fg-muted uppercase tracking-wider text-[10px]">
                      {t("tasks.detail.structuredFields")}
                    </div>
                    <pre className="font-mono text-[11px] text-code-fg bg-code border border-line-subtle rounded-lg p-2 overflow-x-auto">
                      {JSON.stringify(detail.fields, null, 2)}
                    </pre>
                  </div>
                )}

                {detail.body_md && (
                  <div className="text-xs text-fg-secondary whitespace-pre-wrap pt-1 border-t border-line-subtle">
                    {detail.body_md}
                  </div>
                )}
              </div>

              {/* Downstream Children */}
              {detail.children && detail.children.length > 0 && (
                <div className="space-y-1.5">
                  <div className="text-[11px] font-medium uppercase tracking-wider text-fg-muted">
                    {t("tasks.detail.downstreamTasks", { count: detail.children.length })}
                  </div>
                  <div className="space-y-1">
                    {detail.children.map((ch) => (
                      <button
                        key={ch.id}
                        type="button"
                        onClick={() => onSelectTask(ch.id)}
                        className="w-full flex items-center justify-between gap-2 rounded-lg border border-line-subtle bg-elevated hover:bg-hover px-3 py-2 text-left text-xs transition"
                      >
                        <span className="flex items-center gap-2 min-w-0">
                          <Play className="h-3 w-3 text-accent-text shrink-0" />
                          <span className="font-mono text-[11px] text-fg-muted">{ch.type}</span>
                          <span className="text-fg truncate">{ch.title}</span>
                        </span>
                        <span
                          className={`rounded border px-1.5 py-0.5 text-[10px] ${statusBadgeClass(
                            ch.status
                          )}`}
                        >
                          {formatTaskStatus(ch.status, locale)}
                        </span>
                      </button>
                    ))}
                  </div>
                </div>
              )}

              {/* Compact Behavior Audit Timeline */}
              <div className="space-y-2">
                <div className="text-[11px] font-medium uppercase tracking-wider text-fg-muted">
                  {t("tasks.detail.auditTimeline", { count: detail.events.length })}
                </div>
                {detail.events.length === 0 ? (
                  <div className="text-xs text-fg-muted py-3">{t("tasks.detail.noEvents")}</div>
                ) : (
                  <div className="space-y-1.5">
                    {detail.events.map((ev: TaskEventItem) => {
                      const hasDetail = ev.detail && Object.keys(ev.detail).length > 0;
                      const isExpanded = Boolean(expandedEventIds[ev.id]);
                      const permDecision = extractPermissionDecision(ev);
                      return (
                        <div
                          key={ev.id}
                          className="rounded-lg border border-line-subtle bg-elevated px-3 py-2 text-xs"
                        >
                          <div className="flex items-start justify-between gap-2">
                            <div className="flex items-start gap-2 min-w-0">
                              <span className="mt-0.5">{eventIcon(ev)}</span>
                              <div className="min-w-0">
                                <span className="font-mono text-[10px] uppercase text-fg-muted mr-1.5">
                                  {formatTaskEventKind(ev.kind, locale)}
                                </span>
                                <span className="text-fg break-words">{ev.summary}</span>
                              </div>
                            </div>
                            <span className="text-[10.5px] text-fg-muted tabular-nums shrink-0">
                              {formatTime(ev.created_at, locale)}
                            </span>
                          </div>
                          {permDecision && (
                            <div
                              data-testid={`permission-decision-${ev.id}`}
                              className="mt-1.5 pl-5 flex flex-wrap items-center gap-1.5 text-[11px]"
                            >
                              {permDecision.verdict && (
                                <span
                                  className={`rounded border px-1.5 py-0.5 font-mono text-[10px] font-medium ${permissionVerdictBadgeClass(
                                    permDecision.verdict
                                  )}`}
                                >
                                  {formatPermissionVerdict(permDecision.verdict, locale)}
                                </span>
                              )}
                              {permDecision.toolKind && (
                                <span className="rounded border border-line-subtle bg-surface px-1.5 py-0.5 font-mono text-[10px] text-fg-secondary">
                                  {permDecision.toolKind}
                                </span>
                              )}
                              {permDecision.toolTitle && (
                                <span className="font-medium text-fg break-all">
                                  {permDecision.toolTitle}
                                </span>
                              )}
                              {permDecision.optionId && (
                                <span className="rounded border border-line-subtle bg-surface px-1.5 py-0.5 font-mono text-[10px] text-fg-muted">
                                  {t("tasks.detail.optionLabel", { id: permDecision.optionId })}
                                </span>
                              )}
                              {permDecision.reason && (
                                <span className="text-fg-muted break-words">
                                  — {permDecision.reason}
                                </span>
                              )}
                            </div>
                          )}
                          {hasDetail && (
                            <div className="mt-1 pl-5">
                              <button
                                type="button"
                                onClick={() =>
                                  setExpandedEventIds((prev) => ({
                                    ...prev,
                                    [ev.id]: !prev[ev.id],
                                  }))
                                }
                                className="text-[10.5px] text-fg-muted hover:text-fg underline"
                              >
                                {isExpanded
                                  ? t("tasks.detail.hideDetail")
                                  : t("tasks.detail.showDetail")}
                              </button>
                              {isExpanded && (
                                <pre className="mt-1 font-mono text-[10.5px] text-code-fg bg-code border border-line-subtle rounded p-2 overflow-x-auto max-h-48">
                                  {JSON.stringify(ev.detail, null, 2)}
                                </pre>
                              )}
                            </div>
                          )}
                        </div>
                      );
                    })}
                  </div>
                )}
              </div>
            </>
          )}
        </div>
      </div>
    </div>
  );
}
