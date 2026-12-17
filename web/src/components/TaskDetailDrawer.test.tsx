import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";
import type {
  HydraClient,
  TaskDetailResponse,
  TaskEventItem,
  VaultKeyManager,
} from "@hydra/protocol";
import {
  TaskDetailDrawer,
  classifyGateEvent,
  extractPermissionDecision,
} from "./TaskDetailDrawer.js";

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

function makeDetail(events: TaskEventItem[]): TaskDetailResponse {
  return {
    machine_id: "m-1",
    task: {
      id: "tsk-1",
      root_id: "tsk-1",
      hop_count: 0,
      type: "dev.code",
      title: "Permission observability test",
      project_root: "/repo/hydra",
      project_name: "Hydra",
      status: "completed",
      created_by: "owner",
      created_at: 1797414000,
      updated_at: 1797414000,
    },
    body_md: "",
    runs: [],
    events,
    asks: [],
  };
}

describe("TaskDetailDrawer structured gate & permission.decision rendering", () => {
  afterEach(() => {
    hookState.detail = null;
  });

  it("classifies gate events strictly from structured detail.passed and detail.skipped (ignoring summary text)", () => {
    const passedWithoutKeyword: TaskEventItem = {
      id: 1,
      task_id: "tsk-1",
      seq: 1,
      kind: "gate",
      summary: 'Gate "unit-tests" ok (exit=0)',
      detail: { passed: true, exit_code: 0 },
      created_at: 1797414001,
    };
    const failedWithKeyword: TaskEventItem = {
      id: 2,
      task_id: "tsk-1",
      seq: 2,
      kind: "gate",
      summary: 'Gate "passed-check" failed (exit=1)',
      detail: { passed: false, exit_code: 1 },
      created_at: 1797414002,
    };
    const skippedGate: TaskEventItem = {
      id: 3,
      task_id: "tsk-1",
      seq: 3,
      kind: "gate",
      summary: 'Gate "readonly-clean-tree" skipped (non-git)',
      detail: { passed: true, skipped: true },
      created_at: 1797414003,
    };

    expect(classifyGateEvent(passedWithoutKeyword)).toBe("passed");
    expect(classifyGateEvent(failedWithKeyword)).toBe("failed");
    expect(classifyGateEvent(skippedGate)).toBe("skipped");

    hookState.detail = makeDetail([passedWithoutKeyword, failedWithKeyword, skippedGate]);
    const html = renderToStaticMarkup(
      <TaskDetailDrawer
        client={{} as HydraClient}
        vault={{} as VaultKeyManager}
        machineId="m-1"
        taskId="tsk-1"
        onClose={vi.fn()}
        onSelectTask={vi.fn()}
        onOpenBotSession={vi.fn()}
        onRequestUnlock={vi.fn()}
        onMutated={vi.fn()}
      />
    );

    expect(html).toContain('data-gate-status="passed"');
    expect(html).toContain("border-success-line bg-success-subtle text-success");
    expect(html).toContain('data-gate-status="failed"');
    expect(html).toContain("border-danger-line bg-danger-subtle text-danger");
    expect(html).toContain('data-gate-status="skipped"');
    expect(html).toContain("border-info-line bg-info-subtle text-info");
  });

  it("renders permission.decision timeline events with tool_title, tool_kind, verdict, option_id, and reason", () => {
    const allowEv: TaskEventItem = {
      id: 10,
      task_id: "tsk-1",
      seq: 10,
      kind: "permission.decision",
      summary: "Permission allow: write_file (workspace-write policy)",
      detail: {
        tool_title: "write_file src/index.ts",
        tool_kind: "edit",
        verdict: "allow",
        option_id: "allow-once",
        reason: "workspace-write policy",
      },
      created_at: 1797414010,
    };
    const denyEv: TaskEventItem = {
      id: 11,
      task_id: "tsk-1",
      seq: 11,
      kind: "permission.decision",
      summary: "Permission deny: rm -rf / (outside workspace)",
      detail: {
        tool_title: "rm -rf /",
        tool_kind: "execute",
        verdict: "deny",
        option_id: "reject-once",
        reason: "outside workspace",
      },
      created_at: 1797414011,
    };

    expect(extractPermissionDecision(allowEv)).toEqual({
      toolTitle: "write_file src/index.ts",
      toolKind: "edit",
      verdict: "allow",
      optionId: "allow-once",
      reason: "workspace-write policy",
    });

    hookState.detail = makeDetail([allowEv, denyEv]);
    const html = renderToStaticMarkup(
      <TaskDetailDrawer
        client={{} as HydraClient}
        vault={{} as VaultKeyManager}
        machineId="m-1"
        taskId="tsk-1"
        onClose={vi.fn()}
        onSelectTask={vi.fn()}
        onOpenBotSession={vi.fn()}
        onRequestUnlock={vi.fn()}
        onMutated={vi.fn()}
      />
    );

    expect(html).toContain('data-testid="permission-decision-10"');
    expect(html).toContain("write_file src/index.ts");
    expect(html).toContain("edit");
    expect(html).toContain("option: allow-once");
    expect(html).toContain("workspace-write policy");

    expect(html).toContain('data-testid="permission-decision-11"');
    expect(html).toContain("rm -rf /");
    expect(html).toContain("execute");
    expect(html).toContain("option: reject-once");
    expect(html).toContain("outside workspace");
  });
});
