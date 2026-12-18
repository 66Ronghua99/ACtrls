import { describe, expect, it } from "vitest";
import type { TaskGroupSummary, TaskSummary } from "@hydra/protocol";
import {
  buildWorkflowGraph,
  COL_GAP,
  computeEdgePath,
  computeFitViewport,
  computeInitialViewport,
  computeLineageSet,
  GROUP_GAP,
  GROUP_HEADER_H,
  GROUP_PAD_X,
  GROUP_PAD_Y,
  hasNodeAlertStrip,
  layoutWorkflowGraph,
  MAX_WORKFLOW_SCALE,
  MIN_WORKFLOW_SCALE,
  NODE_HEIGHT_BASE,
  NODE_HEIGHT_WITH_ALERT,
  NODE_WIDTH,
  ROW_GAP,
  STANDALONE_FRAME_ID,
  STANDALONE_FRAME_TITLE,
} from "./workflowLayout.js";

function makeTask(overrides: Partial<TaskSummary> & { id: string }): TaskSummary {
  return {
    root_id: overrides.root_id ?? overrides.id,
    hop_count: 0,
    type: "dev.code",
    title: `Task ${overrides.id}`,
    project_root: "/repo/actrls",
    project_name: "ACtrls",
    status: "completed",
    created_by: "owner",
    created_at: 1000,
    updated_at: 1000,
    ...overrides,
  };
}

function makeGroup(
  overrides: Partial<TaskGroupSummary> & { id: string }
): TaskGroupSummary {
  return {
    project_root: "/repo/actrls",
    project_name: "ACtrls",
    title: `Group ${overrides.id}`,
    status: "active",
    counts: { total: 1 },
    created_by: "owner",
    created_at: 1000,
    updated_at: 1000,
    ...overrides,
  };
}

describe("hasNodeAlertStrip", () => {
  it("returns true for waiting ready tasks, open asks, needs_you, or hidden deps", () => {
    expect(hasNodeAlertStrip(makeTask({ id: "t1", status: "completed" }), [])).toBe(false);
    expect(
      hasNodeAlertStrip(
        makeTask({ id: "t2", status: "ready", waiting_reason: "waiting_dependencies" }),
        []
      )
    ).toBe(true);
    expect(
      hasNodeAlertStrip(
        makeTask({ id: "t3", status: "ready", waiting_reason: "   " }),
        []
      )
    ).toBe(false);
    expect(
      hasNodeAlertStrip(
        makeTask({ id: "t4", status: "completed", waiting_reason: "waiting_dependencies" }),
        []
      )
    ).toBe(false);
    expect(
      hasNodeAlertStrip(makeTask({ id: "t5", status: "running", open_ask_count: 1 }), [])
    ).toBe(true);
    expect(
      hasNodeAlertStrip(makeTask({ id: "t6", status: "needs_you" }), [])
    ).toBe(true);
    expect(
      hasNodeAlertStrip(makeTask({ id: "t7", status: "completed" }), ["tsk-missing"])
    ).toBe(true);
  });
});

describe("layoutWorkflowGraph — linear causal chain", () => {
  it("aligns a linear causal chain horizontally with monotonically increasing X", () => {
    const group = makeGroup({ id: "tg-1", title: "Feature A" });
    const t1 = makeTask({
      id: "t1",
      root_id: "t1",
      hop_count: 0,
      type: "dev.code",
      status: "completed",
      task_group_id: "tg-1",
      created_at: 100,
    });
    const t2 = makeTask({
      id: "t2",
      root_id: "t1",
      parent_id: "t1",
      hop_count: 1,
      type: "code.review",
      status: "completed",
      task_group_id: "tg-1",
      created_at: 200,
    });
    const t3 = makeTask({
      id: "t3",
      root_id: "t1",
      parent_id: "t2",
      hop_count: 2,
      type: "branch.merge",
      status: "running",
      task_group_id: "tg-1",
      created_at: 300,
    });

    const layout = layoutWorkflowGraph([t1, t2, t3], [group]);
    expect(layout.frames).toHaveLength(1);
    expect(layout.edges).toHaveLength(2);
    expect(layout.edges.every((e) => e.kind === "causal")).toBe(true);

    const n1 = layout.nodeById.get("t1")!;
    const n2 = layout.nodeById.get("t2")!;
    const n3 = layout.nodeById.get("t3")!;

    expect([n1.layer, n2.layer, n3.layer]).toEqual([0, 1, 2]);
    expect(n2.x - n1.x).toBe(NODE_WIDTH + COL_GAP);
    expect(n3.x - n2.x).toBe(NODE_WIDTH + COL_GAP);
    expect(n1.y).toBe(n2.y);
    expect(n2.y).toBe(n3.y);
    expect(n1.height).toBe(NODE_HEIGHT_BASE);

    // Port & active flags
    expect(n1.hasInEdges).toBe(false);
    expect(n1.hasOutEdges).toBe(true);
    expect(n1.hasActiveOut).toBe(false);

    expect(n2.hasInEdges).toBe(true);
    expect(n2.hasOutEdges).toBe(true);
    expect(n2.hasActiveIn).toBe(false);
    expect(n2.hasActiveOut).toBe(true);

    expect(n3.hasInEdges).toBe(true);
    expect(n3.hasOutEdges).toBe(false);
    expect(n3.hasActiveIn).toBe(true);
    expect(n3.hasActiveOut).toBe(false);

    const e23 = layout.edges.find((e) => e.from === "t2" && e.to === "t3")!;
    expect(e23.active).toBe(true);
    expect(e23.path).toMatch(/^M .+ C .+$/);
  });
});

describe("depends_mode: 'chain' frontier leaves and fan-in", () => {
  it("resolves single-node initial chain and transitions satisfied state", () => {
    const dev = makeTask({ id: "dev-1", status: "running", task_group_id: "tg-1" });
    const merge = makeTask({
      id: "feat-merge",
      type: "feature.merge",
      status: "ready",
      waiting_reason: "waiting_dependencies",
      depends_on: ["dev-1"],
      depends_mode: "chain",
      task_group_id: "tg-1",
    });

    const runningGraph = buildWorkflowGraph([dev, merge], [makeGroup({ id: "tg-1" })]);
    expect(runningGraph.edges).toHaveLength(1);
    expect(runningGraph.edges[0]).toMatchObject({
      from: "dev-1",
      to: "feat-merge",
      kind: "dep_chain",
      rootDepId: "dev-1",
      satisfied: false,
      active: false,
    });
    expect(runningGraph.nodeById.get("feat-merge")!.height).toBe(NODE_HEIGHT_WITH_ALERT);

    // Once dev-1 completes with no children, chain dependency becomes satisfied
    const doneGraph = buildWorkflowGraph(
      [
        { ...dev, status: "completed" },
        { ...merge, status: "running", waiting_reason: undefined },
      ],
      [makeGroup({ id: "tg-1" })]
    );
    expect(doneGraph.edges[0]).toMatchObject({
      from: "dev-1",
      to: "feat-merge",
      kind: "dep_chain",
      satisfied: true,
      active: true,
    });
  });

  it("advances frontier leaf as code.review and branch.merge children spawn and centers fan-in", () => {
    const group = makeGroup({ id: "tg-feat", title: "Workflow Graph" });
    // Chain 1: dev-1 -> rev-1 -> merge-1 (all completed)
    const dev1 = makeTask({
      id: "dev-1",
      root_id: "dev-1",
      type: "dev.code",
      status: "completed",
      task_group_id: "tg-feat",
      created_at: 100,
    });
    const rev1 = makeTask({
      id: "rev-1",
      root_id: "dev-1",
      parent_id: "dev-1",
      hop_count: 1,
      type: "code.review",
      status: "completed",
      task_group_id: "tg-feat",
      created_at: 110,
    });
    const merge1 = makeTask({
      id: "merge-1",
      root_id: "dev-1",
      parent_id: "rev-1",
      hop_count: 2,
      type: "branch.merge",
      status: "completed",
      task_group_id: "tg-feat",
      created_at: 120,
    });

    // Chain 2: dev-2 -> rev-2 (running)
    const dev2 = makeTask({
      id: "dev-2",
      root_id: "dev-2",
      type: "dev.code",
      status: "completed",
      task_group_id: "tg-feat",
      created_at: 200,
    });
    const rev2 = makeTask({
      id: "rev-2",
      root_id: "dev-2",
      parent_id: "dev-2",
      hop_count: 1,
      type: "code.review",
      status: "running",
      task_group_id: "tg-feat",
      created_at: 210,
    });

    // Fan-in target
    const release = makeTask({
      id: "release",
      type: "feature.merge",
      status: "ready",
      waiting_reason: "waiting_dependencies",
      depends_on: ["dev-1", "dev-2"],
      depends_mode: "chain",
      task_group_id: "tg-feat",
      created_at: 300,
    });

    const layout = layoutWorkflowGraph(
      [dev1, rev1, merge1, dev2, rev2, release],
      [group]
    );

    const depEdges = layout.edges.filter((e) => e.kind === "dep_chain");
    expect(depEdges).toHaveLength(2);

    const eFromChain1 = depEdges.find((e) => e.rootDepId === "dev-1")!;
    const eFromChain2 = depEdges.find((e) => e.rootDepId === "dev-2")!;
    expect(eFromChain1).toMatchObject({
      from: "merge-1",
      to: "release",
      satisfied: true,
    });
    expect(eFromChain2).toMatchObject({
      from: "rev-2",
      to: "release",
      satisfied: false,
    });

    // Fan-in node layer = max(2, 1) + 1 = 3, vertically centered between merge-1 and rev-2
    const nMerge1 = layout.nodeById.get("merge-1")!;
    const nRev2 = layout.nodeById.get("rev-2")!;
    const nRelease = layout.nodeById.get("release")!;
    expect(nRelease.layer).toBe(3);

    const cyMerge1 = nMerge1.y + nMerge1.height / 2;
    const cyRev2 = nRev2.y + nRev2.height / 2;
    const cyRelease = nRelease.y + nRelease.height / 2;
    expect(cyRelease).toBeCloseTo((cyMerge1 + cyRev2) / 2, 1);
  });

  it("ignores superseded cancelled sibling while blocking on solo cancelled descendant", () => {
    // Superseded retry sibling: dev -> [rev-old (cancelled), rev-new (completed)]
    const devA = makeTask({ id: "dev-a", status: "completed" });
    const revOld = makeTask({
      id: "rev-old",
      root_id: "dev-a",
      parent_id: "dev-a",
      type: "code.review",
      status: "cancelled",
      created_at: 100,
    });
    const revNew = makeTask({
      id: "rev-new",
      root_id: "dev-a",
      parent_id: "dev-a",
      type: "code.review",
      status: "completed",
      created_at: 200,
    });
    const targetA = makeTask({
      id: "target-a",
      status: "ready",
      depends_on: ["dev-a"],
      depends_mode: "chain",
    });

    const gA = buildWorkflowGraph([devA, revOld, revNew, targetA], []);
    const depA = gA.edges.filter((e) => e.kind === "dep_chain");
    expect(depA).toHaveLength(1);
    expect(depA[0]).toMatchObject({
      from: "rev-new",
      to: "target-a",
      satisfied: true,
    });

    // Solo cancelled descendant without non-cancelled sibling: blocks satisfaction
    const devB = makeTask({ id: "dev-b", status: "completed" });
    const revCancelled = makeTask({
      id: "rev-c",
      root_id: "dev-b",
      parent_id: "dev-b",
      type: "code.review",
      status: "cancelled",
    });
    const targetB = makeTask({
      id: "target-b",
      status: "ready",
      depends_on: ["dev-b"],
      depends_mode: "chain",
    });

    const gB = buildWorkflowGraph([devB, revCancelled, targetB], []);
    const depB = gB.edges.filter((e) => e.kind === "dep_chain");
    expect(depB).toHaveLength(1);
    expect(depB[0]).toMatchObject({
      from: "rev-c",
      to: "target-b",
      satisfied: false,
    });
  });

  it("deduplicates dep_chain edges resolving to the same frontier leaf", () => {
    const root = makeTask({ id: "root", status: "completed" });
    const leaf = makeTask({
      id: "leaf",
      root_id: "root",
      parent_id: "root",
      type: "code.review",
      status: "running",
    });
    const downstream = makeTask({
      id: "downstream",
      status: "ready",
      depends_on: ["root", "leaf"],
      depends_mode: "chain",
    });

    const g = buildWorkflowGraph([root, leaf, downstream], []);
    const depEdges = g.edges.filter((e) => e.kind === "dep_chain");
    expect(depEdges).toHaveLength(1);
    expect(depEdges[0]).toMatchObject({
      from: "leaf",
      to: "downstream",
      satisfied: false,
    });
  });
});

describe("depends_mode: 'task' direct dependency edges", () => {
  it("connects directly to depId regardless of depId children", () => {
    const dev = makeTask({ id: "dev-1", status: "completed" });
    const review = makeTask({
      id: "rev-1",
      root_id: "dev-1",
      parent_id: "dev-1",
      type: "code.review",
      status: "running",
    });
    const explicitTaskDep = makeTask({
      id: "sub-2",
      status: "running",
      depends_on: ["dev-1"],
      depends_mode: "task",
    });
    const defaultTaskDep = makeTask({
      id: "sub-3",
      status: "ready",
      depends_on: ["rev-1"],
    });

    const g = buildWorkflowGraph([dev, review, explicitTaskDep, defaultTaskDep], []);
    const depEdges = g.edges.filter((e) => e.kind === "dep_task");
    expect(depEdges).toHaveLength(2);
    expect(depEdges.find((e) => e.to === "sub-2")).toMatchObject({
      from: "dev-1",
      kind: "dep_task",
      satisfied: true,
      active: true,
    });
    expect(depEdges.find((e) => e.to === "sub-3")).toMatchObject({
      from: "rev-1",
      kind: "dep_task",
      satisfied: false,
      active: false,
    });
  });
});

describe("rework detection", () => {
  it("marks causal edges as rework when an ancestor shares the same task type", () => {
    const dev1 = makeTask({
      id: "dev-1",
      root_id: "dev-1",
      hop_count: 0,
      type: "dev.code",
      status: "completed",
    });
    const rev1 = makeTask({
      id: "rev-1",
      root_id: "dev-1",
      parent_id: "dev-1",
      hop_count: 1,
      type: "code.review",
      status: "completed",
    });
    const dev2 = makeTask({
      id: "dev-2",
      root_id: "dev-1",
      parent_id: "rev-1",
      hop_count: 2,
      type: "dev.code",
      status: "running",
    });

    const g = buildWorkflowGraph([dev1, rev1, dev2], []);
    const e1 = g.edges.find((e) => e.from === "dev-1" && e.to === "rev-1")!;
    const e2 = g.edges.find((e) => e.from === "rev-1" && e.to === "dev-2")!;
    expect(e1.kind).toBe("causal");
    expect(e2.kind).toBe("rework");
    expect(e2.active).toBe(true);
  });
});

describe("defensive cycle handling & filtered hiddenDeps", () => {
  it("handles corrupt cyclic parent_id and depends_on without infinite loops", () => {
    const a = makeTask({
      id: "cyc-a",
      parent_id: "cyc-b",
      type: "dev.code",
      status: "running",
      created_at: 100,
    });
    const b = makeTask({
      id: "cyc-b",
      parent_id: "cyc-a",
      type: "code.review",
      status: "completed",
      created_at: 200,
    });
    const c = makeTask({
      id: "dep-c",
      depends_on: ["dep-d", "dep-c"],
      depends_mode: "task",
      status: "ready",
      created_at: 300,
    });
    const d = makeTask({
      id: "dep-d",
      depends_on: ["dep-c"],
      depends_mode: "chain",
      status: "ready",
      created_at: 400,
    });

    const layout = layoutWorkflowGraph([a, b, c, d], []);
    expect(layout.nodes).toHaveLength(4);
    expect(layout.edges.some((e) => e.isBackEdge)).toBe(true);
    expect(layout.edges.every((e) => e.from !== e.to && e.path.startsWith("M "))).toBe(true);

    // Lineage traversal also terminates safely on cycles
    const lineage = computeLineageSet("cyc-a", layout.edges);
    expect(lineage.nodeIds.has("cyc-a")).toBe(true);
    expect(lineage.nodeIds.has("cyc-b")).toBe(true);
  });

  it("records filtered-out dependencies into hiddenDeps without dangling edges", () => {
    const visible = makeTask({
      id: "t-vis",
      status: "ready",
      depends_on: ["t-filtered-1", "t-filtered-2", "t-filtered-1"],
      depends_mode: "chain",
    });

    const layout = layoutWorkflowGraph([visible], []);
    expect(layout.edges).toHaveLength(0);
    const node = layout.nodeById.get("t-vis")!;
    expect(node.hiddenDeps).toEqual(["t-filtered-1", "t-filtered-2"]);
    expect(node.height).toBe(NODE_HEIGHT_WITH_ALERT);
  });
});

describe("group framing, deterministic priority sorting, fallback & standalone", () => {
  it("sorts frames by attention -> active -> updated_at desc -> Standalone last", () => {
    const groups: TaskGroupSummary[] = [
      makeGroup({
        id: "tg-old-done",
        title: "Old Done",
        status: "active",
        counts: { total: 1, completed: 1 },
        updated_at: 1000,
      }),
      makeGroup({
        id: "tg-recent-done",
        title: "Recent Done",
        status: "active",
        counts: { total: 1, completed: 1 },
        updated_at: 5000,
      }),
      makeGroup({
        id: "tg-running",
        title: "Running Group",
        status: "active",
        counts: { total: 1, running: 1 },
        updated_at: 2000,
      }),
      makeGroup({
        id: "tg-approval",
        title: "Needs Approval",
        status: "pending_approval",
        counts: { total: 1, staged: 1 },
        updated_at: 500,
      }),
      makeGroup({
        id: "tg-needs-you",
        title: "Has Needs You",
        status: "active",
        counts: { total: 1, needs_you: 1 },
        updated_at: 3000,
      }),
    ];

    const tasks: TaskSummary[] = [
      makeTask({ id: "t-old", task_group_id: "tg-old-done", updated_at: 1000 }),
      makeTask({ id: "t-recent", task_group_id: "tg-recent-done", updated_at: 5000 }),
      makeTask({
        id: "t-run",
        task_group_id: "tg-running",
        status: "running",
        updated_at: 2000,
      }),
      makeTask({
        id: "t-app",
        task_group_id: "tg-approval",
        status: "staged",
        updated_at: 500,
      }),
      makeTask({
        id: "t-ny",
        task_group_id: "tg-needs-you",
        status: "needs_you",
        updated_at: 3000,
      }),
      // Unlisted archived group fallback
      makeTask({
        id: "t-arch",
        task_group_id: "tg-archived-99",
        status: "completed",
        updated_at: 4000,
      }),
      // Standalone task (even with needs_you, Standalone Workflows frame stays last)
      makeTask({
        id: "t-solo",
        status: "needs_you",
        updated_at: 9999,
      }),
    ];

    const layout = layoutWorkflowGraph(tasks, groups);
    expect(layout.frames.map((f) => f.id)).toEqual([
      "tg-needs-you", // attention + updated_at 3000
      "tg-approval", // attention + updated_at 500
      "tg-running", // running + gate_checking > 0
      "tg-recent-done", // updated_at 5000
      "tg-archived-99", // synthetic fallback, updated_at 4000
      "tg-old-done", // updated_at 1000
      STANDALONE_FRAME_ID, // Standalone Workflows always last
    ]);

    const fallbackFrame = layout.frames.find((f) => f.id === "tg-archived-99")!;
    expect(fallbackFrame.isStandalone).toBe(false);
    expect(fallbackFrame.group?.status).toBe("archived");
    expect(fallbackFrame.title).toBe("Task Group tg-archived-99");

    const standaloneFrame = layout.frames[layout.frames.length - 1];
    expect(standaloneFrame.isStandalone).toBe(true);
    expect(standaloneFrame.group).toBeNull();
    expect(standaloneFrame.title).toBe(STANDALONE_FRAME_TITLE);
    expect(layout.nodeById.get("t-solo")!.groupId).toBeNull();

    // Frames are stacked vertically with exact GROUP_GAP separation
    for (let i = 1; i < layout.frames.length; i++) {
      const prev = layout.frames[i - 1];
      const curr = layout.frames[i];
      expect(curr.y - (prev.y + prev.height)).toBeCloseTo(GROUP_GAP, 2);
    }
  });

  it("omits empty groups when hasActiveFilter is true", () => {
    const groups = [
      makeGroup({ id: "tg-full", updated_at: 2000 }),
      makeGroup({ id: "tg-empty", updated_at: 3000 }),
    ];
    const tasks = [makeTask({ id: "t1", task_group_id: "tg-full" })];

    const unfiltered = layoutWorkflowGraph(tasks, groups, { hasActiveFilter: false });
    expect(unfiltered.frames.map((f) => f.id)).toEqual(["tg-empty", "tg-full"]);

    const filtered = layoutWorkflowGraph(tasks, groups, { hasActiveFilter: true });
    expect(filtered.frames.map((f) => f.id)).toEqual(["tg-full"]);
  });
});

describe("cross-group edges, overlap resolution & skip-column bypass Bézier geometry", () => {
  it("routes cross-group dependency edges accurately across vertically stacked frames", () => {
    const g1 = makeGroup({ id: "tg-1", updated_at: 2000 });
    const g2 = makeGroup({ id: "tg-2", updated_at: 1000 });
    const a1 = makeTask({ id: "a1", task_group_id: "tg-1", status: "completed" });
    const a2 = makeTask({
      id: "a2",
      root_id: "a1",
      parent_id: "a1",
      hop_count: 1,
      type: "code.review",
      task_group_id: "tg-1",
      status: "completed",
    });
    const b1 = makeTask({
      id: "b1",
      task_group_id: "tg-2",
      status: "running",
      depends_on: ["a1"],
      depends_mode: "chain",
    });

    const layout = layoutWorkflowGraph([a1, a2, b1], [g1, g2]);
    // Running group g2 sorts above completed group g1
    expect(layout.frames.map((f) => f.id)).toEqual(["tg-2", "tg-1"]);
    const crossEdge = layout.edges.find((e) => e.kind === "dep_chain")!;
    expect(crossEdge.from).toBe("a2");
    expect(crossEdge.to).toBe("b1");

    const fromNode = layout.nodeById.get("a2")!;
    const toNode = layout.nodeById.get("b1")!;
    expect(fromNode.y).toBeGreaterThan(toNode.y);
    expect(crossEdge.path).toContain(
      `M ${fromNode.x + fromNode.width} ${fromNode.y + fromNode.height / 2}`
    );
    expect(crossEdge.path).toContain(`${toNode.x} ${toNode.y + toNode.height / 2}`);

    // Also verify downward cross-group edge when g1 sorts above g2
    const downLayout = layoutWorkflowGraph(
      [a1, a2, { ...b1, status: "completed" }],
      [g1, g2]
    );
    expect(downLayout.frames.map((f) => f.id)).toEqual(["tg-1", "tg-2"]);
    const downFrom = downLayout.nodeById.get("a2")!;
    const downTo = downLayout.nodeById.get("b1")!;
    const downEdge = downLayout.edges.find((e) => e.kind === "dep_chain")!;
    expect(downFrom.y).toBeLessThan(downTo.y);
    expect(downEdge.path).toContain(
      `M ${downFrom.x + downFrom.width} ${downFrom.y + downFrom.height / 2}`
    );
    expect(downEdge.path).toContain(`${downTo.x} ${downTo.y + downTo.height / 2}`);
  });

  it("bows skip-column edges vertically when to.layer - from.layer >= 2 and |y1 - y2| < 24", () => {
    const t0 = makeTask({ id: "t0", status: "completed", created_at: 100 });
    const t1 = makeTask({
      id: "t1",
      root_id: "t0",
      parent_id: "t0",
      hop_count: 1,
      type: "code.review",
      status: "completed",
      created_at: 200,
    });
    const t2 = makeTask({
      id: "t2",
      root_id: "t0",
      parent_id: "t1",
      hop_count: 2,
      type: "branch.merge",
      status: "running",
      depends_on: ["t0"],
      depends_mode: "task",
      created_at: 300,
    });

    const layout = layoutWorkflowGraph([t0, t1, t2], []);
    const n0 = layout.nodeById.get("t0")!;
    const n1 = layout.nodeById.get("t1")!;
    const n2 = layout.nodeById.get("t2")!;
    expect([n0.layer, n1.layer, n2.layer]).toEqual([0, 1, 2]);

    const causalEdge = layout.edges.find((e) => e.from === "t0" && e.to === "t1")!;
    const skipEdge = layout.edges.find((e) => e.from === "t0" && e.to === "t2")!;

    const rowCenterY = n0.y + n0.height / 2;
    // Adjacent edge stays straight horizontally
    expect(causalEdge.labelY).toBeCloseTo(rowCenterY, 2);
    // Skip-column edge bows upward well clear of intermediate node t1
    expect(skipEdge.labelY).toBeLessThan(n1.y);

    // Direct computeEdgePath check on aligned skip-layer nodes
    const direct = computeEdgePath(n0, n2, false);
    expect(direct.labelY).toBeLessThan(rowCenterY - 60);
  });

  it("prevents vertical overlaps in a column with mixed alert and base heights", () => {
    const root = makeTask({ id: "root", status: "completed", created_at: 100 });
    const c1 = makeTask({
      id: "c1",
      root_id: "root",
      parent_id: "root",
      type: "code.review",
      status: "needs_you", // alert strip height 136
      created_at: 200,
    });
    const c2 = makeTask({
      id: "c2",
      root_id: "root",
      parent_id: "root",
      type: "code.review",
      status: "ready",
      waiting_reason: "waiting_lock:repo", // alert strip height 136
      created_at: 210,
    });
    const c3 = makeTask({
      id: "c3",
      root_id: "root",
      parent_id: "root",
      type: "code.review",
      status: "completed", // base height 112
      created_at: 220,
    });

    const layout = layoutWorkflowGraph([root, c1, c2, c3], []);
    const col1 = [
      layout.nodeById.get("c1")!,
      layout.nodeById.get("c2")!,
      layout.nodeById.get("c3")!,
    ].sort((a, b) => a.y - b.y);

    expect(col1[0].height).toBe(NODE_HEIGHT_WITH_ALERT);
    expect(col1[1].height).toBe(NODE_HEIGHT_WITH_ALERT);
    expect(col1[2].height).toBe(NODE_HEIGHT_BASE);

    for (let i = 1; i < col1.length; i++) {
      const gap = col1[i].y - (col1[i - 1].y + col1[i - 1].height);
      expect(gap).toBeGreaterThanOrEqual(ROW_GAP - 0.01);
    }

    // Frame wraps all nodes with configured padding
    const frame = layout.frames[0];
    expect(col1[0].y).toBeCloseTo(frame.y + GROUP_HEADER_H + GROUP_PAD_Y, 2);
    const maxBottom = Math.max(...col1.map((n) => n.y + n.height));
    expect(frame.y + frame.height).toBeCloseTo(maxBottom + GROUP_PAD_Y, 2);
    expect(frame.width).toBe(GROUP_PAD_X * 2 + 2 * NODE_WIDTH + COL_GAP);
  });
});

describe("computeLineageSet & computeFitViewport", () => {
  it("collects recursive upstream and downstream lineage without bleeding into sibling branches", () => {
    const a1 = makeTask({ id: "a1", status: "completed" });
    const r1 = makeTask({ id: "r1", root_id: "a1", parent_id: "a1", type: "code.review" });
    const a2 = makeTask({ id: "a2", status: "completed" });
    const r2 = makeTask({ id: "r2", root_id: "a2", parent_id: "a2", type: "code.review" });
    const merge = makeTask({
      id: "merge",
      type: "feature.merge",
      depends_on: ["a1", "a2"],
      depends_mode: "chain",
    });
    const post = makeTask({
      id: "post",
      root_id: "merge",
      parent_id: "merge",
      type: "pr.publish",
    });

    const layout = layoutWorkflowGraph([a1, r1, a2, r2, merge, post], []);

    // Hovering r1 highlights a1 -> r1 -> merge -> post, but NOT a2 or r2
    const r1Lineage = computeLineageSet("r1", layout.edges);
    expect(Array.from(r1Lineage.nodeIds).sort()).toEqual(["a1", "merge", "post", "r1"]);
    expect(r1Lineage.nodeIds.has("a2")).toBe(false);
    expect(r1Lineage.nodeIds.has("r2")).toBe(false);
    expect(r1Lineage.edgeIds.size).toBe(3);

    // Hovering merge highlights both upstream chains plus downstream post
    const mergeLineage = computeLineageSet("merge", layout.edges);
    expect(Array.from(mergeLineage.nodeIds).sort()).toEqual([
      "a1",
      "a2",
      "merge",
      "post",
      "r1",
      "r2",
    ]);
    expect(mergeLineage.edgeIds.size).toBe(5);
  });

  it("clamps viewport scale to [MIN_WORKFLOW_SCALE, MAX_WORKFLOW_SCALE] and supports deep zoom-out", () => {
    // Empty bounds fallback
    expect(
      computeFitViewport({ minX: 0, minY: 0, maxX: 0, maxY: 0, width: 0, height: 0 }, 800, 600)
    ).toEqual({ x: 0, y: 0, scale: 1 });

    // Normal fit
    const normalBounds = { minX: 40, minY: 40, maxX: 640, maxY: 340, width: 600, height: 300 };
    const normal = computeFitViewport(normalBounds, 1000, 600, 40);
    expect(normal.scale).toBeCloseTo(920 / 600, 3);
    // Center of bounds maps to center of container
    expect((normalBounds.minX + normalBounds.width / 2) * normal.scale + normal.x).toBeCloseTo(
      500,
      1
    );
    expect((normalBounds.minY + normalBounds.height / 2) * normal.scale + normal.y).toBeCloseTo(
      300,
      1
    );

    // Upper clamp at MAX_WORKFLOW_SCALE (1.8) for tiny graph in large viewport
    const tiny = computeFitViewport(
      { minX: 40, minY: 40, maxX: 240, maxY: 140, width: 200, height: 100 },
      1600,
      1000,
      40
    );
    expect(tiny.scale).toBe(MAX_WORKFLOW_SCALE);

    // Large graph on desktop / mobile zooms out deeply instead of clamping at 0.35
    const largeBounds = { minX: 40, minY: 40, maxX: 8040, maxY: 4040, width: 8000, height: 4000 };
    const large = computeFitViewport(largeBounds, 800, 600, 40);
    expect(large.scale).toBeCloseTo(720 / 8000, 4);
    expect(large.scale).toBeLessThan(0.1);
    expect((largeBounds.minX + largeBounds.width / 2) * large.scale + large.x).toBeCloseTo(400, 1);

    // Extreme graph that still exceeds MIN_WORKFLOW_SCALE (0.01) clamps and anchors top-left
    const extremeBounds = {
      minX: 40,
      minY: 40,
      maxX: 100040,
      maxY: 60040,
      width: 100000,
      height: 60000,
    };
    const extreme = computeFitViewport(extremeBounds, 375, 500, 40);
    expect(extreme.scale).toBe(MIN_WORKFLOW_SCALE);
    expect(extremeBounds.minX * extreme.scale + extreme.x).toBeCloseTo(20, 1);
    expect(extremeBounds.minY * extreme.scale + extreme.y).toBeCloseTo(64, 1);
  });

  it("computeInitialViewport fits readable graphs and anchors top-left start for oversized graphs", () => {
    // Empty bounds fallback
    expect(
      computeInitialViewport({ minX: 0, minY: 0, maxX: 0, maxY: 0, width: 0, height: 0 }, 375, 500)
    ).toEqual({ x: 0, y: 0, scale: 1 });

    // Small readable graph fits & centers normally
    const smallBounds = { minX: 40, minY: 40, maxX: 356, maxY: 244, width: 316, height: 204 };
    const small = computeInitialViewport(smallBounds, 375, 500, 40);
    expect(small).toEqual(computeFitViewport(smallBounds, 375, 500, 40));

    // Large / tall graph on mobile opens at top-left start below HUD bar at readable scale
    const largeMobileBounds = {
      minX: 40,
      minY: 40,
      maxX: 3240,
      maxY: 6040,
      width: 3200,
      height: 6000,
    };
    const mobileInitial = computeInitialViewport(largeMobileBounds, 375, 500, 40);
    expect(mobileInitial.scale).toBe(0.72);
    expect(largeMobileBounds.minX * mobileInitial.scale + mobileInitial.x).toBeCloseTo(20, 1);
    expect(largeMobileBounds.minY * mobileInitial.scale + mobileInitial.y).toBeCloseTo(64, 1);

    // Large graph on desktop opens at top-left start below HUD bar at desktop reading scale
    const desktopInitial = computeInitialViewport(largeMobileBounds, 1280, 720, 40);
    expect(desktopInitial.scale).toBe(0.85);
    expect(largeMobileBounds.minX * desktopInitial.scale + desktopInitial.x).toBeCloseTo(20, 1);
    expect(largeMobileBounds.minY * desktopInitial.scale + desktopInitial.y).toBeCloseTo(64, 1);
  });
});
