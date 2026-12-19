import React, { useMemo, useState } from "react";
import {
  ChevronDown,
  ChevronRight,
  Clock,
  Folder,
  Inbox as InboxIcon,
  Pin,
  Users,
  Workflow,
} from "lucide-react";
import type { MachineInfo, SessionSummary } from "@hydra/protocol";
import {
  filterPinnedSessions,
  formatRelativeTime,
  groupProjectsForMachine,
  recencyTimestamp,
  sessionCompositeKey,
  splitProjectsByActivity,
  type ProjectGroup,
} from "../views/sorting.js";
import { projectExpandKey, type FocusedProject, type MainSection } from "../views/workspaceState.js";
import { AgentIcon, StatusDot } from "./AgentBadge.js";
import { useTranslation } from "../i18n/index.js";

interface Props {
  machines: MachineInfo[];
  sessions: SessionSummary[];
  actionableCount: number;
  section: MainSection;
  selectedMachineId: string | null;
  expandedProjectIds: Record<string, boolean>;
  focusedProject: FocusedProject | null;
  activeSessionKey: string | null;
  collapsed?: boolean;
  onOpenInbox: () => void;
  onOpenTasks: () => void;
  tasksNeedsYouCount?: number;
  onOpenCoworkers?: () => void;
  coworkersNeedsBossCount?: number;
  onToggleExpandProject: (machineId: string, projectId: string) => void;
  onOpenProjectHistory: (machineId: string, projectId: string) => void;
  onSelectSession: (s: SessionSummary) => void;
}

export function DesktopSidebar({
  machines,
  sessions,
  actionableCount,
  section,
  selectedMachineId,
  expandedProjectIds,
  focusedProject,
  activeSessionKey,
  collapsed = false,
  onOpenInbox,
  onOpenTasks,
  tasksNeedsYouCount = 0,
  onOpenCoworkers,
  coworkersNeedsBossCount = 0,
  onToggleExpandProject,
  onOpenProjectHistory,
  onSelectSession,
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

  const renderProjectGroup = (group: ProjectGroup, archivedSection: boolean) => {
    const expKey = projectExpandKey(group.machineId, group.projectId);
    const isExpanded = Boolean(expandedProjectIds[expKey]);
    const isFocused =
      !activeSessionKey &&
      section === "workspace" &&
      focusedProject?.machineId === group.machineId &&
      focusedProject?.projectId === group.projectId;
    const shownRecent = archivedSection ? group.recentSessions : group.recentActiveSessions;
    const badgeCount = archivedSection
      ? group.humanSessions.length
      : group.activeHumanSessions.length;

    return (
      <div key={expKey} className={`space-y-0.5 ${archivedSection ? "opacity-75" : ""}`}>
        <div
          className={`group relative flex items-center rounded-lg transition ${
            isFocused
              ? "bg-active text-fg"
              : "text-fg-secondary hover:bg-hover"
          }`}
        >
          {isFocused && (
            <span className="absolute left-0 top-1.5 bottom-1.5 w-0.5 rounded-r bg-accent" />
          )}
          <button
            type="button"
            onClick={() => onToggleExpandProject(group.machineId, group.projectId)}
            aria-label={
              isExpanded
                ? t("nav.collapseProject", { name: group.projectName })
                : t("nav.expandProject", { name: group.projectName })
            }
            className="p-1.5 text-fg-muted hover:text-fg shrink-0"
          >
            {isExpanded ? (
              <ChevronDown className="h-3.5 w-3.5" />
            ) : (
              <ChevronRight className="h-3.5 w-3.5" />
            )}
          </button>
          <button
            type="button"
            onClick={() => onOpenProjectHistory(group.machineId, group.projectId)}
            className="flex-1 min-w-0 flex items-center justify-between gap-1.5 py-1.5 pr-2 text-left"
          >
            <span className="flex items-center gap-1.5 min-w-0">
              <Folder className="h-3.5 w-3.5 text-fg-muted shrink-0" />
              <span className="text-xs font-medium truncate">{group.projectName}</span>
            </span>
            <span className="flex items-center gap-1.5 shrink-0">
              {group.agents.length > 0 && (
                <span
                  role="group"
                  aria-label={t("nav.projectAgentsAria")}
                  className="inline-flex items-center gap-0.5 shrink-0 opacity-85"
                >
                  {group.agents.map((ag) => (
                    <AgentIcon key={ag} agent={ag} size="xs" />
                  ))}
                </span>
              )}
              <span className="inline-flex items-center gap-1 shrink-0">
                {group.waitingCount > 0 && (
                  <span
                    title={t("nav.waitingForInputCount", { count: group.waitingCount })}
                    className="inline-flex items-center"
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
                    className="inline-flex items-center gap-0.5 tabular-nums text-[10px] font-medium text-danger"
                  >
                    <span aria-hidden="true" className="h-1.5 w-1.5 rounded-full bg-danger-solid" />
                    <span>{group.errorCount}</span>
                    <span className="sr-only">{t("common.error")}</span>
                  </span>
                )}
                {group.runningCount > 0 && (
                  <span
                    title={t("nav.runningCount", { count: group.runningCount })}
                    className="inline-flex items-center"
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
                {group.unreadCount > 0 ? (
                  <span
                    title={t("nav.unreadCount", { count: group.unreadCount })}
                    className="inline-flex items-center gap-1 tabular-nums text-[10px] font-medium text-success"
                  >
                    <span aria-hidden="true" className="h-1.5 w-1.5 rounded-full bg-success-solid" />
                    <span>{group.unreadCount}</span>
                    <span className="sr-only">{t("nav.unreadCount", { count: group.unreadCount })}</span>
                  </span>
                ) : (
                  <span className="tabular-nums text-[10px] text-fg-faint">
                    {badgeCount}
                  </span>
                )}
              </span>
            </span>
          </button>
        </div>

        {isExpanded && (
          <div className="ml-4 pl-2 border-l border-line-subtle space-y-0.5">
            {shownRecent.length === 0 ? (
              <button
                type="button"
                onClick={() => onOpenProjectHistory(group.machineId, group.projectId)}
                className="w-full text-left px-2 py-1 text-[11px] text-fg-muted hover:text-fg-secondary"
              >
                {group.automatedSessions.length > 0
                  ? t("nav.automatedOnlyCount", { count: group.automatedSessions.length })
                  : t("nav.noSessions")}
              </button>
            ) : (
              shownRecent.map((s) => {
                const sKey = sessionCompositeKey(s);
                const isSelected = activeSessionKey === sKey;
                const rel = formatRelativeTime(recencyTimestamp(s), Date.now(), locale);
                return (
                  <button
                    key={sKey}
                    type="button"
                    title={s.status === "error" && s.last_error ? s.last_error : undefined}
                    onClick={() => onSelectSession(s)}
                    className={`relative w-full flex items-center gap-1.5 rounded-md px-2 py-1.5 text-left transition ${
                      isSelected
                        ? "bg-active text-fg"
                        : "text-fg-muted hover:bg-hover hover:text-fg-secondary"
                    }`}
                  >
                    <StatusDot session={s} />
                    <AgentIcon agent={s.agent_type} size="sm" />
                    <span className="flex-1 text-[11.5px] truncate">
                      {s.title || s.session_id}
                    </span>
                    {s.external_source && (
                      <span
                        title={
                          s.external_source === "orca"
                            ? t("nav.orcaSessionTitle")
                            : t("nav.externalSessionTitle", { source: s.external_source })
                        }
                        className="rounded border border-info-line bg-info-subtle px-1 py-0.25 text-[9.5px] font-medium text-info shrink-0"
                      >
                        {s.external_source === "orca" ? "Orca" : s.external_source}
                      </span>
                    )}
                    {rel && (
                      <span className="text-[10px] tabular-nums text-fg-faint shrink-0">
                        {rel}
                      </span>
                    )}
                  </button>
                );
              })
            )}
          </div>
        )}
      </div>
    );
  };

  const inboxActive = section === "inbox" && !activeSessionKey;
  const tasksActive = section === "tasks" && !activeSessionKey;
  const coworkersActive = section === "coworkers" && !activeSessionKey;

  if (collapsed) {
    return (
      <aside
        aria-label={t("nav.collapsedSidebarAria")}
        className="flex flex-col items-center w-12 shrink-0 h-full border-r border-line-subtle bg-surface-subtle py-2.5 gap-2 select-none"
      >
        <button
          type="button"
          onClick={onOpenInbox}
          title={t("nav.inbox")}
          aria-label={t("nav.inbox")}
          className={`relative h-8 w-8 inline-flex items-center justify-center rounded-lg transition ${
            inboxActive
              ? "bg-active text-fg"
              : "text-fg-muted hover:bg-hover hover:text-fg"
          }`}
        >
          <InboxIcon className="h-4 w-4" />
          {actionableCount > 0 && (
            <span className="absolute -top-1 -right-1 min-w-[14px] h-3.5 rounded-full bg-success-solid px-1 text-[9px] font-bold text-fg dark:text-canvas flex items-center justify-center tabular-nums">
              {actionableCount > 9 ? "9+" : actionableCount}
            </span>
          )}
        </button>
        <button
          type="button"
          onClick={onOpenTasks}
          title={t("nav.workflow")}
          aria-label={t("nav.workflow")}
          className={`relative h-8 w-8 inline-flex items-center justify-center rounded-lg transition ${
            tasksActive
              ? "bg-active text-fg"
              : "text-fg-muted hover:bg-hover hover:text-fg"
          }`}
        >
          <Workflow className="h-4 w-4" />
          {tasksNeedsYouCount > 0 && (
            <span className="absolute -top-1 -right-1 min-w-[14px] h-3.5 rounded-full bg-warning-solid px-1 text-[9px] font-bold text-fg dark:text-canvas flex items-center justify-center tabular-nums">
              {tasksNeedsYouCount > 9 ? "9+" : tasksNeedsYouCount}
            </span>
          )}
        </button>
        {onOpenCoworkers && (
          <button
            type="button"
            onClick={onOpenCoworkers}
            title={t("nav.coworkers")}
            aria-label={t("nav.coworkers")}
            className={`relative h-8 w-8 inline-flex items-center justify-center rounded-lg transition ${
              coworkersActive
                ? "bg-active text-fg"
                : "text-fg-muted hover:bg-hover hover:text-fg"
            }`}
          >
            <Users className="h-4 w-4" />
            {coworkersNeedsBossCount > 0 && (
              <span className="absolute -top-1 -right-1 min-w-[14px] h-3.5 rounded-full bg-warning-solid px-1 text-[9px] font-bold text-fg dark:text-canvas flex items-center justify-center tabular-nums">
                {coworkersNeedsBossCount > 9 ? "9+" : coworkersNeedsBossCount}
              </span>
            )}
          </button>
        )}
      </aside>
    );
  }

  return (
    <aside
      aria-label={t("nav.projectsSidebarAria")}
      className="flex flex-col w-68 shrink-0 h-full border-r border-line-subtle bg-surface-subtle select-none"
    >
      {/* Scrollable Navigation Rail */}
      <div className="flex-1 overflow-y-auto px-2 py-2.5 space-y-4">
        {/* Primary: Inbox & Tasks */}
        <div className="space-y-0.5">
          <button
            type="button"
            onClick={onOpenInbox}
            className={`relative w-full flex items-center justify-between rounded-lg px-2.5 py-2 text-xs font-medium transition ${
              inboxActive
                ? "bg-active text-fg"
                : "text-fg-muted hover:bg-hover hover:text-fg-secondary"
            }`}
          >
            {inboxActive && (
              <span className="absolute left-0 top-1.5 bottom-1.5 w-0.5 rounded-r bg-accent" />
            )}
            <span className="flex items-center gap-2">
              <InboxIcon className="h-3.5 w-3.5" />
              <span>{t("nav.inbox")}</span>
            </span>
            {actionableCount > 0 && (
              <span className="tabular-nums rounded-md bg-success-subtle px-1.5 py-0.5 text-[10.5px] font-semibold text-success">
                {actionableCount}
              </span>
            )}
          </button>
          <button
            type="button"
            onClick={onOpenTasks}
            className={`relative w-full flex items-center justify-between rounded-lg px-2.5 py-2 text-xs font-medium transition ${
              tasksActive
                ? "bg-active text-fg"
                : "text-fg-muted hover:bg-hover hover:text-fg-secondary"
            }`}
          >
            {tasksActive && (
              <span className="absolute left-0 top-1.5 bottom-1.5 w-0.5 rounded-r bg-accent" />
            )}
            <span className="flex items-center gap-2">
              <Workflow className="h-3.5 w-3.5" />
              <span>{t("nav.workflow")}</span>
            </span>
            {tasksNeedsYouCount > 0 && (
              <span className="tabular-nums rounded-md bg-warning-subtle px-1.5 py-0.5 text-[10.5px] font-semibold text-warning">
                {tasksNeedsYouCount}
              </span>
            )}
          </button>
          {onOpenCoworkers && (
            <button
              type="button"
              onClick={onOpenCoworkers}
              className={`relative w-full flex items-center justify-between rounded-lg px-2.5 py-2 text-xs font-medium transition ${
                coworkersActive
                  ? "bg-active text-fg"
                  : "text-fg-muted hover:bg-hover hover:text-fg-secondary"
              }`}
            >
              {coworkersActive && (
                <span className="absolute left-0 top-1.5 bottom-1.5 w-0.5 rounded-r bg-accent" />
              )}
              <span className="flex items-center gap-2">
                <Users className="h-3.5 w-3.5" />
                <span>{t("nav.coworkers")}</span>
              </span>
              {coworkersNeedsBossCount > 0 && (
                <span className="tabular-nums rounded-md bg-warning-subtle px-1.5 py-0.5 text-[10.5px] font-semibold text-warning">
                  {coworkersNeedsBossCount}
                </span>
              )}
            </button>
          )}
        </div>

        {/* Pinned / Resident Sessions */}
        {pinnedSessions.length > 0 && (
          <div className="space-y-1">
            <div className="px-2.5 flex items-center justify-between text-[10.5px] font-medium uppercase tracking-wider text-fg-muted">
              <span className="inline-flex items-center gap-1.5">
                <Pin className="h-3 w-3" />
                <span>{t("nav.pinned")}</span>
              </span>
              <span className="tabular-nums">{pinnedSessions.length}</span>
            </div>
            <div className="space-y-0.5">
              {pinnedSessions.map((s) => {
                const key = sessionCompositeKey(s);
                const isSelected = activeSessionKey === key;
                const rel = formatRelativeTime(recencyTimestamp(s), Date.now(), locale);
                return (
                  <button
                    key={key}
                    type="button"
                    title={s.status === "error" && s.last_error ? s.last_error : undefined}
                    onClick={() => onSelectSession(s)}
                    className={`relative w-full flex items-center gap-2 rounded-lg px-2.5 py-1.5 text-left transition ${
                      isSelected
                        ? "bg-active text-fg"
                        : "text-fg-secondary hover:bg-hover hover:text-fg"
                    }`}
                  >
                    {isSelected && (
                      <span className="absolute left-0 top-1 bottom-1 w-0.5 rounded-r bg-accent" />
                    )}
                    <StatusDot session={s} />
                    <AgentIcon agent={s.agent_type} size="sm" />
                    <span className="flex-1 text-xs truncate">
                      {s.title || s.session_id}
                    </span>
                    {rel && (
                      <span className="text-[10px] tabular-nums text-fg-muted shrink-0">
                        {rel}
                      </span>
                    )}
                  </button>
                );
              })}
            </div>
          </div>
        )}

        {/* Workspace Projects Tree (indexed by the global header's active machine) */}
        <div className="space-y-1.5">
          <div className="px-2.5 flex items-center justify-between text-[10.5px] font-medium uppercase tracking-wider text-fg-muted">
            <span>{t("nav.workspace")}</span>
            {projectGroups.length > 0 && (
              <span className="tabular-nums text-fg-faint">{projectGroups.length}</span>
            )}
          </div>

          {/* Projects Tree */}
          {projectGroups.length === 0 ? (
            <p className="px-2.5 py-2 text-[11px] text-fg-muted">
              {machines.length === 0
                ? t("nav.noMachinesEnrolled")
                : t("nav.noProjectsOnMachine")}
            </p>
          ) : (
            <div className="space-y-1.5">
              {activeProjects.length === 0 ? (
                <p className="px-2.5 py-1.5 text-[11px] text-fg-muted">
                  {t("nav.noActiveProjects30d")}
                </p>
              ) : (
                <div className="space-y-0.5">
                  {activeProjects.map((group) => renderProjectGroup(group, false))}
                </div>
              )}

              {inactiveProjects.length > 0 && (
                <div className="pt-1 border-t border-line-subtle space-y-0.5">
                  <button
                    type="button"
                    onClick={() => setShowInactiveProjects((v) => !v)}
                    aria-expanded={showInactiveProjects}
                    className="w-full flex items-center justify-between gap-1.5 rounded-lg px-2 py-1.5 text-[11px] text-fg-muted hover:bg-hover hover:text-fg-secondary transition"
                  >
                    <span className="inline-flex items-center gap-1.5 min-w-0">
                      {showInactiveProjects ? (
                        <ChevronDown className="h-3 w-3 shrink-0" />
                      ) : (
                        <ChevronRight className="h-3 w-3 shrink-0" />
                      )}
                      <Clock className="h-3 w-3 shrink-0" />
                      <span className="truncate">{t("nav.inactiveOver30d")}</span>
                    </span>
                    <span className="tabular-nums text-[10px]">{inactiveProjects.length}</span>
                  </button>
                  {showInactiveProjects && (
                    <div className="space-y-0.5">
                      {inactiveProjects.map((group) => renderProjectGroup(group, true))}
                    </div>
                  )}
                </div>
              )}
            </div>
          )}
        </div>
      </div>
    </aside>
  );
}
