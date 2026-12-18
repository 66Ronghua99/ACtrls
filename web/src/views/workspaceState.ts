import type { SessionSummary } from "@hydra/protocol";
import { sessionCompositeKey } from "./sorting.js";

export type MainSection = "inbox" | "workspace" | "tasks" | "coworkers";
export type ReturnTarget = "inbox" | "workspace" | "project" | "tasks" | "coworkers";

export interface FocusedProject {
  machineId: string;
  projectId: string;
}

export interface WorkspaceNavState {
  section: MainSection;
  selectedMachineId: string | null;
  expandedProjectIds: Record<string, boolean>;
  focusedProject: FocusedProject | null;
  agentFilter: string;
  showAutomated: boolean;
  activeSessionKey: string | null;
  returnTo: ReturnTarget;
}

export function projectExpandKey(machineId: string, projectId: string): string {
  return `${machineId}:${projectId}`;
}

export function initialNavState(): WorkspaceNavState {
  return {
    section: "inbox",
    selectedMachineId: null,
    expandedProjectIds: {},
    focusedProject: null,
    agentFilter: "all",
    showAutomated: false,
    activeSessionKey: null,
    returnTo: "inbox",
  };
}

export function openSessionNav(
  prev: WorkspaceNavState,
  session: SessionSummary,
  source: ReturnTarget
): WorkspaceNavState {
  const key = sessionCompositeKey(session);
  const nextExpanded = { ...prev.expandedProjectIds };
  if (source === "workspace" || source === "project") {
    nextExpanded[projectExpandKey(session.machine_id, session.project_id)] = true;
  }
  return {
    ...prev,
    selectedMachineId: session.machine_id,
    expandedProjectIds: nextExpanded,
    activeSessionKey: key,
    returnTo: source,
  };
}

export function closeSessionNav(prev: WorkspaceNavState): WorkspaceNavState {
  if (prev.returnTo === "inbox") {
    return {
      ...prev,
      section: "inbox",
      activeSessionKey: null,
    };
  }
  if (prev.returnTo === "tasks") {
    return {
      ...prev,
      section: "tasks",
      activeSessionKey: null,
    };
  }
  if (prev.returnTo === "coworkers") {
    return {
      ...prev,
      section: "coworkers",
      activeSessionKey: null,
    };
  }
  if (prev.returnTo === "project" && prev.focusedProject) {
    return {
      ...prev,
      section: "workspace",
      activeSessionKey: null,
    };
  }
  return {
    ...prev,
    section: "workspace",
    focusedProject: null,
    activeSessionKey: null,
  };
}

export function openProjectNav(
  prev: WorkspaceNavState,
  machineId: string,
  projectId: string
): WorkspaceNavState {
  return {
    ...prev,
    section: "workspace",
    selectedMachineId: machineId,
    expandedProjectIds: {
      ...prev.expandedProjectIds,
      [projectExpandKey(machineId, projectId)]: true,
    },
    focusedProject: { machineId, projectId },
    agentFilter: "all",
    showAutomated: false,
    activeSessionKey: null,
  };
}

export function closeProjectNav(prev: WorkspaceNavState): WorkspaceNavState {
  return {
    ...prev,
    section: "workspace",
    focusedProject: null,
    activeSessionKey: null,
  };
}

export function toggleProjectExpandedNav(
  prev: WorkspaceNavState,
  machineId: string,
  projectId: string
): WorkspaceNavState {
  const k = projectExpandKey(machineId, projectId);
  return {
    ...prev,
    expandedProjectIds: {
      ...prev.expandedProjectIds,
      [k]: !prev.expandedProjectIds[k],
    },
  };
}

export function serializeNavToHash(state: WorkspaceNavState): string {
  const params = new URLSearchParams();
  params.set("s", state.section);
  if (state.selectedMachineId) params.set("m", state.selectedMachineId);
  if (state.focusedProject) {
    params.set("pm", state.focusedProject.machineId);
    params.set("p", state.focusedProject.projectId);
  }
  if (state.agentFilter && state.agentFilter !== "all") {
    params.set("a", state.agentFilter);
  }
  if (state.showAutomated) params.set("auto", "1");
  if (state.activeSessionKey) {
    params.set("chat", state.activeSessionKey);
    params.set("ret", state.returnTo);
  }
  return `#${params.toString()}`;
}

export function parseNavFromHash(hash: string): WorkspaceNavState {
  const base = initialNavState();
  const trimmed = hash.replace(/^#/, "").trim();
  if (!trimmed) return base;
  if (trimmed === "tasks") {
    base.section = "tasks";
    return base;
  }
  if (trimmed === "coworkers") {
    base.section = "coworkers";
    return base;
  }
  const params = new URLSearchParams(trimmed);
  const s = params.get("s");
  if (s === "inbox" || s === "workspace" || s === "tasks" || s === "coworkers") {
    base.section = s;
  }
  const m = params.get("m");
  if (m) base.selectedMachineId = m;
  const pm = params.get("pm");
  const p = params.get("p");
  if (pm && p) {
    base.focusedProject = { machineId: pm, projectId: p };
    base.expandedProjectIds[projectExpandKey(pm, p)] = true;
  }
  const a = params.get("a");
  if (a) base.agentFilter = a;
  if (params.get("auto") === "1") base.showAutomated = true;
  const chat = params.get("chat");
  if (chat) base.activeSessionKey = chat;
  const ret = params.get("ret");
  if (
    ret === "inbox" ||
    ret === "workspace" ||
    ret === "project" ||
    ret === "tasks" ||
    ret === "coworkers"
  ) {
    base.returnTo = ret;
  }
  return base;
}
