import React, { useEffect, useMemo, useState } from "react";
import { FolderOpen, X } from "lucide-react";
import type {
  ACtrlsClient,
  CLICatalog,
  MachineInfo,
  SessionSummary,
  VaultKeyManager,
} from "@actrls/protocol";
import { groupProjectsForMachine, splitProjectsByActivity } from "../views/sorting.js";
import { DirectoryPicker } from "./DirectoryPicker.js";

const SUPPORTED_CLIS = ["codex", "agy", "omp", "kimi-code"] as const;

interface Props {
  client: ACtrlsClient;
  vault: VaultKeyManager;
  machines: MachineInfo[];
  sessions: SessionSummary[];
  defaultMachineId?: string;
  defaultAgent?: string;
  defaultProjectPath?: string;
  onClose: () => void;
  onRequestUnlock: () => void;
  onCreated: (session?: SessionSummary) => void;
}

export function NewSessionModal({
  client,
  vault,
  machines,
  sessions,
  defaultMachineId,
  defaultAgent,
  defaultProjectPath,
  onClose,
  onRequestUnlock,
  onCreated,
}: Props) {
  const onlineMachines = useMemo(() => machines.filter((m) => m.online), [machines]);
  const initialMachine =
    defaultMachineId && onlineMachines.some((m) => m.machine_id === defaultMachineId)
      ? defaultMachineId
      : onlineMachines[0]?.machine_id ?? "";

  const [machineId, setMachineId] = useState(initialMachine);
  const [agent, setAgent] = useState(defaultAgent || "codex");
  const [projectPath, setProjectPath] = useState(defaultProjectPath || "");
  const [pickerOpen, setPickerOpen] = useState(!defaultProjectPath);
  const [permMode, setPermMode] = useState<"default" | "full-access">("default");
  const [model, setModel] = useState("");
  const [effort, setEffort] = useState("");
  const [catalog, setCatalog] = useState<CLICatalog | null>(null);
  const [catalogLoading, setCatalogLoading] = useState(false);
  const [prompt, setPrompt] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");

  useEffect(() => {
    if (onlineMachines.length === 0) {
      if (machineId !== "") setMachineId("");
      return;
    }
    if (!onlineMachines.some((m) => m.machine_id === machineId)) {
      const next =
        defaultMachineId && onlineMachines.some((m) => m.machine_id === defaultMachineId)
          ? defaultMachineId
          : onlineMachines[0].machine_id;
      setMachineId(next);
      setProjectPath("");
      setPickerOpen(true);
    }
  }, [onlineMachines, machineId, defaultMachineId]);

  useEffect(() => {
    if (!machineId || !agent) {
      setCatalog(null);
      return;
    }
    let cancelled = false;
    setCatalogLoading(true);
    setModel("");
    setEffort("");
    void (async () => {
      try {
        const resp = await client.rpc<CLICatalog>(machineId, "get_cli_catalog", { agent });
        if (cancelled) return;
        if (!resp.error && resp.payload) {
          setCatalog(resp.payload);
          if (!resp.payload.allow_full_access) {
            setPermMode("default");
          }
          if (resp.payload.default_model) {
            setModel(resp.payload.default_model);
          }
          if (resp.payload.default_effort) {
            setEffort(resp.payload.default_effort);
          }
        } else {
          setCatalog(null);
        }
      } catch {
        if (!cancelled) setCatalog(null);
      } finally {
        if (!cancelled) setCatalogLoading(false);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [client, machineId, agent]);

  useEffect(() => {
    const onKeyDown = (ev: KeyboardEvent) => {
      if (ev.key === "Escape" && !busy) {
        onClose();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [busy, onClose]);

  const activeModelObj = useMemo(
    () => catalog?.models.find((m) => m.id === model) ?? null,
    [catalog, model]
  );

  const availableEfforts = useMemo(() => {
    if (activeModelObj?.supported_efforts && activeModelObj.supported_efforts.length > 0) {
      return activeModelObj.supported_efforts;
    }
    return catalog?.efforts ?? [];
  }, [activeModelObj, catalog]);

  const recentPaths = useMemo(() => {
    if (!machineId) return [];
    const groups = groupProjectsForMachine(sessions, machineId, 1);
    const { active, inactive } = splitProjectsByActivity(groups);
    return [...active, ...inactive].map((g) => g.projectPath).filter(Boolean);
  }, [sessions, machineId]);

  const allowFullAccess = catalog ? catalog.allow_full_access : false;

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    const trimmedPath = projectPath.trim();
    const trimmedPrompt = prompt.trim();
    if (!machineId || !trimmedPath || !trimmedPrompt) return;
    if (!trimmedPath.startsWith("/")) {
      setErr("Project path must be an absolute path starting with '/', or pick a folder with Browse.");
      return;
    }
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setBusy(true);
    setErr("");
    try {
      const payload: Record<string, unknown> = {
        agent,
        project_path: trimmedPath,
        text: trimmedPrompt,
        permission_mode: allowFullAccess ? permMode : "default",
      };
      if (model.trim()) {
        payload.model = model.trim();
      }
      if (effort.trim()) {
        payload.effort = effort.trim();
      }
      const signed = await vault.signWriteEnvelope(machineId, "create_session", payload);
      const resp = await client.rpc<SessionSummary>(machineId, "create_session", signed);
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else {
        onCreated(resp.payload);
      }
    } catch (e2) {
      setErr(e2 instanceof Error ? e2.message : "Failed to create session");
    } finally {
      setBusy(false);
    }
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-end sm:items-center justify-center bg-black/75 backdrop-blur-xs p-0 sm:p-4"
      role="dialog"
      aria-modal="true"
      aria-label="New Session"
    >
      <form
        onSubmit={submit}
        className="w-full sm:max-w-lg max-h-[92dvh] overflow-y-auto rounded-t-2xl sm:rounded-2xl border border-white/[0.08] bg-[#111318] p-5 space-y-4 shadow-2xl safe-pb"
      >
        <div className="flex items-center justify-between">
          <h2 className="text-sm font-semibold tracking-tight text-zinc-100">New Agent Session</h2>
          <button
            type="button"
            disabled={busy}
            onClick={onClose}
            aria-label="Close"
            className="rounded-lg p-1.5 text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100 transition"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        {err && (
          <div
            role="alert"
            className="rounded-lg border border-rose-500/30 bg-rose-950/40 px-3 py-2 text-xs text-rose-200"
          >
            {err}
          </div>
        )}

        {onlineMachines.length === 0 ? (
          <p className="text-xs text-amber-300">
            No online machines available. Connect an agent-server before creating a session.
          </p>
        ) : (
          <>
            <label className="block space-y-1.5">
              <span className="text-[11px] font-medium text-zinc-400">Machine</span>
              <select
                value={machineId}
                onChange={(e) => {
                  setMachineId(e.target.value);
                  setProjectPath("");
                  setPickerOpen(true);
                }}
                required
                className="w-full rounded-lg bg-[#090A0D] border border-white/[0.08] px-3 py-2 text-sm text-zinc-100 focus:border-white/25 focus:outline-none"
              >
                {onlineMachines.map((m) => (
                  <option key={m.machine_id} value={m.machine_id}>
                    {m.name} ({m.os})
                  </option>
                ))}
              </select>
            </label>

            <div className="grid grid-cols-2 gap-3">
              <label className="block space-y-1.5">
                <span className="text-[11px] font-medium text-zinc-400">CLI Agent</span>
                <select
                  value={agent}
                  onChange={(e) => setAgent(e.target.value)}
                  className="w-full rounded-lg bg-[#090A0D] border border-white/[0.08] px-3 py-2 text-sm font-mono text-zinc-100 focus:border-white/25 focus:outline-none"
                >
                  {SUPPORTED_CLIS.map((cli) => (
                    <option key={cli} value={cli}>
                      {cli}
                    </option>
                  ))}
                </select>
              </label>

              <label className="block space-y-1.5">
                <span className="text-[11px] font-medium text-zinc-400">Permission</span>
                <select
                  value={allowFullAccess ? permMode : "default"}
                  onChange={(e) => setPermMode(e.target.value as "default" | "full-access")}
                  className="w-full rounded-lg bg-[#090A0D] border border-white/[0.08] px-3 py-2 text-sm text-zinc-100 focus:border-white/25 focus:outline-none"
                >
                  <option value="default">Default (Ask to confirm)</option>
                  <option value="full-access" disabled={!allowFullAccess}>
                    {allowFullAccess ? "Full Access" : "Full Access (Disabled)"}
                  </option>
                </select>
              </label>
            </div>

            <div className="grid grid-cols-2 gap-3">
              <label className="block space-y-1.5">
                <span className="text-[11px] font-medium text-zinc-400">
                  Model {catalogLoading ? "(loading...)" : ""}
                </span>
                <select
                  value={model}
                  disabled={catalogLoading || !catalog || catalog.models.length === 0}
                  onChange={(e) => {
                    const nextModel = e.target.value;
                    setModel(nextModel);
                    const found = catalog?.models.find((m) => m.id === nextModel);
                    const nextEfforts = found?.supported_efforts ?? catalog?.efforts ?? [];
                    if (!nextModel) {
                      setEffort(catalog?.default_effort ?? "");
                    } else if (found?.default_effort) {
                      setEffort(found.default_effort);
                    } else if (effort && !nextEfforts.includes(effort)) {
                      setEffort("");
                    }
                  }}
                  className="w-full rounded-lg bg-[#090A0D] border border-white/[0.08] px-3 py-2 text-xs text-zinc-100 disabled:opacity-55 focus:border-white/25 focus:outline-none"
                >
                  <option value="">CLI Default</option>
                  {(catalog?.models ?? []).map((m) => (
                    <option key={m.id} value={m.id}>
                      {m.name}
                    </option>
                  ))}
                </select>
              </label>

              <label className="block space-y-1.5">
                <span className="text-[11px] font-medium text-zinc-400">Reasoning Effort</span>
                <select
                  value={effort}
                  disabled={catalogLoading || availableEfforts.length === 0}
                  onChange={(e) => setEffort(e.target.value)}
                  className="w-full rounded-lg bg-[#090A0D] border border-white/[0.08] px-3 py-2 text-xs text-zinc-100 disabled:opacity-55 focus:border-white/25 focus:outline-none"
                >
                  <option value="">Default</option>
                  {availableEfforts.map((eff) => (
                    <option key={eff} value={eff}>
                      {eff}
                    </option>
                  ))}
                </select>
              </label>
            </div>

            <div className="space-y-1.5">
              <div className="flex items-center justify-between gap-2">
                <label
                  htmlFor="actrls-project-path-input"
                  className="text-[11px] font-medium text-zinc-400"
                >
                  Project Folder
                </label>
                <button
                  type="button"
                  onClick={() => setPickerOpen((v) => !v)}
                  aria-expanded={pickerOpen}
                  className={`inline-flex items-center gap-1 rounded-md border px-2 py-0.5 text-[11px] transition ${
                    pickerOpen
                      ? "border-white/20 bg-white/[0.09] text-zinc-100"
                      : "border-white/[0.08] bg-white/[0.03] text-zinc-300 hover:bg-white/[0.07] hover:text-zinc-100"
                  }`}
                >
                  <FolderOpen className="h-3 w-3" />
                  <span>{pickerOpen ? "Hide Browser" : "Browse..."}</span>
                </button>
              </div>
              <input
                id="actrls-project-path-input"
                type="text"
                list="actrls-known-project-paths"
                required
                value={projectPath}
                onChange={(e) => setProjectPath(e.target.value)}
                placeholder="/Users/you/path/to/project"
                className="w-full rounded-lg bg-[#090A0D] border border-white/[0.08] px-3 py-2 text-xs font-mono text-zinc-100 focus:border-white/25 focus:outline-none"
              />
              <datalist id="actrls-known-project-paths">
                {recentPaths.map((p) => (
                  <option key={p} value={p} />
                ))}
              </datalist>
              {pickerOpen && machineId && (
                <DirectoryPicker
                  client={client}
                  machineId={machineId}
                  selectedPath={projectPath}
                  recentPaths={recentPaths}
                  onSelectPath={(p) => setProjectPath(p)}
                  onClose={() => setPickerOpen(false)}
                />
              )}
            </div>

            <label className="block space-y-1.5">
              <span className="text-[11px] font-medium text-zinc-400">Initial Prompt</span>
              <textarea
                rows={3}
                required
                value={prompt}
                onChange={(e) => setPrompt(e.target.value)}
                placeholder="Describe the task to start in this project..."
                className="w-full rounded-lg bg-[#090A0D] border border-white/[0.08] px-3 py-2 text-sm text-zinc-100 placeholder:text-zinc-600 focus:border-white/25 focus:outline-none"
              />
            </label>

            <div className="flex justify-end gap-2 pt-1">
              <button
                type="button"
                disabled={busy}
                onClick={onClose}
                className="rounded-lg px-3 py-2 text-xs text-zinc-400 hover:text-zinc-100 transition"
              >
                Cancel
              </button>
              <button
                type="submit"
                disabled={busy || !projectPath.trim() || !prompt.trim()}
                className="rounded-lg bg-zinc-100 hover:bg-white disabled:opacity-40 px-4 py-2 text-xs font-semibold text-zinc-950 transition"
              >
                {busy ? "Creating..." : "Create Session"}
              </button>
            </div>
          </>
        )}
      </form>
    </div>
  );
}
