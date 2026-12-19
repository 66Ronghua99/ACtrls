import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  Archive,
  BarChart3,
  FolderGit2,
  GitBranch,
  GitFork,
  Globe,
  LayoutList,
  Plus,
  RefreshCw,
  Sparkles,
  Trash2,
  Workflow,
} from "lucide-react";
import {
  ActionListTaskGroups,
  type HydraClient,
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
} from "@hydra/protocol";
import { BotMemoryModal } from "../components/BotMemoryModal.js";
import { NewTaskModal } from "../components/NewTaskModal.js";
import { TaskDetailDrawer } from "../components/TaskDetailDrawer.js";
import {
  BotGroupCard,
  ColdStartCard,
  GlobalBotsSection,
  type SignedActionItem,
} from "../components/tasks/BotRegistryPanels.js";
import { NeedsYouBanner } from "../components/tasks/NeedsYouBanner.js";
import { TaskGroupsAndStandaloneSection } from "../components/tasks/TaskGroupSection.js";
import { TaskList } from "../components/tasks/TaskList.js";
import { WorkflowGraphPanel } from "../components/tasks/workflow/WorkflowGraphPanel.js";
import {
  computeNeedsYouCount,
  dispatchSignedTaskAction,
  filterVisibleTaskScopes,
  formatDuration,
  formatTaskStatus,
  getTaskStatusFilterOptions,
  shouldRefreshTasksOnEvent,
  statusBadgeClass,
} from "../components/tasks/tasksUtils.js";
import { useTranslation } from "../i18n/index.js";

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
  const { t } = useTranslation();
  return (
    <div
      role="group"
      aria-label={t("tasks.viewMode.groupAria")}
      data-testid="tasks-view-mode-switcher"
      className="inline-flex items-center rounded-lg border border-line bg-surface p-0.5 shrink-0"
    >
      <button
        type="button"
        data-testid="tasks-view-mode-blocks"
        aria-pressed={value === "blocks"}
        onClick={() => onChange("blocks")}
        className={`h-6 inline-flex items-center gap-1.5 rounded-md px-2.5 text-xs font-medium transition ${
          value === "blocks"
            ? "bg-accent-subtle text-accent-text border border-accent-line"
            : "text-fg-muted hover:text-fg-secondary border border-transparent"
        }`}
      >
        <LayoutList className="h-3.5 w-3.5 shrink-0" />
        <span>{t("tasks.viewMode.blocks")}</span>
      </button>
      <button
        type="button"
        data-testid="tasks-view-mode-workflow"
        aria-pressed={value === "workflow"}
        onClick={() => onChange("workflow")}
        className={`h-6 inline-flex items-center gap-1.5 rounded-md px-2.5 text-xs font-medium transition ${
          value === "workflow"
            ? "bg-accent-subtle text-accent-text border border-accent-line"
            : "text-fg-muted hover:text-fg-secondary border border-transparent"
        }`}
      >
        <GitFork className="h-3.5 w-3.5 shrink-0" />
        <span>{t("tasks.viewMode.graph")}</span>
      </button>
    </div>
  );
}

interface Props {
  client: HydraClient;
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

export function filterActiveWorktrees(worktrees: WorktreeInfo[]): WorktreeInfo[] {
  return worktrees.filter((wt) => wt.exists_on_disk);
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
  defaultScope = "",
  defaultProjectSubTab = "tasks",
}: Props) {
  const { t, locale } = useTranslation();
  const statusFilterOptions = useMemo(() => getTaskStatusFilterOptions(locale), [locale]);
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
  const activeWorktrees = useMemo(() => filterActiveWorktrees(worktrees), [worktrees]);
  const [metrics, setMetrics] = useState<TaskMetricsResponse | null>(null);

  const [loading, setLoading] = useState(false);
  const [busyAction, setBusyAction] = useState(false);
  const [err, setErr] = useState("");
  const [copiedPrompt, setCopiedPrompt] = useState(false);
  const [bulkTrustTarget, setBulkTrustTarget] = useState<string | null>(null);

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
  const [globalBotsExpandedOverride, setGlobalBotsExpandedOverride] = useState<boolean | null>(
    null
  );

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
    setGlobalBotsExpandedOverride(null);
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
      setErr(e instanceof Error ? e.message : t("tasks.loadFailed"));
    } finally {
      if (seq === reqSeqRef.current) {
        setLoading(false);
      }
    }
  }, [client, machineId, activeMachine?.online, selectedScope, onNeedsYouCountChange, t]);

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

  const sendSignedBatch = async (actions: SignedActionItem[]) => {
    if (!machineId || actions.length === 0) return;
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setBusyAction(true);
    setErr("");
    const failures: string[] = [];
    let succeeded = 0;
    try {
      for (const item of actions) {
        const res = await dispatchSignedTaskAction({
          client,
          vault,
          machineId,
          action: item.action,
          payload: item.payload,
          onRequestUnlock,
        });
        if (res.ok) {
          succeeded++;
        } else {
          if (!vault.isUnlocked()) break;
          if (res.error) failures.push(res.error);
        }
      }
      if (failures.length > 0) {
        setErr(
          failures.length === 1
            ? failures[0]
            : t("tasks.batchFailed", {
                failed: failures.length,
                total: actions.length,
                first: failures[0],
              })
        );
      }
      if (succeeded > 0 || failures.length === 0) {
        await refreshAll();
      }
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

  const visibleScopes = useMemo(
    () => filterVisibleTaskScopes(scopes, allTasks, taskGroups, selectedScope),
    [scopes, allTasks, taskGroups, selectedScope]
  );

  const taskCountByScope = useMemo(() => {
    const map = new Map<string, number>();
    for (const t of allTasks) {
      if (!t.project_root) continue;
      map.set(t.project_root, (map.get(t.project_root) ?? 0) + 1);
    }
    return map;
  }, [allTasks]);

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
    for (const tItem of scopedTasks) {
      const key = tItem.project_root || "";
      const cur = map.get(key) ?? {
        name: tItem.project_root ? tItem.project_name || tItem.project_root : t("common.global"),
        root: key,
        tasks: [],
        groups: [],
      };
      cur.tasks.push(tItem);
      map.set(key, cur);
    }
    for (const g of taskGroups) {
      const key = g.project_root || "";
      const existing = map.get(key);
      if (existing) {
        existing.groups.push(g);
      } else if (statusFilter === "all") {
        map.set(key, {
          name: g.project_root ? g.project_name || g.project_root : t("common.global"),
          root: key,
          tasks: [],
          groups: [g],
        });
      }
    }
    return Array.from(map.values());
  }, [scopedTasks, taskGroups, statusFilter, t]);

  const copyInitPrompt = () => {
    const text =
      "Use the hydra-bot-init skill to inspect this repository, ask me 2-3 preferences, and generate .hydra/task-types.yaml and .hydra/bots/*/bot.yaml + SOUL.md validated with `hydra bot validate`.";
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
      <div className="h-full flex items-center justify-center p-6 text-xs text-fg-muted">
        {t("tasks.noMachines")}
      </div>
    );
  }

  if (!activeMachine.online) {
    return (
      <div className="h-full flex items-center justify-center p-6 text-xs text-fg-muted text-center">
        <span>
          <strong className="text-fg-secondary">{activeMachine.name}</strong>
          {t("tasks.machineOfflineTail")}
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
    <div className="h-full flex flex-col bg-canvas text-fg overflow-hidden">
      {/* Top Toolbar */}
      <div
        className={`px-3 sm:px-4 py-2 border-b border-line-subtle bg-surface-subtle flex ${
          confirmArchive ? "flex-wrap" : ""
        } items-center justify-between gap-2 shrink-0`}
      >
        <div className="flex items-center gap-2 min-w-0">
          <Workflow className="h-4 w-4 text-accent-text shrink-0" />
          <h1 className="text-sm font-semibold text-fg truncate">{t("tasks.title")}</h1>
          <span className="hidden md:inline text-[11px] text-fg-muted truncate">
            {t("tasks.subtitle")}
          </span>
        </div>

        <div
          className={`flex ${
            confirmArchive ? "flex-wrap" : ""
          } items-center gap-1.5 shrink-0 max-w-full`}
        >
          {onOpenMachineSettings && (
            <button
              type="button"
              onClick={onOpenMachineSettings}
              aria-label={
                skillsNeedsUpdate ? t("tasks.skills.installOrUpdateAria") : t("tasks.skills.label")
              }
              title={t("tasks.skills.title")}
              className={`h-7 inline-flex items-center gap-1.5 rounded-md border px-2 text-xs font-medium transition ${
                skillsNeedsUpdate
                  ? "border-warning-line bg-warning-subtle text-warning hover:opacity-90"
                  : "border-line bg-surface text-fg-secondary hover:bg-hover"
              }`}
            >
              <Sparkles className="h-3.5 w-3.5" />
              <span className="hidden sm:inline">
                {skillsNeedsUpdate ? t("tasks.skills.installOrUpdate") : t("tasks.skills.label")}
              </span>
            </button>
          )}
          {confirmArchive ? (
            <div className="inline-flex items-center gap-1 rounded-md border border-warning-line bg-warning-subtle px-2 py-0.5 text-[11px] text-warning">
              <span className="sm:hidden">{t("tasks.archive.shortPrompt")}</span>
              <span className="hidden sm:inline">
                {isGlobalView ? t("tasks.archive.globalPrompt") : t("tasks.archive.projectPrompt")}
              </span>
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
                className="rounded bg-warning-solid hover:opacity-90 px-1.5 py-0.5 text-[10.5px] font-medium text-accent-fg"
              >
                {t("tasks.archive.confirm")}
              </button>
              <button
                type="button"
                onClick={() => setConfirmArchive(false)}
                className="text-fg-muted hover:text-fg px-1"
              >
                {t("common.cancel")}
              </button>
            </div>
          ) : (
            <button
              type="button"
              disabled={busyAction}
              onClick={() => setConfirmArchive(true)}
              aria-label={t("tasks.archive.aria")}
              title={t("tasks.archive.title")}
              className="h-7 inline-flex items-center gap-1 rounded-md border border-line bg-surface hover:bg-hover px-2 text-xs text-fg-secondary"
            >
              <Archive className="h-3.5 w-3.5" />
              <span className="hidden sm:inline">{t("tasks.archive.button")}</span>
            </button>
          )}
          <button
            type="button"
            onClick={() => void refreshAll()}
            aria-label={t("tasks.refreshAria")}
            className="h-7 w-7 inline-flex items-center justify-center rounded-md border border-line bg-surface hover:bg-hover text-fg-secondary"
          >
            <RefreshCw className={`h-3.5 w-3.5 ${loading ? "animate-spin" : ""}`} />
          </button>
          <button
            type="button"
            onClick={() => setNewTaskDefaults({ scopeRoot: selectedScope })}
            className="h-7 inline-flex items-center gap-1 rounded-md bg-accent hover:bg-accent-hover px-2.5 sm:px-3 text-xs font-medium text-accent-fg"
          >
            <Plus className="h-3.5 w-3.5" />
            <span className="sm:hidden">{t("tasks.newTaskShort")}</span>
            <span className="hidden sm:inline">{t("tasks.newTask")}</span>
          </button>
        </div>
      </div>

      {/* Phase 3 Insights Metrics Strip */}
      {metrics && (
        <div
          role="region"
          aria-label={t("tasks.insights.regionAria")}
          tabIndex={0}
          className="px-3 sm:px-4 py-1.5 border-b border-line-subtle bg-surface flex flex-nowrap sm:flex-wrap items-center gap-3 sm:gap-4 overflow-x-auto text-[11px] text-fg-muted shrink-0"
        >
          <span className="inline-flex items-center gap-1 text-fg-secondary font-medium shrink-0 whitespace-nowrap">
            <BarChart3 className="h-3.5 w-3.5 text-accent-text" />
            {t("tasks.insights.label")}
          </span>
          <span className="shrink-0 whitespace-nowrap">
            {t("tasks.insights.running")}{" "}
            <strong className="text-info tabular-nums">{metrics.running_tasks}</strong>
          </span>
          <span className="shrink-0 whitespace-nowrap">
            {t("tasks.insights.queued")}{" "}
            <strong className="text-fg tabular-nums">{metrics.queued_tasks}</strong>
          </span>
          <span className="shrink-0 whitespace-nowrap">
            {t("tasks.insights.needsYou")}{" "}
            <strong className="text-warning tabular-nums">{metrics.needs_you_tasks}</strong>
          </span>
          <span className="shrink-0 whitespace-nowrap">
            {t("tasks.insights.success")}{" "}
            <strong className="text-success tabular-nums">
              {metrics.success_rate_pct.toFixed(0)}%
            </strong>
          </span>
          <span className="shrink-0 whitespace-nowrap">
            {t("tasks.insights.avgRun")}{" "}
            <strong className="text-fg">{formatDuration(metrics.avg_duration_sec, locale)}</strong>
          </span>
          <span className="shrink-0 whitespace-nowrap">
            {t("tasks.insights.gateBlock")}{" "}
            <strong className="text-danger tabular-nums">
              {metrics.gate_block_pct.toFixed(0)}%
            </strong>
          </span>
        </div>
      )}

      {err && (
        <div className="mx-4 mt-3 rounded-lg border border-danger-line bg-danger-subtle px-3 py-2 text-xs text-danger shrink-0">
          {err}
        </div>
      )}

      {/* Main 2-column layout inside standalone Tasks Tab: Scope Rail + Content */}
      <div className="flex-1 min-h-0 flex flex-col md:flex-row overflow-hidden">
        {/* Left/Top Scope Navigation Rail (Global + Active Projects/Git Repos) */}
        <aside
          aria-label={t("tasks.scopes.aria")}
          className="md:w-56 shrink-0 border-b md:border-b-0 md:border-r border-line-subtle bg-surface-subtle p-2 flex md:flex-col gap-1 overflow-x-auto md:overflow-y-auto"
        >
          {visibleScopes.map((sc) => {
            const active = selectedScope === sc.scope_root;
            const isGlob = sc.scope_root === "";
            const scopeNeedsYou = isGlob
              ? computeNeedsYouCount(allOpenAsks, taskGroups)
              : sc.needs_you_count + (pendingGroupsByScope.get(sc.scope_root) ?? 0);
            const scopeTaskCount = isGlob
              ? allTasks.length
              : (taskCountByScope.get(sc.scope_root) ?? 0);
            return (
              <button
                key={sc.scope_root || "__global"}
                type="button"
                title={t("tasks.scopes.tooltip", {
                  tasks: scopeTaskCount,
                  taskUnit:
                    scopeTaskCount === 1
                      ? t("tasks.scopes.taskSingular")
                      : t("tasks.scopes.taskPlural"),
                  bots: sc.bot_count,
                  botUnit:
                    sc.bot_count === 1
                      ? t("tasks.scopes.botSingular")
                      : t("tasks.scopes.botPlural"),
                })}
                onClick={() => {
                  setSelectedScope(sc.scope_root);
                  setGroupFilter("all");
                }}
                className={`shrink-0 md:w-full flex items-center justify-between gap-2 rounded-lg px-2.5 py-2 text-xs transition ${
                  active
                    ? "bg-active text-fg font-medium"
                    : "text-fg-muted hover:bg-hover hover:text-fg-secondary"
                }`}
              >
                <span className="flex items-center gap-2 min-w-0">
                  {isGlob ? (
                    <Globe className="h-3.5 w-3.5 text-accent-text shrink-0" />
                  ) : (
                    <FolderGit2 className="h-3.5 w-3.5 text-success shrink-0" />
                  )}
                  <span className="truncate">{isGlob ? t("common.global") : sc.name}</span>
                </span>
                <span className="flex items-center gap-1 shrink-0">
                  {sc.running_tasks > 0 && (
                    <span
                      title={t("tasks.scopes.runningTitle", { count: sc.running_tasks })}
                      className="h-1.5 w-1.5 rounded-full bg-info-solid animate-pulse"
                    />
                  )}
                  {scopeNeedsYou > 0 && (
                    <span className="rounded-full bg-warning-subtle border border-warning-line px-1.5 py-0.5 text-[10px] font-semibold text-warning tabular-nums">
                      {scopeNeedsYou}
                    </span>
                  )}
                  <span className="text-[10px] text-fg-muted tabular-nums">{scopeTaskCount}</span>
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
              : "flex-1 min-w-0 overflow-y-auto p-2.5 pb-20 sm:p-4 sm:pb-20 md:pb-4 space-y-3 sm:space-y-4"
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
            /* ---- GLOBAL VIEW: Task-first cross-project overview + collapsible Bots below | Workflow DAG ---- */
            <div
              className={
                isWorkflowActive ? "flex-1 min-h-0 flex flex-col gap-3" : "space-y-4"
              }
            >
              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-line-subtle pb-2 shrink-0">
                <div className="flex items-center gap-2 text-xs font-semibold text-fg">
                  <Globe className="h-3.5 w-3.5 text-accent-text shrink-0" />
                  <span>{t("common.global")}</span>
                  <span className="text-fg-muted font-normal">
                    {t("tasks.global.taskCount", {
                      count: scopedTasks.length,
                      unit:
                        scopedTasks.length === 1
                          ? t("tasks.scopes.taskSingular")
                          : t("tasks.scopes.taskPlural"),
                    })}
                  </span>
                </div>
                <div className="flex flex-wrap items-center gap-1.5">
                  <select
                    aria-label={t("tasks.filter.byStatusAria")}
                    value={statusFilter}
                    onChange={(e) => setStatusFilter(e.target.value)}
                    className="rounded-md border border-line bg-input px-2 py-1 text-xs text-fg"
                  >
                    {statusFilterOptions.map((opt) => (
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
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <h2 className="text-xs font-semibold uppercase tracking-wider text-fg-muted">
                        {t("tasks.global.tasksAcrossProjects", { count: scopedTasks.length })}
                      </h2>
                    </div>

                    {globalTasksByProject.length === 0 ? (
                      <TaskList tasks={[]} causalMode={causalMode} onSelectTask={setDetailTaskId} />
                    ) : (
                      <div className="space-y-3">
                        {globalTasksByProject.map((sec) => (
                          <div key={sec.root || "__global"} className="space-y-1.5">
                            <div className="flex items-center justify-between">
                              <button
                                type="button"
                                onClick={() => setSelectedScope(sec.root)}
                                className="inline-flex items-center gap-1.5 text-xs font-semibold text-fg hover:text-accent-text"
                              >
                                {sec.root ? (
                                  <FolderGit2 className="h-3.5 w-3.5 text-success" />
                                ) : (
                                  <Globe className="h-3.5 w-3.5 text-accent-text" />
                                )}
                                <span>{sec.name}</span>
                                <span className="text-fg-muted font-normal">({sec.tasks.length})</span>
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

                  <GlobalBotsSection
                    bots={allBots}
                    hasAnyTasksOrGroups={allTasks.length > 0 || taskGroups.length > 0}
                    expandedOverride={globalBotsExpandedOverride}
                    onToggleExpanded={setGlobalBotsExpandedOverride}
                    copiedPrompt={copiedPrompt}
                    busyAction={busyAction}
                    onCopyInitPrompt={copyInitPrompt}
                    onOpenMemory={setMemoryTarget}
                    onSignedAction={sendSigned}
                    onSignedBatchAction={sendSignedBatch}
                    bulkTrustOpen={bulkTrustTarget === "__global"}
                    onBulkTrustOpenChange={(open) =>
                      setBulkTrustTarget(open ? "__global" : null)
                    }
                  />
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
              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-line-subtle pb-2 shrink-0">
                <div className="flex items-center gap-1">
                  {(
                    [
                      { id: "tasks", label: t("tasks.subtab.tasks", { count: scopedTasks.length }) },
                      {
                        id: "groups",
                        label: t("tasks.subtab.botPipelines", { count: scopedGroups.length }),
                      },
                      {
                        id: "worktrees",
                        label: t("tasks.subtab.worktrees", { count: activeWorktrees.length }),
                      },
                    ] as const
                  ).map((tab) => (
                    <button
                      key={tab.id}
                      type="button"
                      onClick={() => setProjectSubTab(tab.id)}
                      className={`h-7 rounded-lg px-3 text-xs font-medium transition ${
                        projectSubTab === tab.id
                          ? "bg-active text-fg"
                          : "text-fg-muted hover:bg-hover hover:text-fg-secondary"
                      }`}
                    >
                      {tab.label}
                    </button>
                  ))}
                </div>

                {projectSubTab === "tasks" && (
                  <div className="flex flex-wrap items-center gap-1.5">
                    {scopedGroups.length > 0 && (
                      <select
                        value={groupFilter}
                        onChange={(e) => setGroupFilter(e.target.value)}
                        className="rounded-md border border-line bg-input px-2 py-1 text-xs text-fg"
                      >
                        <option value="all">{t("tasks.filter.allBotPipelines")}</option>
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
                      className="rounded-md border border-line bg-input px-2 py-1 text-xs text-fg"
                    >
                      {statusFilterOptions.map((opt) => (
                        <option key={opt.value} value={opt.value}>
                          {opt.label}
                        </option>
                      ))}
                    </select>
                    {viewMode === "blocks" && (
                      <button
                        type="button"
                        onClick={() => setCausalMode((v) => !v)}
                        className="h-7 rounded-md border border-line bg-input px-2.5 text-xs text-fg-secondary hover:bg-hover"
                      >
                        {causalMode ? t("tasks.viewCausal") : t("tasks.viewFlat")}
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
                        onSignedBatchAction={sendSignedBatch}
                        bulkTrustOpen={bulkTrustTarget === `${g.scope_root}|${g.id}`}
                        onBulkTrustOpenChange={(open) =>
                          setBulkTrustTarget(open ? `${g.scope_root}|${g.id}` : null)
                        }
                      />
                    ))}
                  </div>
                ))}

              {projectSubTab === "worktrees" && (
                <div className="space-y-2">
                  {activeWorktrees.length === 0 ? (
                    <div className="rounded-xl border border-dashed border-line p-8 text-center text-xs text-fg-muted">
                      {t("tasks.worktrees.empty")}
                    </div>
                  ) : (
                    activeWorktrees.map((wt) => (
                      <div
                        key={wt.worktree_path}
                        className="rounded-xl border border-line-subtle bg-surface p-3 flex flex-col sm:flex-row sm:items-center sm:justify-between gap-2"
                      >
                        <div className="w-full sm:w-auto min-w-0 sm:flex-1 space-y-0.5">
                          <div className="flex items-center gap-2 text-xs min-w-0">
                            <GitBranch className="h-3.5 w-3.5 text-info shrink-0" />
                            <span className="font-mono text-info truncate">{wt.branch_name}</span>
                            {wt.task_status && (
                              <span
                                className={`rounded border px-1.5 py-0.5 text-[10px] ${statusBadgeClass(
                                  wt.task_status
                                )}`}
                              >
                                {formatTaskStatus(wt.task_status, locale)}
                              </span>
                            )}
                          </div>
                          <div className="font-mono text-[10.5px] text-fg-muted truncate">
                            {wt.worktree_path}
                          </div>
                        </div>
                        <button
                          type="button"
                          disabled={busyAction}
                          onClick={() =>
                            void sendSigned("cleanup_worktree", {
                              worktree_path: wt.worktree_path,
                              project_root: wt.project_root,
                            })
                          }
                          className="h-7 inline-flex items-center gap-1 rounded-md border border-danger-line bg-danger-subtle hover:opacity-90 px-2.5 text-xs text-danger disabled:opacity-50"
                        >
                          <Trash2 className="h-3 w-3" />
                          <span>{t("tasks.worktrees.cleanup")}</span>
                        </button>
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
