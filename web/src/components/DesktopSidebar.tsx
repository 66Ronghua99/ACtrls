import React, { useMemo, useState } from "react";
import {
  ChevronDown,
  ChevronRight,
  Clock,
  Folder,
  Inbox as InboxIcon,
  KeyRound,
  Lock,
  LogOut,
  PanelLeftClose,
  PanelLeftOpen,
  Pin,
  Plus,
  Shield,
  ShieldOff,
} from "lucide-react";
import type { MachineInfo, SessionSummary } from "@actrls/protocol";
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
import { AgentDot, StatusDot } from "./AgentBadge.js";

interface Props {
  machines: MachineInfo[];
  sessions: SessionSummary[];
  actionableCount: number;
  section: MainSection;
  selectedMachineId: string | null;
  expandedProjectIds: Record<string, boolean>;
  focusedProject: FocusedProject | null;
  activeSessionKey: string | null;
  unlocked: boolean;
  collapsed?: boolean;
  onToggleCollapse?: () => void;
  onOpenInbox: () => void;
  onSelectMachine: (machineId: string) => void;
  onToggleExpandProject: (machineId: string, projectId: string) => void;
  onOpenProjectHistory: (machineId: string, projectId: string) => void;
  onSelectSession: (s: SessionSummary) => void;
  onToggleMode: (machineId: string, nextMode: "control" | "readonly") => void;
  onOpenAddMachine: () => void;
  onOpenNewSession: (opts?: { machineId?: string; projectPath?: string }) => void;
  onToggleUnlock: () => void;
  onLogout: () => void;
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
  unlocked,
  collapsed = false,
  onToggleCollapse,
  onOpenInbox,
  onSelectMachine,
  onToggleExpandProject,
  onOpenProjectHistory,
  onSelectSession,
  onToggleMode,
  onOpenAddMachine,
  onOpenNewSession,
  onToggleUnlock,
  onLogout,
}: Props) {
  const [machineDropdownOpen, setMachineDropdownOpen] = useState(false);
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
              ? "bg-white/[0.07] text-zinc-100"
              : "text-zinc-300 hover:bg-white/[0.04]"
          }`}
        >
          {isFocused && (
            <span className="absolute left-0 top-1.5 bottom-1.5 w-0.5 rounded-r bg-zinc-200" />
          )}
          <button
            type="button"
            onClick={() => onToggleExpandProject(group.machineId, group.projectId)}
            aria-label={isExpanded ? `Collapse ${group.projectName}` : `Expand ${group.projectName}`}
            className="p-1.5 text-zinc-500 hover:text-zinc-200 shrink-0"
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
              <Folder className="h-3.5 w-3.5 text-zinc-500 shrink-0" />
              <span className="text-xs font-medium truncate">{group.projectName}</span>
            </span>
            <span className="flex items-center gap-1 shrink-0">
              {group.waitingCount > 0 && (
                <span className="h-1.5 w-1.5 rounded-full bg-amber-400 animate-pulse" />
              )}
              {group.runningCount > 0 && (
                <span className="h-1.5 w-1.5 rounded-full bg-sky-400 animate-pulse" />
              )}
              {group.unreadCount > 0 ? (
                <span className="tabular-nums text-[10px] font-medium text-emerald-400">
                  {group.unreadCount}
                </span>
              ) : (
                <span className="tabular-nums text-[10px] text-zinc-600">
                  {badgeCount}
                </span>
              )}
            </span>
          </button>
        </div>

        {isExpanded && (
          <div className="ml-4 pl-2 border-l border-white/[0.06] space-y-0.5">
            {shownRecent.length === 0 ? (
              <button
                type="button"
                onClick={() => onOpenProjectHistory(group.machineId, group.projectId)}
                className="w-full text-left px-2 py-1 text-[11px] text-zinc-500 hover:text-zinc-300"
              >
                {group.automatedSessions.length > 0
                  ? `${group.automatedSessions.length} automated only`
                  : "No sessions"}
              </button>
            ) : (
              shownRecent.map((s) => {
                const sKey = sessionCompositeKey(s);
                const isSelected = activeSessionKey === sKey;
                const rel = formatRelativeTime(recencyTimestamp(s));
                return (
                  <button
                    key={sKey}
                    type="button"
                    onClick={() => onSelectSession(s)}
                    className={`relative w-full flex items-center gap-1.5 rounded-md px-2 py-1.5 text-left transition ${
                      isSelected
                        ? "bg-white/[0.08] text-zinc-100"
                        : "text-zinc-400 hover:bg-white/[0.04] hover:text-zinc-200"
                    }`}
                  >
                    <StatusDot session={s} />
                    <AgentDot agent={s.agent_type} />
                    <span className="flex-1 text-[11.5px] truncate">
                      {s.title || s.session_id}
                    </span>
                    {rel && (
                      <span className="text-[10px] tabular-nums text-zinc-600 shrink-0">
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

  const unreadByMachine = useMemo(() => {
    const counts: Record<string, number> = {};
    for (const s of sessions) {
      if (!s.is_automated && (s.has_unread || s.status === "waiting_input")) {
        counts[s.machine_id] = (counts[s.machine_id] ?? 0) + 1;
      }
    }
    return counts;
  }, [sessions]);

  const isRO = activeMachine?.mode === "readonly";
  const inboxActive = section === "inbox" && !activeSessionKey;

  if (collapsed) {
    return (
      <aside
        aria-label="Collapsed workspace sidebar"
        className="flex flex-col items-center w-12 shrink-0 h-dvh border-r border-white/[0.06] bg-[#0D0F14] py-2 justify-between select-none"
      >
        <div className="flex flex-col items-center gap-2">
          {onToggleCollapse && (
            <button
              type="button"
              onClick={onToggleCollapse}
              title="Expand sidebar (Cmd/Ctrl+B)"
              aria-label="Expand sidebar"
              className="h-8 w-8 inline-flex items-center justify-center rounded-lg text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100 transition"
            >
              <PanelLeftOpen className="h-4 w-4" />
            </button>
          )}
          <button
            type="button"
            onClick={onOpenInbox}
            title="Inbox"
            aria-label="Inbox"
            className={`relative h-8 w-8 inline-flex items-center justify-center rounded-lg transition ${
              inboxActive
                ? "bg-white/[0.08] text-zinc-100"
                : "text-zinc-400 hover:bg-white/[0.05] hover:text-zinc-100"
            }`}
          >
            <InboxIcon className="h-4 w-4" />
            {actionableCount > 0 && (
              <span className="absolute -top-1 -right-1 min-w-[14px] h-3.5 rounded-full bg-emerald-500 px-1 text-[9px] font-bold text-zinc-950 flex items-center justify-center tabular-nums">
                {actionableCount > 9 ? "9+" : actionableCount}
              </span>
            )}
          </button>
          {activeMachine?.online && (
            <button
              type="button"
              onClick={() => onOpenNewSession({ machineId: activeMachine.machine_id })}
              title="New Agent Session"
              aria-label="New Agent Session"
              className="h-8 w-8 inline-flex items-center justify-center rounded-lg border border-white/[0.08] bg-white/[0.04] hover:bg-white/[0.09] text-zinc-200 transition"
            >
              <Plus className="h-4 w-4" />
            </button>
          )}
        </div>

        <div className="flex flex-col items-center gap-1.5">
          <button
            type="button"
            onClick={onToggleUnlock}
            title={unlocked ? "Signing Key Unlocked" : "Unlock Signing Key"}
            aria-label={unlocked ? "Lock Signing Key" : "Unlock Signing Key"}
            className={`h-8 w-8 inline-flex items-center justify-center rounded-lg border transition ${
              unlocked
                ? "border-emerald-500/25 bg-emerald-950/25 text-emerald-300"
                : "border-amber-500/25 bg-amber-950/25 text-amber-300"
            }`}
          >
            {unlocked ? <KeyRound className="h-3.5 w-3.5" /> : <Lock className="h-3.5 w-3.5" />}
          </button>
          <button
            type="button"
            onClick={onLogout}
            title="Logout"
            aria-label="Logout"
            className="h-8 w-8 inline-flex items-center justify-center rounded-lg border border-white/[0.07] text-zinc-400 hover:bg-white/[0.05] hover:text-zinc-100 transition"
          >
            <LogOut className="h-3.5 w-3.5" />
          </button>
        </div>
      </aside>
    );
  }

  return (
    <aside
      aria-label="Projects and sessions sidebar"
      className="flex flex-col w-68 shrink-0 h-dvh border-r border-white/[0.06] bg-[#0D0F14] select-none"
    >
      {/* Brand header */}
      <div className="h-9 px-3 flex items-center justify-between border-b border-white/[0.06] shrink-0">
        <div className="flex items-center gap-2 min-w-0">
          <span className="h-2 w-2 rounded-full bg-emerald-400/90" />
          <span className="text-[13px] font-semibold tracking-tight text-zinc-100">ACtrls</span>
        </div>
        <div className="flex items-center gap-1">
          {activeMachine?.online && (
            <button
              type="button"
              onClick={() => onOpenNewSession({ machineId: activeMachine.machine_id })}
              title="New Agent Session"
              className="h-6 inline-flex items-center gap-1 rounded-md border border-white/[0.08] bg-white/[0.04] hover:bg-white/[0.09] px-2 text-[11px] font-medium text-zinc-200 transition"
            >
              <Plus className="h-3 w-3" />
              <span>New</span>
            </button>
          )}
          {onToggleCollapse && (
            <button
              type="button"
              onClick={onToggleCollapse}
              title="Collapse sidebar (Cmd/Ctrl+B)"
              aria-label="Collapse sidebar"
              className="h-6 w-6 inline-flex items-center justify-center rounded-md text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100 transition"
            >
              <PanelLeftClose className="h-3.5 w-3.5" />
            </button>
          )}
        </div>
      </div>

      {/* Scrollable Navigation Rail */}
      <div className="flex-1 overflow-y-auto px-2 py-2.5 space-y-4">
        {/* Primary: Inbox */}
        <div>
          <button
            type="button"
            onClick={onOpenInbox}
            className={`relative w-full flex items-center justify-between rounded-lg px-2.5 py-2 text-xs font-medium transition ${
              inboxActive
                ? "bg-white/[0.07] text-zinc-100"
                : "text-zinc-400 hover:bg-white/[0.04] hover:text-zinc-200"
            }`}
          >
            {inboxActive && (
              <span className="absolute left-0 top-1.5 bottom-1.5 w-0.5 rounded-r bg-zinc-200" />
            )}
            <span className="flex items-center gap-2">
              <InboxIcon className="h-3.5 w-3.5" />
              <span>Inbox</span>
            </span>
            {actionableCount > 0 && (
              <span className="tabular-nums rounded-md bg-emerald-500/15 px-1.5 py-0.5 text-[10.5px] font-semibold text-emerald-300">
                {actionableCount}
              </span>
            )}
          </button>
        </div>

        {/* Pinned / Resident Sessions */}
        {pinnedSessions.length > 0 && (
          <div className="space-y-1">
            <div className="px-2.5 flex items-center justify-between text-[10.5px] font-medium uppercase tracking-wider text-zinc-500">
              <span className="inline-flex items-center gap-1.5">
                <Pin className="h-3 w-3" />
                <span>Pinned</span>
              </span>
              <span className="tabular-nums">{pinnedSessions.length}</span>
            </div>
            <div className="space-y-0.5">
              {pinnedSessions.map((s) => {
                const key = sessionCompositeKey(s);
                const isSelected = activeSessionKey === key;
                const rel = formatRelativeTime(recencyTimestamp(s));
                return (
                  <button
                    key={key}
                    type="button"
                    onClick={() => onSelectSession(s)}
                    className={`relative w-full flex items-center gap-2 rounded-lg px-2.5 py-1.5 text-left transition ${
                      isSelected
                        ? "bg-white/[0.07] text-zinc-100"
                        : "text-zinc-300 hover:bg-white/[0.04] hover:text-zinc-100"
                    }`}
                  >
                    {isSelected && (
                      <span className="absolute left-0 top-1 bottom-1 w-0.5 rounded-r bg-zinc-200" />
                    )}
                    <StatusDot session={s} />
                    <AgentDot agent={s.agent_type} />
                    <span className="flex-1 text-xs truncate">
                      {s.title || s.session_id}
                    </span>
                    {rel && (
                      <span className="text-[10px] tabular-nums text-zinc-500 shrink-0">
                        {rel}
                      </span>
                    )}
                  </button>
                );
              })}
            </div>
          </div>
        )}

        {/* Machine Selector + Projects Tree */}
        <div className="space-y-2">
          <div className="px-2.5 flex items-center justify-between text-[10.5px] font-medium uppercase tracking-wider text-zinc-500">
            <span>Workspace</span>
            <button
              type="button"
              onClick={onOpenAddMachine}
              className="text-zinc-400 hover:text-zinc-100 transition"
              title="Enroll Machine"
            >
              + Machine
            </button>
          </div>

          {/* Machine selector dropdown */}
          {machines.length > 0 && (
            <div className="px-1 relative">
              <div className="flex items-center gap-1">
                <button
                  type="button"
                  onClick={() => setMachineDropdownOpen((v) => !v)}
                  className="flex-1 min-w-0 h-8 flex items-center justify-between gap-2 rounded-lg border border-white/[0.07] bg-[#111318] hover:bg-[#171A21] px-2.5 text-xs text-zinc-200 transition"
                >
                  <span className="flex items-center gap-2 min-w-0">
                    <span
                      className={`h-1.5 w-1.5 rounded-full shrink-0 ${
                        activeMachine?.online ? "bg-emerald-400" : "bg-zinc-600"
                      }`}
                    />
                    <span className="truncate font-medium">
                      {activeMachine?.name ?? "Machine"}
                    </span>
                  </span>
                  <ChevronDown className="h-3.5 w-3.5 text-zinc-500 shrink-0" />
                </button>
                {activeMachine?.online && (
                  <button
                    type="button"
                    onClick={() =>
                      onToggleMode(activeMachine.machine_id, isRO ? "control" : "readonly")
                    }
                    title={isRO ? "Read-Only (click to enable Control)" : "Control Mode (click for Read-Only)"}
                    className={`h-8 w-8 shrink-0 flex items-center justify-center rounded-lg border transition ${
                      isRO
                        ? "border-amber-500/30 bg-amber-950/30 text-amber-300"
                        : "border-white/[0.07] bg-[#111318] text-zinc-400 hover:text-zinc-100"
                    }`}
                  >
                    {isRO ? <ShieldOff className="h-3.5 w-3.5" /> : <Shield className="h-3.5 w-3.5" />}
                  </button>
                )}
              </div>

              {machineDropdownOpen && (
                <>
                  <div
                    className="fixed inset-0 z-30"
                    onClick={() => setMachineDropdownOpen(false)}
                    aria-hidden="true"
                  />
                  <div className="absolute left-1 right-1 top-9 z-40 rounded-xl border border-white/[0.08] bg-[#111318] p-1 shadow-2xl space-y-0.5">
                    {machines.map((m) => {
                      const isSel = m.machine_id === activeMachine?.machine_id;
                      const unread = unreadByMachine[m.machine_id] ?? 0;
                      return (
                        <button
                          key={m.machine_id}
                          type="button"
                          onClick={() => {
                            onSelectMachine(m.machine_id);
                            setMachineDropdownOpen(false);
                          }}
                          className={`w-full flex items-center justify-between gap-2 rounded-lg px-2 py-1.5 text-xs transition ${
                            isSel
                              ? "bg-white/[0.07] text-zinc-100"
                              : "text-zinc-400 hover:bg-white/[0.04] hover:text-zinc-200"
                          }`}
                        >
                          <span className="flex items-center gap-2 min-w-0">
                            <span
                              className={`h-1.5 w-1.5 rounded-full shrink-0 ${
                                m.online ? "bg-emerald-400" : "bg-zinc-600"
                              }`}
                            />
                            <span className="truncate">{m.name}</span>
                          </span>
                          {unread > 0 && (
                            <span className="tabular-nums text-[10px] text-emerald-400">
                              {unread}
                            </span>
                          )}
                        </button>
                      );
                    })}
                  </div>
                </>
              )}
            </div>
          )}

          {/* Projects Tree */}
          {projectGroups.length === 0 ? (
            <p className="px-2.5 py-2 text-[11px] text-zinc-500">
              {machines.length === 0 ? "No machines enrolled." : "No projects on this machine."}
            </p>
          ) : (
            <div className="space-y-1.5">
              {activeProjects.length === 0 ? (
                <p className="px-2.5 py-1.5 text-[11px] text-zinc-500">
                  No active projects in the last 30 days.
                </p>
              ) : (
                <div className="space-y-0.5">
                  {activeProjects.map((group) => renderProjectGroup(group, false))}
                </div>
              )}

              {inactiveProjects.length > 0 && (
                <div className="pt-1 border-t border-white/[0.05] space-y-0.5">
                  <button
                    type="button"
                    onClick={() => setShowInactiveProjects((v) => !v)}
                    aria-expanded={showInactiveProjects}
                    className="w-full flex items-center justify-between gap-1.5 rounded-lg px-2 py-1.5 text-[11px] text-zinc-500 hover:bg-white/[0.04] hover:text-zinc-300 transition"
                  >
                    <span className="inline-flex items-center gap-1.5 min-w-0">
                      {showInactiveProjects ? (
                        <ChevronDown className="h-3 w-3 shrink-0" />
                      ) : (
                        <ChevronRight className="h-3 w-3 shrink-0" />
                      )}
                      <Clock className="h-3 w-3 shrink-0" />
                      <span className="truncate">Inactive &gt;30d</span>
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

      {/* Footer: Vault key + Logout */}
      <div className="p-2.5 border-t border-white/[0.06] flex items-center gap-1.5 shrink-0">
        <button
          type="button"
          onClick={onToggleUnlock}
          className={`flex-1 h-8 inline-flex items-center justify-center gap-1.5 rounded-lg border text-[11px] font-medium transition ${
            unlocked
              ? "border-emerald-500/25 bg-emerald-950/25 text-emerald-300 hover:bg-emerald-950/40"
              : "border-amber-500/25 bg-amber-950/25 text-amber-300 hover:bg-amber-950/40"
          }`}
        >
          {unlocked ? <KeyRound className="h-3.5 w-3.5" /> : <Lock className="h-3.5 w-3.5" />}
          <span>{unlocked ? "Unlocked" : "Unlock Key"}</span>
        </button>
        <button
          type="button"
          onClick={onLogout}
          title="Logout"
          aria-label="Logout"
          className="h-8 w-8 shrink-0 flex items-center justify-center rounded-lg border border-white/[0.07] text-zinc-400 hover:bg-white/[0.05] hover:text-zinc-100 transition"
        >
          <LogOut className="h-3.5 w-3.5" />
        </button>
      </div>
    </aside>
  );
}
