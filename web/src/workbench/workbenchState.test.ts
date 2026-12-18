import { describe, expect, it } from "vitest";
import type { SessionSummary } from "@hydra/protocol";
import {
  clampSplitRatio,
  closeWorkbenchTab,
  coworkersTab,
  createInitialWorkbenchState,
  diffTab,
  fileTab,
  focusWorkbenchPane,
  getActiveTab,
  moveTabToOtherPane,
  openWorkbenchTab,
  projectTab,
  reorderOrMoveWorkbenchTab,
  resolveActiveProjectContext,
  resolveFocusedTabProjectContext,
  resolveRightFileTreeProjectContext,
  selectWorkbenchTab,
  sessionTabFromSummary,
  splitActivePaneTab,
  tasksTab,
} from "./workbenchState.js";

const mockSession = (over: Partial<SessionSummary> = {}): SessionSummary => ({
  machine_id: "m1",
  agent_type: "agy",
  project_id: "p1",
  project_name: "Hydra",
  project_path: "/Users/cory/codes/Hydra",
  is_git_repo: true,
  session_id: "s1",
  title: "Workbench design",
  status: "idle",
  control_mode: "managed",
  last_content_seq: 4,
  last_read_seq: 4,
  has_unread: false,
  watched: false,
  last_completed_at: 1000,
  ...over,
});

describe("Desktop Workbench state machine", () => {
  it("opens, deduplicates, and focuses tabs cleanly in primary pane", () => {
    let st = createInitialWorkbenchState();
    expect(st.panes).toHaveLength(1);
    expect(getActiveTab(st)?.kind).toBe("inbox");

    const sTab = sessionTabFromSummary(mockSession());
    st = openWorkbenchTab(st, sTab);
    expect(st.panes[0].tabs.map((t) => t.id)).toEqual(["inbox", sTab.id]);
    expect(st.panes[0].activeTabId).toBe(sTab.id);

    // Opening the same file tab updates highlight in-place without duplicating
    const f1 = fileTab({
      machineId: "m1",
      projectPath: "/Users/cory/codes/Hydra",
      projectName: "Hydra",
      filePath: "README.md",
      highlightStart: 10,
      highlightEnd: 15,
    });
    st = openWorkbenchTab(st, f1);
    const f1Updated = fileTab({
      machineId: "m1",
      projectPath: "/Users/cory/codes/Hydra",
      projectName: "Hydra",
      filePath: "README.md",
      highlightStart: 42,
      highlightEnd: 42,
    });
    st = openWorkbenchTab(st, f1Updated);
    expect(st.panes[0].tabs).toHaveLength(3);
    const active = getActiveTab(st);
    expect(active?.kind === "file" && active.highlightStart).toBe(42);
  });

  it("opens side split pane, moves tabs across panes, and auto-collapses empty split", () => {
    let st = createInitialWorkbenchState();
    const sTab = sessionTabFromSummary(mockSession());
    const dTab = diffTab({
      machineId: "m1",
      projectPath: "/Users/cory/codes/Hydra",
      projectName: "Hydra",
    });

    st = openWorkbenchTab(st, sTab, "active");
    st = openWorkbenchTab(st, dTab, "side");

    expect(st.panes).toHaveLength(2);
    expect(st.activePaneId).toBe("secondary");
    expect(st.panes[0].activeTabId).toBe(sTab.id);
    expect(st.panes[1].activeTabId).toBe(dTab.id);

    // Closing the only tab in secondary auto-collapses back to single pane
    st = closeWorkbenchTab(st, "secondary", dTab.id);
    expect(st.panes).toHaveLength(1);
    expect(st.activePaneId).toBe("primary");
    expect(st.panes[0].activeTabId).toBe(sTab.id);

    // Split active tab and move tab across panes
    st = splitActivePaneTab(st, "primary");
    expect(st.panes).toHaveLength(2);
    st = focusWorkbenchPane(st, "primary");
    st = selectWorkbenchTab(st, "primary", "inbox");
    st = moveTabToOtherPane(st, "primary", "inbox");
    expect(st.panes[1].tabs.some((t) => t.id === "inbox")).toBe(true);
    expect(st.panes[0].tabs.some((t) => t.id === "inbox")).toBe(false);
  });

  it("promotes secondary pane to primary when primary pane is emptied, and restores Inbox if all tabs close", () => {
    let st = createInitialWorkbenchState();
    const fTab = fileTab({
      machineId: "m1",
      projectPath: "/Users/cory/codes/Hydra",
      projectName: "Hydra",
      filePath: "AGENTS.md",
    });
    st = openWorkbenchTab(st, fTab, "side");
    st = closeWorkbenchTab(st, "primary", "inbox");
    expect(st.panes).toHaveLength(1);
    expect(st.panes[0].id).toBe("primary");
    expect(st.panes[0].activeTabId).toBe(fTab.id);

    st = closeWorkbenchTab(st, "primary", fTab.id);
    expect(st.panes).toHaveLength(1);
    expect(st.panes[0].activeTabId).toBe("inbox");
  });

  it("resolves active project context from active pane or sibling split pane and clamps split ratio", () => {
    let st = createInitialWorkbenchState();
    expect(resolveActiveProjectContext(st)).toBeNull();

    const pTab = projectTab({
      machineId: "m1",
      projectId: "p1",
      projectName: "Hydra",
      projectPath: "/Users/cory/codes/Hydra",
    });
    st = openWorkbenchTab(st, pTab, "side");
    expect(resolveActiveProjectContext(st)).toEqual({
      machineId: "m1",
      projectId: "p1",
      projectName: "Hydra",
      projectPath: "/Users/cory/codes/Hydra",
    });

    // Even when Inbox is focused in primary, sibling project tab supplies right file-tree context
    st = focusWorkbenchPane(st, "primary");
    expect(resolveActiveProjectContext(st)?.projectName).toBe("Hydra");

    expect(clampSplitRatio(0.1)).toBe(0.25);
    expect(clampSplitRatio(0.95)).toBe(0.75);
    expect(clampSplitRatio(Number.NaN)).toBe(0.5);
  });

  it("reorders tabs within a pane and moves tabs across panes (including drag-to-split and collapse)", () => {
    let st = createInitialWorkbenchState();
    const sTab = sessionTabFromSummary(mockSession());
    const fTab = fileTab({
      machineId: "m1",
      projectPath: "/Users/cory/codes/Hydra",
      projectName: "Hydra",
      filePath: "README.md",
    });
    const dTab = diffTab({
      machineId: "m1",
      projectPath: "/Users/cory/codes/Hydra",
      projectName: "Hydra",
    });
    st = openWorkbenchTab(st, sTab);
    st = openWorkbenchTab(st, fTab);
    st = openWorkbenchTab(st, dTab);
    expect(st.panes[0].tabs.map((t) => t.id)).toEqual(["inbox", sTab.id, fTab.id, dTab.id]);

    // Move first tab ("inbox") to index 3 (after fTab)
    st = reorderOrMoveWorkbenchTab(st, {
      fromPaneId: "primary",
      tabId: "inbox",
      toPaneId: "primary",
      toIndex: 3,
    });
    expect(st.panes[0].tabs.map((t) => t.id)).toEqual([sTab.id, fTab.id, "inbox", dTab.id]);
    expect(st.panes[0].activeTabId).toBe("inbox");

    // Move last tab (dTab) to index 0
    st = reorderOrMoveWorkbenchTab(st, {
      fromPaneId: "primary",
      tabId: dTab.id,
      toPaneId: "primary",
      toIndex: 0,
    });
    expect(st.panes[0].tabs.map((t) => t.id)).toEqual([dTab.id, sTab.id, fTab.id, "inbox"]);

    // Drag fTab onto "secondary" while single-pane -> opens split pane with fTab
    st = reorderOrMoveWorkbenchTab(st, {
      fromPaneId: "primary",
      tabId: fTab.id,
      toPaneId: "secondary",
    });
    expect(st.panes).toHaveLength(2);
    expect(st.panes[0].tabs.map((t) => t.id)).toEqual([dTab.id, sTab.id, "inbox"]);
    expect(st.panes[1].tabs.map((t) => t.id)).toEqual([fTab.id]);
    expect(st.activePaneId).toBe("secondary");

    // Drag dTab from primary into secondary at index 0 -> inserts before fTab
    st = reorderOrMoveWorkbenchTab(st, {
      fromPaneId: "primary",
      tabId: dTab.id,
      toPaneId: "secondary",
      toIndex: 0,
    });
    expect(st.panes[0].tabs.map((t) => t.id)).toEqual([sTab.id, "inbox"]);
    expect(st.panes[1].tabs.map((t) => t.id)).toEqual([dTab.id, fTab.id]);
    expect(st.panes[1].activeTabId).toBe(dTab.id);

    // Dragging the last remaining tab out of a pane collapses back to single primary pane
    st = reorderOrMoveWorkbenchTab(st, {
      fromPaneId: "secondary",
      tabId: dTab.id,
      toPaneId: "primary",
      toIndex: 1,
    });
    st = reorderOrMoveWorkbenchTab(st, {
      fromPaneId: "secondary",
      tabId: fTab.id,
      toPaneId: "primary",
      toIndex: 0,
    });
    expect(st.panes).toHaveLength(1);
    expect(st.panes[0].id).toBe("primary");
    expect(st.panes[0].tabs.map((t) => t.id)).toEqual([fTab.id, sTab.id, dTab.id, "inbox"]);
  });

  it("handles drag edge cases: no-op drop, single-tab split refusal, inactive cross-pane move, and duplicate tab dedupe", () => {
    // 1. Single-tab pane refuses drag-to-split
    const single = createInitialWorkbenchState();
    expect(
      reorderOrMoveWorkbenchTab(single, {
        fromPaneId: "primary",
        tabId: "inbox",
        toPaneId: "secondary",
      })
    ).toBe(single);

    // 2. Same-position drop on active focused tab is a true no-op
    const sTab = sessionTabFromSummary(mockSession());
    const fTab = fileTab({
      machineId: "m1",
      projectPath: "/Users/cory/codes/Hydra",
      projectName: "Hydra",
      filePath: "README.md",
    });
    let st = openWorkbenchTab(single, sTab);
    st = openWorkbenchTab(st, fTab);
    // Tabs: [inbox, sTab, fTab], active: fTab (index 2)
    expect(
      reorderOrMoveWorkbenchTab(st, {
        fromPaneId: "primary",
        tabId: fTab.id,
        toPaneId: "primary",
        toIndex: 2,
      })
    ).toBe(st);
    expect(
      reorderOrMoveWorkbenchTab(st, {
        fromPaneId: "primary",
        tabId: fTab.id,
        toPaneId: "primary",
        toIndex: 3,
      })
    ).toBe(st);

    // 3. Split duplicates active tab (fTab) into secondary, then drag fTab from primary into secondary -> deduplicates cleanly
    st = splitActivePaneTab(st, "primary");
    expect(st.panes[0].tabs.map((t) => t.id)).toEqual(["inbox", sTab.id, fTab.id]);
    expect(st.panes[1].tabs.map((t) => t.id)).toEqual([fTab.id]);

    // First drag inactive tab ("inbox") from primary to secondary -> primary activeTabId stays fTab
    st = reorderOrMoveWorkbenchTab(st, {
      fromPaneId: "primary",
      tabId: "inbox",
      toPaneId: "secondary",
      toIndex: 0,
    });
    expect(st.panes[0].activeTabId).toBe(fTab.id);
    expect(st.panes[1].tabs.map((t) => t.id)).toEqual(["inbox", fTab.id]);

    // Now drag duplicate fTab from primary into secondary at index 0 -> deduplicated & moved to index 0
    st = reorderOrMoveWorkbenchTab(st, {
      fromPaneId: "primary",
      tabId: fTab.id,
      toPaneId: "secondary",
      toIndex: 0,
    });
    expect(st.panes[0].tabs.map((t) => t.id)).toEqual([sTab.id]);
    expect(st.panes[1].tabs.map((t) => t.id)).toEqual([fTab.id, "inbox"]);
    expect(st.panes[1].activeTabId).toBe(fTab.id);
  });

  it("opens, deduplicates, and closes standalone tasks tab cleanly", () => {
    let st = createInitialWorkbenchState();
    const tTab = tasksTab();
    expect(tTab.title).toBe("Workflow");
    st = openWorkbenchTab(st, tTab, "active");
    expect(getActiveTab(st)?.kind).toBe("tasks");
    expect(st.panes[0].tabs.filter((t) => t.kind === "tasks")).toHaveLength(1);

    // Re-opening tasksTab focuses without duplicating.
    st = openWorkbenchTab(st, tasksTab(), "active");
    expect(st.panes[0].tabs.filter((t) => t.kind === "tasks")).toHaveLength(1);

    st = closeWorkbenchTab(st, "primary", tTab.id);
    expect(st.panes[0].tabs.some((t) => t.kind === "tasks")).toBe(false);
  });

  it("opens, deduplicates, and closes standalone coworkers tab cleanly", () => {
    let st = createInitialWorkbenchState();
    const cTab = coworkersTab();
    expect(cTab).toEqual({ id: "coworkers", kind: "coworkers", title: "Coworkers" });
    st = openWorkbenchTab(st, cTab, "active");
    expect(getActiveTab(st)?.kind).toBe("coworkers");
    expect(st.panes[0].tabs.filter((t) => t.kind === "coworkers")).toHaveLength(1);
    expect(resolveActiveProjectContext(st)).toBeNull();

    // Re-opening coworkersTab focuses without duplicating.
    st = openWorkbenchTab(st, coworkersTab(), "active");
    expect(st.panes[0].tabs.filter((t) => t.kind === "coworkers")).toHaveLength(1);

    st = closeWorkbenchTab(st, "primary", cTab.id);
    expect(st.panes[0].tabs.some((t) => t.kind === "coworkers")).toBe(false);
  });

  it("prioritizes manualProjectCtx over background project tabs when focused tab has no project context", () => {
    let st = createInitialWorkbenchState();
    const bgSession = sessionTabFromSummary(
      mockSession({ project_name: "Hydra", project_path: "/Users/cory/codes/Hydra" })
    );
    const bgDiff = diffTab({
      machineId: "m1",
      projectPath: "/Users/cory/codes/Hydra",
      projectName: "Hydra",
    });
    const manualWorkspace = {
      machineId: "m1",
      projectPath: "/Users/cory/codes/WorkroomRepo",
      projectName: "WorkroomRepo",
    };
    const fallbackProject = {
      machineId: "m1",
      projectPath: "/Users/cory/codes/Fallback",
      projectName: "Fallback",
    };

    // Open session in primary, diff in secondary, then focus coworkers tab in primary
    st = openWorkbenchTab(st, bgSession, "active");
    st = openWorkbenchTab(st, bgDiff, "side");
    st = focusWorkbenchPane(st, "primary");
    st = openWorkbenchTab(st, coworkersTab(), "active");

    expect(getActiveTab(st)?.kind).toBe("coworkers");
    expect(resolveFocusedTabProjectContext(st)).toBeNull();
    // Background tabs still exist so resolveActiveProjectContext returns Hydra
    expect(resolveActiveProjectContext(st)?.projectPath).toBe("/Users/cory/codes/Hydra");

    // Explicit manualProjectCtx (e.g. clicking Browse in CoworkersView) MUST win over background tabs
    expect(resolveRightFileTreeProjectContext(st, manualWorkspace, fallbackProject)).toEqual(
      manualWorkspace
    );

    // Without manualProjectCtx, background/sibling tab context is used before fallbackProject
    expect(resolveRightFileTreeProjectContext(st, null, fallbackProject)?.projectPath).toBe(
      "/Users/cory/codes/Hydra"
    );

    // When a project-scoped tab is actively focused, it takes precedence over manualProjectCtx
    st = focusWorkbenchPane(st, "secondary");
    expect(resolveFocusedTabProjectContext(st)?.projectPath).toBe("/Users/cory/codes/Hydra");
    expect(resolveRightFileTreeProjectContext(st, manualWorkspace, fallbackProject)?.projectPath).toBe(
      "/Users/cory/codes/Hydra"
    );
  });
});
