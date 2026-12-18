import type { SessionSummary } from "@hydra/protocol";
import type {
  ActiveProjectContext,
  PaneId,
  WorkbenchPaneState,
  WorkbenchState,
  WorkbenchTab,
} from "./types.js";

export const MIN_SPLIT_RATIO = 0.25;
export const MAX_SPLIT_RATIO = 0.75;
export const DEFAULT_SPLIT_RATIO = 0.5;

export function inboxTab(): WorkbenchTab {
  return { id: "inbox", kind: "inbox", title: "Inbox" };
}

export function tasksTab(): WorkbenchTab {
  return { id: "tasks", kind: "tasks", title: "Workflow" };
}

export function coworkersTab(): WorkbenchTab {
  return { id: "coworkers", kind: "coworkers", title: "Coworkers" };
}

export function sessionTabFromSummary(s: SessionSummary): WorkbenchTab {
  return {
    id: `session:${s.machine_id}:${s.agent_type}:${s.session_id}`,
    kind: "session",
    machineId: s.machine_id,
    agentType: s.agent_type,
    sessionId: s.session_id,
    projectId: s.project_id,
    projectName: s.project_name || s.project_id,
    projectPath: s.project_path,
    title: s.title || s.session_id,
  };
}

export function projectTab(opts: {
  machineId: string;
  projectId: string;
  projectName: string;
  projectPath: string;
}): WorkbenchTab {
  return {
    id: `project:${opts.machineId}:${opts.projectId}`,
    kind: "project",
    machineId: opts.machineId,
    projectId: opts.projectId,
    projectName: opts.projectName,
    projectPath: opts.projectPath,
    title: opts.projectName || opts.projectId,
  };
}

export function fileTab(opts: {
  machineId: string;
  projectPath: string;
  projectName: string;
  filePath: string;
  highlightStart?: number;
  highlightEnd?: number;
}): WorkbenchTab {
  const parts = opts.filePath.split("/").filter(Boolean);
  const base = parts[parts.length - 1] || opts.filePath;
  return {
    id: `file:${opts.machineId}:${opts.projectPath}:${opts.filePath}`,
    kind: "file",
    machineId: opts.machineId,
    projectPath: opts.projectPath,
    projectName: opts.projectName,
    filePath: opts.filePath,
    highlightStart: opts.highlightStart,
    highlightEnd: opts.highlightEnd,
    title: base,
  };
}

export function diffTab(opts: {
  machineId: string;
  projectPath: string;
  projectName: string;
}): WorkbenchTab {
  return {
    id: `diff:${opts.machineId}:${opts.projectPath}`,
    kind: "diff",
    machineId: opts.machineId,
    projectPath: opts.projectPath,
    projectName: opts.projectName,
    title: `Diff · ${opts.projectName}`,
  };
}

export function createInitialWorkbenchState(): WorkbenchState {
  const initial = inboxTab();
  return {
    leftSidebarOpen: true,
    rightSidebarOpen: false,
    panes: [
      {
        id: "primary",
        tabs: [initial],
        activeTabId: initial.id,
      },
    ],
    activePaneId: "primary",
    splitRatio: DEFAULT_SPLIT_RATIO,
  };
}

export function clampSplitRatio(ratio: number): number {
  if (!Number.isFinite(ratio)) return DEFAULT_SPLIT_RATIO;
  return Math.min(MAX_SPLIT_RATIO, Math.max(MIN_SPLIT_RATIO, ratio));
}

function getPane(state: WorkbenchState, paneId: PaneId): WorkbenchPaneState | undefined {
  return state.panes.find((p) => p.id === paneId);
}

function upsertTabInPane(pane: WorkbenchPaneState, tab: WorkbenchTab): WorkbenchPaneState {
  const idx = pane.tabs.findIndex((t) => t.id === tab.id);
  if (idx >= 0) {
    const nextTabs = [...pane.tabs];
    nextTabs[idx] = tab;
    return { ...pane, tabs: nextTabs, activeTabId: tab.id };
  }
  return {
    ...pane,
    tabs: [...pane.tabs, tab],
    activeTabId: tab.id,
  };
}

export function openWorkbenchTab(
  state: WorkbenchState,
  tab: WorkbenchTab,
  target: "active" | "side" | PaneId = "active"
): WorkbenchState {
  // If targeting active pane and tab already exists in any pane, focus & update it in place.
  if (target === "active") {
    for (const pane of state.panes) {
      if (pane.tabs.some((t) => t.id === tab.id)) {
        return {
          ...state,
          activePaneId: pane.id,
          panes: state.panes.map((p) => (p.id === pane.id ? upsertTabInPane(p, tab) : p)),
        };
      }
    }
    const targetId = getPane(state, state.activePaneId)?.id ?? state.panes[0].id;
    return {
      ...state,
      activePaneId: targetId,
      panes: state.panes.map((p) => (p.id === targetId ? upsertTabInPane(p, tab) : p)),
    };
  }

  // Opening to the side: ensure a second pane exists and place/focus tab in the OTHER pane.
  if (target === "side") {
    if (state.panes.length === 1) {
      const secondary: WorkbenchPaneState = {
        id: "secondary",
        tabs: [tab],
        activeTabId: tab.id,
      };
      return {
        ...state,
        panes: [state.panes[0], secondary],
        activePaneId: "secondary",
      };
    }
    const otherPaneId: PaneId = state.activePaneId === "primary" ? "secondary" : "primary";
    return {
      ...state,
      activePaneId: otherPaneId,
      panes: state.panes.map((p) => (p.id === otherPaneId ? upsertTabInPane(p, tab) : p)),
    };
  }

  // Explicit pane target ("primary" | "secondary")
  if (target === "secondary" && state.panes.length === 1) {
    return {
      ...state,
      panes: [state.panes[0], { id: "secondary", tabs: [tab], activeTabId: tab.id }],
      activePaneId: "secondary",
    };
  }
  const resolvedId: PaneId = getPane(state, target)?.id ?? state.panes[0].id;
  return {
    ...state,
    activePaneId: resolvedId,
    panes: state.panes.map((p) => (p.id === resolvedId ? upsertTabInPane(p, tab) : p)),
  };
}

export function selectWorkbenchTab(
  state: WorkbenchState,
  paneId: PaneId,
  tabId: string
): WorkbenchState {
  const pane = getPane(state, paneId);
  if (!pane || !pane.tabs.some((t) => t.id === tabId)) return state;
  return {
    ...state,
    activePaneId: paneId,
    panes: state.panes.map((p) => (p.id === paneId ? { ...p, activeTabId: tabId } : p)),
  };
}

export function focusWorkbenchPane(state: WorkbenchState, paneId: PaneId): WorkbenchState {
  if (!getPane(state, paneId) || state.activePaneId === paneId) return state;
  return { ...state, activePaneId: paneId };
}

export function closeWorkbenchTab(
  state: WorkbenchState,
  paneId: PaneId,
  tabId: string
): WorkbenchState {
  const pane = getPane(state, paneId);
  if (!pane) return state;
  const idx = pane.tabs.findIndex((t) => t.id === tabId);
  if (idx < 0) return state;

  const remaining = pane.tabs.filter((t) => t.id !== tabId);

  // If closing the last tab in a pane:
  if (remaining.length === 0) {
    if (state.panes.length === 2) {
      const surviving = state.panes.find((p) => p.id !== paneId)!;
      const promoted: WorkbenchPaneState = { ...surviving, id: "primary" };
      return {
        ...state,
        panes: [promoted],
        activePaneId: "primary",
      };
    }
    // Only 1 pane left and now empty -> fall back cleanly to Inbox tab
    const fallback = inboxTab();
    return {
      ...state,
      panes: [{ id: "primary", tabs: [fallback], activeTabId: fallback.id }],
      activePaneId: "primary",
    };
  }

  let nextActiveTabId = pane.activeTabId;
  if (pane.activeTabId === tabId) {
    const nextIdx = Math.min(idx, remaining.length - 1);
    nextActiveTabId = remaining[nextIdx].id;
  }

  return {
    ...state,
    panes: state.panes.map((p) =>
      p.id === paneId ? { ...p, tabs: remaining, activeTabId: nextActiveTabId } : p
    ),
  };
}

export function splitActivePaneTab(state: WorkbenchState, paneId: PaneId): WorkbenchState {
  const pane = getPane(state, paneId);
  if (!pane || !pane.activeTabId) return state;
  const activeTab = pane.tabs.find((t) => t.id === pane.activeTabId);
  if (!activeTab) return state;

  if (state.panes.length === 1) {
    return {
      ...state,
      panes: [
        pane,
        { id: "secondary", tabs: [activeTab], activeTabId: activeTab.id },
      ],
      activePaneId: "secondary",
    };
  }
  const otherId: PaneId = paneId === "primary" ? "secondary" : "primary";
  return {
    ...state,
    activePaneId: otherId,
    panes: state.panes.map((p) => (p.id === otherId ? upsertTabInPane(p, activeTab) : p)),
  };
}

export function moveTabToOtherPane(
  state: WorkbenchState,
  fromPaneId: PaneId,
  tabId: string
): WorkbenchState {
  const sourcePane = getPane(state, fromPaneId);
  if (!sourcePane) return state;
  const tab = sourcePane.tabs.find((t) => t.id === tabId);
  if (!tab) return state;

  if (state.panes.length === 1) {
    if (sourcePane.tabs.length <= 1) {
      return splitActivePaneTab(state, fromPaneId);
    }
    const afterClose = closeWorkbenchTab(state, fromPaneId, tabId);
    return openWorkbenchTab(afterClose, tab, "secondary");
  }

  const destId: PaneId = fromPaneId === "primary" ? "secondary" : "primary";
  const withAdded = openWorkbenchTab(state, tab, destId);
  // Only remove from source pane if source pane had more than 1 tab (otherwise closing would collapse split)
  const freshSource = getPane(withAdded, fromPaneId);
  if (freshSource && freshSource.tabs.length > 1) {
    return closeWorkbenchTab(withAdded, fromPaneId, tabId);
  }
  return withAdded;
}

export function reorderOrMoveWorkbenchTab(
  state: WorkbenchState,
  opts: {
    fromPaneId: PaneId;
    tabId: string;
    toPaneId: PaneId;
    toIndex?: number; // insertion index in destination pane (before removal if same pane)
  }
): WorkbenchState {
  const { fromPaneId, tabId, toPaneId } = opts;
  const sourcePane = getPane(state, fromPaneId);
  if (!sourcePane) return state;
  const fromIdx = sourcePane.tabs.findIndex((t) => t.id === tabId);
  if (fromIdx < 0) return state;
  const movedTab = sourcePane.tabs[fromIdx];

  // Case 1: Reorder within the same pane
  if (fromPaneId === toPaneId) {
    const rawTarget = opts.toIndex ?? sourcePane.tabs.length;
    const clampedTarget = Math.max(0, Math.min(sourcePane.tabs.length, rawTarget));
    const insertIdx = clampedTarget > fromIdx ? clampedTarget - 1 : clampedTarget;
    if (
      insertIdx === fromIdx &&
      sourcePane.activeTabId === movedTab.id &&
      state.activePaneId === fromPaneId
    ) {
      return state;
    }
    const nextTabs = [...sourcePane.tabs];
    nextTabs.splice(fromIdx, 1);
    nextTabs.splice(insertIdx, 0, movedTab);
    return {
      ...state,
      activePaneId: fromPaneId,
      panes: state.panes.map((p) =>
        p.id === fromPaneId ? { ...p, tabs: nextTabs, activeTabId: movedTab.id } : p
      ),
    };
  }

  // Case 2: Dragging a tab into a newly created secondary split pane (when only 1 pane exists)
  if (toPaneId === "secondary" && state.panes.length === 1) {
    if (sourcePane.tabs.length <= 1) {
      return state;
    }
    const remaining = sourcePane.tabs.filter((t) => t.id !== tabId);
    const nextPrimaryActive =
      sourcePane.activeTabId === tabId
        ? remaining[Math.min(fromIdx, remaining.length - 1)].id
        : sourcePane.activeTabId;
    return {
      ...state,
      panes: [
        { id: "primary", tabs: remaining, activeTabId: nextPrimaryActive },
        { id: "secondary", tabs: [movedTab], activeTabId: movedTab.id },
      ],
      activePaneId: "secondary",
    };
  }

  // Case 3: Move across two existing panes
  const destPane = getPane(state, toPaneId);
  if (!destPane) return state;

  const destExistingIdx = destPane.tabs.findIndex((t) => t.id === tabId);
  const rawTarget = opts.toIndex ?? destPane.tabs.length;
  const clampedTarget = Math.max(0, Math.min(destPane.tabs.length, rawTarget));
  const nextDestTabs = [...destPane.tabs];
  if (destExistingIdx >= 0) {
    nextDestTabs.splice(destExistingIdx, 1);
    const adjIdx = clampedTarget > destExistingIdx ? clampedTarget - 1 : clampedTarget;
    nextDestTabs.splice(adjIdx, 0, movedTab);
  } else {
    nextDestTabs.splice(clampedTarget, 0, movedTab);
  }

  const remainingSource = sourcePane.tabs.filter((t) => t.id !== tabId);
  // If source pane became empty, collapse back to a single primary pane holding the destination tabs
  if (remainingSource.length === 0) {
    return {
      ...state,
      panes: [{ id: "primary", tabs: nextDestTabs, activeTabId: movedTab.id }],
      activePaneId: "primary",
    };
  }

  const nextSourceActive =
    sourcePane.activeTabId === tabId
      ? remainingSource[Math.min(fromIdx, remainingSource.length - 1)].id
      : sourcePane.activeTabId;

  return {
    ...state,
    activePaneId: toPaneId,
    panes: state.panes.map((p) => {
      if (p.id === fromPaneId) {
        return { ...p, tabs: remainingSource, activeTabId: nextSourceActive };
      }
      if (p.id === toPaneId) {
        return { ...p, tabs: nextDestTabs, activeTabId: movedTab.id };
      }
      return p;
    }),
  };
}

export function getActiveTab(state: WorkbenchState): WorkbenchTab | null {
  const pane = getPane(state, state.activePaneId) ?? state.panes[0];
  if (!pane || !pane.activeTabId) return null;
  return pane.tabs.find((t) => t.id === pane.activeTabId) ?? null;
}

function projectContextFromTab(
  tab: WorkbenchTab | null | undefined
): ActiveProjectContext | null {
  if (!tab || tab.kind === "inbox" || tab.kind === "tasks" || tab.kind === "coworkers") {
    return null;
  }
  if (!tab.projectPath) return null;
  return {
    machineId: tab.machineId,
    projectPath: tab.projectPath,
    projectName: tab.projectName,
    projectId: "projectId" in tab ? tab.projectId : undefined,
  };
}

export function resolveFocusedTabProjectContext(
  state: WorkbenchState
): ActiveProjectContext | null {
  return projectContextFromTab(getActiveTab(state));
}

export function resolveActiveProjectContext(
  state: WorkbenchState
): ActiveProjectContext | null {
  // 1. Check active tab in focused pane
  const active = projectContextFromTab(getActiveTab(state));
  if (active) return active;

  // 2. Check active tab in the other pane (if split)
  for (const pane of state.panes) {
    if (pane.id === state.activePaneId) continue;
    const t = pane.tabs.find((x) => x.id === pane.activeTabId);
    const ctx = projectContextFromTab(t);
    if (ctx) return ctx;
  }

  // 3. Fallback to any open project-scoped tab
  for (const pane of state.panes) {
    for (const t of pane.tabs) {
      const ctx = projectContextFromTab(t);
      if (ctx) return ctx;
    }
  }
  return null;
}

export function resolveRightFileTreeProjectContext(
  state: WorkbenchState,
  manualProjectCtx: ActiveProjectContext | null,
  fallbackProject: ActiveProjectContext | null
): ActiveProjectContext | null {
  return (
    resolveFocusedTabProjectContext(state) ??
    manualProjectCtx ??
    resolveActiveProjectContext(state) ??
    fallbackProject ??
    null
  );
}
