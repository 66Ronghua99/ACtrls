import type { SessionSummary } from "@hydra/protocol";

export const ACTIVE_WINDOW_DAYS = 30;
export const ACTIVE_WINDOW_SEC = ACTIVE_WINDOW_DAYS * 24 * 60 * 60;

export function sessionCompositeKey(
  s: Pick<SessionSummary, "machine_id" | "agent_type" | "session_id">
): string {
  return `${s.machine_id}:${s.agent_type}:${s.session_id}`;
}

export function recencyTimestamp(s: SessionSummary): number {
  return Math.max(s.last_completed_at ?? 0, s.running_since ?? 0, s.last_error_at ?? 0);
}

/**
 * Returns true if the session should appear in the default active lists:
 * pinned, running, waiting_input, error, unread, or active within the last 30 days.
 */
export function isSessionActiveInWindow(
  s: SessionSummary,
  nowSec = Math.floor(Date.now() / 1000),
  windowSec = ACTIVE_WINDOW_SEC
): boolean {
  if (
    s.pinned ||
    s.status === "running" ||
    s.status === "waiting_input" ||
    s.status === "error" ||
    s.has_unread
  ) {
    return true;
  }
  const ts = recencyTimestamp(s);
  return ts > 0 && nowSec - ts <= windowSec;
}

function priorityRank(s: SessionSummary): number {
  if (s.status === "waiting_input") return 0;
  if (s.status === "error") return 1;
  if (s.has_unread && s.status === "idle") return 2;
  if (s.status === "running") return 3;
  if (s.has_unread) return 4;
  return 5;
}

export function sortSessionsByPriority(list: SessionSummary[]): SessionSummary[] {
  return [...list].sort((a, b) => {
    const ra = priorityRank(a);
    const rb = priorityRank(b);
    if (ra !== rb) return ra - rb;
    return recencyTimestamp(b) - recencyTimestamp(a);
  });
}

/**
 * Strictly time-first ordering (most recently conversed session at the top),
 * regardless of agent type. Ties break deterministically by session_id.
 */
export function sortSessionsByRecency(list: SessionSummary[]): SessionSummary[] {
  return [...list].sort((a, b) => {
    const diff = recencyTimestamp(b) - recencyTimestamp(a);
    if (diff !== 0) return diff;
    return a.session_id.localeCompare(b.session_id);
  });
}

/**
 * Actionable Inbox contains ONLY human-initiated (non-automated) sessions
 * that need input, encountered an error, have unread replies, or are actively running.
 */
export function filterActionableInbox(list: SessionSummary[]): SessionSummary[] {
  return sortSessionsByPriority(
    list.filter(
      (s) =>
        !s.is_bot &&
        !s.is_automated &&
        (s.has_unread ||
          s.status === "running" ||
          s.status === "waiting_input" ||
          s.status === "error")
    )
  );
}

export function filterPinnedSessions(list: SessionSummary[]): SessionSummary[] {
  return sortSessionsByRecency(list.filter((s) => !s.is_bot && Boolean(s.pinned)));
}

/**
 * Counts human sessions requiring attention per machine for machine-selector badges:
 * unread idle replies, waiting_input prompts, and errors (never actively running turns).
 */
export function countUnreadByMachine(
  sessions: readonly SessionSummary[]
): Record<string, number> {
  const counts: Record<string, number> = {};
  for (const s of sessions) {
    if (
      !s.is_bot &&
      !s.is_automated &&
      ((s.status === "idle" && s.has_unread) ||
        s.status === "waiting_input" ||
        s.status === "error")
    ) {
      counts[s.machine_id] = (counts[s.machine_id] ?? 0) + 1;
    }
  }
  return counts;
}

export interface ProjectGroup {
  machineId: string;
  projectId: string;
  projectName: string;
  projectPath: string;
  isGitRepo: boolean;
  humanSessions: SessionSummary[];
  activeHumanSessions: SessionSummary[];
  inactiveHumanCount: number;
  automatedSessions: SessionSummary[];
  allSessions: SessionSummary[];
  recentSessions: SessionSummary[]; // up to 5 non-automated sessions sorted strictly by recency
  recentActiveSessions: SessionSummary[]; // up to 5 active non-automated sessions
  isInactive: boolean; // true when project has no sessions active within the 30-day window
  agents: string[];
  unreadCount: number;
  runningCount: number;
  waitingCount: number;
  errorCount: number;
  latestActivityAt: number;
}

export function groupProjectsForMachine(
  sessions: SessionSummary[],
  machineId: string,
  recentLimit = 5,
  nowSec = Math.floor(Date.now() / 1000),
  windowSec = ACTIVE_WINDOW_SEC
): ProjectGroup[] {
  const byProject = new Map<string, SessionSummary[]>();
  for (const s of sessions) {
    if (s.machine_id !== machineId || s.is_bot) continue;
    const arr = byProject.get(s.project_id) ?? [];
    arr.push(s);
    byProject.set(s.project_id, arr);
  }

  const groups: ProjectGroup[] = [];
  for (const [projectId, list] of byProject.entries()) {
    const human = sortSessionsByRecency(list.filter((s) => !s.is_automated));
    const activeHuman = human.filter((s) => isSessionActiveInWindow(s, nowSec, windowSec));
    const automated = sortSessionsByRecency(list.filter((s) => Boolean(s.is_automated)));
    const all = sortSessionsByRecency(list);
    const rep = human[0] ?? all[0];
    const agentSource = human.length > 0 ? human : all;
    const agents = Array.from(new Set(agentSource.map((s) => s.agent_type))).sort();
    const isInactive =
      human.length > 0
        ? activeHuman.length === 0
        : !automated.some((s) => isSessionActiveInWindow(s, nowSec, windowSec));

    groups.push({
      machineId,
      projectId,
      projectName: rep.project_name || rep.project_path || projectId,
      projectPath: rep.project_path,
      isGitRepo: list.some((s) => s.is_git_repo),
      humanSessions: human,
      activeHumanSessions: activeHuman,
      inactiveHumanCount: human.length - activeHuman.length,
      automatedSessions: automated,
      allSessions: all,
      recentSessions: human.slice(0, recentLimit),
      recentActiveSessions: activeHuman.slice(0, recentLimit),
      isInactive,
      agents,
      unreadCount: human.filter((s) => s.has_unread && s.status === "idle").length,
      runningCount: human.filter((s) => s.status === "running").length,
      waitingCount: human.filter((s) => s.status === "waiting_input").length,
      errorCount: human.filter((s) => s.status === "error").length,
      latestActivityAt: human.length > 0 ? recencyTimestamp(human[0]) : 0,
    });
  }

  return groups.sort((a, b) => {
    // Projects with human sessions always rank above automated-only projects.
    const aHasHuman = a.humanSessions.length > 0 ? 1 : 0;
    const bHasHuman = b.humanSessions.length > 0 ? 1 : 0;
    if (aHasHuman !== bHasHuman) return bHasHuman - aHasHuman;
    if (a.latestActivityAt !== b.latestActivityAt) {
      return b.latestActivityAt - a.latestActivityAt;
    }
    return a.projectName.localeCompare(b.projectName);
  });
}

export function splitProjectsByActivity(groups: ProjectGroup[]): {
  active: ProjectGroup[];
  inactive: ProjectGroup[];
} {
  const active: ProjectGroup[] = [];
  const inactive: ProjectGroup[] = [];
  for (const g of groups) {
    if (g.isInactive) {
      inactive.push(g);
    } else {
      active.push(g);
    }
  }
  return { active, inactive };
}

export function filterProjectSessions(
  sessions: SessionSummary[],
  opts: {
    machineId: string;
    projectId: string;
    agentFilter: string;
    showAutomated: boolean;
    showInactive?: boolean;
    nowSec?: number;
    activeWindowSec?: number;
  }
): SessionSummary[] {
  const nowSec = opts.nowSec ?? Math.floor(Date.now() / 1000);
  const windowSec = opts.activeWindowSec ?? ACTIVE_WINDOW_SEC;
  const filtered = sessions.filter((s) => {
    if (s.machine_id !== opts.machineId || s.project_id !== opts.projectId) {
      return false;
    }
    if (s.is_bot) {
      return false;
    }
    if (!opts.showAutomated && s.is_automated) {
      return false;
    }
    if (opts.showInactive === false && !isSessionActiveInWindow(s, nowSec, windowSec)) {
      return false;
    }
    if (opts.agentFilter !== "all" && s.agent_type !== opts.agentFilter) {
      return false;
    }
    return true;
  });
  // Keep human sessions sorted strictly by recency; when showAutomated is enabled,
  // still keep human sessions above automated runs so A2A never hijacks the top.
  return [...filtered].sort((a, b) => {
    const autoA = a.is_automated ? 1 : 0;
    const autoB = b.is_automated ? 1 : 0;
    if (autoA !== autoB) return autoA - autoB;
    const diff = recencyTimestamp(b) - recencyTimestamp(a);
    if (diff !== 0) return diff;
    return a.session_id.localeCompare(b.session_id);
  });
}

export function formatRelativeTime(unixSec: number | undefined, nowMs = Date.now()): string {
  if (!unixSec || unixSec <= 0) return "";
  const diffSec = Math.max(0, Math.floor(nowMs / 1000) - unixSec);
  if (diffSec < 60) return "now";
  const mins = Math.floor(diffSec / 60);
  if (mins < 60) return `${mins}m`;
  const hrs = Math.floor(mins / 60);
  if (hrs < 24) return `${hrs}h`;
  const days = Math.floor(hrs / 24);
  if (days < 30) return `${days}d`;
  const months = Math.floor(days / 30);
  return `${months}mo`;
}

export function shortenPath(fullPath: string): string {
  if (!fullPath) return "";
  const homeMatch = fullPath.match(/^\/(?:Users|home)\/[^/]+(\/.*)?$/);
  if (homeMatch) {
    return `~${homeMatch[1] || ""}`;
  }
  return fullPath;
}
