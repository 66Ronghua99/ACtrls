/// <reference types="vite/client" />
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import {
  ActionApproveTaskGroup,
  type TaskGroupSummary,
  type TaskSummary,
} from "@hydra/protocol";
import { WorkflowEdgeLayer } from "./WorkflowEdgeLayer.js";
import {
  computeBoundsForNodes,
  panViewportToWorldPoint,
  pinchViewportTransform,
  WorkflowGraphPanel,
  WorkflowGroupFrameCard,
  zoomViewportAtPoint,
} from "./WorkflowGraphPanel.js";
import { computeMiniMapMapping, WorkflowMiniMap } from "./WorkflowMiniMap.js";
import { WorkflowNodeCard } from "./WorkflowNodeCard.js";
import {
  computeLineageSet,
  layoutWorkflowGraph,
} from "./workflowLayout.js";
import edgeLayerSource from "./WorkflowEdgeLayer.tsx?raw";
import graphPanelSource from "./WorkflowGraphPanel.tsx?raw";
import miniMapSource from "./WorkflowMiniMap.tsx?raw";
import nodeCardSource from "./WorkflowNodeCard.tsx?raw";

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
    counts: { total: 1, completed: 0 },
    created_by: "owner",
    created_at: 1000,
    updated_at: 1000,
    ...overrides,
  };
}

type AnyElement = React.ReactElement<Record<string, unknown>>;

function collectElements(
  node: React.ReactNode,
  predicate: (el: AnyElement) => boolean
): AnyElement[] {
  const out: AnyElement[] = [];
  const walk = (n: React.ReactNode) => {
    if (n === null || n === undefined || typeof n === "boolean") return;
    if (Array.isArray(n)) {
      for (const child of n) walk(child);
      return;
    }
    if (React.isValidElement<Record<string, unknown>>(n)) {
      if (predicate(n)) out.push(n);
      walk(n.props.children as React.ReactNode);
    }
  };
  walk(node);
  return out;
}

describe("WorkflowGraphPanel rendering", () => {
  it("renders Task Group frames, context chips, progress counts, nodes, Bot/Human badges, WaitingReason pills, and semantic SVG edges", () => {
    const activeGroup = makeGroup({
      id: "tg-main",
      title: "Interactive Workflow Graph (#12)",
      status: "active",
      context: {
        base_branch: "dev",
        target_branch: "feat/tasks-workflow-graph",
      },
      counts: {
        total: 6,
        completed: 2,
        running: 1,
        needs_you: 1,
        failed: 1,
        ready: 1,
      },
    });

    const pendingGroup = makeGroup({
      id: "tg-pending",
      title: "Pending Release Plan",
      status: "pending_approval",
      counts: { total: 1, pending_approval: 1 },
      updated_at: 2000,
    });

    const t1 = makeTask({
      id: "tsk-1",
      root_id: "tsk-1",
      hop_count: 0,
      type: "dev.code",
      title: "Implement layout engine",
      status: "completed",
      task_group_id: "tg-main",
      assigned_bot_id: "dev-bot",
      assigned_cli: "agy",
      branch_name: "actrl/dev-bot/tsk-1",
      created_at: 100,
    });

    const t2 = makeTask({
      id: "tsk-2",
      root_id: "tsk-1",
      parent_id: "tsk-1",
      hop_count: 1,
      type: "code.review",
      title: "Review layout engine",
      status: "running",
      task_group_id: "tg-main",
      assigned_bot_id: "review-bot",
      assigned_cli: "codex",
      active_session_id: "sess-live-2",
      created_at: 200,
    });

    const t3 = makeTask({
      id: "tsk-3",
      root_id: "tsk-1",
      parent_id: "tsk-2",
      hop_count: 2,
      type: "dev.code",
      title: "Fix review findings",
      status: "needs_you",
      open_ask_count: 1,
      task_group_id: "tg-main",
      assigned_bot_id: "dev-bot",
      assigned_cli: "agy",
      created_at: 300,
    });

    const t4 = makeTask({
      id: "tsk-4",
      root_id: "tsk-4",
      hop_count: 0,
      type: "branch.merge",
      title: "Merge after chain completes",
      status: "ready",
      waiting_reason: "waiting_lock:git-branch:feat/tasks-workflow-graph",
      depends_on: ["tsk-1"],
      depends_mode: "chain",
      task_group_id: "tg-main",
      target_bot_id: "merge-bot",
      created_at: 400,
    });

    const t5 = makeTask({
      id: "tsk-5",
      root_id: "tsk-5",
      hop_count: 0,
      type: "finish",
      title: "Human final sign-off",
      status: "completed",
      depends_on: ["tsk-missing-filtered"],
      depends_mode: "task",
      task_group_id: "tg-main",
      created_at: 500,
    });

    const t6 = makeTask({
      id: "tsk-6",
      root_id: "tsk-6",
      hop_count: 0,
      type: "dev.code",
      title: "Failed build check",
      status: "failed",
      task_group_id: "tg-main",
      assigned_bot_id: "dev-bot",
      created_at: 600,
    });

    const tPending = makeTask({
      id: "tsk-p1",
      root_id: "tsk-p1",
      hop_count: 0,
      type: "dev.code",
      title: "Awaiting owner approval",
      status: "pending_approval",
      task_group_id: "tg-pending",
      created_at: 700,
    });

    const html = renderToStaticMarkup(
      <WorkflowGraphPanel
        machineId="m-1"
        tasks={[t1, t2, t3, t4, t5, t6, tPending]}
        groups={[activeGroup, pendingGroup]}
        hasActiveFilter={false}
        includeProjectBadge={true}
        onSelectTask={() => {}}
        onOpenBotSession={() => {}}
        onSignedAction={() => {}}
      />
    );

    // Task Group glass frames, context chips, project badge, and rollup counts
    expect(html).toContain('data-testid="workflow-group-frame-tg-main"');
    expect(html).toContain('data-testid="workflow-group-frame-tg-pending"');
    expect(html).toContain("Interactive Workflow Graph (#12)");
    expect(html).toContain("base_branch: dev");
    expect(html).toContain("target_branch: feat/tasks-workflow-graph");
    expect(html).toContain("ACtrls");
    expect(html).toContain("2/6");
    expect(html).toContain("1 running");
    expect(html).toContain("1 needs you");
    expect(html).toContain("1 failed");
    expect(html).toContain("Approve Group");

    // Node cards: status rails, glow halos, ports, Bot/Human badges, branch chip, Live jump, WaitingReason, Needs You, hiddenDeps
    expect(html).toContain('data-testid="workflow-node-rail-tsk-2"');
    expect(html).toContain('data-testid="workflow-node-halo-tsk-2"');
    expect(html).toContain("wf-node-halo");
    expect(html).toContain("wf-pulse-halo");
    expect(html).toContain('data-testid="workflow-node-halo-tsk-3"');
    expect(html).toContain('data-testid="workflow-port-out-tsk-1"');
    expect(html).toContain('data-testid="workflow-port-in-tsk-2"');
    expect(html).toContain('data-agent-icon="agy"');
    expect(html).toContain('data-agent-icon="codex"');
    expect(html).toContain("dev-bot");
    expect(html).toContain("actrl/dev-bot/tsk-1");
    expect(html).toContain('data-testid="workflow-human-badge-tsk-5"');
    expect(html).toContain("Human");
    expect(html).toContain('data-testid="workflow-live-btn-tsk-2"');
    expect(html).toContain("Live ↗");
    expect(html).toContain('data-testid="workflow-waiting-pill-tsk-4"');
    expect(html).toContain("Waiting on lock: git-branch:feat/tasks-workflow-graph");
    expect(html).toContain('data-testid="workflow-attention-strip-tsk-3"');
    expect(html).toContain("Needs You · Action required");
    expect(html).toContain('data-testid="workflow-hidden-deps-tsk-5"');
    expect(html).toContain("dep: tsk-missing-filtered (filtered)");

    // Semantic SVG edges: causal (with active flow), rework, dep_chain
    expect(html).toContain('data-testid="workflow-edge-layer"');
    expect(html).toContain('data-edge-kind="causal"');
    expect(html).toContain("wf-edge-flow");
    expect(html).toContain('data-edge-kind="rework"');
    expect(html).toContain("↻ rework");
    expect(html).toContain('data-edge-kind="dep_chain"');
    expect(html).toContain(">chain<");

    // HUD controls & MiniMap
    expect(html).toContain('data-testid="workflow-top-bar"');
    expect(html).toContain("All Groups");
    expect(html).toContain("Flow");
    expect(html).toContain("Rework");
    expect(html).toContain("Dep / Chain");
    expect(html).toContain('data-testid="workflow-control-dock"');
    expect(html).toMatch(
      /<div[^>]*data-testid="workflow-control-dock"[^>]*data-wf-no-wheel="true"/
    );
    expect(html).toContain("Fit View");
    expect(html).toContain("Focus Active");
    expect(html).toContain('data-testid="workflow-minimap"');
    expect(html).toMatch(
      /<div[^>]*data-testid="workflow-minimap"[^>]*data-wf-no-wheel="true"/
    );
    expect(html).toContain('data-testid="workflow-minimap-viewport"');
  });

  it("renders empty state when tasks is empty (both unfiltered and filtered)", () => {
    const unfilteredHtml = renderToStaticMarkup(
      <WorkflowGraphPanel
        machineId="m-1"
        tasks={[]}
        groups={[]}
        hasActiveFilter={false}
        onSelectTask={() => {}}
        onOpenBotSession={() => {}}
        onSignedAction={() => {}}
        onCreateTask={() => {}}
      />
    );
    expect(unfilteredHtml).toContain('data-testid="workflow-empty-state"');
    expect(unfilteredHtml).toContain("No workflow tasks yet");
    expect(unfilteredHtml).toContain("+ New Task");
    expect(unfilteredHtml).not.toContain("Clear Filters");

    const filteredHtml = renderToStaticMarkup(
      <WorkflowGraphPanel
        machineId="m-1"
        tasks={[]}
        groups={[makeGroup({ id: "tg-empty" })]}
        hasActiveFilter={true}
        onSelectTask={() => {}}
        onOpenBotSession={() => {}}
        onSignedAction={() => {}}
        onClearFilters={() => {}}
      />
    );
    expect(filteredHtml).toContain('data-testid="workflow-empty-state"');
    expect(filteredHtml).toContain("No matching workflow tasks");
    expect(filteredHtml).toContain("Clear Filters");
  });
});

describe("WorkflowNodeCard interactions", () => {
  it("clicking a node invokes onSelectTask and respects drag-click suppression", () => {
    const onSelectTask = vi.fn();
    const onOpenBotSession = vi.fn();
    const task = makeTask({ id: "tsk-click", title: "Clickable node", status: "ready" });
    const layout = layoutWorkflowGraph([task], []);
    const node = layout.nodeById.get("tsk-click")!;

    let suppress = false;
    const tree = WorkflowNodeCard({
      node,
      machineId: "m-1",
      onSelectTask,
      onOpenBotSession,
      shouldSuppressClick: () => suppress,
    });

    // Normal click invokes onSelectTask
    (tree.props.onClick as () => void)();
    expect(onSelectTask).toHaveBeenCalledTimes(1);
    expect(onSelectTask).toHaveBeenCalledWith("tsk-click");

    // Drag-suppressed click does not invoke onSelectTask
    suppress = true;
    (tree.props.onClick as () => void)();
    expect(onSelectTask).toHaveBeenCalledTimes(1);
  });

  it("clicking Live ↗ on a running node with active_session_id invokes onOpenBotSession and does NOT invoke onSelectTask", () => {
    const onSelectTask = vi.fn();
    const onOpenBotSession = vi.fn();
    const task = makeTask({
      id: "tsk-run",
      title: "Running bot task",
      status: "running",
      assigned_bot_id: "dev-bot",
      assigned_cli: "agy",
      active_session_id: "sess-99",
      project_root: "/repo/actrls",
    });
    const layout = layoutWorkflowGraph([task], []);
    const node = layout.nodeById.get("tsk-run")!;

    const tree = WorkflowNodeCard({
      node,
      machineId: "m-1",
      onSelectTask,
      onOpenBotSession,
    });

    const liveButtons = collectElements(
      tree,
      (el) => el.type === "button" && el.props["data-testid"] === "workflow-live-btn-tsk-run"
    );
    expect(liveButtons).toHaveLength(1);

    const stopPropagation = vi.fn();
    (liveButtons[0].props.onClick as (ev: { stopPropagation: () => void }) => void)({
      stopPropagation,
    });

    expect(stopPropagation).toHaveBeenCalledTimes(1);
    expect(onOpenBotSession).toHaveBeenCalledTimes(1);
    expect(onOpenBotSession).toHaveBeenCalledWith({
      machineId: "m-1",
      agentType: "agy",
      sessionId: "sess-99",
      projectPath: "/repo/actrls",
      title: "Running bot task",
      status: "running",
    });
    expect(onSelectTask).not.toHaveBeenCalled();
  });

  it("falls back to onSelectTask when Live ↗ is clicked on a running node without assigned_cli", () => {
    const onSelectTask = vi.fn();
    const onOpenBotSession = vi.fn();
    const task = makeTask({
      id: "tsk-no-cli",
      title: "Gate checking without cli",
      status: "gate_checking",
      active_session_id: "sess-100",
    });
    const layout = layoutWorkflowGraph([task], []);
    const node = layout.nodeById.get("tsk-no-cli")!;

    const tree = WorkflowNodeCard({
      node,
      machineId: "m-1",
      onSelectTask,
      onOpenBotSession,
    });

    const liveButtons = collectElements(
      tree,
      (el) => el.type === "button" && el.props["data-testid"] === "workflow-live-btn-tsk-no-cli"
    );
    expect(liveButtons).toHaveLength(1);

    const stopPropagation = vi.fn();
    (liveButtons[0].props.onClick as (ev: { stopPropagation: () => void }) => void)({
      stopPropagation,
    });

    expect(stopPropagation).toHaveBeenCalledTimes(1);
    expect(onOpenBotSession).not.toHaveBeenCalled();
    expect(onSelectTask).toHaveBeenCalledWith("tsk-no-cli");
  });
});

describe("WorkflowGroupFrameCard interactions", () => {
  it("clicking Approve Group on a pending_approval frame invokes ActionApproveTaskGroup", () => {
    const onSignedAction = vi.fn();
    const onFocusFrame = vi.fn();
    const group = makeGroup({
      id: "tg-approve",
      title: "Approval Needed",
      status: "pending_approval",
      counts: { total: 1, pending_approval: 1 },
    });
    const task = makeTask({
      id: "tsk-a1",
      status: "pending_approval",
      task_group_id: "tg-approve",
    });
    const layout = layoutWorkflowGraph([task], [group]);
    const frame = layout.frames[0];

    const tree = WorkflowGroupFrameCard({
      frame,
      nodeById: layout.nodeById,
      onFocusFrame,
      onSignedAction,
    });

    const approveButtons = collectElements(
      tree,
      (el) =>
        el.type === "button" &&
        el.props["data-testid"] === "workflow-approve-group-tg-approve"
    );
    expect(approveButtons).toHaveLength(1);

    const stopPropagation = vi.fn();
    (approveButtons[0].props.onClick as (ev: { stopPropagation: () => void }) => void)({
      stopPropagation,
    });

    expect(stopPropagation).toHaveBeenCalledTimes(1);
    expect(onSignedAction).toHaveBeenCalledWith(ActionApproveTaskGroup, {
      task_group_id: "tg-approve",
      decision: "approve",
    });

    // Focus button invokes onFocusFrame
    const focusButtons = collectElements(
      tree,
      (el) =>
        el.type === "button" &&
        el.props["data-testid"] === "workflow-focus-group-tg-approve"
    );
    expect(focusButtons).toHaveLength(1);
    (focusButtons[0].props.onClick as (ev: { stopPropagation: () => void }) => void)({
      stopPropagation: vi.fn(),
    });
    expect(onFocusFrame).toHaveBeenCalledWith(frame);
  });
});

describe("WorkflowEdgeLayer spotlight & compactFx", () => {
  it("highlights lineage edges, dims non-lineage edges, and displays dep pill on highlighted dep_task edges", () => {
    const t1 = makeTask({ id: "t1", status: "completed", created_at: 100 });
    const t2 = makeTask({
      id: "t2",
      status: "ready",
      depends_on: ["t1"],
      depends_mode: "task",
      created_at: 200,
    });
    const t3 = makeTask({ id: "t3", status: "completed", created_at: 300 });
    const t4 = makeTask({
      id: "t4",
      parent_id: "t3",
      status: "completed",
      created_at: 400,
    });

    const layout = layoutWorkflowGraph([t1, t2, t3, t4], []);
    const lineage = computeLineageSet("t2", layout.edges);

    const html = renderToStaticMarkup(
      <WorkflowEdgeLayer
        edges={layout.edges}
        nodeById={layout.nodeById}
        width={1200}
        height={600}
        hasSpotlight={true}
        highlightedEdgeIds={lineage.edgeIds}
        compactFx={false}
      />
    );

    expect(html).toContain('data-edge-id="dep_task:t1-&gt;t2"');
    expect(html).toContain(">dep<");
    expect(html).toContain("opacity:0.22");
    expect(html).toContain("filter=\"url(#wf-edge-glow-");
    expect(html).toContain('filterUnits="userSpaceOnUse"');
    expect(html).toContain('x="-64"');
    expect(html).toContain('y="-160"');
    expect(html).toContain('width="1328"');
    expect(html).toContain('height="824"');

    // compactFx disables glow filter on non-active highlighted edges
    const compactHtml = renderToStaticMarkup(
      <WorkflowEdgeLayer
        edges={layout.edges}
        nodeById={layout.nodeById}
        width={1200}
        height={600}
        hasSpotlight={true}
        highlightedEdgeIds={lineage.edgeIds}
        compactFx={true}
      />
    );
    expect(compactHtml).not.toContain("filter=\"url(#wf-edge-glow-");
  });

  it("uses userSpaceOnUse glow filter with padded negative-Y bounds so horizontal 0-height edges stay visible", () => {
    const t1 = makeTask({ id: "h1", status: "completed", created_at: 100 });
    const t2 = makeTask({
      id: "h2",
      parent_id: "h1",
      status: "running",
      created_at: 200,
    });
    const layout = layoutWorkflowGraph([t1, t2], []);
    const html = renderToStaticMarkup(
      <WorkflowEdgeLayer
        edges={layout.edges}
        nodeById={layout.nodeById}
        width={0}
        height={0}
      />
    );

    expect(html).toMatch(
      /<filter[^>]*filterUnits="userSpaceOnUse"[^>]*x="-64"[^>]*y="-160"[^>]*width="129"[^>]*height="225"/
    );
    expect(html).toContain('data-edge-active="true"');
    expect(html).toContain('filter="url(#wf-edge-glow-');
  });
});

describe("Viewport & MiniMap geometry helpers", () => {
  it("clamps zoom scale to [0.01, 1.8] and keeps cursor world point anchored", () => {
    const start = { x: 100, y: 50, scale: 1 };
    const cursorX = 300;
    const cursorY = 200;
    const worldBeforeX = (cursorX - start.x) / start.scale;
    const worldBeforeY = (cursorY - start.y) / start.scale;

    const zoomedIn = zoomViewportAtPoint(start, cursorX, cursorY, 1.5);
    expect(zoomedIn.scale).toBe(1.5);
    const worldAfterX = (cursorX - zoomedIn.x) / zoomedIn.scale;
    const worldAfterY = (cursorY - zoomedIn.y) / zoomedIn.scale;
    expect(worldAfterX).toBeCloseTo(worldBeforeX, 2);
    expect(worldAfterY).toBeCloseTo(worldBeforeY, 2);

    // Deep zoom-out to 10% and 5% works without prematurely clamping at 35%
    const zoomedOut = zoomViewportAtPoint(start, cursorX, cursorY, 0.08);
    expect(zoomedOut.scale).toBe(0.08);
    expect((cursorX - zoomedOut.x) / zoomedOut.scale).toBeCloseTo(worldBeforeX, 1);
    expect((cursorY - zoomedOut.y) / zoomedOut.scale).toBeCloseTo(worldBeforeY, 1);

    expect(zoomViewportAtPoint(start, cursorX, cursorY, 0.001).scale).toBe(0.01);
    expect(zoomViewportAtPoint(start, cursorX, cursorY, 5.0).scale).toBe(1.8);
  });

  it("pinch-to-zoom scales around finger midpoint, supports simultaneous pan, clamps bounds, and guards zero distance", () => {
    const start = { x: 100, y: 50, scale: 1 };
    const startP1 = { x: 200, y: 200 };
    const startP2 = { x: 400, y: 200 }; // midpoint (300, 200), dist 200 -> world (200, 150)

    // Spread 1.5x around same midpoint
    const zoomedIn = pinchViewportTransform(
      start,
      startP1,
      startP2,
      { x: 150, y: 200 },
      { x: 450, y: 200 }
    );
    expect(zoomedIn.scale).toBe(1.5);
    expect((300 - zoomedIn.x) / zoomedIn.scale).toBeCloseTo(200, 2);
    expect((200 - zoomedIn.y) / zoomedIn.scale).toBeCloseTo(150, 2);

    // Pinch in 0.5x while simultaneously panning midpoint by (+40, -20) to (340, 180)
    const pinchPan = pinchViewportTransform(
      start,
      startP1,
      startP2,
      { x: 290, y: 180 },
      { x: 390, y: 180 }
    );
    expect(pinchPan.scale).toBe(0.5);
    expect((340 - pinchPan.x) / pinchPan.scale).toBeCloseTo(200, 2);
    expect((180 - pinchPan.y) / pinchPan.scale).toBeCloseTo(150, 2);

    // Deep pinch zoom-out well below 0.35 and clamp to [0.01, 1.8]
    expect(
      pinchViewportTransform(start, startP1, startP2, { x: 290, y: 200 }, { x: 310, y: 200 }).scale
    ).toBe(0.1);
    expect(
      pinchViewportTransform(start, startP1, startP2, { x: 299.5, y: 200 }, { x: 300.5, y: 200 }).scale
    ).toBe(0.01);
    expect(
      pinchViewportTransform(start, startP1, startP2, { x: 0, y: 200 }, { x: 1000, y: 200 }).scale
    ).toBe(1.8);

    // Zero initial distance safely preserves scale without NaN
    const degenerate = pinchViewportTransform(
      start,
      { x: 300, y: 200 },
      { x: 300, y: 200 },
      { x: 320, y: 210 },
      { x: 340, y: 210 }
    );
    expect(degenerate.scale).toBe(1);
    expect(Number.isFinite(degenerate.x)).toBe(true);
    expect(Number.isFinite(degenerate.y)).toBe(true);
  });

  it("maps MiniMap coordinates round-trip and pans viewport to clicked world coordinate", () => {
    const bounds = { minX: 40, minY: 40, maxX: 1040, maxY: 540, width: 1000, height: 500 };
    const mapping = computeMiniMapMapping(bounds);
    const mx = mapping.toMiniX(540);
    const my = mapping.toMiniY(290);
    expect(mapping.toWorldX(mx)).toBeCloseTo(540, 4);
    expect(mapping.toWorldY(my)).toBeCloseTo(290, 4);

    const panned = panViewportToWorldPoint({ x: 0, y: 0, scale: 0.8 }, 540, 290, 960, 560);
    expect(panned.x).toBeCloseTo(960 / 2 - 540 * 0.8, 2);
    expect(panned.y).toBeCloseTo(560 / 2 - 290 * 0.8, 2);
    expect(panned.scale).toBe(0.8);

    // Expanded MiniMap marks data-wf-no-wheel="true"
    const expandedHtml = renderToStaticMarkup(
      <WorkflowMiniMap
        frames={[]}
        nodes={[]}
        bounds={bounds}
        viewport={panned}
        containerWidth={960}
        containerHeight={560}
        onPanToWorldPoint={() => {}}
        defaultCollapsed={false}
      />
    );
    expect(expandedHtml).toMatch(
      /<div[^>]*data-testid="workflow-minimap"[^>]*data-wf-no-wheel="true"/
    );
    expect(expandedHtml).toContain('data-testid="workflow-minimap-svg"');

    // Collapsed MiniMap SSR smoke + data-wf-no-wheel="true"
    const collapsedHtml = renderToStaticMarkup(
      <WorkflowMiniMap
        frames={[]}
        nodes={[]}
        bounds={bounds}
        viewport={panned}
        containerWidth={960}
        containerHeight={560}
        onPanToWorldPoint={() => {}}
        defaultCollapsed={true}
      />
    );
    expect(collapsedHtml).toMatch(
      /<div[^>]*data-testid="workflow-minimap"[^>]*data-wf-no-wheel="true"/
    );
    expect(collapsedHtml).toContain('aria-label="Expand minimap"');
    expect(collapsedHtml).not.toContain('data-testid="workflow-minimap-svg"');
  });

  it("enforces wheel isolation and pointer drag lifecycle guards across MiniMap and GraphPanel", () => {
    // MiniMap relies on data-wf-no-wheel="true" instead of an ineffective React onWheel handler
    expect(miniMapSource).not.toContain("onWheel=");

    // GraphPanel ignores wheel events when empty, blocks non-touch secondary pointer-downs during drag/pinch,
    // supports multi-touch pinch-to-zoom with mobile browser gesture prevention,
    // wires onLostPointerCapture, and resets drag state when transitioning to empty
    expect(graphPanelSource).toMatch(/if\s*\(isEmpty\)\s*return;[\s\S]*addEventListener\("wheel"/);
    expect(graphPanelSource).toContain('addEventListener("touchmove", handleTouchMove, { passive: false })');
    expect(graphPanelSource).toContain('addEventListener("gesturestart", handleGesture, { passive: false })');
    expect(graphPanelSource).toContain("if (dragRef.current || pinchRef.current) return;");
    expect(graphPanelSource).toContain("pinchViewportTransform(");
    expect(graphPanelSource).toContain("onLostPointerCapture={isEmpty ? undefined : finishDrag}");
    expect(graphPanelSource).toContain("resetDragState()");
  });

  it("computes tight bounds for active nodes", () => {
    const layout = layoutWorkflowGraph(
      [
        makeTask({ id: "n1", status: "completed", created_at: 10 }),
        makeTask({ id: "n2", parent_id: "n1", status: "running", created_at: 20 }),
      ],
      []
    );
    const active = layout.nodes.filter((n) => n.task.status === "running");
    const b = computeBoundsForNodes(active);
    expect(b).not.toBeNull();
    expect(b!.minX).toBe(active[0].x);
    expect(b!.width).toBe(active[0].width);
    expect(computeBoundsForNodes([])).toBeNull();
  });
});

describe("Strict --wf-* theme-token discipline", () => {
  it("contains zero hardcoded hex, rgb/rgba/hsl, or fixed Tailwind palette color classes in workflow TSX components", () => {
    const sources: Array<[string, string]> = [
      ["WorkflowNodeCard.tsx", nodeCardSource],
      ["WorkflowEdgeLayer.tsx", edgeLayerSource],
      ["WorkflowMiniMap.tsx", miniMapSource],
      ["WorkflowGraphPanel.tsx", graphPanelSource],
    ];

    const hexPattern = /#[0-9a-fA-F]{3,8}\b/g;
    const cssColorFnPattern = /\b(?:rgba?|hsla?)\s*\(/gi;
    const fixedTailwindPalettePattern =
      /\b(?:bg|text|border|fill|stroke|ring|from|via|to)-(?:slate|gray|zinc|neutral|stone|red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|fuchsia|pink|rose|white|black)(?:-\d+|\/|\b)/g;

    for (const [file, content] of sources) {
      expect(content.length, `${file} should be non-empty`).toBeGreaterThan(0);
      expect(content.match(hexPattern), `${file} has hardcoded hex colors`).toBeNull();
      expect(content.match(cssColorFnPattern), `${file} has hardcoded rgb/hsl colors`).toBeNull();
      expect(
        content.match(fixedTailwindPalettePattern),
        `${file} has fixed Tailwind palette utilities`
      ).toBeNull();
    }
  });
});
