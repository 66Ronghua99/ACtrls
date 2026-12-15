import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  ArrowLeftRight,
  Bot,
  Columns2,
  FileCode2,
  FileText,
  Folder,
  GitCompare,
  Inbox as InboxIcon,
  KeyRound,
  Lock,
  LogOut,
  PanelLeftClose,
  PanelLeftOpen,
  PanelRightClose,
  PanelRightOpen,
  Plus,
  X,
} from "lucide-react";
import type {
  ACtrlsClient,
  MachineInfo,
  ParsedFileLink,
  SessionSummary,
  VaultKeyManager,
} from "@actrls/protocol";
import { DesktopSidebar } from "./DesktopSidebar.js";
import { GlobalMachineSelector } from "./GlobalMachineSelector.js";
import { RightFileTreeSidebar } from "./RightFileTreeSidebar.js";
import { FileViewerContent } from "./FileViewerContent.js";
import { GitDiffContent } from "./GitDiffContent.js";
import { AgentIcon, StatusDot } from "./AgentBadge.js";
import { InboxView } from "../views/InboxView.js";
import { ProjectDetailView } from "../views/ProjectDetailView.js";
import { SessionChatView, type ExternalFileAttachmentRequest } from "../views/SessionChatView.js";
import { TasksView } from "../views/TasksView.js";
import {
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
  resolveActiveProjectContext,
  selectWorkbenchTab,
  sessionTabFromSummary,
  splitActivePaneTab,
  tasksTab,
} from "../workbench/workbenchState.js";

interface Props {
  client: ACtrlsClient;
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
  onOpenSettings?: (section?: "machine_skills" | "system_updates") => void;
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
}

const TAB_DRAG_MIME = "application/x-actrls-tab";

type DropIndicatorState = {
  paneId: PaneId;
  index: number;
  edge?: "split-right";
};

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
}: Props) {
  const [wb, setWb] = useState<WorkbenchState>(() => {
    const base = createInitialWorkbenchState();
    if (
      typeof window !== "undefined" &&
      (window.location.hash === "#tasks" || window.location.hash.includes("s=tasks"))
    ) {
      return openWorkbenchTab(base, tasksTab(), "active");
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
  const [tasksNeedsYouCount, setTasksNeedsYouCount] = useState(0);
  const extFileSeqRef = useRef(0);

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

  const unreadByMachine = useMemo(() => {
    const counts: Record<string, number> = {};
    for (const s of sessions) {
      if (
        !s.is_automated &&
        (s.has_unread || s.status === "waiting_input" || s.status === "error")
      ) {
        counts[s.machine_id] = (counts[s.machine_id] ?? 0) + 1;
      }
    }
    return counts;
  }, [sessions]);

  // Reset manual right-sidebar project override when switching the global machine.
  useEffect(() => {
    setManualProjectCtx((prev) =>
      prev && prev.machineId !== activeMachineId ? null : prev
    );
  }, [activeMachineId]);

  // Reset tasks Needs You badge when switching the global machine so stale counts never leak.
  useEffect(() => {
    setTasksNeedsYouCount(0);
  }, [activeMachineId]);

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

  const derivedProjectCtx = useMemo(() => resolveActiveProjectContext(wb), [wb]);
  const rightFileTreeProject = derivedProjectCtx ?? manualProjectCtx ?? availableProjects[0] ?? null;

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
      const sample = sessions.find(
        (s) => s.machine_id === machineId && s.project_id === projectId
      );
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
        return <InboxIcon className="h-3.5 w-3.5 text-zinc-400 shrink-0" />;
      case "tasks":
        return <Bot className="h-3.5 w-3.5 text-indigo-400 shrink-0" />;
      case "project":
        return <Folder className="h-3.5 w-3.5 text-zinc-400 shrink-0" />;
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
          <FileText className="h-3.5 w-3.5 text-indigo-400/90 shrink-0" />
        ) : (
          <FileCode2 className="h-3.5 w-3.5 text-zinc-400 shrink-0" />
        );
      case "diff":
        return <GitCompare className="h-3.5 w-3.5 text-emerald-400/80 shrink-0" />;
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
            onNeedsYouCountChange={setTasksNeedsYouCount}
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
            <div className="h-full flex items-center justify-center text-xs text-zinc-500">
              Session is no longer available on this machine.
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
    <div className="h-dvh w-screen flex flex-col bg-[#090A0D] text-zinc-100 overflow-hidden">
      {/* Global Top Header Bar: Brand + Global Machine Selector + Session/Vault Controls */}
      <header className="h-11 shrink-0 border-b border-white/[0.06] bg-[#0D0F14] px-3 flex items-center justify-between gap-3 select-none z-30">
        <div className="flex items-center gap-2 min-w-0">
          <button
            type="button"
            onClick={() =>
              setWb((prev) => ({ ...prev, leftSidebarOpen: !prev.leftSidebarOpen }))
            }
            title={
              wb.leftSidebarOpen
                ? "Collapse sidebar (Cmd/Ctrl+B)"
                : "Expand sidebar (Cmd/Ctrl+B)"
            }
            aria-label={wb.leftSidebarOpen ? "Collapse sidebar" : "Expand sidebar"}
            className="h-7 w-7 inline-flex items-center justify-center rounded-lg text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100 transition shrink-0"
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
                onlineCount > 0 ? "bg-emerald-400/90" : "bg-zinc-600"
              }`}
            />
            <span className="text-[13px] font-semibold tracking-tight text-zinc-100">
              ACtrls
            </span>
          </div>

          <span className="h-4 w-px bg-white/[0.08] mx-0.5 shrink-0" aria-hidden="true" />

          <GlobalMachineSelector
            machines={machines}
            activeMachine={activeMachine}
            unreadByMachine={unreadByMachine}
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
              title="New Agent Session"
              className="h-7 inline-flex items-center gap-1 rounded-lg border border-white/[0.09] bg-white/[0.05] hover:bg-white/[0.1] px-2.5 text-xs font-medium text-zinc-100 transition"
            >
              <Plus className="h-3.5 w-3.5" />
              <span>New Session</span>
            </button>
          )}
          <button
            type="button"
            onClick={onToggleUnlock}
            title={unlocked ? "Signing Key Unlocked" : "Unlock Signing Key"}
            className={`h-7 inline-flex items-center gap-1.5 rounded-lg border px-2.5 text-[11px] font-medium transition ${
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
            className="h-7 w-7 inline-flex items-center justify-center rounded-lg border border-white/[0.07] text-zinc-400 hover:bg-white/[0.05] hover:text-zinc-100 transition"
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
          onToggleExpandProject={onToggleExpandProject}
          onOpenProjectHistory={openProject}
          onSelectSession={(s) => openSession(s, "active")}
        />

        {/* Zone 2: Center Multi-Tab + Resizable Split Panes */}
        <div className="flex-1 min-w-0 flex flex-col h-full overflow-hidden">
        {bannerErr && (
          <div role="alert" className="shrink-0 px-3 py-2 border-b border-rose-500/20 bg-rose-950/30">
            <div className="flex items-center justify-between gap-2 text-xs text-rose-200">
              <span className="font-mono break-all">{bannerErr}</span>
              <button
                type="button"
                onClick={onDismissBannerErr}
                className="text-[11px] text-rose-300 hover:text-white shrink-0"
              >
                Dismiss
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
                    aria-label="Resize split panes"
                    title="Drag to resize · Double-click to reset 50/50"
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
                          ? "bg-[#7C8AFF] shadow-[0_0_6px_rgba(124,138,255,0.6)]"
                          : "bg-white/[0.06] group-hover:bg-[#7C8AFF]/70"
                      }`}
                    />
                  </div>
                )}

                <section
                  data-pane={pane.id}
                  onMouseDown={() => setWb((prev) => focusWorkbenchPane(prev, pane.id))}
                  style={style}
                  className="min-w-0 flex flex-col h-full overflow-hidden bg-[#090A0D]"
                >
                  {/* 36px VS Code / Orca Tab Bar (supports drag reorder & cross-pane drag-drop) */}
                  <div
                    role="tablist"
                    aria-label={`${pane.id} workbench tabs`}
                    onDragOver={(e) => {
                      if (!isTabDragEvent(e)) return;
                      e.preventDefault();
                      e.dataTransfer.dropEffect = "move";
                      updateDropIndicator({ paneId: pane.id, index: pane.tabs.length });
                    }}
                    onDragLeave={(e) => {
                      if (!dragTab) return;
                      if (!e.currentTarget.contains(e.relatedTarget as Node | null)) {
                        updateDropIndicator(null);
                      }
                    }}
                    onDrop={(e) => {
                      if (!isTabDragEvent(e) || !dragTab) return;
                      e.preventDefault();
                      const targetIndex =
                        dropIndicator && dropIndicator.paneId === pane.id && !dropIndicator.edge
                          ? dropIndicator.index
                          : pane.tabs.length;
                      setWb((prev) =>
                        reorderOrMoveWorkbenchTab(prev, {
                          fromPaneId: dragTab.paneId,
                          tabId: dragTab.tabId,
                          toPaneId: pane.id,
                          toIndex: targetIndex,
                        })
                      );
                      setDragTab(null);
                      updateDropIndicator(null);
                    }}
                    className={`h-9 shrink-0 flex items-center justify-between border-b border-white/[0.06] bg-[#0D0F14] select-none transition ${
                      isSplit && isFocused ? "shadow-[inset_0_1px_0_rgba(124,138,255,0.35)]" : ""
                    }`}
                  >
                    <div className="flex-1 min-w-0 flex items-stretch h-full overflow-x-auto no-scrollbar">
                      {pane.tabs.map((tab, tabIdx) => {
                        const isActiveTab = tab.id === pane.activeTabId;
                        const isBeingDragged =
                          dragTab?.paneId === pane.id && dragTab?.tabId === tab.id;
                        const showDropBefore =
                          Boolean(dragTab) &&
                          dropIndicator?.paneId === pane.id &&
                          !dropIndicator.edge &&
                          dropIndicator.index === tabIdx;
                        const showDropAfter =
                          Boolean(dragTab) &&
                          dropIndicator?.paneId === pane.id &&
                          !dropIndicator.edge &&
                          tabIdx === pane.tabs.length - 1 &&
                          dropIndicator.index === pane.tabs.length;

                        const displayTitle =
                          tab.kind === "session"
                            ? sessions.find(
                                (s) =>
                                  s.machine_id === tab.machineId &&
                                  s.agent_type === tab.agentType &&
                                  s.session_id === tab.sessionId
                              )?.title || tab.title
                            : tab.title;

                        return (
                          <div
                            key={tab.id}
                            role="tab"
                            aria-selected={isActiveTab}
                            draggable
                            onDragStart={(ev) => {
                              ev.dataTransfer.effectAllowed = "move";
                              ev.dataTransfer.setData(
                                TAB_DRAG_MIME,
                                JSON.stringify({ paneId: pane.id, tabId: tab.id })
                              );
                              setDragTab({ paneId: pane.id, tabId: tab.id });
                            }}
                            onDragOver={(ev) => {
                              if (!isTabDragEvent(ev)) return;
                              ev.preventDefault();
                              ev.stopPropagation();
                              ev.dataTransfer.dropEffect = "move";
                              const rect = ev.currentTarget.getBoundingClientRect();
                              const insertIdx =
                                ev.clientX < rect.left + rect.width / 2 ? tabIdx : tabIdx + 1;
                              updateDropIndicator({ paneId: pane.id, index: insertIdx });
                            }}
                            onDrop={(ev) => {
                              if (!isTabDragEvent(ev) || !dragTab) return;
                              ev.preventDefault();
                              ev.stopPropagation();
                              const rect = ev.currentTarget.getBoundingClientRect();
                              const insertIdx =
                                ev.clientX < rect.left + rect.width / 2 ? tabIdx : tabIdx + 1;
                              setWb((prev) =>
                                reorderOrMoveWorkbenchTab(prev, {
                                  fromPaneId: dragTab.paneId,
                                  tabId: dragTab.tabId,
                                  toPaneId: pane.id,
                                  toIndex: insertIdx,
                                })
                              );
                              setDragTab(null);
                              updateDropIndicator(null);
                            }}
                            onDragEnd={() => {
                              setDragTab(null);
                              updateDropIndicator(null);
                            }}
                            onClick={() =>
                              setWb((prev) => selectWorkbenchTab(prev, pane.id, tab.id))
                            }
                            title={`${displayTitle} (drag to reorder or move between panes)`}
                            className={`group relative h-full min-w-[88px] max-w-[200px] shrink-0 flex items-center gap-1.5 px-2.5 border-r border-white/[0.05] cursor-grab active:cursor-grabbing transition text-[11.5px] ${
                              isBeingDragged ? "opacity-45" : ""
                            } ${
                              isActiveTab
                                ? `bg-[#171A21] ${
                                    isFocused
                                      ? "text-zinc-100 border-t-2 border-t-[#7C8AFF]"
                                      : "text-zinc-300 border-t-2 border-t-white/25"
                                  }`
                                : `${
                                    isFocused
                                      ? "text-zinc-400 hover:text-zinc-200"
                                      : "text-zinc-500 hover:text-zinc-300"
                                  } hover:bg-white/[0.03] border-t-2 border-t-transparent`
                            }`}
                          >
                            {showDropBefore && (
                              <span
                                aria-hidden="true"
                                className="pointer-events-none absolute left-0 top-0.5 bottom-0.5 w-0.5 rounded-full bg-[#7C8AFF] shadow-[0_0_6px_rgba(124,138,255,0.85)]"
                              />
                            )}
                            {showDropAfter && (
                              <span
                                aria-hidden="true"
                                className="pointer-events-none absolute right-0 top-0.5 bottom-0.5 w-0.5 rounded-full bg-[#7C8AFF] shadow-[0_0_6px_rgba(124,138,255,0.85)]"
                              />
                            )}
                            {renderTabIcon(tab)}
                            <span className="truncate font-medium flex-1">{displayTitle}</span>
                            <button
                              type="button"
                              draggable={false}
                              aria-label={`Close ${displayTitle}`}
                              onMouseDown={(ev) => ev.preventDefault()}
                              onDragStart={(ev) => ev.preventDefault()}
                              onClick={(ev) => {
                                ev.stopPropagation();
                                setWb((prev) => closeWorkbenchTab(prev, pane.id, tab.id));
                              }}
                              className={`h-4 w-4 inline-flex items-center justify-center rounded hover:bg-white/[0.12] text-zinc-400 hover:text-zinc-100 transition shrink-0 ${
                                isActiveTab ? "opacity-80" : "opacity-0 group-hover:opacity-100"
                              }`}
                            >
                              <X className="h-3 w-3 pointer-events-none" />
                            </button>
                          </div>
                        );
                      })}
                    </div>

                    {/* Pane actions: Split Right (also accepts tab drop to split!), Move Tab, Right File Tree Toggle */}
                    <div className="flex items-center gap-0.5 px-1.5 shrink-0 border-l border-white/[0.05]">
                      {currentTab && (
                        <button
                          type="button"
                          onClick={() => setWb((prev) => splitActivePaneTab(prev, pane.id))}
                          onDragOver={(ev) => {
                            if (!isTabDragEvent(ev) || isSplit || pane.tabs.length <= 1) return;
                            ev.preventDefault();
                            ev.stopPropagation();
                            ev.dataTransfer.dropEffect = "move";
                            updateDropIndicator({ paneId: "secondary", index: 0, edge: "split-right" });
                          }}
                          onDragLeave={(ev) => {
                            if (!dragTab) return;
                            if (!ev.currentTarget.contains(ev.relatedTarget as Node | null)) {
                              updateDropIndicator(null);
                            }
                          }}
                          onDrop={(ev) => {
                            if (!isTabDragEvent(ev) || !dragTab || isSplit || pane.tabs.length <= 1) return;
                            ev.preventDefault();
                            ev.stopPropagation();
                            setWb((prev) =>
                              reorderOrMoveWorkbenchTab(prev, {
                                fromPaneId: dragTab.paneId,
                                tabId: dragTab.tabId,
                                toPaneId: "secondary",
                              })
                            );
                            setDragTab(null);
                            updateDropIndicator(null);
                          }}
                          title="Split pane right (Cmd/Ctrl+\) · or drop a tab here to split"
                          aria-label="Split pane right"
                          className={`h-6 w-6 inline-flex items-center justify-center rounded transition ${
                            dropIndicator?.edge === "split-right"
                              ? "bg-[#7C8AFF]/25 text-[#9AA6FF]"
                              : "text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100"
                          }`}
                        >
                          <Columns2 className="h-3.5 w-3.5" />
                        </button>
                      )}
                      {isSplit && currentTab && (
                        <button
                          type="button"
                          onClick={() =>
                            setWb((prev) => moveTabToOtherPane(prev, pane.id, currentTab.id))
                          }
                          title="Move tab to other pane"
                          aria-label="Move tab to other pane"
                          className="h-6 w-6 inline-flex items-center justify-center rounded text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100 transition"
                        >
                          <ArrowLeftRight className="h-3.5 w-3.5" />
                        </button>
                      )}
                      {isRightmostPane && (
                        <button
                          type="button"
                          onClick={() =>
                            setWb((prev) => ({
                              ...prev,
                              rightSidebarOpen: !prev.rightSidebarOpen,
                            }))
                          }
                          title="Toggle File Tree sidebar (Cmd/Ctrl+Shift+E)"
                          aria-label="Toggle File Tree sidebar"
                          aria-pressed={wb.rightSidebarOpen}
                          className={`h-6 px-1.5 inline-flex items-center gap-1 rounded text-[11px] transition ${
                            wb.rightSidebarOpen
                              ? "bg-white/[0.09] text-zinc-100"
                              : "text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100"
                          }`}
                        >
                          {wb.rightSidebarOpen ? (
                            <PanelRightClose className="h-3.5 w-3.5" />
                          ) : (
                            <PanelRightOpen className="h-3.5 w-3.5" />
                          )}
                          <span className="hidden lg:inline">Files</span>
                        </button>
                      )}
                    </div>
                  </div>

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
                        className="pointer-events-none absolute inset-y-2 right-2 w-[38%] rounded-xl border border-[#7C8AFF]/60 bg-[#7C8AFF]/10 backdrop-blur-[1px] flex items-center justify-center text-xs font-medium text-[#B4BDFF]"
                      >
                        Drop to Split Right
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
