import { describe, expect, it } from "vitest";
import type { SessionSummary } from "@hydra/protocol";
import {
  closeSessionNav,
  initialNavState,
  openSessionNav,
  parseNavFromHash,
  serializeNavToHash,
  type WorkspaceNavState,
} from "./workspaceState.js";

const mockSession: SessionSummary = {
  machine_id: "m1",
  agent_type: "agy",
  project_id: "p1",
  project_name: "Hydra",
  project_path: "/Users/cory/codes/Hydra",
  is_git_repo: true,
  session_id: "s-bot-1",
  title: "Bot run",
  status: "running",
  control_mode: "managed",
  last_content_seq: 1,
  last_read_seq: 1,
  has_unread: false,
  watched: false,
  last_completed_at: 1000,
};

describe("workspaceState tasks tab navigation", () => {
  it("parses #tasks and #s=tasks hashes cleanly", () => {
    expect(parseNavFromHash("#tasks").section).toBe("tasks");
    expect(parseNavFromHash("#s=tasks").section).toBe("tasks");
    expect(serializeNavToHash({ ...initialNavState(), section: "tasks" })).toContain("s=tasks");
  });

  it("returns back to tasks tab when closing a bot session opened from tasks", () => {
    let nav: WorkspaceNavState = { ...initialNavState(), section: "tasks" };
    nav = openSessionNav(nav, mockSession, "tasks");
    expect(nav.activeSessionKey).toBe("m1:agy:s-bot-1");
    expect(nav.returnTo).toBe("tasks");

    nav = closeSessionNav(nav);
    expect(nav.activeSessionKey).toBeNull();
    expect(nav.section).toBe("tasks");
  });

  it("parses #coworkers and #s=coworkers hashes and returns to coworkers section", () => {
    expect(parseNavFromHash("#coworkers").section).toBe("coworkers");
    expect(parseNavFromHash("#s=coworkers").section).toBe("coworkers");
    expect(parseNavFromHash("#s=coworkers&ret=coworkers").returnTo).toBe("coworkers");
    expect(serializeNavToHash({ ...initialNavState(), section: "coworkers" })).toContain(
      "s=coworkers"
    );

    let nav: WorkspaceNavState = { ...initialNavState(), section: "coworkers" };
    nav = openSessionNav(nav, mockSession, "coworkers");
    expect(nav.returnTo).toBe("coworkers");

    nav = closeSessionNav(nav);
    expect(nav.activeSessionKey).toBeNull();
    expect(nav.section).toBe("coworkers");
  });
});
