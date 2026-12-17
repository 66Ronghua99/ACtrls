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
  buildRuntimeInteractionResolvePayload,
  classifyGateEvent,
  extractPermissionDecision,
  permissionVerdictTone,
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

  it("maps permission.decision verdicts to tones including Go wire verdicts", () => {
    expect(permissionVerdictTone("auto_approved")).toBe("allow");
    expect(permissionVerdictTone("auto-approved")).toBe("allow");
    expect(permissionVerdictTone("allow")).toBe("allow");
    expect(permissionVerdictTone("allowed")).toBe("allow");
    expect(permissionVerdictTone("approve")).toBe("allow");
    expect(permissionVerdictTone("approved")).toBe("allow");

    expect(permissionVerdictTone("escalated")).toBe("other");
    expect(permissionVerdictTone("pending")).toBe("other");

    expect(permissionVerdictTone("cancelled")).toBe("deny");
    expect(permissionVerdictTone("cancel")).toBe("deny");
    expect(permissionVerdictTone("deny")).toBe("deny");
    expect(permissionVerdictTone("denied")).toBe("deny");
    expect(permissionVerdictTone("reject")).toBe("deny");
    expect(permissionVerdictTone("rejected")).toBe("deny");
  });

  it("renders permission.decision timeline events for auto_approved, escalated, and cancelled verdicts with matching badge tones", () => {
    const autoApprovedEv: TaskEventItem = {
      id: 10,
      task_id: "tsk-1",
      seq: 10,
      kind: "permission.decision",
      summary: "Permission auto_approved: write_file src/index.ts (workspace-write policy)",
      detail: {
        tool_title: "write_file src/index.ts",
        tool_kind: "edit",
        verdict: "auto_approved",
        option_id: "allow-once",
        reason: "workspace-write policy",
      },
      created_at: 1797414010,
    };
    const escalatedEv: TaskEventItem = {
      id: 11,
      task_id: "tsk-1",
      seq: 11,
      kind: "permission.decision",
      summary: "Permission escalated: curl https://example.com (requires owner approval)",
      detail: {
        tool_title: "curl https://example.com",
        tool_kind: "execute",
        verdict: "escalated",
        option_id: "ask-owner",
        reason: "requires owner approval",
      },
      created_at: 1797414011,
    };
    const cancelledEv: TaskEventItem = {
      id: 12,
      task_id: "tsk-1",
      seq: 12,
      kind: "permission.decision",
      summary: "Permission cancelled: rm -rf / (outside workspace)",
      detail: {
        tool_title: "rm -rf /",
        tool_kind: "execute",
        verdict: "cancelled",
        option_id: "reject-once",
        reason: "outside workspace",
      },
      created_at: 1797414012,
    };

    expect(extractPermissionDecision(autoApprovedEv)).toEqual({
      toolTitle: "write_file src/index.ts",
      toolKind: "edit",
      verdict: "auto_approved",
      optionId: "allow-once",
      reason: "workspace-write policy",
    });

    hookState.detail = makeDetail([autoApprovedEv, escalatedEv, cancelledEv]);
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

    const extractDecisionBlock = (id: number): string => {
      const marker = `data-testid="permission-decision-${id}"`;
      const start = html.indexOf(marker);
      expect(start).toBeGreaterThan(-1);
      const end = html.indexOf("</div>", start);
      expect(end).toBeGreaterThan(start);
      return html.slice(start, end);
    };

    const autoApprovedBlock = extractDecisionBlock(10);
    expect(autoApprovedBlock).toContain("border-success-line bg-success-subtle text-success");
    expect(autoApprovedBlock).toContain(">auto_approved<");
    expect(autoApprovedBlock).toContain("write_file src/index.ts");
    expect(autoApprovedBlock).toContain("edit");
    expect(autoApprovedBlock).toContain("option: allow-once");
    expect(autoApprovedBlock).toContain("workspace-write policy");

    const escalatedBlock = extractDecisionBlock(11);
    expect(escalatedBlock).toContain("border-warning-line bg-warning-subtle text-warning");
    expect(escalatedBlock).toContain(">escalated<");
    expect(escalatedBlock).toContain("curl https://example.com");
    expect(escalatedBlock).toContain("execute");
    expect(escalatedBlock).toContain("option: ask-owner");
    expect(escalatedBlock).toContain("requires owner approval");

    const cancelledBlock = extractDecisionBlock(12);
    expect(cancelledBlock).toContain("border-danger-line bg-danger-subtle text-danger");
    expect(cancelledBlock).toContain(">cancelled<");
    expect(cancelledBlock).toContain("rm -rf /");
    expect(cancelledBlock).toContain("execute");
    expect(cancelledBlock).toContain("option: reject-once");
    expect(cancelledBlock).toContain("outside workspace");
  });

  it("renders InteractionCard for runtime_interaction asks and builds structured resolve_task_ask payloads", () => {
    expect(
      buildRuntimeInteractionResolvePayload("ask-1", "approval", {
        interaction_id: "int-1",
        decision: "allow_once",
      })
    ).toEqual({
      ask_id: "ask-1",
      decision: "allow_once",
      option_id: "allow_once",
    });

    expect(
      buildRuntimeInteractionResolvePayload("ask-2", "question", {
        interaction_id: "int-2",
        answers: { env: ["staging"] },
        custom_texts: { notes: "ship it" },
      })
    ).toEqual({
      ask_id: "ask-2",
      decision: "submit_answers",
      answers: { env: ["staging"] },
      custom_texts: { notes: "ship it" },
    });

    expect(
      buildRuntimeInteractionResolvePayload("ask-3", "question", {
        interaction_id: "int-3",
        decision: "cancel",
      })
    ).toEqual({
      ask_id: "ask-3",
      decision: "cancel",
    });

    const detail = makeDetail([]);
    detail.task.status = "needs_you";
    detail.asks = [
      {
        id: "ask-rt-1",
        task_id: "tsk-1",
        run_id: "run-1",
        kind: "runtime_interaction",
        prompt: "Run shell command",
        status: "open",
        created_at: 1797414005,
        interaction: {
          interaction_id: "int-perm-1",
          machine_id: "m-1",
          agent_type: "agy",
          session_id: "sess-1",
          kind: "approval",
          title: "Run go test",
          summary: "go test ./...",
          options: [
            { id: "allow_once", label: "Allow Once", scope: "once", style: "primary" },
            { id: "reject_once", label: "Reject", scope: "reject", style: "danger" },
          ],
          created_at: 1797414005,
        },
      },
    ];
    hookState.detail = detail;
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
    expect(html).toContain('data-testid="runtime-interaction-ask-ask-rt-1"');
    expect(html).toContain("Run go test");
    expect(html).toContain("go test ./...");
    expect(html).toContain("Allow Once");
    expect(html).toContain("Reject");
  });
});
