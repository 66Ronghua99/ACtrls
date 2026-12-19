import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  CheckCircle2,
  Crosshair,
  FilterX,
  FolderKanban,
  Layers,
  Maximize2,
  Minus,
  Plus,
} from "lucide-react";
import {
  ActionApproveTaskGroup,
  type SessionSummary,
  type TaskGroupSummary,
  type TaskSummary,
} from "@hydra/protocol";
import { formatContextChips, formatTaskGroupStatus } from "../tasksUtils.js";
import { WorkflowEdgeLayer } from "./WorkflowEdgeLayer.js";
import { WorkflowMiniMap } from "./WorkflowMiniMap.js";
import { WorkflowNodeCard, type WorkflowStatusTokens } from "./WorkflowNodeCard.js";
import { DEFAULT_LOCALE, useTranslation, type Locale } from "../../../i18n/index.js";
import {
  CANVAS_PAD,
  computeFitViewport,
  computeInitialViewport,
  computeLineageSet,
  GROUP_HEADER_H,
  layoutWorkflowGraph,
  MAX_WORKFLOW_SCALE,
  MIN_WORKFLOW_SCALE,
} from "./workflowLayout.js";
import type {
  ViewportTransform,
  WorkflowGraphBounds,
  WorkflowGroupFrame,
  WorkflowNode,
} from "./workflowTypes.js";

const DRAG_CLICK_THRESHOLD_PX = 5;
const DOT_GRID_BASE_PX = 24;
const DEFAULT_CONTAINER_W = 960;
const DEFAULT_CONTAINER_H = 560;

export function clampWorkflowScale(scale: number): number {
  return Math.max(
    MIN_WORKFLOW_SCALE,
    Math.min(MAX_WORKFLOW_SCALE, Math.round(scale * 10000) / 10000)
  );
}

export function zoomViewportAtPoint(
  viewport: ViewportTransform,
  offsetX: number,
  offsetY: number,
  targetScale: number
): ViewportTransform {
  const nextScale = clampWorkflowScale(targetScale);
  if (nextScale === viewport.scale) return viewport;
  const worldX = (offsetX - viewport.x) / viewport.scale;
  const worldY = (offsetY - viewport.y) / viewport.scale;
  return {
    x: Math.round((offsetX - worldX * nextScale) * 100) / 100,
    y: Math.round((offsetY - worldY * nextScale) * 100) / 100,
    scale: nextScale,
  };
}

export interface PinchPoint {
  x: number;
  y: number;
}

export function pinchViewportTransform(
  startViewport: ViewportTransform,
  startP1: PinchPoint,
  startP2: PinchPoint,
  currP1: PinchPoint,
  currP2: PinchPoint
): ViewportTransform {
  const startMidX = (startP1.x + startP2.x) / 2;
  const startMidY = (startP1.y + startP2.y) / 2;
  const currMidX = (currP1.x + currP2.x) / 2;
  const currMidY = (currP1.y + currP2.y) / 2;

  const startDist = Math.hypot(startP2.x - startP1.x, startP2.y - startP1.y);
  const currDist = Math.hypot(currP2.x - currP1.x, currP2.y - currP1.y);

  const nextScale =
    startDist > 0.5 && currDist > 0
      ? clampWorkflowScale(startViewport.scale * (currDist / startDist))
      : startViewport.scale;

  const startWorldX = (startMidX - startViewport.x) / startViewport.scale;
  const startWorldY = (startMidY - startViewport.y) / startViewport.scale;

  return {
    x: Math.round((currMidX - startWorldX * nextScale) * 100) / 100,
    y: Math.round((currMidY - startWorldY * nextScale) * 100) / 100,
    scale: nextScale,
  };
}

export function panViewportToWorldPoint(
  viewport: ViewportTransform,
  worldX: number,
  worldY: number,
  containerWidth: number,
  containerHeight: number
): ViewportTransform {
  return {
    x: Math.round((containerWidth / 2 - worldX * viewport.scale) * 100) / 100,
    y: Math.round((containerHeight / 2 - worldY * viewport.scale) * 100) / 100,
    scale: viewport.scale,
  };
}

export function computeBoundsForFrame(frame: WorkflowGroupFrame): WorkflowGraphBounds {
  return {
    minX: frame.x,
    minY: frame.y,
    maxX: frame.x + frame.width,
    maxY: frame.y + frame.height,
    width: frame.width,
    height: frame.height,
  };
}

export function computeBoundsForNodes(
  nodes: readonly WorkflowNode[]
): WorkflowGraphBounds | null {
  if (nodes.length === 0) return null;
  let minX = Number.POSITIVE_INFINITY;
  let minY = Number.POSITIVE_INFINITY;
  let maxX = Number.NEGATIVE_INFINITY;
  let maxY = Number.NEGATIVE_INFINITY;
  for (const node of nodes) {
    if (node.x < minX) minX = node.x;
    if (node.y < minY) minY = node.y;
    if (node.x + node.width > maxX) maxX = node.x + node.width;
    if (node.y + node.height > maxY) maxY = node.y + node.height;
  }
  return {
    minX,
    minY,
    maxX,
    maxY,
    width: maxX - minX,
    height: maxY - minY,
  };
}

export function getGroupStatusTokens(
  status?: string,
  locale: Locale = DEFAULT_LOCALE
): WorkflowStatusTokens {
  const label = formatTaskGroupStatus(status, locale);
  switch (status) {
    case "active":
      return {
        accent: "var(--wf-done-accent)",
        surface: "var(--wf-done-surface)",
        border: "var(--wf-done-border)",
        glow: "var(--wf-done-glow)",
        label,
      };
    case "pending_approval":
      return {
        accent: "var(--wf-attention-accent)",
        surface: "var(--wf-attention-surface)",
        border: "var(--wf-attention-border)",
        glow: "var(--wf-attention-glow)",
        label,
      };
    case "paused":
      return {
        accent: "var(--wf-attention-accent)",
        surface: "var(--wf-attention-surface)",
        border: "var(--wf-attention-border)",
        glow: "var(--wf-attention-glow)",
        label,
      };
    case "draft":
      return {
        accent: "var(--wf-ready-accent)",
        surface: "var(--wf-ready-surface)",
        border: "var(--wf-ready-border)",
        glow: "var(--wf-ready-glow)",
        label,
      };
    case "archived":
    default:
      return {
        accent: "var(--wf-muted-accent)",
        surface: "var(--wf-muted-surface)",
        border: "var(--wf-muted-border)",
        glow: "var(--wf-muted-glow)",
        label,
      };
  }
}

export interface WorkflowGroupFrameCardProps {
  frame: WorkflowGroupFrame;
  nodeById: ReadonlyMap<string, WorkflowNode>;
  includeProjectBadge?: boolean;
  busyAction?: boolean;
  onFocusFrame: (frame: WorkflowGroupFrame) => void;
  onSignedAction: (action: string, payload: unknown) => void | Promise<void>;
}

export function WorkflowGroupFrameCard({
  frame,
  nodeById,
  includeProjectBadge = false,
  busyAction = false,
  onFocusFrame,
  onSignedAction,
}: WorkflowGroupFrameCardProps) {
  const { t, locale } = useTranslation();
  const group = frame.group;
  const isPendingApproval = group?.status === "pending_approval";
  const statusTokens = getGroupStatusTokens(group?.status, locale);
  const displayTitle =
    frame.isStandalone && frame.title === "Standalone Tasks"
      ? formatTaskGroupStatus("standalone", locale)
      : frame.title;
  const contextChips = formatContextChips(group?.context);

  let total = group?.counts.total ?? 0;
  let completed = group?.counts.completed ?? 0;
  let running = (group?.counts.running ?? 0) + (group?.counts.gate_checking ?? 0);
  let needsYou = group?.counts.needs_you ?? 0;
  let failed = group?.counts.failed ?? 0;

  if (frame.isStandalone || (total === 0 && frame.nodeIds.length > 0)) {
    total = frame.nodeIds.length;
    completed = 0;
    running = 0;
    needsYou = 0;
    failed = 0;
    for (const id of frame.nodeIds) {
      const status = nodeById.get(id)?.task.status;
      if (status === "completed") completed++;
      else if (status === "running" || status === "gate_checking") running++;
      else if (status === "needs_you") needsYou++;
      else if (status === "failed") failed++;
    }
  }

  const pct = total > 0 ? Math.min(100, Math.round((completed / total) * 100)) : 0;
  const progressAccent =
    failed > 0
      ? "var(--wf-failed-accent)"
      : running > 0
      ? "var(--wf-running-accent)"
      : "var(--wf-done-accent)";

  const frameBorder = frame.isStandalone
    ? "1px dashed var(--wf-group-standalone-border)"
    : isPendingApproval
    ? "1px dashed var(--wf-attention-border)"
    : "1px solid var(--wf-group-border)";

  return (
    <div
      data-testid={`workflow-group-frame-${frame.id}`}
      data-group-status={group?.status ?? "standalone"}
      className="absolute rounded-2xl overflow-hidden z-0"
      style={{
        left: frame.x,
        top: frame.y,
        width: frame.width,
        height: frame.height,
        backgroundColor: "var(--wf-group-bg)",
        border: frameBorder,
        backdropFilter: "blur(12px)",
        boxShadow: isPendingApproval
          ? "0 0 24px -6px var(--wf-attention-glow)"
          : undefined,
      }}
    >
      {/* Top 2px rollup progress bar */}
      <div
        aria-hidden="true"
        className="h-[2px] w-full overflow-hidden"
        style={{ backgroundColor: "var(--wf-chip-bg)" }}
      >
        <div
          className="h-full transition-all duration-300"
          style={{
            width: `${pct}%`,
            backgroundColor: progressAccent,
          }}
        />
      </div>

      {/* Header bar */}
      <div
        className="flex items-center justify-between gap-2 px-3.5"
        style={{
          height: GROUP_HEADER_H - 2,
          backgroundColor: "var(--wf-group-header-bg)",
          borderBottom: "1px solid var(--wf-group-border)",
        }}
      >
        <div className="flex items-center gap-2 min-w-0 flex-1 overflow-hidden">
          <span
            aria-hidden="true"
            className={`h-2 w-2 rounded-full shrink-0 ${
              running > 0 || isPendingApproval ? "animate-pulse" : ""
            }`}
            style={{ backgroundColor: statusTokens.accent }}
          />
          <span
            className="text-[12px] font-semibold truncate"
            style={{ color: "var(--wf-text-primary)" }}
            title={displayTitle}
          >
            {displayTitle}
          </span>

          {!frame.isStandalone && group && (
            <>
              <span
                className="font-mono text-[10px] shrink-0"
                style={{ color: "var(--wf-text-muted)" }}
              >
                {group.id}
              </span>
              <span
                className="inline-flex items-center rounded-md px-1.5 py-0.5 text-[10px] font-medium shrink-0"
                style={{
                  backgroundColor: statusTokens.surface,
                  border: `1px solid ${statusTokens.border}`,
                  color: statusTokens.accent,
                }}
              >
                {statusTokens.label}
              </span>
            </>
          )}

          {includeProjectBadge && frame.projectName && (
            <span
              className="inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px] font-medium shrink-0"
              style={{
                backgroundColor: "var(--wf-chip-bg)",
                border: "1px solid var(--wf-chip-border)",
                color: "var(--wf-text-secondary)",
              }}
            >
              <FolderKanban aria-hidden="true" className="h-2.5 w-2.5 shrink-0" />
              <span>{frame.projectName}</span>
            </span>
          )}

          {contextChips.map((chip) => (
            <span
              key={chip.key}
              className="hidden sm:inline-flex items-center rounded px-1.5 py-0.5 font-mono text-[10px] shrink-0 max-w-[180px] truncate"
              style={{
                backgroundColor: "var(--wf-chip-bg)",
                border: "1px solid var(--wf-chip-border)",
                color: "var(--wf-branch-text)",
              }}
              title={`${chip.key}: ${chip.value}`}
            >
              {chip.key}: {chip.value}
            </span>
          ))}
        </div>

        <div className="flex items-center gap-1.5 shrink-0">
          <span
            data-testid={`workflow-group-progress-${frame.id}`}
            className="font-mono text-[10.5px] tabular-nums"
            style={{ color: "var(--wf-text-secondary)" }}
          >
            {completed}/{total}
          </span>

          {running > 0 && (
            <span
              className="rounded px-1.5 py-0.5 text-[10px] font-medium tabular-nums"
              style={{
                backgroundColor: "var(--wf-running-surface)",
                border: "1px solid var(--wf-running-border)",
                color: "var(--wf-running-accent)",
              }}
            >
              {t("workflow.group.runningCount", { count: running })}
            </span>
          )}

          {needsYou > 0 && (
            <span
              className="rounded px-1.5 py-0.5 text-[10px] font-medium tabular-nums"
              style={{
                backgroundColor: "var(--wf-attention-surface)",
                border: "1px solid var(--wf-attention-border)",
                color: "var(--wf-attention-accent)",
              }}
            >
              {t("workflow.group.needsYouCount", { count: needsYou })}
            </span>
          )}

          {failed > 0 && (
            <span
              className="rounded px-1.5 py-0.5 text-[10px] font-medium tabular-nums"
              style={{
                backgroundColor: "var(--wf-failed-surface)",
                border: "1px solid var(--wf-failed-border)",
                color: "var(--wf-failed-accent)",
              }}
            >
              {t("workflow.group.failedCount", { count: failed })}
            </span>
          )}

          {isPendingApproval && group && (
            <button
              type="button"
              data-testid={`workflow-approve-group-${group.id}`}
              data-wf-interactive="true"
              disabled={busyAction}
              onPointerDown={(e) => e.stopPropagation()}
              onClick={(e) => {
                e.stopPropagation();
                void onSignedAction(ActionApproveTaskGroup, {
                  task_group_id: group.id,
                  decision: "approve",
                });
              }}
              className="inline-flex items-center gap-1 rounded-md px-2 py-0.5 text-[10.5px] font-semibold cursor-pointer transition hover:brightness-110 disabled:opacity-40 disabled:cursor-not-allowed"
              style={{
                backgroundColor: "var(--wf-attention-surface)",
                border: "1px solid var(--wf-attention-border)",
                color: "var(--wf-attention-accent)",
              }}
            >
              <CheckCircle2 aria-hidden="true" className="h-3 w-3 shrink-0" />
              <span>{t("tasks.needsYou.approveGroup")}</span>
            </button>
          )}

          <button
            type="button"
            data-testid={`workflow-focus-group-${frame.id}`}
            data-wf-interactive="true"
            onPointerDown={(e) => e.stopPropagation()}
            onClick={(e) => {
              e.stopPropagation();
              onFocusFrame(frame);
            }}
            className="inline-flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[10px] font-medium cursor-pointer transition hover:brightness-110"
            style={{
              backgroundColor: "var(--wf-chip-bg)",
              border: "1px solid var(--wf-chip-border)",
              color: "var(--wf-text-secondary)",
            }}
            title={t("workflow.group.focusTitle", { title: displayTitle })}
          >
            <Crosshair aria-hidden="true" className="h-2.5 w-2.5 shrink-0" />
            <span>{t("workflow.group.focus")}</span>
          </button>
        </div>
      </div>

      {frame.nodeIds.length === 0 && (
        <div
          className="flex items-center justify-center h-[calc(100%-52px)] text-[11px]"
          style={{ color: "var(--wf-text-muted)" }}
        >
          {t("workflow.group.empty")}
        </div>
      )}
    </div>
  );
}

export interface WorkflowGraphPanelProps {
  machineId: string;
  tasks: TaskSummary[];
  groups: TaskGroupSummary[];
  hasActiveFilter: boolean;
  includeProjectBadge?: boolean;
  busyAction?: boolean;
  onSelectTask: (taskId: string) => void;
  onOpenBotSession: (opts: {
    machineId: string;
    agentType: string;
    sessionId: string;
    projectPath: string;
    title: string;
    status?: SessionSummary["status"];
  }) => void;
  onSignedAction: (action: string, payload: unknown) => void | Promise<void>;
  onCreateTask?: () => void;
  onClearFilters?: () => void;
}

interface DragState {
  pointerId: number;
  pointerType: string;
  startClientX: number;
  startClientY: number;
  startViewportX: number;
  startViewportY: number;
  moved: boolean;
  captured: boolean;
}

interface TouchPointerEntry {
  clientX: number;
  clientY: number;
  captured: boolean;
}

interface PinchState {
  pointerIds: [number, number];
  startP1: PinchPoint;
  startP2: PinchPoint;
  startViewport: ViewportTransform;
}

function targetMatchesSelector(target: EventTarget | null, selector: string): boolean {
  if (!target) return false;
  const maybeEl = target as {
    closest?: (sel: string) => Element | null;
    parentElement?: { closest?: (sel: string) => Element | null } | null;
  };
  if (typeof maybeEl.closest === "function") {
    return Boolean(maybeEl.closest(selector));
  }
  if (typeof maybeEl.parentElement?.closest === "function") {
    return Boolean(maybeEl.parentElement.closest(selector));
  }
  return false;
}

export function WorkflowGraphPanel({
  machineId,
  tasks,
  groups,
  hasActiveFilter,
  includeProjectBadge = false,
  busyAction = false,
  onSelectTask,
  onOpenBotSession,
  onSignedAction,
  onCreateTask,
  onClearFilters,
}: WorkflowGraphPanelProps) {
  const { t, locale } = useTranslation();
  const containerRef = useRef<HTMLDivElement | null>(null);
  const [containerSize, setContainerSize] = useState<{ width: number; height: number }>({
    width: DEFAULT_CONTAINER_W,
    height: DEFAULT_CONTAINER_H,
  });
  const [viewport, setViewport] = useState<ViewportTransform>({ x: 0, y: 0, scale: 1 });
  const [hoveredNodeId, setHoveredNodeId] = useState<string | null>(null);
  const [selectedGroupId, setSelectedGroupId] = useState<string>("all");
  const [isDragging, setIsDragging] = useState<boolean>(false);

  const hasAutoFitRef = useRef(false);
  const lastMachineIdRef = useRef(machineId);
  const viewportRef = useRef<ViewportTransform>(viewport);
  viewportRef.current = viewport;
  const dragRef = useRef<DragState | null>(null);
  const activeTouchPointersRef = useRef<Map<number, TouchPointerEntry>>(new Map());
  const pinchRef = useRef<PinchState | null>(null);
  const suppressClickRef = useRef(false);
  const suppressTimerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      if (suppressTimerRef.current !== null) {
        clearTimeout(suppressTimerRef.current);
        suppressTimerRef.current = null;
      }
    };
  }, []);

  const layout = useMemo(
    () => layoutWorkflowGraph(tasks, groups, { hasActiveFilter }),
    [tasks, groups, hasActiveFilter]
  );

  const isEmpty = tasks.length === 0 && layout.frames.length === 0;
  const compactFx = layout.nodes.length > 60;

  const activeNodes = useMemo(
    () =>
      layout.nodes.filter(
        (n) =>
          n.task.status === "running" ||
          n.task.status === "gate_checking" ||
          n.task.status === "needs_you"
      ),
    [layout.nodes]
  );

  const effectiveHoveredNodeId =
    hoveredNodeId && layout.nodeById.has(hoveredNodeId) ? hoveredNodeId : null;

  const lineage = useMemo(() => {
    if (!effectiveHoveredNodeId) return null;
    return computeLineageSet(effectiveHoveredNodeId, layout.edges);
  }, [effectiveHoveredNodeId, layout.edges]);

  const measureContainer = useCallback((): { width: number; height: number } => {
    const el = containerRef.current;
    if (el) {
      const rect = el.getBoundingClientRect();
      if (rect.width > 0 && rect.height > 0) {
        return { width: rect.width, height: rect.height };
      }
    }
    return containerSize;
  }, [containerSize]);

  // Track container resize cleanly
  useEffect(() => {
    const el = containerRef.current;
    if (!el) return;

    const updateSize = () => {
      const rect = el.getBoundingClientRect();
      if (rect.width > 0 && rect.height > 0) {
        setContainerSize((prev) =>
          Math.abs(prev.width - rect.width) < 1 && Math.abs(prev.height - rect.height) < 1
            ? prev
            : { width: rect.width, height: rect.height }
        );
      }
    };

    updateSize();

    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(updateSize);
    observer.observe(el);
    return () => observer.disconnect();
  }, []);

  // Auto-fit once on first mount with non-empty nodes or when machineId changes.
  // Live updates to tasks/groups preserve current { x, y, scale }.
  useEffect(() => {
    if (lastMachineIdRef.current !== machineId) {
      lastMachineIdRef.current = machineId;
      hasAutoFitRef.current = false;
      setSelectedGroupId("all");
      setHoveredNodeId(null);
    }

    if (hasAutoFitRef.current || layout.nodes.length === 0) {
      return;
    }

    const { width, height } = measureContainer();
    if (width <= 0 || height <= 0) return;

    const initial = computeInitialViewport(layout.bounds, width, height, CANVAS_PAD);
    viewportRef.current = initial;
    setViewport(initial);
    hasAutoFitRef.current = true;
  }, [machineId, layout.nodes.length, layout.bounds, measureContainer]);

  // Non-passive wheel & multi-touch/gesture listeners for smooth cursor-anchored & pinch zoom
  useEffect(() => {
    if (isEmpty) return;
    const el = containerRef.current;
    if (!el) return;

    const handleWheel = (e: WheelEvent) => {
      if (targetMatchesSelector(e.target, '[data-wf-no-wheel="true"]')) return;
      e.preventDefault();
      const rect = el.getBoundingClientRect();
      const offsetX = e.clientX - rect.left;
      const offsetY = e.clientY - rect.top;
      const sensitivity = e.ctrlKey ? 0.01 : 0.0015;
      const factor = Math.exp(-e.deltaY * sensitivity);
      setViewport((prev) => {
        const next = zoomViewportAtPoint(prev, offsetX, offsetY, prev.scale * factor);
        viewportRef.current = next;
        return next;
      });
    };

    const handleTouchMove = (e: TouchEvent) => {
      if (e.touches.length < 2) return;
      if (targetMatchesSelector(e.target, '[data-wf-interactive="true"]')) return;
      e.preventDefault();
    };

    const handleGesture = (e: Event) => {
      if (targetMatchesSelector(e.target, '[data-wf-interactive="true"]')) return;
      e.preventDefault();
    };

    el.addEventListener("wheel", handleWheel, { passive: false });
    el.addEventListener("touchmove", handleTouchMove, { passive: false });
    el.addEventListener("gesturestart", handleGesture, { passive: false });
    el.addEventListener("gesturechange", handleGesture, { passive: false });
    return () => {
      el.removeEventListener("wheel", handleWheel);
      el.removeEventListener("touchmove", handleTouchMove);
      el.removeEventListener("gesturestart", handleGesture);
      el.removeEventListener("gesturechange", handleGesture);
    };
  }, [isEmpty]);

  const scheduleClearSuppressClick = useCallback(() => {
    if (suppressTimerRef.current !== null) {
      clearTimeout(suppressTimerRef.current);
      suppressTimerRef.current = null;
    }
    if (typeof window !== "undefined") {
      suppressTimerRef.current = window.setTimeout(() => {
        suppressClickRef.current = false;
        suppressTimerRef.current = null;
      }, 0);
    } else {
      suppressClickRef.current = false;
    }
  }, []);

  const releaseCaptureSafe = useCallback(
    (pointerId: number, captureEl?: HTMLDivElement | null) => {
      const el = captureEl ?? containerRef.current;
      if (el && typeof el.releasePointerCapture === "function") {
        try {
          el.releasePointerCapture(pointerId);
        } catch {
          // Ignore if not captured
        }
      }
    },
    []
  );

  const startPinchFromActiveTouches = useCallback((el: HTMLDivElement) => {
    const entries = Array.from(activeTouchPointersRef.current.entries());
    if (entries.length < 2) return;
    const [[id1, p1], [id2, p2]] = entries;

    if (typeof el.setPointerCapture === "function") {
      for (const [pid, entry] of [
        [id1, p1],
        [id2, p2],
      ] as const) {
        if (!entry.captured) {
          try {
            el.setPointerCapture(pid);
            entry.captured = true;
          } catch {
            // Ignore synthetic events
          }
        }
      }
    }

    dragRef.current = null;
    suppressClickRef.current = true;
    if (suppressTimerRef.current !== null) {
      clearTimeout(suppressTimerRef.current);
      suppressTimerRef.current = null;
    }
    setIsDragging(true);

    const rect = el.getBoundingClientRect();
    pinchRef.current = {
      pointerIds: [id1, id2],
      startP1: { x: p1.clientX - rect.left, y: p1.clientY - rect.top },
      startP2: { x: p2.clientX - rect.left, y: p2.clientY - rect.top },
      startViewport: { ...viewportRef.current },
    };
  }, []);

  const resetDragState = useCallback(() => {
    const el = containerRef.current;
    const drag = dragRef.current;
    if (drag) {
      if (drag.captured) {
        releaseCaptureSafe(drag.pointerId, el);
      }
      dragRef.current = null;
    }
    for (const [pid, entry] of activeTouchPointersRef.current.entries()) {
      if (entry.captured) {
        releaseCaptureSafe(pid, el);
      }
    }
    activeTouchPointersRef.current.clear();
    pinchRef.current = null;
    setIsDragging(false);
    suppressClickRef.current = false;
    if (suppressTimerRef.current !== null) {
      clearTimeout(suppressTimerRef.current);
      suppressTimerRef.current = null;
    }
  }, [releaseCaptureSafe]);

  // Reset drag state if the graph transitions to empty mid-drag
  useEffect(() => {
    if (isEmpty) {
      resetDragState();
    }
  }, [isEmpty, resetDragState]);

  const endDragForPointer = useCallback(
    (pointerId: number, releaseCapture: boolean, captureEl?: HTMLDivElement | null) => {
      const el = captureEl ?? containerRef.current;
      const touchEntry = activeTouchPointersRef.current.get(pointerId);
      if (touchEntry) {
        if (touchEntry.captured && releaseCapture) {
          releaseCaptureSafe(pointerId, el);
        }
        activeTouchPointersRef.current.delete(pointerId);
      }

      const pinch = pinchRef.current;
      if (pinch && (pinch.pointerIds[0] === pointerId || pinch.pointerIds[1] === pointerId)) {
        pinchRef.current = null;
        if (activeTouchPointersRef.current.size >= 2 && el) {
          startPinchFromActiveTouches(el);
          return;
        }
        if (activeTouchPointersRef.current.size === 1) {
          const [[remId, remEntry]] = Array.from(activeTouchPointersRef.current.entries());
          dragRef.current = {
            pointerId: remId,
            pointerType: "touch",
            startClientX: remEntry.clientX,
            startClientY: remEntry.clientY,
            startViewportX: viewportRef.current.x,
            startViewportY: viewportRef.current.y,
            moved: true,
            captured: remEntry.captured,
          };
          suppressClickRef.current = true;
          return;
        }
        dragRef.current = null;
        setIsDragging(false);
        scheduleClearSuppressClick();
        return;
      }

      const drag = dragRef.current;
      if (!drag || drag.pointerId !== pointerId) return;
      if (drag.captured && releaseCapture && !touchEntry) {
        releaseCaptureSafe(pointerId, el);
      }
      dragRef.current = null;
      if (drag.moved) {
        setIsDragging(false);
        scheduleClearSuppressClick();
      }
    },
    [releaseCaptureSafe, scheduleClearSuppressClick, startPinchFromActiveTouches]
  );

  // Fallback for uncaptured pointer gestures released outside the canvas
  useEffect(() => {
    if (isEmpty || typeof window === "undefined") return;

    const handleWindowPointerEnd = (e: PointerEvent) => {
      endDragForPointer(e.pointerId, true);
    };

    window.addEventListener("pointerup", handleWindowPointerEnd);
    window.addEventListener("pointercancel", handleWindowPointerEnd);
    return () => {
      window.removeEventListener("pointerup", handleWindowPointerEnd);
      window.removeEventListener("pointercancel", handleWindowPointerEnd);
    };
  }, [isEmpty, endDragForPointer]);

  const fitBounds = useCallback(
    (bounds: WorkflowGraphBounds) => {
      const { width, height } = measureContainer();
      const fitted = computeFitViewport(bounds, width, height, CANVAS_PAD);
      viewportRef.current = fitted;
      setViewport(fitted);
      hasAutoFitRef.current = true;
    },
    [measureContainer]
  );

  const handleFitView = useCallback(() => {
    if (layout.bounds.width <= 0 || layout.bounds.height <= 0) return;
    setSelectedGroupId("all");
    fitBounds(layout.bounds);
  }, [fitBounds, layout.bounds]);

  const handleFocusFrame = useCallback(
    (frame: WorkflowGroupFrame) => {
      setSelectedGroupId(frame.id);
      fitBounds(computeBoundsForFrame(frame));
    },
    [fitBounds]
  );

  const handleFocusGroupSelect = useCallback(
    (groupId: string) => {
      setSelectedGroupId(groupId);
      if (groupId === "all") {
        if (layout.bounds.width > 0 && layout.bounds.height > 0) {
          fitBounds(layout.bounds);
        }
        return;
      }
      const target = layout.frames.find((f) => f.id === groupId);
      if (target) {
        fitBounds(computeBoundsForFrame(target));
      }
    },
    [fitBounds, layout.bounds, layout.frames]
  );

  const handleFocusActive = useCallback(() => {
    const bounds = computeBoundsForNodes(activeNodes);
    if (!bounds) return;
    fitBounds(bounds);
  }, [activeNodes, fitBounds]);

  const handleZoomBy = useCallback(
    (factor: number) => {
      const { width, height } = measureContainer();
      setViewport((prev) => {
        const next = zoomViewportAtPoint(prev, width / 2, height / 2, prev.scale * factor);
        viewportRef.current = next;
        return next;
      });
    },
    [measureContainer]
  );

  const handleResetZoom = useCallback(() => {
    const { width, height } = measureContainer();
    setViewport((prev) => {
      const next = zoomViewportAtPoint(prev, width / 2, height / 2, 1);
      viewportRef.current = next;
      return next;
    });
  }, [measureContainer]);

  const handlePanToWorldPoint = useCallback(
    (worldX: number, worldY: number) => {
      const { width, height } = measureContainer();
      setViewport((prev) => {
        const next = panViewportToWorldPoint(prev, worldX, worldY, width, height);
        viewportRef.current = next;
        return next;
      });
    },
    [measureContainer]
  );

  const handlePointerDown = (e: React.PointerEvent<HTMLDivElement>) => {
    if (e.button !== 0 && e.pointerType === "mouse") return;
    if (targetMatchesSelector(e.target, '[data-wf-interactive="true"]')) return;

    if (e.pointerType === "touch") {
      if (activeTouchPointersRef.current.has(e.pointerId)) return;
      if (dragRef.current && dragRef.current.pointerType !== "touch") return;

      const startedOnNode = targetMatchesSelector(e.target, "[data-node-id]");
      const willPinch = activeTouchPointersRef.current.size >= 1;
      let captured = false;
      if ((willPinch || !startedOnNode) && typeof e.currentTarget.setPointerCapture === "function") {
        try {
          e.currentTarget.setPointerCapture(e.pointerId);
          captured = true;
        } catch {
          // Ignore synthetic events
        }
      }

      activeTouchPointersRef.current.set(e.pointerId, {
        clientX: e.clientX,
        clientY: e.clientY,
        captured,
      });

      if (activeTouchPointersRef.current.size >= 2) {
        if (!pinchRef.current) {
          startPinchFromActiveTouches(e.currentTarget);
        }
        return;
      }

      suppressClickRef.current = false;
      if (suppressTimerRef.current !== null) {
        clearTimeout(suppressTimerRef.current);
        suppressTimerRef.current = null;
      }
      dragRef.current = {
        pointerId: e.pointerId,
        pointerType: "touch",
        startClientX: e.clientX,
        startClientY: e.clientY,
        startViewportX: viewportRef.current.x,
        startViewportY: viewportRef.current.y,
        moved: false,
        captured,
      };
      return;
    }

    if (dragRef.current || pinchRef.current) return;

    suppressClickRef.current = false;
    if (suppressTimerRef.current !== null) {
      clearTimeout(suppressTimerRef.current);
      suppressTimerRef.current = null;
    }
    const startedOnNode = targetMatchesSelector(e.target, "[data-node-id]");
    let captured = false;
    if (!startedOnNode && typeof e.currentTarget.setPointerCapture === "function") {
      try {
        e.currentTarget.setPointerCapture(e.pointerId);
        captured = true;
      } catch {
        // Ignore synthetic events
      }
    }

    dragRef.current = {
      pointerId: e.pointerId,
      pointerType: e.pointerType,
      startClientX: e.clientX,
      startClientY: e.clientY,
      startViewportX: viewportRef.current.x,
      startViewportY: viewportRef.current.y,
      moved: false,
      captured,
    };
  };

  const handlePointerMove = (e: React.PointerEvent<HTMLDivElement>) => {
    const touchEntry = activeTouchPointersRef.current.get(e.pointerId);
    if (touchEntry) {
      touchEntry.clientX = e.clientX;
      touchEntry.clientY = e.clientY;
    }

    const pinch = pinchRef.current;
    if (pinch) {
      if (e.pointerId !== pinch.pointerIds[0] && e.pointerId !== pinch.pointerIds[1]) return;
      const p1 = activeTouchPointersRef.current.get(pinch.pointerIds[0]);
      const p2 = activeTouchPointersRef.current.get(pinch.pointerIds[1]);
      if (!p1 || !p2) return;
      const rect = e.currentTarget.getBoundingClientRect();
      const next = pinchViewportTransform(
        pinch.startViewport,
        pinch.startP1,
        pinch.startP2,
        { x: p1.clientX - rect.left, y: p1.clientY - rect.top },
        { x: p2.clientX - rect.left, y: p2.clientY - rect.top }
      );
      viewportRef.current = next;
      setViewport(next);
      return;
    }

    const drag = dragRef.current;
    if (!drag || drag.pointerId !== e.pointerId) return;

    const dx = e.clientX - drag.startClientX;
    const dy = e.clientY - drag.startClientY;

    if (!drag.moved) {
      if (Math.hypot(dx, dy) < DRAG_CLICK_THRESHOLD_PX) return;
      drag.moved = true;
      suppressClickRef.current = true;
      setIsDragging(true);
      if (!drag.captured && typeof e.currentTarget.setPointerCapture === "function") {
        try {
          e.currentTarget.setPointerCapture(e.pointerId);
          drag.captured = true;
          if (touchEntry) touchEntry.captured = true;
        } catch {
          // Ignore synthetic events
        }
      }
    }

    const next: ViewportTransform = {
      ...viewportRef.current,
      x: Math.round((drag.startViewportX + dx) * 100) / 100,
      y: Math.round((drag.startViewportY + dy) * 100) / 100,
    };
    viewportRef.current = next;
    setViewport(next);
  };

  const finishDrag = (e: React.PointerEvent<HTMLDivElement>) => {
    endDragForPointer(
      e.pointerId,
      e.type !== "lostpointercapture",
      e.currentTarget
    );
  };

  const shouldSuppressClick = useCallback(() => {
    if (suppressClickRef.current) {
      suppressClickRef.current = false;
      return true;
    }
    return false;
  }, []);

  const gridStep = Math.max(8, DOT_GRID_BASE_PX * viewport.scale);
  const canvasStyle: React.CSSProperties = {
    backgroundColor: "var(--wf-canvas-bg)",
    backgroundImage:
      "radial-gradient(circle, var(--wf-canvas-dot) 1.25px, transparent 1.25px), var(--wf-canvas-ambient)",
    backgroundSize: `${gridStep}px ${gridStep}px, 100% 100%`,
    backgroundPosition: `${viewport.x}px ${viewport.y}px, 0 0`,
    cursor: isDragging ? "grabbing" : "grab",
  };

  const svgWidth = Math.max(1, layout.bounds.maxX + CANVAS_PAD);
  const svgHeight = Math.max(1, layout.bounds.maxY + CANVAS_PAD);
  const zoomPct = Math.round(viewport.scale * 100);
  const effectiveSelectedGroup =
    selectedGroupId === "all" || layout.frames.some((f) => f.id === selectedGroupId)
      ? selectedGroupId
      : "all";

  return (
    <div
      ref={containerRef}
      data-testid="workflow-graph-panel"
      onPointerDown={isEmpty ? undefined : handlePointerDown}
      onPointerMove={isEmpty ? undefined : handlePointerMove}
      onPointerUp={isEmpty ? undefined : finishDrag}
      onPointerCancel={isEmpty ? undefined : finishDrag}
      onLostPointerCapture={isEmpty ? undefined : finishDrag}
      className={`relative w-full h-full min-h-[420px] rounded-2xl overflow-hidden ${
        isEmpty ? "flex items-center justify-center p-6" : "select-none touch-none"
      }`}
      style={{
        ...canvasStyle,
        cursor: isEmpty ? "default" : canvasStyle.cursor,
        border: "1px solid var(--wf-hud-border)",
      }}
    >
      {isEmpty ? (
        <div
          data-testid="workflow-empty-state"
          className="max-w-sm w-full rounded-2xl p-6 text-center space-y-3"
          style={{
            backgroundColor: "var(--wf-hud-bg)",
            border: "1px solid var(--wf-hud-border)",
            backdropFilter: "blur(12px)",
            boxShadow: "var(--wf-node-shadow)",
          }}
        >
          <div
            className="mx-auto h-10 w-10 rounded-xl flex items-center justify-center"
            style={{
              backgroundColor: "var(--wf-type-pill-bg)",
              color: "var(--wf-type-pill-text)",
            }}
          >
            <Layers aria-hidden="true" className="h-5 w-5" />
          </div>

          <div className="space-y-1">
            <h3
              className="text-sm font-semibold"
              style={{ color: "var(--wf-text-primary)" }}
            >
              {hasActiveFilter ? t("workflow.empty.filteredTitle") : t("workflow.empty.title")}
            </h3>
            <p className="text-xs leading-relaxed" style={{ color: "var(--wf-text-secondary)" }}>
              {hasActiveFilter ? t("workflow.empty.filteredDesc") : t("workflow.empty.desc")}
            </p>
          </div>

          <div className="pt-1 flex items-center justify-center gap-2">
            {hasActiveFilter && onClearFilters && (
              <button
                type="button"
                data-testid="workflow-empty-clear-filters"
                onClick={onClearFilters}
                className="inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-medium cursor-pointer transition hover:brightness-110"
                style={{
                  backgroundColor: "var(--wf-chip-bg)",
                  border: "1px solid var(--wf-chip-border)",
                  color: "var(--wf-text-primary)",
                }}
              >
                <FilterX aria-hidden="true" className="h-3.5 w-3.5" />
                <span>{t("workflow.empty.clearFilters")}</span>
              </button>
            )}
            {!hasActiveFilter && onCreateTask && (
              <button
                type="button"
                data-testid="workflow-empty-new-task"
                onClick={onCreateTask}
                className="inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-medium cursor-pointer transition hover:brightness-110"
                style={{
                  backgroundColor: "var(--wf-running-surface)",
                  border: "1px solid var(--wf-running-border)",
                  color: "var(--wf-running-accent)",
                }}
              >
                <Plus aria-hidden="true" className="h-3.5 w-3.5" />
                <span>{t("workflow.empty.newTask")}</span>
              </button>
            )}
          </div>
        </div>
      ) : (
        <>
          {/* Top-left floating bar: Focus Group selector + edge legend */}
          <div
            data-testid="workflow-top-bar"
            data-wf-interactive="true"
            data-wf-no-wheel="true"
            className="absolute top-3 left-3 z-30 flex flex-wrap items-center gap-2 rounded-xl px-2.5 py-1.5 max-w-[calc(100%-24px)]"
            style={{
              backgroundColor: "var(--wf-hud-bg)",
              border: "1px solid var(--wf-hud-border)",
              backdropFilter: "blur(12px)",
            }}
          >
            <label className="inline-flex items-center gap-1.5 text-[11px]" style={{ color: "var(--wf-text-secondary)" }}>
              <Layers aria-hidden="true" className="h-3.5 w-3.5 shrink-0" />
              <select
                aria-label={t("workflow.topBar.focusGroupAria")}
                data-testid="workflow-focus-group-select"
                value={effectiveSelectedGroup}
                onChange={(e) => handleFocusGroupSelect(e.target.value)}
                className="rounded-md px-1.5 py-0.5 text-[11px] font-medium focus:outline-none max-w-[200px] truncate cursor-pointer"
                style={{
                  backgroundColor: "var(--wf-chip-bg)",
                  border: "1px solid var(--wf-chip-border)",
                  color: "var(--wf-text-primary)",
                }}
              >
                <option value="all">{t("workflow.topBar.allGroups")}</option>
                {layout.frames.map((frame) => {
                  const optTitle =
                    frame.isStandalone && frame.title === "Standalone Tasks"
                      ? formatTaskGroupStatus("standalone", locale)
                      : frame.title;
                  return (
                    <option key={frame.id} value={frame.id}>
                      {optTitle} ({frame.nodeIds.length})
                    </option>
                  );
                })}
              </select>
            </label>

            <span
              aria-hidden="true"
              className="h-3.5 w-px hidden sm:inline-block"
              style={{ backgroundColor: "var(--wf-hud-border)" }}
            />

            <div
              data-testid="workflow-edge-legend"
              className="hidden sm:flex items-center gap-2.5 text-[10.5px] font-medium"
              style={{ color: "var(--wf-text-secondary)" }}
            >
              <span className="inline-flex items-center gap-1">
                <span style={{ color: "var(--wf-edge-causal-active)" }}>━</span>
                <span>{t("workflow.legend.flow")}</span>
              </span>
              <span className="inline-flex items-center gap-1">
                <span style={{ color: "var(--wf-edge-rework)" }}>↻</span>
                <span>{t("workflow.legend.rework")}</span>
              </span>
              <span className="inline-flex items-center gap-1">
                <span style={{ color: "var(--wf-edge-dep)" }}>╌</span>
                <span>{t("workflow.legend.depChain")}</span>
              </span>
            </div>
          </div>

          {/* Transformed DAG world layer */}
          <div
            data-testid="workflow-canvas-world"
            className="absolute top-0 left-0 origin-top-left"
            style={{
              transform: `translate3d(${viewport.x}px, ${viewport.y}px, 0) scale(${viewport.scale})`,
              willChange: isDragging ? "transform" : undefined,
            }}
          >
            {/* Layer 1: Task Group glass frames */}
            {layout.frames.map((frame) => (
              <WorkflowGroupFrameCard
                key={frame.id}
                frame={frame}
                nodeById={layout.nodeById}
                includeProjectBadge={includeProjectBadge}
                busyAction={busyAction}
                onFocusFrame={handleFocusFrame}
                onSignedAction={onSignedAction}
              />
            ))}

            {/* Layer 2: Semantic SVG edges */}
            <WorkflowEdgeLayer
              edges={layout.edges}
              nodeById={layout.nodeById}
              width={svgWidth}
              height={svgHeight}
              hasSpotlight={Boolean(lineage)}
              highlightedEdgeIds={lineage?.edgeIds ?? null}
              compactFx={compactFx}
            />

            {/* Layer 3: Task node cards */}
            <div className="relative z-20">
              {layout.nodes.map((node) => {
                const isHighlighted = Boolean(lineage?.nodeIds.has(node.id));
                const isDimmed = Boolean(lineage && !isHighlighted);
                return (
                  <WorkflowNodeCard
                    key={node.id}
                    node={node}
                    machineId={machineId}
                    dimmed={isDimmed}
                    highlighted={isHighlighted}
                    compactFx={compactFx}
                    onSelectTask={onSelectTask}
                    onOpenBotSession={onOpenBotSession}
                    onHoverChange={setHoveredNodeId}
                    shouldSuppressClick={shouldSuppressClick}
                  />
                );
              })}
            </div>
          </div>

          {/* Bottom-left floating Control Dock */}
          <div
            data-testid="workflow-control-dock"
            data-wf-interactive="true"
            data-wf-no-wheel="true"
            className="absolute bottom-3 left-3 z-30 flex items-center gap-1 rounded-xl px-1.5 py-1"
            style={{
              backgroundColor: "var(--wf-hud-bg)",
              border: "1px solid var(--wf-hud-border)",
              backdropFilter: "blur(12px)",
            }}
          >
            <button
              type="button"
              aria-label={t("workflow.dock.zoomOut")}
              onClick={() => handleZoomBy(1 / 1.2)}
              className="h-7 w-7 inline-flex items-center justify-center rounded-lg cursor-pointer transition hover:brightness-125"
              style={{ color: "var(--wf-text-secondary)" }}
              title={t("workflow.dock.zoomOut")}
            >
              <Minus aria-hidden="true" className="h-3.5 w-3.5" />
            </button>

            <button
              type="button"
              aria-label={t("workflow.dock.resetZoom")}
              onClick={handleResetZoom}
              className="h-7 px-1.5 inline-flex items-center justify-center rounded-lg font-mono text-[11px] tabular-nums cursor-pointer transition hover:brightness-125"
              style={{ color: "var(--wf-text-primary)" }}
              title={t("workflow.dock.resetZoom")}
            >
              {zoomPct}%
            </button>

            <button
              type="button"
              aria-label={t("workflow.dock.zoomIn")}
              onClick={() => handleZoomBy(1.2)}
              className="h-7 w-7 inline-flex items-center justify-center rounded-lg cursor-pointer transition hover:brightness-125"
              style={{ color: "var(--wf-text-secondary)" }}
              title={t("workflow.dock.zoomIn")}
            >
              <Plus aria-hidden="true" className="h-3.5 w-3.5" />
            </button>

            <span
              aria-hidden="true"
              className="h-4 w-px mx-0.5"
              style={{ backgroundColor: "var(--wf-hud-border)" }}
            />

            <button
              type="button"
              data-testid="workflow-fit-view-btn"
              onClick={handleFitView}
              className="h-7 px-2 inline-flex items-center gap-1 rounded-lg text-[11px] font-medium cursor-pointer transition hover:brightness-110"
              style={{
                backgroundColor: "var(--wf-chip-bg)",
                border: "1px solid var(--wf-chip-border)",
                color: "var(--wf-text-primary)",
              }}
            >
              <Maximize2 aria-hidden="true" className="h-3 w-3 shrink-0" />
              <span>{t("workflow.dock.fitView")}</span>
            </button>

            <button
              type="button"
              data-testid="workflow-focus-active-btn"
              disabled={activeNodes.length === 0}
              onClick={handleFocusActive}
              className="h-7 px-2 inline-flex items-center gap-1 rounded-lg text-[11px] font-medium cursor-pointer transition hover:brightness-110 disabled:opacity-40 disabled:cursor-not-allowed"
              style={{
                backgroundColor:
                  activeNodes.length > 0
                    ? "var(--wf-running-surface)"
                    : "var(--wf-chip-bg)",
                border: `1px solid ${
                  activeNodes.length > 0
                    ? "var(--wf-running-border)"
                    : "var(--wf-chip-border)"
                }`,
                color:
                  activeNodes.length > 0
                    ? "var(--wf-running-accent)"
                    : "var(--wf-text-muted)",
              }}
            >
              <Crosshair aria-hidden="true" className="h-3 w-3 shrink-0" />
              <span>{t("workflow.dock.focusActive")}</span>
            </button>
          </div>

          {/* Bottom-right floating MiniMap */}
          <WorkflowMiniMap
            frames={layout.frames}
            nodes={layout.nodes}
            bounds={layout.bounds}
            viewport={viewport}
            containerWidth={containerSize.width}
            containerHeight={containerSize.height}
            onPanToWorldPoint={handlePanToWorldPoint}
          />
        </>
      )}
    </div>
  );
}
