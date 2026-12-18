import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import {
  EventTaskAskOpened,
  EventTaskGroupUpdated,
  type TaskAskOpenedEvent,
  type TaskGroupSummary,
  type WireFrame,
} from "@hydra/protocol";
import { TaskApprovalToast, type TaskApprovalToastItem } from "./TaskApprovalToast.js";
import {
  classifyGlobalTaskEvent,
  enqueueTaskApprovalToast,
  extractTaskApprovalToast,
  shouldSuppressTaskApprovalToast,
} from "./tasks/tasksUtils.js";

function extractText(node: React.ReactNode): string {
  if (node === null || node === undefined || typeof node === "boolean") return "";
  if (typeof node === "string" || typeof node === "number") return String(node);
  if (Array.isArray(node)) return node.map(extractText).join("");
  if (React.isValidElement<{ children?: React.ReactNode }>(node)) {
    return extractText(node.props.children);
  }
  return "";
}

function findButtons(
  node: React.ReactNode
): Array<
  React.ReactElement<{
    onClick?: () => unknown;
    "aria-label"?: string;
    children?: React.ReactNode;
  }>
> {
  const out: Array<
    React.ReactElement<{
      onClick?: () => unknown;
      "aria-label"?: string;
      children?: React.ReactNode;
    }>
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
        "aria-label"?: string;
        children?: React.ReactNode;
      }>(n)
    ) {
      if (n.type === "button") {
        out.push(n);
      }
      walk(n.props.children);
    }
  };
  walk(node);
  return out;
}

function makeToast(overrides: Partial<TaskApprovalToastItem> = {}): TaskApprovalToastItem {
  return {
    id: "ask:ask-1",
    machineId: "m-1",
    kind: "ask",
    label: "Needs You",
    title: "Deploy release",
    detail: "Approve production rollout?",
    subtitle: "mac-mini · ACtrls",
    ...overrides,
  };
}

describe("TaskApprovalToast component", () => {
  it("renders nothing when toast list is empty", () => {
    const html = renderToStaticMarkup(
      <TaskApprovalToast toasts={[]} onViewTasks={() => {}} onDismiss={() => {}} />
    );
    expect(html).toBe("");
  });

  it("renders up to 3 stacked toasts with accessible labels and invokes View Workflow and Dismiss", () => {
    const toasts: TaskApprovalToastItem[] = [
      makeToast({ id: "ask:1", title: "First ask", machineId: "m-1" }),
      makeToast({
        id: "tg:2",
        kind: "task_group",
        label: "Approval Needed",
        title: "Release Batch",
        detail: "Task group ready for your approval",
        subtitle: "linux-box",
        machineId: "m-2",
      }),
      makeToast({ id: "ask:3", title: "Third ask", machineId: "m-1" }),
      makeToast({ id: "ask:4", title: "Fourth ask overflow", machineId: "m-1" }),
    ];

    const html = renderToStaticMarkup(
      <TaskApprovalToast toasts={toasts} onViewTasks={() => {}} onDismiss={() => {}} />
    );
    expect(html).toContain('role="region"');
    expect(html).toContain('aria-live="polite"');
    expect(html).toContain('data-testid="task-approval-toast-ask:1"');
    expect(html).toContain('data-testid="task-approval-toast-tg:2"');
    expect(html).toContain('data-testid="task-approval-toast-ask:3"');
    expect(html).not.toContain('data-testid="task-approval-toast-ask:4"');
    expect(html).toContain("Needs You");
    expect(html).toContain("Approval Needed");
    expect(html).toContain("Release Batch");
    expect(html).toContain("Task group ready for your approval");

    const onViewTasks = vi.fn();
    const onDismiss = vi.fn();
    const tree = TaskApprovalToast({
      toasts: toasts.slice(0, 2),
      onViewTasks,
      onDismiss,
    });
    const buttons = findButtons(tree);
    const viewButtons = buttons.filter((b) => extractText(b.props.children).includes("View Workflow"));
    const dismissButtons = buttons.filter(
      (b) => b.props["aria-label"] === "Dismiss notification"
    );
    expect(viewButtons).toHaveLength(2);
    expect(dismissButtons).toHaveLength(2);

    viewButtons[1]!.props.onClick?.();
    expect(onViewTasks).toHaveBeenCalledTimes(1);
    expect(onViewTasks).toHaveBeenCalledWith(toasts[1]);

    dismissButtons[0]!.props.onClick?.();
    expect(onDismiss).toHaveBeenCalledTimes(1);
    expect(onDismiss).toHaveBeenCalledWith("ask:1");
  });
});

describe("Global task WS classification, toast extraction, dedupe & suppression", () => {
  it("classifies global task events without triggering session refreshes on noise", () => {
    expect(classifyGlobalTaskEvent("task.event")).toBe("ignore");
    expect(classifyGlobalTaskEvent("bot.registry")).toBe("ignore");
    expect(classifyGlobalTaskEvent(EventTaskAskOpened)).toBe("needs_you_refresh");
    expect(classifyGlobalTaskEvent("task.updated")).toBe("needs_you_refresh");
    expect(classifyGlobalTaskEvent("task.chain_completed")).toBe("needs_you_refresh");
    expect(classifyGlobalTaskEvent(EventTaskGroupUpdated)).toBe("needs_you_refresh");
    expect(classifyGlobalTaskEvent("session.updated")).toBeNull();
    expect(classifyGlobalTaskEvent(undefined)).toBeNull();
  });

  it("extracts toast payloads for live task.ask events with primary and fallback dedupe keys", () => {
    const askFrame: WireFrame<TaskAskOpenedEvent> = {
      type: "event",
      action: EventTaskAskOpened,
      machine_id: "m-1",
      payload: {
        machine_id: "m-1",
        machine_name: "mac-mini",
        project_name: "ACtrls",
        task_title: "Review PR #42",
        ask: {
          id: "ask-42",
          task_id: "tsk-42",
          kind: "bot_question",
          prompt: "Should I merge into dev?",
          status: "open",
          created_at: 1796220000,
        },
        notify: true,
      },
    };
    expect(extractTaskApprovalToast(askFrame)).toEqual({
      id: "ask:ask-42",
      machineId: "m-1",
      kind: "ask",
      label: "Needs You",
      title: "Review PR #42",
      detail: "Should I merge into dev?",
      subtitle: "mac-mini · ACtrls",
    });

    const fallbackFrame: WireFrame<TaskAskOpenedEvent> = {
      type: "event",
      action: EventTaskAskOpened,
      machine_id: "m-2",
      payload: {
        machine_id: "m-2",
        task_title: "",
        ask: {
          id: "",
          task_id: "tsk-99",
          kind: "approval_start",
          prompt: "Approve run?",
          status: "open",
          created_at: 1796220123,
        },
      },
    };
    expect(
      extractTaskApprovalToast(fallbackFrame, (id) => (id === "m-2" ? "linux-box" : undefined))
    ).toEqual({
      id: "ask:m-2:tsk-99:1796220123",
      machineId: "m-2",
      kind: "ask",
      label: "Needs You",
      title: "Bot needs your input",
      detail: "Approve run?",
      subtitle: "linux-box",
    });
  });

  it("extracts toast for pending_approval task_group.updated ONLY when notify === true", () => {
    const baseGroup: TaskGroupSummary = {
      id: "tg-100",
      machine_id: "m-1",
      machine_name: "mac-mini",
      project_root: "/repo/actrls",
      project_name: "ACtrls",
      title: "Global Needs You Sync",
      status: "pending_approval",
      counts: { total: 2, staged: 2 },
      created_by: "local-cli",
      created_at: 1796220000,
      updated_at: 1796220010,
      notify: true,
    };

    const notifyFrame: WireFrame<TaskGroupSummary> = {
      type: "event",
      action: EventTaskGroupUpdated,
      machine_id: "m-1",
      payload: baseGroup,
    };
    expect(extractTaskApprovalToast(notifyFrame)).toEqual({
      id: "tg:tg-100",
      machineId: "m-1",
      kind: "task_group",
      label: "Approval Needed",
      title: "Global Needs You Sync",
      detail: "Task group ready for your approval",
      subtitle: "mac-mini · ACtrls",
    });

    // Global project_name is omitted from subtitle.
    const globalFrame: WireFrame<TaskGroupSummary> = {
      type: "event",
      action: EventTaskGroupUpdated,
      machine_id: "m-1",
      payload: { ...baseGroup, project_root: "", project_name: "Global" },
    };
    expect(extractTaskApprovalToast(globalFrame)?.subtitle).toBe("mac-mini");

    // Without notify: true, no toast is emitted.
    expect(
      extractTaskApprovalToast({
        ...notifyFrame,
        payload: { ...baseGroup, notify: false },
      })
    ).toBeNull();
    expect(
      extractTaskApprovalToast({
        ...notifyFrame,
        payload: { ...baseGroup, notify: undefined },
      })
    ).toBeNull();

    // Non-pending_approval statuses never trigger a toast even if notify is true.
    expect(
      extractTaskApprovalToast({
        ...notifyFrame,
        payload: { ...baseGroup, status: "active", notify: true },
      })
    ).toBeNull();
  });

  it("dedupes toasts by ID (one-time Task Group notify) and evicts oldest beyond max 3", () => {
    const seen = new Set<string>();
    const t1 = makeToast({ id: "tg:1" });
    const t2 = makeToast({ id: "ask:2" });
    const t3 = makeToast({ id: "ask:3" });
    const t4 = makeToast({ id: "ask:4" });

    const r1 = enqueueTaskApprovalToast([], seen, t1);
    expect(r1.accepted).toBe(true);
    expect(r1.next.map((t) => t.id)).toEqual(["tg:1"]);

    // Duplicate while visible is ignored.
    const dupWhileVisible = enqueueTaskApprovalToast(r1.next, seen, t1);
    expect(dupWhileVisible.accepted).toBe(false);

    // Duplicate even after dismissal from active queue is still ignored (one-time).
    const dupAfterDismiss = enqueueTaskApprovalToast([], seen, t1);
    expect(dupAfterDismiss.accepted).toBe(false);

    const r2 = enqueueTaskApprovalToast(r1.next, seen, t2);
    const r3 = enqueueTaskApprovalToast(r2.next, seen, t3);
    expect(r3.next.map((t) => t.id)).toEqual(["ask:3", "ask:2", "tg:1"]);
    expect(r3.evictedIds).toEqual([]);

    // Adding a 4th caps at 3 and reports evicted oldest ID for timer cleanup.
    const r4 = enqueueTaskApprovalToast(r3.next, seen, t4);
    expect(r4.accepted).toBe(true);
    expect(r4.next.map((t) => t.id)).toEqual(["ask:4", "ask:3", "ask:2"]);
    expect(r4.evictedIds).toEqual(["tg:1"]);
  });

  it("suppresses toasts only when already viewing Tasks on the same machine", () => {
    // Desktop: viewing Tasks on m-1 suppresses m-1, allows m-2
    expect(
      shouldSuppressTaskApprovalToast({
        eventMachineId: "m-1",
        activeMachineId: "m-1",
        isDesktop: true,
        desktopTasksVisible: true,
        mobileNavSection: "inbox",
        hasMobileActiveSession: false,
      })
    ).toBe(true);
    expect(
      shouldSuppressTaskApprovalToast({
        eventMachineId: "m-2",
        activeMachineId: "m-1",
        isDesktop: true,
        desktopTasksVisible: true,
        mobileNavSection: "inbox",
        hasMobileActiveSession: false,
      })
    ).toBe(false);
    expect(
      shouldSuppressTaskApprovalToast({
        eventMachineId: "m-1",
        activeMachineId: "m-1",
        isDesktop: true,
        desktopTasksVisible: false,
        mobileNavSection: "tasks",
        hasMobileActiveSession: false,
      })
    ).toBe(false);

    // Mobile: viewing Tasks tab on m-1 without an active chat session suppresses m-1
    expect(
      shouldSuppressTaskApprovalToast({
        eventMachineId: "m-1",
        activeMachineId: "m-1",
        isDesktop: false,
        desktopTasksVisible: false,
        mobileNavSection: "tasks",
        hasMobileActiveSession: false,
      })
    ).toBe(true);
    // Mobile: inside an active chat session does NOT suppress
    expect(
      shouldSuppressTaskApprovalToast({
        eventMachineId: "m-1",
        activeMachineId: "m-1",
        isDesktop: false,
        desktopTasksVisible: false,
        mobileNavSection: "tasks",
        hasMobileActiveSession: true,
      })
    ).toBe(false);
    // Mobile: on Inbox or Workspace does NOT suppress
    expect(
      shouldSuppressTaskApprovalToast({
        eventMachineId: "m-1",
        activeMachineId: "m-1",
        isDesktop: false,
        desktopTasksVisible: false,
        mobileNavSection: "inbox",
        hasMobileActiveSession: false,
      })
    ).toBe(false);
    // Mobile: viewing Tasks on m-1 does NOT suppress m-2
    expect(
      shouldSuppressTaskApprovalToast({
        eventMachineId: "m-2",
        activeMachineId: "m-1",
        isDesktop: false,
        desktopTasksVisible: false,
        mobileNavSection: "tasks",
        hasMobileActiveSession: false,
      })
    ).toBe(false);
  });
});
