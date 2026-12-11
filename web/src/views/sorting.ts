import type { SessionSummary } from "@actrls/protocol";

export function sessionCompositeKey(
  s: Pick<SessionSummary, "machine_id" | "agent_type" | "session_id">
): string {
  return `${s.machine_id}:${s.agent_type}:${s.session_id}`;
}

export function recencyTimestamp(s: SessionSummary): number {
  return s.last_completed_at ?? s.running_since ?? 0;
}

function priorityRank(s: SessionSummary): number {
  if (s.status === "waiting_input") return 0;
  if (s.has_unread && s.status === "idle") return 1;
  if (s.status === "running") return 2;
  if (s.has_unread) return 3;
  return 4;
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
 * that need input, have unread replies, or are actively running.
 */
export function filterActionableInbox(list: SessionSummary[]): SessionSummary[] {
  return sortSessionsByPriority(
    list.filter(
      (s) =>
        !s.is_automated &&
        (s.has_unread || s.status === "running" || s.status === "waiting_input")
    )
  );
}

export function filterPinnedSessions(list: SessionSummary[]): SessionSummary[] {
  return sortSessionsByRecency(list.filter((s) => Boolean(s.pinned)));
}

export interface ProjectGroup {
  machineId: string;
  projectId: string;
  projectName: string;
  projectPath: string;
  isGitRepo: boolean;
  humanSessions: SessionSummary[];
  automatedSessions: SessionSummary[];
  allSessions: SessionSummary[];
  recentSessions: SessionSummary[]; // up to 5 non-automated sessions sorted strictly by recency
  agents: string[];
  unreadCount: number;
  runningCount: number;
  waitingCount: number;
  latestActivityAt: number;
}

export function groupProjectsForMachine(
  sessions: SessionSummary[],
  machineId: string,
  recentLimit = 5
): ProjectGroup[] {
  const byProject = new Map<string, SessionSummary[]>();
  for (const s of sessions) {
    if (s.machine_id !== machineId) continue;
    const arr = byProject.get(s.project_id) ?? [];
    arr.push(s);
    byProject.set(s.project_id, arr);
  }

  const groups: ProjectGroup[] = [];
  for (const [projectId, list] of byProject.entries()) {
    const human = sortSessionsByRecency(list.filter((s) => !s.is_automated));
    const automated = sortSessionsByRecency(list.filter((s) => Boolean(s.is_automated)));
    const all = sortSessionsByRecency(list);
    const rep = human[0] ?? all[0];
    const agentSource = human.length > 0 ? human : all;
    const agents = Array.from(new Set(agentSource.map((s) => s.agent_type))).sort();

    groups.push({
      machineId,
      projectId,
      projectName: rep.project_name || rep.project_path || projectId,
      projectPath: rep.project_path,
      isGitRepo: list.some((s) => s.is_git_repo),
      humanSessions: human,
      automatedSessions: automated,
      allSessions: all,
      recentSessions: human.slice(0, recentLimit),
      agents,
      unreadCount: human.filter((s) => s.has_unread).length,
      runningCount: human.filter((s) => s.status === "running").length,
      waitingCount: human.filter((s) => s.status === "waiting_input").length,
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

export function filterProjectSessions(
  sessions: SessionSummary[],
  opts: {
    machineId: string;
    projectId: string;
    agentFilter: string;
    showAutomated: boolean;
  }
): SessionSummary[] {
  const filtered = sessions.filter((s) => {
    if (s.machine_id !== opts.machineId || s.project_id !== opts.projectId) {
      return false;
    }
    if (!opts.showAutomated && s.is_automated) {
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
