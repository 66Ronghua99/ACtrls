import React, { useEffect, useState } from "react";
import type {
  ACtrlsClient,
  MachineInfo,
  SessionSummary,
  VaultKeyManager,
} from "@actrls/protocol";
import { sortSessionsByPriority } from "./sorting.js";

const SUPPORTED_CLIS = ["codex", "agy", "omp", "kimi-code"] as const;

interface Props {
  client: ACtrlsClient;
  vault: VaultKeyManager;
  machines: MachineInfo[];
  sessions: SessionSummary[];
  onSelectSession: (s: SessionSummary) => void;
  onToggleMode: (machineId: string, nextMode: "control" | "readonly") => void;
  onOpenAddMachine: () => void;
  onRequestUnlock: () => void;
  onSessionChanged: () => void;
}

interface NewSessionModalProps {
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

function NewSessionModal({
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
}: NewSessionModalProps) {
  const onlineMachines = machines.filter((m) => m.online);
  const initialMachine =
    defaultMachineId && onlineMachines.some((m) => m.machine_id === defaultMachineId)
      ? defaultMachineId
      : onlineMachines[0]?.machine_id ?? "";

  const [machineId, setMachineId] = useState(initialMachine);
  const [agent, setAgent] = useState(defaultAgent || "codex");
  const [projectPath, setProjectPath] = useState(defaultProjectPath || "");
  const [permMode, setPermMode] = useState<"default" | "full-access">("default");
  const [prompt, setPrompt] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");

  useEffect(() => {
    const onKeyDown = (ev: KeyboardEvent) => {
      if (ev.key === "Escape" && !busy) {
        onClose();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [busy, onClose]);

  const knownPaths = Array.from(
    new Set(
      sessions
        .filter((s) => !machineId || s.machine_id === machineId)
        .map((s) => s.project_path)
        .filter(Boolean)
    )
  ).sort();

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    const trimmedPath = projectPath.trim();
    const trimmedPrompt = prompt.trim();
    if (!machineId || !trimmedPath || !trimmedPrompt) return;
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setBusy(true);
    setErr("");
    try {
      const signed = await vault.signWriteEnvelope(machineId, "create_session", {
        agent,
        project_path: trimmedPath,
        text: trimmedPrompt,
        permission_mode: permMode,
      });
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
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/70 p-4"
      role="dialog"
      aria-modal="true"
      aria-label="New Session"
    >
      <form
        onSubmit={submit}
        className="w-full max-w-md rounded-2xl border border-slate-800 bg-slate-900 p-5 space-y-4 shadow-2xl"
      >
        <div className="flex items-center justify-between">
          <h2 className="text-base font-semibold text-white">New Agent Session</h2>
          <button
            type="button"
            disabled={busy}
            onClick={onClose}
            className="text-xs text-slate-400 hover:text-slate-200"
          >
            Close
          </button>
        </div>

        {err && (
          <div
            role="alert"
            className="rounded-lg border border-rose-800 bg-rose-950/60 px-3 py-2 text-xs text-rose-200"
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
            <label className="block space-y-1">
              <span className="text-xs text-slate-300">Machine</span>
              <select
                value={machineId}
                onChange={(e) => setMachineId(e.target.value)}
                required
                className="w-full rounded-lg bg-slate-950 border border-slate-700 px-3 py-2 text-sm text-white focus:border-sky-500 focus:outline-none"
              >
                {onlineMachines.map((m) => (
                  <option key={m.machine_id} value={m.machine_id}>
                    {m.name} ({m.os})
                  </option>
                ))}
              </select>
            </label>

            <div className="grid grid-cols-2 gap-3">
              <label className="block space-y-1">
                <span className="text-xs text-slate-300">CLI Agent</span>
                <select
                  value={agent}
                  onChange={(e) => setAgent(e.target.value)}
                  className="w-full rounded-lg bg-slate-950 border border-slate-700 px-3 py-2 text-sm font-mono text-white focus:border-sky-500 focus:outline-none"
                >
                  {SUPPORTED_CLIS.map((cli) => (
                    <option key={cli} value={cli}>
                      {cli}
                    </option>
                  ))}
                </select>
              </label>

              <label className="block space-y-1">
                <span className="text-xs text-slate-300">Permission Policy</span>
                <select
                  value={permMode}
                  onChange={(e) => setPermMode(e.target.value as "default" | "full-access")}
                  className="w-full rounded-lg bg-slate-950 border border-slate-700 px-3 py-2 text-sm text-white focus:border-sky-500 focus:outline-none"
                >
                  <option value="default">Default Policy</option>
                  <option value="full-access">Full Access</option>
                </select>
              </label>
            </div>

            <label className="block space-y-1">
              <span className="text-xs text-slate-300">Project Path (inside allowed_roots)</span>
              <input
                type="text"
                list="actrls-known-project-paths"
                required
                value={projectPath}
                onChange={(e) => setProjectPath(e.target.value)}
                placeholder="/home/user/projects/my-repo"
                className="w-full rounded-lg bg-slate-950 border border-slate-700 px-3 py-2 text-sm font-mono text-white focus:border-sky-500 focus:outline-none"
              />
              <datalist id="actrls-known-project-paths">
                {knownPaths.map((p) => (
                  <option key={p} value={p} />
                ))}
              </datalist>
            </label>

            <label className="block space-y-1">
              <span className="text-xs text-slate-300">Initial Prompt</span>
              <textarea
                rows={3}
                required
                value={prompt}
                onChange={(e) => setPrompt(e.target.value)}
                placeholder="Describe the task to start in this project..."
                className="w-full rounded-lg bg-slate-950 border border-slate-700 px-3 py-2 text-sm text-white focus:border-sky-500 focus:outline-none"
              />
            </label>

            <div className="flex justify-end gap-2">
              <button
                type="button"
                disabled={busy}
                onClick={onClose}
                className="px-3 py-1.5 text-xs text-slate-400 hover:text-slate-200"
              >
                Cancel
              </button>
              <button
                type="submit"
                disabled={busy || !projectPath.trim() || !prompt.trim()}
                className="rounded-lg bg-sky-600 hover:bg-sky-500 disabled:opacity-50 px-4 py-1.5 text-xs font-medium text-white"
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

export function MachineTreeView({
  client,
  vault,
  machines,
  sessions,
  onSelectSession,
  onToggleMode,
  onOpenAddMachine,
  onRequestUnlock,
  onSessionChanged,
}: Props) {
  const [selectedMachine, setSelectedMachine] = useState<string | null>(null);
  const [selectedAgent, setSelectedAgent] = useState<string | null>(null);
  const [selectedProject, setSelectedProject] = useState<string | null>(null);
  const [showNewSession, setShowNewSession] = useState(false);

  const selectedMachineObj = machines.find((m) => m.machine_id === selectedMachine);
  const selectedProjectObj = sessions.find(
    (s) =>
      s.machine_id === selectedMachine &&
      s.agent_type === selectedAgent &&
      s.project_id === selectedProject
  );
  const hasOnlineMachine = machines.some((m) => m.online);

  const modalNode = showNewSession ? (
    <NewSessionModal
      client={client}
      vault={vault}
      machines={machines}
      sessions={sessions}
      defaultMachineId={selectedMachine ?? undefined}
      defaultAgent={selectedAgent ?? undefined}
      defaultProjectPath={selectedProjectObj?.project_path}
      onClose={() => setShowNewSession(false)}
      onRequestUnlock={onRequestUnlock}
      onCreated={(created) => {
        setShowNewSession(false);
        onSessionChanged();
        if (created && created.session_id) {
          onSelectSession(created);
        }
      }}
    />
  ) : null;

  if (!selectedMachine) {
    return (
      <div className="p-3 md:p-5 space-y-3 max-w-3xl mx-auto">
        <div className="flex items-center justify-between gap-2">
          <h2 className="text-sm font-semibold text-slate-200">Machines</h2>
          <div className="flex items-center gap-2">
            {hasOnlineMachine && (
              <button
                type="button"
                onClick={() => setShowNewSession(true)}
                className="rounded-lg border border-slate-700 hover:border-sky-500 px-3 py-1.5 text-xs font-medium text-slate-200"
              >
                + New Session
              </button>
            )}
            <button
              type="button"
              onClick={onOpenAddMachine}
              className="rounded-lg bg-sky-600 hover:bg-sky-500 px-3 py-1.5 text-xs font-medium text-white"
            >
              + Add Machine
            </button>
          </div>
        </div>
        {machines.length === 0 && (
          <div className="rounded-xl border border-dashed border-slate-800 p-6 text-center text-xs text-slate-500">
            No machines enrolled yet. Click &ldquo;+ Add Machine&rdquo; to generate a one-time
            enrollment command.
          </div>
        )}
        {machines.map((m) => {
          const ms = sessions.filter((s) => s.machine_id === m.machine_id);
          const unread = ms.filter((s) => s.has_unread).length;
          const running = ms.filter((s) => s.status === "running").length;
          const isRO = m.mode === "readonly";
          return (
            <div
              key={m.machine_id}
              className="rounded-xl border border-slate-800 bg-slate-900/80 p-3.5 flex items-center justify-between gap-3"
            >
              <button
                type="button"
                onClick={() => {
                  setSelectedMachine(m.machine_id);
                  setSelectedAgent(null);
                  setSelectedProject(null);
                }}
                className="flex-1 text-left min-w-0"
              >
                <div className="flex items-center gap-2">
                  <span
                    className={`h-2 w-2 shrink-0 rounded-full ${
                      m.online ? "bg-emerald-400" : "bg-slate-600"
                    }`}
                  />
                  <span className="text-sm font-medium text-white truncate">{m.name}</span>
                  <span className="text-[11px] text-slate-500 shrink-0">{m.os}</span>
                </div>
                <div className="mt-1 flex gap-2 text-[11px] text-slate-400">
                  {unread > 0 && <span className="text-emerald-400">{unread} unread</span>}
                  {running > 0 && <span className="text-sky-400">{running} running</span>}
                  {!m.online && <span>Offline (cached)</span>}
                  {m.online && unread === 0 && running === 0 && (
                    <span>{ms.length} sessions</span>
                  )}
                </div>
              </button>
              {m.online && (
                <button
                  type="button"
                  onClick={() => onToggleMode(m.machine_id, isRO ? "control" : "readonly")}
                  className={`shrink-0 rounded-lg border px-2.5 py-1 text-[11px] ${
                    isRO
                      ? "border-amber-600 bg-amber-950/50 text-amber-300"
                      : "border-slate-700 text-slate-300 hover:border-slate-500"
                  }`}
                >
                  {isRO ? "Read-Only" : "Control"}
                </button>
              )}
            </div>
          );
        })}
        {modalNode}
      </div>
    );
  }

  const mSessions = sessions.filter((s) => s.machine_id === selectedMachine);
  const agents = Array.from(new Set(mSessions.map((s) => s.agent_type))).sort();

  if (!selectedAgent) {
    return (
      <div className="p-3 md:p-5 space-y-2.5 max-w-3xl mx-auto">
        <div className="flex items-center justify-between gap-2">
          <button
            type="button"
            onClick={() => setSelectedMachine(null)}
            className="text-xs text-sky-400 hover:text-sky-300"
          >
            ← Machines {selectedMachineObj ? `(${selectedMachineObj.name})` : ""}
          </button>
          {selectedMachineObj?.online && (
            <button
              type="button"
              onClick={() => setShowNewSession(true)}
              className="rounded-lg bg-sky-600 hover:bg-sky-500 px-3 py-1 text-xs font-medium text-white"
            >
              + New Session
            </button>
          )}
        </div>
        {agents.length === 0 && (
          <div className="rounded-xl border border-dashed border-slate-800 p-6 text-center text-xs text-slate-500">
            No sessions discovered on this machine yet.
          </div>
        )}
        {agents.map((a) => {
          const as = mSessions.filter((s) => s.agent_type === a);
          const unread = as.filter((s) => s.has_unread).length;
          return (
            <button
              key={a}
              type="button"
              onClick={() => setSelectedAgent(a)}
              className="w-full text-left rounded-xl border border-slate-800 bg-slate-900/80 hover:border-sky-600/60 p-3.5 flex justify-between transition"
            >
              <span className="font-mono text-sm text-white">{a}</span>
              <span className="text-xs text-slate-400">
                {unread > 0 ? `${unread} unread · ` : ""}
                {as.length} sessions
              </span>
            </button>
          );
        })}
        {modalNode}
      </div>
    );
  }

  const aSessions = mSessions.filter((s) => s.agent_type === selectedAgent);
  const projects = Array.from(new Map(aSessions.map((s) => [s.project_id, s])).values());

  if (!selectedProject) {
    return (
      <div className="p-3 md:p-5 space-y-2.5 max-w-3xl mx-auto">
        <div className="flex items-center justify-between gap-2">
          <button
            type="button"
            onClick={() => setSelectedAgent(null)}
            className="text-xs text-sky-400 hover:text-sky-300"
          >
            ← {selectedAgent}
          </button>
          {selectedMachineObj?.online && (
            <button
              type="button"
              onClick={() => setShowNewSession(true)}
              className="rounded-lg bg-sky-600 hover:bg-sky-500 px-3 py-1 text-xs font-medium text-white"
            >
              + New Session
            </button>
          )}
        </div>
        {projects.map((p) => {
          const ps = aSessions.filter((s) => s.project_id === p.project_id);
          const unread = ps.filter((s) => s.has_unread).length;
          return (
            <button
              key={p.project_id}
              type="button"
              onClick={() => setSelectedProject(p.project_id)}
              className="w-full text-left rounded-xl border border-slate-800 bg-slate-900/80 hover:border-sky-600/60 p-3.5 flex justify-between gap-2 transition"
            >
              <div className="min-w-0">
                <div className="text-sm font-medium text-white truncate">{p.project_name}</div>
                <div className="text-[11px] font-mono text-slate-500 truncate">
                  {p.project_path}
                </div>
              </div>
              {unread > 0 && (
                <span className="shrink-0 text-xs text-emerald-400">{unread} unread</span>
              )}
            </button>
          );
        })}
        {modalNode}
      </div>
    );
  }

  const pSessions = sortSessionsByPriority(
    aSessions.filter((s) => s.project_id === selectedProject)
  );
  return (
    <div className="p-3 md:p-5 space-y-2 max-w-3xl mx-auto">
      <div className="flex items-center justify-between gap-2">
        <button
          type="button"
          onClick={() => setSelectedProject(null)}
          className="text-xs text-sky-400 hover:text-sky-300"
        >
          ← Projects {selectedProjectObj ? `(${selectedProjectObj.project_name})` : ""}
        </button>
        {selectedMachineObj?.online && (
          <button
            type="button"
            onClick={() => setShowNewSession(true)}
            className="rounded-lg bg-sky-600 hover:bg-sky-500 px-3 py-1 text-xs font-medium text-white"
          >
            + New Session
          </button>
        )}
      </div>
      {pSessions.map((s) => (
        <button
          key={s.session_id}
          type="button"
          onClick={() => onSelectSession(s)}
          className="w-full text-left rounded-xl border border-slate-800 bg-slate-900/80 hover:border-sky-600/60 p-3.5 space-y-1 transition"
        >
          <div className="flex items-center justify-between gap-2">
            <span className="text-sm font-medium text-white truncate">
              {s.title || s.session_id}
            </span>
            <div className="flex items-center gap-1.5 shrink-0">
              {s.status === "waiting_input" && (
                <span className="rounded-full bg-amber-500/20 px-2 py-0.5 text-[11px] text-amber-300">
                  Needs Input
                </span>
              )}
              {s.status === "running" && (
                <span className="rounded-full bg-sky-500/20 px-2 py-0.5 text-[11px] text-sky-300">
                  Running
                </span>
              )}
              {s.has_unread && (
                <span className="rounded-full bg-emerald-500/20 px-2 py-0.5 text-[11px] text-emerald-300">
                  Updated
                </span>
              )}
            </div>
          </div>
          {s.preview && <p className="text-xs text-slate-400 truncate">{s.preview}</p>}
        </button>
      ))}
      {modalNode}
    </div>
  );
}
