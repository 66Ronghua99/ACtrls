import React, { useEffect, useMemo, useState } from "react";
import { ArrowLeft, Bot, Clock, Pin, Plus } from "lucide-react";
import type { MachineInfo, SessionSummary } from "@hydra/protocol";
import {
  filterProjectSessions,
  formatRelativeTime,
  isSessionActiveInWindow,
  recencyTimestamp,
  sessionCompositeKey,
  shortenPath,
} from "./sorting.js";
import { AgentBadge, AgentIcon, StatusDot } from "../components/AgentBadge.js";
import { useTranslation } from "../i18n/index.js";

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
  const { t, locale } = useTranslation();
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
      <div className="sticky top-0 z-20 border-b border-line-subtle bg-canvas/92 backdrop-blur px-3 py-3 md:px-6 space-y-2.5">
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-2 min-w-0">
            <button
              type="button"
              onClick={onBack}
              aria-label={t("project.backToProjectsAria")}
              className="rounded-lg p-1.5 text-fg-muted hover:bg-hover hover:text-fg transition shrink-0"
            >
              <ArrowLeft className="h-4 w-4" />
            </button>
            <div className="min-w-0">
              <h1 className="text-sm font-semibold tracking-tight text-fg truncate">
                {projectName}
              </h1>
              <p className="text-[11px] font-mono text-fg-muted truncate">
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
              className="h-8 shrink-0 inline-flex items-center gap-1 rounded-lg bg-accent hover:bg-accent-hover px-2.5 text-xs font-semibold text-accent-fg transition"
            >
              <Plus className="h-3.5 w-3.5" />
              <span>{t("workspace.new")}</span>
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
                  ? "bg-active text-fg"
                  : "text-fg-muted hover:bg-hover hover:text-fg-secondary"
              }`}
            >
              {t("project.allAgents")}
            </button>
            {availableAgents.map((ag) => (
              <button
                key={ag}
                type="button"
                onClick={() => onChangeAgentFilter(ag)}
                className={`shrink-0 min-h-9 inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-mono transition ${
                  effectiveAgentFilter === ag
                    ? "bg-active text-fg"
                    : "text-fg-muted hover:bg-hover hover:text-fg-secondary"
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
                    ? "border-line-strong bg-active text-fg"
                    : "border-line-subtle text-fg-muted hover:text-fg-secondary"
                }`}
              >
                <Clock className="h-3.5 w-3.5" />
                <span>{t("project.over30dCount", { count: inactiveCount })}</span>
              </button>
            )}
            {automatedCount > 0 && (
              <button
                type="button"
                onClick={onToggleShowAutomated}
                aria-pressed={showAutomated}
                className={`shrink-0 min-h-9 inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs transition tabular-nums ${
                  showAutomated
                    ? "border-line-strong bg-active text-fg"
                    : "border-line-subtle text-fg-muted hover:text-fg-secondary"
                }`}
              >
                <Bot className="h-3.5 w-3.5" />
                <span>{t("project.autoCount", { count: automatedCount })}</span>
              </button>
            )}
          </div>
        </div>
      </div>

      {/* Session List */}
      <div className="px-3 py-4 md:px-6">
        {visibleSessions.length === 0 ? (
          <div className="rounded-xl border border-line-subtle bg-surface px-6 py-10 text-center space-y-2">
            <p className="text-sm font-medium text-fg-secondary">
              {t("project.noMatchingSessions")}
            </p>
            <div className="flex flex-wrap items-center justify-center gap-3">
              {inactiveCount > 0 && !effectiveShowInactive && (
                <button
                  type="button"
                  onClick={() => setShowInactive(true)}
                  className="text-xs text-fg-muted hover:text-fg underline"
                >
                  {t("project.showOlderThan30d", { count: inactiveCount })}
                </button>
              )}
              {automatedCount > 0 && !showAutomated && (
                <button
                  type="button"
                  onClick={onToggleShowAutomated}
                  className="text-xs text-fg-muted hover:text-fg underline"
                >
                  {t("project.showAutomatedSessions", { count: automatedCount })}
                </button>
              )}
            </div>
          </div>
        ) : (
          <div className="rounded-xl border border-line-subtle bg-surface divide-y divide-line-subtle overflow-hidden">
            {visibleSessions.map((s) => {
              const sKey = sessionCompositeKey(s);
              const isSelected = activeSessionKey === sKey;
              const rel = formatRelativeTime(recencyTimestamp(s), Date.now(), locale);
              return (
                <div
                  key={sKey}
                  className={`relative flex items-center transition ${
                    isSelected ? "bg-elevated" : "hover:bg-hover"
                  } ${s.is_automated ? "opacity-65" : ""}`}
                >
                  {isSelected && (
                    <span className="absolute left-0 top-1.5 bottom-1.5 w-0.5 rounded-r bg-accent" />
                  )}
                  <button
                    type="button"
                    onClick={() => onSelectSession(s)}
                    className="flex-1 min-w-0 text-left px-3.5 py-3 space-y-1"
                  >
                    <div className="flex items-center gap-2 min-w-0">
                      <AgentBadge agent={s.agent_type} compact />
                      {s.external_source && (
                        <span className="rounded border border-info-line bg-info-subtle px-1.5 py-0.5 text-[10px] font-medium text-info shrink-0">
                          {s.external_source === "orca" ? "Orca" : s.external_source}
                        </span>
                      )}
                      {s.is_automated && (
                        <span className="rounded border border-line bg-elevated px-1.5 py-0.5 text-[10px] font-mono text-fg-muted shrink-0">
                          {t("project.autoTag")}
                        </span>
                      )}
                      <span className="text-[13.5px] font-medium tracking-tight text-fg truncate flex-1">
                        {s.title || s.session_id}
                      </span>
                      {rel && (
                        <span className="text-[11px] tabular-nums text-fg-muted shrink-0">
                          {rel}
                        </span>
                      )}
                    </div>
                    <div className="flex items-center gap-2 min-w-0 pl-0.5">
                      <StatusDot session={s} />
                      {s.status === "error" && s.last_error ? (
                        <span
                          title={s.last_error}
                          className="text-xs text-danger truncate font-mono"
                        >
                          {s.last_error}
                        </span>
                      ) : (
                        <span className="text-xs text-fg-muted truncate">
                          {s.preview || t("workspace.noAssistantReplyYet")}
                        </span>
                      )}
                    </div>
                  </button>
                  <button
                    type="button"
                    onClick={() => onTogglePin(s)}
                    title={s.pinned ? t("workspace.unpin") : t("workspace.pin")}
                    aria-label={s.pinned ? t("workspace.unpin") : t("workspace.pin")}
                    className={`mr-1.5 rounded-lg p-2.5 transition shrink-0 ${
                      s.pinned
                        ? "text-fg bg-active"
                        : "text-fg-muted hover:text-fg hover:bg-hover"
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
