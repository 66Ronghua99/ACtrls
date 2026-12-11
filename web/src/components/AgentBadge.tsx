import React from "react";
import type { SessionSummary } from "@actrls/protocol";

const AGENT_STYLES: Record<string, { label: string; dot: string; badge: string }> = {
  codex: {
    label: "codex",
    dot: "bg-zinc-300",
    badge: "bg-zinc-500/12 text-zinc-300 border-zinc-400/20",
  },
  agy: {
    label: "agy",
    dot: "bg-violet-400",
    badge: "bg-violet-500/12 text-violet-300 border-violet-400/20",
  },
  "kimi-code": {
    label: "kimi",
    dot: "bg-indigo-400",
    badge: "bg-indigo-500/12 text-indigo-300 border-indigo-400/20",
  },
  omp: {
    label: "omp",
    dot: "bg-teal-400",
    badge: "bg-teal-500/12 text-teal-300 border-teal-400/20",
  },
};

const FALLBACK_AGENT = {
  dot: "bg-slate-400",
  badge: "bg-white/[0.06] text-zinc-300 border-white/[0.08]",
};

export function shortAgentLabel(agent: string): string {
  return AGENT_STYLES[agent]?.label ?? agent;
}

export function AgentBadge({ agent, compact = false }: { agent: string; compact?: boolean }) {
  const style = AGENT_STYLES[agent];
  const label = style?.label ?? agent;
  const badgeClass = style?.badge ?? FALLBACK_AGENT.badge;
  const dotClass = style?.dot ?? FALLBACK_AGENT.dot;
  return (
    <span
      className={`inline-flex items-center gap-1 rounded border font-mono leading-none shrink-0 ${badgeClass} ${
        compact ? "px-1.5 py-0.5 text-[10px]" : "px-2 py-0.5 text-[11px]"
      }`}
    >
      <span className={`h-1.5 w-1.5 rounded-full ${dotClass}`} />
      <span>{label}</span>
    </span>
  );
}

export function AgentDot({ agent }: { agent: string }) {
  const dotClass = AGENT_STYLES[agent]?.dot ?? FALLBACK_AGENT.dot;
  return (
    <span
      title={agent}
      className={`inline-block h-1.5 w-1.5 rounded-full shrink-0 ${dotClass}`}
    />
  );
}

export function StatusIndicator({
  session,
  showIdle = false,
}: {
  session: Pick<SessionSummary, "status" | "has_unread">;
  showIdle?: boolean;
}) {
  if (session.status === "waiting_input") {
    return (
      <span className="inline-flex items-center gap-1.5 text-[11px] font-medium text-amber-300 shrink-0">
        <span className="h-1.5 w-1.5 rounded-full bg-amber-400 animate-pulse" />
        <span>Input</span>
      </span>
    );
  }
  if (session.status === "running") {
    return (
      <span className="inline-flex items-center gap-1.5 text-[11px] font-medium text-sky-300 shrink-0">
        <span className="h-1.5 w-1.5 rounded-full bg-sky-400 animate-pulse" />
        <span>Running</span>
      </span>
    );
  }
  if (session.status === "error") {
    return (
      <span className="inline-flex items-center gap-1.5 text-[11px] font-medium text-rose-300 shrink-0">
        <span className="h-1.5 w-1.5 rounded-full bg-rose-400" />
        <span>Error</span>
      </span>
    );
  }
  if (session.has_unread) {
    return (
      <span className="inline-flex items-center gap-1.5 text-[11px] font-medium text-emerald-300 shrink-0">
        <span className="h-1.5 w-1.5 rounded-full bg-emerald-400" />
        <span>Unread</span>
      </span>
    );
  }
  if (!showIdle) return null;
  return (
    <span className="inline-flex items-center gap-1.5 text-[11px] text-zinc-500 shrink-0">
      <span className="h-1.5 w-1.5 rounded-full bg-zinc-600" />
      <span>Idle</span>
    </span>
  );
}

export function StatusDot({
  session,
}: {
  session: Pick<SessionSummary, "status" | "has_unread">;
}) {
  if (session.status === "waiting_input") {
    return <span className="h-1.5 w-1.5 rounded-full bg-amber-400 animate-pulse shrink-0" />;
  }
  if (session.status === "running") {
    return <span className="h-1.5 w-1.5 rounded-full bg-sky-400 animate-pulse shrink-0" />;
  }
  if (session.status === "error") {
    return <span className="h-1.5 w-1.5 rounded-full bg-rose-400 shrink-0" />;
  }
  if (session.has_unread) {
    return <span className="h-1.5 w-1.5 rounded-full bg-emerald-400 shrink-0" />;
  }
  return <span className="h-1.5 w-1.5 rounded-full bg-zinc-600 shrink-0" />;
}
