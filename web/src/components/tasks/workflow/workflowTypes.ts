import type { TaskGroupSummary, TaskSummary } from "@actrls/protocol";

export type WorkflowEdgeKind = "causal" | "rework" | "dep_task" | "dep_chain";

export interface WorkflowNode {
  id: string;
  task: TaskSummary;
  groupId: string | null;
  x: number;
  y: number;
  width: number;
  height: number;
  layer: number;
  hiddenDeps: string[];
  hasInEdges: boolean;
  hasOutEdges: boolean;
  hasActiveIn: boolean;
  hasActiveOut: boolean;
}

export interface WorkflowEdge {
  id: string;
  from: string;
  to: string;
  kind: WorkflowEdgeKind;
  rootDepId?: string;
  satisfied?: boolean;
  active: boolean;
  isBackEdge?: boolean;
  path: string;
  labelX: number;
  labelY: number;
}

export interface WorkflowGroupFrame {
  id: string;
  group: TaskGroupSummary | null;
  isStandalone: boolean;
  title: string;
  projectName?: string;
  x: number;
  y: number;
  width: number;
  height: number;
  nodeIds: string[];
}

export interface WorkflowGraphBounds {
  minX: number;
  minY: number;
  maxX: number;
  maxY: number;
  width: number;
  height: number;
}

export interface WorkflowGraphLayout {
  nodes: WorkflowNode[];
  nodeById: Map<string, WorkflowNode>;
  edges: WorkflowEdge[];
  frames: WorkflowGroupFrame[];
  bounds: WorkflowGraphBounds;
}

export interface ViewportTransform {
  x: number;
  y: number;
  scale: number;
}

export interface WorkflowLayoutOptions {
  /**
   * When true, Task Groups with zero visible tasks are omitted from frames.
   */
  hasActiveFilter?: boolean;
  /**
   * Explicitly control whether Task Groups with zero visible tasks are emitted.
   * Defaults to `!hasActiveFilter`.
   */
  includeEmptyGroups?: boolean;
}

export interface WorkflowCluster {
  id: string;
  group: TaskGroupSummary | null;
  isStandalone: boolean;
  title: string;
  projectName?: string;
  taskIds: string[];
}

export interface WorkflowGraphBuildResult {
  nodes: WorkflowNode[];
  nodeById: Map<string, WorkflowNode>;
  edges: WorkflowEdge[];
  clusters: WorkflowCluster[];
}
