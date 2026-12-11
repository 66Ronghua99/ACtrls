import React from "react";
import type { MachineInfo, SessionSummary } from "@actrls/protocol";
import { filterActionableInbox } from "./sorting.js";

interface Props {
  machines: MachineInfo[];
  sessions: SessionSummary[];
  onSelectSession: (s: SessionSummary) => void;
}

function badgeMeta(s: SessionSummary): { label: string; className: string } {
  if (s.status === "waiting_input") {
    return { label: "Needs Input", className: "bg-amber-500/20 text-amber-300" };
  }
  if (s.status === "running") {
    return { label: "Running", className: "bg-sky-500/20 text-sky-300" };
  }
  if (s.status === "error") {
    return { label: "Error · Unread", className: "bg-rose-500/20 text-rose-300" };
  }
  return { label: "Completed · Unread", className: "bg-emerald-500/20 text-emerald-300" };
}

export function InboxView({ machines, sessions, onSelectSession }: Props) {
  const machineNames = Object.fromEntries(machines.map((m) => [m.machine_id, m.name]));
  const items = filterActionableInbox(sessions);

  if (items.length === 0) {
    return (
      <div className="p-8 text-center text-sm text-slate-500">
        All quiet — no newly completed, waiting, or running sessions right now.
      </div>
    );
  }

  return (
    <div className="p-3 md:p-5 space-y-2.5 max-w-3xl mx-auto">
      {items.map((s) => {
        const badge = badgeMeta(s);
        return (
          <button
            key={`${s.machine_id}:${s.agent_type}:${s.session_id}`}
            type="button"
            onClick={() => onSelectSession(s)}
            className="w-full text-left rounded-xl border border-slate-800 bg-slate-900/80 hover:border-sky-600/60 p-3.5 transition space-y-1.5"
          >
            <div className="flex items-center justify-between gap-2 text-[11px]">
              <span className="font-mono text-sky-400 truncate">
                {machineNames[s.machine_id] || s.machine_id} · {s.agent_type} · {s.project_name}
              </span>
              <span className={`shrink-0 rounded-full px-2 py-0.5 font-medium ${badge.className}`}>
                {badge.label}
              </span>
            </div>
            <div className="text-sm font-medium text-white truncate">{s.title || s.session_id}</div>
            {s.preview && <p className="text-xs text-slate-400 line-clamp-2">{s.preview}</p>}
          </button>
        );
      })}
    </div>
  );
}
