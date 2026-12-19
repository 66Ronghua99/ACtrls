import React, { useRef, useState } from "react";
import { Map as MapIcon, Minimize2 } from "lucide-react";
import { getTaskStatusTokens } from "./WorkflowNodeCard.js";
import { useTranslation } from "../../../i18n/index.js";
import type {
  ViewportTransform,
  WorkflowGraphBounds,
  WorkflowGroupFrame,
  WorkflowNode,
} from "./workflowTypes.js";

export const MINIMAP_WIDTH = 180;
export const MINIMAP_HEIGHT = 112;
const MINIMAP_PAD = 8;

export interface MiniMapMapping {
  scale: number;
  originX: number;
  originY: number;
  offsetX: number;
  offsetY: number;
  toMiniX: (worldX: number) => number;
  toMiniY: (worldY: number) => number;
  toWorldX: (miniX: number) => number;
  toWorldY: (miniY: number) => number;
}

export function computeMiniMapMapping(bounds: WorkflowGraphBounds): MiniMapMapping {
  const safeW = Math.max(1, bounds.width);
  const safeH = Math.max(1, bounds.height);
  const innerW = MINIMAP_WIDTH - MINIMAP_PAD * 2;
  const innerH = MINIMAP_HEIGHT - MINIMAP_PAD * 2;
  const scale = Math.min(innerW / safeW, innerH / safeH);
  const drawnW = safeW * scale;
  const drawnH = safeH * scale;
  const offsetX = MINIMAP_PAD + (innerW - drawnW) / 2;
  const offsetY = MINIMAP_PAD + (innerH - drawnH) / 2;
  const originX = bounds.minX;
  const originY = bounds.minY;

  return {
    scale,
    originX,
    originY,
    offsetX,
    offsetY,
    toMiniX: (worldX: number) => offsetX + (worldX - originX) * scale,
    toMiniY: (worldY: number) => offsetY + (worldY - originY) * scale,
    toWorldX: (miniX: number) => originX + (miniX - offsetX) / scale,
    toWorldY: (miniY: number) => originY + (miniY - offsetY) / scale,
  };
}

export interface WorkflowMiniMapProps {
  frames: readonly WorkflowGroupFrame[];
  nodes: readonly WorkflowNode[];
  bounds: WorkflowGraphBounds;
  viewport: ViewportTransform;
  containerWidth: number;
  containerHeight: number;
  onPanToWorldPoint: (worldX: number, worldY: number) => void;
  defaultCollapsed?: boolean;
}

export function WorkflowMiniMap({
  frames,
  nodes,
  bounds,
  viewport,
  containerWidth,
  containerHeight,
  onPanToWorldPoint,
  defaultCollapsed,
}: WorkflowMiniMapProps) {
  const { t } = useTranslation();
  const [collapsed, setCollapsed] = useState<boolean>(() => {
    if (typeof defaultCollapsed === "boolean") return defaultCollapsed;
    return typeof window !== "undefined" && window.innerWidth < 768;
  });
  const draggingRef = useRef(false);

  if (bounds.width <= 0 || bounds.height <= 0) {
    return null;
  }

  const mapping = computeMiniMapMapping(bounds);

  const safeScale = Math.max(0.01, viewport.scale);
  const viewWorldX = -viewport.x / safeScale;
  const viewWorldY = -viewport.y / safeScale;
  const viewWorldW = containerWidth / safeScale;
  const viewWorldH = containerHeight / safeScale;

  const viewRectX = mapping.toMiniX(viewWorldX);
  const viewRectY = mapping.toMiniY(viewWorldY);
  const viewRectW = Math.max(8, viewWorldW * mapping.scale);
  const viewRectH = Math.max(8, viewWorldH * mapping.scale);

  const panFromPointer = (e: React.PointerEvent<SVGSVGElement>) => {
    const rect = e.currentTarget.getBoundingClientRect();
    const mx = e.clientX - rect.left;
    const my = e.clientY - rect.top;
    onPanToWorldPoint(mapping.toWorldX(mx), mapping.toWorldY(my));
  };

  const handlePointerDown = (e: React.PointerEvent<SVGSVGElement>) => {
    e.stopPropagation();
    draggingRef.current = true;
    if (typeof e.currentTarget.setPointerCapture === "function") {
      try {
        e.currentTarget.setPointerCapture(e.pointerId);
      } catch {
        // Ignore synthetic events without active pointerId
      }
    }
    panFromPointer(e);
  };

  const handlePointerMove = (e: React.PointerEvent<SVGSVGElement>) => {
    if (!draggingRef.current) return;
    e.stopPropagation();
    panFromPointer(e);
  };

  const handlePointerUp = (e: React.PointerEvent<SVGSVGElement>) => {
    if (!draggingRef.current) return;
    e.stopPropagation();
    draggingRef.current = false;
    if (
      e.type !== "lostpointercapture" &&
      typeof e.currentTarget.releasePointerCapture === "function"
    ) {
      try {
        e.currentTarget.releasePointerCapture(e.pointerId);
      } catch {
        // Ignore if not captured
      }
    }
  };

  if (collapsed) {
    return (
      <div
        data-testid="workflow-minimap"
        data-wf-interactive="true"
        data-wf-no-wheel="true"
        className="absolute bottom-3 right-3 z-30"
      >
        <button
          type="button"
          aria-expanded={false}
          aria-label={t("workflow.minimap.expandAria")}
          onClick={() => setCollapsed(false)}
          className="inline-flex items-center gap-1.5 rounded-xl px-2.5 py-1.5 text-[11px] font-medium cursor-pointer transition hover:brightness-110"
          style={{
            backgroundColor: "var(--wf-hud-bg)",
            border: "1px solid var(--wf-hud-border)",
            color: "var(--wf-text-secondary)",
            backdropFilter: "blur(12px)",
          }}
        >
          <MapIcon aria-hidden="true" className="h-3.5 w-3.5" />
          <span>{t("workflow.minimap.map")}</span>
        </button>
      </div>
    );
  }

  return (
    <div
      data-testid="workflow-minimap"
      data-wf-interactive="true"
      data-wf-no-wheel="true"
      className="absolute bottom-3 right-3 z-30 rounded-xl overflow-hidden"
      style={{
        backgroundColor: "var(--wf-hud-bg)",
        border: "1px solid var(--wf-hud-border)",
        backdropFilter: "blur(12px)",
        boxShadow: "var(--wf-node-shadow)",
      }}
    >
      <div
        className="flex items-center justify-between px-2 py-1 text-[10px] font-medium"
        style={{
          borderBottom: "1px solid var(--wf-hud-border)",
          color: "var(--wf-text-muted)",
        }}
      >
        <span className="inline-flex items-center gap-1">
          <MapIcon aria-hidden="true" className="h-3 w-3" />
          <span>{t("workflow.minimap.overview")}</span>
        </span>
        <button
          type="button"
          aria-expanded={true}
          aria-label={t("workflow.minimap.collapseAria")}
          onClick={() => setCollapsed(true)}
          className="p-0.5 rounded cursor-pointer hover:brightness-125"
          style={{ color: "var(--wf-text-muted)" }}
        >
          <Minimize2 aria-hidden="true" className="h-3 w-3" />
        </button>
      </div>

      <svg
        data-testid="workflow-minimap-svg"
        width={MINIMAP_WIDTH}
        height={MINIMAP_HEIGHT}
        className="block cursor-crosshair select-none touch-none"
        onPointerDown={handlePointerDown}
        onPointerMove={handlePointerMove}
        onPointerUp={handlePointerUp}
        onPointerCancel={handlePointerUp}
        onLostPointerCapture={handlePointerUp}
      >
        {/* Scaled Task Group frames */}
        {frames.map((frame) => (
          <rect
            key={frame.id}
            data-testid={`workflow-minimap-frame-${frame.id}`}
            x={mapping.toMiniX(frame.x)}
            y={mapping.toMiniY(frame.y)}
            width={Math.max(2, frame.width * mapping.scale)}
            height={Math.max(2, frame.height * mapping.scale)}
            rx={3}
            fill="var(--wf-group-bg)"
            stroke={
              frame.group?.status === "pending_approval"
                ? "var(--wf-attention-border)"
                : "var(--wf-group-border)"
            }
            strokeWidth={1}
          />
        ))}

        {/* Status-colored nodes */}
        {nodes.map((node) => {
          const tokens = getTaskStatusTokens(node.task.status);
          return (
            <rect
              key={node.id}
              data-testid={`workflow-minimap-node-${node.id}`}
              x={mapping.toMiniX(node.x)}
              y={mapping.toMiniY(node.y)}
              width={Math.max(3, node.width * mapping.scale)}
              height={Math.max(2, node.height * mapping.scale)}
              rx={1.5}
              fill={tokens.accent}
              opacity={0.92}
            />
          );
        })}

        {/* Live viewport indicator */}
        <rect
          data-testid="workflow-minimap-viewport"
          x={viewRectX}
          y={viewRectY}
          width={viewRectW}
          height={viewRectH}
          rx={2}
          fill="var(--wf-minimap-viewport)"
          stroke="var(--wf-minimap-viewport-border)"
          strokeWidth={1.25}
        />
      </svg>
    </div>
  );
}
