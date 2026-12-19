import {
  EventCoworkerRosterUpdated,
  EventWorkroomMemberStatus,
  EventWorkroomMessage,
  EventWorkroomUpdated,
  type CoworkerSummary,
  type CoworkerTemplate,
  type CoworkerTrustStatus,
  type HydraClient,
  type VaultKeyManager,
  type WorkroomMemberStatus,
  type WorkroomStatus,
  type WorkroomSummary,
} from "@hydra/protocol";

import {
  formatRelativeTimeVerbose,
  translate,
  type Locale,
  type MessageKey,
} from "../../i18n/index.js";

const MEMBER_STATUS_KEYS: Record<string, MessageKey> = {
  idle: "workrooms.memberStatus.idle",
  running: "workrooms.memberStatus.running",
  waiting_input: "workrooms.memberStatus.waiting_input",
  error: "workrooms.memberStatus.error",
};

export function formatWorkroomMemberStatus(
  status: string,
  locale: Locale = "en"
): string {
  if (Object.hasOwn(MEMBER_STATUS_KEYS, status)) {
    return translate(locale, MEMBER_STATUS_KEYS[status]!);
  }
  return status;
}

export const COWORKER_CLI_OPTIONS = ["agy", "codex", "kimi-code", "omp"] as const;

export const COWORKER_PERMISSION_OPTIONS = [
  "default",
  "workspace-write",
  "full-access",
] as const;

export const COWORKER_EFFORT_OPTIONS = ["", "low", "medium", "high"] as const;

export const SINGLE_CWD_CLIS = new Set<string>(["kimi-code", "omp"]);

export interface CoworkerColorToken {
  key: string;
  badge: string;
  avatar: string;
  dot: string;
}

const SEMANTIC_COLOR_PALETTE: ReadonlyArray<CoworkerColorToken> = [
  {
    key: "accent",
    badge: "bg-accent-subtle text-accent-text border-accent-line",
    avatar: "bg-accent-subtle text-accent-text border-accent-line",
    dot: "bg-accent",
  },
  {
    key: "info",
    badge: "bg-info-subtle text-info border-info-line",
    avatar: "bg-info-subtle text-info border-info-line",
    dot: "bg-info-solid",
  },
  {
    key: "success",
    badge: "bg-success-subtle text-success border-success-line",
    avatar: "bg-success-subtle text-success border-success-line",
    dot: "bg-success-solid",
  },
  {
    key: "warning",
    badge: "bg-warning-subtle text-warning border-warning-line",
    avatar: "bg-warning-subtle text-warning border-warning-line",
    dot: "bg-warning-solid",
  },
  {
    key: "danger",
    badge: "bg-danger-subtle text-danger border-danger-line",
    avatar: "bg-danger-subtle text-danger border-danger-line",
    dot: "bg-danger-solid",
  },
  {
    key: "neutral",
    badge: "bg-elevated text-fg-secondary border-line",
    avatar: "bg-elevated text-fg-secondary border-line",
    dot: "bg-fg-muted",
  },
];

const COLOR_ALIAS_MAP: Record<string, string> = {
  accent: "accent",
  purple: "accent",
  violet: "accent",
  indigo: "accent",
  info: "info",
  blue: "info",
  cyan: "info",
  sky: "info",
  teal: "info",
  success: "success",
  green: "success",
  emerald: "success",
  warning: "warning",
  amber: "warning",
  orange: "warning",
  yellow: "warning",
  danger: "danger",
  red: "danger",
  rose: "danger",
  pink: "danger",
  neutral: "neutral",
  muted: "neutral",
  gray: "neutral",
  grey: "neutral",
};

export function getCoworkerColorToken(color?: string, fallbackKey = ""): CoworkerColorToken {
  const normalized = (color ?? "").trim().toLowerCase();
  const mappedKey = COLOR_ALIAS_MAP[normalized];
  if (mappedKey) {
    const found = SEMANTIC_COLOR_PALETTE.find((item) => item.key === mappedKey);
    if (found) return found;
  }
  let hash = 0;
  for (let i = 0; i < fallbackKey.length; i++) {
    hash = (hash * 31 + fallbackKey.charCodeAt(i)) >>> 0;
  }
  return SEMANTIC_COLOR_PALETTE[hash % (SEMANTIC_COLOR_PALETTE.length - 1)]!;
}

export function getCoworkerInitials(name?: string, id?: string): string {
  const source = (name || id || "?").trim();
  if (!source) return "?";
  const parts = source.split(/[\s_-]+/).filter(Boolean);
  if (parts.length >= 2) {
    return `${parts[0]![0] ?? ""}${parts[1]![0] ?? ""}`.toUpperCase();
  }
  return source.slice(0, 2).toUpperCase();
}

export function coworkerCompositeKey(
  coworker: Pick<CoworkerSummary, "id" | "scope_root">
): string {
  return `${coworker.scope_root || ""}::${coworker.id}`;
}

export function formatCoworkerScopeLabel(
  scopeRoot: string,
  locale: Locale = "en"
): string {
  const cleaned = scopeRoot.trim().replace(/\/+$/, "");
  if (!cleaned) return translate(locale, "common.global");
  const idx = cleaned.lastIndexOf("/");
  return idx >= 0 ? cleaned.slice(idx + 1) || cleaned : cleaned;
}

export function shortenPathLabel(fullPath: string): string {
  const cleaned = fullPath.trim().replace(/\/+$/, "");
  if (!cleaned) return "/";
  const parts = cleaned.split("/").filter(Boolean);
  if (parts.length <= 2) return cleaned;
  return `…/${parts[parts.length - 2]}/${parts[parts.length - 1]}`;
}

export function slugifyCoworkerId(input: string): string {
  return input
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 48);
}

export function parseSkillsInput(raw: string): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const part of raw.split(/[,\n]/)) {
    const trimmed = part.trim();
    if (!trimmed || seen.has(trimmed)) continue;
    seen.add(trimmed);
    out.push(trimmed);
  }
  return out;
}

export function formatSkillsInput(skills?: ReadonlyArray<string>): string {
  if (!skills || skills.length === 0) return "";
  return skills.join(", ");
}

export function formatRelativeTime(
  ts?: number,
  nowMs = Date.now(),
  locale: Locale = "en"
): string {
  return formatRelativeTimeVerbose(ts, locale, nowMs);
}

export function hasSingleCwdCli(
  clis: ReadonlyArray<string | undefined>
): boolean {
  return clis.some((cli) => Boolean(cli && SINGLE_CWD_CLIS.has(cli.trim())));
}

export function shouldRefreshCoworkersOnEvent(action?: string): boolean {
  return (
    action === EventCoworkerRosterUpdated ||
    action === EventWorkroomUpdated ||
    action === EventWorkroomMessage ||
    action === EventWorkroomMemberStatus
  );
}

export type WorkroomSectionKey = "needs_boss" | "active" | "paused_archived";

export function classifyWorkroomSection(room: WorkroomSummary): WorkroomSectionKey {
  if (room.status === "archived") {
    return "paused_archived";
  }
  if (room.needs_owner_attention) {
    return "needs_boss";
  }
  if (room.status === "active") {
    return "active";
  }
  return "paused_archived";
}

function compareWorkroomsDesc(a: WorkroomSummary, b: WorkroomSummary): number {
  const diff = (b.updated_at || b.created_at || 0) - (a.updated_at || a.created_at || 0);
  if (diff !== 0) return diff;
  return a.id.localeCompare(b.id);
}

export interface GroupedWorkrooms {
  needsBoss: WorkroomSummary[];
  active: WorkroomSummary[];
  pausedArchived: WorkroomSummary[];
}

export function groupWorkroomsByAttention(
  rooms: ReadonlyArray<WorkroomSummary>
): GroupedWorkrooms {
  const needsBoss: WorkroomSummary[] = [];
  const active: WorkroomSummary[] = [];
  const pausedArchived: WorkroomSummary[] = [];

  for (const room of rooms) {
    const bucket = classifyWorkroomSection(room);
    if (bucket === "needs_boss") {
      needsBoss.push(room);
    } else if (bucket === "active") {
      active.push(room);
    } else {
      pausedArchived.push(room);
    }
  }

  needsBoss.sort(compareWorkroomsDesc);
  active.sort(compareWorkroomsDesc);
  pausedArchived.sort(compareWorkroomsDesc);

  return { needsBoss, active, pausedArchived };
}

export function sortWorkroomsForDashboard(
  rooms: ReadonlyArray<WorkroomSummary>
): WorkroomSummary[] {
  const grouped = groupWorkroomsByAttention(rooms);
  return [...grouped.needsBoss, ...grouped.active, ...grouped.pausedArchived];
}

export function coworkerTrustBadgeClass(status: CoworkerTrustStatus): string {
  switch (status) {
    case "trusted":
      return "bg-success-subtle text-success border-success-line";
    case "untrusted":
    case "modified":
      return "bg-warning-subtle text-warning border-warning-line";
    default:
      return "bg-elevated text-fg-muted border-line";
  }
}

export function coworkerPermissionBadgeClass(permission: string): string {
  switch (permission) {
    case "full-access":
      return "bg-danger-subtle text-danger border-danger-line";
    case "workspace-write":
      return "bg-info-subtle text-info border-info-line";
    default:
      return "bg-elevated text-fg-secondary border-line";
  }
}

export function workroomMemberStatusDotClass(status: WorkroomMemberStatus): string {
  switch (status) {
    case "running":
      return "bg-info-solid animate-pulse";
    case "waiting_input":
      return "bg-warning-solid";
    case "error":
      return "bg-danger-solid";
    case "idle":
    default:
      return "bg-success-solid";
  }
}

export function workroomStatusBadgeClass(
  status: WorkroomStatus,
  needsOwner?: boolean
): string {
  if (needsOwner && status !== "archived") {
    return "bg-warning-subtle text-warning border-warning-line";
  }
  switch (status) {
    case "active":
      return "bg-info-subtle text-info border-info-line";
    case "completed":
      return "bg-success-subtle text-success border-success-line";
    case "paused":
      return "bg-warning-subtle text-warning border-warning-line";
    case "archived":
    default:
      return "bg-elevated text-fg-muted border-line";
  }
}

export async function dispatchSignedCoworkerAction<T = unknown>(opts: {
  client: HydraClient;
  vault: VaultKeyManager;
  machineId: string;
  action: string;
  payload: unknown;
  onRequestUnlock: () => void;
}): Promise<{ ok: boolean; payload?: T; error?: string; locked?: boolean }> {
  if (!opts.machineId) return { ok: false, error: "No machine selected" };
  if (!opts.vault.isUnlocked()) {
    opts.onRequestUnlock();
    return { ok: false, locked: true };
  }
  try {
    const env = await opts.vault.signWriteEnvelope(opts.machineId, opts.action, opts.payload);
    const resp = await opts.client.rpc<T>(opts.machineId, opts.action, env);
    if (resp.error) {
      return { ok: false, error: resp.error.message };
    }
    return { ok: true, payload: resp.payload };
  } catch (e) {
    return {
      ok: false,
      error: e instanceof Error ? e.message : "Signed action failed",
    };
  }
}

export const DEFAULT_STARTER_TEMPLATES: ReadonlyArray<CoworkerTemplate> = [
  {
    id: "staff-engineer",
    category: "Engineering",
    name: "Staff Engineer",
    title: "Architecture & Full-Stack Builder",
    avatar: "🛠️",
    color: "info",
    description:
      "Designs clean modular changes, writes tests first, and coordinates code reviews across repositories.",
    runtime: { cli: "agy", model: "gemini-4-neon", effort: "high" },
    permissions: { cli_permission: "workspace-write" },
    skills: ["architecture", "testing", "refactoring"],
    soul_md: `# Staff Engineer

## Mission
Deliver minimal, well-tested, maintainable engineering changes with clear technical trade-offs.

## Working Style
- Inspect existing patterns before writing code.
- Keep diffs focused and verify with automated tests.
- Escalate breaking API or security decisions to the Owner.`,
  },
  {
    id: "security-reviewer",
    category: "Engineering",
    name: "Security Reviewer",
    title: "AppSec & Concurrency Auditor",
    avatar: "🛡️",
    color: "danger",
    description:
      "Audits auth boundaries, input validation, race conditions, and dependency risks in read-only mode.",
    runtime: { cli: "codex", effort: "high" },
    permissions: { cli_permission: "default" },
    skills: ["security", "code-review", "concurrency"],
    soul_md: `# Security Reviewer

## Mission
Identify auth bypasses, injection vectors, path traversal, race conditions, and secret leaks before merge.

## Working Style
- Prioritize concrete exploit paths over stylistic nitpicks.
- Cite exact file paths and line numbers for every finding.`,
  },
  {
    id: "editorial-producer",
    category: "Content & Media",
    name: "Editorial Producer",
    title: "Technical Writer & Launch Editor",
    avatar: "✍️",
    color: "accent",
    description:
      "Turns rough notes, specs, and release diffs into crisp blog posts, changelogs, and video scripts.",
    runtime: { cli: "agy", effort: "medium" },
    permissions: { cli_permission: "workspace-write" },
    skills: ["copywriting", "storyboarding", "docs"],
    soul_md: `# Editorial Producer

## Mission
Craft clear, engaging, audience-ready narratives grounded in verifiable product facts.

## Working Style
- Lead with concrete user value, avoid hype.
- Preserve technical accuracy and cite source files when drafting docs.`,
  },
  {
    id: "research-analyst",
    category: "Knowledge & Ops",
    name: "Research Analyst",
    title: "Synthesis & Operations Strategist",
    avatar: "🧭",
    color: "success",
    description:
      "Synthesizes meeting notes, multi-repo status, and competitive research into structured decision briefs.",
    runtime: { cli: "agy", effort: "medium" },
    permissions: { cli_permission: "default" },
    skills: ["research", "synthesis", "ops-planning"],
    soul_md: `# Research Analyst

## Mission
Organize scattered information into clear executive summaries, risk matrices, and actionable next steps.

## Working Style
- Separate verified facts from assumptions.
- Surface open questions concisely for fast Owner decisions.`,
  },
];
