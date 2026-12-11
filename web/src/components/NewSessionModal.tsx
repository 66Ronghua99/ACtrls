import React, { useEffect, useState } from "react";
import { X } from "lucide-react";
import type {
  ACtrlsClient,
  MachineInfo,
  SessionSummary,
  VaultKeyManager,
} from "@actrls/protocol";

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
      className="fixed inset-0 z-50 flex items-end sm:items-center justify-center bg-black/75 backdrop-blur-xs p-0 sm:p-4"
      role="dialog"
      aria-modal="true"
      aria-label="New Session"
    >
      <form
        onSubmit={submit}
        className="w-full sm:max-w-md rounded-t-2xl sm:rounded-2xl border border-white/[0.08] bg-[#111318] p-5 space-y-4 shadow-2xl safe-pb"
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
                onChange={(e) => setMachineId(e.target.value)}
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
                  value={permMode}
                  onChange={(e) => setPermMode(e.target.value as "default" | "full-access")}
                  className="w-full rounded-lg bg-[#090A0D] border border-white/[0.08] px-3 py-2 text-sm text-zinc-100 focus:border-white/25 focus:outline-none"
                >
                  <option value="default">Default Policy</option>
                  <option value="full-access">Full Access</option>
                </select>
              </label>
            </div>

            <label className="block space-y-1.5">
              <span className="text-[11px] font-medium text-zinc-400">
                Project Path (inside allowed_roots)
              </span>
              <input
                type="text"
                list="actrls-known-project-paths"
                required
                value={projectPath}
                onChange={(e) => setProjectPath(e.target.value)}
                placeholder="/Users/you/codes/my-repo"
                className="w-full rounded-lg bg-[#090A0D] border border-white/[0.08] px-3 py-2 text-xs font-mono text-zinc-100 focus:border-white/25 focus:outline-none"
              />
              <datalist id="actrls-known-project-paths">
                {knownPaths.map((p) => (
                  <option key={p} value={p} />
                ))}
              </datalist>
            </label>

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
