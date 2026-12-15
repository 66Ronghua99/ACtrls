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
import type { BotGroupSummary, BotSummary } from "@actrls/protocol";
import { STARTER_PACKS, summarizeBotsHealth } from "./tasksUtils.js";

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
    <div className="rounded-2xl border border-white/[0.08] bg-[#12151E] p-4 space-y-3">
      <div className="flex items-start justify-between gap-3">
        <div>
          <div className="flex items-center gap-2 text-sm font-semibold text-zinc-100">
            <Sparkles className="h-4 w-4 text-indigo-400" />
            <span>Initialize Bots ({targetScope ? targetScope.split("/").pop() : "Global"})</span>
          </div>
          <p className="text-xs text-zinc-400 mt-1">
            No bots configured in this scope yet. Pick a Starter Pack (defaults to{" "}
            <code className="font-mono text-zinc-200">agy · gemini-4-neon · high</code>) or let any
            coding session generate custom bots via{" "}
            <code className="font-mono text-zinc-200">actrl-bot-init</code>.
          </p>
        </div>
        <button
          type="button"
          onClick={onCopyInitPrompt}
          className="h-7 shrink-0 rounded-lg border border-indigo-400/30 bg-indigo-500/15 hover:bg-indigo-500/25 px-2.5 text-[11px] font-medium text-indigo-200"
        >
          {copiedPrompt ? "Copied Skill Prompt!" : "Copy actrl-bot-init Prompt"}
        </button>
      </div>

      <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
        {STARTER_PACKS.map((p) => (
          <div
            key={p.id}
            className="rounded-xl border border-white/[0.07] bg-[#0B0D12] p-3 flex flex-col justify-between gap-2"
          >
            <div>
              <div className="text-xs font-semibold text-zinc-100">{p.title}</div>
              <p className="text-[11px] text-zinc-400 mt-0.5">{p.desc}</p>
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
              className="h-7 w-full rounded-lg border border-white/[0.1] bg-white/[0.05] hover:bg-indigo-600 hover:border-indigo-500 text-xs font-medium text-zinc-100 transition disabled:opacity-50"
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
}

function botStatusIndicator(bot: BotSummary): { dotClass: string; label: string } {
  if (bot.validation_error) return { dotClass: "bg-rose-400", label: "error" };
  if (bot.trust_status !== "trusted") return { dotClass: "bg-amber-400", label: bot.trust_status };
  if (bot.active_runs > 0) return { dotClass: "bg-sky-400 animate-pulse", label: "running" };
  if (bot.enabled) return { dotClass: "bg-emerald-400", label: "enabled" };
  return { dotClass: "bg-zinc-500", label: "paused" };
}

export function BotCardView({
  bot: b,
  showScopeBadge,
  busyAction,
  expanded,
  onToggleExpand,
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
      className="rounded-lg border border-white/[0.07] bg-[#13161F] overflow-hidden"
    >
      <div className="flex items-center justify-between gap-2 px-2.5 py-1.5">
        <button
          type="button"
          aria-expanded={expanded}
          title={headerTooltip}
          onClick={onToggleExpand}
          className="min-w-0 flex-1 flex items-center gap-1.5 text-left"
        >
          {expanded ? (
            <ChevronDown className="h-3.5 w-3.5 text-zinc-500 shrink-0" />
          ) : (
            <ChevronRight className="h-3.5 w-3.5 text-zinc-500 shrink-0" />
          )}
          <span
            aria-hidden="true"
            className={`h-2 w-2 rounded-full shrink-0 ${status.dotClass}`}
          />
          <span className="sr-only">({status.label})</span>
          <span className="text-xs font-medium text-zinc-100 truncate">{b.name}</span>
          {showScopeBadge && (
            <span className="rounded bg-white/[0.06] px-1.5 py-0.5 text-[10px] text-zinc-400 shrink-0">
              {scopeLabel}
            </span>
          )}
          {b.active_runs > 0 && (
            <span className="rounded bg-sky-500/15 border border-sky-500/25 px-1.5 py-0.5 font-mono text-[10px] text-sky-300 tabular-nums shrink-0">
              {b.active_runs}/{b.max_concurrency}
            </span>
          )}
          {!expanded && b.validation_error && (
            <span className="rounded bg-rose-500/20 border border-rose-500/30 px-1.5 py-0.5 text-[10px] font-medium text-rose-300 shrink-0">
              Error
            </span>
          )}
        </button>

        <div className="flex items-center gap-1 shrink-0">
          <button
            type="button"
            onClick={() => onOpenMemory({ scopeRoot: b.scope_root, botId: b.id })}
            title="View/Edit MEMORY.md"
            className="h-6 inline-flex items-center gap-1 rounded border border-white/[0.08] bg-white/[0.03] hover:bg-white/[0.08] px-1.5 text-[10.5px] text-zinc-300"
          >
            <BookOpen className="h-3 w-3" />
            <span>Memory</span>
          </button>

          {b.trust_status !== "trusted" ? (
            <button
              type="button"
              disabled={busyAction}
              onClick={() =>
                void onSignedAction("trust_bot", {
                  scope_root: b.scope_root,
                  bot_id: b.id,
                  config_hash: b.config_hash,
                  enabled: true,
                })
              }
              className="h-6 inline-flex items-center gap-1 rounded bg-amber-600 hover:bg-amber-500 px-2 text-[10.5px] font-medium text-white disabled:opacity-50"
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
              className={`h-6 rounded border px-2 text-[10.5px] font-medium transition ${
                b.enabled
                  ? "border-emerald-500/30 bg-emerald-500/15 text-emerald-300 hover:bg-emerald-500/25"
                  : "border-white/[0.1] bg-white/[0.04] text-zinc-400 hover:text-zinc-200"
              }`}
            >
              {b.enabled ? "Enabled" : "Paused"}
            </button>
          )}
        </div>
      </div>

      {expanded && (
        <div className="border-t border-white/[0.06] bg-[#0F121A]/60 px-2.5 py-2 space-y-1.5">
          <div className="flex flex-wrap items-baseline gap-1.5 text-[11px]">
            <span className="font-mono text-[10.5px] text-zinc-500">({b.id})</span>
            {b.description && <span className="text-zinc-400">{b.description}</span>}
          </div>

          <div className="flex flex-wrap items-center gap-1.5 text-[10.5px] text-zinc-400">
            <span className="rounded bg-white/[0.04] px-1.5 py-0.5 font-mono text-zinc-300">
              {b.runtime.cli}
              {b.runtime.model ? ` · ${b.runtime.model}` : ""}
              {b.runtime.effort ? ` (${b.runtime.effort})` : ""}
            </span>
            <span className="rounded bg-white/[0.04] px-1.5 py-0.5">ws: {b.workspace.mode}</span>
            <span className="rounded bg-white/[0.04] px-1.5 py-0.5">
              runs: {b.active_runs}/{b.max_concurrency}
            </span>
            {b.accepts.length > 0 && (
              <span className="rounded bg-indigo-500/10 border border-indigo-500/20 px-1.5 py-0.5 font-mono text-indigo-300">
                in: {b.accepts.join(", ")}
              </span>
            )}
            {b.emits.length > 0 && (
              <span className="rounded bg-violet-500/10 border border-violet-500/20 px-1.5 py-0.5 font-mono text-violet-300">
                out: {b.emits.join(", ")}
              </span>
            )}
            {b.triggers && b.triggers.length > 0 && (
              <span className="inline-flex items-center gap-1 rounded bg-sky-500/10 border border-sky-500/20 px-1.5 py-0.5 font-mono text-sky-300">
                <Clock className="h-2.5 w-2.5" />
                {b.triggers.map((tr) => tr.schedule).join(", ")}
              </span>
            )}
          </div>

          {b.validation_error && (
            <div className="text-[11px] text-rose-300 bg-rose-950/30 border border-rose-500/20 rounded px-2 py-1">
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
  const expanded = userExpanded ?? Boolean(props.bot.validation_error);
  return (
    <BotCardView
      {...props}
      expanded={expanded}
      onToggleExpand={() => setUserExpanded(!expanded)}
    />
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
}: GlobalBotsSectionProps) {
  const health = summarizeBotsHealth(bots);
  const defaultExpanded = health.needsAttention || (bots.length === 0 && !hasAnyTasksOrGroups);
  const expanded = expandedOverride ?? defaultExpanded;

  const containerClass = health.errored > 0
    ? "border-rose-500/30 bg-rose-950/10"
    : health.untrusted > 0
    ? "border-amber-500/30 bg-amber-950/10"
    : "border-white/[0.07] bg-[#10131C]/80";

  return (
    <section
      data-testid="global-bots-section"
      className={`rounded-xl border overflow-hidden ${containerClass}`}
    >
      <button
        type="button"
        aria-expanded={expanded}
        onClick={() => onToggleExpanded(!expanded)}
        className="w-full flex flex-wrap items-center justify-between gap-2 px-3 py-2 text-left hover:bg-white/[0.03] transition"
      >
        <span className="flex items-center gap-2 min-w-0">
          {expanded ? (
            <ChevronDown className="h-3.5 w-3.5 text-zinc-400 shrink-0" />
          ) : (
            <ChevronRight className="h-3.5 w-3.5 text-zinc-400 shrink-0" />
          )}
          <Bot className="h-3.5 w-3.5 text-indigo-400 shrink-0" />
          <span className="text-xs font-semibold uppercase tracking-wider text-zinc-300">
            Bots
          </span>
          <span className="text-xs text-zinc-400 tabular-nums">
            {health.total > 0 ? `(${health.total} · ${health.enabled} enabled)` : "(0)"}
          </span>
        </span>

        <span className="flex flex-wrap items-center gap-1.5 shrink-0">
          {health.running > 0 && (
            <span className="rounded bg-sky-500/15 border border-sky-500/25 px-1.5 py-0.5 text-[10px] font-medium text-sky-300 tabular-nums">
              {health.running} running
            </span>
          )}
          {health.untrusted > 0 && (
            <span className="rounded bg-amber-500/20 border border-amber-500/35 px-1.5 py-0.5 text-[10px] font-semibold text-amber-300 tabular-nums">
              {health.untrusted} needs trust
            </span>
          )}
          {health.errored > 0 && (
            <span className="rounded bg-rose-500/20 border border-rose-500/35 px-1.5 py-0.5 text-[10px] font-semibold text-rose-300 tabular-nums">
              {health.errored} {health.errored === 1 ? "error" : "errors"}
            </span>
          )}
        </span>
      </button>

      {expanded && (
        <div className="border-t border-white/[0.06] p-2.5">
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
}

export function BotGroupCard({
  group: g,
  botById,
  busyAction,
  onDispatchEntry,
  onOpenMemory,
  onSignedAction,
}: BotGroupCardProps) {
  return (
    <div className="rounded-xl border border-white/[0.08] bg-[#10131C] p-3 space-y-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <Layers className="h-3.5 w-3.5 text-indigo-400" />
          <span className="text-xs font-semibold text-zinc-100">{g.name}</span>
          {g.has_cycle && (
            <span className="rounded bg-amber-500/15 border border-amber-500/25 px-1.5 py-0.5 text-[10px] text-amber-300">
              cyclic (hop-bounded)
            </span>
          )}
        </div>
        {g.entry_types.length > 0 && (
          <button
            type="button"
            onClick={() =>
              onDispatchEntry({
                scopeRoot: g.scope_root,
                taskType: g.entry_types[0],
              })
            }
            className="h-6 inline-flex items-center gap-1 rounded-md bg-indigo-600 hover:bg-indigo-500 px-2 text-[11px] font-medium text-white"
          >
            <Plus className="h-3 w-3" />
            <span>Dispatch {g.entry_types[0]}</span>
          </button>
        )}
      </div>

      {/* Phase 2 Visual I/O Flow Diagram */}
      {g.edges.length > 0 && (
        <div className="rounded-lg border border-white/[0.06] bg-[#0A0C10] p-2 overflow-x-auto">
          <div className="text-[10px] uppercase tracking-wider text-zinc-500 mb-1">
            I/O Flow Graph (accepts → emits)
          </div>
          <div className="flex flex-wrap items-center gap-1.5 text-[10.5px]">
            {g.edges.map((edge, idx) => (
              <div
                key={`${edge.from_bot_id}-${edge.task_type}-${edge.to_bot_id}-${idx}`}
                className="inline-flex items-center gap-1 rounded-md border border-white/[0.07] bg-[#13161F] px-1.5 py-0.5"
              >
                <span className="font-mono text-zinc-300">
                  {edge.from_bot_id ? `[${edge.from_bot_id}]` : "Entry"}
                </span>
                <ArrowRight className="h-2.5 w-2.5 text-zinc-500" />
                <span className="rounded bg-indigo-500/15 px-1 py-0.5 font-mono text-[10px] text-indigo-300">
                  {edge.task_type}
                </span>
                {edge.to_bot_id && (
                  <>
                    <ArrowRight className="h-2.5 w-2.5 text-zinc-500" />
                    {edge.to_bot_id === "human" ? (
                      <span className="rounded bg-amber-500/15 border border-amber-500/30 px-1 py-0.5 font-mono text-[10px] text-amber-300">
                        Human
                      </span>
                    ) : (
                      <span className="font-mono text-emerald-300">[{edge.to_bot_id}]</span>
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
