import React from "react";
import {
  AlertTriangle,
  Bot,
  CheckCircle2,
  Clock,
  GitBranch,
  Lock,
  User,
  XCircle,
} from "lucide-react";
import type { SessionSummary, TaskStatus } from "@hydra/protocol";
import { AgentIcon } from "../../AgentBadge.js";
import { formatWaitingReason, type WaitingReasonMeta } from "../../TaskDetailDrawer.js";
import { formatTaskStatus } from "../tasksUtils.js";
import type { WorkflowNode } from "./workflowTypes.js";
import { DEFAULT_LOCALE, useTranslation, type Locale } from "../../../i18n/index.js";

export interface WorkflowStatusTokens {
  accent: string;
  surface: string;
  border: string;
  glow: string;
  label: string;
}

export function getTaskStatusTokens(
  status: TaskStatus,
  locale: Locale = DEFAULT_LOCALE
): WorkflowStatusTokens {
  const label = formatTaskStatus(status, locale);
  switch (status) {
    case "running":
    case "gate_checking":
      return {
        accent: "var(--wf-running-accent)",
        surface: "var(--wf-running-surface)",
        border: "var(--wf-running-border)",
        glow: "var(--wf-running-glow)",
        label,
      };
    case "needs_you":
    case "pending_approval":
      return {
        accent: "var(--wf-attention-accent)",
        surface: "var(--wf-attention-surface)",
        border: "var(--wf-attention-border)",
        glow: "var(--wf-attention-glow)",
        label,
      };
    case "completed":
      return {
        accent: "var(--wf-done-accent)",
        surface: "var(--wf-done-surface)",
        border: "var(--wf-done-border)",
        glow: "var(--wf-done-glow)",
        label,
      };
    case "ready":
      return {
        accent: "var(--wf-ready-accent)",
        surface: "var(--wf-ready-surface)",
        border: "var(--wf-ready-border)",
        glow: "var(--wf-ready-glow)",
        label,
      };
    case "failed":
      return {
        accent: "var(--wf-failed-accent)",
        surface: "var(--wf-failed-surface)",
        border: "var(--wf-failed-border)",
        glow: "var(--wf-failed-glow)",
        label,
      };
    case "staged":
    case "cancelled":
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

function getWaitingTokens(kind: WaitingReasonMeta["kind"]): {
  surface: string;
  border: string;
  accent: string;
} {
  switch (kind) {
    case "lock":
      return {
        surface: "var(--wf-attention-surface)",
        border: "var(--wf-attention-border)",
        accent: "var(--wf-attention-accent)",
      };
    case "deps":
      return {
        surface: "var(--wf-ready-surface)",
        border: "var(--wf-ready-border)",
        accent: "var(--wf-ready-accent)",
      };
    case "group":
      return {
        surface: "var(--wf-running-surface)",
        border: "var(--wf-running-border)",
        accent: "var(--wf-running-accent)",
      };
    default:
      return {
        surface: "var(--wf-muted-surface)",
        border: "var(--wf-muted-border)",
        accent: "var(--wf-text-secondary)",
      };
  }
}

function renderStatusGlyph(status: TaskStatus, accent: string): React.ReactNode {
  if (status === "running" || status === "gate_checking") {
    return (
      <span
        aria-hidden="true"
        className="h-1.5 w-1.5 rounded-full animate-pulse shrink-0"
        style={{ backgroundColor: accent }}
      />
    );
  }
  if (status === "completed") {
    return <CheckCircle2 aria-hidden="true" className="h-3 w-3 shrink-0" />;
  }
  if (status === "failed") {
    return <XCircle aria-hidden="true" className="h-3 w-3 shrink-0" />;
  }
  if (status === "needs_you" || status === "pending_approval") {
    return <AlertTriangle aria-hidden="true" className="h-3 w-3 shrink-0" />;
  }
  if (status === "ready") {
    return <Clock aria-hidden="true" className="h-3 w-3 shrink-0" />;
  }
  return (
    <span
      aria-hidden="true"
      className="h-1.5 w-1.5 rounded-full shrink-0"
      style={{ backgroundColor: accent }}
    />
  );
}

export interface WorkflowNodeCardProps {
  node: WorkflowNode;
  machineId: string;
  dimmed?: boolean;
  highlighted?: boolean;
  compactFx?: boolean;
  onSelectTask: (taskId: string) => void;
  onOpenBotSession: (opts: {
    machineId: string;
    agentType: string;
    sessionId: string;
    projectPath: string;
    title: string;
    status?: SessionSummary["status"];
  }) => void;
  onHoverChange?: (nodeId: string | null) => void;
  shouldSuppressClick?: () => boolean;
}

export function WorkflowNodeCard({
  node,
  machineId,
  dimmed = false,
  highlighted = false,
  compactFx = false,
  onSelectTask,
  onOpenBotSession,
  onHoverChange,
  shouldSuppressClick,
}: WorkflowNodeCardProps) {
  const { t, locale } = useTranslation();
  const { task } = node;
  const tokens = getTaskStatusTokens(task.status, locale);
  const isRunning = task.status === "running" || task.status === "gate_checking";
  const isAttention = task.status === "needs_you" || task.status === "pending_approval";
  const showHalo = isRunning || isAttention;
  const showLiveJump = Boolean(task.active_session_id) && isRunning;
  const botLabel = task.assigned_bot_id || task.target_bot_id;
  const isHumanFinish = task.type === "finish" && !botLabel;

  const waiting = task.status === "ready" ? formatWaitingReason(task.waiting_reason, locale) : null;
  const showNeedsYouStrip = !waiting && ((task.open_ask_count ?? 0) > 0 || task.status === "needs_you");
  const showHiddenDepsStrip = !waiting && !showNeedsYouStrip && node.hiddenDeps.length > 0;

  const handleCardClick = () => {
    if (shouldSuppressClick?.()) return;
    onSelectTask(task.id);
  };

  const handleCardKeyDown = (e: React.KeyboardEvent<HTMLDivElement>) => {
    if (e.target !== e.currentTarget) return;
    if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      onSelectTask(task.id);
    }
  };

  const handleLiveClick = (e: React.MouseEvent<HTMLButtonElement>) => {
    e.stopPropagation();
    if (task.assigned_cli && task.active_session_id) {
      onOpenBotSession({
        machineId,
        agentType: task.assigned_cli,
        sessionId: task.active_session_id,
        projectPath: task.project_root,
        title: task.title || task.id,
        status: "running",
      });
      return;
    }
    onSelectTask(task.id);
  };

  const borderColor =
    highlighted || showHalo ? tokens.border : "var(--wf-node-border)";
  const boxShadow = highlighted
    ? `0 0 0 1px ${tokens.border}, var(--wf-node-shadow)`
    : "var(--wf-node-shadow)";

  return (
    <div
      data-testid={`workflow-node-${task.id}`}
      data-node-id={task.id}
      data-node-status={task.status}
      role="button"
      tabIndex={0}
      aria-label={`${task.title} (${tokens.label})`}
      onClick={handleCardClick}
      onKeyDown={handleCardKeyDown}
      onMouseEnter={() => onHoverChange?.(task.id)}
      onMouseLeave={() => onHoverChange?.(null)}
      onFocus={() => onHoverChange?.(task.id)}
      onBlur={() => onHoverChange?.(null)}
      className="group absolute select-none cursor-pointer focus:outline-none"
      style={{
        left: node.x,
        top: node.y,
        width: node.width,
        height: node.height,
        opacity: dimmed ? 0.28 : 1,
        transition: "opacity 150ms ease",
      }}
    >
      {/* Outer glow halo for running / gate_checking / needs_you / pending_approval */}
      {showHalo && (
        <div
          aria-hidden="true"
          data-testid={`workflow-node-halo-${task.id}`}
          className={`pointer-events-none absolute -inset-[3px] rounded-[15px] ${
            compactFx ? "" : "wf-node-halo wf-pulse-halo"
          }`}
          style={{
            border: `1px solid ${tokens.border}`,
            boxShadow: compactFx ? "none" : `0 0 18px 2px ${tokens.glow}`,
            opacity: compactFx ? "var(--wf-glow-opacity)" : undefined,
          }}
        />
      )}

      {/* Left port socket */}
      {node.hasInEdges && (
        <span
          aria-hidden="true"
          data-testid={`workflow-port-in-${task.id}`}
          data-port-active={node.hasActiveIn ? "true" : "false"}
          className="pointer-events-none absolute top-1/2 -left-1 -translate-y-1/2 h-2 w-2 rounded-full z-10"
          style={{
            backgroundColor: node.hasActiveIn
              ? "var(--wf-edge-causal-active)"
              : "var(--wf-port-fill)",
            border: `1.5px solid ${
              node.hasActiveIn
                ? "var(--wf-edge-causal-active)"
                : "var(--wf-port-stroke)"
            }`,
            boxShadow:
              node.hasActiveIn && !compactFx
                ? "0 0 6px var(--wf-running-glow)"
                : undefined,
          }}
        />
      )}

      {/* Right port socket */}
      {node.hasOutEdges && (
        <span
          aria-hidden="true"
          data-testid={`workflow-port-out-${task.id}`}
          data-port-active={node.hasActiveOut ? "true" : "false"}
          className="pointer-events-none absolute top-1/2 -right-1 -translate-y-1/2 h-2 w-2 rounded-full z-10"
          style={{
            backgroundColor: node.hasActiveOut
              ? "var(--wf-edge-causal-active)"
              : "var(--wf-port-fill)",
            border: `1.5px solid ${
              node.hasActiveOut
                ? "var(--wf-edge-causal-active)"
                : "var(--wf-port-stroke)"
            }`,
            boxShadow:
              node.hasActiveOut && !compactFx
                ? "0 0 6px var(--wf-running-glow)"
                : undefined,
          }}
        />
      )}

      {/* Main clipped node card surface */}
      <div
        className="relative h-full w-full overflow-hidden rounded-xl bg-[var(--wf-node-bg)] group-hover:bg-[var(--wf-node-bg-hover)] flex flex-col justify-between pl-3.5 pr-2.5 py-2"
        style={{
          border: `1px solid ${borderColor}`,
          boxShadow,
          transition:
            "background-color 150ms ease, border-color 150ms ease, box-shadow 150ms ease",
        }}
      >
        {/* Left 3px status accent rail */}
        <span
          aria-hidden="true"
          data-testid={`workflow-node-rail-${task.id}`}
          className="pointer-events-none absolute inset-y-0 left-0 w-[3px]"
          style={{ backgroundColor: tokens.accent }}
        />

        {/* Header row: task.type pill + status badge */}
        <div className="flex items-center justify-between gap-1.5 min-w-0">
          <span
            className="inline-flex items-center rounded px-1.5 py-0.5 font-mono text-[10px] font-medium truncate max-w-[138px]"
            style={{
              backgroundColor: "var(--wf-type-pill-bg)",
              color: "var(--wf-type-pill-text)",
            }}
            title={task.type}
          >
            {task.type}
          </span>
          <span
            data-testid={`workflow-status-badge-${task.id}`}
            className="inline-flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[10px] font-medium shrink-0"
            style={{
              backgroundColor: tokens.surface,
              border: `1px solid ${tokens.border}`,
              color: tokens.accent,
            }}
          >
            {renderStatusGlyph(task.status, tokens.accent)}
            <span>{tokens.label}</span>
          </span>
        </div>

        {/* Title row */}
        <div
          className="text-[12px] font-medium leading-[1.35] line-clamp-2 my-0.5"
          style={{ color: "var(--wf-text-primary)" }}
          title={`${task.title} (${task.id})`}
        >
          {task.title}
        </div>

        {/* Footer row: Bot/Human badge, branch chip, and direct Live jump */}
        <div className="flex items-center justify-between gap-1.5 min-w-0">
          <div className="flex items-center gap-1.5 min-w-0 flex-1">
            {isHumanFinish ? (
              <span
                data-testid={`workflow-human-badge-${task.id}`}
                className="inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px] font-medium shrink-0"
                style={{
                  backgroundColor: "var(--wf-attention-surface)",
                  border: "1px solid var(--wf-attention-border)",
                  color: "var(--wf-attention-accent)",
                }}
              >
                <User aria-hidden="true" className="h-2.5 w-2.5 shrink-0" />
                <span>{t("workflow.node.human")}</span>
              </span>
            ) : (
              <span
                data-testid={`workflow-bot-badge-${task.id}`}
                className="inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px] font-medium min-w-0 max-w-[120px] truncate"
                style={{
                  backgroundColor: "var(--wf-chip-bg)",
                  border: "1px solid var(--wf-chip-border)",
                  color: "var(--wf-text-secondary)",
                }}
                title={botLabel || t("workflow.node.pendingBot")}
              >
                {task.assigned_cli ? (
                  <AgentIcon agent={task.assigned_cli} size="xs" decorative />
                ) : (
                  <Bot aria-hidden="true" className="h-2.5 w-2.5 shrink-0" />
                )}
                <span className="truncate">{botLabel || t("workflow.node.pendingBot")}</span>
              </span>
            )}

            {task.branch_name && (
              <span
                className="inline-flex items-center gap-1 rounded px-1.5 py-0.5 font-mono text-[9.5px] min-w-0 truncate"
                style={{
                  backgroundColor: "var(--wf-chip-bg)",
                  border: "1px solid var(--wf-chip-border)",
                  color: "var(--wf-branch-text)",
                }}
                title={task.branch_name}
              >
                <GitBranch aria-hidden="true" className="h-2.5 w-2.5 shrink-0" />
                <span className="truncate">{task.branch_name}</span>
              </span>
            )}
          </div>

          {showLiveJump && (
            <button
              type="button"
              data-testid={`workflow-live-btn-${task.id}`}
              data-wf-interactive="true"
              onPointerDown={(e) => e.stopPropagation()}
              onClick={handleLiveClick}
              className="inline-flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[10px] font-semibold shrink-0 cursor-pointer hover:brightness-110 transition"
              style={{
                backgroundColor: "var(--wf-running-surface)",
                border: "1px solid var(--wf-running-border)",
                color: "var(--wf-running-accent)",
              }}
              title={t("workflow.node.liveTitle")}
            >
              <span>{t("workflow.node.live")}</span>
            </button>
          )}
        </div>

        {/* Conditional bottom alert strip */}
        {waiting && (
          <div
            data-testid={`workflow-waiting-pill-${task.id}`}
            className="mt-1 inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px] font-medium truncate"
            style={{
              backgroundColor: getWaitingTokens(waiting.kind).surface,
              border: `1px solid ${getWaitingTokens(waiting.kind).border}`,
              color: getWaitingTokens(waiting.kind).accent,
            }}
            title={waiting.label}
          >
            {waiting.kind === "lock" ? (
              <Lock aria-hidden="true" className="h-2.5 w-2.5 shrink-0" />
            ) : (
              <Clock aria-hidden="true" className="h-2.5 w-2.5 shrink-0" />
            )}
            <span className="truncate">{waiting.label}</span>
          </div>
        )}

        {showNeedsYouStrip && (
          <div
            data-testid={`workflow-attention-strip-${task.id}`}
            className="mt-1 inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px] font-medium truncate"
            style={{
              backgroundColor: "var(--wf-attention-surface)",
              border: "1px solid var(--wf-attention-border)",
              color: "var(--wf-attention-accent)",
            }}
          >
            <AlertTriangle aria-hidden="true" className="h-2.5 w-2.5 shrink-0" />
            <span className="truncate">{t("workflow.node.needsYouStrip")}</span>
          </div>
        )}

        {showHiddenDepsStrip && (
          <div
            data-testid={`workflow-hidden-deps-${task.id}`}
            className="mt-1 inline-flex items-center gap-1 rounded px-1.5 py-0.5 font-mono text-[9.5px] truncate"
            style={{
              backgroundColor: "var(--wf-chip-bg)",
              border: "1px solid var(--wf-chip-border)",
              color: "var(--wf-text-muted)",
            }}
            title={t("workflow.node.hiddenDeps", { deps: node.hiddenDeps.join(", ") })}
          >
            <span className="truncate">
              {t("workflow.node.hiddenDeps", { deps: node.hiddenDeps.join(", ") })}
            </span>
          </div>
        )}
      </div>
    </div>
  );
}
