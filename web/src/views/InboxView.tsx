import React, { useState } from "react";
import { Inbox as InboxIcon, Pin, X } from "lucide-react";
import type { MachineInfo, SessionSummary } from "@actrls/protocol";
import {
  filterActionableInbox,
  formatRelativeTime,
  recencyTimestamp,
  sessionCompositeKey,
} from "./sorting.js";
import { AgentBadge, StatusIndicator } from "../components/AgentBadge.js";

interface Props {
  machines: MachineInfo[];
  sessions: SessionSummary[];
  activeSessionKey: string | null;
  onSelectSession: (s: SessionSummary) => void;
  onTogglePin: (s: SessionSummary) => void;
  onDismissError?: (s: SessionSummary) => Promise<string | null> | void;
}

export function InboxView({
  machines,
  sessions,
  activeSessionKey,
  onSelectSession,
  onTogglePin,
  onDismissError,
}: Props) {
  const [dismissingKeys, setDismissingKeys] = useState<Record<string, boolean>>({});
  const machineNames = Object.fromEntries(machines.map((m) => [m.machine_id, m.name]));
  const items = filterActionableInbox(sessions);

  const handleDismiss = async (s: SessionSummary) => {
    if (!onDismissError) return;
    const key = sessionCompositeKey(s);
    if (dismissingKeys[key]) return;
    setDismissingKeys((prev) => ({ ...prev, [key]: true }));
    try {
      await onDismissError(s);
    } finally {
      setDismissingKeys((prev) => {
        if (!prev[key]) return prev;
        const next = { ...prev };
        delete next[key];
        return next;
      });
    }
  };

  return (
    <div className="px-3 py-4 md:px-6 md:py-5 max-w-3xl mx-auto space-y-3">
      <div className="flex items-center justify-between px-1">
        <div className="flex items-center gap-2">
          <h1 className="text-sm font-semibold tracking-tight text-zinc-100">Inbox</h1>
          {items.length > 0 && (
            <span className="tabular-nums text-xs text-zinc-500">{items.length}</span>
          )}
        </div>
        <span className="text-[11px] text-zinc-500">Human sessions needing attention</span>
      </div>

      {items.length === 0 ? (
        <div className="rounded-xl border border-white/[0.06] bg-[#111318] px-6 py-12 text-center space-y-2">
          <div className="mx-auto flex h-9 w-9 items-center justify-center rounded-full border border-white/[0.07] bg-white/[0.03] text-zinc-500">
            <InboxIcon className="h-4 w-4" />
          </div>
          <p className="text-sm font-medium text-zinc-300">All caught up</p>
          <p className="text-xs text-zinc-500">
            No unread replies, errors, input prompts, or active human sessions right now.
          </p>
        </div>
      ) : (
        <div className="rounded-xl border border-white/[0.06] bg-[#111318] divide-y divide-white/[0.05] overflow-hidden">
          {items.map((s) => {
            const key = sessionCompositeKey(s);
            const selected = activeSessionKey === key;
            const rel = formatRelativeTime(recencyTimestamp(s));
            return (
              <div
                key={key}
                className={`group relative flex items-stretch transition ${
                  selected ? "bg-[#171A21]" : "hover:bg-[#171A21]/80"
                }`}
              >
                {selected && (
                  <span className="absolute left-0 top-2 bottom-2 w-0.5 rounded-r bg-zinc-200" />
                )}
                <button
                  type="button"
                  onClick={() => onSelectSession(s)}
                  className="flex-1 min-w-0 text-left px-3.5 py-3 space-y-1.5"
                >
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-1.5 min-w-0 text-[11px] text-zinc-400">
                      <AgentBadge agent={s.agent_type} compact />
                      <span className="truncate font-medium text-zinc-300">
                        {s.project_name || s.project_id}
                      </span>
                      <span className="text-zinc-600">·</span>
                      <span className="truncate text-zinc-500">
                        {machineNames[s.machine_id] || s.machine_id}
                      </span>
                    </div>
                    <div className="flex items-center gap-2 shrink-0">
                      <StatusIndicator session={s} />
                      {rel && <span className="text-[11px] tabular-nums text-zinc-500">{rel}</span>}
                    </div>
                  </div>
                  <div className="text-[13.5px] font-medium tracking-tight text-zinc-100 truncate">
                    {s.title || s.session_id}
                  </div>
                  {s.status === "error" && s.last_error ? (
                    <p
                      title={s.last_error}
                      className="text-xs text-rose-300/90 line-clamp-2 leading-relaxed font-mono"
                    >
                      {s.last_error}
                    </p>
                  ) : (
                    s.preview && (
                      <p className="text-xs text-zinc-400 line-clamp-2 leading-relaxed">
                        {s.preview}
                      </p>
                    )
                  )}
                </button>
                <div className="flex items-start gap-1 pt-2.5 pr-2 shrink-0">
                  {s.status === "error" && onDismissError && (
                    <button
                      type="button"
                      disabled={Boolean(dismissingKeys[key])}
                      onClick={() => void handleDismiss(s)}
                      title="Dismiss error"
                      aria-label="Dismiss error"
                      data-testid="inbox-dismiss-error-button"
                      className="inline-flex items-center gap-1 rounded-lg border border-rose-500/25 bg-rose-950/30 hover:bg-rose-950/60 hover:border-rose-400/40 disabled:opacity-50 px-2 py-1.5 text-[11px] font-medium text-rose-200 transition mt-0.5"
                    >
                      <X className="h-3 w-3 shrink-0" />
                      <span>Dismiss</span>
                    </button>
                  )}
                  <button
                    type="button"
                    onClick={() => onTogglePin(s)}
                    title={s.pinned ? "Unpin session" : "Pin session"}
                    aria-label={s.pinned ? "Unpin session" : "Pin session"}
                    className={`rounded-lg p-2.5 transition ${
                      s.pinned
                        ? "text-zinc-100 bg-white/[0.08]"
                        : "text-zinc-400 hover:text-zinc-100 hover:bg-white/[0.06]"
                    }`}
                  >
                    <Pin className={`h-3.5 w-3.5 ${s.pinned ? "fill-current" : ""}`} />
                  </button>
                </div>
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}
