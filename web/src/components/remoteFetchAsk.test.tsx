import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";
import type {
  HydraClient,
  TaskAskItem,
  TaskDetailResponse,
  VaultKeyManager,
} from "@hydra/protocol";
import { NeedsYouBanner } from "./tasks/NeedsYouBanner.js";
import { TaskDetailDrawer } from "./TaskDetailDrawer.js";
import { dispatchSignedTaskAction } from "./tasks/tasksUtils.js";

const hookState = vi.hoisted(() => ({
  detail: null as TaskDetailResponse | null,
}));

vi.mock("react", async (importOriginal) => {
  const actual = await importOriginal<typeof import("react")>();
  const useState = ((init: unknown) => {
    if (init === null) {
      return [hookState.detail, () => {}];
    }
    return [typeof init === "function" ? (init as () => unknown)() : init, () => {}];
  }) as unknown as typeof actual.useState;
  const useRef = ((init: unknown) => ({ current: init })) as unknown as typeof actual.useRef;
  const useEffect = () => {};
  return {
    ...actual,
    default: { ...actual, useState, useRef, useEffect },
    useState,
    useRef,
    useEffect,
  };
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

function findButton(node: React.ReactNode, label: string): React.ReactElement<{ onClick?: () => unknown }> {
  let found: React.ReactElement<{ onClick?: () => unknown }> | undefined;
  const walk = (n: React.ReactNode) => {
    if (n === null || n === undefined || typeof n === "boolean" || found) return;
    if (Array.isArray(n)) {
      for (const child of n) walk(child);
      return;
    }
    if (React.isValidElement<{ children?: React.ReactNode; onClick?: () => unknown }>(n)) {
      if (n.type === "button" && extractText(n.props.children).trim() === label) {
        found = n;
        return;
      }
      walk(n.props.children);
    }
  };
  walk(node);
  if (!found) throw new Error(`button ${label} not found`);
  return found;
}

const remoteFetchAsk: TaskAskItem = {
  id: "ask-remote-1",
  task_id: "tsk-remote-1",
  kind: "bot_question",
  prompt: "Remote fetch failed for origin ref \"dev\". Retry, use local branch once, or cancel.",
  options: ["Retry Remote", "Use Local Branch", "Cancel"],
  context: { reason: "remote_fetch_failed", remote: "origin", ref: "dev", attempt: 1 },
  status: "open",
  created_at: 1797414000,
};

const taskSummary = {
  id: "tsk-remote-1",
  root_id: "tsk-remote-1",
  hop_count: 0,
  type: "dev.code",
  title: "Remote-first worktrees",
  project_root: "/repo/actrls",
  project_name: "ACtrls",
  status: "needs_you" as const,
  body_md: "",
  created_by: "owner",
  created_at: 1797414000,
  updated_at: 1797414000,
};

describe("remote_fetch_failed Needs You ask actions", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    hookState.detail = null;
  });

  it("NeedsYouBanner renders Retry Remote, Use Local Branch, and Cancel and signs resolve_task_ask decisions", async () => {
    const signedEnv = { action: "resolve_task_ask", sig: "abc" };
    const client = {
      rpc: vi.fn(async () => ({ type: "rpc_response", payload: {} })),
    } as unknown as HydraClient;
    const vault = {
      isUnlocked: vi.fn(() => true),
      signWriteEnvelope: vi.fn(async () => signedEnv),
    } as unknown as VaultKeyManager;
    const onSignedAction = vi.fn((action: string, payload: unknown) =>
      dispatchSignedTaskAction({
        client,
        vault,
        machineId: "m-1",
        action,
        payload,
        onRequestUnlock: vi.fn(),
      }).then(() => {})
    );

    const props = {
      asks: [remoteFetchAsk],
      pendingGroups: [],
      allTasks: [taskSummary],
      taskById: new Map([[taskSummary.id, taskSummary]]),
      busyAction: false,
      onSelectTask: vi.fn(),
      onSignedAction,
    };

    const html = renderToStaticMarkup(<NeedsYouBanner {...props} />);
    expect(html).toContain("Retry Remote");
    expect(html).toContain("Use Local Branch");
    expect(html).toContain("Cancel");
    expect(html).not.toContain(">Approve</button>");
    expect(html).not.toContain(">Reject</button>");

    const tree = NeedsYouBanner(props);
    await findButton(tree, "Retry Remote").props.onClick?.();
    await findButton(tree, "Use Local Branch").props.onClick?.();
    await findButton(tree, "Cancel").props.onClick?.();

    expect(onSignedAction).toHaveBeenNthCalledWith(1, "resolve_task_ask", {
      ask_id: "ask-remote-1",
      decision: "retry",
    });
    expect(onSignedAction).toHaveBeenNthCalledWith(2, "resolve_task_ask", {
      ask_id: "ask-remote-1",
      decision: "approve",
    });
    expect(onSignedAction).toHaveBeenNthCalledWith(3, "resolve_task_ask", {
      ask_id: "ask-remote-1",
      decision: "cancel",
    });
    expect(vault.signWriteEnvelope).toHaveBeenNthCalledWith(
      1,
      "m-1",
      "resolve_task_ask",
      { ask_id: "ask-remote-1", decision: "retry" }
    );
    expect(client.rpc).toHaveBeenCalledWith("m-1", "resolve_task_ask", signedEnv);
  });

  it("TaskDetailDrawer renders remote fetch actions and signs resolve_task_ask payloads", async () => {
    hookState.detail = {
      task: taskSummary,
      runs: [],
      events: [],
      asks: [remoteFetchAsk],
    } as unknown as TaskDetailResponse;

    const client = {
      rpc: vi.fn(async (_machineId: string, action: string) => ({
        type: "rpc_response",
        payload: action === "get_task_detail" ? hookState.detail : {},
      })),
    } as unknown as HydraClient;
    const vault = {
      isUnlocked: vi.fn(() => true),
      signWriteEnvelope: vi.fn(async () => ({ signed: true })),
    } as unknown as VaultKeyManager;
    const onMutated = vi.fn();

    const tree = TaskDetailDrawer({
      client,
      vault,
      machineId: "m-1",
      taskId: taskSummary.id,
      onClose: vi.fn(),
      onSelectTask: vi.fn(),
      onOpenBotSession: vi.fn(),
      onRequestUnlock: vi.fn(),
      onMutated,
    });

    await findButton(tree, "Retry Remote").props.onClick?.();
    await findButton(tree, "Use Local Branch").props.onClick?.();
    await findButton(tree, "Cancel").props.onClick?.();

    expect(vault.signWriteEnvelope).toHaveBeenNthCalledWith(
      1,
      "m-1",
      "resolve_task_ask",
      { ask_id: "ask-remote-1", decision: "retry", note: "" }
    );
    expect(vault.signWriteEnvelope).toHaveBeenNthCalledWith(
      2,
      "m-1",
      "resolve_task_ask",
      { ask_id: "ask-remote-1", decision: "approve", note: "" }
    );
    expect(vault.signWriteEnvelope).toHaveBeenNthCalledWith(
      3,
      "m-1",
      "resolve_task_ask",
      { ask_id: "ask-remote-1", decision: "cancel", note: "" }
    );
    await vi.waitFor(() => {
      expect(onMutated).toHaveBeenCalledTimes(3);
    });
  });
});
