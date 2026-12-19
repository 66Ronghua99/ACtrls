import {
  EventTaskAskOpened,
  EventTaskGroupUpdated,
  type BotSummary,
  type HydraClient,
  type InitBotPackRequest,
  type ProjectScopeSummary,
  type TaskAskItem,
  type TaskAskOpenedEvent,
  type TaskGroupSummary,
  type TaskSummary,
  type VaultKeyManager,
  type WireFrame,
} from "@hydra/protocol";
import { DEFAULT_LOCALE, translate, type Locale, type MessageKey } from "../../i18n/index.js";

const TASK_STATUS_KEYS: Record<string, MessageKey> = {
  running: "tasks.status.running",
  ready: "tasks.status.ready",
  queued: "tasks.status.queued",
  staged: "tasks.status.staged",
  gate_checking: "tasks.status.gate_checking",
  needs_you: "tasks.status.needs_you",
  waiting_human: "tasks.status.waiting_human",
  pending_approval: "tasks.status.pending_approval",
  completed: "tasks.status.completed",
  failed: "tasks.status.failed",
  cancelled: "tasks.status.cancelled",
};

const TASK_GROUP_STATUS_KEYS: Record<string, MessageKey> = {
  active: "tasks.groupStatus.active",
  paused: "tasks.groupStatus.paused",
  pending_approval: "tasks.groupStatus.pending_approval",
  draft: "tasks.groupStatus.draft",
  archived: "tasks.groupStatus.archived",
  standalone: "tasks.groupStatus.standalone",
};

const BOT_TRUST_STATUS_KEYS: Record<string, MessageKey> = {
  trusted: "tasks.botTrust.trusted",
  modified: "tasks.botTrust.modified",
  untrusted: "tasks.botTrust.untrusted",
};

const BOT_INDICATOR_STATUS_KEYS: Record<string, MessageKey> = {
  error: "tasks.botStatus.error",
  running: "tasks.botStatus.running",
  enabled: "tasks.botStatus.enabled",
  paused: "tasks.botStatus.paused",
  modified: "tasks.botTrust.modified",
  untrusted: "tasks.botTrust.untrusted",
};

const TASK_ASK_KIND_KEYS: Record<string, MessageKey> = {
  runtime_interaction: "tasks.askKind.runtime_interaction",
  bot_question: "tasks.askKind.bot_question",
  gate_exhausted: "tasks.askKind.gate_exhausted",
  human_finish: "tasks.askKind.human_finish",
  approval_complete: "tasks.askKind.approval_complete",
};

const TASK_EVENT_KIND_KEYS: Record<string, MessageKey> = {
  command: "tasks.eventKind.command",
  file: "tasks.eventKind.file",
  gate: "tasks.eventKind.gate",
  "permission.decision": "tasks.eventKind.permission.decision",
  ask: "tasks.eventKind.ask",
  error: "tasks.eventKind.error",
  emit: "tasks.eventKind.emit",
  status: "tasks.eventKind.status",
};

const PERMISSION_VERDICT_KEYS: Record<string, MessageKey> = {
  allow: "tasks.verdict.allow",
  allowed: "tasks.verdict.allowed",
  approve: "tasks.verdict.approve",
  approved: "tasks.verdict.approved",
  auto_approved: "tasks.verdict.auto_approved",
  "auto-approved": "tasks.verdict.auto-approved",
  deny: "tasks.verdict.deny",
  denied: "tasks.verdict.denied",
  reject: "tasks.verdict.reject",
  rejected: "tasks.verdict.rejected",
  cancel: "tasks.verdict.cancel",
  cancelled: "tasks.verdict.cancelled",
};

export function formatTaskStatus(status: string, locale: Locale = DEFAULT_LOCALE): string {
  if (Object.hasOwn(TASK_STATUS_KEYS, status)) {
    return translate(locale, TASK_STATUS_KEYS[status]!);
  }
  return status;
}

export function formatTaskGroupStatus(
  status: string | undefined,
  locale: Locale = DEFAULT_LOCALE
): string {
  const key = status || "standalone";
  if (Object.hasOwn(TASK_GROUP_STATUS_KEYS, key)) {
    return translate(locale, TASK_GROUP_STATUS_KEYS[key]!);
  }
  return key;
}

export function formatBotTrustStatus(status: string, locale: Locale = DEFAULT_LOCALE): string {
  if (Object.hasOwn(BOT_TRUST_STATUS_KEYS, status)) {
    return translate(locale, BOT_TRUST_STATUS_KEYS[status]!);
  }
  return status;
}

export function formatBotIndicatorStatus(status: string, locale: Locale = DEFAULT_LOCALE): string {
  if (Object.hasOwn(BOT_INDICATOR_STATUS_KEYS, status)) {
    return translate(locale, BOT_INDICATOR_STATUS_KEYS[status]!);
  }
  return status;
}

export function formatTaskAskKind(kind: string, locale: Locale = DEFAULT_LOCALE): string {
  if (Object.hasOwn(TASK_ASK_KIND_KEYS, kind)) {
    return translate(locale, TASK_ASK_KIND_KEYS[kind]!);
  }
  return kind;
}

export function formatTaskEventKind(kind: string, locale: Locale = DEFAULT_LOCALE): string {
  if (Object.hasOwn(TASK_EVENT_KIND_KEYS, kind)) {
    return translate(locale, TASK_EVENT_KIND_KEYS[kind]!);
  }
  return kind;
}

export function formatPermissionVerdict(
  verdict: string,
  locale: Locale = DEFAULT_LOCALE
): string {
  const norm = verdict.trim().toLowerCase();
  if (Object.hasOwn(PERMISSION_VERDICT_KEYS, norm)) {
    return translate(locale, PERMISSION_VERDICT_KEYS[norm]!);
  }
  return verdict;
}

const STARTER_PACK_META: ReadonlyArray<{
  id: InitBotPackRequest["pack"];
  titleKey: MessageKey;
  descKey: MessageKey;
}> = [
  { id: "solo", titleKey: "tasks.pack.solo.title", descKey: "tasks.pack.solo.desc" },
  {
    id: "dev-pr-flow",
    titleKey: "tasks.pack.dev-pr-flow.title",
    descKey: "tasks.pack.dev-pr-flow.desc",
  },
  {
    id: "feature-branch-flow",
    titleKey: "tasks.pack.feature-branch-flow.title",
    descKey: "tasks.pack.feature-branch-flow.desc",
  },
  { id: "cron-ops", titleKey: "tasks.pack.cron-ops.title", descKey: "tasks.pack.cron-ops.desc" },
  {
    id: "pr-ci-hardened",
    titleKey: "tasks.pack.pr-ci-hardened.title",
    descKey: "tasks.pack.pr-ci-hardened.desc",
  },
];

export function getStarterPacks(locale: Locale = DEFAULT_LOCALE): Array<{
  id: InitBotPackRequest["pack"];
  title: string;
  desc: string;
}> {
  return STARTER_PACK_META.map((p) => ({
    id: p.id,
    title: translate(locale, p.titleKey),
    desc: translate(locale, p.descKey),
  }));
}

export function getTaskStatusFilterOptions(
  locale: Locale = DEFAULT_LOCALE
): Array<{ value: string; label: string }> {
  return [
    { value: "all", label: translate(locale, "tasks.filter.allStatuses") },
    { value: "running", label: formatTaskStatus("running", locale) },
    { value: "ready", label: formatTaskStatus("ready", locale) },
    { value: "needs_you", label: formatTaskStatus("needs_you", locale) },
    { value: "completed", label: formatTaskStatus("completed", locale) },
    { value: "failed", label: formatTaskStatus("failed", locale) },
  ];
}

export const STARTER_PACKS: Array<{
  id: InitBotPackRequest["pack"];
  title: string;
  desc: string;
}> = [
  {
    id: "solo",
    title: "Solo Assistant",
    desc: "1 general.task + 1 readonly bot (agy · gemini-4-neon · high). Ready in 5 seconds.",
  },
  {
    id: "dev-pr-flow",
    title: "Dev → Review → Merge",
    desc: "3-bot pipeline with isolated git worktrees, independent review, and Owner merge approval.",
  },
  {
    id: "feature-branch-flow",
    title: "Feature Branch Flow",
    desc: "Multi-feature parallel branch development with per-branch serial merge and Owner-approved release merge into dev.",
  },
  {
    id: "cron-ops",
    title: "Scheduled Ops Watcher",
    desc: "Weekday cron read-only health check bot with Needs You escalation.",
  },
  {
    id: "pr-ci-hardened",
    title: "Hardened PR + CI Queue",
    desc: "Full Dev/Review/Merge team + hourly CI/PR watcher with rate limits & strict hop caps.",
  },
];

export const TASK_STATUS_FILTER_OPTIONS: ReadonlyArray<{
  value: string;
  label: string;
}> = [
  { value: "all", label: "All statuses" },
  { value: "running", label: "running" },
  { value: "ready", label: "ready" },
  { value: "needs_you", label: "needs_you" },
  { value: "completed", label: "completed" },
  { value: "failed", label: "failed" },
];

export function shouldRefreshTasksOnEvent(action?: string): boolean {
  return (
    action === "task.updated" ||
    action === "task.ask" ||
    action === "task.chain_completed" ||
    action === "bot.registry" ||
    action === EventTaskGroupUpdated
  );
}

export function computeNeedsYouCount(
  openAsks: ReadonlyArray<TaskAskItem>,
  taskGroups: ReadonlyArray<TaskGroupSummary>
): number {
  const pendingGroups = taskGroups.filter((g) => g.status === "pending_approval").length;
  return openAsks.length + pendingGroups;
}

export function formatContextChips(
  context?: Record<string, unknown>
): Array<{ key: string; value: string }> {
  if (!context) return [];
  const out: Array<{ key: string; value: string }> = [];
  for (const key of Object.keys(context).sort()) {
    const raw = context[key];
    if (raw === undefined || raw === null || raw === "") continue;
    let formatted: string;
    if (typeof raw === "string" || typeof raw === "number" || typeof raw === "boolean") {
      formatted = String(raw);
    } else {
      try {
        formatted = JSON.stringify(raw);
      } catch {
        formatted = String(raw);
      }
    }
    out.push({ key, value: formatted });
  }
  return out;
}

export interface FormattedTaskGroupContext {
  branchLabel: string | null;
  otherChips: Array<{ key: string; value: string }>;
}

export function formatTaskGroupContext(
  context?: Record<string, unknown>
): FormattedTaskGroupContext {
  const allChips = formatContextChips(context);
  let baseBranch = "";
  let targetBranch = "";
  const otherChips: Array<{ key: string; value: string }> = [];

  for (const chip of allChips) {
    if (chip.key === "base_branch") {
      baseBranch = chip.value;
    } else if (chip.key === "target_branch") {
      targetBranch = chip.value;
    } else {
      otherChips.push(chip);
    }
  }

  let branchLabel: string | null = null;
  if (targetBranch && baseBranch) {
    branchLabel = `${targetBranch} → ${baseBranch}`;
  } else if (targetBranch) {
    branchLabel = targetBranch;
  } else if (baseBranch) {
    branchLabel = baseBranch;
  }

  return { branchLabel, otherChips };
}

export function filterVisibleTaskScopes(
  scopes: ReadonlyArray<ProjectScopeSummary>,
  allTasks: ReadonlyArray<TaskSummary>,
  taskGroups: ReadonlyArray<TaskGroupSummary>,
  selectedScope: string
): ProjectScopeSummary[] {
  const activeProjectRoots = new Set<string>();
  for (const t of allTasks) {
    if (t.project_root) activeProjectRoots.add(t.project_root);
  }
  for (const g of taskGroups) {
    if (g.project_root) activeProjectRoots.add(g.project_root);
  }
  return scopes.filter((sc) => {
    if (sc.scope_root === "") return true;
    if (sc.scope_root === selectedScope) return true;
    if (sc.bot_count > 0 || sc.running_tasks > 0 || sc.needs_you_count > 0) return true;
    return activeProjectRoots.has(sc.scope_root);
  });
}

export interface BotsHealthSummary {
  total: number;
  enabled: number;
  running: number;
  untrusted: number;
  errored: number;
  needsAttention: boolean;
}

export function summarizeBotsHealth(bots: ReadonlyArray<BotSummary>): BotsHealthSummary {
  let enabled = 0;
  let running = 0;
  let untrusted = 0;
  let errored = 0;
  for (const b of bots) {
    if (b.trust_status === "trusted" && b.enabled) enabled++;
    if (b.active_runs > 0) running += b.active_runs;
    if (b.trust_status !== "trusted") untrusted++;
    if (b.validation_error) errored++;
  }
  return {
    total: bots.length,
    enabled,
    running,
    untrusted,
    errored,
    needsAttention: untrusted > 0 || errored > 0,
  };
}

export async function dispatchSignedTaskAction(opts: {
  client: HydraClient;
  vault: VaultKeyManager;
  machineId: string;
  action: string;
  payload: unknown;
  onRequestUnlock: () => void;
}): Promise<{ ok: boolean; error?: string; locked?: boolean }> {
  if (!opts.machineId) return { ok: false };
  if (!opts.vault.isUnlocked()) {
    opts.onRequestUnlock();
    return { ok: false, locked: true };
  }
  try {
    const env = await opts.vault.signWriteEnvelope(opts.machineId, opts.action, opts.payload);
    const resp = await opts.client.rpc(opts.machineId, opts.action, env);
    if (resp.error) {
      return { ok: false, error: resp.error.message };
    }
    return { ok: true };
  } catch (e) {
    return {
      ok: false,
      error: e instanceof Error ? e.message : "Signed action failed",
    };
  }
}

export function hasNonTerminalGroupTasks(counts: TaskGroupSummary["counts"]): boolean {
  return (
    (counts.staged ?? 0) +
      (counts.pending_approval ?? 0) +
      (counts.ready ?? 0) +
      (counts.running ?? 0) +
      (counts.gate_checking ?? 0) +
      (counts.needs_you ?? 0) >
    0
  );
}

export function groupTasksByRoot(
  tasks: TaskSummary[]
): Array<{ rootId: string; items: TaskSummary[] }> {
  const byRoot = new Map<string, TaskSummary[]>();
  for (const t of tasks) {
    const rid = t.root_id || t.id;
    const arr = byRoot.get(rid) ?? [];
    arr.push(t);
    byRoot.set(rid, arr);
  }
  const chains: Array<{ rootId: string; items: TaskSummary[]; latest: number }> = [];
  for (const [rootId, items] of byRoot.entries()) {
    items.sort((a, b) => a.hop_count - b.hop_count || a.created_at - b.created_at);
    const latest = Math.max(...items.map((x) => x.updated_at || x.created_at));
    chains.push({ rootId, items, latest });
  }
  chains.sort((a, b) => b.latest - a.latest);
  return chains.map(({ rootId, items }) => ({ rootId, items }));
}

export function formatDuration(sec: number, locale: Locale = DEFAULT_LOCALE): string {
  if (!sec || sec <= 0) return "—";
  if (sec < 60) {
    return translate(locale, "tasks.duration.seconds", { value: Math.round(sec) });
  }
  return translate(locale, "tasks.duration.minutes", { value: (sec / 60).toFixed(1) });
}

export const MAX_APPROVAL_TOASTS = 3;
export const APPROVAL_TOAST_TTL_MS = 12_000;

export interface TaskApprovalToastItem {
  id: string;
  machineId: string;
  kind: "ask" | "task_group";
  label: string;
  title: string;
  detail: string;
  subtitle: string;
}

export type GlobalTaskEventClass = "needs_you_refresh" | "ignore" | null;

export function classifyGlobalTaskEvent(action?: string): GlobalTaskEventClass {
  if (action === "task.event" || action === "bot.registry") {
    return "ignore";
  }
  if (
    action === EventTaskAskOpened ||
    action === "task.updated" ||
    action === "task.chain_completed" ||
    action === EventTaskGroupUpdated
  ) {
    return "needs_you_refresh";
  }
  return null;
}

export function extractTaskApprovalToast(
  frame: WireFrame,
  lookupMachineName?: (machineId: string) => string | undefined
): TaskApprovalToastItem | null {
  if (frame.type !== "event" || !frame.payload || typeof frame.payload !== "object") {
    return null;
  }

  if (frame.action === EventTaskAskOpened) {
    const ev = frame.payload as Partial<TaskAskOpenedEvent>;
    if (!ev.ask || typeof ev.ask !== "object") return null;
    const machineId =
      (typeof frame.machine_id === "string" && frame.machine_id.trim()) ||
      (typeof ev.machine_id === "string" && ev.machine_id.trim()) ||
      "";
    if (!machineId) return null;

    const askId = typeof ev.ask.id === "string" ? ev.ask.id.trim() : "";
    const dedupeId = askId
      ? `ask:${askId}`
      : `ask:${machineId}:${ev.ask.task_id ?? ""}:${ev.ask.created_at ?? 0}`;
    const machineName =
      (typeof ev.machine_name === "string" && ev.machine_name.trim()) ||
      lookupMachineName?.(machineId) ||
      machineId;
    const projectName = typeof ev.project_name === "string" ? ev.project_name.trim() : "";
    const subtitle = projectName ? `${machineName} · ${projectName}` : machineName;
    const title =
      (typeof ev.task_title === "string" && ev.task_title.trim()) || "Bot needs your input";
    const detail = typeof ev.ask.prompt === "string" ? ev.ask.prompt.trim() : "";

    return {
      id: dedupeId,
      machineId,
      kind: "ask",
      label: "Needs You",
      title,
      detail,
      subtitle,
    };
  }

  if (frame.action === EventTaskGroupUpdated) {
    const ev = frame.payload as Partial<TaskGroupSummary>;
    if (ev.status !== "pending_approval" || ev.notify !== true) return null;
    const groupId = typeof ev.id === "string" ? ev.id.trim() : "";
    if (!groupId) return null;
    const machineId =
      (typeof frame.machine_id === "string" && frame.machine_id.trim()) ||
      (typeof ev.machine_id === "string" && ev.machine_id.trim()) ||
      "";
    if (!machineId) return null;

    const machineName =
      (typeof ev.machine_name === "string" && ev.machine_name.trim()) ||
      lookupMachineName?.(machineId) ||
      machineId;
    const projectName = typeof ev.project_name === "string" ? ev.project_name.trim() : "";
    const subtitle =
      projectName && projectName !== "Global" ? `${machineName} · ${projectName}` : machineName;
    const title = (typeof ev.title === "string" && ev.title.trim()) || "Task Group";

    return {
      id: `tg:${groupId}`,
      machineId,
      kind: "task_group",
      label: "Approval Needed",
      title,
      detail: "Task group ready for your approval",
      subtitle,
    };
  }

  return null;
}

export function shouldSuppressTaskApprovalToast(opts: {
  eventMachineId: string;
  activeMachineId: string | null;
  isDesktop: boolean;
  desktopTasksVisible: boolean;
  mobileNavSection: string;
  hasMobileActiveSession: boolean;
}): boolean {
  if (!opts.eventMachineId || opts.activeMachineId !== opts.eventMachineId) {
    return false;
  }
  if (opts.isDesktop) {
    return opts.desktopTasksVisible;
  }
  return !opts.hasMobileActiveSession && opts.mobileNavSection === "tasks";
}

export function enqueueTaskApprovalToast(
  queue: ReadonlyArray<TaskApprovalToastItem>,
  seenIds: Set<string>,
  item: TaskApprovalToastItem,
  maxItems = MAX_APPROVAL_TOASTS,
  maxSeenIds = 200
): {
  accepted: boolean;
  next: TaskApprovalToastItem[];
  evictedIds: string[];
} {
  if (seenIds.has(item.id) || queue.some((existing) => existing.id === item.id)) {
    return { accepted: false, next: [...queue], evictedIds: [] };
  }
  seenIds.add(item.id);
  while (seenIds.size > maxSeenIds) {
    const oldest = seenIds.values().next().value;
    if (oldest === undefined) break;
    seenIds.delete(oldest);
  }
  const combined = [item, ...queue];
  const next = combined.slice(0, maxItems);
  const evictedIds = combined.slice(maxItems).map((t) => t.id);
  return { accepted: true, next, evictedIds };
}

export type WaitingReasonKind = "lock" | "deps" | "group" | "other";

export function statusBadgeClass(status: string): string {
  switch (status) {
    case "completed":
      return "bg-success-subtle text-success border-success-line";
    case "running":
    case "gate_checking":
      return "bg-info-subtle text-info border-info-line";
    case "ready":
    case "queued":
      return "bg-accent-subtle text-accent-text border-accent-line";
    case "staged":
      return "bg-elevated text-fg-secondary border-line";
    case "needs_you":
    case "waiting_human":
    case "pending_approval":
      return "bg-warning-subtle text-warning border-warning-line";
    case "failed":
      return "bg-danger-subtle text-danger border-danger-line";
    case "cancelled":
      return "bg-elevated text-fg-muted border-line";
    default:
      return "bg-elevated text-fg-secondary border-line";
  }
}

export function taskGroupStatusBadgeClass(status: string): string {
  switch (status) {
    case "active":
      return "bg-success-subtle text-success border-success-line";
    case "paused":
    case "pending_approval":
      return "bg-warning-subtle text-warning border-warning-line";
    case "draft":
      return "bg-accent-subtle text-accent-text border-accent-line";
    case "archived":
      return "bg-elevated text-fg-muted border-line";
    default:
      return "bg-elevated text-fg-secondary border-line";
  }
}

export function waitingReasonBadgeClass(kind: WaitingReasonKind): string {
  switch (kind) {
    case "lock":
      return "bg-warning-subtle text-warning border-warning-line";
    case "deps":
      return "bg-accent-subtle text-accent-text border-accent-line";
    case "group":
      return "bg-info-subtle text-info border-info-line";
    default:
      return "bg-elevated text-fg-secondary border-line";
  }
}

export function botTrustBadgeClass(trustStatus: string, enabled?: boolean): string {
  switch (trustStatus) {
    case "trusted":
      return enabled === false
        ? "border-line bg-elevated text-fg-muted hover:text-fg-secondary hover:bg-hover"
        : "border-success-line bg-success-subtle text-success hover:opacity-90";
    case "modified":
    case "untrusted":
      return "border-warning-line bg-warning-subtle text-warning";
    default:
      return "border-line bg-elevated text-fg-muted";
  }
}
