import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  FileCode2,
  FileText,
  Folder,
  GitCompare,
  Inbox as InboxIcon,
  KeyRound,
  Languages,
  Lock,
  LogOut,
  PanelLeftClose,
  PanelLeftOpen,
  Plus,
  Users,
  Workflow,
} from "lucide-react";
import type {
  HydraClient,
  MachineInfo,
  ParsedFileLink,
  SessionSummary,
  VaultKeyManager,
  WorkroomSummary,
} from "@hydra/protocol";
import { DesktopSidebar } from "./DesktopSidebar.js";
import { GlobalMachineSelector } from "./GlobalMachineSelector.js";
import { RightFileTreeSidebar } from "./RightFileTreeSidebar.js";
import {
  TAB_DRAG_MIME,
  WorkbenchPaneTabBar,
  type TabDropIndicatorState,
} from "./WorkbenchPaneTabBar.js";
import { FileViewerContent } from "./FileViewerContent.js";
import { GitDiffContent } from "./GitDiffContent.js";
import { AgentIcon, StatusDot } from "./AgentBadge.js";
import type { SettingsSection } from "./SettingsModal.js";
import { useTranslation } from "../i18n/index.js";
import { InboxView } from "../views/InboxView.js";
import { CoworkersView } from "../views/CoworkersView.js";
import { ProjectDetailView } from "../views/ProjectDetailView.js";
import { SessionChatView, type ExternalFileAttachmentRequest } from "../views/SessionChatView.js";
import { TasksView } from "../views/TasksView.js";
import {
  countUnreadByMachine,
  filterPinnedSessions,
  groupProjectsForMachine,
  sessionCompositeKey,
  splitProjectsByActivity,
} from "../views/sorting.js";
import { projectExpandKey } from "../views/workspaceState.js";
import type {
  ActiveProjectContext,
  PaneId,
  WorkbenchPaneState,
  WorkbenchState,
  WorkbenchTab,
} from "../workbench/types.js";
import {
  clampSplitRatio,
  closeWorkbenchTab,
  coworkersTab,
  createInitialWorkbenchState,
  DEFAULT_SPLIT_RATIO,
  diffTab,
  fileTab,
  focusWorkbenchPane,
  getActiveTab,
  inboxTab,
  moveTabToOtherPane,
  openWorkbenchTab,
  projectTab,
  reorderOrMoveWorkbenchTab,
  resolveRightFileTreeProjectContext,
  selectWorkbenchTab,
  sessionTabFromSummary,
  splitActivePaneTab,
  tasksTab,
} from "../workbench/workbenchState.js";

interface Props {
  client: HydraClient;
  vault: VaultKeyManager;
  machines: MachineInfo[];
  sessions: SessionSummary[];
  actionableCount: number;
  selectedMachineId: string | null;
  expandedProjectIds: Record<string, boolean>;
  unlocked: boolean;
  bannerErr: string;
  onDismissBannerErr: () => void;
  onSelectMachine: (machineId: string) => void;
  onToggleExpandProject: (machineId: string, projectId: string) => void;
  onTogglePin: (s: SessionSummary) => void;
  onDismissError?: (s: SessionSummary) => Promise<string | null> | void;
  onToggleMode: (machineId: string, nextMode: "control" | "readonly") => void;
  onOpenAddMachine: () => void;
  onOpenSettings?: (section?: SettingsSection) => void;
  skillsNeedsUpdate?: boolean;
  releaseUpdateAvailable?: boolean;
  onOpenNewSession: (opts?: { machineId?: string; projectPath?: string; agent?: string }) => void;
  onToggleUnlock: () => void;
  onRequestUnlock: () => void;
  onLogout: () => void;
  onSessionChanged: () => void;
  onSessionRebound?: (oldSessionKey: string, nextSummary: SessionSummary) => void;
  reboundEvent?: { oldKey: string; next: SessionSummary; seq: number } | null;
  syncGeneration?: number;
  externalOpenSession?: SessionSummary | null;
  onConsumeExternalOpenSession?: () => void;
  tasksNeedsYouCount: number;
  tasksNeedsYouByMachine: Record<string, number>;
  onTasksNeedsYouCountChange: (machineId: string, count: number) => void;
  onTasksVisibleChange?: (visible: boolean) => void;
  externalOpenTasksSeq?: number;
  coworkersNeedsBossCount?: number;
  onCoworkersNeedsBossCountChange?: (
    machineId: string,
    count: number,
    rooms?: ReadonlyArray<WorkroomSummary>
  ) => void;
}

type DropIndicatorState = TabDropIndicatorState;

export function DesktopWorkbench({
  client,
  vault,
  machines,
  sessions,
  actionableCount,
  selectedMachineId,
  expandedProjectIds,
  unlocked,
  bannerErr,
  onDismissBannerErr,
  onSelectMachine,
  onToggleExpandProject,
  onTogglePin,
  onDismissError,
  onToggleMode,
  onOpenAddMachine,
  onOpenSettings,
  skillsNeedsUpdate = false,
  releaseUpdateAvailable = false,
  onOpenNewSession,
  onToggleUnlock,
  onRequestUnlock,
  onLogout,
  onSessionChanged,
  onSessionRebound,
  reboundEvent = null,
  syncGeneration = 0,
  externalOpenSession,
  onConsumeExternalOpenSession,
  tasksNeedsYouCount,
  tasksNeedsYouByMachine,
  onTasksNeedsYouCountChange,
  onTasksVisibleChange,
  externalOpenTasksSeq = 0,
  coworkersNeedsBossCount = 0,
  onCoworkersNeedsBossCountChange,
}: Props) {
  const { t, locale, setLocale } = useTranslation();
  const [wb, setWb] = useState<WorkbenchState>(() => {
    const base = createInitialWorkbenchState();
    if (typeof window !== "undefined") {
      if (window.location.hash === "#tasks" || window.location.hash.includes("s=tasks")) {
        return openWorkbenchTab(base, tasksTab(), "active");
      }
      if (
        window.location.hash === "#coworkers" ||
        window.location.hash.includes("s=coworkers")
      ) {
        return openWorkbenchTab(base, coworkersTab(), "active");
      }
    }
    return base;
  });
  const [manualProjectCtx, setManualProjectCtx] = useState<ActiveProjectContext | null>(null);
  const [projectFilters, setProjectFilters] = useState<
    Record<string, { agentFilter: string; showAutomated: boolean }>
  >({});
  const [fallbackSessions, setFallbackSessions] = useState<Record<string, SessionSummary>>({});
  const [draggingSplit, setDraggingSplit] = useState(false);
  const [dragTab, setDragTab] = useState<{ paneId: PaneId; tabId: string } | null>(null);
  const [dropIndicator, setDropIndicator] = useState<DropIndicatorState | null>(null);
  const [pendingChatFile, setPendingChatFile] = useState<
    (ExternalFileAttachmentRequest & { sessionKey: string }) | null
  >(null);
  const extFileSeqRef = useRef(0);
  const prevExternalOpenTasksSeqRef = useRef(externalOpenTasksSeq);

  const findVisibleNativeSessionKey = useCallback(
    (machineId: string, projectPath: string): string | null => {
      const orderedPanes = [
        ...wb.panes.filter((p) => p.id === wb.activePaneId),
        ...wb.panes.filter((p) => p.id !== wb.activePaneId),
      ];
      for (const pane of orderedPanes) {
        const active =
          pane.tabs.find((t) => t.id === pane.activeTabId) ?? pane.tabs[0] ?? null;
        if (!active || active.kind !== "session") continue;
        const sKey = `${active.machineId}:${active.agentType}:${active.sessionId}`;
        const live =
          sessions.find((s) => sessionCompositeKey(s) === sKey) ?? fallbackSessions[sKey];
        if (
          live &&
          live.machine_id === machineId &&
          live.project_path === projectPath &&
          live.control_mode === "native"
        ) {
          return sKey;
        }
      }
      return null;
    },
    [wb.panes, wb.activePaneId, sessions, fallbackSessions]
  );

  const attachFileToVisibleSession = useCallback(
    (machineId: string, projectPath: string, filePath: string, startLine?: number, endLine?: number) => {
      const targetKey = findVisibleNativeSessionKey(machineId, projectPath);
      if (!targetKey) return;
      setPendingChatFile({
        id: ++extFileSeqRef.current,
        sessionKey: targetKey,
        path: filePath,
        startLine,
        endLine,
      });
    },
    [findVisibleNativeSessionKey]
  );

  const centerAreaRef = useRef<HTMLDivElement | null>(null);

  const updateDropIndicator = useCallback((next: DropIndicatorState | null) => {
    setDropIndicator((prev) => {
      if (prev === next) return prev;
      if (
        prev &&
        next &&
        prev.paneId === next.paneId &&
        prev.index === next.index &&
        prev.edge === next.edge
      ) {
        return prev;
      }
      return next;
    });
  }, []);

  const isTabDragEvent = useCallback(
    (ev: React.DragEvent): boolean => {
      if (!dragTab) return false;
      const types = ev.dataTransfer?.types;
      if (!types) return false;
      return Array.from(types).includes(TAB_DRAG_MIME);
    },
    [dragTab]
  );

  // Guard against stuck drag state if a dragged tab unmounts before dragend fires
  useEffect(() => {
    if (!dragTab) return;
    const clearDrag = () => {
      setDragTab(null);
      setDropIndicator(null);
    };
    window.addEventListener("dragend", clearDrag);
    window.addEventListener("drop", clearDrag);
    return () => {
      window.removeEventListener("dragend", clearDrag);
      window.removeEventListener("drop", clearDrag);
    };
  }, [dragTab]);

  // Open newly created session in a tab if triggered from modal
  useEffect(() => {
    if (!externalOpenSession) return;
    const key = sessionCompositeKey(externalOpenSession);
    setFallbackSessions((prev) => ({ ...prev, [key]: externalOpenSession }));
    setWb((prev) => openWorkbenchTab(prev, sessionTabFromSummary(externalOpenSession), "active"));
    onConsumeExternalOpenSession?.();
  }, [externalOpenSession, onConsumeExternalOpenSession]);

  // Open or focus Tasks tab when requested externally (e.g. clicking an approval toast).
  useEffect(() => {
    if (externalOpenTasksSeq > 0 && externalOpenTasksSeq !== prevExternalOpenTasksSeqRef.current) {
      prevExternalOpenTasksSeqRef.current = externalOpenTasksSeq;
      setWb((prev) => openWorkbenchTab(prev, tasksTab(), "active"));
    }
  }, [externalOpenTasksSeq]);

  // Seamlessly swap any open session tab in place when an ACP session rebinds after rewind.
  useEffect(() => {
    if (!reboundEvent) return;
    const { oldKey, next } = reboundEvent;
    const newKey = sessionCompositeKey(next);
    const nextTab = sessionTabFromSummary(next);
    setFallbackSessions((prev) => {
      const updated = { ...prev, [newKey]: next };
      delete updated[oldKey];
      return updated;
    });
    setWb((prev) => {
      let changed = false;
      const panes = prev.panes.map((pane) => {
        let paneChanged = false;
        let nextActiveTabId = pane.activeTabId;
        const tabs = pane.tabs.map((tab) => {
          if (
            tab.kind === "session" &&
            `${tab.machineId}:${tab.agentType}:${tab.sessionId}` === oldKey
          ) {
            paneChanged = true;
            if (pane.activeTabId === tab.id) {
              nextActiveTabId = nextTab.id;
            }
            return nextTab;
          }
          return tab;
        });
        if (!paneChanged) return pane;
        changed = true;
        return { ...pane, tabs, activeTabId: nextActiveTabId };
      });
      return changed ? { ...prev, panes } : prev;
    });
  }, [reboundEvent]);

  // Global desktop workbench keyboard shortcuts:
  // Cmd/Ctrl+B: toggle left Project/Session rail
  // Cmd/Ctrl+Shift+E: toggle right File Tree rail
  // Cmd/Ctrl+\: split active tab right
  // Alt+W: close active tab
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      // Do not fire workbench shortcuts while a modal dialog is open.
      if (document.querySelector('[role="dialog"]')) return;
      const mod = e.metaKey || e.ctrlKey;
      if (mod && !e.shiftKey && e.key.toLowerCase() === "b") {
        e.preventDefault();
        setWb((prev) => ({ ...prev, leftSidebarOpen: !prev.leftSidebarOpen }));
        return;
      }
      if (mod && e.shiftKey && e.key.toLowerCase() === "e") {
        e.preventDefault();
        setWb((prev) => ({ ...prev, rightSidebarOpen: !prev.rightSidebarOpen }));
        return;
      }
      if (mod && e.key === "\\") {
        e.preventDefault();
        setWb((prev) => splitActivePaneTab(prev, prev.activePaneId));
        return;
      }
      if (e.altKey && !mod && e.key.toLowerCase() === "w") {
        e.preventDefault();
        setWb((prev) => {
          const activePane =
            prev.panes.find((p) => p.id === prev.activePaneId) ?? prev.panes[0];
          if (!activePane?.activeTabId) return prev;
          return closeWorkbenchTab(prev, activePane.id, activePane.activeTabId);
        });
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, []);

  const activeMachine = useMemo(() => {
    if (machines.length === 0) return null;
    if (selectedMachineId) {
      const found = machines.find((m) => m.machine_id === selectedMachineId);
      if (found) return found;
    }
    return machines.find((m) => m.online) ?? machines[0];
  }, [machines, selectedMachineId]);

  const activeMachineId = activeMachine?.machine_id ?? null;

  const machineSessions = useMemo(
    () => (activeMachineId ? sessions.filter((s) => s.machine_id === activeMachineId) : []),
    [sessions, activeMachineId]
  );

  const pinnedSessions = useMemo(
    () => filterPinnedSessions(machineSessions),
    [machineSessions]
  );

  const unreadByMachine = useMemo(() => countUnreadByMachine(sessions), [sessions]);

  // Reset manual right-sidebar project override when switching the global machine.
  useEffect(() => {
    setManualProjectCtx((prev) =>
      prev && prev.machineId !== activeMachineId ? null : prev
    );
  }, [activeMachineId]);

  const isTasksTabVisible = useMemo(
    () =>
      wb.panes.some((pane) => {
        const currentTab =
          pane.tabs.find((t) => t.id === pane.activeTabId) ?? pane.tabs[0] ?? null;
        return currentTab?.kind === "tasks";
      }),
    [wb.panes]
  );

  useEffect(() => {
    onTasksVisibleChange?.(isTasksTabVisible);
  }, [isTasksTabVisible, onTasksVisibleChange]);

  useEffect(() => {
    return () => {
      onTasksVisibleChange?.(false);
    };
  }, [onTasksVisibleChange]);

  const handleActiveTasksNeedsYouCountChange = useCallback(
    (count: number) => {
      if (activeMachineId) {
        onTasksNeedsYouCountChange(activeMachineId, count);
      }
    },
    [activeMachineId, onTasksNeedsYouCountChange]
  );

  const availableProjects = useMemo<ActiveProjectContext[]>(() => {
    if (!activeMachineId) return [];
    const groups = groupProjectsForMachine(machineSessions, activeMachineId, 1);
    const { active } = splitProjectsByActivity(groups);
    const source = active.length > 0 ? active : groups;
    return source.map((g) => ({
      machineId: g.machineId,
      projectId: g.projectId,
      projectName: g.projectName,
      projectPath: g.projectPath,
    }));
  }, [machineSessions, activeMachineId]);

  const rightFileTreeProject = useMemo(
    () => resolveRightFileTreeProjectContext(wb, manualProjectCtx, availableProjects[0] ?? null),
    [wb, manualProjectCtx, availableProjects]
  );

  const activeTab = useMemo(() => getActiveTab(wb), [wb]);
  const activeSessionKey =
    activeTab?.kind === "session"
      ? `${activeTab.machineId}:${activeTab.agentType}:${activeTab.sessionId}`
      : null;
  const focusedProject =
    activeTab?.kind === "project"
      ? { machineId: activeTab.machineId, projectId: activeTab.projectId }
      : null;
  const activeFilePath = activeTab?.kind === "file" ? activeTab.filePath : null;

  const openSession = useCallback(
    (s: SessionSummary, target: "active" | "side" | PaneId = "active") => {
      const key = sessionCompositeKey(s);
      setFallbackSessions((prev) => ({ ...prev, [key]: s }));
      setWb((prev) => openWorkbenchTab(prev, sessionTabFromSummary(s), target));
    },
    []
  );

  const openProject = useCallback(
    (machineId: string, projectId: string) => {
      const sample =
        sessions.find(
          (s) => s.machine_id === machineId && s.project_id === projectId && !s.is_bot
        ) ??
        sessions.find((s) => s.machine_id === machineId && s.project_id === projectId);
      const tab = projectTab({
        machineId,
        projectId,
        projectName: sample?.project_name || projectId,
        projectPath: sample?.project_path || "",
      });
      setWb((prev) => openWorkbenchTab(prev, tab, "active"));
    },
    [sessions]
  );

  const openFileInWorkbench = useCallback(
    (
      proj: ActiveProjectContext,
      relPath: string,
      target: "active" | "side" | PaneId = "active",
      range?: { start?: number; end?: number }
    ) => {
      const tab = fileTab({
        machineId: proj.machineId,
        projectPath: proj.projectPath,
        projectName: proj.projectName,
        filePath: relPath,
        highlightStart: range?.start,
        highlightEnd: range?.end,
      });
      setWb((prev) => openWorkbenchTab(prev, tab, target));
    },
    []
  );

  const openDiffInWorkbench = useCallback(
    (proj: ActiveProjectContext, target: "active" | "side" | PaneId = "side") => {
      const tab = diffTab({
        machineId: proj.machineId,
        projectPath: proj.projectPath,
        projectName: proj.projectName,
      });
      setWb((prev) => openWorkbenchTab(prev, tab, target));
    },
    []
  );

  // Draggable resize sash handlers (primary button only, cleanly cancelled on OS interruption)
  const handleSashPointerDown = (e: React.PointerEvent<HTMLDivElement>) => {
    if (e.button !== 0) return;
    e.preventDefault();
    e.currentTarget.setPointerCapture(e.pointerId);
    setDraggingSplit(true);
  };

  const handleSashPointerMove = (e: React.PointerEvent<HTMLDivElement>) => {
    if (!draggingSplit || !centerAreaRef.current) return;
    const rect = centerAreaRef.current.getBoundingClientRect();
    if (rect.width <= 0) return;
    const ratio = (e.clientX - rect.left) / rect.width;
    setWb((prev) => ({ ...prev, splitRatio: clampSplitRatio(ratio) }));
  };

  const endSashDrag = (e: React.PointerEvent<HTMLDivElement>) => {
    if (!draggingSplit) return;
    try {
      if (e.currentTarget.hasPointerCapture(e.pointerId)) {
        e.currentTarget.releasePointerCapture(e.pointerId);
      }
    } catch {
      // ignore if already released
    }
    setDraggingSplit(false);
  };

  const renderTabIcon = (tab: WorkbenchTab) => {
    switch (tab.kind) {
      case "inbox":
        return <InboxIcon className="h-3.5 w-3.5 text-fg-muted shrink-0" />;
      case "tasks":
        return <Workflow className="h-3.5 w-3.5 text-accent-text shrink-0" />;
      case "coworkers":
        return <Users className="h-3.5 w-3.5 text-accent-text shrink-0" />;
      case "project":
        return <Folder className="h-3.5 w-3.5 text-fg-muted shrink-0" />;
      case "session": {
        const live = sessions.find(
          (s) =>
            s.machine_id === tab.machineId &&
            s.agent_type === tab.agentType &&
            s.session_id === tab.sessionId
        );
        return (
          <span className="inline-flex items-center gap-1.5 shrink-0">
            {live && <StatusDot session={live} />}
            <AgentIcon agent={tab.agentType} size="sm" />
          </span>
        );
      }
      case "file":
        return tab.filePath.toLowerCase().endsWith(".md") ? (
          <FileText className="h-3.5 w-3.5 text-accent-text shrink-0" />
        ) : (
          <FileCode2 className="h-3.5 w-3.5 text-fg-muted shrink-0" />
        );
      case "diff":
        return <GitCompare className="h-3.5 w-3.5 text-success shrink-0" />;
    }
  };

  const renderTabBody = (pane: WorkbenchPaneState, tab: WorkbenchTab) => {
    switch (tab.kind) {
      case "inbox":
        return (
          <div className="h-full overflow-y-auto">
            <InboxView
              machines={machines}
              sessions={machineSessions}
              activeSessionKey={activeSessionKey}
              onSelectSession={(s) => openSession(s, pane.id)}
              onTogglePin={onTogglePin}
              onDismissError={onDismissError}
            />
          </div>
        );

      case "tasks":
        return (
          <TasksView
            key={activeMachineId ?? "none"}
            client={client}
            vault={vault}
            machines={machines}
            selectedMachineId={activeMachineId}
            onRequestUnlock={onRequestUnlock}
            onNeedsYouCountChange={handleActiveTasksNeedsYouCountChange}
            onOpenMachineSettings={
              onOpenSettings ? () => onOpenSettings("machine_skills") : undefined
            }
            skillsNeedsUpdate={skillsNeedsUpdate}
            onOpenBotSession={(opts) => {
              const sKey = `${opts.machineId}:${opts.agentType}:${opts.sessionId}`;
              const existing = sessions.find((s) => sessionCompositeKey(s) === sKey);
              const target: SessionSummary = existing ?? {
                machine_id: opts.machineId,
                agent_type: opts.agentType,
                project_id: opts.projectPath || "bot-task",
                project_name: opts.projectPath.split("/").filter(Boolean).pop() || "Bot Task",
                project_path: opts.projectPath,
                is_git_repo: true,
                session_id: opts.sessionId,
                title: opts.title,
                status: opts.status ?? "idle",
                control_mode: "managed",
                is_automated: true,
                is_bot: true,
                last_content_seq: 0,
                last_read_seq: 0,
                has_unread: false,
                watched: false,
                last_completed_at: Math.floor(Date.now() / 1000),
              };
              setFallbackSessions((prev) => ({ ...prev, [sKey]: target }));
              openSession(target, "side");
            }}
          />
        );

      case "coworkers":
        return (
          <CoworkersView
            key={activeMachineId ?? "none"}
            client={client}
            vault={vault}
            machines={machines}
            selectedMachineId={activeMachineId}
            onRequestUnlock={onRequestUnlock}
            onNeedsBossCountChange={onCoworkersNeedsBossCountChange}
            syncGeneration={syncGeneration}
            onBrowseWorkspace={({ machineId, mount, effectivePath }) => {
              setManualProjectCtx({
                machineId,
                projectPath: effectivePath,
                projectName: mount.label || effectivePath.split("/").filter(Boolean).pop() || "Workspace",
              });
              setWb((prev) => ({
                ...focusWorkbenchPane(prev, pane.id),
                rightSidebarOpen: true,
              }));
            }}
            onOpenWorkspaceDiff={({ machineId, mount, effectivePath }) => {
              openDiffInWorkbench(
                {
                  machineId,
                  projectPath: effectivePath,
                  projectName:
                    mount.label || effectivePath.split("/").filter(Boolean).pop() || "Workspace",
                },
                "side"
              );
            }}
            onOpenFileLink={({ machineId, projectPath, projectName, link }) => {
              openFileInWorkbench(
                { machineId, projectPath, projectName },
                link.path,
                "side",
                { start: link.startLine, end: link.endLine }
              );
            }}
          />
        );

      case "project": {
        const filterKey = projectExpandKey(tab.machineId, tab.projectId);
        const fState = projectFilters[filterKey] ?? {
          agentFilter: "all",
          showAutomated: false,
        };
        const machineObj = machines.find((m) => m.machine_id === tab.machineId) ?? null;
        return (
          <div className="h-full overflow-y-auto">
            <ProjectDetailView
              machine={machineObj}
              sessions={sessions}
              machineId={tab.machineId}
              projectId={tab.projectId}
              agentFilter={fState.agentFilter}
              showAutomated={fState.showAutomated}
              activeSessionKey={activeSessionKey}
              onBack={() => setWb((prev) => closeWorkbenchTab(prev, pane.id, tab.id))}
              onChangeAgentFilter={(agent) =>
                setProjectFilters((prev) => ({
                  ...prev,
                  [filterKey]: { ...fState, agentFilter: agent },
                }))
              }
              onToggleShowAutomated={() =>
                setProjectFilters((prev) => ({
                  ...prev,
                  [filterKey]: { ...fState, showAutomated: !fState.showAutomated },
                }))
              }
              onSelectSession={(s) => openSession(s, pane.id)}
              onTogglePin={onTogglePin}
              onOpenNewSession={(opts) => onOpenNewSession(opts)}
            />
          </div>
        );
      }

      case "session": {
        const sKey = `${tab.machineId}:${tab.agentType}:${tab.sessionId}`;
        const live =
          sessions.find((s) => sessionCompositeKey(s) === sKey) ?? fallbackSessions[sKey];
        if (!live) {
          return (
            <div className="h-full flex items-center justify-center text-xs text-fg-muted">
              {t("workbench.sessionUnavailable")}
            </div>
          );
        }
        const projCtx: ActiveProjectContext = {
          machineId: live.machine_id,
          projectId: live.project_id,
          projectName: live.project_name || live.project_id,
          projectPath: live.project_path,
        };
        return (
          <SessionChatView
            client={client}
            vault={vault}
            session={live}
            machine={machines.find((m) => m.machine_id === live.machine_id) ?? null}
            pinnedSessions={pinnedSessions}
            embeddedInTab
            onBack={() => setWb((prev) => closeWorkbenchTab(prev, pane.id, tab.id))}
            onSelectSession={(s) => openSession(s, pane.id)}
            onTogglePin={onTogglePin}
            onDismissError={onDismissError}
            onRequestUnlock={onRequestUnlock}
            onSessionChanged={onSessionChanged}
            onSessionRebound={onSessionRebound}
            syncGeneration={syncGeneration}
            onOpenFileLinkTab={(link: ParsedFileLink) =>
              openFileInWorkbench(projCtx, link.path, "side", {
                start: link.startLine,
                end: link.endLine,
              })
            }
            onOpenFilesPanel={() => {
              setManualProjectCtx(projCtx);
              setWb((prev) => ({ ...prev, rightSidebarOpen: !prev.rightSidebarOpen }));
            }}
            onOpenDiffTab={() => openDiffInWorkbench(projCtx, "side")}
            pendingExternalFile={
              pendingChatFile && pendingChatFile.sessionKey === sKey ? pendingChatFile : null
            }
            onConsumeExternalFile={() =>
              setPendingChatFile((prev) =>
                prev && pendingChatFile && prev.id === pendingChatFile.id ? null : prev
              )
            }
          />
        );
      }

      case "file": {
        const projCtx: ActiveProjectContext = {
          machineId: tab.machineId,
          projectName: tab.projectName,
          projectPath: tab.projectPath,
        };
        const canAttachFile = Boolean(
          findVisibleNativeSessionKey(tab.machineId, tab.projectPath)
        );
        return (
          <FileViewerContent
            client={client}
            machineId={tab.machineId}
            projectPath={tab.projectPath}
            filePath={tab.filePath}
            highlightStart={tab.highlightStart}
            highlightEnd={tab.highlightEnd}
            onOpenFileLink={(link) =>
              openFileInWorkbench(projCtx, link.path, pane.id, {
                start: link.startLine,
                end: link.endLine,
              })
            }
            onAttachToChat={
              canAttachFile
                ? (fp, sLine, eLine) =>
                    attachFileToVisibleSession(tab.machineId, tab.projectPath, fp, sLine, eLine)
                : undefined
            }
          />
        );
      }

      case "diff":
        return (
          <GitDiffContent
            client={client}
            machineId={tab.machineId}
            projectPath={tab.projectPath}
          />
        );
    }
  };

  const isSplit = wb.panes.length === 2;
  const onlineCount = useMemo(() => machines.filter((m) => m.online).length, [machines]);

  return (
    <div className="h-dvh w-screen flex flex-col bg-canvas text-fg overflow-hidden">
      {/* Global Top Header Bar: Brand + Global Machine Selector + Session/Vault Controls */}
      <header className="h-11 shrink-0 border-b border-line-subtle bg-surface-subtle px-3 flex items-center justify-between gap-3 select-none z-30">
        <div className="flex items-center gap-2 min-w-0">
          <button
            type="button"
            onClick={() =>
              setWb((prev) => ({ ...prev, leftSidebarOpen: !prev.leftSidebarOpen }))
            }
            title={
              wb.leftSidebarOpen
                ? t("nav.collapseSidebarShortcut")
                : t("nav.expandSidebarShortcut")
            }
            aria-label={wb.leftSidebarOpen ? t("nav.collapseSidebar") : t("nav.expandSidebar")}
            className="h-7 w-7 inline-flex items-center justify-center rounded-lg text-fg-muted hover:bg-hover hover:text-fg transition shrink-0"
          >
            {wb.leftSidebarOpen ? (
              <PanelLeftClose className="h-4 w-4" />
            ) : (
              <PanelLeftOpen className="h-4 w-4" />
            )}
          </button>

          <div className="flex items-center gap-2 shrink-0">
            <span
              className={`h-2 w-2 rounded-full ${
                onlineCount > 0 ? "bg-success-solid" : "bg-fg-faint"
              }`}
            />
            <span className="text-[13px] font-semibold tracking-tight text-fg">
              Hydra
            </span>
          </div>

          <span className="h-4 w-px bg-line mx-0.5 shrink-0" aria-hidden="true" />

          <GlobalMachineSelector
            machines={machines}
            activeMachine={activeMachine}
            unreadByMachine={unreadByMachine}
            tasksNeedsYouByMachine={tasksNeedsYouByMachine}
            onSelectMachine={onSelectMachine}
            onToggleMode={onToggleMode}
            onOpenAddMachine={onOpenAddMachine}
            onOpenSettings={onOpenSettings ? () => onOpenSettings() : undefined}
            skillsNeedsUpdate={skillsNeedsUpdate}
            releaseUpdateAvailable={releaseUpdateAvailable}
          />
        </div>

        <div className="flex items-center gap-1.5 shrink-0">
          {activeMachine?.online && (
            <button
              type="button"
              onClick={() => onOpenNewSession({ machineId: activeMachine.machine_id })}
              title={t("nav.newSessionTitle")}
              className="h-7 inline-flex items-center gap-1 rounded-lg border border-line bg-surface hover:bg-elevated px-2.5 text-xs font-medium text-fg transition"
            >
              <Plus className="h-3.5 w-3.5" />
              <span>{t("nav.newSession")}</span>
            </button>
          )}
          <button
            type="button"
            data-testid="header-locale-toggle"
            onClick={() => setLocale(locale === "en" ? "zh-CN" : "en")}
            aria-label={t("locale.toggleAria")}
            title={t("locale.switchTo", {
              lang: locale === "en" ? "简体中文" : "English",
            })}
            className="h-7 inline-flex items-center gap-1 rounded-lg border border-line px-2 text-[11px] font-medium text-fg-muted hover:bg-hover hover:text-fg transition"
          >
            <Languages className="h-3.5 w-3.5" />
            <span>{locale === "en" ? "EN" : "中"}</span>
          </button>
          <button
            type="button"
            onClick={onToggleUnlock}
            title={unlocked ? t("nav.signingKeyUnlocked") : t("nav.unlockSigningKey")}
            className={`h-7 inline-flex items-center gap-1.5 rounded-lg border px-2.5 text-[11px] font-medium transition ${
              unlocked
                ? "border-success-line bg-success-subtle text-success hover:opacity-90"
                : "border-warning-line bg-warning-subtle text-warning hover:opacity-90"
            }`}
          >
            {unlocked ? <KeyRound className="h-3.5 w-3.5" /> : <Lock className="h-3.5 w-3.5" />}
            <span>{unlocked ? t("nav.unlocked") : t("nav.unlockKey")}</span>
          </button>
          <button
            type="button"
            onClick={onLogout}
            title={t("nav.logout")}
            aria-label={t("nav.logout")}
            className="h-7 w-7 inline-flex items-center justify-center rounded-lg border border-line text-fg-muted hover:bg-hover hover:text-fg transition"
          >
            <LogOut className="h-3.5 w-3.5" />
          </button>
        </div>
      </header>

      {/* Main 3-Zone Workbench Body */}
      <div className="flex-1 min-h-0 flex overflow-hidden">
        {/* Zone 1: Left Collapsible Rail (Project / Session perspective for active machine) */}
        <DesktopSidebar
          machines={machines}
          sessions={machineSessions}
          actionableCount={actionableCount}
          section={
            activeTab?.kind === "inbox"
              ? "inbox"
              : activeTab?.kind === "tasks"
              ? "tasks"
              : activeTab?.kind === "coworkers"
              ? "coworkers"
              : "workspace"
          }
          selectedMachineId={activeMachineId}
          expandedProjectIds={expandedProjectIds}
          focusedProject={focusedProject}
          activeSessionKey={activeSessionKey}
          collapsed={!wb.leftSidebarOpen}
          onOpenInbox={() => setWb((prev) => openWorkbenchTab(prev, inboxTab(), "active"))}
          onOpenTasks={() => setWb((prev) => openWorkbenchTab(prev, tasksTab(), "active"))}
          tasksNeedsYouCount={tasksNeedsYouCount}
          onOpenCoworkers={() => setWb((prev) => openWorkbenchTab(prev, coworkersTab(), "active"))}
          coworkersNeedsBossCount={coworkersNeedsBossCount}
          onToggleExpandProject={onToggleExpandProject}
          onOpenProjectHistory={openProject}
          onSelectSession={(s) => openSession(s, "active")}
        />

        {/* Zone 2: Center Multi-Tab + Resizable Split Panes */}
        <div className="flex-1 min-w-0 flex flex-col h-full overflow-hidden">
        {bannerErr && (
          <div role="alert" className="shrink-0 px-3 py-2 border-b border-danger-line bg-danger-subtle">
            <div className="flex items-center justify-between gap-2 text-xs text-danger">
              <span className="font-mono break-all">{bannerErr}</span>
              <button
                type="button"
                onClick={onDismissBannerErr}
                className="text-[11px] text-danger hover:text-fg shrink-0 transition"
              >
                {t("common.dismiss")}
              </button>
            </div>
          </div>
        )}

        <div
          ref={centerAreaRef}
          className={`flex-1 min-h-0 flex overflow-hidden ${draggingSplit ? "select-none" : ""}`}
        >
          {wb.panes.map((pane, idx) => {
            const isFocused = wb.activePaneId === pane.id;
            const isRightmostPane = idx === wb.panes.length - 1;
            const currentTab =
              pane.tabs.find((t) => t.id === pane.activeTabId) ?? pane.tabs[0] ?? null;

            const style: React.CSSProperties = isSplit
              ? {
                  width:
                    idx === 0
                      ? `${wb.splitRatio * 100}%`
                      : `${(1 - wb.splitRatio) * 100}%`,
                }
              : { flex: 1 };

            return (
              <React.Fragment key={pane.id}>
                {/* Draggable resize sash between primary & secondary panes */}
                {idx === 1 && (
                  <div
                    role="separator"
                    aria-orientation="vertical"
                    aria-label={t("workbench.resizeSplitPanesAria")}
                    title={t("workbench.resizeSplitPanesTitle")}
                    onPointerDown={handleSashPointerDown}
                    onPointerMove={handleSashPointerMove}
                    onPointerUp={endSashDrag}
                    onPointerCancel={endSashDrag}
                    onLostPointerCapture={() => setDraggingSplit(false)}
                    onDoubleClick={() =>
                      setWb((prev) => ({ ...prev, splitRatio: DEFAULT_SPLIT_RATIO }))
                    }
                    className="group relative w-1 shrink-0 cursor-col-resize bg-transparent flex items-stretch justify-center z-10"
                  >
                    <span
                      className={`w-px h-full transition ${
                        draggingSplit
                          ? "bg-accent shadow-[0_0_6px_var(--accent-border)]"
                          : "bg-line-subtle group-hover:bg-accent/70"
                      }`}
                    />
                  </div>
                )}

                <section
                  data-pane={pane.id}
                  onMouseDown={() => setWb((prev) => focusWorkbenchPane(prev, pane.id))}
                  style={style}
                  className="min-w-0 flex flex-col h-full overflow-hidden bg-canvas"
                >
                  {/* 36px VS Code / Orca Tab Bar (supports horizontal scroll, overflow controls, drag reorder & cross-pane drag-drop) */}
                  <WorkbenchPaneTabBar
                    pane={pane}
                    currentTab={currentTab}
                    sessions={sessions}
                    isSplit={isSplit}
                    isFocused={isFocused}
                    isRightmostPane={isRightmostPane}
                    rightSidebarOpen={wb.rightSidebarOpen}
                    dragTab={dragTab}
                    dropIndicator={dropIndicator}
                    isTabDragEvent={isTabDragEvent}
                    renderTabIcon={renderTabIcon}
                    onStartTabDrag={(paneId, tabId) => setDragTab({ paneId, tabId })}
                    onUpdateDropIndicator={updateDropIndicator}
                    onDropTab={(params) =>
                      setWb((prev) => reorderOrMoveWorkbenchTab(prev, params))
                    }
                    onEndTabDrag={() => {
                      setDragTab(null);
                      updateDropIndicator(null);
                    }}
                    onSelectTab={(paneId, tabId) =>
                      setWb((prev) => selectWorkbenchTab(prev, paneId, tabId))
                    }
                    onCloseTab={(paneId, tabId) =>
                      setWb((prev) => closeWorkbenchTab(prev, paneId, tabId))
                    }
                    onSplitRight={(paneId) =>
                      setWb((prev) => splitActivePaneTab(prev, paneId))
                    }
                    onMoveTabToOtherPane={(paneId, tabId) =>
                      setWb((prev) => moveTabToOtherPane(prev, paneId, tabId))
                    }
                    onToggleRightSidebar={() =>
                      setWb((prev) => ({
                        ...prev,
                        rightSidebarOpen: !prev.rightSidebarOpen,
                      }))
                    }
                  />

                  {/* Active Tab Content (plus right-edge drop overlay when dragging a tab in single-pane mode) */}
                  <div
                    className="relative flex-1 min-h-0 overflow-hidden"
                    onDragOver={(ev) => {
                      if (!isTabDragEvent(ev) || isSplit || pane.tabs.length <= 1) return;
                      const rect = ev.currentTarget.getBoundingClientRect();
                      if (ev.clientX >= rect.left + rect.width * 0.65) {
                        ev.preventDefault();
                        ev.dataTransfer.dropEffect = "move";
                        updateDropIndicator({ paneId: "secondary", index: 0, edge: "split-right" });
                      } else if (dropIndicator?.edge === "split-right") {
                        updateDropIndicator(null);
                      }
                    }}
                    onDragLeave={(ev) => {
                      if (!dragTab) return;
                      if (!ev.currentTarget.contains(ev.relatedTarget as Node | null)) {
                        updateDropIndicator(null);
                      }
                    }}
                    onDrop={(ev) => {
                      if (!isTabDragEvent(ev) || !dragTab || isSplit || pane.tabs.length <= 1) return;
                      const rect = ev.currentTarget.getBoundingClientRect();
                      if (ev.clientX >= rect.left + rect.width * 0.65) {
                        ev.preventDefault();
                        setWb((prev) =>
                          reorderOrMoveWorkbenchTab(prev, {
                            fromPaneId: dragTab.paneId,
                            tabId: dragTab.tabId,
                            toPaneId: "secondary",
                          })
                        );
                        setDragTab(null);
                        updateDropIndicator(null);
                      }
                    }}
                  >
                    {currentTab ? renderTabBody(pane, currentTab) : null}
                    {dragTab && !isSplit && pane.tabs.length > 1 && dropIndicator?.edge === "split-right" && (
                      <div
                        aria-hidden="true"
                        className="pointer-events-none absolute inset-y-2 right-2 w-[38%] rounded-xl border border-accent-line bg-accent-subtle backdrop-blur-[1px] flex items-center justify-center text-xs font-medium text-accent-text"
                      >
                        {t("workbench.paneDropSplit")}
                      </div>
                    )}
                  </div>
                </section>
              </React.Fragment>
            );
          })}
        </div>
      </div>

      {/* Zone 3: Right Independent Collapsible File Tree Rail (0px when closed) */}
      {wb.rightSidebarOpen && (
        <RightFileTreeSidebar
          client={client}
          project={rightFileTreeProject}
          availableProjects={availableProjects}
          selectedFilePath={activeFilePath}
          onSelectProject={(proj) => setManualProjectCtx(proj)}
          onOpenFile={(filePath, target) => {
            if (!rightFileTreeProject) return;
            openFileInWorkbench(rightFileTreeProject, filePath, target);
          }}
          onAttachFile={
            rightFileTreeProject &&
            findVisibleNativeSessionKey(
              rightFileTreeProject.machineId,
              rightFileTreeProject.projectPath
            )
              ? (filePath) =>
                  attachFileToVisibleSession(
                    rightFileTreeProject.machineId,
                    rightFileTreeProject.projectPath,
                    filePath
                  )
              : undefined
          }
          onOpenDiff={() => {
            if (!rightFileTreeProject) return;
            openDiffInWorkbench(rightFileTreeProject, "side");
          }}
          onClose={() => setWb((prev) => ({ ...prev, rightSidebarOpen: false }))}
        />
      )}
      </div>
    </div>
  );
}
