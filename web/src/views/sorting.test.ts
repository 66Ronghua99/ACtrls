import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import type { SessionSummary } from "@hydra/protocol";
import { classifyMarkdownHref, MarkdownContent } from "../components/MarkdownContent.js";
import { buildBreadcrumbs, isPathWithinAnyRoot } from "../components/DirectoryPicker.js";
import { ProjectDetailView } from "./ProjectDetailView.js";
import {
  ACTIVE_WINDOW_SEC,
  countUnreadByMachine,
  filterActionableInbox,
  filterPinnedSessions,
  filterProjectSessions,
  formatRelativeTime,
  groupProjectsForMachine,
  isSessionActiveInWindow,
  shortenPath,
  sortSessionsByPriority,
  sortSessionsByRecency,
  splitProjectsByActivity,
} from "./sorting.js";
import {
  closeSessionNav,
  initialNavState,
  openProjectNav,
  openSessionNav,
  parseNavFromHash,
  projectExpandKey,
  serializeNavToHash,
  toggleProjectExpandedNav,
} from "./workspaceState.js";

const base = (over: Partial<SessionSummary>): SessionSummary => ({
  machine_id: "m1",
  agent_type: "codex",
  project_id: "p1",
  project_name: "Hydra",
  project_path: "/tmp/Hydra",
  is_git_repo: true,
  session_id: "s",
  title: "T",
  status: "idle",
  control_mode: "managed",
  last_content_seq: 1,
  last_read_seq: 1,
  has_unread: false,
  watched: false,
  last_completed_at: 100,
  ...over,
});

describe("Inbox & priority sorting", () => {
  it("includes human error sessions right after waiting_input in Actionable Inbox and excludes automated errors", () => {
    const sessions = [
      base({ session_id: "unchanged", has_unread: false, status: "idle" }),
      base({ session_id: "done", has_unread: true, status: "idle" }),
      base({ session_id: "running", has_unread: false, status: "running" }),
      base({ session_id: "errored", has_unread: false, status: "error", last_error: "EOF" }),
      base({ session_id: "auto-errored", has_unread: false, status: "error", is_automated: true }),
      base({ session_id: "waiting", has_unread: true, status: "waiting_input" }),
    ];
    const inbox = filterActionableInbox(sessions);
    expect(inbox.map((s) => s.session_id)).toEqual(["waiting", "errored", "done", "running"]);
  });

  it("places unchanged sessions last in Machine Tree", () => {
    const sorted = sortSessionsByPriority([
      base({ session_id: "idle-new", has_unread: false, last_completed_at: 999 }),
      base({ session_id: "unread-old", has_unread: true, last_completed_at: 10 }),
    ]);
    expect(sorted[0].session_id).toBe("unread-old");
  });

  it("orders waiting_input > error > unread idle > running > unchanged idle", () => {
    const sorted = sortSessionsByPriority([
      base({ session_id: "idle-read", has_unread: false, status: "idle", last_completed_at: 500 }),
      base({ session_id: "err-read", has_unread: false, status: "error", last_completed_at: 400 }),
      base({ session_id: "running", has_unread: false, status: "running", running_since: 300 }),
      base({ session_id: "idle-unread", has_unread: true, status: "idle", last_completed_at: 200 }),
      base({ session_id: "waiting", has_unread: false, status: "waiting_input", last_completed_at: 100 }),
    ]);
    expect(sorted.map((s) => s.session_id)).toEqual([
      "waiting",
      "err-read",
      "idle-unread",
      "running",
      "idle-read",
    ]);
  });
});

describe("Markdown link classification (XSS safety)", () => {
  it("classifies file:// and relative project links as file links with line numbers", () => {
    expect(classifyMarkdownHref("file:///tmp/Hydra/src/main.ts#L10-L20", "/tmp/Hydra")).toEqual({
      kind: "file",
      link: { path: "src/main.ts", startLine: 10, endLine: 20 },
    });
    expect(classifyMarkdownHref("README.md:42", "/tmp/Hydra")).toEqual({
      kind: "file",
      link: { path: "README.md", startLine: 42, endLine: 42 },
    });
  });

  it("allows only http, https, and mailto as external links", () => {
    expect(classifyMarkdownHref("https://example.com/docs", "/tmp/Hydra")).toEqual({
      kind: "external",
      href: "https://example.com/docs",
    });
    expect(classifyMarkdownHref("http://example.com", "/tmp/Hydra")).toEqual({
      kind: "external",
      href: "http://example.com",
    });
    expect(classifyMarkdownHref("mailto:owner@example.com", "/tmp/Hydra")).toEqual({
      kind: "external",
      href: "mailto:owner@example.com",
    });
  });

  it("treats javascript:, data:, vbscript:, and unknown schemes as inert text", () => {
    expect(classifyMarkdownHref("javascript:alert(1)", "/tmp/Hydra")).toEqual({ kind: "inert" });
    expect(classifyMarkdownHref("JAVASCRIPT:alert(1)", "/tmp/Hydra")).toEqual({ kind: "inert" });
    expect(classifyMarkdownHref("data:text/html,<script>alert(1)</script>", "/tmp/Hydra")).toEqual({
      kind: "inert",
    });
    expect(classifyMarkdownHref("vbscript:msgbox(1)", "/tmp/Hydra")).toEqual({ kind: "inert" });
    expect(classifyMarkdownHref("ftp://example.com/file", "/tmp/Hydra")).toEqual({ kind: "inert" });
  });

  it("renders file:// links as buttons, https/mailto as safe anchors, and javascript:/data: as inert spans", () => {
    const md = [
      "[code](file:///tmp/Hydra/src/app.ts#L10-L20)",
      "[docs](https://example.com/docs)",
      "[mail](mailto:owner@example.com)",
      "[bad1](javascript:alert(1))",
      "[bad2](data:text/html,<script>alert(1)</script>)",
    ].join("\n\n");

    const html = renderToStaticMarkup(
      React.createElement(MarkdownContent, {
        markdown: md,
        projectPath: "/tmp/Hydra",
        onOpenFileLink: () => {},
      })
    );

    expect(html).toContain("<button type=\"button\"");
    expect(html).toContain(">code</button>");
    expect(html).toContain(
      '<a href="https://example.com/docs" target="_blank" rel="noopener noreferrer"'
    );
    expect(html).toContain(
      '<a href="mailto:owner@example.com" target="_blank" rel="noopener noreferrer"'
    );
    expect(html).toContain(">bad1</span>");
    expect(html).toContain(">bad2</span>");
    expect(html).not.toContain("javascript:");
    expect(html).not.toContain("data:text/html");
  });
});

describe("A2A filtering, project grouping, and time-first sorting", () => {
  it("excludes automated A2A sessions from Actionable Inbox even if running or unread", () => {
    const sessions = [
      base({ session_id: "a2a-running", status: "running", is_automated: true, last_completed_at: 999 }),
      base({ session_id: "a2a-unread", has_unread: true, is_automated: true, last_completed_at: 998 }),
      base({ session_id: "human-unread", has_unread: true, is_automated: false, last_completed_at: 500 }),
    ];
    const inbox = filterActionableInbox(sessions);
    expect(inbox.map((s) => s.session_id)).toEqual(["human-unread"]);
  });

  it("groups projects by machine, counts human error sessions, and sorts recent sessions strictly by recency across all agents", () => {
    const sessions = [
      base({ project_id: "p1", project_name: "Hydra", agent_type: "codex", session_id: "c1", last_completed_at: 100 }),
      base({ project_id: "p1", project_name: "Hydra", agent_type: "agy", session_id: "a1", status: "error", last_error: "EOF", last_completed_at: 300 }),
      base({ project_id: "p1", project_name: "Hydra", agent_type: "kimi-code", session_id: "k1", last_completed_at: 200 }),
      base({ project_id: "p1", project_name: "Hydra", agent_type: "codex", session_id: "a2a", status: "error", is_automated: true, last_completed_at: 999 }),
      base({ project_id: "p2", project_name: "AutoOnly", agent_type: "codex", session_id: "auto2", is_automated: true, last_completed_at: 900 }),
    ];
    const groups = groupProjectsForMachine(sessions, "m1");
    expect(groups.map((g) => g.projectId)).toEqual(["p1", "p2"]);
    expect(groups[0].recentSessions.map((s) => s.session_id)).toEqual(["a1", "k1", "c1"]);
    expect(groups[0].errorCount).toBe(1);
    expect(groups[0].automatedSessions.map((s) => s.session_id)).toEqual(["a2a"]);
    expect(groups[1].recentSessions).toEqual([]);
    expect(groups[1].errorCount).toBe(0);
  });

  it("filters project history by agent and keeps automated hidden by default", () => {
    const sessions = [
      base({ project_id: "p1", agent_type: "codex", session_id: "c1", last_completed_at: 200 }),
      base({ project_id: "p1", agent_type: "agy", session_id: "a1", last_completed_at: 300 }),
      base({ project_id: "p1", agent_type: "codex", session_id: "a2a", is_automated: true, last_completed_at: 999 }),
    ];

    expect(
      filterProjectSessions(sessions, {
        machineId: "m1",
        projectId: "p1",
        agentFilter: "all",
        showAutomated: false,
      }).map((s) => s.session_id)
    ).toEqual(["a1", "c1"]);

    expect(
      filterProjectSessions(sessions, {
        machineId: "m1",
        projectId: "p1",
        agentFilter: "codex",
        showAutomated: false,
      }).map((s) => s.session_id)
    ).toEqual(["c1"]);

    // When Show Automated is turned on, human sessions still stay ranked above automated runs.
    expect(
      filterProjectSessions(sessions, {
        machineId: "m1",
        projectId: "p1",
        agentFilter: "all",
        showAutomated: true,
      }).map((s) => s.session_id)
    ).toEqual(["a1", "c1", "a2a"]);
  });

  it("sorts pinned sessions and recency lists deterministically and formats time/paths", () => {
    const list = [
      base({ session_id: "old", pinned: true, last_completed_at: 100 }),
      base({ session_id: "new", pinned: true, last_completed_at: 500 }),
      base({ session_id: "unpinned", pinned: false, last_completed_at: 900 }),
    ];
    expect(filterPinnedSessions(list).map((s) => s.session_id)).toEqual(["new", "old"]);
    expect(sortSessionsByRecency(list).map((s) => s.session_id)).toEqual(["unpinned", "new", "old"]);
    expect(formatRelativeTime(1000, 1000 * 1000 + 30_000)).toBe("now");
    expect(formatRelativeTime(1000, 1000 * 1000 + 5 * 60_000)).toBe("5m");
    expect(formatRelativeTime(1000, 1000 * 1000 + 3 * 3600_000)).toBe("3h");
    expect(shortenPath("/Users/cory/codes/Hydra")).toBe("~/codes/Hydra");
  });
});

describe("Workspace navigation state preservation", () => {
  it("preserves project detail, agent filter, and expanded projects across SessionChatView Back", () => {
    let nav = initialNavState();
    nav = toggleProjectExpandedNav(nav, "m1", "p1");
    nav = openProjectNav(nav, "m1", "p1");
    nav = { ...nav, agentFilter: "agy" };

    const target = base({ machine_id: "m1", project_id: "p1", agent_type: "agy", session_id: "s9" });
    nav = openSessionNav(nav, target, "project");
    expect(nav.activeSessionKey).toBe("m1:agy:s9");

    // Closing session returns to the exact project view with filter & expanded project intact.
    const afterBack = closeSessionNav(nav);
    expect(afterBack.activeSessionKey).toBeNull();
    expect(afterBack.section).toBe("workspace");
    expect(afterBack.focusedProject).toEqual({ machineId: "m1", projectId: "p1" });
    expect(afterBack.agentFilter).toBe("agy");
    expect(afterBack.expandedProjectIds[projectExpandKey("m1", "p1")]).toBe(true);
  });

  it("round-trips workspace navigation through URL hash cleanly", () => {
    let nav = openProjectNav(initialNavState(), "m2", "proj-x");
    nav = { ...nav, agentFilter: "kimi-code", showAutomated: true };
    nav = openSessionNav(nav, base({ machine_id: "m2", project_id: "proj-x", agent_type: "kimi-code", session_id: "k1" }), "project");

    const hash = serializeNavToHash(nav);
    const restored = parseNavFromHash(hash);
    expect(restored.section).toBe("workspace");
    expect(restored.selectedMachineId).toBe("m2");
    expect(restored.focusedProject).toEqual({ machineId: "m2", projectId: "proj-x" });
    expect(restored.agentFilter).toBe("kimi-code");
    expect(restored.showAutomated).toBe(true);
    expect(restored.activeSessionKey).toBe("m2:kimi-code:k1");
    expect(restored.returnTo).toBe("project");
  });
});

describe("30-day active window filtering", () => {
  const nowSec = 1_800_000_000;
  const recentTs = nowSec - 5 * 24 * 60 * 60; // 5 days ago
  const boundaryTs = nowSec - ACTIVE_WINDOW_SEC; // exactly 30 days ago (still active)
  const staleTs = nowSec - ACTIVE_WINDOW_SEC - 1; // 30 days + 1 second ago (inactive)

  it("keeps recent, boundary, pinned, running, waiting_input, and unread sessions active", () => {
    expect(isSessionActiveInWindow(base({ last_completed_at: recentTs }), nowSec)).toBe(true);
    expect(isSessionActiveInWindow(base({ last_completed_at: boundaryTs }), nowSec)).toBe(true);
    expect(isSessionActiveInWindow(base({ last_completed_at: staleTs }), nowSec)).toBe(false);
    expect(isSessionActiveInWindow(base({ last_completed_at: 0, running_since: 0 }), nowSec)).toBe(false);
    expect(isSessionActiveInWindow(base({ last_completed_at: 0, running_since: recentTs }), nowSec)).toBe(true);
    expect(isSessionActiveInWindow(base({ last_completed_at: staleTs, pinned: true }), nowSec)).toBe(true);
    expect(isSessionActiveInWindow(base({ last_completed_at: staleTs, status: "running" }), nowSec)).toBe(true);
    expect(isSessionActiveInWindow(base({ last_completed_at: staleTs, status: "waiting_input" }), nowSec)).toBe(true);
    expect(isSessionActiveInWindow(base({ last_completed_at: staleTs, status: "error" }), nowSec)).toBe(true);
    expect(isSessionActiveInWindow(base({ last_completed_at: staleTs, has_unread: true }), nowSec)).toBe(true);
  });

  it("splits active vs >30d inactive projects including automated-only projects", () => {
    const sessions = [
      base({ project_id: "p-active", project_name: "ActiveProj", session_id: "s-new", last_completed_at: recentTs }),
      base({ project_id: "p-active", project_name: "ActiveProj", session_id: "s-old", last_completed_at: staleTs }),
      base({ project_id: "p-stale", project_name: "OldProj", session_id: "s-stale", last_completed_at: staleTs }),
      base({ project_id: "p-pinned-old", project_name: "PinnedProj", session_id: "s-pin", last_completed_at: staleTs, pinned: true }),
      base({ project_id: "p-auto-active", project_name: "AutoActive", session_id: "a-new", is_automated: true, last_completed_at: recentTs }),
      base({ project_id: "p-auto-stale", project_name: "AutoStale", session_id: "a-old", is_automated: true, last_completed_at: staleTs }),
    ];

    const groups = groupProjectsForMachine(sessions, "m1", 5, nowSec);
    const { active, inactive } = splitProjectsByActivity(groups);

    expect(active.map((g) => g.projectId)).toEqual(["p-active", "p-pinned-old", "p-auto-active"]);
    expect(inactive.map((g) => g.projectId)).toEqual(["p-stale", "p-auto-stale"]);
    expect(active[0].recentActiveSessions.map((s) => s.session_id)).toEqual(["s-new"]);
    expect(active[0].inactiveHumanCount).toBe(1);

    // filterProjectSessions hides stale sessions when showInactive is false, reveals when true
    expect(
      filterProjectSessions(sessions, {
        machineId: "m1",
        projectId: "p-active",
        agentFilter: "all",
        showAutomated: false,
        showInactive: false,
        nowSec,
      }).map((s) => s.session_id)
    ).toEqual(["s-new"]);

    expect(
      filterProjectSessions(sessions, {
        machineId: "m1",
        projectId: "p-active",
        agentFilter: "all",
        showAutomated: false,
        showInactive: true,
        nowSec,
      }).map((s) => s.session_id)
    ).toEqual(["s-new", "s-old"]);
  });

  it("builds directory picker breadcrumbs and checks allowed root boundaries", () => {
    expect(buildBreadcrumbs("")).toEqual([]);
    expect(buildBreadcrumbs("/")).toEqual([{ label: "/", path: "/" }]);
    expect(buildBreadcrumbs("/Users/cory/codes/Hydra")).toEqual([
      { label: "/", path: "/" },
      { label: "Users", path: "/Users" },
      { label: "cory", path: "/Users/cory" },
      { label: "codes", path: "/Users/cory/codes" },
      { label: "Hydra", path: "/Users/cory/codes/Hydra" },
    ]);

    expect(isPathWithinAnyRoot("/", ["/"])).toBe(true);
    expect(isPathWithinAnyRoot("/Users/cory", ["/"])).toBe(true);
    expect(isPathWithinAnyRoot("/Users/cory", ["/Users/cory/codes"])).toBe(false);
    expect(isPathWithinAnyRoot("/Users/cory/codes", ["/Users/cory/codes"])).toBe(true);
    expect(isPathWithinAnyRoot("/Users/cory/codes-evil", ["/Users/cory/codes"])).toBe(false);
    expect(isPathWithinAnyRoot("/Users/cory/codes/Hydra", ["/Users/cory/codes"])).toBe(true);
  });
});

describe("Bot session filtering (is_bot)", () => {
  const nowSec = 1_800_000_000;
  const recentTs = nowSec - 60;
  const staleTs = nowSec - ACTIVE_WINDOW_SEC - 60;

  it("omits Bot-only worktree projects from groupProjectsForMachine (neither active nor inactive)", () => {
    const sessions = [
      base({
        project_id: "p-human",
        project_name: "Hydra",
        project_path: "/Users/cory/codes/Hydra",
        session_id: "h1",
        last_completed_at: recentTs,
      }),
      base({
        project_id: "p-auto-nonbot",
        project_name: "AutoNonBot",
        project_path: "/Users/cory/codes/AutoNonBot",
        session_id: "a1",
        is_automated: true,
        last_completed_at: recentTs,
      }),
      base({
        project_id: "p-bot-wt-active",
        project_name: "tsk-1234",
        project_path: "/Users/cory/.actrl/worktrees/abc/tsk-1234",
        session_id: "bot-active",
        status: "running",
        is_automated: true,
        is_bot: true,
        last_completed_at: recentTs,
      }),
      base({
        project_id: "p-bot-wt-stale",
        project_name: "branch-dev",
        project_path: "/Users/cory/.actrl/worktrees/abc/branch-dev",
        session_id: "bot-stale",
        is_automated: true,
        is_bot: true,
        last_completed_at: staleTs,
      }),
    ];

    const groups = groupProjectsForMachine(sessions, "m1", 5, nowSec);
    const { active, inactive } = splitProjectsByActivity(groups);
    expect(groups.map((g) => g.projectId)).toEqual(["p-human", "p-auto-nonbot"]);
    expect(active.map((g) => g.projectId)).toEqual(["p-human", "p-auto-nonbot"]);
    expect(inactive).toEqual([]);
  });

  it("excludes Bot sessions sharing a real project_id from ProjectGroup and filterProjectSessions even with showAutomated=true", () => {
    const sessions = [
      base({
        project_id: "p1",
        project_name: "Hydra",
        agent_type: "codex",
        session_id: "human-1",
        last_completed_at: recentTs - 100,
      }),
      base({
        project_id: "p1",
        project_name: "Hydra",
        agent_type: "kimi-code",
        session_id: "nonbot-auto-1",
        is_automated: true,
        last_completed_at: recentTs - 50,
      }),
      base({
        project_id: "p1",
        project_name: "Hydra",
        agent_type: "omp",
        session_id: "bot-repo-1",
        is_automated: true,
        is_bot: true,
        status: "running",
        has_unread: true,
        last_completed_at: recentTs,
      }),
    ];

    const groups = groupProjectsForMachine(sessions, "m1", 5, nowSec);
    expect(groups).toHaveLength(1);
    const g = groups[0];
    expect(g.humanSessions.map((s) => s.session_id)).toEqual(["human-1"]);
    expect(g.automatedSessions.map((s) => s.session_id)).toEqual(["nonbot-auto-1"]);
    expect(g.allSessions.map((s) => s.session_id)).toEqual(["nonbot-auto-1", "human-1"]);
    expect(g.agents).toEqual(["codex"]);
    expect(g.runningCount).toBe(0);
    expect(g.unreadCount).toBe(0);

    // Non-Bot automated hidden when showAutomated=false
    expect(
      filterProjectSessions(sessions, {
        machineId: "m1",
        projectId: "p1",
        agentFilter: "all",
        showAutomated: false,
        nowSec,
      }).map((s) => s.session_id)
    ).toEqual(["human-1"]);

    // Non-Bot automated shown when showAutomated=true, while is_bot remains excluded
    expect(
      filterProjectSessions(sessions, {
        machineId: "m1",
        projectId: "p1",
        agentFilter: "all",
        showAutomated: true,
        nowSec,
      }).map((s) => s.session_id)
    ).toEqual(["human-1", "nonbot-auto-1"]);

    // ProjectDetailView excludes is_bot from Auto (N) badge, agent pills, and session list
    const html = renderToStaticMarkup(
      React.createElement(ProjectDetailView, {
        machine: {
          machine_id: "m1",
          name: "dev-box",
          os: "darwin",
          online: true,
          last_seen_at: nowSec,
          mode: "control",
        },
        sessions,
        machineId: "m1",
        projectId: "p1",
        agentFilter: "all",
        showAutomated: true,
        activeSessionKey: null,
        onBack: () => {},
        onChangeAgentFilter: () => {},
        onToggleShowAutomated: () => {},
        onSelectSession: () => {},
        onTogglePin: () => {},
        onOpenNewSession: () => {},
      })
    );
    expect(html).toContain("Auto (1)");
    expect(html).not.toContain("Auto (2)");
    expect(html).toContain("kimi-code");
    expect(html).not.toContain("omp");
    expect(html).not.toContain("bot-repo-1");
  });

  it("excludes is_bot sessions from Actionable Inbox and Pinned even if pinned, unread, running, or errored", () => {
    const sessions = [
      base({
        session_id: "bot-running-pinned",
        status: "running",
        pinned: true,
        has_unread: true,
        is_automated: true,
        is_bot: true,
        last_completed_at: 999,
      }),
      base({
        session_id: "bot-error-unflagged-auto",
        status: "error",
        pinned: true,
        has_unread: true,
        is_automated: false,
        is_bot: true,
        last_completed_at: 998,
      }),
      base({
        session_id: "human-pinned-unread",
        status: "idle",
        pinned: true,
        has_unread: true,
        last_completed_at: 500,
      }),
    ];

    expect(filterActionableInbox(sessions).map((s) => s.session_id)).toEqual([
      "human-pinned-unread",
    ]);
    expect(filterPinnedSessions(sessions).map((s) => s.session_id)).toEqual([
      "human-pinned-unread",
    ]);
  });

  it("excludes running, waiting_input, and error sessions from project unreadCount and excludes running from countUnreadByMachine", () => {
    const nowSec = 1_700_000_000;
    const sessions = [
      base({
        machine_id: "m1",
        project_id: "p1",
        session_id: "running-with-stale-unread",
        status: "running",
        has_unread: true,
        last_completed_at: nowSec,
      }),
      base({
        machine_id: "m1",
        project_id: "p1",
        session_id: "waiting-with-unread",
        status: "waiting_input",
        has_unread: true,
        last_completed_at: nowSec - 1,
      }),
      base({
        machine_id: "m1",
        project_id: "p1",
        session_id: "error-with-unread",
        status: "error",
        has_unread: true,
        last_completed_at: nowSec - 2,
      }),
      base({
        machine_id: "m1",
        project_id: "p1",
        session_id: "idle-unread",
        status: "idle",
        has_unread: true,
        last_completed_at: nowSec - 3,
      }),
      base({
        machine_id: "m2",
        project_id: "p2",
        session_id: "m2-running-only",
        status: "running",
        has_unread: true,
        last_completed_at: nowSec,
      }),
      base({
        machine_id: "m2",
        project_id: "p2",
        session_id: "m2-bot-unread",
        status: "idle",
        has_unread: true,
        is_bot: true,
        last_completed_at: nowSec,
      }),
    ];

    const groups = groupProjectsForMachine(sessions, "m1", 5, nowSec);
    expect(groups).toHaveLength(1);
    expect(groups[0].runningCount).toBe(1);
    expect(groups[0].waitingCount).toBe(1);
    expect(groups[0].errorCount).toBe(1);
    expect(groups[0].unreadCount).toBe(1);

    const byMachine = countUnreadByMachine(sessions);
    // m1 counts waiting_input + error + idle_unread (3), NOT running-with-stale-unread.
    expect(byMachine["m1"]).toBe(3);
    // m2 has only running and bot sessions -> omitted / 0.
    expect(byMachine["m2"]).toBeUndefined();
  });
});
