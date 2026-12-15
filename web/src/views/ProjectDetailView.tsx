import React, { useEffect, useMemo, useState } from "react";
import { ArrowLeft, Bot, Clock, Pin, Plus } from "lucide-react";
import type { MachineInfo, SessionSummary } from "@actrls/protocol";
import {
  filterProjectSessions,
  formatRelativeTime,
  isSessionActiveInWindow,
  recencyTimestamp,
  sessionCompositeKey,
  shortenPath,
} from "./sorting.js";
import { AgentBadge, AgentIcon, StatusDot } from "../components/AgentBadge.js";

interface Props {
  machine: MachineInfo | null;
  sessions: SessionSummary[];
  machineId: string;
  projectId: string;
  agentFilter: string;
  showAutomated: boolean;
  activeSessionKey: string | null;
  onBack: () => void;
  onChangeAgentFilter: (agent: string) => void;
  onToggleShowAutomated: () => void;
  onSelectSession: (s: SessionSummary) => void;
  onTogglePin: (s: SessionSummary) => void;
  onOpenNewSession: (opts: { machineId: string; projectPath: string; agent?: string }) => void;
}

export function ProjectDetailView({
  machine,
  sessions,
  machineId,
  projectId,
  agentFilter,
  showAutomated,
  activeSessionKey,
  onBack,
  onChangeAgentFilter,
  onToggleShowAutomated,
  onSelectSession,
  onTogglePin,
  onOpenNewSession,
}: Props) {
  const [showInactive, setShowInactive] = useState(false);

  useEffect(() => {
    setShowInactive(false);
  }, [machineId, projectId]);

  const projectAll = useMemo(
    () =>
      sessions.filter(
        (s) => s.machine_id === machineId && s.project_id === projectId && !s.is_bot
      ),
    [sessions, machineId, projectId]
  );

  const automatedCount = useMemo(
    () => projectAll.filter((s) => Boolean(s.is_automated)).length,
    [projectAll]
  );

  const nowSec = useMemo(
    () => Math.floor(Date.now() / 1000),
    // Refresh timestamp snapshot whenever sessions or active filters change.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [sessions, machineId, projectId, agentFilter, showAutomated, showInactive]
  );

  const scopedForActivity = useMemo(
    () => (showAutomated ? projectAll : projectAll.filter((s) => !s.is_automated)),
    [projectAll, showAutomated]
  );

  const totalActiveCount = useMemo(
    () => scopedForActivity.filter((s) => isSessionActiveInWindow(s, nowSec)).length,
    [scopedForActivity, nowSec]
  );

  const totalInactiveCount = scopedForActivity.length - totalActiveCount;
  const effectiveShowInactive = showInactive || (totalActiveCount === 0 && totalInactiveCount > 0);

  const availableAgents = useMemo(() => {
    const source = effectiveShowInactive
      ? scopedForActivity
      : scopedForActivity.filter((s) => isSessionActiveInWindow(s, nowSec));
    return Array.from(new Set(source.map((s) => s.agent_type))).sort();
  }, [scopedForActivity, effectiveShowInactive, nowSec]);

  const effectiveAgentFilter =
    agentFilter === "all" || availableAgents.includes(agentFilter) ? agentFilter : "all";

  const scopedForAgent = useMemo(
    () =>
      effectiveAgentFilter === "all"
        ? scopedForActivity
        : scopedForActivity.filter((s) => s.agent_type === effectiveAgentFilter),
    [scopedForActivity, effectiveAgentFilter]
  );

  const activeCount = useMemo(
    () => scopedForAgent.filter((s) => isSessionActiveInWindow(s, nowSec)).length,
    [scopedForAgent, nowSec]
  );

  const inactiveCount = scopedForAgent.length - activeCount;

  const visibleSessions = useMemo(
    () =>
      filterProjectSessions(sessions, {
        machineId,
        projectId,
        agentFilter: effectiveAgentFilter,
        showAutomated,
        showInactive: effectiveShowInactive,
        nowSec,
      }),
    [sessions, machineId, projectId, effectiveAgentFilter, showAutomated, effectiveShowInactive, nowSec]
  );

  const meta = projectAll[0];
  const projectName = meta?.project_name || projectId;
  const projectPath = meta?.project_path || "";

  return (
    <div className="max-w-3xl mx-auto">
      {/* Sticky Project Header + Agent Filter Bar */}
      <div className="sticky top-0 z-20 border-b border-white/[0.06] bg-[#090A0D]/92 backdrop-blur px-3 py-3 md:px-6 space-y-2.5">
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-2 min-w-0">
            <button
              type="button"
              onClick={onBack}
              aria-label="Back to projects"
              className="rounded-lg p-1.5 text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100 transition shrink-0"
            >
              <ArrowLeft className="h-4 w-4" />
            </button>
            <div className="min-w-0">
              <h1 className="text-sm font-semibold tracking-tight text-zinc-100 truncate">
                {projectName}
              </h1>
              <p className="text-[11px] font-mono text-zinc-500 truncate">
                {machine?.name ? `${machine.name} · ` : ""}
                {shortenPath(projectPath)}
              </p>
            </div>
          </div>

          {machine?.online && projectPath && (
            <button
              type="button"
              onClick={() =>
                onOpenNewSession({
                  machineId,
                  projectPath,
                  agent: effectiveAgentFilter !== "all" ? effectiveAgentFilter : undefined,
                })
              }
              className="h-8 shrink-0 inline-flex items-center gap-1 rounded-lg bg-zinc-100 hover:bg-white px-2.5 text-xs font-semibold text-zinc-950 transition"
            >
              <Plus className="h-3.5 w-3.5" />
              <span>New</span>
            </button>
          )}
        </div>

        {/* Agent filter pills + default-off Show Automated toggle */}
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-1 overflow-x-auto no-scrollbar">
            <button
              type="button"
              onClick={() => onChangeAgentFilter("all")}
              className={`shrink-0 min-h-9 rounded-lg px-3 py-1.5 text-xs font-medium transition ${
                effectiveAgentFilter === "all"
                  ? "bg-white/[0.11] text-zinc-100"
                  : "text-zinc-400 hover:bg-white/[0.04] hover:text-zinc-200"
              }`}
            >
              All
            </button>
            {availableAgents.map((ag) => (
              <button
                key={ag}
                type="button"
                onClick={() => onChangeAgentFilter(ag)}
                className={`shrink-0 min-h-9 inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-mono transition ${
                  effectiveAgentFilter === ag
                    ? "bg-white/[0.11] text-zinc-100"
                    : "text-zinc-400 hover:bg-white/[0.04] hover:text-zinc-200"
                }`}
              >
                <AgentIcon agent={ag} size="sm" decorative />
                <span>{ag}</span>
              </button>
            ))}
          </div>

          <div className="flex items-center gap-1.5 shrink-0">
            {inactiveCount > 0 && activeCount > 0 && (
              <button
                type="button"
                onClick={() => setShowInactive((v) => !v)}
                aria-pressed={showInactive}
                className={`shrink-0 min-h-9 inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs transition tabular-nums ${
                  showInactive
                    ? "border-white/[0.18] bg-white/[0.09] text-zinc-100"
                    : "border-white/[0.07] text-zinc-400 hover:text-zinc-200"
                }`}
              >
                <Clock className="h-3.5 w-3.5" />
                <span>&gt;30d ({inactiveCount})</span>
              </button>
            )}
            {automatedCount > 0 && (
              <button
                type="button"
                onClick={onToggleShowAutomated}
                aria-pressed={showAutomated}
                className={`shrink-0 min-h-9 inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs transition tabular-nums ${
                  showAutomated
                    ? "border-white/[0.18] bg-white/[0.09] text-zinc-100"
                    : "border-white/[0.07] text-zinc-400 hover:text-zinc-200"
                }`}
              >
                <Bot className="h-3.5 w-3.5" />
                <span>Auto ({automatedCount})</span>
              </button>
            )}
          </div>
        </div>
      </div>

      {/* Session List */}
      <div className="px-3 py-4 md:px-6">
        {visibleSessions.length === 0 ? (
          <div className="rounded-xl border border-white/[0.06] bg-[#111318] px-6 py-10 text-center space-y-2">
            <p className="text-sm font-medium text-zinc-300">No matching sessions</p>
            <div className="flex flex-wrap items-center justify-center gap-3">
              {inactiveCount > 0 && !effectiveShowInactive && (
                <button
                  type="button"
                  onClick={() => setShowInactive(true)}
                  className="text-xs text-zinc-400 hover:text-zinc-100 underline"
                >
                  Show {inactiveCount} sessions older than 30 days
                </button>
              )}
              {automatedCount > 0 && !showAutomated && (
                <button
                  type="button"
                  onClick={onToggleShowAutomated}
                  className="text-xs text-zinc-400 hover:text-zinc-100 underline"
                >
                  Show {automatedCount} automated / subagent sessions
                </button>
              )}
            </div>
          </div>
        ) : (
          <div className="rounded-xl border border-white/[0.06] bg-[#111318] divide-y divide-white/[0.05] overflow-hidden">
            {visibleSessions.map((s) => {
              const sKey = sessionCompositeKey(s);
              const isSelected = activeSessionKey === sKey;
              const rel = formatRelativeTime(recencyTimestamp(s));
              return (
                <div
                  key={sKey}
                  className={`relative flex items-center transition ${
                    isSelected ? "bg-[#171A21]" : "hover:bg-[#171A21]/75"
                  } ${s.is_automated ? "opacity-65" : ""}`}
                >
                  {isSelected && (
                    <span className="absolute left-0 top-1.5 bottom-1.5 w-0.5 rounded-r bg-zinc-200" />
                  )}
                  <button
                    type="button"
                    onClick={() => onSelectSession(s)}
                    className="flex-1 min-w-0 text-left px-3.5 py-3 space-y-1"
                  >
                    <div className="flex items-center gap-2 min-w-0">
                      <AgentBadge agent={s.agent_type} compact />
                      {s.external_source && (
                        <span className="rounded border border-sky-500/30 bg-sky-950/35 px-1.5 py-0.5 text-[10px] font-medium text-sky-200 shrink-0">
                          {s.external_source === "orca" ? "Orca" : s.external_source}
                        </span>
                      )}
                      {s.is_automated && (
                        <span className="rounded border border-white/[0.08] bg-white/[0.03] px-1.5 py-0.5 text-[10px] font-mono text-zinc-400 shrink-0">
                          auto
                        </span>
                      )}
                      <span className="text-[13.5px] font-medium tracking-tight text-zinc-100 truncate flex-1">
                        {s.title || s.session_id}
                      </span>
                      {rel && (
                        <span className="text-[11px] tabular-nums text-zinc-500 shrink-0">
                          {rel}
                        </span>
                      )}
                    </div>
                    <div className="flex items-center gap-2 min-w-0 pl-0.5">
                      <StatusDot session={s} />
                      {s.status === "error" && s.last_error ? (
                        <span
                          title={s.last_error}
                          className="text-xs text-rose-300/90 truncate font-mono"
                        >
                          {s.last_error}
                        </span>
                      ) : (
                        <span className="text-xs text-zinc-400 truncate">
                          {s.preview || "No assistant reply yet"}
                        </span>
                      )}
                    </div>
                  </button>
                  <button
                    type="button"
                    onClick={() => onTogglePin(s)}
                    title={s.pinned ? "Unpin session" : "Pin session"}
                    aria-label={s.pinned ? "Unpin session" : "Pin session"}
                    className={`mr-1.5 rounded-lg p-2.5 transition shrink-0 ${
                      s.pinned
                        ? "text-zinc-100 bg-white/[0.08]"
                        : "text-zinc-400 hover:text-zinc-100 hover:bg-white/[0.06]"
                    }`}
                  >
                    <Pin className={`h-3.5 w-3.5 ${s.pinned ? "fill-current" : ""}`} />
                  </button>
                </div>
              );
            })}
          </div>
        )}
      </div>
    </div>
  );
}
