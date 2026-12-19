import React, { useMemo, useState } from "react";
import { Plus, X } from "lucide-react";
import type {
  HydraClient,
  ProjectScopeSummary,
  TaskGroupSummary,
  TaskTypeSummary,
  VaultKeyManager,
} from "@hydra/protocol";
import { useTranslation } from "../i18n/index.js";
import { formatTaskGroupStatus } from "./tasks/tasksUtils.js";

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
  client: HydraClient;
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
  const { t, locale } = useTranslation();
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
      setErr(t("tasks.newModal.titleRequired"));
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
            setErr(t("tasks.newModal.invalidNumber", { field: k }));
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
      setErr(ex instanceof Error ? ex.message : t("tasks.newModal.createFailed"));
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-overlay backdrop-blur-xs p-4"
      onClick={onClose}
    >
      <div
        role="dialog"
        aria-label={t("tasks.newModal.dialogAria")}
        onClick={(e) => e.stopPropagation()}
        className="w-full max-w-lg rounded-2xl border border-line bg-surface shadow-2xl overflow-hidden"
      >
        <div className="px-4 py-3 border-b border-line-subtle flex items-center justify-between">
          <div className="flex items-center gap-2 text-sm font-semibold text-fg">
            <Plus className="h-4 w-4 text-accent-text" />
            <span>{t("tasks.newModal.heading")}</span>
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label={t("common.close")}
            className="h-7 w-7 inline-flex items-center justify-center rounded-md text-fg-muted hover:bg-hover hover:text-fg"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        <form onSubmit={(e) => void handleSubmit(e)} className="p-4 space-y-3 max-h-[80vh] overflow-y-auto">
          {err && (
            <div className="rounded-lg border border-danger-line bg-danger-subtle px-3 py-2 text-xs text-danger">
              {err}
            </div>
          )}

          <div className="grid grid-cols-2 gap-2.5">
            <label className="space-y-1 text-xs">
              <span className="text-fg-muted">{t("tasks.newModal.scopeProject")}</span>
              <select
                value={scopeRoot}
                onChange={(e) => {
                  setScopeRoot(e.target.value);
                  setTaskGroupId("");
                }}
                className="w-full rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg"
              >
                {scopes.map((sc) => (
                  <option key={sc.scope_root || "__global"} value={sc.scope_root}>
                    {sc.scope_root ? sc.name : t("common.global")}
                  </option>
                ))}
              </select>
            </label>

            <label className="space-y-1 text-xs">
              <span className="text-fg-muted">{t("tasks.newModal.taskType")}</span>
              <select
                value={selectedTypeSpec?.name || taskType}
                onChange={(e) => setTaskType(e.target.value)}
                className="w-full rounded-lg border border-line bg-input px-2.5 py-1.5 font-mono text-xs text-fg"
              >
                {availableTypes.map((tItem) => (
                  <option key={tItem.name} value={tItem.name}>
                    {tItem.name}
                  </option>
                ))}
              </select>
            </label>
          </div>

          <label className="block space-y-1 text-xs">
            <span className="text-fg-muted">{t("tasks.newModal.taskGroupOptional")}</span>
            <select
              aria-label={t("tasks.newModal.taskGroupAria")}
              value={effectiveTaskGroupId}
              onChange={(e) => setTaskGroupId(e.target.value)}
              className="w-full rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg"
            >
              <option value="">{t("tasks.newModal.standaloneNone")}</option>
              {availableTaskGroups.map((g) => (
                <option key={g.id} value={g.id}>
                  {g.title} ({formatTaskGroupStatus(g.status, locale)})
                </option>
              ))}
            </select>
          </label>

          {selectedTypeSpec?.description && (
            <p className="text-[11px] text-fg-muted">{selectedTypeSpec.description}</p>
          )}

          <label className="block space-y-1 text-xs">
            <span className="text-fg-muted">{t("tasks.newModal.titleLabel")}</span>
            <input
              type="text"
              required
              placeholder={t("tasks.newModal.titlePlaceholder")}
              value={title}
              onChange={(e) => setTitle(e.target.value)}
              className="w-full rounded-lg border border-line bg-input px-3 py-2 text-xs text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent-line"
            />
          </label>

          {/* Dynamic typed fields */}
          {selectedTypeSpec?.fields && Object.keys(selectedTypeSpec.fields).length > 0 && (
            <div className="space-y-2 rounded-xl border border-line-subtle bg-surface-subtle p-3">
              <div className="text-[10.5px] font-medium uppercase tracking-wider text-fg-muted">
                {t("tasks.newModal.typedFields")}
              </div>
              {Object.entries(selectedTypeSpec.fields).map(([fname, fschema]) => (
                <label key={fname} className="block space-y-1 text-xs">
                  <span className="text-fg-secondary font-mono text-[11px]">
                    {fname}
                    {fschema.required && <span className="text-warning ml-0.5">*</span>}
                    {fschema.description && (
                      <span className="font-sans text-fg-muted ml-1.5">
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
                      className="w-full rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg"
                    >
                      <option value="">{t("tasks.newModal.defaultOption")}</option>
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
                      className="w-full rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg"
                    >
                      <option value="">{t("tasks.newModal.defaultOption")}</option>
                      <option value="true">true</option>
                      <option value="false">false</option>
                    </select>
                  ) : (
                    <input
                      type="text"
                      required={Boolean(fschema.required && fschema.default === undefined)}
                      placeholder={
                        fschema.type === "string[]"
                          ? t("tasks.newModal.commaSeparatedPlaceholder")
                          : fschema.default !== undefined
                          ? String(fschema.default)
                          : fschema.type
                      }
                      value={fieldValues[fname] ?? ""}
                      onChange={(e) =>
                        setFieldValues((prev) => ({ ...prev, [fname]: e.target.value }))
                      }
                      className="w-full rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg placeholder:text-fg-faint"
                    />
                  )}
                </label>
              ))}
            </div>
          )}

          <label className="block space-y-1 text-xs">
            <span className="text-fg-muted">{t("tasks.newModal.specLabel")}</span>
            <textarea
              rows={4}
              placeholder={t("tasks.newModal.specPlaceholder")}
              value={bodyMD}
              onChange={(e) => setBodyMD(e.target.value)}
              className="w-full rounded-lg border border-line bg-input px-3 py-2 text-xs text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent-line"
            />
          </label>

          <button
            type="button"
            onClick={() => setShowAdvanced((v) => !v)}
            className="text-[11px] text-fg-muted hover:text-fg underline"
          >
            {showAdvanced ? t("tasks.newModal.hideAdvanced") : t("tasks.newModal.showAdvanced")}
          </button>

          {showAdvanced && (
            <div className="space-y-2.5 rounded-xl border border-line-subtle bg-surface-subtle p-3">
              <div className="grid grid-cols-2 gap-2">
                <label className="space-y-1 text-xs">
                  <span className="text-fg-muted">{t("tasks.newModal.narrowWorkspace")}</span>
                  <select
                    value={narrowWorkspace}
                    onChange={(e) => setNarrowWorkspace(e.target.value)}
                    className="w-full rounded-lg border border-line bg-input px-2 py-1.5 text-xs text-fg"
                  >
                    <option value="">{t("tasks.newModal.inheritBotDefault")}</option>
                    <option value="none">none</option>
                    <option value="readonly">readonly</option>
                    <option value="worktree">worktree</option>
                  </select>
                </label>
                <label className="space-y-1 text-xs">
                  <span className="text-fg-muted">{t("tasks.newModal.effortOverride")}</span>
                  <select
                    value={effortOverride}
                    onChange={(e) => setEffortOverride(e.target.value)}
                    className="w-full rounded-lg border border-line bg-input px-2 py-1.5 text-xs text-fg"
                  >
                    <option value="">{t("tasks.newModal.botDefault")}</option>
                    <option value="low">low</option>
                    <option value="medium">medium</option>
                    <option value="high">high</option>
                    <option value="xhigh">xhigh</option>
                  </select>
                </label>
              </div>
              <label className="block space-y-1 text-xs">
                <span className="text-fg-muted">{t("tasks.newModal.modelOverride")}</span>
                <input
                  type="text"
                  placeholder={t("tasks.newModal.modelPlaceholder")}
                  value={modelOverride}
                  onChange={(e) => setModelOverride(e.target.value)}
                  className="w-full rounded-lg border border-line bg-input px-2.5 py-1.5 font-mono text-xs text-fg placeholder:text-fg-faint"
                />
              </label>
              <label className="flex items-center gap-2 text-xs text-fg-secondary">
                <input
                  type="checkbox"
                  checked={requireCompleteApproval}
                  onChange={(e) => setRequireCompleteApproval(e.target.checked)}
                />
                <span>{t("tasks.newModal.requireApproval")}</span>
              </label>
            </div>
          )}

          <div className="flex justify-end gap-2 pt-2 border-t border-line-subtle">
            <button
              type="button"
              onClick={onClose}
              className="h-8 rounded-lg border border-line px-3 text-xs text-fg-secondary hover:bg-hover"
            >
              {t("common.cancel")}
            </button>
            <button
              type="submit"
              disabled={submitting}
              className="h-8 rounded-lg bg-accent hover:bg-accent-hover px-4 text-xs font-medium text-accent-fg disabled:opacity-50"
            >
              {submitting ? t("tasks.newModal.dispatching") : t("tasks.newModal.createTask")}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
}
