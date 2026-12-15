import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  AlertTriangle,
  CheckCircle2,
  Download,
  FolderSymlink,
  RefreshCw,
  Server,
  Shield,
  ShieldOff,
  Sparkles,
  Terminal,
  Trash2,
} from "lucide-react";
import type {
  ACtrlsClient,
  AgentSkillsTargetStatus,
  MachineInfo,
  MachineSkillsStatusResponse,
  NetworkAccelConfigView,
  VaultKeyManager,
} from "@actrls/protocol";
import { NetworkAccelCard } from "./NetworkAccelCard.js";

export interface MachineSkillsSectionProps {
  client: ACtrlsClient;
  vault: VaultKeyManager;
  machine: MachineInfo | null;
  onToggleMode: (machineId: string, nextMode: "control" | "readonly") => void;
  onRequestUnlock: () => void;
  onStatusUpdated?: (machineId: string, status: MachineSkillsStatusResponse) => void;
  initialStatus?: MachineSkillsStatusResponse | null;
  initialNetworkConfig?: NetworkAccelConfigView | null;
}

function statusPillClass(status: string): string {
  switch (status) {
    case "installed":
      return "border-emerald-500/30 bg-emerald-500/15 text-emerald-300";
    case "outdated":
    case "partial":
      return "border-amber-500/30 bg-amber-500/15 text-amber-300";
    case "conflict":
      return "border-rose-500/30 bg-rose-500/15 text-rose-300";
    default:
      return "border-white/[0.1] bg-white/[0.04] text-zinc-400";
  }
}

function statusLabel(status: string): string {
  switch (status) {
    case "installed":
      return "Up to date";
    case "outdated":
      return "Update available";
    case "partial":
      return "Partial";
    case "conflict":
      return "Conflict";
    case "missing":
    case "not_installed":
      return "Not installed";
    default:
      return status;
  }
}

export function defaultSelectedAgents(targets: AgentSkillsTargetStatus[]): string[] {
  const chosen = targets
    .filter(
      (t) =>
        t.enabled ||
        t.status === "installed" ||
        t.status === "outdated" ||
        t.status === "partial"
    )
    .map((t) => t.agent);
  if (chosen.length > 0) return chosen;
  return targets.map((t) => t.agent);
}

export function MachineSkillsSection({
  client,
  vault,
  machine,
  onToggleMode,
  onRequestUnlock,
  onStatusUpdated,
  initialStatus = null,
  initialNetworkConfig = null,
}: MachineSkillsSectionProps) {
  const [status, setStatus] = useState<MachineSkillsStatusResponse | null>(initialStatus);
  const [selectedAgents, setSelectedAgents] = useState<string[]>(() =>
    initialStatus ? defaultSelectedAgents(initialStatus.targets) : []
  );
  const [initializedSelection, setInitializedSelection] = useState(Boolean(initialStatus));
  const initializedSelectionRef = useRef(Boolean(initialStatus));
  const [loading, setLoading] = useState(false);
  const [busy, setBusy] = useState<"sync" | "uninstall" | null>(null);
  const [err, setErr] = useState("");
  const [notice, setNotice] = useState("");
  const reqSeqRef = useRef(0);
  const onStatusUpdatedRef = useRef(onStatusUpdated);
  onStatusUpdatedRef.current = onStatusUpdated;
  const initialStatusRef = useRef(initialStatus);

  const machineId = machine?.machine_id ?? null;
  const machineOnline = Boolean(machine?.online);

  const loadStatus = useCallback(async () => {
    if (!machineId || !machineOnline) return;
    const seq = ++reqSeqRef.current;
    setLoading(true);
    setErr("");
    try {
      const resp = await client.rpc<MachineSkillsStatusResponse>(
        machineId,
        "get_machine_skills_status",
        {}
      );
      if (seq !== reqSeqRef.current) return;
      if (resp.error) {
        setErr(resp.error.message);
        return;
      }
      if (resp.payload) {
        setStatus(resp.payload);
        onStatusUpdatedRef.current?.(machineId, resp.payload);
        if (!initializedSelectionRef.current) {
          initializedSelectionRef.current = true;
          setSelectedAgents(defaultSelectedAgents(resp.payload.targets));
          setInitializedSelection(true);
        }
      }
    } catch (e) {
      if (seq !== reqSeqRef.current) return;
      setErr(e instanceof Error ? e.message : "Failed to inspect machine skills");
    } finally {
      if (seq === reqSeqRef.current) {
        setLoading(false);
      }
    }
  }, [client, machineId, machineOnline]);

  useEffect(() => {
    if (!machineId) {
      setStatus(null);
      setSelectedAgents([]);
      initializedSelectionRef.current = false;
      setInitializedSelection(false);
      setNotice("");
      setErr("");
      return;
    }
    if (initialStatusRef.current) {
      const preset = initialStatusRef.current;
      initialStatusRef.current = null;
      setStatus(preset);
      setSelectedAgents(defaultSelectedAgents(preset.targets));
      initializedSelectionRef.current = true;
      setInitializedSelection(true);
      return;
    }
    setStatus(null);
    setSelectedAgents([]);
    initializedSelectionRef.current = false;
    setInitializedSelection(false);
    setNotice("");
    setErr("");
    void loadStatus();
  }, [machineId, loadStatus]);

  const toggleAgent = (agent: string) => {
    setSelectedAgents((prev) =>
      prev.includes(agent) ? prev.filter((a) => a !== agent) : [...prev, agent]
    );
  };

  const hasInstalledInSelection = useMemo(() => {
    if (!status) return false;
    return status.targets.some(
      (t) =>
        selectedAgents.includes(t.agent) &&
        (t.status === "installed" || t.status === "outdated" || t.status === "partial")
    );
  }, [status, selectedAgents]);

  const anyUpdateInSelection = useMemo(() => {
    if (!status) return true;
    return status.targets.some(
      (t) =>
        selectedAgents.includes(t.agent) &&
        (t.status === "outdated" || t.status === "partial" || t.status === "not_installed")
    );
  }, [status, selectedAgents]);

  const runSignedAction = async (kind: "sync" | "uninstall") => {
    if (!machine || !machine.online || selectedAgents.length === 0) return;
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setBusy(kind);
    setErr("");
    setNotice("");
    try {
      const action =
        kind === "sync" ? "sync_machine_skills" : "uninstall_machine_skills";
      const env = await vault.signWriteEnvelope(machine.machine_id, action, {
        agents: selectedAgents,
      });
      const resp = await client.rpc<MachineSkillsStatusResponse>(
        machine.machine_id,
        action,
        env
      );
      if (resp.error) {
        setErr(resp.error.message);
        return;
      }
      if (resp.payload) {
        setStatus(resp.payload);
        onStatusUpdatedRef.current?.(machine.machine_id, resp.payload);
        setNotice(
          kind === "sync"
            ? `Synced ${resp.payload.skills.length} ACtrls skills to ${selectedAgents.join(", ")}.`
            : `Removed ACtrls-managed skill links from ${selectedAgents.join(", ")}.`
        );
      }
    } catch (e) {
      setErr(e instanceof Error ? e.message : "Failed to update machine skills");
    } finally {
      setBusy(null);
    }
  };

  if (!machine) {
    return (
      <div className="flex-1 min-h-0 flex flex-col">
        <div className="flex-1 min-h-0 overflow-y-auto px-5 py-8 flex items-center justify-center">
          <div className="max-w-sm text-center space-y-2 rounded-xl border border-dashed border-white/[0.09] bg-[#0D0F14] p-6">
            <Server className="h-6 w-6 text-zinc-500 mx-auto" />
            <div className="text-xs font-semibold text-zinc-200">No Machine Selected</div>
            <p className="text-[11.5px] text-zinc-400 leading-relaxed">
              Enroll or select a machine from the top bar to manage its control mode and install
              ACtrls Platform Skills.
            </p>
          </div>
        </div>
      </div>
    );
  }

  const isRO = machine.mode === "readonly";

  return (
    <div className="flex-1 min-h-0 flex flex-col">
      {/* Section sub-header */}
      <div className="shrink-0 flex items-center justify-between gap-3 border-b border-white/[0.06] px-5 py-3 bg-[#0D0F14]/60">
        <div className="flex items-center gap-2.5 min-w-0">
          <span
            className={`h-2 w-2 rounded-full shrink-0 ${
              machine.online ? "bg-emerald-400" : "bg-zinc-600"
            }`}
          />
          <Server className="h-3.5 w-3.5 text-indigo-400 shrink-0" />
          <div className="min-w-0">
            <h3 className="text-xs font-semibold tracking-tight text-zinc-100 truncate">
              {machine.name}
            </h3>
            <p className="text-[11px] text-zinc-500 font-mono truncate">
              {machine.machine_id}
              {machine.os ? ` · ${machine.os}` : ""}
              {machine.arch ? `/${machine.arch}` : ""}
              {machine.version ? ` · ${machine.version}` : ""}
            </p>
          </div>
        </div>

        {machine.online && (
          <button
            type="button"
            disabled={loading || busy !== null}
            onClick={() => void loadStatus()}
            title="Refresh machine status"
            aria-label="Refresh machine status"
            className="h-7 px-2 inline-flex items-center gap-1.5 rounded-lg border border-white/[0.08] text-[11px] text-zinc-400 hover:bg-white/[0.05] hover:text-zinc-100 disabled:opacity-40 transition shrink-0"
          >
            <RefreshCw className={`h-3 w-3 ${loading ? "animate-spin" : ""}`} />
            <span className="hidden sm:inline">Refresh</span>
          </button>
        )}
      </div>

      {/* Scrollable Body */}
      <div className="flex-1 min-h-0 overflow-y-auto px-5 py-4 space-y-4">
        {/* Machine Control & CLI Health */}
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
          <div className="rounded-xl border border-white/[0.07] bg-[#0D0F14] p-3 flex items-center justify-between gap-2">
            <div className="min-w-0">
              <div className="text-[10.5px] font-medium uppercase tracking-wider text-zinc-500">
                Control Mode
              </div>
              <div className="text-xs font-medium text-zinc-200 mt-0.5">
                {isRO ? "Read-Only (Writes & Bots Frozen)" : "Control Enabled"}
              </div>
            </div>
            {machine.online && (
              <button
                type="button"
                onClick={() =>
                  onToggleMode(machine.machine_id, isRO ? "control" : "readonly")
                }
                className={`h-7 shrink-0 inline-flex items-center gap-1.5 rounded-lg border px-2.5 text-[11px] font-medium transition ${
                  isRO
                    ? "border-amber-500/35 bg-amber-950/35 text-amber-200 hover:bg-amber-950/55"
                    : "border-white/[0.09] bg-white/[0.04] text-zinc-300 hover:bg-white/[0.08]"
                }`}
              >
                {isRO ? <ShieldOff className="h-3.5 w-3.5" /> : <Shield className="h-3.5 w-3.5" />}
                <span>{isRO ? "Enable Control" : "Set Read-Only"}</span>
              </button>
            )}
          </div>

          <div className="rounded-xl border border-white/[0.07] bg-[#0D0F14] p-3 min-w-0">
            <div className="flex items-center gap-1.5 text-[10.5px] font-medium uppercase tracking-wider text-zinc-500">
              <Terminal className="h-3 w-3" />
              <span>Local actrl CLI</span>
            </div>
            {!machine.online ? (
              <div className="text-xs text-zinc-500 mt-0.5">Machine is offline</div>
            ) : !status ? (
              <div className="text-xs text-zinc-500 mt-0.5">
                {loading ? "Checking..." : "Unavailable"}
              </div>
            ) : status.actrl_cli_available ? (
              <div className="flex items-center gap-1.5 text-xs text-emerald-300 mt-0.5 truncate">
                <CheckCircle2 className="h-3.5 w-3.5 shrink-0" />
                <span className="font-mono truncate" title={status.actrl_cli_path}>
                  {status.actrl_cli_path}
                </span>
              </div>
            ) : (
              <div className="flex items-center gap-1.5 text-xs text-amber-300 mt-0.5">
                <AlertTriangle className="h-3.5 w-3.5 shrink-0" />
                <span>`actrl` binary not found in PATH</span>
              </div>
            )}
          </div>
        </div>

        {/* Per-Machine Network & Proxy Acceleration */}
        <NetworkAccelCard
          key={machine.machine_id}
          target="machine"
          client={client}
          vault={vault}
          machine={machine}
          onRequestUnlock={onRequestUnlock}
          initialConfig={initialNetworkConfig}
        />

        {err && (
          <div
            role="alert"
            className="rounded-xl border border-rose-500/30 bg-rose-950/40 px-3.5 py-2.5 text-xs text-rose-200 font-mono break-words"
          >
            {err}
          </div>
        )}

        {notice && (
          <div className="rounded-xl border border-emerald-500/30 bg-emerald-950/35 px-3.5 py-2.5 text-xs text-emerald-200 flex items-center gap-2">
            <CheckCircle2 className="h-3.5 w-3.5 shrink-0" />
            <span>{notice}</span>
          </div>
        )}

        {!machine.online ? (
          <div className="rounded-xl border border-dashed border-white/[0.08] p-6 text-center text-xs text-zinc-500">
            Bring <strong>{machine.name}</strong> online to inspect or install ACtrls Platform
            Skills.
          </div>
        ) : !status ? (
          <div className="rounded-xl border border-white/[0.06] bg-[#0D0F14] p-6 text-center text-xs text-zinc-500">
            {loading
              ? "Inspecting bundled skills and local agent directories..."
              : "No status available."}
          </div>
        ) : (
          <>
            {/* Bundled Platform Skills */}
            <div className="space-y-2">
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-1.5 text-xs font-semibold text-zinc-100">
                  <Sparkles className="h-3.5 w-3.5 text-indigo-400" />
                  <span>ACtrls Platform Skills</span>
                </div>
                <span className="text-[10.5px] font-mono text-zinc-500 truncate">
                  {status.managed_dir} · #{status.bundle_hash.slice(0, 8)}
                </span>
              </div>

              <div className="rounded-xl border border-white/[0.07] bg-[#0D0F14] divide-y divide-white/[0.05]">
                {status.skills.map((sk) => (
                  <div
                    key={sk.name}
                    className="px-3.5 py-2.5 flex items-start justify-between gap-3"
                  >
                    <div className="min-w-0">
                      <div className="flex items-center gap-2">
                        <span className="font-mono text-xs font-semibold text-zinc-100">
                          {sk.name}
                        </span>
                        <span className="font-mono text-[10px] text-zinc-600">
                          {sk.sha256.slice(0, 7)}
                        </span>
                      </div>
                      {sk.description && (
                        <p className="text-[11px] text-zinc-400 mt-0.5 leading-relaxed">
                          {sk.description}
                        </p>
                      )}
                    </div>
                    <span
                      className={`shrink-0 rounded-md border px-2 py-0.5 text-[10.5px] font-medium ${statusPillClass(
                        sk.managed_status
                      )}`}
                    >
                      {statusLabel(sk.managed_status)}
                    </span>
                  </div>
                ))}
              </div>
            </div>

            {/* Target Agent Directories */}
            <div className="space-y-2">
              <div className="flex items-center justify-between gap-2">
                <div className="text-xs font-semibold text-zinc-100">
                  Agent Skills Directories (Per-Skill Symlinks)
                </div>
                <span className="text-[11px] text-zinc-500">
                  Links into <code className="font-mono text-zinc-300">~/.actrl/skills/</code>
                </span>
              </div>

              <div className="space-y-2">
                {status.targets.map((tg) => {
                  const checked = selectedAgents.includes(tg.agent);
                  const conflicts = tg.skills.filter((s) => s.status === "conflict");
                  return (
                    <label
                      key={tg.agent}
                      className={`block rounded-xl border p-3 transition cursor-pointer ${
                        checked
                          ? "border-indigo-500/35 bg-indigo-500/[0.06]"
                          : "border-white/[0.07] bg-[#0D0F14] hover:border-white/[0.12]"
                      }`}
                    >
                      <div className="flex items-start justify-between gap-3">
                        <div className="flex items-start gap-2.5 min-w-0">
                          <input
                            type="checkbox"
                            checked={checked}
                            onChange={() => toggleAgent(tg.agent)}
                            className="mt-0.5 h-3.5 w-3.5 rounded border-white/20 bg-zinc-900 accent-indigo-500 shrink-0"
                          />
                          <div className="min-w-0">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <span className="text-xs font-semibold text-zinc-100">
                                {tg.label}
                              </span>
                              {tg.enabled && (
                                <span className="rounded bg-white/[0.07] px-1.5 py-0.5 text-[10px] text-zinc-300">
                                  enabled
                                </span>
                              )}
                              {tg.shared_with && tg.shared_with.length > 0 && (
                                <span className="inline-flex items-center gap-1 rounded bg-sky-500/15 border border-sky-500/25 px-1.5 py-0.5 text-[10px] text-sky-300">
                                  <FolderSymlink className="h-2.5 w-2.5" />
                                  <span>shares dir with {tg.shared_with.join(", ")}</span>
                                </span>
                              )}
                            </div>
                            <div className="text-[11px] font-mono text-zinc-400 mt-1 break-all">
                              {tg.skills_dir}
                              {!tg.dir_exists && (
                                <span className="text-zinc-600 ml-1.5">(will be created)</span>
                              )}
                            </div>
                            {tg.is_symlink_dir && tg.resolved_dir !== tg.skills_dir && (
                              <div className="text-[10.5px] font-mono text-sky-300/85 mt-0.5 break-all">
                                → {tg.resolved_dir}
                              </div>
                            )}
                          </div>
                        </div>

                        <span
                          className={`shrink-0 rounded-md border px-2 py-0.5 text-[10.5px] font-medium ${statusPillClass(
                            tg.status
                          )}`}
                        >
                          {statusLabel(tg.status)}
                        </span>
                      </div>

                      {conflicts.length > 0 && (
                        <div className="mt-2 rounded-lg border border-rose-500/25 bg-rose-950/30 px-2.5 py-1.5 text-[11px] text-rose-200 space-y-0.5">
                          {conflicts.map((c) => (
                            <div key={c.skill} className="font-mono break-all">
                              Skipped {c.skill}: {c.existing_target || "existing non-managed entry"}
                            </div>
                          ))}
                        </div>
                      )}
                    </label>
                  );
                })}
              </div>
            </div>
          </>
        )}
      </div>

      {/* Section Footer */}
      <div className="shrink-0 flex flex-wrap items-center justify-between gap-2 border-t border-white/[0.07] bg-[#0D0F14] px-5 py-3">
        <div className="text-[11px] text-zinc-500">
          {isRO
            ? "Switch machine to Control mode to install or update skills."
            : "Signed with Owner Ed25519 key. Never overwrites custom user skills."}
        </div>

        <div className="flex items-center gap-2">
          {machine.online && hasInstalledInSelection && (
            <button
              type="button"
              disabled={busy !== null || isRO || selectedAgents.length === 0}
              onClick={() => void runSignedAction("uninstall")}
              className="h-8 inline-flex items-center gap-1.5 rounded-lg border border-rose-500/30 bg-rose-500/10 hover:bg-rose-500/20 disabled:opacity-40 px-3 text-xs font-medium text-rose-200 transition"
            >
              <Trash2 className="h-3.5 w-3.5" />
              <span>{busy === "uninstall" ? "Removing..." : "Uninstall"}</span>
            </button>
          )}
          {machine.online && (
            <button
              type="button"
              disabled={busy !== null || isRO || selectedAgents.length === 0 || !initializedSelection}
              onClick={() => void runSignedAction("sync")}
              className="h-8 inline-flex items-center gap-1.5 rounded-lg bg-indigo-500 hover:bg-indigo-400 disabled:opacity-40 px-3.5 text-xs font-semibold text-white transition"
            >
              <Download className="h-3.5 w-3.5" />
              <span>
                {busy === "sync"
                  ? "Syncing..."
                  : anyUpdateInSelection
                  ? "Install / Update Skills"
                  : "Re-Sync Skills"}
              </span>
            </button>
          )}
        </div>
      </div>
    </div>
  );
}
