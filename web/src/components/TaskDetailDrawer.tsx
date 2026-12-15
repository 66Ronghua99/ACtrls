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
  Terminal,
  X,
  XCircle,
} from "lucide-react";
import type {
  ACtrlsClient,
  SessionSummary,
  TaskDetailResponse,
  TaskEventItem,
  VaultKeyManager,
} from "@actrls/protocol";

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
  client: ACtrlsClient;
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

export function statusBadgeClass(status: string): string {
  switch (status) {
    case "completed":
      return "bg-emerald-500/15 text-emerald-300 border-emerald-500/25";
    case "running":
    case "gate_checking":
      return "bg-sky-500/15 text-sky-300 border-sky-500/25";
    case "ready":
      return "bg-indigo-500/15 text-indigo-300 border-indigo-500/25";
    case "staged":
      return "bg-zinc-500/15 text-zinc-300 border-zinc-500/25";
    case "needs_you":
    case "pending_approval":
      return "bg-amber-500/15 text-amber-300 border-amber-500/30";
    case "failed":
      return "bg-rose-500/15 text-rose-300 border-rose-500/25";
    case "cancelled":
      return "bg-zinc-500/15 text-zinc-400 border-zinc-500/25";
    default:
      return "bg-white/[0.06] text-zinc-300 border-white/[0.1]";
  }
}

export function taskGroupStatusBadgeClass(status: string): string {
  switch (status) {
    case "active":
      return "bg-emerald-500/15 text-emerald-300 border-emerald-500/25";
    case "paused":
    case "pending_approval":
      return "bg-amber-500/15 text-amber-300 border-amber-500/30";
    case "draft":
      return "bg-indigo-500/15 text-indigo-300 border-indigo-500/25";
    case "archived":
      return "bg-zinc-500/15 text-zinc-400 border-zinc-500/25";
    default:
      return "bg-white/[0.06] text-zinc-300 border-white/[0.1]";
  }
}

export interface WaitingReasonMeta {
  label: string;
  kind: "lock" | "deps" | "group" | "other";
}

export function formatWaitingReason(reason?: string): WaitingReasonMeta | null {
  const raw = (reason ?? "").trim();
  if (!raw) return null;
  if (raw.startsWith("waiting_lock:")) {
    return {
      label: `Waiting on lock: ${raw.slice("waiting_lock:".length)}`,
      kind: "lock",
    };
  }
  if (raw.startsWith("lock:")) {
    return {
      label: `Waiting on lock: ${raw.slice("lock:".length)}`,
      kind: "lock",
    };
  }
  if (raw === "waiting_dependencies") {
    return { label: "Waiting on deps", kind: "deps" };
  }
  if (raw === "waiting_group_paused") {
    return { label: "Group paused", kind: "group" };
  }
  if (raw === "waiting_group_limit") {
    return { label: "Group limit", kind: "group" };
  }
  if (raw === "waiting_group_approval") {
    return { label: "Awaiting group approval", kind: "group" };
  }
  return { label: raw, kind: "other" };
}

export function waitingReasonBadgeClass(kind: WaitingReasonMeta["kind"]): string {
  switch (kind) {
    case "lock":
      return "bg-amber-500/15 text-amber-300 border-amber-500/30";
    case "deps":
      return "bg-violet-500/15 text-violet-300 border-violet-500/30";
    case "group":
      return "bg-sky-500/15 text-sky-300 border-sky-500/30";
    default:
      return "bg-zinc-500/15 text-zinc-300 border-zinc-500/30";
  }
}

export function TaskDetailWaitingCallout({
  task,
}: {
  task: TaskDetailResponse["task"];
}) {
  if (task.status !== "ready") return null;
  const waiting = formatWaitingReason(task.waiting_reason);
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
          Queued in <span className="font-mono">ready</span> state and will dispatch automatically
          once unblocked.
          {waiting.kind === "deps" && task.depends_on && task.depends_on.length > 0 && (
            <span className="ml-1 font-mono">
              (deps: {task.depends_on.join(", ")}
              {task.depends_mode === "chain" ? " · chain" : ""})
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
      className="inline-flex items-center gap-1 rounded border border-indigo-500/25 bg-indigo-500/15 px-1.5 py-0.5 font-mono text-[10.5px] text-indigo-300"
    >
      <Layers className="h-3 w-3 shrink-0" />
      {taskGroupId}
    </span>
  );
}

function eventIcon(kind: string) {
  switch (kind) {
    case "command":
      return <Terminal className="h-3.5 w-3.5 text-sky-400 shrink-0" />;
    case "file":
      return <FileCode2 className="h-3.5 w-3.5 text-indigo-400 shrink-0" />;
    case "gate":
      return <CheckCircle2 className="h-3.5 w-3.5 text-emerald-400 shrink-0" />;
    case "ask":
      return <AlertTriangle className="h-3.5 w-3.5 text-amber-400 shrink-0" />;
    case "error":
      return <XCircle className="h-3.5 w-3.5 text-rose-400 shrink-0" />;
    case "emit":
      return <ArrowRight className="h-3.5 w-3.5 text-violet-400 shrink-0" />;
    default:
      return <Clock className="h-3.5 w-3.5 text-zinc-400 shrink-0" />;
  }
}

function formatTime(unixSec?: number): string {
  if (!unixSec) return "";
  try {
    return new Date(unixSec * 1000).toLocaleTimeString([], {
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
      setErr(e instanceof Error ? e.message : "Failed to load task detail");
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
      setErr(e instanceof Error ? e.message : "Action failed");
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
      className="fixed inset-0 z-50 flex justify-end bg-black/60 backdrop-blur-xs"
      onClick={onClose}
    >
      <div
        role="dialog"
        aria-label="Task detail"
        onClick={(e) => e.stopPropagation()}
        className="w-full max-w-2xl h-full bg-[#0E1016] border-l border-white/[0.08] flex flex-col overflow-hidden shadow-2xl"
      >
        {/* Header */}
        <div className="px-4 py-3 border-b border-white/[0.07] flex items-center justify-between gap-2 shrink-0 bg-[#0B0D12]">
          <div className="min-w-0 flex-1">
            <div className="flex flex-wrap items-center gap-2">
              <span className="font-mono text-[11px] text-zinc-400">{taskId}</span>
              {detail && (
                <span
                  className={`inline-flex items-center rounded-md border px-1.5 py-0.5 text-[10.5px] font-medium ${statusBadgeClass(
                    detail.task.status
                  )}`}
                >
                  {detail.task.status}
                </span>
              )}
              {detail && (
                <span className="rounded bg-white/[0.06] px-1.5 py-0.5 font-mono text-[10.5px] text-zinc-300">
                  {detail.task.type}
                </span>
              )}
              {detail && <TaskGroupBadge taskGroupId={detail.task.task_group_id} />}
            </div>
            <h2 className="text-sm font-semibold text-zinc-100 truncate mt-0.5">
              {detail?.task.title ?? "Loading task..."}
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
                    title: `${detail?.task.assigned_bot_id || "Bot"} · ${detail?.task.title || taskId}`,
                    status: deriveBotSessionStatus(latestSessionRun.status, detail?.task.status),
                  })
                }
                className="h-7 inline-flex items-center gap-1 rounded-md border border-indigo-400/30 bg-indigo-500/15 hover:bg-indigo-500/25 px-2.5 text-xs font-medium text-indigo-200 transition"
              >
                <ExternalLink className="h-3 w-3" />
                <span>Open Bot Session</span>
              </button>
            )}
            <button
              type="button"
              onClick={onClose}
              aria-label="Close task detail"
              className="h-7 w-7 inline-flex items-center justify-center rounded-md text-zinc-400 hover:bg-white/[0.07] hover:text-zinc-100"
            >
              <X className="h-4 w-4" />
            </button>
          </div>
        </div>

        {/* Body */}
        <div className="flex-1 overflow-y-auto p-4 space-y-4">
          {err && (
            <div className="rounded-lg border border-rose-500/30 bg-rose-950/30 px-3 py-2 text-xs text-rose-200">
              {err}
            </div>
          )}

          {loading && !detail && (
            <div className="text-xs text-zinc-500 py-8 text-center">Loading task details...</div>
          )}

          {detail && (
            <>
              {/* Open Needs You Asks */}
              {openAsks.length > 0 && (
                <div className="space-y-2">
                  {openAsks.map((ask) => (
                    <div
                      key={ask.id}
                      className="rounded-xl border border-amber-500/35 bg-amber-950/20 p-3 space-y-2.5"
                    >
                      <div className="flex items-center gap-2 text-xs font-semibold text-amber-200">
                        <ShieldAlert className="h-4 w-4 text-amber-400 shrink-0" />
                        <span>Needs You ({ask.kind})</span>
                      </div>
                      <p className="text-xs text-zinc-200 whitespace-pre-wrap">{ask.prompt}</p>
                      <input
                        type="text"
                        placeholder="Optional feedback note..."
                        value={noteByAsk[ask.id] ?? ""}
                        onChange={(e) =>
                          setNoteByAsk((prev) => ({ ...prev, [ask.id]: e.target.value }))
                        }
                        className="w-full rounded-lg border border-white/[0.08] bg-[#0B0D12] px-2.5 py-1.5 text-xs text-zinc-100 placeholder:text-zinc-500 focus:outline-none focus:border-amber-400/50"
                      />
                      <div className="flex flex-wrap gap-2">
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
                            className="h-7 rounded-md bg-emerald-600 hover:bg-emerald-500 px-3 text-xs font-medium text-white disabled:opacity-50"
                          >
                            Retry Task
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
                            className="h-7 rounded-md bg-emerald-600 hover:bg-emerald-500 px-3 text-xs font-medium text-white disabled:opacity-50"
                          >
                            {ask.kind === "human_finish" ? "Acknowledge" : "Approve"}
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
                            className="h-7 rounded-md border border-amber-500/35 bg-amber-500/15 hover:bg-amber-500/25 px-3 text-xs font-medium text-amber-200 disabled:opacity-50"
                          >
                            {ask.kind === "approval_complete" ? "Reject & Retry" : "Reject"}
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
                          className="h-7 rounded-md border border-rose-500/30 bg-rose-500/10 hover:bg-rose-500/20 px-3 text-xs font-medium text-rose-200 disabled:opacity-50"
                        >
                          Cancel Task
                        </button>
                      </div>
                    </div>
                  ))}
                </div>
              )}

              {/* Waiting Reason Callout */}
              <TaskDetailWaitingCallout task={detail.task} />

              {/* Decision Summary Card */}
              <div className="rounded-xl border border-white/[0.07] bg-[#13161F] p-3.5 space-y-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex flex-wrap items-center gap-2 text-xs text-zinc-300">
                    <span className="inline-flex items-center gap-1">
                      <Bot className="h-3.5 w-3.5 text-zinc-400" />
                      <strong>{detail.task.assigned_bot_id || detail.task.target_bot_id || "Unassigned"}</strong>
                    </span>
                    {detail.task.assigned_cli && (
                      <span className="font-mono text-[11px] text-zinc-400">
                        ({detail.task.assigned_cli})
                      </span>
                    )}
                    {detail.task.branch_name && (
                      <span className="inline-flex items-center gap-1 rounded bg-white/[0.05] px-1.5 py-0.5 font-mono text-[11px] text-sky-300">
                        <GitBranch className="h-3 w-3" />
                        {detail.task.branch_name}
                      </span>
                    )}
                  </div>
                  <div className="flex items-center gap-1.5">
                    {detail.task.status === "ready" && detail.task.type !== "finish" && (
                      <span
                        title={
                          formatWaitingReason(detail.task.waiting_reason)?.label ??
                          "Queued and waiting for an available bot concurrency slot"
                        }
                        className="h-6 inline-flex items-center gap-1 rounded border border-indigo-500/25 bg-indigo-500/10 px-2 text-[11px] font-medium text-indigo-200"
                      >
                        <Clock className="h-3 w-3" />
                        Queued
                      </span>
                    )}
                    {canResumeTask(detail.task.status, detail.task.type, detail.runs) && (
                      <button
                        type="button"
                        disabled={busy}
                        title="Queue in-place resume in the same session and worktree"
                        onClick={() =>
                          void sendSigned("resume_task", { task_id: detail.task.id })
                        }
                        className="h-6 inline-flex items-center gap-1 rounded border border-emerald-500/30 bg-emerald-500/15 hover:bg-emerald-500/25 px-2 text-[11px] font-medium text-emerald-200 disabled:opacity-50"
                      >
                        <Play className="h-3 w-3" />
                        Resume
                      </button>
                    )}
                    {detail.task.status !== "running" &&
                      detail.task.status !== "gate_checking" &&
                      detail.task.type !== "finish" && (
                        <button
                          type="button"
                          disabled={busy}
                          title="Start a clean retry with a fresh session and worktree"
                          onClick={() =>
                            void sendSigned("retry_task", { task_id: detail.task.id })
                          }
                          className="h-6 inline-flex items-center gap-1 rounded border border-white/[0.1] bg-white/[0.04] hover:bg-white/[0.08] px-2 text-[11px] text-zinc-200 disabled:opacity-50"
                        >
                          <RotateCcw className="h-3 w-3" />
                          Retry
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
                          className="h-6 inline-flex items-center gap-1 rounded border border-rose-500/25 bg-rose-500/10 hover:bg-rose-500/20 px-2 text-[11px] text-rose-200"
                        >
                          <XCircle className="h-3 w-3" />
                          Cancel
                        </button>
                      )}
                  </div>
                </div>

                {detail.task.result_summary && (
                  <div className="rounded-lg bg-emerald-950/20 border border-emerald-500/20 px-3 py-2 text-xs text-emerald-100 whitespace-pre-wrap">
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
                          className="inline-flex items-center gap-1 rounded-md border border-white/[0.08] bg-white/[0.03] px-2 py-0.5 text-[11px] text-zinc-200"
                        >
                          <span className="text-zinc-500">{k}:</span>
                          {safeHref ? (
                            <a
                              href={safeHref}
                              target="_blank"
                              rel="noopener noreferrer"
                              className="text-indigo-300 underline"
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
                  <div className="flex flex-wrap gap-1.5 pt-1 border-t border-white/[0.05]">
                    {gateEvents.map((g) => {
                      const passed = g.summary.toLowerCase().includes("passed");
                      return (
                        <span
                          key={g.id}
                          className={`inline-flex items-center gap-1 rounded-md border px-2 py-0.5 text-[11px] ${
                            passed
                              ? "border-emerald-500/25 bg-emerald-500/10 text-emerald-300"
                              : "border-rose-500/25 bg-rose-500/10 text-rose-300"
                          }`}
                        >
                          {passed ? (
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
                  <div className="text-[11px] text-zinc-400 space-y-1 pt-1 border-t border-white/[0.05]">
                    <div className="font-medium text-zinc-500 uppercase tracking-wider text-[10px]">
                      Structured Fields
                    </div>
                    <pre className="font-mono text-[11px] text-zinc-300 bg-[#0B0D12] rounded-lg p-2 overflow-x-auto">
                      {JSON.stringify(detail.fields, null, 2)}
                    </pre>
                  </div>
                )}

                {detail.body_md && (
                  <div className="text-xs text-zinc-300 whitespace-pre-wrap pt-1 border-t border-white/[0.05]">
                    {detail.body_md}
                  </div>
                )}
              </div>

              {/* Downstream Children */}
              {detail.children && detail.children.length > 0 && (
                <div className="space-y-1.5">
                  <div className="text-[11px] font-medium uppercase tracking-wider text-zinc-500">
                    Downstream Tasks ({detail.children.length})
                  </div>
                  <div className="space-y-1">
                    {detail.children.map((ch) => (
                      <button
                        key={ch.id}
                        type="button"
                        onClick={() => onSelectTask(ch.id)}
                        className="w-full flex items-center justify-between gap-2 rounded-lg border border-white/[0.07] bg-[#13161F] hover:bg-white/[0.05] px-3 py-2 text-left text-xs transition"
                      >
                        <span className="flex items-center gap-2 min-w-0">
                          <Play className="h-3 w-3 text-violet-400 shrink-0" />
                          <span className="font-mono text-[11px] text-zinc-400">{ch.type}</span>
                          <span className="text-zinc-200 truncate">{ch.title}</span>
                        </span>
                        <span
                          className={`rounded border px-1.5 py-0.5 text-[10px] ${statusBadgeClass(
                            ch.status
                          )}`}
                        >
                          {ch.status}
                        </span>
                      </button>
                    ))}
                  </div>
                </div>
              )}

              {/* Compact Behavior Audit Timeline */}
              <div className="space-y-2">
                <div className="text-[11px] font-medium uppercase tracking-wider text-zinc-500">
                  Behavior Audit Timeline ({detail.events.length})
                </div>
                {detail.events.length === 0 ? (
                  <div className="text-xs text-zinc-500 py-3">No events recorded yet.</div>
                ) : (
                  <div className="space-y-1.5">
                    {detail.events.map((ev: TaskEventItem) => {
                      const hasDetail = ev.detail && Object.keys(ev.detail).length > 0;
                      const isExpanded = Boolean(expandedEventIds[ev.id]);
                      return (
                        <div
                          key={ev.id}
                          className="rounded-lg border border-white/[0.06] bg-[#12151E] px-3 py-2 text-xs"
                        >
                          <div className="flex items-start justify-between gap-2">
                            <div className="flex items-start gap-2 min-w-0">
                              <span className="mt-0.5">{eventIcon(ev.kind)}</span>
                              <div className="min-w-0">
                                <span className="font-mono text-[10px] uppercase text-zinc-500 mr-1.5">
                                  {ev.kind}
                                </span>
                                <span className="text-zinc-200 break-words">{ev.summary}</span>
                              </div>
                            </div>
                            <span className="text-[10.5px] text-zinc-500 tabular-nums shrink-0">
                              {formatTime(ev.created_at)}
                            </span>
                          </div>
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
                                className="text-[10.5px] text-zinc-400 hover:text-zinc-200 underline"
                              >
                                {isExpanded ? "Hide detail" : "Show detail"}
                              </button>
                              {isExpanded && (
                                <pre className="mt-1 font-mono text-[10.5px] text-zinc-300 bg-[#0A0C10] rounded p-2 overflow-x-auto max-h-48">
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
