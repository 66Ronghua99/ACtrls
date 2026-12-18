import type {
  TaskGroupCounts,
  TaskGroupSummary,
  TaskStatus,
  TaskSummary,
} from "@hydra/protocol";
import type {
  ViewportTransform,
  WorkflowCluster,
  WorkflowEdge,
  WorkflowEdgeKind,
  WorkflowGraphBounds,
  WorkflowGraphBuildResult,
  WorkflowGraphLayout,
  WorkflowGroupFrame,
  WorkflowLayoutOptions,
  WorkflowNode,
} from "./workflowTypes.js";

export const NODE_WIDTH = 268;
export const NODE_HEIGHT_BASE = 112;
export const NODE_HEIGHT_WITH_ALERT = 136;
export const COL_GAP = 96;
export const ROW_GAP = 28;
export const GROUP_HEADER_H = 52;
export const GROUP_PAD_X = 24;
export const GROUP_PAD_Y = 20;
export const GROUP_GAP = 40;
export const CANVAS_PAD = 40;

export const STANDALONE_FRAME_ID = "__standalone__";
export const STANDALONE_FRAME_TITLE = "Standalone Workflows";

export const MIN_WORKFLOW_SCALE = 0.01;
export const MAX_WORKFLOW_SCALE = 1.8;

const INITIAL_OVERVIEW_MIN_SCALE = 0.5;
const INITIAL_MOBILE_BREAKPOINT_PX = 640;
const INITIAL_MOBILE_SCALE = 0.72;
const INITIAL_DESKTOP_SCALE = 0.85;
const INITIAL_TOP_HUD_CLEARANCE_PX = 64;
const INITIAL_LEFT_MARGIN_PX = 20;

function roundCoord(value: number): number {
  return Math.round(value * 100) / 100;
}

function isActiveStatus(status: TaskStatus): boolean {
  return status === "running" || status === "gate_checking";
}

function compareTaskOrder(a: TaskSummary, b: TaskSummary): number {
  return (
    a.created_at - b.created_at ||
    a.hop_count - b.hop_count ||
    a.id.localeCompare(b.id)
  );
}

/**
 * Returns true when a task node requires the taller card height to display an
 * alert strip (waiting reason, open asks / needs_you, or filtered hidden deps).
 */
export function hasNodeAlertStrip(
  task: TaskSummary,
  hiddenDeps: readonly string[] = []
): boolean {
  if (task.status === "ready" && (task.waiting_reason ?? "").trim().length > 0) {
    return true;
  }
  if ((task.open_ask_count ?? 0) > 0) {
    return true;
  }
  if (task.status === "needs_you") {
    return true;
  }
  if (hiddenDeps.length > 0) {
    return true;
  }
  return false;
}

function detectRework(
  task: TaskSummary,
  taskById: ReadonlyMap<string, TaskSummary>
): boolean {
  const visited = new Set<string>([task.id]);
  let cursorId = task.parent_id;
  while (cursorId && !visited.has(cursorId)) {
    visited.add(cursorId);
    const parent = taskById.get(cursorId);
    if (!parent) break;
    if (parent.type === task.type) {
      return true;
    }
    cursorId = parent.parent_id;
  }
  return false;
}

/**
 * Resolves the frontier leaf task IDs of the visible causal subtree rooted at
 * `depId`. Cancelled descendants are skipped whenever a node has at least one
 * non-cancelled child; if every child at a node is cancelled, traversal
 * continues through those cancelled children. Falls back to `[depId]`.
 */
function resolveChainFrontier(
  depId: string,
  childrenByParent: ReadonlyMap<string, readonly TaskSummary[]>
): string[] {
  const visited = new Set<string>();
  const leaves: string[] = [];

  const dfs = (curId: string): void => {
    if (visited.has(curId)) return;
    visited.add(curId);

    const rawChildren = (childrenByParent.get(curId) ?? []).filter(
      (child) => !visited.has(child.id)
    );
    if (rawChildren.length === 0) {
      leaves.push(curId);
      return;
    }

    const nonCancelled = rawChildren.filter(
      (child) => child.status !== "cancelled"
    );
    const nextChildren = nonCancelled.length > 0 ? nonCancelled : rawChildren;
    for (const child of nextChildren) {
      dfs(child.id);
    }
  };

  dfs(depId);
  return leaves.length > 0 ? leaves : [depId];
}

/**
 * Deterministically evaluates whether a `depends_mode: "chain"` dependency
 * rooted at `depId` is satisfied from visible `TaskSummary` statuses:
 * - `depId` itself must be `completed`,
 * - every non-cancelled visible descendant must be `completed`, and
 * - no `cancelled` descendant may exist without a non-cancelled sibling under
 *   the same parent.
 */
function isChainDependencySatisfied(
  depId: string,
  taskById: ReadonlyMap<string, TaskSummary>,
  childrenByParent: ReadonlyMap<string, readonly TaskSummary[]>
): boolean {
  const root = taskById.get(depId);
  if (!root || root.status !== "completed") {
    return false;
  }

  const visited = new Set<string>([depId]);
  const queue: string[] = [depId];

  for (let head = 0; head < queue.length; head++) {
    const parentId = queue[head];
    const children = (childrenByParent.get(parentId) ?? []).filter(
      (child) => !visited.has(child.id)
    );
    if (children.length === 0) continue;

    const hasNonCancelledSibling = children.some(
      (child) => child.status !== "cancelled"
    );

    for (const child of children) {
      visited.add(child.id);
      if (child.status === "cancelled") {
        if (!hasNonCancelledSibling) {
          return false;
        }
        queue.push(child.id);
        continue;
      }
      if (child.status !== "completed") {
        return false;
      }
      queue.push(child.id);
    }
  }

  return true;
}

function buildSyntheticGroup(
  groupId: string,
  items: readonly TaskSummary[]
): TaskGroupSummary {
  const counts: TaskGroupCounts = {
    total: items.length,
    staged: 0,
    pending_approval: 0,
    ready: 0,
    running: 0,
    gate_checking: 0,
    needs_you: 0,
    completed: 0,
    failed: 0,
    cancelled: 0,
  };

  let minCreated = Number.POSITIVE_INFINITY;
  let maxUpdated = 0;
  for (const item of items) {
    if (item.created_at < minCreated) minCreated = item.created_at;
    const stamp = item.updated_at || item.created_at;
    if (stamp > maxUpdated) maxUpdated = stamp;
    switch (item.status) {
      case "staged":
        counts.staged = (counts.staged ?? 0) + 1;
        break;
      case "pending_approval":
        counts.pending_approval = (counts.pending_approval ?? 0) + 1;
        break;
      case "ready":
        counts.ready = (counts.ready ?? 0) + 1;
        break;
      case "running":
        counts.running = (counts.running ?? 0) + 1;
        break;
      case "gate_checking":
        counts.gate_checking = (counts.gate_checking ?? 0) + 1;
        break;
      case "needs_you":
        counts.needs_you = (counts.needs_you ?? 0) + 1;
        break;
      case "completed":
        counts.completed = (counts.completed ?? 0) + 1;
        break;
      case "failed":
        counts.failed = (counts.failed ?? 0) + 1;
        break;
      case "cancelled":
        counts.cancelled = (counts.cancelled ?? 0) + 1;
        break;
    }
  }

  return {
    id: groupId,
    project_root: items[0]?.project_root ?? "",
    project_name: items[0]?.project_name,
    title: `Task Group ${groupId}`,
    status: "archived",
    counts,
    created_by: "",
    created_at: Number.isFinite(minCreated) ? minCreated : 0,
    updated_at: maxUpdated,
  };
}

function getClusterSortMetrics(
  cluster: WorkflowCluster,
  taskById: ReadonlyMap<string, TaskSummary>
): {
  isStandalone: boolean;
  needsAttention: boolean;
  hasActive: boolean;
  updatedAt: number;
} {
  if (cluster.isStandalone) {
    return {
      isStandalone: true,
      needsAttention: false,
      hasActive: false,
      updatedAt: 0,
    };
  }

  const group = cluster.group;
  let taskNeedsYou = 0;
  let taskPendingApproval = 0;
  let taskActive = 0;
  let maxTaskUpdated = 0;

  for (const tid of cluster.taskIds) {
    const task = taskById.get(tid);
    if (!task) continue;
    if (task.status === "needs_you" || (task.open_ask_count ?? 0) > 0) {
      taskNeedsYou++;
    }
    if (task.status === "pending_approval") {
      taskPendingApproval++;
    }
    if (isActiveStatus(task.status)) {
      taskActive++;
    }
    const stamp = task.updated_at || task.created_at;
    if (stamp > maxTaskUpdated) maxTaskUpdated = stamp;
  }

  const needsAttention =
    group?.status === "pending_approval" ||
    (group?.counts.pending_approval ?? 0) > 0 ||
    (group?.counts.needs_you ?? 0) > 0 ||
    taskPendingApproval > 0 ||
    taskNeedsYou > 0;

  const activeCount =
    (group?.counts.running ?? 0) + (group?.counts.gate_checking ?? 0);
  const hasActive = activeCount > 0 || taskActive > 0;

  const groupUpdated = group ? group.updated_at || group.created_at || 0 : 0;
  const updatedAt = Math.max(groupUpdated, maxTaskUpdated);

  return {
    isStandalone: false,
    needsAttention,
    hasActive,
    updatedAt,
  };
}

/**
 * Builds the pure workflow DAG model (nodes, semantic edges, hidden dependency
 * references, and sorted Task Group / Standalone clusters) from visible tasks
 * and Task Group summaries.
 */
export function buildWorkflowGraph(
  tasks: readonly TaskSummary[],
  groups: readonly TaskGroupSummary[] = [],
  options: WorkflowLayoutOptions = {}
): WorkflowGraphBuildResult {
  const uniqueTasks: TaskSummary[] = [];
  const taskById = new Map<string, TaskSummary>();
  for (const task of tasks) {
    if (!task.id || taskById.has(task.id)) continue;
    taskById.set(task.id, task);
    uniqueTasks.push(task);
  }

  const childrenByParent = new Map<string, TaskSummary[]>();
  for (const task of uniqueTasks) {
    const parentId = task.parent_id?.trim();
    if (!parentId || parentId === task.id || !taskById.has(parentId)) continue;
    const list = childrenByParent.get(parentId) ?? [];
    list.push(task);
    childrenByParent.set(parentId, list);
  }
  for (const list of childrenByParent.values()) {
    list.sort(compareTaskOrder);
  }

  const hiddenDepsByTaskId = new Map<string, string[]>();
  const edgeMap = new Map<string, WorkflowEdge>();

  const registerEdge = (edge: WorkflowEdge): void => {
    const existing = edgeMap.get(edge.id);
    if (!existing) {
      edgeMap.set(edge.id, edge);
      return;
    }
    if (
      existing.kind === "dep_chain" &&
      edge.kind === "dep_chain" &&
      existing.satisfied !== undefined &&
      edge.satisfied !== undefined
    ) {
      existing.satisfied = existing.satisfied && edge.satisfied;
      const target = taskById.get(existing.to);
      existing.active =
        existing.satisfied && Boolean(target && isActiveStatus(target.status));
    }
  };

  // 1. Causal & rework edges from parent_id
  for (const task of uniqueTasks) {
    const parentId = task.parent_id?.trim();
    if (!parentId || parentId === task.id || !taskById.has(parentId)) continue;

    const kind: WorkflowEdgeKind = detectRework(task, taskById)
      ? "rework"
      : "causal";
    const active = isActiveStatus(task.status);
    registerEdge({
      id: `${kind}:${parentId}->${task.id}`,
      from: parentId,
      to: task.id,
      kind,
      active,
      path: "",
      labelX: 0,
      labelY: 0,
    });
  }

  // 2. Dependency edges (dep_task / dep_chain) and hiddenDeps tracking
  for (const task of uniqueTasks) {
    if (!task.depends_on || task.depends_on.length === 0) continue;

    const seenDeps = new Set<string>();
    const hiddenDeps: string[] = [];
    const chainMode = task.depends_mode === "chain";

    for (const rawDepId of task.depends_on) {
      const depId = rawDepId.trim();
      if (!depId || depId === task.id || seenDeps.has(depId)) continue;
      seenDeps.add(depId);

      const depTask = taskById.get(depId);
      if (!depTask) {
        hiddenDeps.push(depId);
        continue;
      }

      if (chainMode) {
        const leaves = resolveChainFrontier(depId, childrenByParent);
        const satisfied = isChainDependencySatisfied(
          depId,
          taskById,
          childrenByParent
        );
        const active = satisfied && isActiveStatus(task.status);

        for (const leafId of leaves) {
          if (leafId === task.id) continue;
          registerEdge({
            id: `dep_chain:${leafId}->${task.id}`,
            from: leafId,
            to: task.id,
            kind: "dep_chain",
            rootDepId: depId,
            satisfied,
            active,
            path: "",
            labelX: 0,
            labelY: 0,
          });
        }
      } else {
        const satisfied = depTask.status === "completed";
        const active = satisfied && isActiveStatus(task.status);
        registerEdge({
          id: `dep_task:${depId}->${task.id}`,
          from: depId,
          to: task.id,
          kind: "dep_task",
          rootDepId: depId,
          satisfied,
          active,
          path: "",
          labelX: 0,
          labelY: 0,
        });
      }
    }

    if (hiddenDeps.length > 0) {
      hiddenDepsByTaskId.set(task.id, hiddenDeps);
    }
  }

  // 3. Build nodes with exact heights and edge port flags
  const edges = Array.from(edgeMap.values());
  const inCount = new Map<string, number>();
  const outCount = new Map<string, number>();
  const activeInCount = new Map<string, number>();
  const activeOutCount = new Map<string, number>();

  for (const edge of edges) {
    outCount.set(edge.from, (outCount.get(edge.from) ?? 0) + 1);
    inCount.set(edge.to, (inCount.get(edge.to) ?? 0) + 1);
    if (edge.active) {
      activeOutCount.set(edge.from, (activeOutCount.get(edge.from) ?? 0) + 1);
      activeInCount.set(edge.to, (activeInCount.get(edge.to) ?? 0) + 1);
    }
  }

  const nodes: WorkflowNode[] = [];
  const nodeById = new Map<string, WorkflowNode>();

  for (const task of uniqueTasks) {
    const hiddenDeps = hiddenDepsByTaskId.get(task.id) ?? [];
    const height = hasNodeAlertStrip(task, hiddenDeps)
      ? NODE_HEIGHT_WITH_ALERT
      : NODE_HEIGHT_BASE;
    const groupId = task.task_group_id?.trim() || null;
    const node: WorkflowNode = {
      id: task.id,
      task,
      groupId,
      x: 0,
      y: 0,
      width: NODE_WIDTH,
      height,
      layer: 0,
      hiddenDeps,
      hasInEdges: (inCount.get(task.id) ?? 0) > 0,
      hasOutEdges: (outCount.get(task.id) ?? 0) > 0,
      hasActiveIn: (activeInCount.get(task.id) ?? 0) > 0,
      hasActiveOut: (activeOutCount.get(task.id) ?? 0) > 0,
    };
    nodes.push(node);
    nodeById.set(node.id, node);
  }

  // 4. Cluster tasks by TaskGroupSummary + synthetic fallbacks + Standalone
  const tasksByGroup = new Map<string, TaskSummary[]>();
  const standaloneTasks: TaskSummary[] = [];

  for (const task of uniqueTasks) {
    const gid = task.task_group_id?.trim();
    if (gid) {
      const list = tasksByGroup.get(gid) ?? [];
      list.push(task);
      tasksByGroup.set(gid, list);
    } else {
      standaloneTasks.push(task);
    }
  }

  const includeEmptyGroups =
    options.includeEmptyGroups ?? !(options.hasActiveFilter ?? false);

  const clusters: WorkflowCluster[] = [];
  const knownGroupIds = new Set<string>();

  for (const group of groups) {
    if (!group.id || knownGroupIds.has(group.id)) continue;
    knownGroupIds.add(group.id);
    const items = tasksByGroup.get(group.id) ?? [];
    if (items.length === 0 && !includeEmptyGroups) continue;
    clusters.push({
      id: group.id,
      group,
      isStandalone: false,
      title: group.title || `Task Group ${group.id}`,
      projectName: group.project_name || items[0]?.project_name,
      taskIds: items.map((t) => t.id),
    });
  }

  const unknownGroupIds = Array.from(tasksByGroup.keys())
    .filter((gid) => !knownGroupIds.has(gid))
    .sort((a, b) => a.localeCompare(b));

  for (const gid of unknownGroupIds) {
    const items = tasksByGroup.get(gid) ?? [];
    const synthetic = buildSyntheticGroup(gid, items);
    clusters.push({
      id: gid,
      group: synthetic,
      isStandalone: false,
      title: synthetic.title,
      projectName: synthetic.project_name,
      taskIds: items.map((t) => t.id),
    });
  }

  if (standaloneTasks.length > 0) {
    clusters.push({
      id: STANDALONE_FRAME_ID,
      group: null,
      isStandalone: true,
      title: STANDALONE_FRAME_TITLE,
      projectName: undefined,
      taskIds: standaloneTasks.map((t) => t.id),
    });
  }

  // 5. Sort frames deterministically
  const sortMeta = new Map<
    string,
    ReturnType<typeof getClusterSortMetrics>
  >();
  for (const cluster of clusters) {
    sortMeta.set(cluster.id, getClusterSortMetrics(cluster, taskById));
  }

  clusters.sort((a, b) => {
    const ma = sortMeta.get(a.id)!;
    const mb = sortMeta.get(b.id)!;
    if (ma.isStandalone !== mb.isStandalone) {
      return ma.isStandalone ? 1 : -1;
    }
    if (ma.needsAttention !== mb.needsAttention) {
      return ma.needsAttention ? -1 : 1;
    }
    if (ma.hasActive !== mb.hasActive) {
      return ma.hasActive ? -1 : 1;
    }
    if (ma.updatedAt !== mb.updatedAt) {
      return mb.updatedAt - ma.updatedAt;
    }
    return a.id.localeCompare(b.id);
  });

  return { nodes, nodeById, edges, clusters };
}

/**
 * Pool Adjacent Violators (isotonic regression) solver that keeps nodes in a
 * column as close as possible to their desired vertical centers while
 * guaranteeing at least `ROW_GAP` separation between consecutive nodes.
 */
function resolveLayerCenters(
  items: ReadonlyArray<{ desiredCenterY: number; height: number }>,
  rowGap: number
): number[] {
  const n = items.length;
  if (n === 0) return [];
  if (n === 1) return [items[0].desiredCenterY];

  const offsets = new Array<number>(n);
  offsets[0] = 0;
  for (let i = 1; i < n; i++) {
    offsets[i] =
      offsets[i - 1] + (items[i - 1].height + items[i].height) / 2 + rowGap;
  }

  const blocks: Array<{
    start: number;
    end: number;
    sumZ: number;
    count: number;
  }> = [];

  for (let i = 0; i < n; i++) {
    const z = items[i].desiredCenterY - offsets[i];
    blocks.push({ start: i, end: i, sumZ: z, count: 1 });
    while (blocks.length >= 2) {
      const curr = blocks[blocks.length - 1];
      const prev = blocks[blocks.length - 2];
      if (prev.sumZ / prev.count > curr.sumZ / curr.count) {
        prev.end = curr.end;
        prev.sumZ += curr.sumZ;
        prev.count += curr.count;
        blocks.pop();
      } else {
        break;
      }
    }
  }

  const result = new Array<number>(n);
  for (const block of blocks) {
    const avgZ = block.sumZ / block.count;
    for (let i = block.start; i <= block.end; i++) {
      result[i] = avgZ + offsets[i];
    }
  }
  return result;
}

function edgeKindPriority(kind: WorkflowEdgeKind): number {
  switch (kind) {
    case "causal":
      return 0;
    case "rework":
      return 1;
    case "dep_chain":
      return 2;
    case "dep_task":
      return 3;
  }
}

/**
 * Computes an SVG cubic Bézier path and label anchor between `from` and `to`.
 * Applies vertical bypass bowing when a forward edge skips at least one column
 * (`to.layer - from.layer >= 2`) between nearly horizontally aligned nodes
 * (`Math.abs(y1 - y2) < 24`) so edges do not slice across intermediate cards.
 */
export function computeEdgePath(
  from: WorkflowNode,
  to: WorkflowNode,
  isBackEdge = false
): { path: string; labelX: number; labelY: number } {
  const x1 = roundCoord(from.x + from.width);
  const y1 = roundCoord(from.y + from.height / 2);
  const x2 = roundCoord(to.x);
  const y2 = roundCoord(to.y + to.height / 2);

  let cx1: number;
  let cy1: number;
  let cx2: number;
  let cy2: number;

  if (isBackEdge || x2 < x1 - 16) {
    if (Math.abs(y2 - y1) < 80) {
      // Same-row back-edge: arch cleanly above both nodes
      const archY = roundCoord(Math.min(from.y, to.y) - 44);
      cx1 = roundCoord(x1 + 56);
      cy1 = archY;
      cx2 = roundCoord(x2 - 56);
      cy2 = archY;
    } else {
      // Cross-row backward edge (e.g. cross-group dependency)
      const stub = Math.max(48, Math.min(96, Math.abs(y2 - y1) * 0.25));
      const midY = roundCoord((y1 + y2) / 2);
      cx1 = roundCoord(x1 + stub);
      cy1 = midY;
      cx2 = roundCoord(x2 - stub);
      cy2 = midY;
    }
  } else if (to.layer - from.layer >= 2 && Math.abs(y1 - y2) < 24) {
    // Skip-column bypass Bézier bowing vertically above intermediate nodes
    const layerSpan = to.layer - from.layer;
    const bow = Math.min(148, 112 + (layerSpan - 2) * 14);
    const dx = Math.max(60, x2 - x1);
    cx1 = roundCoord(x1 + dx * 0.28);
    cy1 = roundCoord(y1 - bow);
    cx2 = roundCoord(x2 - dx * 0.28);
    cy2 = roundCoord(y2 - bow);
  } else {
    // Standard horizontal-tangent cubic Bézier
    const handle = Math.max(40, Math.min(160, (x2 - x1) * 0.45));
    cx1 = roundCoord(x1 + handle);
    cy1 = y1;
    cx2 = roundCoord(x2 - handle);
    cy2 = y2;
  }

  const labelX = roundCoord(
    0.125 * x1 + 0.375 * cx1 + 0.375 * cx2 + 0.125 * x2
  );
  const labelY = roundCoord(
    0.125 * y1 + 0.375 * cy1 + 0.375 * cy2 + 0.125 * y2
  );

  return {
    path: `M ${x1} ${y1} C ${cx1} ${cy1}, ${cx2} ${cy2}, ${x2} ${y2}`,
    labelX,
    labelY,
  };
}

function layoutCluster(
  cluster: WorkflowCluster,
  nodeById: ReadonlyMap<string, WorkflowNode>,
  allEdges: WorkflowEdge[],
  frameX: number,
  frameY: number
): WorkflowGroupFrame {
  const clusterNodes = cluster.taskIds
    .map((id) => nodeById.get(id))
    .filter((n): n is WorkflowNode => n !== undefined);

  if (clusterNodes.length === 0) {
    return {
      id: cluster.id,
      group: cluster.group,
      isStandalone: cluster.isStandalone,
      title: cluster.title,
      projectName: cluster.projectName,
      x: frameX,
      y: frameY,
      width: GROUP_PAD_X * 2 + NODE_WIDTH,
      height: GROUP_HEADER_H + GROUP_PAD_Y * 2,
      nodeIds: [],
    };
  }

  const clusterNodeSet = new Set(clusterNodes.map((n) => n.id));
  const intraEdges = allEdges.filter(
    (e) =>
      e.from !== e.to &&
      clusterNodeSet.has(e.from) &&
      clusterNodeSet.has(e.to)
  );

  // Build outgoing adjacency for DFS back-edge detection
  const outEdgesByNode = new Map<string, WorkflowEdge[]>();
  const rawInDegree = new Map<string, number>();
  for (const n of clusterNodes) {
    outEdgesByNode.set(n.id, []);
    rawInDegree.set(n.id, 0);
  }
  for (const edge of intraEdges) {
    outEdgesByNode.get(edge.from)!.push(edge);
    rawInDegree.set(edge.to, (rawInDegree.get(edge.to) ?? 0) + 1);
  }
  for (const list of outEdgesByNode.values()) {
    list.sort((a, b) => {
      const kp = edgeKindPriority(a.kind) - edgeKindPriority(b.kind);
      if (kp !== 0) return kp;
      const tb = nodeById.get(b.to)!.task;
      const ta = nodeById.get(a.to)!.task;
      return compareTaskOrder(ta, tb);
    });
  }

  // Prefer natural roots (in-degree 0) first for deterministic cycle breaking
  const dfsOrder = [...clusterNodes].sort((a, b) => {
    const aRoot = (rawInDegree.get(a.id) ?? 0) === 0 ? 0 : 1;
    const bRoot = (rawInDegree.get(b.id) ?? 0) === 0 ? 0 : 1;
    if (aRoot !== bRoot) return aRoot - bRoot;
    return compareTaskOrder(a.task, b.task);
  });

  // 0 = unvisited, 1 = visiting (on stack), 2 = finished
  const color = new Map<string, 0 | 1 | 2>();
  for (const n of clusterNodes) color.set(n.id, 0);

  const dfsCycleBreak = (u: string): void => {
    color.set(u, 1);
    for (const edge of outEdgesByNode.get(u) ?? []) {
      const targetColor = color.get(edge.to) ?? 0;
      if (targetColor === 1) {
        edge.isBackEdge = true;
      } else if (targetColor === 0) {
        dfsCycleBreak(edge.to);
      }
    }
    color.set(u, 2);
  };

  for (const node of dfsOrder) {
    if (color.get(node.id) === 0) {
      dfsCycleBreak(node.id);
    }
  }

  // Longest-path topological layering on the cycle-free DAG edges
  const dagInDegree = new Map<string, number>();
  const dagSuccs = new Map<string, string[]>();
  const dagPreds = new Map<string, string[]>();
  for (const n of clusterNodes) {
    dagInDegree.set(n.id, 0);
    dagSuccs.set(n.id, []);
    dagPreds.set(n.id, []);
    n.layer = 0;
  }

  const seenDagPair = new Set<string>();
  for (const edge of intraEdges) {
    if (edge.isBackEdge) continue;
    const pairKey = `${edge.from}->${edge.to}`;
    if (seenDagPair.has(pairKey)) continue;
    seenDagPair.add(pairKey);
    dagSuccs.get(edge.from)!.push(edge.to);
    dagPreds.get(edge.to)!.push(edge.from);
    dagInDegree.set(edge.to, (dagInDegree.get(edge.to) ?? 0) + 1);
  }

  const queue: string[] = clusterNodes
    .filter((n) => (dagInDegree.get(n.id) ?? 0) === 0)
    .sort((a, b) => compareTaskOrder(a.task, b.task))
    .map((n) => n.id);

  for (let head = 0; head < queue.length; head++) {
    const u = queue[head];
    const uLayer = nodeById.get(u)!.layer;
    for (const v of dagSuccs.get(u) ?? []) {
      const vNode = nodeById.get(v)!;
      if (uLayer + 1 > vNode.layer) {
        vNode.layer = uLayer + 1;
      }
      const nextDeg = (dagInDegree.get(v) ?? 0) - 1;
      dagInDegree.set(v, nextDeg);
      if (nextDeg === 0) {
        queue.push(v);
      }
    }
  }

  // Group nodes by layer
  let maxLayer = 0;
  const layers = new Map<number, WorkflowNode[]>();
  for (const n of clusterNodes) {
    if (n.layer > maxLayer) maxLayer = n.layer;
    const col = layers.get(n.layer) ?? [];
    col.push(n);
    layers.set(n.layer, col);
  }

  // Map every node to its nearest Layer-0 causal ancestor for swimlane height reservation
  const layer0Nodes = [...(layers.get(0) ?? [])].sort((a, b) =>
    compareTaskOrder(a.task, b.task)
  );
  const layer0Set = new Set(layer0Nodes.map((n) => n.id));

  const findLaneOwner = (node: WorkflowNode): string | null => {
    const visited = new Set<string>();
    let cur: WorkflowNode | undefined = node;
    while (cur && !visited.has(cur.id)) {
      visited.add(cur.id);
      if (layer0Set.has(cur.id)) return cur.id;
      const pid = cur.task.parent_id?.trim();
      if (!pid || !clusterNodeSet.has(pid)) break;
      cur = nodeById.get(pid);
    }
    return null;
  };

  // Compute required vertical height for each Layer-0 swimlane across all layers
  const laneLayerHeights = new Map<string, Map<number, number[]>>();
  for (const rootNode of layer0Nodes) {
    laneLayerHeights.set(rootNode.id, new Map());
  }
  for (const node of clusterNodes) {
    const owner = findLaneOwner(node);
    if (!owner) continue;
    const byLayer = laneLayerHeights.get(owner)!;
    const heights = byLayer.get(node.layer) ?? [];
    heights.push(node.height);
    byLayer.set(node.layer, heights);
  }

  const centerYById = new Map<string, number>();

  // Place Layer 0 nodes into non-overlapping swimlanes
  let laneCursorY = 0;
  for (const rootNode of layer0Nodes) {
    const byLayer = laneLayerHeights.get(rootNode.id)!;
    let laneHeight = rootNode.height;
    for (const heights of byLayer.values()) {
      const span =
        heights.reduce((sum, h) => sum + h, 0) +
        ROW_GAP * Math.max(0, heights.length - 1);
      if (span > laneHeight) laneHeight = span;
    }
    centerYById.set(rootNode.id, laneCursorY + laneHeight / 2);
    laneCursorY += laneHeight + ROW_GAP;
  }

  // Propagate Y across layers 1..maxLayer via barycenter + overlap resolution
  for (let layer = 1; layer <= maxLayer; layer++) {
    const colNodes = layers.get(layer) ?? [];
    if (colNodes.length === 0) continue;

    const desiredById = new Map<string, number>();
    for (const node of colNodes) {
      const preds = dagPreds.get(node.id) ?? [];
      const predCenters = preds
        .map((pid) => centerYById.get(pid))
        .filter((cy): cy is number => cy !== undefined);

      if (predCenters.length > 0) {
        const avg =
          predCenters.reduce((sum, v) => sum + v, 0) / predCenters.length;
        desiredById.set(node.id, avg);
      } else {
        desiredById.set(node.id, laneCursorY + node.height / 2);
      }
    }

    colNodes.sort((a, b) => {
      const da = desiredById.get(a.id) ?? 0;
      const db = desiredById.get(b.id) ?? 0;
      if (Math.abs(da - db) > 0.001) return da - db;
      const aCancelled = a.task.status === "cancelled" ? 1 : 0;
      const bCancelled = b.task.status === "cancelled" ? 1 : 0;
      if (aCancelled !== bCancelled) return aCancelled - bCancelled;
      return compareTaskOrder(a.task, b.task);
    });

    const resolved = resolveLayerCenters(
      colNodes.map((n) => ({
        desiredCenterY: desiredById.get(n.id) ?? 0,
        height: n.height,
      })),
      ROW_GAP
    );

    for (let i = 0; i < colNodes.length; i++) {
      centerYById.set(colNodes[i].id, resolved[i]);
    }
  }

  // Normalize vertical coordinates relative to frame top padding
  let minTop = Number.POSITIVE_INFINITY;
  let maxBottom = Number.NEGATIVE_INFINITY;
  for (const node of clusterNodes) {
    const cy = centerYById.get(node.id) ?? node.height / 2;
    const top = cy - node.height / 2;
    const bottom = cy + node.height / 2;
    if (top < minTop) minTop = top;
    if (bottom > maxBottom) maxBottom = bottom;
  }

  const contentTopY = frameY + GROUP_HEADER_H + GROUP_PAD_Y;
  for (const node of clusterNodes) {
    const cy = centerYById.get(node.id) ?? node.height / 2;
    node.x = roundCoord(
      frameX + GROUP_PAD_X + node.layer * (NODE_WIDTH + COL_GAP)
    );
    node.y = roundCoord(cy - node.height / 2 - minTop + contentTopY);
  }

  const frameWidth = roundCoord(
    GROUP_PAD_X * 2 + (maxLayer + 1) * NODE_WIDTH + maxLayer * COL_GAP
  );
  const frameHeight = roundCoord(
    GROUP_HEADER_H + GROUP_PAD_Y * 2 + Math.max(0, maxBottom - minTop)
  );

  return {
    id: cluster.id,
    group: cluster.group,
    isStandalone: cluster.isStandalone,
    title: cluster.title,
    projectName: cluster.projectName,
    x: roundCoord(frameX),
    y: roundCoord(frameY),
    width: frameWidth,
    height: frameHeight,
    nodeIds: clusterNodes.map((n) => n.id),
  };
}

/**
 * Computes a complete, deterministic left-to-right layered workflow DAG layout
 * with stacked Task Group frames, aligned causal chains, centered fan-in nodes,
 * and SVG cubic Bézier edge paths.
 */
export function layoutWorkflowGraph(
  tasks: readonly TaskSummary[],
  groups: readonly TaskGroupSummary[] = [],
  options: WorkflowLayoutOptions = {}
): WorkflowGraphLayout {
  const { nodes, nodeById, edges, clusters } = buildWorkflowGraph(
    tasks,
    groups,
    options
  );

  const frames: WorkflowGroupFrame[] = [];
  let cursorY = CANVAS_PAD;

  for (const cluster of clusters) {
    const frame = layoutCluster(cluster, nodeById, edges, CANVAS_PAD, cursorY);
    frames.push(frame);
    cursorY = roundCoord(cursorY + frame.height + GROUP_GAP);
  }

  // Compute SVG paths for all edges (intra-cluster and cross-group)
  for (const edge of edges) {
    const fromNode = nodeById.get(edge.from);
    const toNode = nodeById.get(edge.to);
    if (!fromNode || !toNode) continue;
    const geom = computeEdgePath(fromNode, toNode, Boolean(edge.isBackEdge));
    edge.path = geom.path;
    edge.labelX = geom.labelX;
    edge.labelY = geom.labelY;
  }

  const bounds: WorkflowGraphBounds =
    frames.length === 0
      ? { minX: 0, minY: 0, maxX: 0, maxY: 0, width: 0, height: 0 }
      : (() => {
          let minX = Number.POSITIVE_INFINITY;
          let minY = Number.POSITIVE_INFINITY;
          let maxX = Number.NEGATIVE_INFINITY;
          let maxY = Number.NEGATIVE_INFINITY;
          for (const frame of frames) {
            if (frame.x < minX) minX = frame.x;
            if (frame.y < minY) minY = frame.y;
            if (frame.x + frame.width > maxX) maxX = frame.x + frame.width;
            if (frame.y + frame.height > maxY) maxY = frame.y + frame.height;
          }
          return {
            minX: roundCoord(minX),
            minY: roundCoord(minY),
            maxX: roundCoord(maxX),
            maxY: roundCoord(maxY),
            width: roundCoord(maxX - minX),
            height: roundCoord(maxY - minY),
          };
        })();

  return { nodes, nodeById, edges, frames, bounds };
}

/**
 * Recursively collects all upstream ancestors and downstream descendants (plus
 * connecting edge IDs) of `nodeId` via separate upstream/downstream BFS passes.
 */
export function computeLineageSet(
  nodeId: string,
  edges: readonly WorkflowEdge[]
): { nodeIds: Set<string>; edgeIds: Set<string> } {
  const nodeIds = new Set<string>();
  const edgeIds = new Set<string>();
  if (!nodeId) {
    return { nodeIds, edgeIds };
  }

  const incoming = new Map<string, WorkflowEdge[]>();
  const outgoing = new Map<string, WorkflowEdge[]>();
  for (const edge of edges) {
    const inList = incoming.get(edge.to) ?? [];
    inList.push(edge);
    incoming.set(edge.to, inList);

    const outList = outgoing.get(edge.from) ?? [];
    outList.push(edge);
    outgoing.set(edge.from, outList);
  }

  nodeIds.add(nodeId);

  // Upstream BFS
  const visitedUp = new Set<string>([nodeId]);
  const upQueue: string[] = [nodeId];
  for (let head = 0; head < upQueue.length; head++) {
    const cur = upQueue[head];
    for (const edge of incoming.get(cur) ?? []) {
      edgeIds.add(edge.id);
      nodeIds.add(edge.from);
      if (!visitedUp.has(edge.from)) {
        visitedUp.add(edge.from);
        upQueue.push(edge.from);
      }
    }
  }

  // Downstream BFS
  const visitedDown = new Set<string>([nodeId]);
  const downQueue: string[] = [nodeId];
  for (let head = 0; head < downQueue.length; head++) {
    const cur = downQueue[head];
    for (const edge of outgoing.get(cur) ?? []) {
      edgeIds.add(edge.id);
      nodeIds.add(edge.to);
      if (!visitedDown.has(edge.to)) {
        visitedDown.add(edge.to);
        downQueue.push(edge.to);
      }
    }
  }

  return { nodeIds, edgeIds };
}

/**
 * Computes a pan/zoom viewport transform fitting `bounds` inside a container of
 * `containerWidth x containerHeight`, clamping scale to
 * `[MIN_WORKFLOW_SCALE, MAX_WORKFLOW_SCALE]` (`[0.01, 1.8]`).
 * Centers the graph when it fits within the available viewport; if even the
 * minimum scale overflows the container, anchors the top-left start of the
 * workflow below the top HUD bar instead of landing in empty space.
 */
export function computeFitViewport(
  bounds: WorkflowGraphBounds,
  containerWidth: number,
  containerHeight: number,
  padding = CANVAS_PAD
): ViewportTransform {
  if (
    containerWidth <= 0 ||
    containerHeight <= 0 ||
    bounds.width <= 0 ||
    bounds.height <= 0
  ) {
    return { x: 0, y: 0, scale: 1 };
  }

  const availW = Math.max(1, containerWidth - padding * 2);
  const availH = Math.max(1, containerHeight - padding * 2);
  const rawScale = Math.min(availW / bounds.width, availH / bounds.height);
  const scale = Math.max(MIN_WORKFLOW_SCALE, Math.min(MAX_WORKFLOW_SCALE, rawScale));
  const roundedScale = Math.round(scale * 10000) / 10000;

  if (rawScale < MIN_WORKFLOW_SCALE) {
    const leftMargin = Math.min(padding, INITIAL_LEFT_MARGIN_PX);
    const topMargin = Math.max(padding, INITIAL_TOP_HUD_CLEARANCE_PX);
    return {
      x: roundCoord(leftMargin - bounds.minX * roundedScale),
      y: roundCoord(topMargin - bounds.minY * roundedScale),
      scale: roundedScale,
    };
  }

  const centerX = bounds.minX + bounds.width / 2;
  const centerY = bounds.minY + bounds.height / 2;

  return {
    x: roundCoord(containerWidth / 2 - centerX * roundedScale),
    y: roundCoord(containerHeight / 2 - centerY * roundedScale),
    scale: roundedScale,
  };
}

/**
 * Computes the initial viewport when opening the workflow graph.
 * Fits and centers the entire graph when it remains readable (>= 50% scale);
 * otherwise anchors the top-left start of the workflow (below the floating top
 * HUD bar) at a comfortable reading scale so large or long workflows never open
 * stranded in the middle of an empty canvas.
 */
export function computeInitialViewport(
  bounds: WorkflowGraphBounds,
  containerWidth: number,
  containerHeight: number,
  padding = CANVAS_PAD
): ViewportTransform {
  if (
    containerWidth <= 0 ||
    containerHeight <= 0 ||
    bounds.width <= 0 ||
    bounds.height <= 0
  ) {
    return { x: 0, y: 0, scale: 1 };
  }

  const availW = Math.max(1, containerWidth - padding * 2);
  const availH = Math.max(1, containerHeight - padding * 2);
  const rawFitScale = Math.min(availW / bounds.width, availH / bounds.height);

  if (rawFitScale >= INITIAL_OVERVIEW_MIN_SCALE) {
    return computeFitViewport(bounds, containerWidth, containerHeight, padding);
  }

  const targetScale =
    containerWidth < INITIAL_MOBILE_BREAKPOINT_PX
      ? INITIAL_MOBILE_SCALE
      : INITIAL_DESKTOP_SCALE;
  const scale = Math.max(MIN_WORKFLOW_SCALE, Math.min(MAX_WORKFLOW_SCALE, targetScale));
  const roundedScale = Math.round(scale * 10000) / 10000;
  const leftMargin = Math.min(padding, INITIAL_LEFT_MARGIN_PX);
  const topMargin = Math.max(padding, INITIAL_TOP_HUD_CLEARANCE_PX);

  return {
    x: roundCoord(leftMargin - bounds.minX * roundedScale),
    y: roundCoord(topMargin - bounds.minY * roundedScale),
    scale: roundedScale,
  };
}
