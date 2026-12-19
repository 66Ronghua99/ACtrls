/// <reference types="vite/client" />
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  ActionApproveTaskGroup,
  ActionArchiveTaskGroup,
  ActionCancelTaskGroup,
  ActionUpdateTaskGroup,
  EventTaskGroupUpdated,
  type HydraClient,
  type BotGroupSummary,
  type BotSummary,
  type MachineInfo,
  type ProjectScopeSummary,
  type TaskAskItem,
  type TaskGroupSummary,
  type TaskSummary,
  type VaultKeyManager,
  type WorktreeInfo,
} from "@hydra/protocol";
import {
  filterActiveWorktrees,
  readStoredTasksViewMode,
  TASKS_VIEW_MODE_STORAGE_KEY,
  TasksView,
  TasksViewModeSwitcher,
  writeStoredTasksViewMode,
} from "./TasksView.js";
import tasksViewSource from "./TasksView.tsx?raw";
import taskDetailDrawerSource from "../components/TaskDetailDrawer.tsx?raw";
import {
  botTrustBadgeClass,
  computeNeedsYouCount,
  dispatchSignedTaskAction,
  filterVisibleTaskScopes,
  formatDuration,
  formatTaskGroupContext,
  hasNonTerminalGroupTasks,
  shouldRefreshTasksOnEvent,
  statusBadgeClass as utilsStatusBadgeClass,
  summarizeBotsHealth,
  TASK_STATUS_FILTER_OPTIONS,
  taskGroupStatusBadgeClass,
  waitingReasonBadgeClass,
} from "../components/tasks/tasksUtils.js";
import {
  CompactNeedsYouBannerView,
  formatNeedsYouBreakdown,
  NeedsYouBanner,
} from "../components/tasks/NeedsYouBanner.js";
import { TaskGroupCard, TaskGroupsAndStandaloneSection } from "../components/tasks/TaskGroupSection.js";
import { TaskChainRow, TaskList, TaskRow } from "../components/tasks/TaskList.js";
import {
  BotCard,
  BotCardView,
  BotGroupCard,
  ColdStartCard,
  GlobalBotsSection,
} from "../components/tasks/BotRegistryPanels.js";
import {
  canResumeTask,
  deriveBotSessionStatus,
  formatWaitingReason,
  statusBadgeClass,
  TaskDetailDrawer,
  TaskDetailWaitingCallout,
  TaskGroupBadge,
} from "../components/TaskDetailDrawer.js";
import {
  buildCreateTaskPayload,
  filterSelectableTaskGroups,
  NewTaskModal,
} from "../components/NewTaskModal.js";

function mockClient(): HydraClient {
  return {
    rpc: vi.fn(async () => ({ type: "rpc_response", payload: {} })),
    subscribeEvent: vi.fn(() => () => {}),
  } as unknown as HydraClient;
}

function mockVault(): VaultKeyManager {
  return {
    isUnlocked: vi.fn(() => true),
    signWriteEnvelope: vi.fn(async () => ({})),
  } as unknown as VaultKeyManager;
}

const onlineMachine: MachineInfo = {
  machine_id: "m-1",
  name: "mac-mini",
  os: "darwin",
  mode: "control",
  online: true,
  last_seen_at: 1796220000,
};

const secondOnlineMachine: MachineInfo = {
  machine_id: "m-2",
  name: "linux-box",
  os: "linux",
  mode: "control",
  online: true,
  last_seen_at: 1796220000,
};

describe("TasksView standalone tab SSR smoke", () => {
  it("renders empty-state cold-start onboarding with starter packs and Global scope rail without a local machine selector", () => {
    const html = renderToStaticMarkup(
      <TasksView
        client={mockClient()}
        vault={mockVault()}
        machines={[onlineMachine, secondOnlineMachine]}
        selectedMachineId="m-1"
        onOpenBotSession={() => {}}
        onRequestUnlock={() => {}}
      />
    );
    expect(html).toContain("Workflow");
    expect(html).toContain("Task-driven bot pipelines");
    expect(html).toContain("Global");
    expect(html).toContain("Tasks Across Projects");
    expect(html).toContain('data-testid="global-bots-section"');
    expect(html.indexOf("Tasks Across Projects")).toBeLessThan(
      html.indexOf('data-testid="global-bots-section"')
    );
    expect(html).toContain("Initialize Workflow Bots");
    expect(html).toContain("dev-pr-flow");
    expect(html).toContain("feature-branch-flow");
    expect(html).toContain("pr-ci-hardened");
    expect(html).toContain("agy · gemini-4-neon · high");
    expect(html).not.toContain('aria-label="Select machine"');
  });

  it("renders empty machine prompt when no machines are enrolled", () => {
    const html = renderToStaticMarkup(
      <TasksView
        client={mockClient()}
        vault={mockVault()}
        machines={[]}
        selectedMachineId={null}
        onOpenBotSession={() => {}}
        onRequestUnlock={() => {}}
      />
    );
    expect(html).toContain("No machines enrolled yet");
  });

  it("renders offline notice when active machine is offline", () => {
    const html = renderToStaticMarkup(
      <TasksView
        client={mockClient()}
        vault={mockVault()}
        machines={[{ ...onlineMachine, online: false }]}
        selectedMachineId="m-1"
        onOpenBotSession={() => {}}
        onRequestUnlock={() => {}}
      />
    );
    expect(html).toContain("mac-mini");
    expect(html).toContain("currently offline");
  });
});

describe("deriveBotSessionStatus", () => {
  it("returns idle for completed or cancelled runs", () => {
    expect(deriveBotSessionStatus("completed", "completed")).toBe("idle");
    expect(deriveBotSessionStatus("cancelled", "cancelled")).toBe("idle");
    expect(deriveBotSessionStatus("running", "completed")).toBe("idle");
  });

  it("returns running only while both run and task are actively running", () => {
    expect(deriveBotSessionStatus("running", "running")).toBe("running");
    expect(deriveBotSessionStatus("running", "gate_checking")).toBe("running");
  });

  it("returns error for failed or interrupted runs", () => {
    expect(deriveBotSessionStatus("failed", "failed")).toBe("error");
    expect(deriveBotSessionStatus("interrupted", "ready")).toBe("error");
  });
});

describe("canResumeTask & queued statusBadgeClass", () => {
  const withSession = [{ session_id: "sess-1" }];

  it("blocks duplicate resume when task is already queued in ready", () => {
    expect(canResumeTask("ready", "pr.merge", withSession)).toBe(false);
  });

  it("blocks resume when task is running, gate_checking, finish, or has no prior session", () => {
    expect(canResumeTask("running", "pr.merge", withSession)).toBe(false);
    expect(canResumeTask("gate_checking", "pr.merge", withSession)).toBe(false);
    expect(canResumeTask("failed", "finish", withSession)).toBe(false);
    expect(canResumeTask("failed", "pr.merge", [{ session_id: "" }])).toBe(false);
    expect(canResumeTask("failed", "pr.merge", [])).toBe(false);
  });

  it("allows resume for paused or terminal tasks with a prior session", () => {
    expect(canResumeTask("failed", "pr.merge", withSession)).toBe(true);
    expect(canResumeTask("cancelled", "pr.merge", withSession)).toBe(true);
    expect(canResumeTask("completed", "pr.merge", withSession)).toBe(true);
    expect(canResumeTask("needs_you", "pr.merge", withSession)).toBe(true);
  });

  it("styles ready queued tasks and status/trust badges using semantic theme tokens", () => {
    expect(statusBadgeClass("ready")).toBe("bg-accent-subtle text-accent-text border-accent-line");
    expect(utilsStatusBadgeClass("queued")).toBe(
      "bg-accent-subtle text-accent-text border-accent-line"
    );
    expect(utilsStatusBadgeClass("running")).toBe("bg-info-subtle text-info border-info-line");
    expect(utilsStatusBadgeClass("completed")).toBe(
      "bg-success-subtle text-success border-success-line"
    );
    expect(utilsStatusBadgeClass("failed")).toBe(
      "bg-danger-subtle text-danger border-danger-line"
    );
    expect(utilsStatusBadgeClass("waiting_human")).toBe(
      "bg-warning-subtle text-warning border-warning-line"
    );
    expect(utilsStatusBadgeClass("pending_approval")).toBe(
      "bg-warning-subtle text-warning border-warning-line"
    );
    expect(utilsStatusBadgeClass("cancelled")).toBe("bg-elevated text-fg-muted border-line");

    expect(taskGroupStatusBadgeClass("active")).toBe(
      "bg-success-subtle text-success border-success-line"
    );
    expect(taskGroupStatusBadgeClass("pending_approval")).toBe(
      "bg-warning-subtle text-warning border-warning-line"
    );
    expect(waitingReasonBadgeClass("lock")).toBe(
      "bg-warning-subtle text-warning border-warning-line"
    );
    expect(waitingReasonBadgeClass("deps")).toBe(
      "bg-accent-subtle text-accent-text border-accent-line"
    );
    expect(waitingReasonBadgeClass("group")).toBe("bg-info-subtle text-info border-info-line");

    expect(botTrustBadgeClass("trusted", true)).toContain("bg-success-subtle");
    expect(botTrustBadgeClass("trusted", false)).toContain("bg-elevated");
    expect(botTrustBadgeClass("untrusted")).toBe(
      "border-warning-line bg-warning-subtle text-warning"
    );
    expect(botTrustBadgeClass("modified")).toBe(
      "border-warning-line bg-warning-subtle text-warning"
    );
  });
});

function extractText(node: React.ReactNode): string {
  if (node === null || node === undefined || typeof node === "boolean") return "";
  if (typeof node === "string" || typeof node === "number") return String(node);
  if (Array.isArray(node)) return node.map(extractText).join("");
  if (React.isValidElement<{ children?: React.ReactNode }>(node)) {
    return extractText(node.props.children);
  }
  return "";
}

function findButtonsByText(
  node: React.ReactNode,
  label: string
): Array<React.ReactElement<{ onClick?: () => unknown; disabled?: boolean; children?: React.ReactNode }>> {
  const out: Array<
    React.ReactElement<{ onClick?: () => unknown; disabled?: boolean; children?: React.ReactNode }>
  > = [];
  const walk = (n: React.ReactNode) => {
    if (n === null || n === undefined || typeof n === "boolean") return;
    if (Array.isArray(n)) {
      for (const child of n) walk(child);
      return;
    }
    if (
      React.isValidElement<{
        onClick?: () => unknown;
        disabled?: boolean;
        children?: React.ReactNode;
      }>(n)
    ) {
      if (n.type === "button" && extractText(n.props.children).trim() === label) {
        out.push(n);
      }
      walk(n.props.children);
    }
  };
  walk(node);
  return out;
}

function makeTask(overrides: Partial<TaskSummary>): TaskSummary {
  return {
    id: "tsk-1",
    root_id: "tsk-1",
    hop_count: 0,
    type: "dev.code",
    title: "Implement feature",
    project_root: "/repo/hydra",
    project_name: "Hydra",
    status: "ready",
    created_by: "owner",
    created_at: 1796220000,
    updated_at: 1796220000,
    ...overrides,
  };
}

function makeGroup(overrides: Partial<TaskGroupSummary>): TaskGroupSummary {
  return {
    id: "tg-1",
    project_root: "/repo/hydra",
    project_name: "Hydra",
    title: "Feature Branch Rollout",
    description: "Parallel feature work with serial branch merge",
    status: "active",
    context: {
      base_branch: "dev",
      target_branch: "feat/1",
    },
    counts: {
      total: 4,
      completed: 2,
      running: 1,
      needs_you: 1,
    },
    created_by: "local-cli",
    created_at: 1796220000,
    updated_at: 1796220010,
    ...overrides,
  };
}

describe("Task Groups: Pending approval in Needs You & 1-click Ed25519 actions", () => {
  it("renders pending_approval Task Group with context chips, staged tasks & deps, and dispatches signed approve_task_group", async () => {
    const pendingGroup = makeGroup({
      id: "tg-pending-1",
      title: "Issue #5 Release Batch",
      status: "pending_approval",
      counts: { total: 2, staged: 2 },
    });
    const stagedTask1 = makeTask({
      id: "tsk-stage-1",
      title: "Build backend endpoints",
      task_group_id: pendingGroup.id,
      status: "staged",
      created_at: 1796220001,
    });
    const stagedTask2 = makeTask({
      id: "tsk-stage-2",
      type: "release.merge",
      title: "Merge feat/1 into dev",
      task_group_id: pendingGroup.id,
      status: "staged",
      depends_on: [stagedTask1.id],
      depends_mode: "chain",
      created_at: 1796220002,
    });
    const allTasks = [stagedTask1, stagedTask2];
    const taskById = new Map(allTasks.map((t) => [t.id, t]));

    const signedEnv = { req_id: "r1", owner_sig: "sig-ed25519" };
    const client = {
      rpc: vi.fn(async () => ({ type: "rpc_response", payload: {} })),
      subscribeEvent: vi.fn(() => () => {}),
    } as unknown as HydraClient;
    const vault = {
      isUnlocked: vi.fn(() => true),
      signWriteEnvelope: vi.fn(async () => signedEnv),
    } as unknown as VaultKeyManager;
    const onRequestUnlock = vi.fn();

    const onSignedAction = (action: string, payload: unknown) =>
      dispatchSignedTaskAction({
        client,
        vault,
        machineId: "m-1",
        action,
        payload,
        onRequestUnlock,
      }).then(() => {});

    const props = {
      asks: [] as TaskAskItem[],
      pendingGroups: [pendingGroup],
      allTasks,
      taskById,
      busyAction: false,
      onSelectTask: vi.fn(),
      onSignedAction,
    };

    const html = renderToStaticMarkup(<NeedsYouBanner {...props} />);
    expect(html).toContain("Needs You (1)");
    expect(html).toContain("Issue #5 Release Batch");
    expect(html).toContain("pending_approval");
    expect(html).toContain("base_branch: dev");
    expect(html).toContain("target_branch: feat/1");
    expect(html).toContain("Build backend endpoints");
    expect(html).toContain("Merge feat/1 into dev");
    expect(html).toContain("depends on: tsk-stage-1 (Build backend endpoints) [chain]");
    expect(html).toContain("Approve Group");
    expect(html).toContain("Cancel");

    // Simulate clicking Approve Group and Cancel buttons directly via element tree.
    const tree = NeedsYouBanner(props);
    const approveButtons = findButtonsByText(tree, "Approve Group");
    expect(approveButtons).toHaveLength(1);
    await approveButtons[0]!.props.onClick?.();

    expect(vault.signWriteEnvelope).toHaveBeenCalledWith(
      "m-1",
      ActionApproveTaskGroup,
      {
        task_group_id: "tg-pending-1",
        decision: "approve",
      }
    );
    expect(client.rpc).toHaveBeenCalledWith("m-1", ActionApproveTaskGroup, signedEnv);

    const cancelButtons = findButtonsByText(tree, "Cancel");
    expect(cancelButtons).toHaveLength(1);
    await cancelButtons[0]!.props.onClick?.();

    expect(vault.signWriteEnvelope).toHaveBeenCalledWith(
      "m-1",
      ActionApproveTaskGroup,
      {
        task_group_id: "tg-pending-1",
        decision: "cancel",
      }
    );
    expect(onRequestUnlock).not.toHaveBeenCalled();
  });

  it("prompts onRequestUnlock instead of calling RPC when vault is locked", async () => {
    const pendingGroup = makeGroup({ id: "tg-locked", status: "pending_approval" });
    const client = mockClient();
    const vault = {
      isUnlocked: vi.fn(() => false),
      signWriteEnvelope: vi.fn(),
    } as unknown as VaultKeyManager;
    const onRequestUnlock = vi.fn();

    const tree = NeedsYouBanner({
      asks: [],
      pendingGroups: [pendingGroup],
      allTasks: [],
      taskById: new Map(),
      busyAction: false,
      onSelectTask: vi.fn(),
      onSignedAction: (action, payload) =>
        dispatchSignedTaskAction({
          client,
          vault,
          machineId: "m-1",
          action,
          payload,
          onRequestUnlock,
        }).then(() => {}),
    });

    const [approveBtn] = findButtonsByText(tree, "Approve Group");
    await approveBtn!.props.onClick?.();

    expect(onRequestUnlock).toHaveBeenCalledTimes(1);
    expect(vault.signWriteEnvelope).not.toHaveBeenCalled();
    expect(client.rpc).not.toHaveBeenCalled();
  });

  it("counts pending_approval Task Groups alongside open asks and refreshes on task_group.updated", () => {
    const asks: TaskAskItem[] = [
      {
        id: "ask-1",
        task_id: "tsk-1",
        kind: "approval_complete",
        prompt: "Approve merge?",
        status: "open",
        created_at: 1796220000,
      },
    ];
    const groups: TaskGroupSummary[] = [
      makeGroup({ id: "tg-a", status: "pending_approval" }),
      makeGroup({ id: "tg-b", status: "active" }),
      makeGroup({ id: "tg-c", status: "pending_approval" }),
      makeGroup({ id: "tg-d", status: "paused" }),
    ];

    expect(computeNeedsYouCount(asks, groups)).toBe(3);
    expect(shouldRefreshTasksOnEvent(EventTaskGroupUpdated)).toBe(true);
    expect(shouldRefreshTasksOnEvent("task.updated")).toBe(true);
    expect(shouldRefreshTasksOnEvent("session.updated")).toBe(false);
  });
});

describe("Task Groups: Active collapsible card, Pause/Resume/Cancel/Archive, and Standalone Tasks", () => {
  it("renders active Task Group rollup counts, context chips, signed Pause/Cancel/Archive actions, and Standalone Tasks", async () => {
    const activeGroup = makeGroup({
      id: "tg-active-1",
      title: "Parallel Auth Refactor",
      status: "active",
      context: { base_branch: "dev", target_branch: "feat/auth" },
      counts: { total: 4, completed: 2, running: 1, needs_you: 1 },
    });
    const groupedTask = makeTask({
      id: "tsk-in-group",
      title: "Refactor token verifier",
      task_group_id: activeGroup.id,
      status: "running",
    });
    const standaloneTask = makeTask({
      id: "tsk-standalone",
      title: "Daily repo health check",
      task_group_id: undefined,
      status: "completed",
    });

    const signedEnv = { req_id: "r2", owner_sig: "sig-2" };
    const client = {
      rpc: vi.fn(async () => ({ type: "rpc_response", payload: {} })),
      subscribeEvent: vi.fn(() => () => {}),
    } as unknown as HydraClient;
    const vault = {
      isUnlocked: vi.fn(() => true),
      signWriteEnvelope: vi.fn(async () => signedEnv),
    } as unknown as VaultKeyManager;

    const onSignedAction = (action: string, payload: unknown) =>
      dispatchSignedTaskAction({
        client,
        vault,
        machineId: "m-1",
        action,
        payload,
        onRequestUnlock: vi.fn(),
      }).then(() => {});

    const renderTasks = (items: TaskSummary[]) => (
      <div>
        {items.map((t) => (
          <TaskRow key={t.id} task={t} onSelectTask={() => {}} />
        ))}
      </div>
    );

    const html = renderToStaticMarkup(
      <TaskGroupsAndStandaloneSection
        groups={[activeGroup]}
        tasks={[groupedTask, standaloneTask]}
        hasActiveFilter={false}
        collapsedGroups={{}}
        busyAction={false}
        onToggleCollapse={() => {}}
        onSignedAction={onSignedAction}
        renderTasks={renderTasks}
      />
    );

    expect(html).toContain('data-testid="task-group-card-tg-active-1"');
    expect(html).toContain("Parallel Auth Refactor");
    expect(html).toContain('title="Parallel Auth Refactor (tg-active-1)"');
    expect(html).toContain("feat/auth → dev");
    expect(html).not.toContain("base_branch: dev");
    expect(html).not.toContain("target_branch: feat/auth");
    expect(html).toContain("2/4");
    expect(html).toContain("1 run");
    expect(html).toContain("1 ask");
    expect(html).toContain("Refactor token verifier");
    expect(html).toContain("Pause");
    expect(html).toContain("Cancel");
    expect(html).not.toContain("Cancel Group");
    expect(html).toContain("Archive");
    expect(html).toContain('data-testid="standalone-tasks-section"');
    expect(html).toContain("Standalone Tasks (1)");
    expect(html).toContain("Daily repo health check");

    // Verify collapsed state hides member tasks while preserving card header & rollup.
    const collapsedHtml = renderToStaticMarkup(
      <TaskGroupCard
        group={activeGroup}
        tasks={[groupedTask]}
        collapsed
        busyAction={false}
        onToggleCollapse={() => {}}
        onSignedAction={onSignedAction}
        renderTasks={renderTasks}
      />
    );
    expect(collapsedHtml).toContain('aria-expanded="false"');
    expect(collapsedHtml).toContain("2/4");
    expect(collapsedHtml).not.toContain("Refactor token verifier");

    // Verify Pause, Cancel confirmation, and Archive guard/dispatch.
    expect(hasNonTerminalGroupTasks(activeGroup.counts)).toBe(true);
    const onConfirmCancelChange = vi.fn();
    const cardTree = TaskGroupCard({
      group: activeGroup,
      tasks: [groupedTask],
      collapsed: false,
      busyAction: false,
      confirmingCancel: false,
      onConfirmCancelChange,
      onToggleCollapse: vi.fn(),
      onSignedAction,
      renderTasks,
    });

    await findButtonsByText(cardTree, "Pause")[0]!.props.onClick?.();
    expect(vault.signWriteEnvelope).toHaveBeenCalledWith("m-1", ActionUpdateTaskGroup, {
      task_group_id: "tg-active-1",
      status: "paused",
    });

    // Archive must be disabled while active/queued tasks remain in the group.
    const activeArchiveBtn = findButtonsByText(cardTree, "Archive")[0]!;
    expect(activeArchiveBtn.props.disabled).toBe(true);

    // First click on Cancel requests confirmation instead of cancelling immediately.
    await findButtonsByText(cardTree, "Cancel")[0]!.props.onClick?.();
    expect(onConfirmCancelChange).toHaveBeenCalledWith(true);
    expect(vault.signWriteEnvelope).not.toHaveBeenCalledWith(
      "m-1",
      ActionCancelTaskGroup,
      expect.anything()
    );

    // Confirming cancel dispatches signed cancel_task_group.
    const confirmingTree = TaskGroupCard({
      group: activeGroup,
      tasks: [groupedTask],
      collapsed: false,
      busyAction: false,
      confirmingCancel: true,
      onConfirmCancelChange,
      onToggleCollapse: vi.fn(),
      onSignedAction,
      renderTasks,
    });
    await findButtonsByText(confirmingTree, "Confirm Cancel")[0]!.props.onClick?.();
    expect(vault.signWriteEnvelope).toHaveBeenCalledWith("m-1", ActionCancelTaskGroup, {
      task_group_id: "tg-active-1",
      reason: "Cancelled by owner",
    });

    // Terminal group enables Archive and dispatches signed archive_task_group.
    const terminalGroup = makeGroup({
      id: "tg-done-1",
      status: "active",
      counts: { total: 2, completed: 2, failed: 1 },
      context: { base_branch: "dev", target_branch: "feat/done", pr: "#42" },
    });
    expect(hasNonTerminalGroupTasks(terminalGroup.counts)).toBe(false);
    const terminalHtml = renderToStaticMarkup(
      <TaskGroupCard
        group={terminalGroup}
        tasks={[]}
        collapsed={false}
        busyAction={false}
        onToggleCollapse={() => {}}
        onSignedAction={onSignedAction}
        renderTasks={renderTasks}
      />
    );
    expect(terminalHtml).toContain("feat/done → dev");
    expect(terminalHtml).toContain("pr: #42");
    expect(terminalHtml).toContain("1 fail");

    const terminalTree = TaskGroupCard({
      group: terminalGroup,
      tasks: [],
      collapsed: false,
      busyAction: false,
      onToggleCollapse: vi.fn(),
      onSignedAction,
      renderTasks,
    });
    const terminalArchiveBtn = findButtonsByText(terminalTree, "Archive")[0]!;
    expect(terminalArchiveBtn.props.disabled).toBe(false);
    await terminalArchiveBtn.props.onClick?.();
    expect(vault.signWriteEnvelope).toHaveBeenCalledWith("m-1", ActionArchiveTaskGroup, {
      task_group_id: "tg-done-1",
    });

    // Verify Approve on draft/pending_approval group dispatches approve_task_group.
    const draftTree = TaskGroupCard({
      group: { ...activeGroup, status: "draft" },
      tasks: [groupedTask],
      collapsed: false,
      busyAction: false,
      onToggleCollapse: vi.fn(),
      onSignedAction,
      renderTasks,
    });
    await findButtonsByText(draftTree, "Approve")[0]!.props.onClick?.();
    expect(vault.signWriteEnvelope).toHaveBeenCalledWith("m-1", ActionApproveTaskGroup, {
      task_group_id: "tg-active-1",
      decision: "approve",
    });

    // Verify Resume on paused group dispatches update_task_group with status: "active".
    const pausedTree = TaskGroupCard({
      group: { ...activeGroup, status: "paused" },
      tasks: [groupedTask],
      collapsed: false,
      busyAction: false,
      onToggleCollapse: vi.fn(),
      onSignedAction,
      renderTasks,
    });
    await findButtonsByText(pausedTree, "Resume")[0]!.props.onClick?.();
    expect(vault.signWriteEnvelope).toHaveBeenCalledWith("m-1", ActionUpdateTaskGroup, {
      task_group_id: "tg-active-1",
      status: "active",
    });
  });

  it("merges target_branch and base_branch cleanly in formatTaskGroupContext", () => {
    expect(
      formatTaskGroupContext({ base_branch: "dev", target_branch: "feat/ui", pr: "#12" })
    ).toEqual({
      branchLabel: "feat/ui → dev",
      otherChips: [{ key: "pr", value: "#12" }],
    });
    expect(formatTaskGroupContext({ target_branch: "feat/only" })).toEqual({
      branchLabel: "feat/only",
      otherChips: [],
    });
    expect(formatTaskGroupContext({ base_branch: "main" })).toEqual({
      branchLabel: "main",
      otherChips: [],
    });
    expect(formatTaskGroupContext(undefined)).toEqual({
      branchLabel: null,
      otherChips: [],
    });
  });
});

describe("Waiting reason badges & TaskDetailDrawer group/waiting indicators", () => {
  it("renders waiting_reason badges cleanly for lock, deps, and group limits on ready tasks", () => {
    const lockTask = makeTask({
      id: "tsk-lock",
      status: "ready",
      task_group_id: "tg-1",
      waiting_reason: "waiting_lock:git-branch:feat/1",
    });
    const depsTask = makeTask({
      id: "tsk-deps",
      status: "ready",
      depends_on: ["tsk-a", "tsk-b"],
      depends_mode: "chain",
      waiting_reason: "waiting_dependencies",
    });
    const runningTask = makeTask({
      id: "tsk-run",
      status: "running",
      waiting_reason: "waiting_lock:git-branch:feat/1",
    });

    expect(formatWaitingReason("waiting_lock:git-branch:feat/1")).toEqual({
      label: "Waiting on lock: git-branch:feat/1",
      kind: "lock",
    });
    expect(formatWaitingReason("waiting_dependencies")).toEqual({
      label: "Waiting on deps",
      kind: "deps",
    });
    expect(formatWaitingReason("waiting_group_paused")).toEqual({
      label: "Group paused",
      kind: "group",
    });
    expect(formatWaitingReason("waiting_group_limit")).toEqual({
      label: "Group limit",
      kind: "group",
    });

    const rowHtml = renderToStaticMarkup(<TaskRow task={lockTask} onSelectTask={() => {}} />);
    expect(rowHtml).toContain('data-testid="waiting-reason-badge"');
    expect(rowHtml).toContain("Waiting on lock: git-branch:feat/1");

    const runningRowHtml = renderToStaticMarkup(
      <TaskRow task={runningTask} onSelectTask={() => {}} />
    );
    expect(runningRowHtml).not.toContain('data-testid="waiting-reason-badge"');

    // TaskDetailDrawer badge & callout
    const badgeHtml = renderToStaticMarkup(
      <TaskGroupBadge taskGroupId={lockTask.task_group_id} />
    );
    expect(badgeHtml).toContain('data-testid="task-group-badge"');
    expect(badgeHtml).toContain("tg-1");

    const lockCalloutHtml = renderToStaticMarkup(<TaskDetailWaitingCallout task={lockTask} />);
    expect(lockCalloutHtml).toContain('data-testid="task-waiting-callout"');
    expect(lockCalloutHtml).toContain("Waiting on lock: git-branch:feat/1");

    const depsCalloutHtml = renderToStaticMarkup(<TaskDetailWaitingCallout task={depsTask} />);
    expect(depsCalloutHtml).toContain("Waiting on deps");
    expect(depsCalloutHtml).toContain("deps: tsk-a, tsk-b · chain");

    const runningCalloutHtml = renderToStaticMarkup(
      <TaskDetailWaitingCallout task={runningTask} />
    );
    expect(runningCalloutHtml).toBe("");
  });
});

describe("NewTaskModal Task Group selector & payload", () => {
  it("lists only non-archived Task Groups in selected scope and attaches task_group_id to create_task payload", () => {
    const scopes: ProjectScopeSummary[] = [
      {
        scope_root: "",
        name: "Global",
        is_git_repo: false,
        bot_count: 1,
        running_tasks: 0,
        needs_you_count: 0,
      },
      {
        scope_root: "/repo/hydra",
        name: "Hydra",
        is_git_repo: true,
        bot_count: 3,
        running_tasks: 0,
        needs_you_count: 0,
      },
    ];
    const groups: TaskGroupSummary[] = [
      makeGroup({ id: "tg-proj-active", title: "Hydra Sprint", project_root: "/repo/hydra", status: "active" }),
      makeGroup({ id: "tg-proj-arch", title: "Old Archived", project_root: "/repo/hydra", status: "archived" }),
      makeGroup({ id: "tg-other", title: "Other Repo Group", project_root: "/repo/other", status: "active" }),
    ];

    expect(filterSelectableTaskGroups(groups, "/repo/hydra").map((g) => g.id)).toEqual([
      "tg-proj-active",
    ]);

    const html = renderToStaticMarkup(
      <NewTaskModal
        client={mockClient()}
        vault={mockVault()}
        machineId="m-1"
        scopes={scopes}
        taskTypes={[{ name: "dev.code", scope_root: "/repo/hydra" }]}
        taskGroups={groups}
        defaultScopeRoot="/repo/hydra"
        defaultTaskGroupId="tg-proj-active"
        onClose={() => {}}
        onCreated={() => {}}
        onRequestUnlock={() => {}}
      />
    );
    expect(html).toContain('aria-label="Task Group"');
    expect(html).toContain("Standalone (None)");
    expect(html).toContain("Hydra Sprint (active)");
    expect(html).not.toContain("Old Archived");
    expect(html).not.toContain("Other Repo Group");

    const withGroup = buildCreateTaskPayload({
      type: "dev.code",
      title: "  Add UI  ",
      scopeRoot: "/repo/hydra",
      taskGroupId: "tg-proj-active",
      fields: {},
      bodyMD: "details",
    });
    expect(withGroup.task_group_id).toBe("tg-proj-active");

    const standalone = buildCreateTaskPayload({
      type: "dev.code",
      title: "Standalone task",
      scopeRoot: "/repo/hydra",
      taskGroupId: "",
      fields: {},
      bodyMD: "",
    });
    expect("task_group_id" in standalone).toBe(false);
  });
});

function makeBot(overrides: Partial<BotSummary>): BotSummary {
  return {
    id: "dev-bot",
    scope_root: "/repo/hydra",
    project_name: "Hydra",
    name: "Dev Bot",
    description: "Implements scoped features in isolated worktrees",
    enabled: true,
    trust_status: "trusted",
    config_hash: "sha256-abc",
    accepts: ["dev.code"],
    emits: ["code.review"],
    group_id: "grp-1",
    runtime: {
      cli: "agy",
      model: "gemini-4-neon",
      effort: "high",
    },
    workspace: {
      mode: "worktree",
    },
    permissions: {
      cli_permission: "full-access",
      emit_tasks: true,
      notify_owner: true,
      approval_on_start: false,
      approval_on_complete: false,
    },
    max_concurrency: 2,
    max_retries: 2,
    max_hops: 5,
    active_runs: 1,
    ...overrides,
  };
}

describe("filterVisibleTaskScopes", () => {
  const mkScope = (overrides: Partial<ProjectScopeSummary>): ProjectScopeSummary => ({
    scope_root: "/repo/empty",
    name: "empty",
    is_git_repo: true,
    bot_count: 0,
    running_tasks: 0,
    needs_you_count: 0,
    ...overrides,
  });

  it("hides empty projects while retaining Global, projects with bots/tasks/groups, and active selection", () => {
    const scopes: ProjectScopeSummary[] = [
      mkScope({ scope_root: "", name: "Global", is_git_repo: false }),
      mkScope({ scope_root: "/repo/empty", name: "empty" }),
      mkScope({ scope_root: "/repo/with-bots", name: "with-bots", bot_count: 2 }),
      mkScope({ scope_root: "/repo/with-task", name: "with-task" }),
      mkScope({ scope_root: "/repo/with-group", name: "with-group" }),
      mkScope({ scope_root: "/repo/running-flag", name: "running-flag", running_tasks: 1 }),
      mkScope({ scope_root: "/repo/selected-empty", name: "selected-empty" }),
    ];
    const tasks = [makeTask({ id: "tsk-a", project_root: "/repo/with-task" })];
    const groups = [makeGroup({ id: "tg-a", project_root: "/repo/with-group" })];

    const visible = filterVisibleTaskScopes(scopes, tasks, groups, "/repo/selected-empty");
    expect(visible.map((s) => s.scope_root)).toEqual([
      "",
      "/repo/with-bots",
      "/repo/with-task",
      "/repo/with-group",
      "/repo/running-flag",
      "/repo/selected-empty",
    ]);
    expect(visible.some((s) => s.scope_root === "/repo/empty")).toBe(false);
  });
});

describe("TaskList (empty, flat mode, and causal-tree mode)", () => {
  it("renders empty-state onboarding prompt when task list is empty", () => {
    const html = renderToStaticMarkup(
      <TaskList tasks={[]} causalMode onSelectTask={() => {}} />
    );
    expect(html).toContain("No tasks match this filter yet.");
    expect(html).toContain("hydra task create");
  });

  it("renders compact single-line TaskRows in flat mode without verbose prefixes and forwards selection clicks", () => {
    const t1 = makeTask({
      id: "tsk-flat-1",
      title: "First task",
      status: "running",
      assigned_bot_id: "dev-bot",
      assigned_cli: "agy",
      branch_name: "hydra/dev-bot/tsk-flat-1",
    });
    const t2 = makeTask({
      id: "tsk-flat-2",
      root_id: "tsk-flat-1",
      hop_count: 1,
      type: "code.review",
      title: "Review first task",
      status: "ready",
    });

    const html = renderToStaticMarkup(
      <TaskList tasks={[t1, t2]} causalMode={false} onSelectTask={() => {}} />
    );
    expect(html).toContain("First task");
    expect(html).toContain("Review first task");
    expect(html).toContain("@dev-bot");
    expect(html).toContain("hydra/dev-bot/tsk-flat-1");
    expect(html).toContain('title="[tsk-flat-1] First task"');
    expect(html).not.toContain("Bot: dev-bot");
    expect(html).not.toContain("(agy)");
    expect(html).not.toContain("chain tsk-flat-1");

    const onSelectTask = vi.fn();
    const firstRowEl = TaskRow({ task: t1, onSelectTask });
    firstRowEl.props.onClick?.();
    expect(onSelectTask).toHaveBeenCalledWith("tsk-flat-1");
  });

  it("renders single-step chains compactly and collapses multi-step chains by default with clickable pipeline chips and expand toggle", () => {
    const rootStep = makeTask({
      id: "tsk-root",
      root_id: "tsk-root",
      hop_count: 0,
      type: "dev.code",
      title: "Decompose TasksView",
      status: "completed",
      created_at: 100,
      updated_at: 110,
    });
    const reviewStep = makeTask({
      id: "tsk-rev",
      root_id: "tsk-root",
      hop_count: 1,
      type: "code.review",
      title: "Review TasksView decomposition",
      status: "running",
      open_ask_count: 1,
      created_at: 120,
      updated_at: 200,
    });
    const soloWaiting = makeTask({
      id: "tsk-solo",
      root_id: "tsk-solo",
      hop_count: 0,
      type: "pr.merge",
      title: "Queued merge",
      status: "ready",
      waiting_reason: "waiting_lock:git-branch:dev",
      created_at: 150,
      updated_at: 150,
    });

    // Collapsed by default: multi-step chain shows head title + step chips + Needs You, hides nested step rows.
    const collapsedHtml = renderToStaticMarkup(
      <TaskList tasks={[reviewStep, soloWaiting, rootStep]} causalMode onSelectTask={() => {}} />
    );
    expect(collapsedHtml).toContain('data-testid="task-chain-tsk-root"');
    expect(collapsedHtml).toContain('aria-expanded="false"');
    expect(collapsedHtml).toContain("Decompose TasksView");
    expect(collapsedHtml).toContain("dev.code ✓");
    expect(collapsedHtml).toContain("code.review ●");
    expect(collapsedHtml).toContain("Needs You");
    expect(collapsedHtml).not.toContain('data-testid="task-chain-steps-tsk-root"');
    expect(collapsedHtml).not.toContain(">Review TasksView decomposition<");
    expect(collapsedHtml).not.toContain("chain tsk-root · 2 steps");
    expect(collapsedHtml).not.toContain("chain tsk-solo · 1 step");
    // Single-step chain renders directly as compact row with waiting pill.
    expect(collapsedHtml).toContain("Queued merge");
    expect(collapsedHtml).toContain('data-testid="waiting-reason-badge"');
    expect(collapsedHtml).toContain("Waiting on lock: git-branch:dev");
    // Chain with newer updated_at (tsk-root: 200) appears before older chain (tsk-solo: 150).
    expect(collapsedHtml.indexOf("Decompose TasksView")).toBeLessThan(
      collapsedHtml.indexOf("Queued merge")
    );

    // Expanded state reveals nested TaskRows for all steps in the chain.
    const expandedHtml = renderToStaticMarkup(
      <TaskChainRow
        rootId="tsk-root"
        items={[rootStep, reviewStep]}
        expanded
        onToggleExpand={() => {}}
        onSelectTask={() => {}}
      />
    );
    expect(expandedHtml).toContain('aria-expanded="true"');
    expect(expandedHtml).toContain('data-testid="task-chain-steps-tsk-root"');
    expect(expandedHtml).toContain(">Review TasksView decomposition<");

    // Verify TaskChainRow click handlers for step chip, head title, and expand toggle.
    const onSelectTask = vi.fn();
    const onToggleExpand = vi.fn();
    const chainTree = TaskChainRow({
      rootId: "tsk-root",
      items: [rootStep, reviewStep],
      expanded: false,
      onToggleExpand,
      onSelectTask,
    });
    const reviewChipBtns = findButtonsByText(chainTree, "code.review ●");
    expect(reviewChipBtns).toHaveLength(1);
    reviewChipBtns[0]!.props.onClick?.();
    expect(onSelectTask).toHaveBeenCalledWith("tsk-rev");

    const headBtns = findButtonsByText(chainTree, "Decompose TasksView");
    expect(headBtns).toHaveLength(1);
    headBtns[0]!.props.onClick?.();
    expect(onSelectTask).toHaveBeenCalledWith("tsk-root");

    // Toggle button has aria-expanded="false" and empty text (chevron icon only).
    const toggleBtns = findButtonsByText(chainTree, "");
    expect(toggleBtns.length).toBeGreaterThanOrEqual(1);
    toggleBtns[0]!.props.onClick?.();
    expect(onToggleExpand).toHaveBeenCalledTimes(1);
  });

  it("exposes shared status filter options and duration formatting helpers", () => {
    expect(TASK_STATUS_FILTER_OPTIONS.map((o) => o.value)).toEqual([
      "all",
      "running",
      "ready",
      "needs_you",
      "completed",
      "failed",
    ]);
    expect(formatDuration(0)).toBe("—");
    expect(formatDuration(42)).toBe("42s");
    expect(formatDuration(90)).toBe("1.5m");
  });
});

describe("BotRegistryPanels (ColdStartCard, BotCard, GlobalBotsSection, BotGroupCard)", () => {
  it("renders ColdStartCard with scope title, copy toggle, and signed init_bot_pack dispatch", async () => {
    const onCopyInitPrompt = vi.fn();
    const onSignedAction = vi.fn();

    const repoHtml = renderToStaticMarkup(
      <ColdStartCard
        targetScope="/repo/hydra"
        copiedPrompt={false}
        busyAction={false}
        onCopyInitPrompt={onCopyInitPrompt}
        onSignedAction={onSignedAction}
      />
    );
    expect(repoHtml).toContain("Initialize Workflow Bots (hydra)");
    expect(repoHtml).toContain("Copy hydra-bot-init Prompt");
    expect(repoHtml).toContain("Initialize &amp; Trust dev-pr-flow");

    const copiedHtml = renderToStaticMarkup(
      <ColdStartCard
        targetScope=""
        copiedPrompt
        busyAction={false}
        onCopyInitPrompt={onCopyInitPrompt}
        onSignedAction={onSignedAction}
      />
    );
    expect(copiedHtml).toContain("Initialize Workflow Bots (Global)");
    expect(copiedHtml).toContain("Copied Skill Prompt!");

    const tree = ColdStartCard({
      targetScope: "/repo/hydra",
      copiedPrompt: false,
      busyAction: false,
      onCopyInitPrompt,
      onSignedAction,
    });
    findButtonsByText(tree, "Copy hydra-bot-init Prompt")[0]!.props.onClick?.();
    expect(onCopyInitPrompt).toHaveBeenCalledTimes(1);

    await findButtonsByText(tree, "Initialize & Trust dev-pr-flow")[0]!.props.onClick?.();
    expect(onSignedAction).toHaveBeenCalledWith("init_bot_pack", {
      scope_root: "/repo/hydra",
      pack: "dev-pr-flow",
      auto_trust: true,
    });
  });

  it("renders BotCard collapsed by default hiding verbose metadata while keeping actions accessible, and reveals full details when expanded or errored", async () => {
    const onOpenMemory = vi.fn();
    const onSignedAction = vi.fn();

    const healthyBot = makeBot({
      id: "dev-bot",
      enabled: true,
      trust_status: "trusted",
      active_runs: 1,
      max_concurrency: 2,
      triggers: [
        {
          id: "cron-1",
          schedule: "0 9 * * 1-5",
          task_type: "dev.code",
          title: "Daily check",
          skip_if_running: true,
        },
      ],
    });

    // Default collapsed state hides verbose metadata while keeping header & controls accessible.
    const collapsedHtml = renderToStaticMarkup(
      <BotCard
        bot={healthyBot}
        showScopeBadge
        busyAction={false}
        onOpenMemory={onOpenMemory}
        onSignedAction={onSignedAction}
      />
    );
    expect(collapsedHtml).toContain('aria-expanded="false"');
    expect(collapsedHtml).toContain("Dev Bot");
    expect(collapsedHtml).toContain("Hydra");
    expect(collapsedHtml).toContain("1/2");
    expect(collapsedHtml).toContain("Memory");
    expect(collapsedHtml).toContain("Enabled");
    expect(collapsedHtml).not.toContain("agy · gemini-4-neon (high)");
    expect(collapsedHtml).not.toContain("ws: worktree");
    expect(collapsedHtml).not.toContain("in: dev.code");
    expect(collapsedHtml).not.toContain("out: code.review");
    expect(collapsedHtml).not.toContain("0 9 * * 1-5");

    // Expanded state reveals full metadata, description, and cron triggers.
    const expandedHtml = renderToStaticMarkup(
      <BotCardView
        bot={healthyBot}
        showScopeBadge
        expanded
        onToggleExpand={() => {}}
        busyAction={false}
        onOpenMemory={onOpenMemory}
        onSignedAction={onSignedAction}
      />
    );
    expect(expandedHtml).toContain('aria-expanded="true"');
    expect(expandedHtml).toContain("(dev-bot)");
    expect(expandedHtml).toContain("Implements scoped features in isolated worktrees");
    expect(expandedHtml).toContain("agy · gemini-4-neon (high)");
    expect(expandedHtml).toContain("ws: worktree");
    expect(expandedHtml).toContain("runs: 1/2");
    expect(expandedHtml).toContain("in: dev.code");
    expect(expandedHtml).toContain("out: code.review");
    expect(expandedHtml).toContain("0 9 * * 1-5");

    // Bot with validation_error auto-expands by default to surface the error.
    const erroredBot = makeBot({
      id: "broken-bot",
      validation_error: "invalid gate command",
    });
    const erroredHtml = renderToStaticMarkup(
      <BotCard
        bot={erroredBot}
        showScopeBadge={false}
        busyAction={false}
        onOpenMemory={onOpenMemory}
        onSignedAction={onSignedAction}
      />
    );
    expect(erroredHtml).toContain('aria-expanded="true"');
    expect(erroredHtml).toContain("invalid gate command");

    // Verify Memory, Enabled/Paused, and Trust/Re-Trust click actions on BotCardView.
    const onToggleExpand = vi.fn();
    const trustedTree = BotCardView({
      bot: healthyBot,
      showScopeBadge: true,
      busyAction: false,
      expanded: false,
      onToggleExpand,
      onOpenMemory,
      onSignedAction,
    });
    findButtonsByText(trustedTree, "Memory")[0]!.props.onClick?.();
    expect(onOpenMemory).toHaveBeenCalledWith({ scopeRoot: "/repo/hydra", botId: "dev-bot" });

    await findButtonsByText(trustedTree, "Enabled")[0]!.props.onClick?.();
    expect(onSignedAction).toHaveBeenCalledWith("set_bot_enabled", {
      scope_root: "/repo/hydra",
      bot_id: "dev-bot",
      enabled: false,
    });

    const onOpenTrustPreview = vi.fn();
    const onCancelTrustPreview = vi.fn();
    const modifiedBot = makeBot({
      id: "review-bot",
      trust_status: "modified",
      config_hash: "sha256-new",
      gate_commands: ["go test ./..."],
      soul_preview: "# Review Bot\nReview diffs carefully.",
    });
    const modifiedTree = BotCardView({
      bot: modifiedBot,
      showScopeBadge: false,
      busyAction: false,
      expanded: false,
      onToggleExpand,
      trustPreviewOpen: false,
      onOpenTrustPreview,
      onCancelTrustPreview,
      onOpenMemory,
      onSignedAction,
    });
    onSignedAction.mockClear();
    await findButtonsByText(modifiedTree, "Re-Trust")[0]!.props.onClick?.();
    expect(onOpenTrustPreview).toHaveBeenCalledTimes(1);
    expect(onSignedAction).not.toHaveBeenCalled();

    const previewTree = BotCardView({
      bot: modifiedBot,
      showScopeBadge: false,
      busyAction: false,
      expanded: false,
      onToggleExpand,
      trustPreviewOpen: true,
      onOpenTrustPreview,
      onCancelTrustPreview,
      onOpenMemory,
      onSignedAction,
    });
    await findButtonsByText(previewTree, "Confirm Re-Trust")[0]!.props.onClick?.();
    expect(onSignedAction).toHaveBeenCalledWith("trust_bot", {
      scope_root: "/repo/hydra",
      bot_id: "review-bot",
      config_hash: "sha256-new",
      enabled: true,
    });
    expect(onCancelTrustPreview).toHaveBeenCalledTimes(1);
  });

  it("renders GlobalBotsSection collapsed when healthy, auto-expanded on untrusted or validation errors, and respects toggle overrides", () => {
    const healthyEnabled = makeBot({ id: "dev-bot", name: "Dev Bot", enabled: true, active_runs: 1 });
    const healthyPaused = makeBot({ id: "ops-bot", name: "Ops Bot", enabled: false, active_runs: 0 });
    const untrustedBot = makeBot({ id: "new-bot", name: "New Bot", trust_status: "untrusted", active_runs: 0 });
    const erroredBot = makeBot({
      id: "err-bot",
      name: "Err Bot",
      validation_error: "bad yaml",
      active_runs: 0,
    });

    expect(summarizeBotsHealth([healthyEnabled, healthyPaused])).toEqual({
      total: 2,
      enabled: 1,
      running: 1,
      untrusted: 0,
      errored: 0,
      needsAttention: false,
    });

    // Healthy bots -> collapsed by default.
    const collapsedHtml = renderToStaticMarkup(
      <GlobalBotsSection
        bots={[healthyEnabled, healthyPaused]}
        hasAnyTasksOrGroups
        expandedOverride={null}
        onToggleExpanded={() => {}}
        copiedPrompt={false}
        busyAction={false}
        onCopyInitPrompt={() => {}}
        onOpenMemory={() => {}}
        onSignedAction={() => {}}
      />
    );
    expect(collapsedHtml).toContain('aria-expanded="false"');
    expect(collapsedHtml).toContain("(2 · 1 enabled)");
    expect(collapsedHtml).toContain("1 running");
    expect(collapsedHtml).not.toContain('data-testid="bot-card-dev-bot"');

    // Untrusted or errored bot -> highlighted badges and auto-expanded by default.
    const attentionHtml = renderToStaticMarkup(
      <GlobalBotsSection
        bots={[healthyEnabled, untrustedBot, erroredBot]}
        hasAnyTasksOrGroups
        expandedOverride={null}
        onToggleExpanded={() => {}}
        copiedPrompt={false}
        busyAction={false}
        onCopyInitPrompt={() => {}}
        onOpenMemory={() => {}}
        onSignedAction={() => {}}
      />
    );
    expect(attentionHtml).toContain('aria-expanded="true"');
    expect(attentionHtml).toContain("1 needs trust");
    expect(attentionHtml).toContain("1 error");
    expect(attentionHtml).toContain('data-testid="bot-card-new-bot"');
    expect(attentionHtml).toContain("bad yaml");

    // User explicitly closing an attention section keeps it collapsed.
    const closedOverrideHtml = renderToStaticMarkup(
      <GlobalBotsSection
        bots={[untrustedBot]}
        hasAnyTasksOrGroups
        expandedOverride={false}
        onToggleExpanded={() => {}}
        copiedPrompt={false}
        busyAction={false}
        onCopyInitPrompt={() => {}}
        onOpenMemory={() => {}}
        onSignedAction={() => {}}
      />
    );
    expect(closedOverrideHtml).toContain('aria-expanded="false"');
    expect(closedOverrideHtml).not.toContain('data-testid="bot-card-new-bot"');

    // Cold start with tasks present stays collapsed until opened; without tasks stays expanded.
    const emptyWithTasksHtml = renderToStaticMarkup(
      <GlobalBotsSection
        bots={[]}
        hasAnyTasksOrGroups
        expandedOverride={null}
        onToggleExpanded={() => {}}
        copiedPrompt={false}
        busyAction={false}
        onCopyInitPrompt={() => {}}
        onOpenMemory={() => {}}
        onSignedAction={() => {}}
      />
    );
    expect(emptyWithTasksHtml).toContain('aria-expanded="false"');
    expect(emptyWithTasksHtml).not.toContain("Initialize Workflow Bots");

    // Clicking the summary bar toggles expanded state.
    const onToggleExpanded = vi.fn();
    const tree = GlobalBotsSection({
      bots: [healthyEnabled],
      hasAnyTasksOrGroups: true,
      expandedOverride: null,
      onToggleExpanded,
      copiedPrompt: false,
      busyAction: false,
      onCopyInitPrompt: () => {},
      onOpenMemory: () => {},
      onSignedAction: () => {},
    });
    const headerBar = (tree.props as { children: React.ReactElement[] }).children[0] as React.ReactElement<{
      children: React.ReactElement[];
    }>;
    const headerBtn = headerBar.props.children[0] as React.ReactElement<{
      onClick?: () => void;
    }>;
    headerBtn.props.onClick?.();
    expect(onToggleExpanded).toHaveBeenCalledWith(true);
  });

  it("renders BotGroupCard flow graph, cyclic badge, member bots, and dispatches entry task", () => {
    const devBot = makeBot({ id: "dev-bot", name: "Dev Bot" });
    const botById = new Map<string, BotSummary>([["/repo/hydra|dev-bot", devBot]]);
    const group: BotGroupSummary = {
      id: "grp-dev",
      scope_root: "/repo/hydra",
      name: "Dev Pipeline",
      entry_types: ["dev.code"],
      bot_ids: ["dev-bot", "missing-bot"],
      has_cycle: true,
      edges: [
        { task_type: "dev.code", to_bot_id: "dev-bot" },
        { from_bot_id: "dev-bot", task_type: "pr.merge", to_bot_id: "human" },
      ],
    };

    const onDispatchEntry = vi.fn();
    const html = renderToStaticMarkup(
      <BotGroupCard
        group={group}
        botById={botById}
        busyAction={false}
        onDispatchEntry={onDispatchEntry}
        onOpenMemory={() => {}}
        onSignedAction={() => {}}
      />
    );
    expect(html).toContain("Dev Pipeline");
    expect(html).toContain("cyclic (hop-bounded)");
    expect(html).toContain("Dispatch dev.code");
    expect(html).toContain("I/O Flow Graph (accepts → emits)");
    expect(html).toContain("Entry");
    expect(html).toContain("[dev-bot]");
    expect(html).toContain("Human");
    expect(html).toContain("Dev Bot");

    const tree = BotGroupCard({
      group,
      botById,
      busyAction: false,
      onDispatchEntry,
      onOpenMemory: () => {},
      onSignedAction: () => {},
    });
    findButtonsByText(tree, "Dispatch dev.code")[0]!.props.onClick?.();
    expect(onDispatchEntry).toHaveBeenCalledWith({
      scopeRoot: "/repo/hydra",
      taskType: "dev.code",
    });
  });
});

describe("TasksView [Blocks | Workflow] switcher & localStorage persistence", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  function makeMemoryStorage(initial: Record<string, string> = {}) {
    const map = new Map<string, string>(Object.entries(initial));
    return {
      getItem: vi.fn((key: string) => map.get(key) ?? null),
      setItem: vi.fn((key: string, value: string) => {
        map.set(key, value);
      }),
      map,
    };
  }

  it("reads and persists actrls.tasks.viewMode safely with fallback to blocks", () => {
    expect(TASKS_VIEW_MODE_STORAGE_KEY).toBe("actrls.tasks.viewMode");
    expect(readStoredTasksViewMode(null)).toBe("blocks");

    const store = makeMemoryStorage();
    expect(readStoredTasksViewMode(store)).toBe("blocks");

    writeStoredTasksViewMode("workflow", store);
    expect(store.setItem).toHaveBeenCalledWith("actrls.tasks.viewMode", "workflow");
    expect(readStoredTasksViewMode(store)).toBe("workflow");

    writeStoredTasksViewMode("blocks", store);
    expect(readStoredTasksViewMode(store)).toBe("blocks");

    // Unknown stored values fall back cleanly to blocks
    const invalidStore = makeMemoryStorage({ "actrls.tasks.viewMode": "unknown" });
    expect(readStoredTasksViewMode(invalidStore)).toBe("blocks");

    // Throwing/restricted storage does not crash
    const throwingStore = {
      getItem: () => {
        throw new Error("SecurityError");
      },
      setItem: () => {
        throw new Error("QuotaExceededError");
      },
    };
    expect(readStoredTasksViewMode(throwingStore)).toBe("blocks");
    expect(() => writeStoredTasksViewMode("workflow", throwingStore)).not.toThrow();
  });

  it("renders segmented [Blocks | Graph] toggle and dispatches mode switches", () => {
    const onChange = vi.fn();

    const blocksHtml = renderToStaticMarkup(
      <TasksViewModeSwitcher value="blocks" onChange={onChange} />
    );
    expect(blocksHtml).toContain('data-testid="tasks-view-mode-switcher"');
    expect(blocksHtml).toContain('data-testid="tasks-view-mode-blocks" aria-pressed="true"');
    expect(blocksHtml).toContain('data-testid="tasks-view-mode-workflow" aria-pressed="false"');

    const workflowHtml = renderToStaticMarkup(
      <TasksViewModeSwitcher value="workflow" onChange={onChange} />
    );
    expect(workflowHtml).toContain('data-testid="tasks-view-mode-blocks" aria-pressed="false"');
    expect(workflowHtml).toContain('data-testid="tasks-view-mode-workflow" aria-pressed="true"');

    const tree = TasksViewModeSwitcher({ value: "blocks", onChange });
    findButtonsByText(tree, "Graph")[0]!.props.onClick?.();
    expect(onChange).toHaveBeenCalledWith("workflow");
    findButtonsByText(tree, "Blocks")[0]!.props.onClick?.();
    expect(onChange).toHaveBeenCalledWith("blocks");
  });

  it("switches Global view between Blocks and Workflow DAG panel with proper container overflow ergonomics", () => {
    const blocksStore = makeMemoryStorage({ [TASKS_VIEW_MODE_STORAGE_KEY]: "blocks" });
    vi.stubGlobal("localStorage", blocksStore);

    const blocksHtml = renderToStaticMarkup(
      <TasksView
        client={mockClient()}
        vault={mockVault()}
        machines={[onlineMachine]}
        selectedMachineId="m-1"
        onOpenBotSession={() => {}}
        onRequestUnlock={() => {}}
      />
    );
    expect(blocksHtml).toContain('data-testid="tasks-view-mode-switcher"');
    expect(blocksHtml).toContain('data-view-mode="blocks"');
    expect(blocksHtml).toContain("overflow-y-auto p-2.5 pb-20 sm:p-4 sm:pb-20 md:pb-4 space-y-3 sm:space-y-4");
    expect(blocksHtml).toContain("Tasks Across Projects (0)");
    expect(blocksHtml).toContain('data-testid="global-bots-section"');
    expect(blocksHtml.indexOf("Tasks Across Projects (0)")).toBeLessThan(
      blocksHtml.indexOf('data-testid="global-bots-section"')
    );
    expect(blocksHtml).not.toContain('data-testid="workflow-graph-panel"');

    const workflowStore = makeMemoryStorage({ [TASKS_VIEW_MODE_STORAGE_KEY]: "workflow" });
    vi.stubGlobal("localStorage", workflowStore);

    const workflowHtml = renderToStaticMarkup(
      <TasksView
        client={mockClient()}
        vault={mockVault()}
        machines={[onlineMachine]}
        selectedMachineId="m-1"
        onOpenBotSession={() => {}}
        onRequestUnlock={() => {}}
      />
    );
    expect(workflowHtml).toContain('data-testid="tasks-view-mode-switcher"');
    expect(workflowHtml).toContain('data-testid="tasks-view-mode-workflow" aria-pressed="true"');
    expect(workflowHtml).toContain('data-view-mode="workflow"');
    expect(workflowHtml).toContain("flex-1 min-w-0 flex flex-col min-h-0 overflow-hidden p-4 gap-3");
    expect(workflowHtml).toContain('data-testid="workflow-graph-panel"');
    expect(workflowHtml).not.toContain('data-testid="global-bots-section"');
    expect(workflowHtml).not.toContain("Tasks Across Projects");
  });

  it("switches Project Tasks sub-tab between Blocks and Workflow while hiding Causal Tree toggle and keeping Bot Groups/Worktrees untouched", () => {
    const blocksStore = makeMemoryStorage({ [TASKS_VIEW_MODE_STORAGE_KEY]: "blocks" });
    vi.stubGlobal("localStorage", blocksStore);

    const projectBlocksHtml = renderToStaticMarkup(
      <TasksView
        client={mockClient()}
        vault={mockVault()}
        machines={[onlineMachine]}
        selectedMachineId="m-1"
        defaultScope="/repo/actrls"
        defaultProjectSubTab="tasks"
        onOpenBotSession={() => {}}
        onRequestUnlock={() => {}}
      />
    );
    expect(projectBlocksHtml).toContain('data-testid="tasks-view-mode-switcher"');
    expect(projectBlocksHtml).toContain("View: Causal Tree");
    expect(projectBlocksHtml).toContain('data-view-mode="blocks"');
    expect(projectBlocksHtml).toContain("overflow-y-auto p-2.5 pb-20 sm:p-4 sm:pb-20 md:pb-4 space-y-3 sm:space-y-4");
    expect(projectBlocksHtml).not.toContain('data-testid="workflow-graph-panel"');

    const workflowStore = makeMemoryStorage({ [TASKS_VIEW_MODE_STORAGE_KEY]: "workflow" });
    vi.stubGlobal("localStorage", workflowStore);

    const projectWorkflowHtml = renderToStaticMarkup(
      <TasksView
        client={mockClient()}
        vault={mockVault()}
        machines={[onlineMachine]}
        selectedMachineId="m-1"
        defaultScope="/repo/actrls"
        defaultProjectSubTab="tasks"
        onOpenBotSession={() => {}}
        onRequestUnlock={() => {}}
      />
    );
    expect(projectWorkflowHtml).toContain('data-testid="tasks-view-mode-switcher"');
    expect(projectWorkflowHtml).toContain('data-testid="tasks-view-mode-workflow" aria-pressed="true"');
    expect(projectWorkflowHtml).toContain('data-testid="workflow-graph-panel"');
    expect(projectWorkflowHtml).toContain('data-view-mode="workflow"');
    expect(projectWorkflowHtml).toContain("flex-1 min-w-0 flex flex-col min-h-0 overflow-hidden p-4 gap-3");
    expect(projectWorkflowHtml).not.toContain("View: Causal Tree");
    expect(projectWorkflowHtml).not.toContain("View: Flat List");

    // Bot Groups and Worktrees sub-tabs remain scrollable and unaffected even when viewMode is workflow
    const groupsSubTabHtml = renderToStaticMarkup(
      <TasksView
        client={mockClient()}
        vault={mockVault()}
        machines={[onlineMachine]}
        selectedMachineId="m-1"
        defaultScope="/repo/actrls"
        defaultProjectSubTab="groups"
        onOpenBotSession={() => {}}
        onRequestUnlock={() => {}}
      />
    );
    expect(groupsSubTabHtml).toContain('data-view-mode="blocks"');
    expect(groupsSubTabHtml).toContain("overflow-y-auto p-2.5 pb-20 sm:p-4 sm:pb-20 md:pb-4 space-y-3 sm:space-y-4");
    expect(groupsSubTabHtml).not.toContain('data-testid="workflow-graph-panel"');

    const worktreesSubTabHtml = renderToStaticMarkup(
      <TasksView
        client={mockClient()}
        vault={mockVault()}
        machines={[onlineMachine]}
        selectedMachineId="m-1"
        defaultScope="/repo/actrls"
        defaultProjectSubTab="worktrees"
        onOpenBotSession={() => {}}
        onRequestUnlock={() => {}}
      />
    );
    expect(worktreesSubTabHtml).toContain('data-view-mode="blocks"');
    expect(worktreesSubTabHtml).toContain("No managed worktrees recorded for this project.");
    expect(worktreesSubTabHtml).not.toContain('data-testid="workflow-graph-panel"');
  });

  it("wires WorkflowGraphPanel callbacks and compactCollapsible NeedsYouBanner in TasksView", () => {
    expect(tasksViewSource).toContain("compactCollapsible={isWorkflowActive}");
    expect(tasksViewSource).toContain("includeProjectBadge");
    expect(tasksViewSource).toContain("onSelectTask={setDetailTaskId}");
    expect(tasksViewSource).toContain("onOpenBotSession={onOpenBotSession}");
    expect(tasksViewSource).toContain("onSignedAction={sendSigned}");
    expect(tasksViewSource).toContain("onCreateTask={() => setNewTaskDefaults({ scopeRoot: selectedScope })}");
    expect(tasksViewSource).toContain("onClearFilters={clearFilters}");
  });
});

describe("NeedsYouBanner compactCollapsible mode", () => {
  const pendingGroup = makeGroup({
    id: "tg-compact-1",
    title: "Compact Approval Group",
    status: "pending_approval",
    counts: { total: 1, staged: 1 },
  });
  const ask1: TaskAskItem = {
    id: "ask-c1",
    task_id: "tsk-c1",
    kind: "approval_complete",
    prompt: "Approve PR merge?",
    status: "open",
    created_at: 1796220001,
  };
  const ask2: TaskAskItem = {
    id: "ask-c2",
    task_id: "tsk-c2",
    kind: "bot_question",
    prompt: "Target branch name?",
    status: "open",
    created_at: 1796220002,
  };
  const allTasks = [
    makeTask({
      id: "tsk-c1",
      title: "Merge feature",
      task_group_id: pendingGroup.id,
      status: "staged",
    }),
  ];
  const taskById = new Map(allTasks.map((t) => [t.id, t]));

  it("formats group and ask breakdown labels cleanly", () => {
    expect(formatNeedsYouBreakdown(1, 2)).toBe("1 group · 2 asks");
    expect(formatNeedsYouBreakdown(2, 1)).toBe("2 groups · 1 ask");
    expect(formatNeedsYouBreakdown(1, 0)).toBe("1 group");
    expect(formatNeedsYouBreakdown(0, 3)).toBe("3 asks");
    expect(formatNeedsYouBreakdown(0, 0)).toBe("");
  });

  it("renders collapsed single-line attention bar by default when compactCollapsible is true and expands cleanly", () => {
    const collapsedHtml = renderToStaticMarkup(
      <NeedsYouBanner
        asks={[ask1, ask2]}
        pendingGroups={[pendingGroup]}
        allTasks={allTasks}
        taskById={taskById}
        busyAction={false}
        compactCollapsible
        onSelectTask={() => {}}
        onSignedAction={() => {}}
      />
    );
    expect(collapsedHtml).toContain('data-testid="needs-you-banner"');
    expect(collapsedHtml).toContain('data-compact="true"');
    expect(collapsedHtml).toContain('data-expanded="false"');
    expect(collapsedHtml).toContain("Needs You (3)");
    expect(collapsedHtml).toContain("1 group · 2 asks");
    expect(collapsedHtml).toContain('aria-expanded="false"');
    expect(collapsedHtml).toContain("Expand");
    expect(collapsedHtml).not.toContain("Compact Approval Group");
    expect(collapsedHtml).not.toContain("Approve PR merge?");

    const expandedHtml = renderToStaticMarkup(
      <NeedsYouBanner
        asks={[ask1, ask2]}
        pendingGroups={[pendingGroup]}
        allTasks={allTasks}
        taskById={taskById}
        busyAction={false}
        compactCollapsible
        defaultExpanded
        onSelectTask={() => {}}
        onSignedAction={() => {}}
      />
    );
    expect(expandedHtml).toContain('data-testid="needs-you-banner"');
    expect(expandedHtml).toContain('data-compact="true"');
    expect(expandedHtml).toContain('data-expanded="true"');
    expect(expandedHtml).toContain('aria-expanded="true"');
    expect(expandedHtml).toContain("Collapse");
    expect(expandedHtml).toContain("max-h-72 overflow-y-auto");
    expect(expandedHtml).toContain("Compact Approval Group");
    expect(expandedHtml).toContain("Approve Group");
    expect(expandedHtml).toContain("Approve PR merge?");
    expect(expandedHtml).toContain("Target branch name?");

    // Toggle callback triggers cleanly in both collapsed and expanded states
    const onToggle = vi.fn();
    const collapsedTree = CompactNeedsYouBannerView({
      asks: [ask1, ask2],
      pendingGroups: [pendingGroup],
      allTasks,
      taskById,
      busyAction: false,
      expanded: false,
      onToggleExpanded: onToggle,
      onSelectTask: vi.fn(),
      onSignedAction: vi.fn(),
    });
    findButtonsByText(collapsedTree, "Expand")[0]!.props.onClick?.();
    expect(onToggle).toHaveBeenCalledTimes(1);

    const expandedTree = CompactNeedsYouBannerView({
      asks: [ask1, ask2],
      pendingGroups: [pendingGroup],
      allTasks,
      taskById,
      busyAction: false,
      expanded: true,
      onToggleExpanded: onToggle,
      onSelectTask: vi.fn(),
      onSignedAction: vi.fn(),
    });
    findButtonsByText(expandedTree, "Collapse")[0]!.props.onClick?.();
    expect(onToggle).toHaveBeenCalledTimes(2);
  });
});

describe("Tasks & Bots mobile responsive layout regressions", () => {
  it("stacks TaskGroupCard header on mobile without title/action overlap and truncates long branch chips", () => {
    const group = makeGroup({
      id: "tg-mobile-1",
      title: "Very Long Task Group Title That Must Not Collapse On Mobile",
      status: "active",
      context: {
        base_branch: "origin/dev",
        target_branch: "fix/extremely-long-mobile-responsive-layout-branch-name",
      },
    });
    const html = renderToStaticMarkup(
      <TaskGroupCard
        group={group}
        tasks={[]}
        collapsed={false}
        busyAction={false}
        onToggleCollapse={() => {}}
        onSignedAction={() => {}}
        onAddTask={() => {}}
        renderTasks={() => null}
      />
    );
    expect(html).toContain("px-2.5 py-1.5 sm:px-3 sm:py-2 space-y-1.5 bg-surface-subtle");
    expect(html).toContain(
      "flex flex-col sm:flex-row sm:items-center sm:justify-between gap-1.5 sm:gap-2"
    );
    expect(html).toContain(
      "w-full sm:w-auto sm:flex-1 min-w-0 overflow-hidden flex items-center gap-1.5 text-left"
    );
    expect(html).toContain("min-w-0 max-w-full inline-flex items-center gap-1");
    expect(html).toContain(
      '<span class="max-w-full truncate">fix/extremely-long-mobile-responsive-layout-branch-name → origin/dev</span>'
    );
  });

  it("wraps TaskChainRow step chips inside max-w-full without shrink-0 clipping and stacks header on mobile", () => {
    const step1 = makeTask({
      id: "tsk-c-1",
      root_id: "tsk-c-1",
      type: "dev.code",
      title: "Audit mobile layout overflow across TasksView",
      status: "completed",
    });
    const step2 = makeTask({
      id: "tsk-c-2",
      root_id: "tsk-c-1",
      hop_count: 1,
      type: "code.review",
      title: "Review mobile layout fixes",
      status: "completed",
    });
    const step3 = makeTask({
      id: "tsk-c-3",
      root_id: "tsk-c-1",
      hop_count: 2,
      type: "feature.merge",
      title: "Merge into feature branch",
      status: "running",
    });

    const html = renderToStaticMarkup(
      <TaskChainRow
        rootId="tsk-c-1"
        items={[step1, step2, step3]}
        expanded={false}
        onToggleExpand={() => {}}
        onSelectTask={() => {}}
      />
    );
    expect(html).toContain(
      "flex flex-col sm:flex-row sm:items-center sm:justify-between gap-1.5 px-2.5 py-1.5"
    );
    expect(html).toContain("min-w-0 w-full sm:w-auto sm:flex-1 flex items-center gap-1.5");
    expect(html).toContain(
      "flex flex-wrap items-center justify-start sm:justify-end gap-1 min-w-0 max-w-full pl-6 sm:pl-0"
    );
    expect(html).not.toContain("justify-end gap-1 shrink-0");
    expect(html).toContain("whitespace-nowrap rounded border px-1.5 py-0.5 text-[10px] font-mono");
  });

  it("uses compact 2-row mobile / 1-row sm+ layout for TaskRow without duplicating waiting-reason-badge", () => {
    const waitingTask = makeTask({
      id: "tsk-wait-mobile",
      type: "feature.pr",
      title: "Open PR: Add Telemetry Flow and Mobile Responsive Polish",
      status: "ready",
      waiting_reason: "waiting_dependencies",
      open_ask_count: 1,
    });
    const html = renderToStaticMarkup(<TaskRow task={waitingTask} onSelectTask={() => {}} />);

    expect(html).toContain(
      "w-full flex flex-col sm:flex-row sm:items-center sm:justify-between gap-1 sm:gap-2"
    );
    expect(html).toContain("w-full sm:w-auto min-w-0 sm:flex-1 flex items-center gap-1.5 sm:gap-2");
    expect(html).toContain(
      "w-full sm:w-auto flex flex-wrap items-center justify-between sm:justify-end gap-1.5 sm:shrink-0"
    );
    const badgeMatches = html.match(/data-testid="waiting-reason-badge"/g) ?? [];
    expect(badgeMatches).toHaveLength(1);
  });

  it("stacks NeedsYouBanner pending groups and open asks cleanly on mobile", () => {
    const pendingGroup = makeGroup({
      id: "tg-mob-pending",
      title: "Mobile Approval Batch",
      status: "pending_approval",
      counts: { total: 1, staged: 1 },
    });
    const ask: TaskAskItem = {
      id: "ask-mob-1",
      task_id: "tsk-mob-1",
      kind: "approval_complete",
      prompt: "Please confirm merge to feature branch",
      status: "open",
      created_at: 1796220000,
    };
    const task = makeTask({
      id: "tsk-mob-1",
      title: "Merge mobile fixes",
      task_group_id: pendingGroup.id,
      status: "staged",
    });

    const html = renderToStaticMarkup(
      <NeedsYouBanner
        asks={[ask]}
        pendingGroups={[pendingGroup]}
        allTasks={[task]}
        taskById={new Map([[task.id, task]])}
        busyAction={false}
        onSelectTask={() => {}}
        onSignedAction={() => {}}
      />
    );

    expect(html).toContain("flex flex-col sm:flex-row sm:items-start sm:justify-between gap-2");
    expect(html).toContain(
      "flex flex-col sm:flex-row sm:items-center sm:justify-between gap-2 rounded-lg border border-warning-line bg-surface px-3 py-2"
    );
    expect(html).toContain("w-full sm:w-auto min-w-0 sm:flex-1 text-left");
    expect(html).toContain("justify-end sm:justify-start");
  });

  it("prevents BotCardView badge overflow, uses responsive Memory label with bot context, and stacks ColdStartCard on mobile", () => {
    const bot = makeBot({ id: "dev-bot", name: "Very Long Feature Developer Bot Name" });
    const html = renderToStaticMarkup(
      <BotCardView
        bot={bot}
        showScopeBadge
        expanded={false}
        onToggleExpand={() => {}}
        busyAction={false}
        onOpenMemory={() => {}}
        onSignedAction={() => {}}
      />
    );
    expect(html).toContain("min-w-0 flex-1 overflow-hidden flex items-center gap-1.5 text-left");
    expect(html).toContain('aria-label="Memory for Very Long Feature Developer Bot Name"');
    expect(html).toContain('<span class="hidden sm:inline">Memory</span>');

    const coldStartHtml = renderToStaticMarkup(
      <ColdStartCard
        targetScope="/repo/hydra"
        copiedPrompt={false}
        busyAction={false}
        onCopyInitPrompt={() => {}}
        onSignedAction={() => {}}
      />
    );
    expect(coldStartHtml).toContain(
      "flex flex-col sm:flex-row sm:items-start sm:justify-between gap-2.5 sm:gap-3"
    );
  });

  it("keeps TasksView toolbar compact on 1 row, Insights horizontally scrollable & keyboard focusable, and TaskDetailDrawer header compact on mobile", () => {
    const html = renderToStaticMarkup(
      <TasksView
        client={mockClient()}
        vault={mockVault()}
        machines={[onlineMachine]}
        selectedMachineId="m-1"
        onOpenBotSession={() => {}}
        onRequestUnlock={() => {}}
        onOpenMachineSettings={() => {}}
      />
    );

    // Compact 1-row mobile toolbar with short labels on <sm, full labels on sm+, and accessible icon-only labels
    expect(html).toContain("px-3 sm:px-4 py-2 border-b border-line-subtle bg-surface-subtle flex");
    expect(html).toContain("items-center justify-between gap-2 shrink-0");
    expect(html).toContain('aria-label="Skills"');
    expect(html).toContain('aria-label="Archive done tasks"');
    expect(html).toContain('<h1 class="text-sm font-semibold text-fg truncate">Workflow</h1>');
    expect(html).toContain(
      '<span class="hidden md:inline text-[11px] text-fg-muted truncate">Task-driven bot pipelines</span>'
    );
    expect(html).toContain('<span class="sm:hidden">Task</span>');
    expect(html).toContain('<span class="hidden sm:inline">New Task</span>');

    // Confirm-archive state allows wrapping on narrow mobile viewports to avoid clipping New Task
    expect(tasksViewSource).toContain('confirmArchive ? "flex-wrap" : ""');

    // Insights strip horizontally scrollable on mobile and keyboard accessible
    expect(tasksViewSource).toContain('role="region"');
    expect(tasksViewSource).toContain('aria-label={t("tasks.insights.regionAria")}');
    expect(tasksViewSource).toContain("tabIndex={0}");
    expect(tasksViewSource).toContain(
      "px-3 sm:px-4 py-1.5 border-b border-line-subtle bg-surface flex flex-nowrap sm:flex-wrap items-center gap-3 sm:gap-4 overflow-x-auto text-[11px] text-fg-muted shrink-0"
    );
    expect(tasksViewSource).toContain("shrink-0 whitespace-nowrap");

    // TaskDetailDrawer rendered responsive header padding & compact mobile button label
    const drawerHtml = renderToStaticMarkup(
      <TaskDetailDrawer
        client={mockClient()}
        vault={mockVault()}
        machineId="m-1"
        taskId="tsk-1"
        onClose={() => {}}
        onSelectTask={() => {}}
        onOpenBotSession={() => {}}
        onRequestUnlock={() => {}}
        onMutated={() => {}}
      />
    );
    expect(drawerHtml).toContain(
      "px-3 sm:px-4 py-2.5 sm:py-3 border-b border-line-subtle flex items-center justify-between gap-2 shrink-0 bg-surface-subtle"
    );
    expect(taskDetailDrawerSource).toContain(
      '<span className="sm:hidden">{t("tasks.detail.sessionShort")}</span>'
    );
    expect(taskDetailDrawerSource).toContain(
      '<span className="hidden sm:inline">{t("tasks.detail.openBotSession")}</span>'
    );
  });

  it("filters out cleaned worktrees (exists_on_disk: false) in Worktrees tab", () => {
    const sample: WorktreeInfo[] = [
      {
        task_id: "tsk-active",
        task_title: "Active worktree",
        task_status: "completed",
        bot_id: "dev-bot",
        project_root: "/repo/actrls",
        worktree_path: "/tmp/wt/tsk-active",
        branch_name: "hydra/dev-bot/tsk-active",
        exists_on_disk: true,
        created_at: 1700000000,
      },
      {
        task_id: "tsk-cleaned",
        task_title: "Cleaned worktree",
        task_status: "completed",
        bot_id: "dev-bot",
        project_root: "/repo/actrls",
        worktree_path: "/tmp/wt/tsk-cleaned",
        branch_name: "hydra/dev-bot/tsk-cleaned",
        exists_on_disk: false,
        created_at: 1699900000,
      },
    ];

    expect(filterActiveWorktrees(sample)).toEqual([sample[0]]);
    expect(filterActiveWorktrees([sample[1]])).toEqual([]);
    expect(tasksViewSource).toContain(
      't("tasks.subtab.worktrees", { count: activeWorktrees.length })'
    );
    expect(tasksViewSource).toContain("activeWorktrees.map((wt) =>");
    expect(tasksViewSource).not.toContain("(cleaned)");
  });
});
