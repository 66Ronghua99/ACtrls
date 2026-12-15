import React from "react";
import {
  ArrowRight,
  BookOpen,
  Bot,
  Clock,
  Layers,
  Plus,
  ShieldCheck,
  Sparkles,
} from "lucide-react";
import type { BotGroupSummary, BotSummary } from "@actrls/protocol";
import { STARTER_PACKS } from "./tasksUtils.js";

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

export function BotCard({
  bot: b,
  showScopeBadge,
  busyAction,
  onOpenMemory,
  onSignedAction,
}: BotCardProps) {
  return (
    <div className="rounded-xl border border-white/[0.07] bg-[#13161F] p-3 flex flex-col gap-2">
      <div className="flex items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-1.5">
            <Bot className="h-3.5 w-3.5 text-indigo-400 shrink-0" />
            <span className="text-xs font-semibold text-zinc-100">{b.name}</span>
            <span className="font-mono text-[10.5px] text-zinc-500">({b.id})</span>
            {showScopeBadge && (
              <span className="rounded bg-white/[0.06] px-1.5 py-0.5 text-[10px] text-zinc-300">
                {b.scope_root ? b.project_name : "Global"}
              </span>
            )}
          </div>
          {b.description && <p className="text-[11px] text-zinc-400 mt-0.5">{b.description}</p>}
        </div>

        <div className="flex items-center gap-1.5 shrink-0">
          <button
            type="button"
            onClick={() => onOpenMemory({ scopeRoot: b.scope_root, botId: b.id })}
            title="View/Edit MEMORY.md"
            className="h-6 inline-flex items-center gap-1 rounded border border-white/[0.08] bg-white/[0.03] hover:bg-white/[0.08] px-2 text-[10.5px] text-zinc-300"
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
    <div className="rounded-2xl border border-white/[0.08] bg-[#10131C] p-3.5 space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <Layers className="h-4 w-4 text-indigo-400" />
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
            className="h-6 inline-flex items-center gap-1 rounded-md bg-indigo-600 hover:bg-indigo-500 px-2.5 text-[11px] font-medium text-white"
          >
            <Plus className="h-3 w-3" />
            <span>Dispatch {g.entry_types[0]}</span>
          </button>
        )}
      </div>

      {/* Phase 2 Visual I/O Flow Diagram */}
      {g.edges.length > 0 && (
        <div className="rounded-xl border border-white/[0.06] bg-[#0A0C10] p-2.5 overflow-x-auto">
          <div className="text-[10px] uppercase tracking-wider text-zinc-500 mb-1.5">
            I/O Flow Graph (accepts → emits)
          </div>
          <div className="flex flex-wrap items-center gap-2 text-[11px]">
            {g.edges.map((edge, idx) => (
              <div
                key={`${edge.from_bot_id}-${edge.task_type}-${edge.to_bot_id}-${idx}`}
                className="inline-flex items-center gap-1.5 rounded-lg border border-white/[0.07] bg-[#13161F] px-2 py-1"
              >
                <span className="font-mono text-zinc-300">
                  {edge.from_bot_id ? `[${edge.from_bot_id}]` : "Entry"}
                </span>
                <ArrowRight className="h-3 w-3 text-zinc-500" />
                <span className="rounded bg-indigo-500/15 px-1.5 py-0.5 font-mono text-[10.5px] text-indigo-300">
                  {edge.task_type}
                </span>
                {edge.to_bot_id && (
                  <>
                    <ArrowRight className="h-3 w-3 text-zinc-500" />
                    {edge.to_bot_id === "human" ? (
                      <span className="rounded bg-amber-500/15 border border-amber-500/30 px-1.5 py-0.5 font-mono text-[10.5px] text-amber-300">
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
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-2">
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
