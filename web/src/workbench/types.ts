export type PaneId = "primary" | "secondary";

export type WorkbenchTab =
  | {
      id: string;
      kind: "inbox";
      title: string;
    }
  | {
      id: string;
      kind: "tasks";
      title: string;
    }
  | {
      id: string;
      kind: "coworkers";
      title: string;
    }
  | {
      id: string;
      kind: "project";
      machineId: string;
      projectId: string;
      projectName: string;
      projectPath: string;
      title: string;
    }
  | {
      id: string;
      kind: "session";
      machineId: string;
      agentType: string;
      sessionId: string;
      projectId: string;
      projectName: string;
      projectPath: string;
      title: string;
    }
  | {
      id: string;
      kind: "file";
      machineId: string;
      projectPath: string;
      projectName: string;
      filePath: string;
      highlightStart?: number;
      highlightEnd?: number;
      title: string;
    }
  | {
      id: string;
      kind: "diff";
      machineId: string;
      projectPath: string;
      projectName: string;
      title: string;
    };

export interface WorkbenchPaneState {
  id: PaneId;
  tabs: WorkbenchTab[];
  activeTabId: string | null;
}

export interface WorkbenchState {
  leftSidebarOpen: boolean;
  rightSidebarOpen: boolean;
  panes: WorkbenchPaneState[];
  activePaneId: PaneId;
  splitRatio: number; // fraction [0.25, 0.75] for primary pane when split
}

export interface ActiveProjectContext {
  machineId: string;
  projectPath: string;
  projectName: string;
  projectId?: string;
}
