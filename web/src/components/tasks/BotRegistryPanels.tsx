import React, { useState } from "react";
import {
  ArrowRight,
  BookOpen,
  Bot,
  ChevronDown,
  ChevronRight,
  Clock,
  Layers,
  Plus,
  ShieldCheck,
  Sparkles,
} from "lucide-react";
import type { BotGroupSummary, BotSummary } from "@hydra/protocol";
import { botTrustBadgeClass, STARTER_PACKS, summarizeBotsHealth } from "./tasksUtils.js";

export interface ColdStartCardProps {
  targetScope: string;
  copiedPrompt: boolean;
  busyAction: boolean;
  onCopyInitPrompt: () => void;
  onSignedAction: (action: string, payload: unknown) => void | Promise<void>;
}

export function ColdStartCard({
  targetScope,
  copiedPrompt,
  busyAction,
  onCopyInitPrompt,
  onSignedAction,
}: ColdStartCardProps) {
  return (
    <div className="rounded-2xl border border-line bg-surface p-4 space-y-3">
      <div className="flex flex-col sm:flex-row sm:items-start sm:justify-between gap-2.5 sm:gap-3">
        <div className="min-w-0">
          <div className="flex items-center gap-2 text-sm font-semibold text-fg">
            <Sparkles className="h-4 w-4 text-accent-text shrink-0" />
            <span>Initialize Workflow Bots ({targetScope ? targetScope.split("/").pop() : "Global"})</span>
          </div>
          <p className="text-xs text-fg-muted mt-1">
            No workflow bots configured in this scope yet. Pick a Starter Pack (defaults to{" "}
            <code className="font-mono text-code-fg bg-code-inline px-1 rounded">agy · gemini-4-neon · high</code>) or let any
            coding session generate custom bots via{" "}
            <code className="font-mono text-code-fg bg-code-inline px-1 rounded">hydra-bot-init</code>.
          </p>
        </div>
        <button
          type="button"
          onClick={onCopyInitPrompt}
          className="h-7 shrink-0 self-start sm:self-auto rounded-lg border border-accent-line bg-accent-subtle hover:opacity-90 px-2.5 text-[11px] font-medium text-accent-text"
        >
          {copiedPrompt ? "Copied Skill Prompt!" : "Copy hydra-bot-init Prompt"}
        </button>
      </div>

      <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
        {STARTER_PACKS.map((p) => (
          <div
            key={p.id}
            className="rounded-xl border border-line-subtle bg-surface-subtle p-3 flex flex-col justify-between gap-2"
          >
            <div>
              <div className="text-xs font-semibold text-fg">{p.title}</div>
              <p className="text-[11px] text-fg-muted mt-0.5">{p.desc}</p>
            </div>
            <button
              type="button"
              disabled={busyAction}
              onClick={() =>
                void onSignedAction("init_bot_pack", {
                  scope_root: targetScope,
                  pack: p.id,
                  auto_trust: true,
                })
              }
              className="h-7 w-full rounded-lg border border-line bg-elevated hover:bg-accent hover:border-accent hover:text-accent-fg text-xs font-medium text-fg transition disabled:opacity-50"
            >
              Initialize & Trust {p.id}
            </button>
          </div>
        ))}
      </div>
    </div>
  );
}

export interface BotCardProps {
  bot: BotSummary;
  showScopeBadge: boolean;
  busyAction: boolean;
  onOpenMemory: (target: { scopeRoot: string; botId: string }) => void;
  onSignedAction: (action: string, payload: unknown) => void | Promise<void>;
}

export interface BotCardViewProps extends BotCardProps {
  expanded: boolean;
  onToggleExpand: () => void;
  trustPreviewOpen?: boolean;
  onOpenTrustPreview?: () => void;
  onCancelTrustPreview?: () => void;
}

export const SOUL_PREVIEW_TRUNCATION_RUNES = 1500;

export function isSoulPreviewTruncated(preview?: string): boolean {
  if (!preview) return false;
  return Array.from(preview).length >= SOUL_PREVIEW_TRUNCATION_RUNES;
}

function botStatusIndicator(bot: BotSummary): { dotClass: string; label: string } {
  if (bot.validation_error) return { dotClass: "bg-danger-solid", label: "error" };
  if (bot.trust_status !== "trusted") return { dotClass: "bg-warning-solid", label: bot.trust_status };
  if (bot.active_runs > 0) return { dotClass: "bg-info-solid animate-pulse", label: "running" };
  if (bot.enabled) return { dotClass: "bg-success-solid", label: "enabled" };
  return { dotClass: "bg-fg-faint", label: "paused" };
}

export function BotCardView({
  bot: b,
  showScopeBadge,
  busyAction,
  expanded,
  onToggleExpand,
  trustPreviewOpen = false,
  onOpenTrustPreview,
  onCancelTrustPreview,
  onOpenMemory,
  onSignedAction,
}: BotCardViewProps) {
  const scopeLabel = b.scope_root
    ? b.project_name || b.scope_root.split("/").pop() || b.scope_root
    : "Global";
  const headerTooltip = [b.id, b.description].filter(Boolean).join(" — ");
  const status = botStatusIndicator(b);

  return (
    <div
      data-testid={`bot-card-${b.id}`}
      className="rounded-lg border border-line-subtle bg-surface overflow-hidden"
    >
      <div className="flex items-center justify-between gap-2 px-2.5 py-1.5">
        <button
          type="button"
          aria-expanded={expanded}
          title={headerTooltip}
          onClick={onToggleExpand}
          className="min-w-0 flex-1 overflow-hidden flex items-center gap-1.5 text-left"
        >
          {expanded ? (
            <ChevronDown className="h-3.5 w-3.5 text-fg-muted shrink-0" />
          ) : (
            <ChevronRight className="h-3.5 w-3.5 text-fg-muted shrink-0" />
          )}
          <span
            aria-hidden="true"
            className={`h-2 w-2 rounded-full shrink-0 ${status.dotClass}`}
          />
          <span className="sr-only">({status.label})</span>
          <span className="text-xs font-medium text-fg truncate">{b.name}</span>
          {showScopeBadge && (
            <span className="rounded border border-line-subtle bg-elevated px-1.5 py-0.5 text-[10px] text-fg-secondary shrink-0">
              {scopeLabel}
            </span>
          )}
          {b.active_runs > 0 && (
            <span className="rounded bg-info-subtle border border-info-line px-1.5 py-0.5 font-mono text-[10px] text-info tabular-nums shrink-0">
              {b.active_runs}/{b.max_concurrency}
            </span>
          )}
          {!expanded && b.validation_error && (
            <span className="rounded bg-danger-subtle border border-danger-line px-1.5 py-0.5 text-[10px] font-medium text-danger shrink-0">
              Error
            </span>
          )}
        </button>

        <div className="flex items-center gap-1 shrink-0">
          <button
            type="button"
            onClick={() => onOpenMemory({ scopeRoot: b.scope_root, botId: b.id })}
            aria-label={`Memory for ${b.name}`}
            title="View/Edit MEMORY.md"
            className="h-6 inline-flex items-center gap-1 rounded border border-line bg-surface-subtle hover:bg-hover px-1.5 text-[10.5px] text-fg-secondary"
          >
            <BookOpen className="h-3 w-3" />
            <span className="hidden sm:inline">Memory</span>
          </button>

          {b.trust_status !== "trusted" ? (
            <button
              type="button"
              disabled={busyAction}
              aria-expanded={trustPreviewOpen}
              onClick={() => (trustPreviewOpen ? onCancelTrustPreview?.() : onOpenTrustPreview?.())}
              className="h-6 inline-flex items-center gap-1 rounded bg-warning-solid hover:opacity-90 px-2 text-[10.5px] font-medium text-accent-fg disabled:opacity-50"
            >
              <ShieldCheck className="h-3 w-3" />
              <span>{b.trust_status === "modified" ? "Re-Trust" : "Trust"}</span>
            </button>
          ) : (
            <button
              type="button"
              disabled={busyAction}
              onClick={() =>
                void onSignedAction("set_bot_enabled", {
                  scope_root: b.scope_root,
                  bot_id: b.id,
                  enabled: !b.enabled,
                })
              }
              className={`h-6 rounded border px-2 text-[10.5px] font-medium transition ${botTrustBadgeClass(
                b.trust_status,
                b.enabled
              )}`}
            >
              {b.enabled ? "Enabled" : "Paused"}
            </button>
          )}
        </div>
      </div>

      {b.trust_status !== "trusted" && trustPreviewOpen && (
        <div
          data-testid={`bot-trust-preview-${b.id}`}
          className="border-t border-warning-line bg-warning-subtle px-2.5 py-2.5 space-y-2"
        >
          <div className="flex items-center gap-1.5 text-[11px] font-semibold text-warning">
            <ShieldCheck className="h-3.5 w-3.5 shrink-0" />
            <span>
              Review permissions &amp; SOUL.md before{" "}
              {b.trust_status === "modified" ? "Re-Trusting" : "Trusting"} {b.name}
            </span>
          </div>

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-1.5 text-[11px]">
            <div className="rounded border border-line-subtle bg-surface px-2 py-1">
              <span className="text-fg-muted">CLI Permission: </span>
              <span className="font-mono font-medium text-fg">
                {b.permissions.cli_permission || "default"}
              </span>
            </div>
            <div className="rounded border border-line-subtle bg-surface px-2 py-1">
              <span className="text-fg-muted">Workspace Mode: </span>
              <span className="font-mono font-medium text-fg">{b.workspace.mode}</span>
            </div>
          </div>

          <div className="rounded border border-line-subtle bg-surface px-2 py-1.5 space-y-1">
            <div className="text-[10px] font-medium uppercase tracking-wider text-fg-muted">
              Gate Commands
            </div>
            {b.gate_commands && b.gate_commands.length > 0 ? (
              <ul className="space-y-0.5">
                {b.gate_commands.map((cmd, idx) => (
                  <li
                    key={`${idx}-${cmd}`}
                    className="font-mono text-[10.5px] text-code-fg bg-code rounded px-1.5 py-0.5 break-all"
                  >
                    {cmd}
                  </li>
                ))}
              </ul>
            ) : (
              <div className="text-[11px] text-fg-muted">None configured</div>
            )}
          </div>

          <div className="space-y-1">
            <div className="flex items-center justify-between gap-2 text-[10px] font-medium uppercase tracking-wider text-fg-muted">
              <span>SOUL.md Preview</span>
              {isSoulPreviewTruncated(b.soul_preview) && (
                <span
                  data-testid={`bot-soul-truncated-${b.id}`}
                  className="normal-case font-normal text-warning"
                >
                  Truncated at 1,500 chars
                </span>
              )}
            </div>
            {b.soul_preview ? (
              <pre className="max-h-44 overflow-auto rounded-lg border border-line-subtle bg-code px-2.5 py-2 font-mono text-[11px] leading-relaxed text-code-fg whitespace-pre-wrap break-words">
                {b.soul_preview}
              </pre>
            ) : (
              <div className="rounded-lg border border-line-subtle bg-surface px-2.5 py-1.5 text-[11px] text-fg-muted">
                No SOUL.md content available.
              </div>
            )}
          </div>

          <div className="flex items-center justify-end gap-2 pt-0.5">
            <button
              type="button"
              disabled={busyAction}
              onClick={() => onCancelTrustPreview?.()}
              className="h-7 rounded-md border border-line bg-surface hover:bg-hover px-2.5 text-[11px] font-medium text-fg-secondary disabled:opacity-50"
            >
              Cancel
            </button>
            <button
              type="button"
              disabled={busyAction}
              onClick={() => {
                onCancelTrustPreview?.();
                void onSignedAction("trust_bot", {
                  scope_root: b.scope_root,
                  bot_id: b.id,
                  config_hash: b.config_hash,
                  enabled: true,
                });
              }}
              className="h-7 inline-flex items-center gap-1 rounded-md bg-warning-solid hover:opacity-90 px-3 text-[11px] font-semibold text-accent-fg disabled:opacity-50"
            >
              <ShieldCheck className="h-3 w-3" />
              <span>{b.trust_status === "modified" ? "Confirm Re-Trust" : "Confirm Trust"}</span>
            </button>
          </div>
        </div>
      )}

      {expanded && (
        <div className="border-t border-line-subtle bg-surface-subtle px-2.5 py-2 space-y-1.5">
          <div className="flex flex-wrap items-baseline gap-1.5 text-[11px]">
            <span className="font-mono text-[10.5px] text-fg-muted">({b.id})</span>
            {b.description && <span className="text-fg-muted">{b.description}</span>}
          </div>

          <div className="flex flex-wrap items-center gap-1.5 text-[10.5px] text-fg-muted">
            <span className="rounded bg-elevated px-1.5 py-0.5 font-mono text-fg-secondary">
              {b.runtime.cli}
              {b.runtime.model ? ` · ${b.runtime.model}` : ""}
              {b.runtime.effort ? ` (${b.runtime.effort})` : ""}
            </span>
            <span className="rounded bg-elevated px-1.5 py-0.5 text-fg-secondary">
              ws: {b.workspace.mode}
            </span>
            <span className="rounded bg-elevated px-1.5 py-0.5 text-fg-secondary">
              runs: {b.active_runs}/{b.max_concurrency}
            </span>
            {b.accepts.length > 0 && (
              <span className="rounded bg-accent-subtle border border-accent-line px-1.5 py-0.5 font-mono text-accent-text">
                in: {b.accepts.join(", ")}
              </span>
            )}
            {b.emits.length > 0 && (
              <span className="rounded bg-info-subtle border border-info-line px-1.5 py-0.5 font-mono text-info">
                out: {b.emits.join(", ")}
              </span>
            )}
            {b.triggers && b.triggers.length > 0 && (
              <span className="inline-flex items-center gap-1 rounded bg-info-subtle border border-info-line px-1.5 py-0.5 font-mono text-info">
                <Clock className="h-2.5 w-2.5" />
                {b.triggers.map((tr) => tr.schedule).join(", ")}
              </span>
            )}
          </div>

          {b.validation_error && (
            <div className="text-[11px] text-danger bg-danger-subtle border border-danger-line rounded px-2 py-1">
              {b.validation_error}
            </div>
          )}
        </div>
      )}
    </div>
  );
}

export function BotCard(props: BotCardProps) {
  const [userExpanded, setUserExpanded] = useState<boolean | null>(null);
  const [trustPreviewOpen, setTrustPreviewOpen] = useState(false);
  const expanded = userExpanded ?? Boolean(props.bot.validation_error);
  return (
    <BotCardView
      {...props}
      expanded={expanded}
      onToggleExpand={() => setUserExpanded(!expanded)}
      trustPreviewOpen={trustPreviewOpen && props.bot.trust_status !== "trusted"}
      onOpenTrustPreview={() => setTrustPreviewOpen(true)}
      onCancelTrustPreview={() => setTrustPreviewOpen(false)}
    />
  );
}

export interface SignedActionItem {
  action: string;
  payload: unknown;
}

export function getTrustableBots(bots: BotSummary[]): BotSummary[] {
  return bots.filter((b) => b.trust_status !== "trusted" && !b.validation_error);
}

export function buildTrustAllActions(bots: BotSummary[]): SignedActionItem[] {
  return getTrustableBots(bots).map((b) => ({
    action: "trust_bot",
    payload: {
      scope_root: b.scope_root,
      bot_id: b.id,
      config_hash: b.config_hash,
      enabled: true,
    },
  }));
}

export function trustAllActionLabel(bots: BotSummary[]): {
  buttonLabel: string;
  confirmLabel: string;
  verbGerund: string;
} {
  const allModified = bots.length > 0 && bots.every((b) => b.trust_status === "modified");
  return allModified
    ? {
        buttonLabel: `Re-Trust All (${bots.length})`,
        confirmLabel: `Confirm Re-Trust All (${bots.length})`,
        verbGerund: "Re-Trusting",
      }
    : {
        buttonLabel: `Trust All (${bots.length})`,
        confirmLabel: `Confirm Trust All (${bots.length})`,
        verbGerund: "Trusting",
      };
}

export interface BulkTrustConfirmPanelProps {
  bots: BotSummary[];
  busyAction: boolean;
  onCancel: () => void;
  onConfirm: () => void;
  testId?: string;
}

export function BulkTrustConfirmPanel({
  bots,
  busyAction,
  onCancel,
  onConfirm,
  testId = "bulk-trust-preview",
}: BulkTrustConfirmPanelProps) {
  if (bots.length === 0) return null;
  const labels = trustAllActionLabel(bots);

  return (
    <div
      data-testid={testId}
      className="rounded-lg border border-warning-line bg-warning-subtle px-3 py-2.5 space-y-2"
    >
      <div className="flex items-center gap-1.5 text-[11px] font-semibold text-warning">
        <ShieldCheck className="h-3.5 w-3.5 shrink-0" />
        <span>
          Review {bots.length} {bots.length === 1 ? "bot" : "bots"} before {labels.verbGerund} all
        </span>
      </div>

      <ul className="space-y-1.5 max-h-56 overflow-auto">
        {bots.map((b) => (
          <li
            key={`${b.scope_root}|${b.id}`}
            className="rounded border border-line-subtle bg-surface px-2.5 py-1.5 text-[11px] space-y-1"
          >
            <div className="flex flex-wrap items-center justify-between gap-1.5">
              <div className="flex items-center gap-1.5 min-w-0">
                <span className="font-semibold text-fg truncate">{b.name}</span>
                <span className="font-mono text-[10px] text-fg-muted">({b.id})</span>
              </div>
              <span className="rounded bg-warning-subtle border border-warning-line px-1.5 py-0.5 text-[10px] font-medium text-warning">
                {b.trust_status}
              </span>
            </div>
            <div className="flex flex-wrap items-center gap-2 text-[10.5px] text-fg-muted">
              <span>
                CLI: <span className="font-mono text-fg">{b.permissions.cli_permission || "default"}</span>
              </span>
              <span>
                WS: <span className="font-mono text-fg">{b.workspace.mode}</span>
              </span>
              {b.gate_commands && b.gate_commands.length > 0 && (
                <span>
                  Gates: <span className="font-mono text-fg">{b.gate_commands.length}</span>
                </span>
              )}
            </div>
          </li>
        ))}
      </ul>

      <div className="flex items-center justify-end gap-2 pt-0.5">
        <button
          type="button"
          disabled={busyAction}
          onClick={onCancel}
          className="h-7 rounded-md border border-line bg-surface hover:bg-hover px-2.5 text-[11px] font-medium text-fg-secondary disabled:opacity-50"
        >
          Cancel
        </button>
        <button
          type="button"
          disabled={busyAction}
          onClick={onConfirm}
          className="h-7 inline-flex items-center gap-1 rounded-md bg-warning-solid hover:opacity-90 px-3 text-[11px] font-semibold text-accent-fg disabled:opacity-50"
        >
          <ShieldCheck className="h-3 w-3" />
          <span>{labels.confirmLabel}</span>
        </button>
      </div>
    </div>
  );
}

export interface GlobalBotsSectionProps {
  bots: BotSummary[];
  hasAnyTasksOrGroups: boolean;
  expandedOverride: boolean | null;
  onToggleExpanded: (next: boolean) => void;
  copiedPrompt: boolean;
  busyAction: boolean;
  onCopyInitPrompt: () => void;
  onOpenMemory: (target: { scopeRoot: string; botId: string }) => void;
  onSignedAction: (action: string, payload: unknown) => void | Promise<void>;
  onSignedBatchAction?: (actions: SignedActionItem[]) => void | Promise<void>;
  bulkTrustOpen?: boolean;
  onBulkTrustOpenChange?: (open: boolean) => void;
}

export function GlobalBotsSection({
  bots,
  hasAnyTasksOrGroups,
  expandedOverride,
  onToggleExpanded,
  copiedPrompt,
  busyAction,
  onCopyInitPrompt,
  onOpenMemory,
  onSignedAction,
  onSignedBatchAction,
  bulkTrustOpen = false,
  onBulkTrustOpenChange,
}: GlobalBotsSectionProps) {
  const health = summarizeBotsHealth(bots);
  const trustableBots = getTrustableBots(bots);
  const trustLabels = trustAllActionLabel(trustableBots);
  const defaultExpanded = health.needsAttention || (bots.length === 0 && !hasAnyTasksOrGroups);
  const expanded = expandedOverride ?? defaultExpanded;

  const containerClass = health.errored > 0
    ? "border-danger-line bg-danger-subtle"
    : health.untrusted > 0
    ? "border-warning-line bg-warning-subtle"
    : "border-line-subtle bg-surface";

  const handleConfirmTrustAll = async () => {
    const actions = buildTrustAllActions(trustableBots);
    onBulkTrustOpenChange?.(false);
    if (actions.length === 0) return;
    if (onSignedBatchAction) {
      await onSignedBatchAction(actions);
      return;
    }
    for (const item of actions) {
      await onSignedAction(item.action, item.payload);
    }
  };

  return (
    <section
      data-testid="global-bots-section"
      className={`rounded-xl border overflow-hidden ${containerClass}`}
    >
      <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-2">
        <button
          type="button"
          aria-expanded={expanded}
          onClick={() => onToggleExpanded(!expanded)}
          className="flex-1 min-w-0 flex items-center gap-2 text-left hover:opacity-80 transition"
        >
          {expanded ? (
            <ChevronDown className="h-3.5 w-3.5 text-fg-muted shrink-0" />
          ) : (
            <ChevronRight className="h-3.5 w-3.5 text-fg-muted shrink-0" />
          )}
          <Bot className="h-3.5 w-3.5 text-accent-text shrink-0" />
          <span className="text-xs font-semibold uppercase tracking-wider text-fg-secondary">
            Workflow Bots
          </span>
          <span className="text-xs text-fg-muted tabular-nums">
            {health.total > 0 ? `(${health.total} · ${health.enabled} enabled)` : "(0)"}
          </span>
        </button>

        <div className="flex flex-wrap items-center gap-1.5 shrink-0">
          {health.running > 0 && (
            <span className="rounded bg-info-subtle border border-info-line px-1.5 py-0.5 text-[10px] font-medium text-info tabular-nums">
              {health.running} running
            </span>
          )}
          {health.untrusted > 0 && (
            <span className="rounded bg-warning-subtle border border-warning-line px-1.5 py-0.5 text-[10px] font-semibold text-warning tabular-nums">
              {health.untrusted} needs trust
            </span>
          )}
          {health.errored > 0 && (
            <span className="rounded bg-danger-subtle border border-danger-line px-1.5 py-0.5 text-[10px] font-semibold text-danger tabular-nums">
              {health.errored} {health.errored === 1 ? "error" : "errors"}
            </span>
          )}
          {trustableBots.length > 0 && (
            <button
              type="button"
              disabled={busyAction}
              aria-expanded={bulkTrustOpen}
              onClick={() => {
                if (!expanded) onToggleExpanded(true);
                onBulkTrustOpenChange?.(!bulkTrustOpen);
              }}
              className="h-6 inline-flex items-center gap-1 rounded bg-warning-solid hover:opacity-90 px-2 text-[10.5px] font-medium text-accent-fg disabled:opacity-50"
            >
              <ShieldCheck className="h-3 w-3" />
              <span>{trustLabels.buttonLabel}</span>
            </button>
          )}
        </div>
      </div>

      {expanded && (
        <div className="border-t border-line-subtle p-2.5 space-y-2">
          {bulkTrustOpen && trustableBots.length > 0 && (
            <BulkTrustConfirmPanel
              bots={trustableBots}
              busyAction={busyAction}
              testId="global-bulk-trust-preview"
              onCancel={() => onBulkTrustOpenChange?.(false)}
              onConfirm={() => void handleConfirmTrustAll()}
            />
          )}
          {bots.length === 0 ? (
            <ColdStartCard
              targetScope=""
              copiedPrompt={copiedPrompt}
              busyAction={busyAction}
              onCopyInitPrompt={onCopyInitPrompt}
              onSignedAction={onSignedAction}
            />
          ) : (
            <div className="grid grid-cols-1 lg:grid-cols-2 gap-1.5 items-start">
              {bots.map((b) => (
                <BotCard
                  key={`${b.scope_root}|${b.id}`}
                  bot={b}
                  showScopeBadge
                  busyAction={busyAction}
                  onOpenMemory={onOpenMemory}
                  onSignedAction={onSignedAction}
                />
              ))}
            </div>
          )}
        </div>
      )}
    </section>
  );
}

export interface BotGroupCardProps {
  group: BotGroupSummary;
  botById: Map<string, BotSummary>;
  busyAction: boolean;
  onDispatchEntry: (defaults: { scopeRoot: string; taskType: string }) => void;
  onOpenMemory: (target: { scopeRoot: string; botId: string }) => void;
  onSignedAction: (action: string, payload: unknown) => void | Promise<void>;
  onSignedBatchAction?: (actions: SignedActionItem[]) => void | Promise<void>;
  bulkTrustOpen?: boolean;
  onBulkTrustOpenChange?: (open: boolean) => void;
}

export function BotGroupCard({
  group: g,
  botById,
  busyAction,
  onDispatchEntry,
  onOpenMemory,
  onSignedAction,
  onSignedBatchAction,
  bulkTrustOpen = false,
  onBulkTrustOpenChange,
}: BotGroupCardProps) {
  const memberBots = g.bot_ids
    .map((bid) => botById.get(`${g.scope_root}|${bid}`))
    .filter((b): b is BotSummary => Boolean(b));
  const trustableBots = getTrustableBots(memberBots);
  const trustLabels = trustAllActionLabel(trustableBots);

  const handleConfirmTrustAll = async () => {
    const actions = buildTrustAllActions(trustableBots);
    onBulkTrustOpenChange?.(false);
    if (actions.length === 0) return;
    if (onSignedBatchAction) {
      await onSignedBatchAction(actions);
      return;
    }
    for (const item of actions) {
      await onSignedAction(item.action, item.payload);
    }
  };

  return (
    <div className="rounded-xl border border-line bg-surface p-3 space-y-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <Layers className="h-3.5 w-3.5 text-accent-text" />
          <span className="text-xs font-semibold text-fg">{g.name}</span>
          {g.has_cycle && (
            <span className="rounded bg-warning-subtle border border-warning-line px-1.5 py-0.5 text-[10px] text-warning">
              cyclic (hop-bounded)
            </span>
          )}
        </div>
        <div className="flex flex-wrap items-center gap-1.5">
          {trustableBots.length > 0 && (
            <button
              type="button"
              disabled={busyAction}
              aria-expanded={bulkTrustOpen}
              onClick={() => onBulkTrustOpenChange?.(!bulkTrustOpen)}
              className="h-6 inline-flex items-center gap-1 rounded-md bg-warning-solid hover:opacity-90 px-2 text-[11px] font-medium text-accent-fg disabled:opacity-50"
            >
              <ShieldCheck className="h-3 w-3" />
              <span>{trustLabels.buttonLabel}</span>
            </button>
          )}
          {g.entry_types.length > 0 && (
            <button
              type="button"
              onClick={() =>
                onDispatchEntry({
                  scopeRoot: g.scope_root,
                  taskType: g.entry_types[0],
                })
              }
              className="h-6 inline-flex items-center gap-1 rounded-md bg-accent hover:bg-accent-hover px-2 text-[11px] font-medium text-accent-fg"
            >
              <Plus className="h-3 w-3" />
              <span>Dispatch {g.entry_types[0]}</span>
            </button>
          )}
        </div>
      </div>

      {bulkTrustOpen && trustableBots.length > 0 && (
        <BulkTrustConfirmPanel
          bots={trustableBots}
          busyAction={busyAction}
          testId={`group-bulk-trust-preview-${g.id}`}
          onCancel={() => onBulkTrustOpenChange?.(false)}
          onConfirm={() => void handleConfirmTrustAll()}
        />
      )}

      {/* Phase 2 Visual I/O Flow Diagram */}
      {g.edges.length > 0 && (
        <div className="rounded-lg border border-line-subtle bg-surface-subtle p-2 overflow-x-auto">
          <div className="text-[10px] uppercase tracking-wider text-fg-muted mb-1">
            I/O Flow Graph (accepts → emits)
          </div>
          <div className="flex flex-wrap items-center gap-1.5 text-[10.5px]">
            {g.edges.map((edge, idx) => (
              <div
                key={`${edge.from_bot_id}-${edge.task_type}-${edge.to_bot_id}-${idx}`}
                className="inline-flex items-center gap-1 rounded-md border border-line-subtle bg-surface px-1.5 py-0.5"
              >
                <span className="font-mono text-fg-secondary">
                  {edge.from_bot_id ? `[${edge.from_bot_id}]` : "Entry"}
                </span>
                <ArrowRight className="h-2.5 w-2.5 text-fg-faint" />
                <span className="rounded bg-accent-subtle px-1 py-0.5 font-mono text-[10px] text-accent-text">
                  {edge.task_type}
                </span>
                {edge.to_bot_id && (
                  <>
                    <ArrowRight className="h-2.5 w-2.5 text-fg-faint" />
                    {edge.to_bot_id === "human" ? (
                      <span className="rounded bg-warning-subtle border border-warning-line px-1 py-0.5 font-mono text-[10px] text-warning">
                        Human
                      </span>
                    ) : (
                      <span className="font-mono text-success">[{edge.to_bot_id}]</span>
                    )}
                  </>
                )}
              </div>
            ))}
          </div>
        </div>
      )}

      {/* Member Bots */}
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-1.5 items-start">
        {g.bot_ids.map((bid) => {
          const b = botById.get(`${g.scope_root}|${bid}`);
          return b ? (
            <BotCard
              key={`${b.scope_root}|${b.id}`}
              bot={b}
              showScopeBadge={false}
              busyAction={busyAction}
              onOpenMemory={onOpenMemory}
              onSignedAction={onSignedAction}
            />
          ) : null;
        })}
      </div>
    </div>
  );
}
