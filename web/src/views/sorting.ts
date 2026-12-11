import type { SessionSummary } from "@actrls/protocol";

function priorityRank(s: SessionSummary): number {
  if (s.status === "waiting_input") return 0;
  if (s.has_unread && s.status === "idle") return 1;
  if (s.status === "running") return 2;
  if (s.has_unread) return 3;
  return 4;
}

function recencyTimestamp(s: SessionSummary): number {
  return s.last_completed_at ?? s.running_since ?? 0;
}

export function sortSessionsByPriority(list: SessionSummary[]): SessionSummary[] {
  return [...list].sort((a, b) => {
    const ra = priorityRank(a);
    const rb = priorityRank(b);
    if (ra !== rb) return ra - rb;
    return recencyTimestamp(b) - recencyTimestamp(a);
  });
}

export function filterActionableInbox(list: SessionSummary[]): SessionSummary[] {
  return sortSessionsByPriority(
    list.filter((s) => s.has_unread || s.status === "running" || s.status === "waiting_input")
  );
}
