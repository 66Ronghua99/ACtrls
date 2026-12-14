import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  Archive,
  ArrowRight,
  BarChart3,
  BookOpen,
  Bot,
  Clock,
  FolderGit2,
  GitBranch,
  Globe,
  Layers,
  Plus,
  RefreshCw,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
  Trash2,
} from "lucide-react";
import type {
  ACtrlsClient,
  BotGroupSummary,
  BotSummary,
  ListBotsResponse,
  ListTasksResponse,
  ListWorktreesResponse,
  MachineInfo,
  SessionSummary,
  TaskAskItem,
  TaskMetricsResponse,
  TaskSummary,
  VaultKeyManager,
  WorktreeInfo,
} from "@actrls/protocol";
import { BotMemoryModal } from "../components/BotMemoryModal.js";
import { NewTaskModal } from "../components/NewTaskModal.js";
import { statusBadgeClass, TaskDetailDrawer } from "../components/TaskDetailDrawer.js";

interface Props {
  client: ACtrlsClient;
  vault: VaultKeyManager;
  machines: MachineInfo[];
  selectedMachineId: string | null;
  onOpenBotSession: (opts: {
    machineId: string;
    agentType: string;
    sessionId: string;
    projectPath: string;
    title: string;
    status?: SessionSummary["status"];
  }) => void;
  onRequestUnlock: () => void;
  onNeedsYouCountChange?: (count: number) => void;
  onOpenMachineSettings?: () => void;
  skillsNeedsUpdate?: boolean;
}

type ProjectSubTab = "tasks" | "groups" | "worktrees";

const STARTER_PACKS: Array<{
  id: "solo" | "dev-pr-flow" | "cron-ops" | "pr-ci-hardened";
  title: string;
  desc: string;
}> = [
  {
    id: "solo",
    title: "Solo Assistant",
    desc: "1 general.task + 1 readonly bot (agy · gemini-4-neon · high). Ready in 5 seconds.",
  },
  {
    id: "dev-pr-flow",
    title: "Dev → Review → Merge",
    desc: "3-bot pipeline with isolated git worktrees, independent review, and Owner merge approval.",
  },
  {
    id: "cron-ops",
    title: "Scheduled Ops Watcher",
    desc: "Weekday cron read-only health check bot with Needs You escalation.",
  },
  {
    id: "pr-ci-hardened",
    title: "Hardened PR + CI Queue",
    desc: "Full Dev/Review/Merge team + hourly CI/PR watcher with rate limits & strict hop caps.",
  },
];

function groupTasksByRoot(tasks: TaskSummary[]): Array<{ rootId: string; items: TaskSummary[] }> {
  const byRoot = new Map<string, TaskSummary[]>();
  for (const t of tasks) {
    const rid = t.root_id || t.id;
    const arr = byRoot.get(rid) ?? [];
    arr.push(t);
    byRoot.set(rid, arr);
  }
  const chains: Array<{ rootId: string; items: TaskSummary[]; latest: number }> = [];
  for (const [rootId, items] of byRoot.entries()) {
    items.sort((a, b) => a.hop_count - b.hop_count || a.created_at - b.created_at);
    const latest = Math.max(...items.map((x) => x.updated_at || x.created_at));
    chains.push({ rootId, items, latest });
  }
  chains.sort((a, b) => b.latest - a.latest);
  return chains.map(({ rootId, items }) => ({ rootId, items }));
}

function formatDuration(sec: number): string {
  if (!sec || sec <= 0) return "—";
  if (sec < 60) return `${Math.round(sec)}s`;
  return `${(sec / 60).toFixed(1)}m`;
}

export function TasksView({
  client,
  vault,
  machines,
  selectedMachineId,
  onOpenBotSession,
  onRequestUnlock,
  onNeedsYouCountChange,
  onOpenMachineSettings,
  skillsNeedsUpdate = false,
}: Props) {
  const activeMachine = useMemo(() => {
    if (machines.length === 0) return null;
    if (selectedMachineId) {
      const found = machines.find((m) => m.machine_id === selectedMachineId);
      if (found) return found;
    }
    return machines.find((m) => m.online) ?? machines[0];
  }, [machines, selectedMachineId]);

  const machineId = activeMachine?.machine_id ?? "";

  // "" means Global view; non-empty string means a canonical Project / Git Repo root.
  const [selectedScope, setSelectedScope] = useState<string>("");
  const [projectSubTab, setProjectSubTab] = useState<ProjectSubTab>("tasks");
  const [statusFilter, setStatusFilter] = useState<string>("all");
  const [groupFilter, setGroupFilter] = useState<string>("all");
  const [causalMode, setCausalMode] = useState<boolean>(true);

  const [botsData, setBotsData] = useState<ListBotsResponse | null>(null);
  const [tasksData, setTasksData] = useState<ListTasksResponse | null>(null);
  const [worktrees, setWorktrees] = useState<WorktreeInfo[]>([]);
  const [metrics, setMetrics] = useState<TaskMetricsResponse | null>(null);

  const [loading, setLoading] = useState(false);
  const [busyAction, setBusyAction] = useState(false);
  const [err, setErr] = useState("");
  const [copiedPrompt, setCopiedPrompt] = useState(false);

  const [detailTaskId, setDetailTaskId] = useState<string | null>(null);
  const [newTaskDefaults, setNewTaskDefaults] = useState<{
    scopeRoot: string;
    taskType?: string;
  } | null>(null);
  const [memoryTarget, setMemoryTarget] = useState<{
    scopeRoot: string;
    botId: string;
  } | null>(null);
  const [confirmArchive, setConfirmArchive] = useState(false);

  const reqSeqRef = useRef(0);

  // Reset scoped state cleanly when switching machines so Machine A data never leaks into Machine B.
  useEffect(() => {
    setBotsData(null);
    setTasksData(null);
    setWorktrees([]);
    setMetrics(null);
    setSelectedScope("");
    setGroupFilter("all");
    setDetailTaskId(null);
    setNewTaskDefaults(null);
    setMemoryTarget(null);
    setConfirmArchive(false);
  }, [machineId]);

  const refreshAll = useCallback(async () => {
    if (!machineId || !activeMachine?.online) return;
    const seq = ++reqSeqRef.current;
    setLoading(true);
    setErr("");
    try {
      const [bResp, tResp, mResp, wResp] = await Promise.all([
        client.rpc<ListBotsResponse>(machineId, "list_bots", {}),
        client.rpc<ListTasksResponse>(machineId, "list_tasks", { scope: "all", limit: 300 }),
        client.rpc<TaskMetricsResponse>(machineId, "get_task_metrics", {
          project_root: selectedScope || undefined,
        }),
        client.rpc<ListWorktreesResponse>(machineId, "list_worktrees", {
          project_root: selectedScope || undefined,
        }),
      ]);
      if (seq !== reqSeqRef.current) return;
      if (bResp.error) setErr(bResp.error.message);
      else if (bResp.payload) setBotsData(bResp.payload);

      if (tResp.error) setErr(tResp.error.message);
      else if (tResp.payload) {
        setTasksData(tResp.payload);
        onNeedsYouCountChange?.(tResp.payload.open_asks?.length ?? 0);
      }

      if (mResp.payload) setMetrics(mResp.payload);
      if (wResp.payload) setWorktrees(wResp.payload.worktrees ?? []);
    } catch (e) {
      if (seq !== reqSeqRef.current) return;
      setErr(e instanceof Error ? e.message : "Failed to load Task Hub");
    } finally {
      if (seq === reqSeqRef.current) {
        setLoading(false);
      }
    }
  }, [client, machineId, activeMachine?.online, selectedScope, onNeedsYouCountChange]);

  useEffect(() => {
    void refreshAll();
  }, [refreshAll]);

  // Debounced live refresh scoped strictly to the active machine's ephemeral task.* / bot.registry events.
  useEffect(() => {
    let timer: ReturnType<typeof setTimeout> | null = null;
    const unsub = client.subscribeEvent((frame) => {
      if (frame.type !== "event") return;
      if (frame.machine_id && frame.machine_id !== machineId) return;
      if (
        frame.action === "task.updated" ||
        frame.action === "task.ask" ||
        frame.action === "task.chain_completed" ||
        frame.action === "bot.registry"
      ) {
        if (timer !== null) clearTimeout(timer);
        timer = setTimeout(() => {
          timer = null;
          void refreshAll();
        }, 250);
      }
    });
    return () => {
      unsub();
      if (timer !== null) clearTimeout(timer);
    };
  }, [client, machineId, refreshAll]);

  const sendSigned = async (action: string, payload: unknown) => {
    if (!machineId) return;
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setBusyAction(true);
    setErr("");
    try {
      const env = await vault.signWriteEnvelope(machineId, action, payload);
      const resp = await client.rpc(machineId, action, env);
      if (resp.error) {
        setErr(resp.error.message);
        return;
      }
      await refreshAll();
    } catch (e) {
      setErr(e instanceof Error ? e.message : "Signed action failed");
    } finally {
      setBusyAction(false);
    }
  };

  const scopes = useMemo(() => {
    const raw = botsData?.scopes ?? [];
    if (raw.length === 0) {
      return [
        {
          scope_root: "",
          name: "Global",
          is_git_repo: false,
          bot_count: 0,
          running_tasks: 0,
          needs_you_count: 0,
        },
      ];
    }
    return raw;
  }, [botsData]);

  const allTasks = tasksData?.tasks ?? [];
  const allOpenAsks = tasksData?.open_asks ?? [];
  const allBots = botsData?.bots ?? [];
  const allGroups = botsData?.groups ?? [];
  const allTaskTypes = botsData?.task_types ?? [];

  const isGlobalView = selectedScope === "";

  const scopedBots = useMemo(
    () => (isGlobalView ? allBots : allBots.filter((b) => b.scope_root === selectedScope)),
    [allBots, isGlobalView, selectedScope]
  );

  const scopedGroups = useMemo(
    () => allGroups.filter((g) => g.scope_root === selectedScope),
    [allGroups, selectedScope]
  );

  const scopedTasks = useMemo(() => {
    let list = isGlobalView
      ? allTasks
      : allTasks.filter((t) => t.project_root === selectedScope);
    if (statusFilter !== "all") {
      list = list.filter((t) => t.status === statusFilter);
    }
    if (!isGlobalView && groupFilter !== "all") {
      list = list.filter((t) => t.group_id === groupFilter);
    }
    return list;
  }, [allTasks, isGlobalView, selectedScope, statusFilter, groupFilter]);

  const scopedOpenAsks = useMemo(() => {
    if (isGlobalView) return allOpenAsks;
    const taskIds = new Set(
      allTasks.filter((t) => t.project_root === selectedScope).map((t) => t.id)
    );
    return allOpenAsks.filter((a) => taskIds.has(a.task_id));
  }, [allOpenAsks, allTasks, isGlobalView, selectedScope]);

  const taskById = useMemo(() => {
    const map = new Map<string, TaskSummary>();
    for (const t of allTasks) map.set(t.id, t);
    return map;
  }, [allTasks]);

  const botById = useMemo(() => {
    const map = new Map<string, BotSummary>();
    for (const b of scopedBots) map.set(`${b.scope_root}|${b.id}`, b);
    return map;
  }, [scopedBots]);

  const globalTasksByProject = useMemo(() => {
    const map = new Map<string, { name: string; root: string; tasks: TaskSummary[] }>();
    for (const t of scopedTasks) {
      const key = t.project_root || "";
      const cur = map.get(key) ?? {
        name: t.project_root ? t.project_name || t.project_root : "Global",
        root: key,
        tasks: [],
      };
      cur.tasks.push(t);
      map.set(key, cur);
    }
    return Array.from(map.values());
  }, [scopedTasks]);

  const copyInitPrompt = () => {
    const text =
      "Use the actrl-bot-init skill to inspect this repository, ask me 2-3 preferences, and generate .actrl/task-types.yaml and .actrl/bots/*/bot.yaml + SOUL.md validated with `actrl bot validate`.";
    if (typeof navigator !== "undefined" && navigator.clipboard) {
      void navigator.clipboard.writeText(text);
    }
    setCopiedPrompt(true);
    setTimeout(() => setCopiedPrompt(false), 2000);
  };

  if (!activeMachine) {
    return (
      <div className="h-full flex items-center justify-center p-6 text-xs text-zinc-500">
        No machines enrolled yet. Enroll an agent-server to use the Task Hub.
      </div>
    );
  }

  if (!activeMachine.online) {
    return (
      <div className="h-full flex items-center justify-center p-6 text-xs text-zinc-500 text-center">
        <span>
          <strong className="text-zinc-300">{activeMachine.name}</strong> is currently offline.
          Switch to an online machine in the header to manage tasks and bots.
        </span>
      </div>
    );
  }

  const renderAskBanner = (asks: TaskAskItem[]) => {
    if (asks.length === 0) return null;
    return (
      <div className="rounded-xl border border-amber-500/35 bg-amber-950/20 p-3 space-y-2">
        <div className="flex items-center justify-between">
          <div className="flex items-center gap-2 text-xs font-semibold text-amber-200">
            <ShieldAlert className="h-4 w-4 text-amber-400" />
            <span>Needs You ({asks.length})</span>
          </div>
          <span className="text-[11px] text-amber-300/70">Ed25519 Owner decision required</span>
        </div>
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
                  onClick={() => setDetailTaskId(ask.task_id)}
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
                        void sendSigned("resolve_task_ask", {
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
                        void sendSigned("resolve_task_ask", {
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
                        void sendSigned("resolve_task_ask", {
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
                      void sendSigned("resolve_task_ask", {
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
      </div>
    );
  };

  const renderColdStartCard = (targetScope: string) => (
    <div className="rounded-2xl border border-white/[0.08] bg-[#12151E] p-4 space-y-3">
      <div className="flex items-start justify-between gap-3">
        <div>
          <div className="flex items-center gap-2 text-sm font-semibold text-zinc-100">
            <Sparkles className="h-4 w-4 text-indigo-400" />
            <span>Initialize Bots ({targetScope ? targetScope.split("/").pop() : "Global"})</span>
          </div>
          <p className="text-xs text-zinc-400 mt-1">
            No bots configured in this scope yet. Pick a Starter Pack (defaults to{" "}
            <code className="font-mono text-zinc-200">agy · gemini-4-neon · high</code>) or let any
            coding session generate custom bots via <code className="font-mono text-zinc-200">actrl-bot-init</code>.
          </p>
        </div>
        <button
          type="button"
          onClick={copyInitPrompt}
          className="h-7 shrink-0 rounded-lg border border-indigo-400/30 bg-indigo-500/15 hover:bg-indigo-500/25 px-2.5 text-[11px] font-medium text-indigo-200"
        >
          {copiedPrompt ? "Copied Skill Prompt!" : "Copy actrl-bot-init Prompt"}
        </button>
      </div>

      <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
        {STARTER_PACKS.map((p) => (
          <div
            key={p.id}
            className="rounded-xl border border-white/[0.07] bg-[#0B0D12] p-3 flex flex-col justify-between gap-2"
          >
            <div>
              <div className="text-xs font-semibold text-zinc-100">{p.title}</div>
              <p className="text-[11px] text-zinc-400 mt-0.5">{p.desc}</p>
            </div>
            <button
              type="button"
              disabled={busyAction}
              onClick={() =>
                void sendSigned("init_bot_pack", {
                  scope_root: targetScope,
                  pack: p.id,
                  auto_trust: true,
                })
              }
              className="h-7 w-full rounded-lg border border-white/[0.1] bg-white/[0.05] hover:bg-indigo-600 hover:border-indigo-500 text-xs font-medium text-zinc-100 transition disabled:opacity-50"
            >
              Initialize & Trust {p.id}
            </button>
          </div>
        ))}
      </div>
    </div>
  );

  const renderBotCard = (b: BotSummary, showScopeBadge: boolean) => (
    <div
      key={`${b.scope_root}|${b.id}`}
      className="rounded-xl border border-white/[0.07] bg-[#13161F] p-3 flex flex-col gap-2"
    >
      <div className="flex items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-1.5">
            <Bot className="h-3.5 w-3.5 text-indigo-400 shrink-0" />
            <span className="text-xs font-semibold text-zinc-100">{b.name}</span>
            <span className="font-mono text-[10.5px] text-zinc-500">({b.id})</span>
            {showScopeBadge && (
              <span className="rounded bg-white/[0.06] px-1.5 py-0.5 text-[10px] text-zinc-300">
                {b.scope_root ? b.project_name : "Global"}
              </span>
            )}
          </div>
          {b.description && <p className="text-[11px] text-zinc-400 mt-0.5">{b.description}</p>}
        </div>

        <div className="flex items-center gap-1.5 shrink-0">
          <button
            type="button"
            onClick={() => setMemoryTarget({ scopeRoot: b.scope_root, botId: b.id })}
            title="View/Edit MEMORY.md"
            className="h-6 inline-flex items-center gap-1 rounded border border-white/[0.08] bg-white/[0.03] hover:bg-white/[0.08] px-2 text-[10.5px] text-zinc-300"
          >
            <BookOpen className="h-3 w-3" />
            <span>Memory</span>
          </button>

          {b.trust_status !== "trusted" ? (
            <button
              type="button"
              disabled={busyAction}
              onClick={() =>
                void sendSigned("trust_bot", {
                  scope_root: b.scope_root,
                  bot_id: b.id,
                  config_hash: b.config_hash,
                  enabled: true,
                })
              }
              className="h-6 inline-flex items-center gap-1 rounded bg-amber-600 hover:bg-amber-500 px-2 text-[10.5px] font-medium text-white disabled:opacity-50"
            >
              <ShieldCheck className="h-3 w-3" />
              <span>{b.trust_status === "modified" ? "Re-Trust" : "Trust"}</span>
            </button>
          ) : (
            <button
              type="button"
              disabled={busyAction}
              onClick={() =>
                void sendSigned("set_bot_enabled", {
                  scope_root: b.scope_root,
                  bot_id: b.id,
                  enabled: !b.enabled,
                })
              }
              className={`h-6 rounded border px-2 text-[10.5px] font-medium transition ${
                b.enabled
                  ? "border-emerald-500/30 bg-emerald-500/15 text-emerald-300 hover:bg-emerald-500/25"
                  : "border-white/[0.1] bg-white/[0.04] text-zinc-400 hover:text-zinc-200"
              }`}
            >
              {b.enabled ? "Enabled" : "Paused"}
            </button>
          )}
        </div>
      </div>

      <div className="flex flex-wrap items-center gap-1.5 text-[10.5px] text-zinc-400">
        <span className="rounded bg-white/[0.04] px-1.5 py-0.5 font-mono text-zinc-300">
          {b.runtime.cli}
          {b.runtime.model ? ` · ${b.runtime.model}` : ""}
          {b.runtime.effort ? ` (${b.runtime.effort})` : ""}
        </span>
        <span className="rounded bg-white/[0.04] px-1.5 py-0.5">ws: {b.workspace.mode}</span>
        <span className="rounded bg-white/[0.04] px-1.5 py-0.5">
          runs: {b.active_runs}/{b.max_concurrency}
        </span>
        {b.accepts.length > 0 && (
          <span className="rounded bg-indigo-500/10 border border-indigo-500/20 px-1.5 py-0.5 font-mono text-indigo-300">
            in: {b.accepts.join(", ")}
          </span>
        )}
        {b.emits.length > 0 && (
          <span className="rounded bg-violet-500/10 border border-violet-500/20 px-1.5 py-0.5 font-mono text-violet-300">
            out: {b.emits.join(", ")}
          </span>
        )}
        {b.triggers && b.triggers.length > 0 && (
          <span className="inline-flex items-center gap-1 rounded bg-sky-500/10 border border-sky-500/20 px-1.5 py-0.5 font-mono text-sky-300">
            <Clock className="h-2.5 w-2.5" />
            {b.triggers.map((tr) => tr.schedule).join(", ")}
          </span>
        )}
      </div>

      {b.validation_error && (
        <div className="text-[11px] text-rose-300 bg-rose-950/30 border border-rose-500/20 rounded px-2 py-1">
          {b.validation_error}
        </div>
      )}
    </div>
  );

  const renderGroupCard = (g: BotGroupSummary) => (
    <div
      key={`${g.scope_root}|${g.id}`}
      className="rounded-2xl border border-white/[0.08] bg-[#10131C] p-3.5 space-y-3"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <Layers className="h-4 w-4 text-indigo-400" />
          <span className="text-xs font-semibold text-zinc-100">{g.name}</span>
          {g.has_cycle && (
            <span className="rounded bg-amber-500/15 border border-amber-500/25 px-1.5 py-0.5 text-[10px] text-amber-300">
              cyclic (hop-bounded)
            </span>
          )}
        </div>
        {g.entry_types.length > 0 && (
          <button
            type="button"
            onClick={() =>
              setNewTaskDefaults({
                scopeRoot: g.scope_root,
                taskType: g.entry_types[0],
              })
            }
            className="h-6 inline-flex items-center gap-1 rounded-md bg-indigo-600 hover:bg-indigo-500 px-2.5 text-[11px] font-medium text-white"
          >
            <Plus className="h-3 w-3" />
            <span>Dispatch {g.entry_types[0]}</span>
          </button>
        )}
      </div>

      {/* Phase 2 Visual I/O Flow Diagram */}
      {g.edges.length > 0 && (
        <div className="rounded-xl border border-white/[0.06] bg-[#0A0C10] p-2.5 overflow-x-auto">
          <div className="text-[10px] uppercase tracking-wider text-zinc-500 mb-1.5">
            I/O Flow Graph (accepts → emits)
          </div>
          <div className="flex flex-wrap items-center gap-2 text-[11px]">
            {g.edges.map((edge, idx) => (
              <div
                key={`${edge.from_bot_id}-${edge.task_type}-${edge.to_bot_id}-${idx}`}
                className="inline-flex items-center gap-1.5 rounded-lg border border-white/[0.07] bg-[#13161F] px-2 py-1"
              >
                <span className="font-mono text-zinc-300">
                  {edge.from_bot_id ? `[${edge.from_bot_id}]` : "Entry"}
                </span>
                <ArrowRight className="h-3 w-3 text-zinc-500" />
                <span className="rounded bg-indigo-500/15 px-1.5 py-0.5 font-mono text-[10.5px] text-indigo-300">
                  {edge.task_type}
                </span>
                {edge.to_bot_id && (
                  <>
                    <ArrowRight className="h-3 w-3 text-zinc-500" />
                    {edge.to_bot_id === "human" ? (
                      <span className="rounded bg-amber-500/15 border border-amber-500/30 px-1.5 py-0.5 font-mono text-[10.5px] text-amber-300">
                        Human
                      </span>
                    ) : (
                      <span className="font-mono text-emerald-300">[{edge.to_bot_id}]</span>
                    )}
                  </>
                )}
              </div>
            ))}
          </div>
        </div>
      )}

      {/* Member Bots */}
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-2">
        {g.bot_ids.map((bid) => {
          const b = botById.get(`${g.scope_root}|${bid}`);
          return b ? renderBotCard(b, false) : null;
        })}
      </div>
    </div>
  );

  const renderTaskRow = (t: TaskSummary) => (
    <button
      key={t.id}
      type="button"
      onClick={() => setDetailTaskId(t.id)}
      className="w-full flex items-center justify-between gap-3 rounded-xl border border-white/[0.07] bg-[#13161F] hover:bg-white/[0.05] px-3 py-2.5 text-left transition"
    >
      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="font-mono text-[10.5px] text-zinc-500">{t.id}</span>
          <span className="rounded bg-white/[0.05] px-1.5 py-0.5 font-mono text-[10.5px] text-indigo-300">
            {t.type}
          </span>
          <span className="text-xs font-medium text-zinc-100 truncate">{t.title}</span>
        </div>
        <div className="flex flex-wrap items-center gap-2 mt-1 text-[11px] text-zinc-400">
          <span>Bot: {t.assigned_bot_id || t.target_bot_id || "pending"}</span>
          {t.assigned_cli && <span className="font-mono">({t.assigned_cli})</span>}
          {t.branch_name && (
            <span className="inline-flex items-center gap-1 font-mono text-sky-300">
              <GitBranch className="h-3 w-3" />
              {t.branch_name}
            </span>
          )}
        </div>
      </div>
      <div className="flex items-center gap-1.5 shrink-0">
        {(t.open_ask_count ?? 0) > 0 && (
          <span className="rounded-full bg-amber-500/20 border border-amber-500/35 px-1.5 py-0.5 text-[10px] font-semibold text-amber-300">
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

  const renderTaskList = (tasks: TaskSummary[]) => {
    if (tasks.length === 0) {
      return (
        <div className="rounded-xl border border-dashed border-white/[0.08] p-8 text-center text-xs text-zinc-500">
          No tasks match this filter yet. Click <strong>New Task</strong> or dispatch from any
          coding session via <code className="font-mono text-zinc-300">actrl task create</code>.
        </div>
      );
    }

    if (!causalMode) {
      return <div className="space-y-1.5">{tasks.map(renderTaskRow)}</div>;
    }

    const chains = groupTasksByRoot(tasks);
    return (
      <div className="space-y-2.5">
        {chains.map(({ rootId, items }) => {
          const head = items[0];
          return (
            <div
              key={rootId}
              className="rounded-xl border border-white/[0.08] bg-[#10131C] p-3 space-y-2"
            >
              <div className="flex flex-wrap items-center justify-between gap-2">
                <button
                  type="button"
                  onClick={() => setDetailTaskId(head.id)}
                  className="text-left min-w-0 flex-1"
                >
                  <div className="text-xs font-semibold text-zinc-100 truncate">{head.title}</div>
                  <div className="text-[10.5px] text-zinc-500 font-mono">
                    chain {rootId} · {items.length} step{items.length > 1 ? "s" : ""}
                  </div>
                </button>
                {/* Pipeline progress chips */}
                <div className="flex flex-wrap items-center gap-1">
                  {items.map((step, idx) => (
                    <React.Fragment key={step.id}>
                      {idx > 0 && <ArrowRight className="h-3 w-3 text-zinc-600" />}
                      <button
                        type="button"
                        onClick={() => setDetailTaskId(step.id)}
                        className={`rounded-md border px-2 py-0.5 text-[10.5px] font-mono transition hover:brightness-110 ${statusBadgeClass(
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
                <div className="space-y-1 pl-2 border-l border-white/[0.07]">
                  {items.map(renderTaskRow)}
                </div>
              )}
            </div>
          );
        })}
      </div>
    );
  };

  return (
    <div className="h-full flex flex-col bg-[#0B0D12] text-zinc-100 overflow-hidden">
      {/* Top Toolbar */}
      <div className="px-4 py-2.5 border-b border-white/[0.07] bg-[#0D0F14] flex flex-wrap items-center justify-between gap-2 shrink-0">
        <div className="flex items-center gap-2.5 min-w-0">
          <Bot className="h-4 w-4 text-indigo-400 shrink-0" />
          <h1 className="text-sm font-semibold text-zinc-100">Task Hub & Bots</h1>
        </div>

        <div className="flex items-center gap-1.5">
          {onOpenMachineSettings && (
            <button
              type="button"
              onClick={onOpenMachineSettings}
              title="Install or update ACtrls Platform Skills on this machine"
              className={`h-7 inline-flex items-center gap-1.5 rounded-md border px-2 text-xs font-medium transition ${
                skillsNeedsUpdate
                  ? "border-amber-500/35 bg-amber-500/15 text-amber-200 hover:bg-amber-500/25"
                  : "border-white/[0.08] bg-white/[0.03] text-zinc-300 hover:bg-white/[0.07]"
              }`}
            >
              <Sparkles className="h-3.5 w-3.5" />
              <span className="hidden sm:inline">
                {skillsNeedsUpdate ? "Install / Update Skills" : "Skills"}
              </span>
            </button>
          )}
          {confirmArchive ? (
            <div className="inline-flex items-center gap-1 rounded-md border border-amber-500/35 bg-amber-950/30 px-2 py-0.5 text-[11px] text-amber-200">
              <span>{isGlobalView ? "Archive ALL projects?" : "Archive done?"}</span>
              <button
                type="button"
                disabled={busyAction}
                onClick={() => {
                  setConfirmArchive(false);
                  void sendSigned("archive_tasks", {
                    project_root: selectedScope || undefined,
                    older_than_hours: 0,
                  });
                }}
                className="rounded bg-amber-600 hover:bg-amber-500 px-1.5 py-0.5 text-[10.5px] font-medium text-white"
              >
                Confirm
              </button>
              <button
                type="button"
                onClick={() => setConfirmArchive(false)}
                className="text-zinc-400 hover:text-zinc-200 px-1"
              >
                Cancel
              </button>
            </div>
          ) : (
            <button
              type="button"
              disabled={busyAction}
              onClick={() => setConfirmArchive(true)}
              title="Archive completed/failed/cancelled tasks"
              className="h-7 inline-flex items-center gap-1 rounded-md border border-white/[0.08] bg-white/[0.03] hover:bg-white/[0.07] px-2 text-xs text-zinc-300"
            >
              <Archive className="h-3.5 w-3.5" />
              <span className="hidden sm:inline">Archive Done</span>
            </button>
          )}
          <button
            type="button"
            onClick={() => void refreshAll()}
            aria-label="Refresh Task Hub"
            className="h-7 w-7 inline-flex items-center justify-center rounded-md border border-white/[0.08] bg-white/[0.03] hover:bg-white/[0.07] text-zinc-300"
          >
            <RefreshCw className={`h-3.5 w-3.5 ${loading ? "animate-spin" : ""}`} />
          </button>
          <button
            type="button"
            onClick={() => setNewTaskDefaults({ scopeRoot: selectedScope })}
            className="h-7 inline-flex items-center gap-1 rounded-md bg-indigo-600 hover:bg-indigo-500 px-3 text-xs font-medium text-white"
          >
            <Plus className="h-3.5 w-3.5" />
            <span>New Task</span>
          </button>
        </div>
      </div>

      {/* Phase 3 Insights Metrics Strip */}
      {metrics && (
        <div className="px-4 py-2 border-b border-white/[0.06] bg-[#0E1017] flex flex-wrap items-center gap-4 text-[11px] text-zinc-400 shrink-0">
          <span className="inline-flex items-center gap-1 text-zinc-300 font-medium">
            <BarChart3 className="h-3.5 w-3.5 text-indigo-400" />
            Insights:
          </span>
          <span>
            Running <strong className="text-sky-300 tabular-nums">{metrics.running_tasks}</strong>
          </span>
          <span>
            Queued <strong className="text-zinc-200 tabular-nums">{metrics.queued_tasks}</strong>
          </span>
          <span>
            Needs You{" "}
            <strong className="text-amber-300 tabular-nums">{metrics.needs_you_tasks}</strong>
          </span>
          <span>
            Success{" "}
            <strong className="text-emerald-300 tabular-nums">
              {metrics.success_rate_pct.toFixed(0)}%
            </strong>
          </span>
          <span>
            Avg Run <strong className="text-zinc-200">{formatDuration(metrics.avg_duration_sec)}</strong>
          </span>
          <span>
            Gate Block{" "}
            <strong className="text-rose-300 tabular-nums">
              {metrics.gate_block_pct.toFixed(0)}%
            </strong>
          </span>
        </div>
      )}

      {err && (
        <div className="mx-4 mt-3 rounded-lg border border-rose-500/30 bg-rose-950/30 px-3 py-2 text-xs text-rose-200 shrink-0">
          {err}
        </div>
      )}

      {/* Main 2-column layout inside standalone Tasks Tab: Scope Rail + Content */}
      <div className="flex-1 min-h-0 flex flex-col md:flex-row overflow-hidden">
        {/* Left/Top Scope Navigation Rail (Global + Projects/Git Repos) */}
        <aside
          aria-label="Task scopes"
          className="md:w-56 shrink-0 border-b md:border-b-0 md:border-r border-white/[0.06] bg-[#0D0F14] p-2 flex md:flex-col gap-1 overflow-x-auto md:overflow-y-auto"
        >
          {scopes.map((sc) => {
            const active = selectedScope === sc.scope_root;
            const isGlob = sc.scope_root === "";
            return (
              <button
                key={sc.scope_root || "__global"}
                type="button"
                onClick={() => {
                  setSelectedScope(sc.scope_root);
                  setGroupFilter("all");
                }}
                className={`shrink-0 md:w-full flex items-center justify-between gap-2 rounded-lg px-2.5 py-2 text-xs transition ${
                  active
                    ? "bg-white/[0.08] text-zinc-100 font-medium"
                    : "text-zinc-400 hover:bg-white/[0.04] hover:text-zinc-200"
                }`}
              >
                <span className="flex items-center gap-2 min-w-0">
                  {isGlob ? (
                    <Globe className="h-3.5 w-3.5 text-indigo-400 shrink-0" />
                  ) : (
                    <FolderGit2 className="h-3.5 w-3.5 text-emerald-400 shrink-0" />
                  )}
                  <span className="truncate">{isGlob ? "Global" : sc.name}</span>
                </span>
                <span className="flex items-center gap-1 shrink-0">
                  {sc.running_tasks > 0 && (
                    <span className="h-1.5 w-1.5 rounded-full bg-sky-400 animate-pulse" />
                  )}
                  {(isGlob ? allOpenAsks.length : sc.needs_you_count) > 0 && (
                    <span className="rounded-full bg-amber-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-amber-300 tabular-nums">
                      {isGlob ? allOpenAsks.length : sc.needs_you_count}
                    </span>
                  )}
                  <span className="text-[10px] text-zinc-500 tabular-nums">{sc.bot_count}</span>
                </span>
              </button>
            );
          })}
        </aside>

        {/* Right Main Content */}
        <div className="flex-1 min-w-0 overflow-y-auto p-4 space-y-4">
          {renderAskBanner(scopedOpenAsks)}

          {isGlobalView ? (
            /* ---- GLOBAL VIEW: Pure flat Bot list + cross-project Tasks overview ---- */
            <div className="space-y-5">
              <section className="space-y-2.5">
                <div className="flex items-center justify-between">
                  <h2 className="text-xs font-semibold uppercase tracking-wider text-zinc-400">
                    All Bots ({allBots.length})
                  </h2>
                </div>
                {allBots.length === 0 ? (
                  renderColdStartCard("")
                ) : (
                  <div className="grid grid-cols-1 lg:grid-cols-2 gap-2.5">
                    {allBots.map((b) => renderBotCard(b, true))}
                  </div>
                )}
              </section>

              <section className="space-y-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <h2 className="text-xs font-semibold uppercase tracking-wider text-zinc-400">
                    Tasks Across Projects ({scopedTasks.length})
                  </h2>
                  <select
                    value={statusFilter}
                    onChange={(e) => setStatusFilter(e.target.value)}
                    className="rounded-md border border-white/[0.08] bg-[#13161F] px-2 py-1 text-xs text-zinc-300"
                  >
                    <option value="all">All statuses</option>
                    <option value="running">running</option>
                    <option value="ready">ready</option>
                    <option value="needs_you">needs_you</option>
                    <option value="completed">completed</option>
                    <option value="failed">failed</option>
                  </select>
                </div>

                {globalTasksByProject.length === 0 ? (
                  renderTaskList([])
                ) : (
                  <div className="space-y-4">
                    {globalTasksByProject.map((sec) => (
                      <div key={sec.root || "__global"} className="space-y-1.5">
                        <div className="flex items-center justify-between">
                          <button
                            type="button"
                            onClick={() => setSelectedScope(sec.root)}
                            className="inline-flex items-center gap-1.5 text-xs font-semibold text-zinc-200 hover:text-indigo-300"
                          >
                            {sec.root ? (
                              <FolderGit2 className="h-3.5 w-3.5 text-emerald-400" />
                            ) : (
                              <Globe className="h-3.5 w-3.5 text-indigo-400" />
                            )}
                            <span>{sec.name}</span>
                            <span className="text-zinc-500 font-normal">({sec.tasks.length})</span>
                          </button>
                        </div>
                        {renderTaskList(sec.tasks)}
                      </div>
                    ))}
                  </div>
                )}
              </section>
            </div>
          ) : (
            /* ---- PROJECT / GIT REPO VIEW: Tasks | Bot Groups | Worktrees ---- */
            <div className="space-y-4">
              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-white/[0.07] pb-2">
                <div className="flex items-center gap-1">
                  {(
                    [
                      { id: "tasks", label: `Tasks (${scopedTasks.length})` },
                      { id: "groups", label: `Bot Groups (${scopedGroups.length})` },
                      { id: "worktrees", label: `Worktrees (${worktrees.length})` },
                    ] as const
                  ).map((t) => (
                    <button
                      key={t.id}
                      type="button"
                      onClick={() => setProjectSubTab(t.id)}
                      className={`h-7 rounded-lg px-3 text-xs font-medium transition ${
                        projectSubTab === t.id
                          ? "bg-white/[0.09] text-zinc-100"
                          : "text-zinc-400 hover:bg-white/[0.04] hover:text-zinc-200"
                      }`}
                    >
                      {t.label}
                    </button>
                  ))}
                </div>

                {projectSubTab === "tasks" && (
                  <div className="flex flex-wrap items-center gap-1.5">
                    {scopedGroups.length > 0 && (
                      <select
                        value={groupFilter}
                        onChange={(e) => setGroupFilter(e.target.value)}
                        className="rounded-md border border-white/[0.08] bg-[#13161F] px-2 py-1 text-xs text-zinc-300"
                      >
                        <option value="all">All Bot Groups</option>
                        {scopedGroups.map((g) => (
                          <option key={g.id} value={g.id}>
                            {g.name}
                          </option>
                        ))}
                      </select>
                    )}
                    <select
                      value={statusFilter}
                      onChange={(e) => setStatusFilter(e.target.value)}
                      className="rounded-md border border-white/[0.08] bg-[#13161F] px-2 py-1 text-xs text-zinc-300"
                    >
                      <option value="all">All statuses</option>
                      <option value="running">running</option>
                      <option value="ready">ready</option>
                      <option value="needs_you">needs_you</option>
                      <option value="completed">completed</option>
                      <option value="failed">failed</option>
                    </select>
                    <button
                      type="button"
                      onClick={() => setCausalMode((v) => !v)}
                      className="h-7 rounded-md border border-white/[0.08] bg-[#13161F] px-2.5 text-xs text-zinc-300 hover:bg-white/[0.06]"
                    >
                      {causalMode ? "View: Causal Tree" : "View: Flat List"}
                    </button>
                  </div>
                )}
              </div>

              {projectSubTab === "tasks" && renderTaskList(scopedTasks)}

              {projectSubTab === "groups" &&
                (scopedGroups.length === 0 ? (
                  renderColdStartCard(selectedScope)
                ) : (
                  <div className="space-y-3">{scopedGroups.map(renderGroupCard)}</div>
                ))}

              {projectSubTab === "worktrees" && (
                <div className="space-y-2">
                  {worktrees.length === 0 ? (
                    <div className="rounded-xl border border-dashed border-white/[0.08] p-8 text-center text-xs text-zinc-500">
                      No managed worktrees recorded for this project.
                    </div>
                  ) : (
                    worktrees.map((wt) => (
                      <div
                        key={wt.worktree_path}
                        className="rounded-xl border border-white/[0.07] bg-[#13161F] p-3 flex flex-wrap items-center justify-between gap-2"
                      >
                        <div className="min-w-0 flex-1 space-y-0.5">
                          <div className="flex items-center gap-2 text-xs">
                            <GitBranch className="h-3.5 w-3.5 text-sky-400 shrink-0" />
                            <span className="font-mono text-sky-300">{wt.branch_name}</span>
                            {wt.task_status && (
                              <span
                                className={`rounded border px-1.5 py-0.5 text-[10px] ${statusBadgeClass(
                                  wt.task_status
                                )}`}
                              >
                                {wt.task_status}
                              </span>
                            )}
                            {!wt.exists_on_disk && (
                              <span className="text-[10.5px] text-zinc-500">(cleaned)</span>
                            )}
                          </div>
                          <div className="font-mono text-[10.5px] text-zinc-500 truncate">
                            {wt.worktree_path}
                          </div>
                        </div>
                        {wt.exists_on_disk && (
                          <button
                            type="button"
                            disabled={busyAction}
                            onClick={() =>
                              void sendSigned("cleanup_worktree", {
                                worktree_path: wt.worktree_path,
                                project_root: wt.project_root,
                              })
                            }
                            className="h-7 inline-flex items-center gap-1 rounded-md border border-rose-500/25 bg-rose-500/10 hover:bg-rose-500/20 px-2.5 text-xs text-rose-200 disabled:opacity-50"
                          >
                            <Trash2 className="h-3 w-3" />
                            <span>Cleanup</span>
                          </button>
                        )}
                      </div>
                    ))
                  )}
                </div>
              )}
            </div>
          )}
        </div>
      </div>

      {/* Drawers & Modals */}
      {detailTaskId && (
        <TaskDetailDrawer
          client={client}
          vault={vault}
          machineId={machineId}
          taskId={detailTaskId}
          onClose={() => setDetailTaskId(null)}
          onSelectTask={(id) => setDetailTaskId(id)}
          onOpenBotSession={(opts) => {
            setDetailTaskId(null);
            onOpenBotSession(opts);
          }}
          onRequestUnlock={onRequestUnlock}
          onMutated={() => void refreshAll()}
        />
      )}

      {newTaskDefaults && (
        <NewTaskModal
          client={client}
          vault={vault}
          machineId={machineId}
          scopes={scopes}
          taskTypes={allTaskTypes}
          defaultScopeRoot={newTaskDefaults.scopeRoot}
          defaultTaskType={newTaskDefaults.taskType}
          onClose={() => setNewTaskDefaults(null)}
          onCreated={() => void refreshAll()}
          onRequestUnlock={onRequestUnlock}
        />
      )}

      {memoryTarget && (
        <BotMemoryModal
          client={client}
          vault={vault}
          machineId={machineId}
          scopeRoot={memoryTarget.scopeRoot}
          botId={memoryTarget.botId}
          onClose={() => setMemoryTarget(null)}
          onRequestUnlock={onRequestUnlock}
        />
      )}
    </div>
  );
}
