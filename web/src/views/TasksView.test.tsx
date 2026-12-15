import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import {
  ActionApproveTaskGroup,
  ActionArchiveTaskGroup,
  ActionCancelTaskGroup,
  ActionUpdateTaskGroup,
  EventTaskGroupUpdated,
  type ACtrlsClient,
  type MachineInfo,
  type ProjectScopeSummary,
  type TaskAskItem,
  type TaskGroupSummary,
  type TaskSummary,
  type VaultKeyManager,
} from "@actrls/protocol";
import {
  computeNeedsYouCount,
  dispatchSignedTaskAction,
  hasNonTerminalGroupTasks,
  NeedsYouBanner,
  shouldRefreshTasksOnEvent,
  TaskGroupCard,
  TaskGroupsAndStandaloneSection,
  TaskRow,
  TasksView,
} from "./TasksView.js";
import {
  canResumeTask,
  deriveBotSessionStatus,
  formatWaitingReason,
  statusBadgeClass,
  TaskDetailWaitingCallout,
  TaskGroupBadge,
} from "../components/TaskDetailDrawer.js";
import {
  buildCreateTaskPayload,
  filterSelectableTaskGroups,
  NewTaskModal,
} from "../components/NewTaskModal.js";

function mockClient(): ACtrlsClient {
  return {
    rpc: vi.fn(async () => ({ type: "rpc_response", payload: {} })),
    subscribeEvent: vi.fn(() => () => {}),
  } as unknown as ACtrlsClient;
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
    expect(html).toContain("Task Hub &amp; Bots");
    expect(html).toContain("Global");
    expect(html).toContain("Initialize Bots");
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

  it("styles ready queued tasks distinctly", () => {
    expect(statusBadgeClass("ready")).toContain("indigo");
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
    project_root: "/repo/actrls",
    project_name: "ACtrls",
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
    project_root: "/repo/actrls",
    project_name: "ACtrls",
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
    } as unknown as ACtrlsClient;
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
    } as unknown as ACtrlsClient;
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
    expect(html).toContain("base_branch: dev");
    expect(html).toContain("target_branch: feat/auth");
    expect(html).toContain("2/4 completed");
    expect(html).toContain("1 running");
    expect(html).toContain("1 needs you");
    expect(html).toContain("Refactor token verifier");
    expect(html).toContain("Pause");
    expect(html).toContain("Cancel Group");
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
    expect(collapsedHtml).toContain("2/4 completed");
    expect(collapsedHtml).not.toContain("Refactor token verifier");

    // Verify Pause, Cancel Group confirmation, and Archive guard/dispatch.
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

    // First click on Cancel Group requests confirmation instead of cancelling immediately.
    await findButtonsByText(cardTree, "Cancel Group")[0]!.props.onClick?.();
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
      counts: { total: 2, completed: 2 },
    });
    expect(hasNonTerminalGroupTasks(terminalGroup.counts)).toBe(false);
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
        scope_root: "/repo/actrls",
        name: "ACtrls",
        is_git_repo: true,
        bot_count: 3,
        running_tasks: 0,
        needs_you_count: 0,
      },
    ];
    const groups: TaskGroupSummary[] = [
      makeGroup({ id: "tg-proj-active", title: "ACtrls Sprint", project_root: "/repo/actrls", status: "active" }),
      makeGroup({ id: "tg-proj-arch", title: "Old Archived", project_root: "/repo/actrls", status: "archived" }),
      makeGroup({ id: "tg-other", title: "Other Repo Group", project_root: "/repo/other", status: "active" }),
    ];

    expect(filterSelectableTaskGroups(groups, "/repo/actrls").map((g) => g.id)).toEqual([
      "tg-proj-active",
    ]);

    const html = renderToStaticMarkup(
      <NewTaskModal
        client={mockClient()}
        vault={mockVault()}
        machineId="m-1"
        scopes={scopes}
        taskTypes={[{ name: "dev.code", scope_root: "/repo/actrls" }]}
        taskGroups={groups}
        defaultScopeRoot="/repo/actrls"
        defaultTaskGroupId="tg-proj-active"
        onClose={() => {}}
        onCreated={() => {}}
        onRequestUnlock={() => {}}
      />
    );
    expect(html).toContain('aria-label="Task Group"');
    expect(html).toContain("Standalone (None)");
    expect(html).toContain("ACtrls Sprint (active)");
    expect(html).not.toContain("Old Archived");
    expect(html).not.toContain("Other Repo Group");

    const withGroup = buildCreateTaskPayload({
      type: "dev.code",
      title: "  Add UI  ",
      scopeRoot: "/repo/actrls",
      taskGroupId: "tg-proj-active",
      fields: {},
      bodyMD: "details",
    });
    expect(withGroup.task_group_id).toBe("tg-proj-active");

    const standalone = buildCreateTaskPayload({
      type: "dev.code",
      title: "Standalone task",
      scopeRoot: "/repo/actrls",
      taskGroupId: "",
      fields: {},
      bodyMD: "",
    });
    expect("task_group_id" in standalone).toBe(false);
  });
});
