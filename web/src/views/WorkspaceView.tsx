import React, { useMemo, useState } from "react";
import {
  ChevronDown,
  ChevronRight,
  Clock,
  Folder,
  Pin,
  Plus,
  Server,
} from "lucide-react";
import type { MachineInfo, SessionSummary } from "@hydra/protocol";
import {
  filterPinnedSessions,
  formatRelativeTime,
  groupProjectsForMachine,
  recencyTimestamp,
  sessionCompositeKey,
  shortenPath,
  splitProjectsByActivity,
  type ProjectGroup,
} from "./sorting.js";
import { projectExpandKey } from "./workspaceState.js";
import { AgentBadge, AgentIcon, StatusDot } from "../components/AgentBadge.js";
import { PinnedStrip } from "../components/PinnedStrip.js";
import { useTranslation } from "../i18n/index.js";

interface Props {
  machines: MachineInfo[];
  sessions: SessionSummary[];
  selectedMachineId: string | null;
  expandedProjectIds: Record<string, boolean>;
  activeSessionKey: string | null;
  onToggleExpandProject: (machineId: string, projectId: string) => void;
  onOpenProjectHistory: (machineId: string, projectId: string) => void;
  onSelectSession: (s: SessionSummary) => void;
  onTogglePin: (s: SessionSummary) => void;
  onOpenAddMachine: () => void;
  onOpenNewSession: (opts?: { machineId?: string; projectPath?: string }) => void;
}

export function WorkspaceView({
  machines,
  sessions,
  selectedMachineId,
  expandedProjectIds,
  activeSessionKey,
  onToggleExpandProject,
  onOpenProjectHistory,
  onSelectSession,
  onTogglePin,
  onOpenAddMachine,
  onOpenNewSession,
}: Props) {
  const { t, locale } = useTranslation();
  const [showInactiveProjects, setShowInactiveProjects] = useState(false);

  const activeMachine = useMemo(() => {
    if (machines.length === 0) return null;
    if (selectedMachineId) {
      const found = machines.find((m) => m.machine_id === selectedMachineId);
      if (found) return found;
    }
    return machines.find((m) => m.online) ?? machines[0];
  }, [machines, selectedMachineId]);

  const pinnedSessions = useMemo(() => filterPinnedSessions(sessions), [sessions]);

  const projectGroups = useMemo(() => {
    if (!activeMachine) return [];
    return groupProjectsForMachine(sessions, activeMachine.machine_id, 5);
  }, [sessions, activeMachine]);

  const { active: activeProjects, inactive: inactiveProjects } = useMemo(
    () => splitProjectsByActivity(projectGroups),
    [projectGroups]
  );

  const renderProjectCard = (group: ProjectGroup, archivedSection: boolean) => {
    const expKey = projectExpandKey(group.machineId, group.projectId);
    const isExpanded = Boolean(expandedProjectIds[expKey]);
    const rel = formatRelativeTime(group.latestActivityAt, Date.now(), locale);
    const totalCount = group.humanSessions.length;
    const shownRecent = archivedSection ? group.recentSessions : group.recentActiveSessions;
    const autoOnly = totalCount === 0 && group.automatedSessions.length > 0;

    return (
      <div
        key={expKey}
        className={`rounded-xl border border-line-subtle bg-surface overflow-hidden ${
          archivedSection ? "opacity-75" : ""
        }`}
      >
        {/* Project Header Row */}
        <div className="flex items-center justify-between gap-2 px-3 py-2.5">
          <button
            type="button"
            onClick={() => onToggleExpandProject(group.machineId, group.projectId)}
            aria-expanded={isExpanded}
            className="flex-1 min-w-0 flex items-center gap-2.5 text-left py-0.5"
          >
            <span className="text-fg-faint shrink-0">
              {isExpanded ? (
                <ChevronDown className="h-4 w-4" />
              ) : (
                <ChevronRight className="h-4 w-4" />
              )}
            </span>
            <div className="min-w-0 flex-1">
              <div className="flex items-center gap-2">
                <span className="text-[13.5px] font-semibold tracking-tight text-fg truncate">
                  {group.projectName}
                </span>
                {group.agents.length > 0 && (
                  <span
                    role="group"
                    aria-label={t("nav.projectAgentsAria")}
                    className="inline-flex items-center gap-1 shrink-0 rounded-md border border-line-subtle bg-surface-subtle px-1.5 py-0.5"
                  >
                    {group.agents.map((ag) => (
                      <AgentIcon key={ag} agent={ag} size="xs" />
                    ))}
                  </span>
                )}
                {(group.waitingCount > 0 ||
                  group.errorCount > 0 ||
                  group.runningCount > 0 ||
                  group.unreadCount > 0) && (
                  <span className="inline-flex items-center gap-1.5 shrink-0">
                    {group.waitingCount > 0 && (
                      <span
                        title={t("nav.waitingForInputCount", { count: group.waitingCount })}
                        className="inline-flex items-center shrink-0"
                      >
                        <span
                          aria-hidden="true"
                          className="h-1.5 w-1.5 rounded-full bg-warning-solid animate-pulse"
                        />
                        <span className="sr-only">
                          {t("nav.waitingForInputCount", { count: group.waitingCount })}
                        </span>
                      </span>
                    )}
                    {group.errorCount > 0 && (
                      <span
                        title={t("nav.interruptedByErrorCount", { count: group.errorCount })}
                        className="inline-flex items-center gap-1 tabular-nums text-[10.5px] font-medium text-danger shrink-0"
                      >
                        <span
                          aria-hidden="true"
                          className="h-1.5 w-1.5 rounded-full bg-danger-solid shrink-0"
                        />
                        <span>{t("workspace.errorCountInline", { count: group.errorCount })}</span>
                      </span>
                    )}
                    {group.runningCount > 0 && (
                      <span
                        title={t("nav.runningCount", { count: group.runningCount })}
                        className="inline-flex items-center shrink-0"
                      >
                        <span
                          aria-hidden="true"
                          className="h-1.5 w-1.5 rounded-full bg-info-solid animate-pulse"
                        />
                        <span className="sr-only">
                          {t("nav.runningCount", { count: group.runningCount })}
                        </span>
                      </span>
                    )}
                    {group.unreadCount > 0 && (
                      <span className="inline-flex items-center gap-1 tabular-nums text-[10.5px] font-medium text-success shrink-0">
                        <span
                          aria-hidden="true"
                          className="h-1.5 w-1.5 rounded-full bg-success-solid shrink-0"
                        />
                        <span>{t("workspace.unreadCountInline", { count: group.unreadCount })}</span>
                      </span>
                    )}
                  </span>
                )}
              </div>
              <div className="flex items-center gap-2 text-[11px] text-fg-muted">
                <span className="font-mono truncate">{shortenPath(group.projectPath)}</span>
                {rel && (
                  <>
                    <span className="text-fg-faint">·</span>
                    <span className="tabular-nums shrink-0">{rel}</span>
                  </>
                )}
              </div>
            </div>
          </button>

          <button
            type="button"
            onClick={() => onOpenProjectHistory(group.machineId, group.projectId)}
            className="shrink-0 rounded-lg border border-line-subtle bg-surface-subtle hover:bg-hover px-2.5 py-1.5 text-[11px] font-medium text-fg-secondary hover:text-fg transition tabular-nums"
          >
            {autoOnly
              ? t("workspace.autoCountButton", { count: group.automatedSessions.length })
              : t("workspace.allCountButton", { count: totalCount })}{" "}
            →
          </button>
        </div>

        {/* Inline Expanded Recent Sessions (hairline-divided, strictly 2-line rhythm, all agents time-first) */}
        {isExpanded && (
          <div className="border-t border-line-subtle divide-y divide-line-subtle bg-surface-subtle">
            {shownRecent.length === 0 ? (
              <div className="px-4 py-3 text-xs text-fg-muted flex items-center justify-between gap-2">
                <span>{t("workspace.noRecentHumanSessions")}</span>
                {group.automatedSessions.length > 0 && (
                  <button
                    type="button"
                    onClick={() => onOpenProjectHistory(group.machineId, group.projectId)}
                    className="text-fg-secondary hover:text-fg underline"
                  >
                    {t("workspace.viewAutomatedCount", { count: group.automatedSessions.length })}
                  </button>
                )}
              </div>
            ) : (
              shownRecent.map((s) => {
                const sKey = sessionCompositeKey(s);
                const isSelected = activeSessionKey === sKey;
                const sRel = formatRelativeTime(recencyTimestamp(s), Date.now(), locale);
                return (
                  <div
                    key={sKey}
                    className={`relative flex items-center transition ${
                      isSelected ? "bg-elevated" : "hover:bg-hover"
                    }`}
                  >
                    {isSelected && (
                      <span className="absolute left-0 top-1.5 bottom-1.5 w-0.5 rounded-r bg-accent" />
                    )}
                    <button
                      type="button"
                      onClick={() => onSelectSession(s)}
                      className="flex-1 min-w-0 text-left px-3.5 py-2.5 space-y-1"
                    >
                      <div className="flex items-center gap-2 min-w-0">
                        <AgentBadge agent={s.agent_type} compact />
                        <span className="text-[13px] font-medium text-fg truncate flex-1">
                          {s.title || s.session_id}
                        </span>
                        {sRel && (
                          <span className="text-[11px] tabular-nums text-fg-muted shrink-0">
                            {sRel}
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
              })
            )}
            {group.humanSessions.length > shownRecent.length && (
              <button
                type="button"
                onClick={() => onOpenProjectHistory(group.machineId, group.projectId)}
                className="w-full px-3.5 py-2 text-left text-[11px] font-medium text-fg-muted hover:text-fg hover:bg-hover transition"
              >
                {t("workspace.viewAllSessionsInProject", {
                  count: group.humanSessions.length,
                  name: group.projectName,
                })}
              </button>
            )}
          </div>
        )}
      </div>
    );
  };

  return (
    <div className="px-3 py-4 md:px-6 md:py-5 max-w-3xl mx-auto space-y-4">
      {/* Mobile compact Pinned strip (desktop displays Pinned in left rail) */}
      <div className="md:hidden">
        <PinnedStrip
          pinnedSessions={pinnedSessions}
          activeSessionKey={activeSessionKey}
          onSelectSession={onSelectSession}
        />
      </div>

      {/* Workspace Header (machine is selected globally in top header) */}
      <div className="flex items-center justify-between gap-2 px-1">
        <div className="flex items-center gap-2 min-w-0">
          <h1 className="text-sm font-semibold tracking-tight text-fg">{t("workspace.title")}</h1>
          {projectGroups.length > 0 && (
            <span className="tabular-nums text-xs text-fg-muted">{projectGroups.length}</span>
          )}
        </div>

        <div className="flex items-center gap-1.5 shrink-0">
          {activeMachine?.online && (
            <button
              type="button"
              onClick={() => onOpenNewSession({ machineId: activeMachine.machine_id })}
              className="h-8 inline-flex items-center gap-1 rounded-lg bg-accent hover:bg-accent-hover px-3 text-xs font-semibold text-accent-fg transition"
            >
              <Plus className="h-3.5 w-3.5" />
              <span>{t("workspace.new")}</span>
            </button>
          )}
          {machines.length === 0 && (
            <button
              type="button"
              onClick={onOpenAddMachine}
              className="h-8 inline-flex items-center gap-1.5 rounded-lg bg-accent hover:bg-accent-hover px-3 text-xs font-semibold text-accent-fg transition"
            >
              <Plus className="h-3.5 w-3.5" />
              <span>{t("nav.addMachine")}</span>
            </button>
          )}
        </div>
      </div>

      {/* Empty states */}
      {machines.length === 0 ? (
        <div className="rounded-xl border border-dashed border-line bg-surface-subtle px-6 py-12 text-center space-y-2">
          <Server className="h-5 w-5 text-fg-faint mx-auto" />
          <p className="text-sm font-medium text-fg-secondary">{t("workspace.noMachinesTitle")}</p>
          <p className="text-xs text-fg-muted">{t("workspace.noMachinesDesc")}</p>
        </div>
      ) : projectGroups.length === 0 ? (
        <div className="rounded-xl border border-line-subtle bg-surface px-6 py-12 text-center space-y-2">
          <Folder className="h-5 w-5 text-fg-faint mx-auto" />
          <p className="text-sm font-medium text-fg-secondary">{t("workspace.noProjectsTitle")}</p>
          <p className="text-xs text-fg-muted">
            {activeMachine?.online
              ? t("workspace.noProjectsOnlineDesc")
              : t("workspace.noProjectsOfflineDesc")}
          </p>
        </div>
      ) : (
        <div className="space-y-3">
          {activeProjects.length === 0 ? (
            <div className="rounded-xl border border-line-subtle bg-surface px-6 py-8 text-center space-y-1.5">
              <p className="text-sm font-medium text-fg-secondary">
                {t("workspace.noActiveProjects30dTitle")}
              </p>
              <p className="text-xs text-fg-muted">{t("workspace.noActiveProjects30dDesc")}</p>
            </div>
          ) : (
            <div className="space-y-2.5">
              {activeProjects.map((group) => renderProjectCard(group, false))}
            </div>
          )}

          {inactiveProjects.length > 0 && (
            <div className="space-y-2 pt-1">
              <button
                type="button"
                onClick={() => setShowInactiveProjects((v) => !v)}
                aria-expanded={showInactiveProjects}
                className="w-full flex items-center justify-between gap-2 rounded-xl border border-line-subtle bg-surface hover:bg-elevated px-3.5 py-2.5 text-xs text-fg-muted hover:text-fg transition"
              >
                <span className="inline-flex items-center gap-2">
                  {showInactiveProjects ? (
                    <ChevronDown className="h-3.5 w-3.5" />
                  ) : (
                    <ChevronRight className="h-3.5 w-3.5" />
                  )}
                  <Clock className="h-3.5 w-3.5" />
                  <span>{t("workspace.inactiveOver30Days")}</span>
                </span>
                <span className="tabular-nums text-[11px] text-fg-muted">
                  {inactiveProjects.length}
                </span>
              </button>
              {showInactiveProjects && (
                <div className="space-y-2.5">
                  {inactiveProjects.map((group) => renderProjectCard(group, true))}
                </div>
              )}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
