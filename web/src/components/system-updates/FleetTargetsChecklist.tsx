import React from "react";
import { AlertTriangle } from "lucide-react";
import type { UpdateNodeStatus } from "@actrls/protocol";
import {
  isNodeSelectable,
  shortCommit,
  type FleetSelection,
} from "../../utils/systemUpdates.js";

export interface FleetTargetsChecklistProps {
  manifestVersion: string;
  hub: UpdateNodeStatus;
  machines: UpdateNodeStatus[];
  selection: FleetSelection;
  activeSessionCount: number;
  rolloutRunning: boolean;
  continueOnAgentError: boolean;
  onToggleHub: () => void;
  onToggleMachine: (machineId: string) => void;
  onContinueOnAgentErrorChange: (checked: boolean) => void;
}

function targetRowClass(selectable: boolean, checked: boolean): string {
  return `flex items-start justify-between gap-3 px-3.5 py-3 transition ${
    selectable
      ? checked
        ? "bg-indigo-500/[0.06] cursor-pointer"
        : "hover:bg-white/[0.02] cursor-pointer"
      : "opacity-65 cursor-not-allowed"
  }`;
}

function NodeEligibilityBadge({
  selectable,
  updateAvailable,
  ineligibleReason,
}: {
  selectable: boolean;
  updateAvailable: boolean;
  ineligibleReason: string;
}) {
  return (
    <div className="shrink-0 text-right">
      {!selectable ? (
        <span className="inline-block rounded-md border border-white/[0.1] bg-white/[0.04] px-2 py-0.5 text-[10.5px] text-zinc-400">
          {ineligibleReason}
        </span>
      ) : updateAvailable ? (
        <span className="inline-block rounded-md border border-amber-500/35 bg-amber-500/15 px-2 py-0.5 text-[10.5px] font-medium text-amber-300">
          Update available
        </span>
      ) : (
        <span className="inline-block rounded-md border border-emerald-500/30 bg-emerald-500/15 px-2 py-0.5 text-[10.5px] font-medium text-emerald-300">
          Up to date
        </span>
      )}
    </div>
  );
}

export function FleetTargetsChecklist({
  manifestVersion,
  hub,
  machines,
  selection,
  activeSessionCount,
  rolloutRunning,
  continueOnAgentError,
  onToggleHub,
  onToggleMachine,
  onContinueOnAgentErrorChange,
}: FleetTargetsChecklistProps) {
  const hubSelectable = isNodeSelectable(hub);
  const hubChecked = hubSelectable && selection.selectHub;
  const hubReason = !hubSelectable
    ? hub.ineligible_reason || "No matching Hub artifact"
    : "";

  return (
    <div className="space-y-2.5">
      <div className="flex items-center justify-between gap-2">
        <div className="text-xs font-semibold text-zinc-100">
          Fleet Targets (Agents First → Hub Last)
        </div>
        <span className="text-[11px] text-zinc-500">
          Target: <code className="font-mono text-zinc-300">{manifestVersion}</code>
        </span>
      </div>

      {activeSessionCount > 0 && (
        <div
          data-testid="active-sessions-warning"
          className="rounded-xl border border-amber-500/30 bg-amber-950/25 px-3.5 py-2.5 text-xs text-amber-200 flex items-start gap-2"
        >
          <AlertTriangle className="h-4 w-4 text-amber-400 shrink-0 mt-0.5" />
          <span>
            {activeSessionCount} active session{activeSessionCount === 1 ? "" : "s"} currently
            running or waiting for input. Updating will briefly restart selected nodes.
          </span>
        </div>
      )}

      <div className="rounded-xl border border-white/[0.07] bg-[#0D0F14] divide-y divide-white/[0.05]">
        {/* Hub Row */}
        <label className={targetRowClass(hubSelectable, hubChecked)}>
          <div className="flex items-start gap-2.5 min-w-0">
            <input
              type="checkbox"
              checked={hubChecked}
              disabled={!hubSelectable || rolloutRunning}
              onChange={onToggleHub}
              aria-label="Select Hub for update"
              className="mt-0.5 h-3.5 w-3.5 rounded border-white/20 bg-zinc-900 accent-indigo-500 shrink-0"
            />
            <div className="min-w-0">
              <div className="flex flex-wrap items-center gap-1.5">
                <span className="h-2 w-2 rounded-full bg-emerald-400 shrink-0" />
                <span className="text-xs font-semibold text-zinc-100">
                  {hub.name || "Hub"}
                </span>
                <span className="rounded bg-indigo-500/20 border border-indigo-500/30 px-1.5 py-0.5 text-[10px] font-medium text-indigo-300">
                  hub
                </span>
                {hub.os && hub.arch && (
                  <span className="text-[10.5px] font-mono text-zinc-500">
                    {hub.os}/{hub.arch}
                  </span>
                )}
              </div>
              <div className="text-[11px] font-mono text-zinc-400 mt-0.5">
                {hub.version || "dev-local"}
                {hub.channel ? ` · ${hub.channel}` : ""}
                {hub.commit ? ` · ${shortCommit(hub.commit)}` : ""}
              </div>
            </div>
          </div>

          <NodeEligibilityBadge
            selectable={hubSelectable}
            updateAvailable={hub.update_available}
            ineligibleReason={hubReason}
          />
        </label>

        {/* Machine Rows */}
        {machines.map((m) => {
          const selectable = isNodeSelectable(m) && Boolean(m.machine_id);
          const checked =
            selectable &&
            Boolean(m.machine_id && selection.selectedMachineIds.includes(m.machine_id));
          const reason = !selectable
            ? m.ineligible_reason || "No matching agent artifact"
            : "";
          return (
            <label key={m.machine_id || m.name} className={targetRowClass(selectable, checked)}>
              <div className="flex items-start gap-2.5 min-w-0">
                <input
                  type="checkbox"
                  checked={checked}
                  disabled={!selectable || rolloutRunning}
                  onChange={() => m.machine_id && onToggleMachine(m.machine_id)}
                  aria-label={`Select ${m.name} for update`}
                  className="mt-0.5 h-3.5 w-3.5 rounded border-white/20 bg-zinc-900 accent-indigo-500 shrink-0"
                />
                <div className="min-w-0">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span
                      className={`h-2 w-2 rounded-full shrink-0 ${
                        m.online ? "bg-emerald-400" : "bg-zinc-600"
                      }`}
                    />
                    <span className="text-xs font-semibold text-zinc-100">{m.name}</span>
                    {!m.online && (
                      <span className="rounded bg-white/[0.06] px-1.5 py-0.5 text-[10px] text-zinc-400">
                        offline
                      </span>
                    )}
                    {m.online && m.mode && (
                      <span
                        className={`rounded px-1.5 py-0.5 text-[10px] font-medium ${
                          m.mode === "readonly"
                            ? "bg-amber-500/15 text-amber-300"
                            : "bg-white/[0.07] text-zinc-300"
                        }`}
                      >
                        {m.mode}
                      </span>
                    )}
                    {m.os && (
                      <span className="text-[10.5px] font-mono text-zinc-500">
                        {m.os}
                        {m.arch ? `/${m.arch}` : ""}
                      </span>
                    )}
                  </div>
                  <div className="text-[11px] font-mono text-zinc-400 mt-0.5">
                    {m.online ? (
                      <>
                        {m.version || "unknown"}
                        {m.channel ? ` · ${m.channel}` : ""}
                        {m.commit ? ` · ${shortCommit(m.commit)}` : ""}
                      </>
                    ) : (
                      "Offline — reconnect agent to inspect version"
                    )}
                  </div>
                </div>
              </div>

              <NodeEligibilityBadge
                selectable={selectable}
                updateAvailable={m.update_available}
                ineligibleReason={reason}
              />
            </label>
          );
        })}
      </div>

      {/* Continue on agent error toggle */}
      <label className="flex items-center gap-2.5 rounded-xl border border-white/[0.07] bg-[#0D0F14] px-3.5 py-2.5 cursor-pointer">
        <input
          type="checkbox"
          checked={continueOnAgentError}
          disabled={rolloutRunning}
          onChange={(e) => onContinueOnAgentErrorChange(e.target.checked)}
          className="h-3.5 w-3.5 rounded border-white/20 bg-zinc-900 accent-indigo-500 shrink-0"
        />
        <span className="text-xs text-zinc-300">
          Continue updating remaining nodes &amp; Hub if an agent fails
        </span>
      </label>
    </div>
  );
}
