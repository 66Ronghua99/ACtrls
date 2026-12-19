import React, { useId } from "react";
import type { WorkflowEdge, WorkflowNode } from "./workflowTypes.js";
import { useTranslation } from "../../../i18n/index.js";

export interface WorkflowEdgeLayerProps {
  edges: readonly WorkflowEdge[];
  nodeById: ReadonlyMap<string, WorkflowNode>;
  width: number;
  height: number;
  hasSpotlight?: boolean;
  highlightedEdgeIds?: ReadonlySet<string> | null;
  compactFx?: boolean;
}

function edgeRenderPriority(
  edge: WorkflowEdge,
  isHighlighted: boolean
): number {
  if (isHighlighted) return 3;
  if (edge.active) return 2;
  if (edge.kind === "rework") return 1;
  return 0;
}

function renderEdgeLabelPill(opts: {
  x: number;
  y: number;
  text: string;
  color: string;
  pillWidth: number;
  testId?: string;
}) {
  const { x, y, text, color, pillWidth, testId } = opts;
  const pillHeight = 18;
  return (
    <g
      data-testid={testId}
      transform={`translate(${x}, ${y})`}
    >
      <rect
        x={-pillWidth / 2}
        y={-pillHeight / 2}
        width={pillWidth}
        height={pillHeight}
        rx={9}
        fill="var(--wf-edge-label-bg)"
        stroke={color}
        strokeWidth={1}
      />
      <text
        x={0}
        y={0.5}
        textAnchor="middle"
        dominantBaseline="central"
        fill={color}
        fontSize={10}
        fontWeight={600}
        fontFamily="ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace"
      >
        {text}
      </text>
    </g>
  );
}

export function WorkflowEdgeLayer({
  edges,
  nodeById,
  width,
  height,
  hasSpotlight = false,
  highlightedEdgeIds = null,
  compactFx = false,
}: WorkflowEdgeLayerProps) {
  const { t } = useTranslation();
  const rawId = useId();
  const scopeId = rawId.replace(/[^a-zA-Z0-9_-]/g, "");

  const markerCausal = `wf-arrow-causal-${scopeId}`;
  const markerCausalActive = `wf-arrow-causal-active-${scopeId}`;
  const markerDone = `wf-arrow-done-${scopeId}`;
  const markerRework = `wf-arrow-rework-${scopeId}`;
  const markerDepStart = `wf-dep-start-${scopeId}`;
  const markerDepStartSat = `wf-dep-start-sat-${scopeId}`;
  const markerDepEnd = `wf-dep-end-${scopeId}`;
  const markerDepEndSat = `wf-dep-end-sat-${scopeId}`;
  const glowFilterId = `wf-edge-glow-${scopeId}`;

  const sortedEdges = [...edges]
    .filter((edge) => edge.path.length > 0)
    .sort((a, b) => {
      const aHi = Boolean(hasSpotlight && highlightedEdgeIds?.has(a.id));
      const bHi = Boolean(hasSpotlight && highlightedEdgeIds?.has(b.id));
      return edgeRenderPriority(a, aHi) - edgeRenderPriority(b, bHi);
    });

  return (
    <svg
      data-testid="workflow-edge-layer"
      aria-hidden="true"
      width={Math.max(1, width)}
      height={Math.max(1, height)}
      className="pointer-events-none absolute top-0 left-0 z-10"
      style={{ overflow: "visible" }}
    >
      <defs>
        <marker
          id={markerCausal}
          viewBox="0 0 10 10"
          refX="8.5"
          refY="5"
          markerWidth="6.5"
          markerHeight="6.5"
          orient="auto-start-reverse"
        >
          <path d="M 0 1.2 L 9 5 L 0 8.8 z" fill="var(--wf-edge-causal)" />
        </marker>

        <marker
          id={markerCausalActive}
          viewBox="0 0 10 10"
          refX="8.5"
          refY="5"
          markerWidth="7"
          markerHeight="7"
          orient="auto-start-reverse"
        >
          <path d="M 0 1.2 L 9 5 L 0 8.8 z" fill="var(--wf-edge-causal-active)" />
        </marker>

        <marker
          id={markerDone}
          viewBox="0 0 10 10"
          refX="8.5"
          refY="5"
          markerWidth="6.5"
          markerHeight="6.5"
          orient="auto-start-reverse"
        >
          <path d="M 0 1.2 L 9 5 L 0 8.8 z" fill="var(--wf-edge-causal-done)" />
        </marker>

        <marker
          id={markerRework}
          viewBox="0 0 10 10"
          refX="8.5"
          refY="5"
          markerWidth="7"
          markerHeight="7"
          orient="auto-start-reverse"
        >
          <path d="M 0 1.2 L 9 5 L 0 8.8 z" fill="var(--wf-edge-rework)" />
        </marker>

        <marker
          id={markerDepStart}
          viewBox="0 0 10 10"
          refX="5"
          refY="5"
          markerWidth="6"
          markerHeight="6"
          orient="auto"
        >
          <path d="M 5 1 L 9 5 L 5 9 L 1 5 z" fill="var(--wf-edge-dep)" />
        </marker>

        <marker
          id={markerDepStartSat}
          viewBox="0 0 10 10"
          refX="5"
          refY="5"
          markerWidth="6"
          markerHeight="6"
          orient="auto"
        >
          <path d="M 5 1 L 9 5 L 5 9 L 1 5 z" fill="var(--wf-edge-dep-satisfied)" />
        </marker>

        <marker
          id={markerDepEnd}
          viewBox="0 0 10 10"
          refX="8"
          refY="5"
          markerWidth="6.5"
          markerHeight="6.5"
          orient="auto"
        >
          <path
            d="M 1.5 1.5 L 8 5 L 1.5 8.5"
            fill="none"
            stroke="var(--wf-edge-dep)"
            strokeWidth="1.8"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
        </marker>

        <marker
          id={markerDepEndSat}
          viewBox="0 0 10 10"
          refX="8"
          refY="5"
          markerWidth="6.5"
          markerHeight="6.5"
          orient="auto"
        >
          <path
            d="M 1.5 1.5 L 8 5 L 1.5 8.5"
            fill="none"
            stroke="var(--wf-edge-dep-satisfied)"
            strokeWidth="1.8"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
        </marker>

        <filter
          id={glowFilterId}
          filterUnits="userSpaceOnUse"
          x={-64}
          y={-160}
          width={Math.max(1, width) + 128}
          height={Math.max(1, height) + 224}
        >
          <feGaussianBlur stdDeviation="2.2" result="blur" />
          <feMerge>
            <feMergeNode in="blur" />
            <feMergeNode in="SourceGraphic" />
          </feMerge>
        </filter>
      </defs>

      {sortedEdges.map((edge) => {
        const isHighlighted = Boolean(hasSpotlight && highlightedEdgeIds?.has(edge.id));
        const isDimmed = Boolean(hasSpotlight && !isHighlighted);
        const fromNode = nodeById.get(edge.from);
        const toNode = nodeById.get(edge.to);

        let stroke = "var(--wf-edge-causal)";
        let strokeWidth = 2;
        let strokeDasharray: string | undefined;
        let markerStart: string | undefined;
        let markerEnd: string | undefined = `url(#${markerCausal})`;
        let flowColor = "var(--wf-edge-causal-active)";

        if (edge.kind === "causal") {
          const bothDone =
            fromNode?.task.status === "completed" &&
            toNode?.task.status === "completed";
          if (edge.active) {
            stroke = "var(--wf-edge-causal-active)";
            markerEnd = `url(#${markerCausalActive})`;
            flowColor = "var(--wf-edge-causal-active)";
          } else if (bothDone) {
            stroke = "var(--wf-edge-causal-done)";
            markerEnd = `url(#${markerDone})`;
          }
        } else if (edge.kind === "rework") {
          stroke = "var(--wf-edge-rework)";
          markerEnd = `url(#${markerRework})`;
          flowColor = "var(--wf-edge-rework)";
        } else {
          // dep_task or dep_chain
          strokeWidth = 1.75;
          strokeDasharray = "6 4";
          const sat = Boolean(edge.satisfied);
          stroke = sat ? "var(--wf-edge-dep-satisfied)" : "var(--wf-edge-dep)";
          markerStart = sat
            ? `url(#${markerDepStartSat})`
            : `url(#${markerDepStart})`;
          markerEnd = sat
            ? `url(#${markerDepEndSat})`
            : `url(#${markerDepEnd})`;
          flowColor = sat
            ? "var(--wf-edge-dep-satisfied)"
            : "var(--wf-edge-causal-active)";
        }

        const applyGlow = edge.active || (!compactFx && isHighlighted);

        return (
          <g
            key={edge.id}
            data-testid={`workflow-edge-${edge.kind}`}
            data-edge-id={edge.id}
            data-edge-kind={edge.kind}
            data-edge-active={edge.active ? "true" : "false"}
            style={{
              opacity: isDimmed ? 0.22 : 1,
              transition: "opacity 150ms ease",
            }}
          >
            <path
              d={edge.path}
              fill="none"
              stroke={stroke}
              strokeWidth={isHighlighted ? strokeWidth + 0.5 : strokeWidth}
              strokeDasharray={strokeDasharray}
              strokeLinecap="round"
              markerStart={markerStart}
              markerEnd={markerEnd}
              filter={applyGlow ? `url(#${glowFilterId})` : undefined}
              opacity={edge.active && edge.kind === "causal" ? 0.45 : 1}
            />

            {edge.active && (
              <path
                data-testid={`workflow-edge-flow-${edge.id}`}
                d={edge.path}
                fill="none"
                stroke={flowColor}
                strokeWidth={strokeWidth + 0.35}
                strokeDasharray="8 16"
                strokeLinecap="round"
                className="wf-edge-flow"
              />
            )}

            {edge.kind === "rework" &&
              renderEdgeLabelPill({
                x: edge.labelX,
                y: edge.labelY,
                text: t("workflow.edge.rework"),
                color: "var(--wf-edge-rework)",
                pillWidth: 64,
                testId: `workflow-edge-label-${edge.id}`,
              })}

            {edge.kind === "dep_chain" &&
              renderEdgeLabelPill({
                x: edge.labelX,
                y: edge.labelY,
                text: t("workflow.edge.chain"),
                color: edge.satisfied
                  ? "var(--wf-edge-dep-satisfied)"
                  : "var(--wf-edge-dep)",
                pillWidth: 44,
                testId: `workflow-edge-label-${edge.id}`,
              })}

            {edge.kind === "dep_task" &&
              isHighlighted &&
              renderEdgeLabelPill({
                x: edge.labelX,
                y: edge.labelY,
                text: t("workflow.edge.dep"),
                color: edge.satisfied
                  ? "var(--wf-edge-dep-satisfied)"
                  : "var(--wf-edge-dep)",
                pillWidth: 34,
                testId: `workflow-edge-label-${edge.id}`,
              })}
          </g>
        );
      })}
    </svg>
  );
}
