import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  Archive,
  BarChart3,
  Bot,
  FolderGit2,
  GitBranch,
  GitFork,
  Globe,
  LayoutList,
  Plus,
  RefreshCw,
  Sparkles,
  Trash2,
} from "lucide-react";
import {
  ActionListTaskGroups,
  type ACtrlsClient,
  type BotSummary,
  type ListBotsResponse,
  type ListTaskGroupsResponse,
  type ListTasksResponse,
  type ListWorktreesResponse,
  type MachineInfo,
  type SessionSummary,
  type TaskGroupSummary,
  type TaskMetricsResponse,
  type TaskSummary,
  type VaultKeyManager,
  type WorktreeInfo,
} from "@actrls/protocol";
import { BotMemoryModal } from "../components/BotMemoryModal.js";
import { NewTaskModal } from "../components/NewTaskModal.js";
import { statusBadgeClass, TaskDetailDrawer } from "../components/TaskDetailDrawer.js";
import { BotCard, BotGroupCard, ColdStartCard } from "../components/tasks/BotRegistryPanels.js";
import { NeedsYouBanner } from "../components/tasks/NeedsYouBanner.js";
import { TaskGroupsAndStandaloneSection } from "../components/tasks/TaskGroupSection.js";
import { TaskList } from "../components/tasks/TaskList.js";
import { WorkflowGraphPanel } from "../components/tasks/workflow/WorkflowGraphPanel.js";
import {
  computeNeedsYouCount,
  dispatchSignedTaskAction,
  formatDuration,
  shouldRefreshTasksOnEvent,
  TASK_STATUS_FILTER_OPTIONS,
} from "../components/tasks/tasksUtils.js";

export type TasksViewMode = "blocks" | "workflow";
export const TASKS_VIEW_MODE_STORAGE_KEY = "actrls.tasks.viewMode";

export function readStoredTasksViewMode(
  storage?: Pick<Storage, "getItem"> | null
): TasksViewMode {
  try {
    const store =
      storage !== undefined
        ? storage
        : typeof localStorage !== "undefined"
          ? localStorage
          : null;
    if (!store) return "blocks";
    return store.getItem(TASKS_VIEW_MODE_STORAGE_KEY) === "workflow"
      ? "workflow"
      : "blocks";
  } catch {
    return "blocks";
  }
}

export function writeStoredTasksViewMode(
  mode: TasksViewMode,
  storage?: Pick<Storage, "setItem"> | null
): void {
  try {
    const store =
      storage !== undefined
        ? storage
        : typeof localStorage !== "undefined"
          ? localStorage
          : null;
    store?.setItem(TASKS_VIEW_MODE_STORAGE_KEY, mode);
  } catch {
    // Ignore restricted/unavailable storage (SSR, private mode, quota)
  }
}

export function TasksViewModeSwitcher({
  value,
  onChange,
}: {
  value: TasksViewMode;
  onChange: (mode: TasksViewMode) => void;
}) {
  return (
    <div
      role="group"
      aria-label="Tasks view mode"
      data-testid="tasks-view-mode-switcher"
      className="inline-flex items-center rounded-lg border border-white/[0.08] bg-[#13161F] p-0.5 shrink-0"
    >
      <button
        type="button"
        data-testid="tasks-view-mode-blocks"
        aria-pressed={value === "blocks"}
        onClick={() => onChange("blocks")}
        className={`h-6 inline-flex items-center gap-1.5 rounded-md px-2.5 text-xs font-medium transition ${
          value === "blocks"
            ? "bg-indigo-500/20 text-indigo-200 border border-indigo-400/30"
            : "text-zinc-400 hover:text-zinc-200 border border-transparent"
        }`}
      >
        <LayoutList className="h-3.5 w-3.5 shrink-0" />
        <span>Blocks</span>
      </button>
      <button
        type="button"
        data-testid="tasks-view-mode-workflow"
        aria-pressed={value === "workflow"}
        onClick={() => onChange("workflow")}
        className={`h-6 inline-flex items-center gap-1.5 rounded-md px-2.5 text-xs font-medium transition ${
          value === "workflow"
            ? "bg-indigo-500/20 text-indigo-200 border border-indigo-400/30"
            : "text-zinc-400 hover:text-zinc-200 border border-transparent"
        }`}
      >
        <GitFork className="h-3.5 w-3.5 shrink-0" />
        <span>Workflow</span>
      </button>
    </div>
  );
}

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
  defaultScope?: string;
  defaultProjectSubTab?: ProjectSubTab;
}

type ProjectSubTab = "tasks" | "groups" | "worktrees";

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
  defaultScope = "",
  defaultProjectSubTab = "tasks",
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
  const [selectedScope, setSelectedScope] = useState<string>(defaultScope);
  const [projectSubTab, setProjectSubTab] = useState<ProjectSubTab>(defaultProjectSubTab);
  const [viewMode, setViewMode] = useState<TasksViewMode>(() => readStoredTasksViewMode());
  const [statusFilter, setStatusFilter] = useState<string>("all");
  const [groupFilter, setGroupFilter] = useState<string>("all");
  const [causalMode, setCausalMode] = useState<boolean>(true);

  const handleViewModeChange = useCallback((next: TasksViewMode) => {
    setViewMode(next);
    writeStoredTasksViewMode(next);
  }, []);

  const [botsData, setBotsData] = useState<ListBotsResponse | null>(null);
  const [tasksData, setTasksData] = useState<ListTasksResponse | null>(null);
  const [taskGroups, setTaskGroups] = useState<TaskGroupSummary[]>([]);
  const [collapsedTaskGroups, setCollapsedTaskGroups] = useState<Record<string, boolean>>({});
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
    taskGroupId?: string;
  } | null>(null);
  const [memoryTarget, setMemoryTarget] = useState<{
    scopeRoot: string;
    botId: string;
  } | null>(null);
  const [confirmArchive, setConfirmArchive] = useState(false);
  const [confirmCancelGroupId, setConfirmCancelGroupId] = useState<string | null>(null);

  const reqSeqRef = useRef(0);
  const copiedPromptTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(() => {
    return () => {
      if (copiedPromptTimerRef.current !== null) {
        clearTimeout(copiedPromptTimerRef.current);
      }
    };
  }, []);

  const prevMachineIdRef = useRef(machineId);

  // Reset scoped state cleanly when switching machines so Machine A data never leaks into Machine B.
  useEffect(() => {
    if (prevMachineIdRef.current === machineId) return;
    prevMachineIdRef.current = machineId;
    setBotsData(null);
    setTasksData(null);
    setTaskGroups([]);
    setCollapsedTaskGroups({});
    setWorktrees([]);
    setMetrics(null);
    setSelectedScope("");
    setGroupFilter("all");
    setDetailTaskId(null);
    setNewTaskDefaults(null);
    setMemoryTarget(null);
    setConfirmArchive(false);
    setConfirmCancelGroupId(null);
  }, [machineId]);

  const refreshAll = useCallback(async () => {
    if (!machineId || !activeMachine?.online) return;
    const seq = ++reqSeqRef.current;
    setLoading(true);
    setErr("");
    try {
      const [bResp, tResp, tgResp, mResp, wResp] = await Promise.all([
        client.rpc<ListBotsResponse>(machineId, "list_bots", {}),
        client.rpc<ListTasksResponse>(machineId, "list_tasks", { scope: "all", limit: 300 }),
        client.rpc<ListTaskGroupsResponse>(machineId, ActionListTaskGroups, { scope: "all" }),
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
      else if (tResp.payload) setTasksData(tResp.payload);

      if (tgResp.error) setErr(tgResp.error.message);
      else if (tgResp.payload) setTaskGroups(tgResp.payload.groups ?? []);

      if (tResp.payload && tgResp.payload) {
        onNeedsYouCountChange?.(
          computeNeedsYouCount(tResp.payload.open_asks ?? [], tgResp.payload.groups ?? [])
        );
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

  // Debounced live refresh scoped strictly to the active machine's ephemeral task.* / task_group.updated / bot.registry events.
  useEffect(() => {
    let timer: ReturnType<typeof setTimeout> | null = null;
    const unsub = client.subscribeEvent((frame) => {
      if (frame.type !== "event") return;
      if (frame.machine_id && frame.machine_id !== machineId) return;
      if (shouldRefreshTasksOnEvent(frame.action)) {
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
      const res = await dispatchSignedTaskAction({
        client,
        vault,
        machineId,
        action,
        payload,
        onRequestUnlock,
      });
      if (!res.ok) {
        if (res.error) setErr(res.error);
        return;
      }
      await refreshAll();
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

  const scopedTaskGroups = useMemo(
    () =>
      isGlobalView
        ? taskGroups
        : taskGroups.filter((g) => g.project_root === selectedScope),
    [taskGroups, isGlobalView, selectedScope]
  );

  const allPendingApprovalGroups = useMemo(
    () => taskGroups.filter((g) => g.status === "pending_approval"),
    [taskGroups]
  );

  const scopedPendingApprovalGroups = useMemo(
    () => scopedTaskGroups.filter((g) => g.status === "pending_approval"),
    [scopedTaskGroups]
  );

  const pendingGroupsByScope = useMemo(() => {
    const map = new Map<string, number>();
    for (const g of allPendingApprovalGroups) {
      map.set(g.project_root, (map.get(g.project_root) ?? 0) + 1);
    }
    return map;
  }, [allPendingApprovalGroups]);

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
    const map = new Map<
      string,
      { name: string; root: string; tasks: TaskSummary[]; groups: TaskGroupSummary[] }
    >();
    for (const t of scopedTasks) {
      const key = t.project_root || "";
      const cur = map.get(key) ?? {
        name: t.project_root ? t.project_name || t.project_root : "Global",
        root: key,
        tasks: [],
        groups: [],
      };
      cur.tasks.push(t);
      map.set(key, cur);
    }
    for (const g of taskGroups) {
      const key = g.project_root || "";
      const existing = map.get(key);
      if (existing) {
        existing.groups.push(g);
      } else if (statusFilter === "all") {
        map.set(key, {
          name: g.project_root ? g.project_name || g.project_root : "Global",
          root: key,
          tasks: [],
          groups: [g],
        });
      }
    }
    return Array.from(map.values());
  }, [scopedTasks, taskGroups, statusFilter]);

  const copyInitPrompt = () => {
    const text =
      "Use the actrl-bot-init skill to inspect this repository, ask me 2-3 preferences, and generate .actrl/task-types.yaml and .actrl/bots/*/bot.yaml + SOUL.md validated with `actrl bot validate`.";
    if (typeof navigator !== "undefined" && navigator.clipboard) {
      void navigator.clipboard.writeText(text);
    }
    setCopiedPrompt(true);
    if (copiedPromptTimerRef.current !== null) {
      clearTimeout(copiedPromptTimerRef.current);
    }
    copiedPromptTimerRef.current = setTimeout(() => {
      copiedPromptTimerRef.current = null;
      setCopiedPrompt(false);
    }, 2000);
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

  const toggleTaskGroupCollapsed = (groupId: string) => {
    setCollapsedTaskGroups((prev) => ({ ...prev, [groupId]: !prev[groupId] }));
  };

  const isWorkflowActive = viewMode === "workflow" && (isGlobalView || projectSubTab === "tasks");
  const clearFilters = () => {
    setStatusFilter("all");
    setGroupFilter("all");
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
            const scopeNeedsYou = isGlob
              ? computeNeedsYouCount(allOpenAsks, taskGroups)
              : sc.needs_you_count + (pendingGroupsByScope.get(sc.scope_root) ?? 0);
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
                  {scopeNeedsYou > 0 && (
                    <span className="rounded-full bg-amber-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-amber-300 tabular-nums">
                      {scopeNeedsYou}
                    </span>
                  )}
                  <span className="text-[10px] text-zinc-500 tabular-nums">{sc.bot_count}</span>
                </span>
              </button>
            );
          })}
        </aside>

        {/* Right Main Content */}
        <div
          data-testid="tasks-main-pane"
          data-view-mode={isWorkflowActive ? "workflow" : "blocks"}
          className={
            isWorkflowActive
              ? "flex-1 min-w-0 flex flex-col min-h-0 overflow-hidden p-4 gap-3"
              : "flex-1 min-w-0 overflow-y-auto p-4 space-y-4"
          }
        >
          <NeedsYouBanner
            asks={scopedOpenAsks}
            pendingGroups={scopedPendingApprovalGroups}
            allTasks={allTasks}
            taskById={taskById}
            busyAction={busyAction}
            compactCollapsible={isWorkflowActive}
            onSelectTask={setDetailTaskId}
            onSignedAction={sendSigned}
          />

          {isGlobalView ? (
            /* ---- GLOBAL VIEW: Blocks (All Bots + cross-project Tasks) | Workflow DAG ---- */
            <div
              className={
                isWorkflowActive ? "flex-1 min-h-0 flex flex-col gap-3" : "space-y-5"
              }
            >
              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-white/[0.07] pb-2 shrink-0">
                <div className="flex items-center gap-2 text-xs font-semibold text-zinc-200">
                  <Globe className="h-3.5 w-3.5 text-indigo-400 shrink-0" />
                  <span>Global</span>
                  <span className="text-zinc-500 font-normal">
                    ({scopedTasks.length} {scopedTasks.length === 1 ? "task" : "tasks"})
                  </span>
                </div>
                <div className="flex flex-wrap items-center gap-1.5">
                  <select
                    aria-label="Filter tasks by status"
                    value={statusFilter}
                    onChange={(e) => setStatusFilter(e.target.value)}
                    className="rounded-md border border-white/[0.08] bg-[#13161F] px-2 py-1 text-xs text-zinc-300"
                  >
                    {TASK_STATUS_FILTER_OPTIONS.map((opt) => (
                      <option key={opt.value} value={opt.value}>
                        {opt.label}
                      </option>
                    ))}
                  </select>
                  <TasksViewModeSwitcher value={viewMode} onChange={handleViewModeChange} />
                </div>
              </div>

              {viewMode === "workflow" ? (
                <div className="flex-1 min-h-0 flex flex-col">
                  <WorkflowGraphPanel
                    key="__global"
                    machineId={machineId}
                    tasks={scopedTasks}
                    groups={scopedTaskGroups}
                    hasActiveFilter={statusFilter !== "all"}
                    includeProjectBadge
                    busyAction={busyAction}
                    onSelectTask={setDetailTaskId}
                    onOpenBotSession={onOpenBotSession}
                    onSignedAction={sendSigned}
                    onCreateTask={() => setNewTaskDefaults({ scopeRoot: selectedScope })}
                    onClearFilters={clearFilters}
                  />
                </div>
              ) : (
                <>
                  <section className="space-y-2.5">
                    <div className="flex items-center justify-between">
                      <h2 className="text-xs font-semibold uppercase tracking-wider text-zinc-400">
                        All Bots ({allBots.length})
                      </h2>
                    </div>
                    {allBots.length === 0 ? (
                      <ColdStartCard
                        targetScope=""
                        copiedPrompt={copiedPrompt}
                        busyAction={busyAction}
                        onCopyInitPrompt={copyInitPrompt}
                        onSignedAction={sendSigned}
                      />
                    ) : (
                      <div className="grid grid-cols-1 lg:grid-cols-2 gap-2.5">
                        {allBots.map((b) => (
                          <BotCard
                            key={`${b.scope_root}|${b.id}`}
                            bot={b}
                            showScopeBadge
                            busyAction={busyAction}
                            onOpenMemory={setMemoryTarget}
                            onSignedAction={sendSigned}
                          />
                        ))}
                      </div>
                    )}
                  </section>

                  <section className="space-y-3">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <h2 className="text-xs font-semibold uppercase tracking-wider text-zinc-400">
                        Tasks Across Projects ({scopedTasks.length})
                      </h2>
                    </div>

                    {globalTasksByProject.length === 0 ? (
                      <TaskList tasks={[]} causalMode={causalMode} onSelectTask={setDetailTaskId} />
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
                            <TaskGroupsAndStandaloneSection
                              groups={sec.groups}
                              tasks={sec.tasks}
                              hasActiveFilter={statusFilter !== "all"}
                              collapsedGroups={collapsedTaskGroups}
                              confirmCancelGroupId={confirmCancelGroupId}
                              onConfirmCancelGroupChange={setConfirmCancelGroupId}
                              busyAction={busyAction}
                              onToggleCollapse={toggleTaskGroupCollapsed}
                              onSignedAction={sendSigned}
                              onAddTaskToGroup={(g) =>
                                setNewTaskDefaults({
                                  scopeRoot: g.project_root,
                                  taskGroupId: g.id,
                                })
                              }
                              renderTasks={(items) => (
                                <TaskList
                                  tasks={items}
                                  causalMode={causalMode}
                                  onSelectTask={setDetailTaskId}
                                />
                              )}
                            />
                          </div>
                        ))}
                      </div>
                    )}
                  </section>
                </>
              )}
            </div>
          ) : (
            /* ---- PROJECT / GIT REPO VIEW: Tasks | Bot Groups | Worktrees ---- */
            <div
              className={
                isWorkflowActive ? "flex-1 min-h-0 flex flex-col gap-3" : "space-y-4"
              }
            >
              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-white/[0.07] pb-2 shrink-0">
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
                      {TASK_STATUS_FILTER_OPTIONS.map((opt) => (
                        <option key={opt.value} value={opt.value}>
                          {opt.label}
                        </option>
                      ))}
                    </select>
                    {viewMode === "blocks" && (
                      <button
                        type="button"
                        onClick={() => setCausalMode((v) => !v)}
                        className="h-7 rounded-md border border-white/[0.08] bg-[#13161F] px-2.5 text-xs text-zinc-300 hover:bg-white/[0.06]"
                      >
                        {causalMode ? "View: Causal Tree" : "View: Flat List"}
                      </button>
                    )}
                    <TasksViewModeSwitcher value={viewMode} onChange={handleViewModeChange} />
                  </div>
                )}
              </div>

              {projectSubTab === "tasks" &&
                (viewMode === "workflow" ? (
                  <div className="flex-1 min-h-0 flex flex-col">
                    <WorkflowGraphPanel
                      key={selectedScope}
                      machineId={machineId}
                      tasks={scopedTasks}
                      groups={scopedTaskGroups}
                      hasActiveFilter={statusFilter !== "all" || groupFilter !== "all"}
                      busyAction={busyAction}
                      onSelectTask={setDetailTaskId}
                      onOpenBotSession={onOpenBotSession}
                      onSignedAction={sendSigned}
                      onCreateTask={() => setNewTaskDefaults({ scopeRoot: selectedScope })}
                      onClearFilters={clearFilters}
                    />
                  </div>
                ) : (
                  <TaskGroupsAndStandaloneSection
                    groups={scopedTaskGroups}
                    tasks={scopedTasks}
                    hasActiveFilter={statusFilter !== "all" || groupFilter !== "all"}
                    collapsedGroups={collapsedTaskGroups}
                    confirmCancelGroupId={confirmCancelGroupId}
                    onConfirmCancelGroupChange={setConfirmCancelGroupId}
                    busyAction={busyAction}
                    onToggleCollapse={toggleTaskGroupCollapsed}
                    onSignedAction={sendSigned}
                    onAddTaskToGroup={(g) =>
                      setNewTaskDefaults({
                        scopeRoot: g.project_root,
                        taskGroupId: g.id,
                      })
                    }
                    renderTasks={(items) => (
                      <TaskList
                        tasks={items}
                        causalMode={causalMode}
                        onSelectTask={setDetailTaskId}
                      />
                    )}
                  />
                ))}

              {projectSubTab === "groups" &&
                (scopedGroups.length === 0 ? (
                  <ColdStartCard
                    targetScope={selectedScope}
                    copiedPrompt={copiedPrompt}
                    busyAction={busyAction}
                    onCopyInitPrompt={copyInitPrompt}
                    onSignedAction={sendSigned}
                  />
                ) : (
                  <div className="space-y-3">
                    {scopedGroups.map((g) => (
                      <BotGroupCard
                        key={`${g.scope_root}|${g.id}`}
                        group={g}
                        botById={botById}
                        busyAction={busyAction}
                        onDispatchEntry={setNewTaskDefaults}
                        onOpenMemory={setMemoryTarget}
                        onSignedAction={sendSigned}
                      />
                    ))}
                  </div>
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
          onSelectTask={setDetailTaskId}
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
          taskGroups={taskGroups}
          defaultScopeRoot={newTaskDefaults.scopeRoot}
          defaultTaskType={newTaskDefaults.taskType}
          defaultTaskGroupId={newTaskDefaults.taskGroupId}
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
