import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import type { TaskAskItem, TaskSummary } from "@hydra/protocol";
import { NeedsYouBanner } from "./tasks/NeedsYouBanner.js";
import { InteractionCard } from "./InteractionCard.js";

function findElements(
  node: React.ReactNode,
  predicate: (el: React.ReactElement<Record<string, unknown>>) => boolean,
  out: React.ReactElement<Record<string, unknown>>[] = []
): React.ReactElement<Record<string, unknown>>[] {
  if (!node || typeof node !== "object") return out;
  if (Array.isArray(node)) {
    for (const child of node) findElements(child, predicate, out);
    return out;
  }
  const el = node as React.ReactElement<Record<string, unknown>>;
  if (predicate(el)) out.push(el);
  const children = el.props?.children as React.ReactNode;
  if (children) findElements(children, predicate, out);
  return out;
}

describe("NeedsYouBanner runtime_interaction bridge", () => {
  it("renders InteractionCard for runtime_interaction asks and dispatches signed resolve_task_ask", () => {
    const task: TaskSummary = {
      id: "tsk-rt-1",
      root_id: "tsk-rt-1",
      hop_count: 0,
      type: "dev.code",
      title: "Bot approval task",
      project_root: "/repo/hydra",
      project_name: "Hydra",
      status: "needs_you",
      created_by: "owner",
      created_at: 1797414000,
      updated_at: 1797414000,
    };
    const ask: TaskAskItem = {
      id: "ask-rt-1",
      task_id: task.id,
      run_id: "run-1",
      kind: "runtime_interaction",
      prompt: "Run go test",
      status: "open",
      created_at: 1797414001,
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
        created_at: 1797414001,
      },
    };
    const onSignedAction = vi.fn();
    const props = {
      asks: [ask],
      pendingGroups: [],
      allTasks: [task],
      taskById: new Map([[task.id, task]]),
      busyAction: false,
      onSelectTask: vi.fn(),
      onSignedAction,
    };

    const html = renderToStaticMarkup(<NeedsYouBanner {...props} />);
    expect(html).toContain('data-testid="runtime-interaction-banner-ask-ask-rt-1"');
    expect(html).toContain("Run go test");
    expect(html).toContain("Allow Once");
    expect(html).toContain("Reject");

    const tree = NeedsYouBanner(props);
    const cards = findElements(tree, (el) => el.type === InteractionCard);
    expect(cards).toHaveLength(1);
    const onRespond = cards[0].props.onRespond as (p: {
      interaction_id: string;
      decision?: string;
    }) => void;
    onRespond({ interaction_id: "int-perm-1", decision: "allow_once" });

    expect(onSignedAction).toHaveBeenCalledWith("resolve_task_ask", {
      ask_id: "ask-rt-1",
      decision: "allow_once",
      option_id: "allow_once",
    });
  });
});
