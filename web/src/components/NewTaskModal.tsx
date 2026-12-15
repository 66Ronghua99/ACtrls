import React, { useMemo, useState } from "react";
import { Plus, X } from "lucide-react";
import type {
  ACtrlsClient,
  ProjectScopeSummary,
  TaskGroupSummary,
  TaskTypeSummary,
  VaultKeyManager,
} from "@actrls/protocol";

export function filterSelectableTaskGroups(
  taskGroups: ReadonlyArray<TaskGroupSummary> | undefined,
  scopeRoot: string
): TaskGroupSummary[] {
  return (taskGroups ?? []).filter(
    (g) => g.status !== "archived" && g.project_root === scopeRoot
  );
}

export function buildCreateTaskPayload(opts: {
  type: string;
  title: string;
  scopeRoot: string;
  taskGroupId?: string;
  fields: Record<string, unknown>;
  bodyMD: string;
  narrowWorkspace?: string;
  requireCompleteApproval?: boolean;
  modelOverride?: string;
  effortOverride?: string;
}): Record<string, unknown> {
  const payload: Record<string, unknown> = {
    type: opts.type,
    title: opts.title.trim(),
    project_root: opts.scopeRoot,
    fields: opts.fields,
    body_md: opts.bodyMD,
  };
  const trimmedGroupId = (opts.taskGroupId ?? "").trim();
  if (trimmedGroupId) {
    payload.task_group_id = trimmedGroupId;
  }
  if (opts.narrowWorkspace || opts.requireCompleteApproval) {
    const grant: Record<string, unknown> = {};
    if (opts.narrowWorkspace) grant.workspace_mode = opts.narrowWorkspace;
    if (opts.requireCompleteApproval) grant.approval_on_complete = true;
    payload.permission_grant = grant;
  }
  const model = (opts.modelOverride ?? "").trim();
  const effort = (opts.effortOverride ?? "").trim();
  if (model || effort) {
    payload.runtime_override = {
      model: model || undefined,
      effort: effort || undefined,
    };
  }
  return payload;
}

interface Props {
  client: ACtrlsClient;
  vault: VaultKeyManager;
  machineId: string;
  scopes: ProjectScopeSummary[];
  taskTypes: TaskTypeSummary[];
  taskGroups?: TaskGroupSummary[];
  defaultScopeRoot: string;
  defaultTaskType?: string;
  defaultTaskGroupId?: string;
  onClose: () => void;
  onCreated: () => void;
  onRequestUnlock: () => void;
}

export function NewTaskModal({
  client,
  vault,
  machineId,
  scopes,
  taskTypes,
  taskGroups,
  defaultScopeRoot,
  defaultTaskType,
  defaultTaskGroupId,
  onClose,
  onCreated,
  onRequestUnlock,
}: Props) {
  const [scopeRoot, setScopeRoot] = useState(defaultScopeRoot);
  const availableTaskGroups = useMemo(
    () => filterSelectableTaskGroups(taskGroups, scopeRoot),
    [taskGroups, scopeRoot]
  );
  const [taskGroupId, setTaskGroupId] = useState(defaultTaskGroupId ?? "");
  const effectiveTaskGroupId = availableTaskGroups.some((g) => g.id === taskGroupId)
    ? taskGroupId
    : "";

  const availableTypes = useMemo(() => {
    const filtered = taskTypes.filter(
      (t) => t.scope_root === scopeRoot || t.scope_root === ""
    );
    const seen = new Set<string>();
    const out: TaskTypeSummary[] = [];
    // Prefer project-scoped override when duplicate names exist.
    for (const t of filtered.filter((x) => x.scope_root === scopeRoot)) {
      if (t.name !== "finish" && !seen.has(t.name)) {
        seen.add(t.name);
        out.push(t);
      }
    }
    for (const t of filtered.filter((x) => x.scope_root === "")) {
      if (t.name !== "finish" && !seen.has(t.name)) {
        seen.add(t.name);
        out.push(t);
      }
    }
    return out;
  }, [taskTypes, scopeRoot]);

  const [taskType, setTaskType] = useState(
    defaultTaskType || availableTypes[0]?.name || "general.task"
  );
  const selectedTypeSpec = useMemo(
    () => availableTypes.find((t) => t.name === taskType) ?? availableTypes[0],
    [availableTypes, taskType]
  );

  const [title, setTitle] = useState("");
  const [bodyMD, setBodyMD] = useState("");
  const [fieldValues, setFieldValues] = useState<Record<string, string>>({});
  const [narrowWorkspace, setNarrowWorkspace] = useState("");
  const [requireCompleteApproval, setRequireCompleteApproval] = useState(false);
  const [modelOverride, setModelOverride] = useState("");
  const [effortOverride, setEffortOverride] = useState("");
  const [showAdvanced, setShowAdvanced] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [err, setErr] = useState("");

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!title.trim()) {
      setErr("Task title is required");
      return;
    }
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }

    const fieldsPayload: Record<string, unknown> = {};
    if (selectedTypeSpec?.fields) {
      for (const [k, schema] of Object.entries(selectedTypeSpec.fields)) {
        const raw = (fieldValues[k] ?? "").trim();
        if (!raw) continue;
        if (schema.type === "string[]") {
          fieldsPayload[k] = raw
            .split(",")
            .map((s) => s.trim())
            .filter(Boolean);
        } else if (schema.type === "boolean") {
          fieldsPayload[k] = raw === "true";
        } else if (schema.type === "number") {
          const num = Number(raw);
          if (!Number.isFinite(num)) {
            setErr(`Field "${k}" must be a valid finite number`);
            return;
          }
          fieldsPayload[k] = num;
        } else {
          fieldsPayload[k] = raw;
        }
      }
    }

    const payload = buildCreateTaskPayload({
      type: selectedTypeSpec?.name || taskType,
      title,
      scopeRoot,
      taskGroupId: effectiveTaskGroupId,
      fields: fieldsPayload,
      bodyMD,
      narrowWorkspace,
      requireCompleteApproval,
      modelOverride,
      effortOverride,
    });

    setSubmitting(true);
    setErr("");
    try {
      const env = await vault.signWriteEnvelope(machineId, "create_task", payload);
      const resp = await client.rpc(machineId, "create_task", env);
      if (resp.error) {
        setErr(resp.error.message);
        return;
      }
      onCreated();
      onClose();
    } catch (ex) {
      setErr(ex instanceof Error ? ex.message : "Failed to create task");
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/65 backdrop-blur-xs p-4"
      onClick={onClose}
    >
      <div
        role="dialog"
        aria-label="New Task"
        onClick={(e) => e.stopPropagation()}
        className="w-full max-w-lg rounded-2xl border border-white/[0.1] bg-[#10131B] shadow-2xl overflow-hidden"
      >
        <div className="px-4 py-3 border-b border-white/[0.07] flex items-center justify-between">
          <div className="flex items-center gap-2 text-sm font-semibold text-zinc-100">
            <Plus className="h-4 w-4 text-indigo-400" />
            <span>Dispatch Task</span>
          </div>
          <button
            type="button"
            onClick={onClose}
            className="h-7 w-7 inline-flex items-center justify-center rounded-md text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        <form onSubmit={(e) => void handleSubmit(e)} className="p-4 space-y-3 max-h-[80vh] overflow-y-auto">
          {err && (
            <div className="rounded-lg border border-rose-500/30 bg-rose-950/30 px-3 py-2 text-xs text-rose-200">
              {err}
            </div>
          )}

          <div className="grid grid-cols-2 gap-2.5">
            <label className="space-y-1 text-xs">
              <span className="text-zinc-400">Scope / Project</span>
              <select
                value={scopeRoot}
                onChange={(e) => {
                  setScopeRoot(e.target.value);
                  setTaskGroupId("");
                }}
                className="w-full rounded-lg border border-white/[0.08] bg-[#0B0D12] px-2.5 py-1.5 text-xs text-zinc-100"
              >
                {scopes.map((sc) => (
                  <option key={sc.scope_root || "__global"} value={sc.scope_root}>
                    {sc.scope_root ? sc.name : "Global"}
                  </option>
                ))}
              </select>
            </label>

            <label className="space-y-1 text-xs">
              <span className="text-zinc-400">Task Type</span>
              <select
                value={selectedTypeSpec?.name || taskType}
                onChange={(e) => setTaskType(e.target.value)}
                className="w-full rounded-lg border border-white/[0.08] bg-[#0B0D12] px-2.5 py-1.5 font-mono text-xs text-zinc-100"
              >
                {availableTypes.map((t) => (
                  <option key={t.name} value={t.name}>
                    {t.name}
                  </option>
                ))}
              </select>
            </label>
          </div>

          <label className="block space-y-1 text-xs">
            <span className="text-zinc-400">Task Group (optional)</span>
            <select
              aria-label="Task Group"
              value={effectiveTaskGroupId}
              onChange={(e) => setTaskGroupId(e.target.value)}
              className="w-full rounded-lg border border-white/[0.08] bg-[#0B0D12] px-2.5 py-1.5 text-xs text-zinc-100"
            >
              <option value="">Standalone (None)</option>
              {availableTaskGroups.map((g) => (
                <option key={g.id} value={g.id}>
                  {g.title} ({g.status})
                </option>
              ))}
            </select>
          </label>

          {selectedTypeSpec?.description && (
            <p className="text-[11px] text-zinc-400">{selectedTypeSpec.description}</p>
          )}

          <label className="block space-y-1 text-xs">
            <span className="text-zinc-400">Title *</span>
            <input
              type="text"
              required
              placeholder="Short, clear task title..."
              value={title}
              onChange={(e) => setTitle(e.target.value)}
              className="w-full rounded-lg border border-white/[0.08] bg-[#0B0D12] px-3 py-2 text-xs text-zinc-100 placeholder:text-zinc-500 focus:outline-none focus:border-indigo-400/50"
            />
          </label>

          {/* Dynamic typed fields */}
          {selectedTypeSpec?.fields && Object.keys(selectedTypeSpec.fields).length > 0 && (
            <div className="space-y-2 rounded-xl border border-white/[0.06] bg-white/[0.02] p-3">
              <div className="text-[10.5px] font-medium uppercase tracking-wider text-zinc-500">
                Typed Fields
              </div>
              {Object.entries(selectedTypeSpec.fields).map(([fname, fschema]) => (
                <label key={fname} className="block space-y-1 text-xs">
                  <span className="text-zinc-300 font-mono text-[11px]">
                    {fname}
                    {fschema.required && <span className="text-amber-400 ml-0.5">*</span>}
                    {fschema.description && (
                      <span className="font-sans text-zinc-500 ml-1.5">
                        — {fschema.description}
                      </span>
                    )}
                  </span>
                  {fschema.type === "enum" && fschema.values ? (
                    <select
                      value={fieldValues[fname] ?? String(fschema.default ?? "")}
                      onChange={(e) =>
                        setFieldValues((prev) => ({ ...prev, [fname]: e.target.value }))
                      }
                      className="w-full rounded-lg border border-white/[0.08] bg-[#0B0D12] px-2.5 py-1.5 text-xs text-zinc-100"
                    >
                      <option value="">(default)</option>
                      {fschema.values.map((v) => (
                        <option key={v} value={v}>
                          {v}
                        </option>
                      ))}
                    </select>
                  ) : fschema.type === "boolean" ? (
                    <select
                      value={fieldValues[fname] ?? (fschema.default !== undefined ? String(fschema.default) : "")}
                      onChange={(e) =>
                        setFieldValues((prev) => ({ ...prev, [fname]: e.target.value }))
                      }
                      className="w-full rounded-lg border border-white/[0.08] bg-[#0B0D12] px-2.5 py-1.5 text-xs text-zinc-100"
                    >
                      <option value="">(default)</option>
                      <option value="true">true</option>
                      <option value="false">false</option>
                    </select>
                  ) : (
                    <input
                      type="text"
                      required={Boolean(fschema.required && fschema.default === undefined)}
                      placeholder={
                        fschema.type === "string[]"
                          ? "comma-separated values..."
                          : fschema.default !== undefined
                          ? String(fschema.default)
                          : fschema.type
                      }
                      value={fieldValues[fname] ?? ""}
                      onChange={(e) =>
                        setFieldValues((prev) => ({ ...prev, [fname]: e.target.value }))
                      }
                      className="w-full rounded-lg border border-white/[0.08] bg-[#0B0D12] px-2.5 py-1.5 text-xs text-zinc-100 placeholder:text-zinc-600"
                    />
                  )}
                </label>
              ))}
            </div>
          )}

          <label className="block space-y-1 text-xs">
            <span className="text-zinc-400">Specification (Markdown)</span>
            <textarea
              rows={4}
              placeholder="Context, goals, constraints, acceptance details..."
              value={bodyMD}
              onChange={(e) => setBodyMD(e.target.value)}
              className="w-full rounded-lg border border-white/[0.08] bg-[#0B0D12] px-3 py-2 text-xs text-zinc-100 placeholder:text-zinc-500 focus:outline-none focus:border-indigo-400/50"
            />
          </label>

          <button
            type="button"
            onClick={() => setShowAdvanced((v) => !v)}
            className="text-[11px] text-zinc-400 hover:text-zinc-200 underline"
          >
            {showAdvanced ? "Hide" : "Show"} permission narrowing & runtime override
          </button>

          {showAdvanced && (
            <div className="space-y-2.5 rounded-xl border border-white/[0.06] bg-white/[0.02] p-3">
              <div className="grid grid-cols-2 gap-2">
                <label className="space-y-1 text-xs">
                  <span className="text-zinc-400">Narrow Workspace</span>
                  <select
                    value={narrowWorkspace}
                    onChange={(e) => setNarrowWorkspace(e.target.value)}
                    className="w-full rounded-lg border border-white/[0.08] bg-[#0B0D12] px-2 py-1.5 text-xs text-zinc-100"
                  >
                    <option value="">Inherit Bot Default</option>
                    <option value="none">none</option>
                    <option value="readonly">readonly</option>
                    <option value="worktree">worktree</option>
                  </select>
                </label>
                <label className="space-y-1 text-xs">
                  <span className="text-zinc-400">Effort Override</span>
                  <select
                    value={effortOverride}
                    onChange={(e) => setEffortOverride(e.target.value)}
                    className="w-full rounded-lg border border-white/[0.08] bg-[#0B0D12] px-2 py-1.5 text-xs text-zinc-100"
                  >
                    <option value="">Bot Default</option>
                    <option value="low">low</option>
                    <option value="medium">medium</option>
                    <option value="high">high</option>
                    <option value="xhigh">xhigh</option>
                  </select>
                </label>
              </div>
              <label className="block space-y-1 text-xs">
                <span className="text-zinc-400">Model Override (optional)</span>
                <input
                  type="text"
                  placeholder="e.g. gemini-4-neon"
                  value={modelOverride}
                  onChange={(e) => setModelOverride(e.target.value)}
                  className="w-full rounded-lg border border-white/[0.08] bg-[#0B0D12] px-2.5 py-1.5 font-mono text-xs text-zinc-100"
                />
              </label>
              <label className="flex items-center gap-2 text-xs text-zinc-300">
                <input
                  type="checkbox"
                  checked={requireCompleteApproval}
                  onChange={(e) => setRequireCompleteApproval(e.target.checked)}
                />
                <span>Require Owner approval before completion (Needs You)</span>
              </label>
            </div>
          )}

          <div className="flex justify-end gap-2 pt-2 border-t border-white/[0.06]">
            <button
              type="button"
              onClick={onClose}
              className="h-8 rounded-lg border border-white/[0.08] px-3 text-xs text-zinc-300 hover:bg-white/[0.05]"
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={submitting}
              className="h-8 rounded-lg bg-indigo-600 hover:bg-indigo-500 px-4 text-xs font-medium text-white disabled:opacity-50"
            >
              {submitting ? "Dispatching..." : "Create Task"}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
}
