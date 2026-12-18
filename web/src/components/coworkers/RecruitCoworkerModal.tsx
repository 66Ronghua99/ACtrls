import React, { useMemo, useState } from "react";
import {
  AlertTriangle,
  Cpu,
  LayoutGrid,
  Loader2,
  PenSquare,
  Sparkles,
  UserPlus,
  Wand2,
  X,
} from "lucide-react";
import {
  ActionAIDraftCoworker,
  ActionCreateCoworker,
  type AIDraftCoworkerResponse,
  type CoworkerDetail,
  type CoworkerTemplate,
  type CreateCoworkerRequest,
  type CreateCoworkerResponse,
  type HydraClient,
  type VaultKeyManager,
} from "@hydra/protocol";
import {
  COWORKER_CLI_OPTIONS,
  COWORKER_EFFORT_OPTIONS,
  COWORKER_PERMISSION_OPTIONS,
  DEFAULT_STARTER_TEMPLATES,
  coworkerPermissionBadgeClass,
  dispatchSignedCoworkerAction,
  formatSkillsInput,
  getCoworkerColorToken,
  getCoworkerInitials,
  parseSkillsInput,
  slugifyCoworkerId,
} from "./coworkerUtils.js";

export type RecruitTab = "ai_draft" | "templates" | "custom";

export interface RecruitFormState {
  id: string;
  scopeRoot: string;
  name: string;
  title: string;
  avatar: string;
  color: string;
  description: string;
  cli: string;
  model: string;
  effort: string;
  cliPermission: string;
  skillsText: string;
  soulMd: string;
  memoryMd: string;
}

export function createBlankRecruitForm(defaultScopeRoot = ""): RecruitFormState {
  return {
    id: "",
    scopeRoot: defaultScopeRoot,
    name: "",
    title: "",
    avatar: "",
    color: "accent",
    description: "",
    cli: "agy",
    model: "",
    effort: "medium",
    cliPermission: "default",
    skillsText: "",
    soulMd: "# Mission\n\nDescribe this coworker's expertise, principles, and boundaries.\n",
    memoryMd: "",
  };
}

export function draftToFormState(
  draft: AIDraftCoworkerResponse,
  defaultScopeRoot = ""
): RecruitFormState {
  return {
    id: draft.id || slugifyCoworkerId(draft.name),
    scopeRoot: defaultScopeRoot,
    name: draft.name,
    title: draft.title,
    avatar: draft.avatar ?? "",
    color: draft.color ?? "accent",
    description: draft.description ?? "",
    cli: draft.runtime.cli || "agy",
    model: draft.runtime.model ?? "",
    effort: draft.runtime.effort ?? "",
    cliPermission: draft.permissions.cli_permission || "default",
    skillsText: formatSkillsInput(draft.skills),
    soulMd: draft.soul_md,
    memoryMd: "",
  };
}

export function templateToFormState(
  tpl: CoworkerTemplate,
  defaultScopeRoot = ""
): RecruitFormState {
  return {
    id: tpl.id || slugifyCoworkerId(tpl.name),
    scopeRoot: defaultScopeRoot,
    name: tpl.name,
    title: tpl.title,
    avatar: tpl.avatar ?? "",
    color: tpl.color ?? "accent",
    description: tpl.description,
    cli: tpl.runtime.cli || "agy",
    model: tpl.runtime.model ?? "",
    effort: tpl.runtime.effort ?? "",
    cliPermission: tpl.permissions.cli_permission || "default",
    skillsText: formatSkillsInput(tpl.skills),
    soulMd: tpl.soul_md,
    memoryMd: "",
  };
}

export function mergeStarterTemplates(
  serverTemplates?: ReadonlyArray<CoworkerTemplate>
): CoworkerTemplate[] {
  if (serverTemplates && serverTemplates.length > 0) {
    return [...serverTemplates];
  }
  return [...DEFAULT_STARTER_TEMPLATES];
}

export function filterTemplatesByCategory(
  templates: ReadonlyArray<CoworkerTemplate>,
  category: string
): CoworkerTemplate[] {
  if (!category || category === "All") return [...templates];
  return templates.filter((t) => t.category === category);
}

export function sanitizeSlugInputWhileTyping(raw: string): string {
  return raw
    .toLowerCase()
    .replace(/[^a-z0-9-]+/g, "-")
    .slice(0, 48);
}

export function applyRecruitNameChange(
  prev: RecruitFormState,
  nextName: string,
  idTouched: boolean
): RecruitFormState {
  return {
    ...prev,
    name: nextName,
    id: idTouched ? prev.id : slugifyCoworkerId(nextName),
  };
}

export function buildCreateCoworkerPayload(
  form: RecruitFormState
): CreateCoworkerRequest {
  const effectiveId = slugifyCoworkerId(form.id) || slugifyCoworkerId(form.name);
  return {
    id: effectiveId,
    scope_root: form.scopeRoot.trim() || undefined,
    name: form.name.trim(),
    title: form.title.trim(),
    avatar: form.avatar.trim() || undefined,
    color: form.color.trim() || undefined,
    description: form.description.trim() || undefined,
    runtime: {
      cli: form.cli.trim() || "agy",
      model: form.model.trim() || undefined,
      effort: form.effort.trim() || undefined,
    },
    permissions: {
      cli_permission: form.cliPermission || "default",
    },
    skills: parseSkillsInput(form.skillsText),
    soul_md: form.soulMd,
    memory_md: form.memoryMd.trim() ? form.memoryMd : undefined,
  };
}

export interface RecruitCoworkerModalProps {
  client: HydraClient;
  vault: VaultKeyManager;
  machineId: string;
  templates?: ReadonlyArray<CoworkerTemplate>;
  defaultScopeRoot?: string;
  initialTab?: RecruitTab;
  onClose: () => void;
  onCreated: (detail: CoworkerDetail) => void;
  onRequestUnlock: () => void;
}

export function RecruitCoworkerModal({
  client,
  vault,
  machineId,
  templates,
  defaultScopeRoot = "",
  initialTab = "ai_draft",
  onClose,
  onCreated,
  onRequestUnlock,
}: RecruitCoworkerModalProps) {
  const [tab, setTab] = useState<RecruitTab>(initialTab);
  const [prompt, setPrompt] = useState("");
  const [draftCli, setDraftCli] = useState("agy");
  const [draftModel, setDraftModel] = useState("");
  const [drafting, setDrafting] = useState(false);
  const [hasDraftPreview, setHasDraftPreview] = useState(false);
  const [selectedCategory, setSelectedCategory] = useState("All");
  const [form, setForm] = useState<RecruitFormState>(() =>
    createBlankRecruitForm(defaultScopeRoot)
  );
  const [idTouched, setIdTouched] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState("");

  const allTemplates = useMemo(() => mergeStarterTemplates(templates), [templates]);
  const categories = useMemo(() => {
    const set = new Set<string>(["All"]);
    for (const tpl of allTemplates) {
      if (tpl.category) set.add(tpl.category);
    }
    return Array.from(set);
  }, [allTemplates]);

  const visibleTemplates = useMemo(
    () => filterTemplatesByCategory(allTemplates, selectedCategory),
    [allTemplates, selectedCategory]
  );

  const handleGenerateDraft = async () => {
    if (!prompt.trim()) {
      setError("Describe the coworker you want to recruit first.");
      return;
    }
    setDrafting(true);
    setError("");
    const res = await dispatchSignedCoworkerAction<AIDraftCoworkerResponse>({
      client,
      vault,
      machineId,
      action: ActionAIDraftCoworker,
      payload: {
        prompt: prompt.trim(),
        cli: draftCli || undefined,
        model: draftModel.trim() || undefined,
      },
      onRequestUnlock,
    });
    setDrafting(false);
    if (res.locked) return;
    if (!res.ok || !res.payload) {
      setError(res.error ?? "AI draft failed");
      return;
    }
    setForm(draftToFormState(res.payload, defaultScopeRoot));
    setIdTouched(false);
    setHasDraftPreview(true);
  };

  const handleSelectTemplate = (tpl: CoworkerTemplate) => {
    setForm(templateToFormState(tpl, defaultScopeRoot));
    setIdTouched(false);
    setError("");
    setTab("custom");
  };

  const handleCreate = async () => {
    const payload = buildCreateCoworkerPayload(form);
    if (!payload.id || !payload.name) {
      setError("Both Coworker ID and Name are required.");
      return;
    }
    if (!payload.title) {
      setError("Title is required.");
      return;
    }
    setSubmitting(true);
    setError("");
    const res = await dispatchSignedCoworkerAction<CreateCoworkerResponse>({
      client,
      vault,
      machineId,
      action: ActionCreateCoworker,
      payload,
      onRequestUnlock,
    });
    setSubmitting(false);
    if (res.locked) return;
    if (!res.ok) {
      setError(res.error ?? "Failed to create coworker");
      return;
    }
    if (res.payload?.coworker) {
      onCreated(res.payload.coworker);
    }
    onClose();
  };

  const showEditableForm = tab === "custom" || (tab === "ai_draft" && hasDraftPreview);

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-overlay backdrop-blur-xs p-4"
      onClick={onClose}
    >
      <div
        role="dialog"
        aria-label="Recruit Coworker"
        onClick={(e) => e.stopPropagation()}
        className="w-full max-w-3xl max-h-[88vh] rounded-2xl border border-line bg-surface shadow-2xl flex flex-col overflow-hidden"
      >
        {/* Header */}
        <div className="px-4 py-3 border-b border-line-subtle bg-surface-subtle flex items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <UserPlus className="h-4 w-4 text-accent-text" />
            <h2 className="text-sm font-semibold text-fg">Recruit Coworker</h2>
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label="Close recruit modal"
            className="h-7 w-7 inline-flex items-center justify-center rounded-md text-fg-muted hover:bg-hover hover:text-fg"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        {/* 3 Creation Tabs */}
        <div className="px-4 pt-3 pb-2 border-b border-line-subtle flex flex-wrap items-center gap-1.5">
          {(
            [
              { id: "ai_draft", label: "AI Draft", icon: Wand2 },
              { id: "templates", label: "Starter Templates", icon: LayoutGrid },
              { id: "custom", label: "Custom Form", icon: PenSquare },
            ] as const
          ).map((item) => {
            const Icon = item.icon;
            const active = tab === item.id;
            return (
              <button
                key={item.id}
                type="button"
                onClick={() => {
                  setTab(item.id);
                  setError("");
                }}
                className={`inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium transition ${
                  active
                    ? "border-accent-line bg-accent-subtle text-accent-text"
                    : "border-line-subtle bg-surface-subtle text-fg-muted hover:text-fg hover:bg-hover"
                }`}
              >
                <Icon className="h-3.5 w-3.5" />
                <span>{item.label}</span>
              </button>
            );
          })}
        </div>

        {/* Body */}
        <div className="flex-1 overflow-y-auto p-4 flex flex-col gap-4">
          {error && (
            <div
              role="alert"
              className="rounded-lg border border-danger-line bg-danger-subtle px-3 py-2 text-xs text-danger flex items-start gap-2"
            >
              <AlertTriangle className="h-3.5 w-3.5 shrink-0 mt-0.5" />
              <span>{error}</span>
            </div>
          )}

          {/* Tab 1: AI Draft */}
          {tab === "ai_draft" && (
            <div className="rounded-xl border border-line bg-canvas p-3.5 flex flex-col gap-3">
              <div className="flex items-start gap-2">
                <Sparkles className="h-4 w-4 text-accent-text shrink-0 mt-0.5" />
                <div>
                  <h3 className="text-xs font-semibold text-fg">
                    Describe the teammate you need
                  </h3>
                  <p className="text-[11px] text-fg-muted mt-0.5">
                    Hydra will draft a structured <code className="font-mono">coworker.yaml</code> and <code className="font-mono">SOUL.md</code> blueprint that you can refine before saving.
                  </p>
                </div>
              </div>

              <textarea
                aria-label="AI draft prompt"
                value={prompt}
                onChange={(e) => setPrompt(e.target.value)}
                rows={3}
                placeholder="e.g. Recruit a senior Go & React reviewer who checks security boundaries, race conditions, and keeps diffs minimal."
                className="w-full rounded-lg border border-line bg-input p-2.5 text-xs text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent-line resize-y"
              />

              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex flex-wrap items-center gap-2">
                  <select
                    aria-label="Draft CLI"
                    value={draftCli}
                    onChange={(e) => setDraftCli(e.target.value)}
                    className="rounded-lg border border-line bg-input px-2 py-1 text-xs text-fg focus:outline-none focus:border-accent-line"
                  >
                    {COWORKER_CLI_OPTIONS.map((cli) => (
                      <option key={cli} value={cli}>
                        {cli}
                      </option>
                    ))}
                  </select>
                  <input
                    type="text"
                    value={draftModel}
                    onChange={(e) => setDraftModel(e.target.value)}
                    placeholder="Optional model"
                    className="rounded-lg border border-line bg-input px-2.5 py-1 text-xs text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent-line w-40"
                  />
                </div>

                <button
                  type="button"
                  disabled={drafting}
                  onClick={() => void handleGenerateDraft()}
                  className="inline-flex items-center gap-1.5 rounded-lg bg-accent hover:bg-accent-hover px-3 py-1.5 text-xs font-medium text-accent-fg disabled:opacity-50 transition"
                >
                  {drafting ? (
                    <Loader2 className="h-3.5 w-3.5 animate-spin" />
                  ) : (
                    <Wand2 className="h-3.5 w-3.5" />
                  )}
                  <span>{hasDraftPreview ? "Regenerate Draft" : "Generate Draft"}</span>
                </button>
              </div>
            </div>
          )}

          {/* Tab 2: Starter Templates */}
          {tab === "templates" && (
            <div className="flex flex-col gap-3">
              <div className="flex flex-wrap items-center gap-1.5">
                {categories.map((cat) => {
                  const active = selectedCategory === cat;
                  return (
                    <button
                      key={cat}
                      type="button"
                      onClick={() => setSelectedCategory(cat)}
                      className={`rounded-full border px-2.5 py-1 text-[11px] font-medium transition ${
                        active
                          ? "border-accent-line bg-accent-subtle text-accent-text"
                          : "border-line-subtle bg-surface-subtle text-fg-muted hover:text-fg"
                      }`}
                    >
                      {cat}
                    </button>
                  );
                })}
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                {visibleTemplates.map((tpl) => {
                  const token = getCoworkerColorToken(tpl.color, tpl.id);
                  return (
                    <button
                      key={tpl.id}
                      type="button"
                      data-testid={`starter-template-${tpl.id}`}
                      onClick={() => handleSelectTemplate(tpl)}
                      className="text-left rounded-xl border border-line bg-canvas hover:border-accent-line hover:bg-hover p-3.5 flex flex-col gap-2 transition"
                    >
                      <div className="flex items-start gap-2.5">
                        <div
                          className={`h-8 w-8 rounded-lg border flex items-center justify-center text-sm shrink-0 ${token.avatar}`}
                        >
                          {tpl.avatar || getCoworkerInitials(tpl.name, tpl.id)}
                        </div>
                        <div className="min-w-0 flex-1">
                          <div className="flex items-center justify-between gap-2">
                            <span className="text-xs font-semibold text-fg truncate">
                              {tpl.name}
                            </span>
                            <span className="rounded-md border border-line-subtle bg-surface-subtle px-1.5 py-0.5 text-[10px] text-fg-muted shrink-0">
                              {tpl.category}
                            </span>
                          </div>
                          <p className="text-[11px] text-fg-secondary truncate">
                            {tpl.title}
                          </p>
                        </div>
                      </div>

                      <p className="text-[11px] text-fg-muted line-clamp-2 leading-relaxed">
                        {tpl.description}
                      </p>

                      <div className="flex flex-wrap items-center gap-1.5 pt-0.5">
                        <span className="inline-flex items-center gap-1 rounded-md border border-line bg-elevated px-1.5 py-0.5 font-mono text-[10px] text-fg-secondary">
                          <Cpu className="h-2.5 w-2.5 text-fg-muted" />
                          {tpl.runtime.cli}
                        </span>
                        <span
                          className={`rounded-md border px-1.5 py-0.5 text-[10px] font-medium ${coworkerPermissionBadgeClass(
                            tpl.permissions.cli_permission
                          )}`}
                        >
                          {tpl.permissions.cli_permission}
                        </span>
                        {(tpl.skills ?? []).slice(0, 3).map((s) => (
                          <span
                            key={s}
                            className="rounded-full border border-line-subtle bg-surface px-1.5 py-0.5 text-[10px] text-fg-muted"
                          >
                            {s}
                          </span>
                        ))}
                      </div>
                    </button>
                  );
                })}
              </div>
            </div>
          )}

          {/* Editable Blueprint Form (Custom tab or AI Draft preview) */}
          {showEditableForm && (
            <div className="rounded-xl border border-line bg-canvas p-3.5 flex flex-col gap-3">
              <div className="text-xs font-semibold text-fg">
                {tab === "ai_draft" ? "Editable AI Draft Blueprint" : "Coworker Blueprint"}
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <label className="flex flex-col gap-1">
                  <span className="text-[11px] font-medium text-fg-secondary">Name</span>
                  <input
                    type="text"
                    value={form.name}
                    onChange={(e) => {
                      const nextName = e.target.value;
                      setForm((prev) =>
                        applyRecruitNameChange(prev, nextName, idTouched)
                      );
                    }}
                    placeholder="e.g. Staff Engineer"
                    className="rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent-line"
                  />
                </label>

                <label className="flex flex-col gap-1">
                  <span className="text-[11px] font-medium text-fg-secondary">
                    Slug ID
                  </span>
                  <input
                    type="text"
                    value={form.id}
                    onChange={(e) => {
                      setIdTouched(true);
                      setForm((prev) => ({
                        ...prev,
                        id: sanitizeSlugInputWhileTyping(e.target.value),
                      }));
                    }}
                    onBlur={() =>
                      setForm((prev) => ({
                        ...prev,
                        id: slugifyCoworkerId(prev.id),
                      }))
                    }
                    placeholder="staff-engineer"
                    className="rounded-lg border border-line bg-input px-2.5 py-1.5 font-mono text-xs text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent-line"
                  />
                </label>

                <label className="flex flex-col gap-1">
                  <span className="text-[11px] font-medium text-fg-secondary">Title</span>
                  <input
                    type="text"
                    value={form.title}
                    onChange={(e) =>
                      setForm((prev) => ({ ...prev, title: e.target.value }))
                    }
                    placeholder="Architecture & Full-Stack Builder"
                    className="rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent-line"
                  />
                </label>

                <label className="flex flex-col gap-1">
                  <span className="text-[11px] font-medium text-fg-secondary">
                    Avatar (emoji or 2 letters)
                  </span>
                  <input
                    type="text"
                    value={form.avatar}
                    onChange={(e) =>
                      setForm((prev) => ({ ...prev, avatar: e.target.value }))
                    }
                    placeholder="🛠️"
                    className="rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent-line"
                  />
                </label>

                <label className="flex flex-col gap-1 sm:col-span-2">
                  <span className="text-[11px] font-medium text-fg-secondary">
                    Description
                  </span>
                  <input
                    type="text"
                    value={form.description}
                    onChange={(e) =>
                      setForm((prev) => ({ ...prev, description: e.target.value }))
                    }
                    placeholder="Short description shown on the roster card"
                    className="rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent-line"
                  />
                </label>

                <label className="flex flex-col gap-1">
                  <span className="text-[11px] font-medium text-fg-secondary">
                    Runtime CLI
                  </span>
                  <select
                    value={form.cli}
                    onChange={(e) =>
                      setForm((prev) => ({ ...prev, cli: e.target.value }))
                    }
                    className="rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg focus:outline-none focus:border-accent-line"
                  >
                    {COWORKER_CLI_OPTIONS.map((cli) => (
                      <option key={cli} value={cli}>
                        {cli}
                      </option>
                    ))}
                  </select>
                </label>

                <label className="flex flex-col gap-1">
                  <span className="text-[11px] font-medium text-fg-secondary">
                    CLI Permission
                  </span>
                  <select
                    value={form.cliPermission}
                    onChange={(e) =>
                      setForm((prev) => ({ ...prev, cliPermission: e.target.value }))
                    }
                    className="rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg focus:outline-none focus:border-accent-line"
                  >
                    {COWORKER_PERMISSION_OPTIONS.map((perm) => (
                      <option key={perm} value={perm}>
                        {perm}
                      </option>
                    ))}
                  </select>
                </label>

                <label className="flex flex-col gap-1">
                  <span className="text-[11px] font-medium text-fg-secondary">
                    Model (optional)
                  </span>
                  <input
                    type="text"
                    value={form.model}
                    onChange={(e) =>
                      setForm((prev) => ({ ...prev, model: e.target.value }))
                    }
                    placeholder="gemini-4-neon"
                    className="rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent-line"
                  />
                </label>

                <label className="flex flex-col gap-1">
                  <span className="text-[11px] font-medium text-fg-secondary">
                    Effort
                  </span>
                  <select
                    value={form.effort}
                    onChange={(e) =>
                      setForm((prev) => ({ ...prev, effort: e.target.value }))
                    }
                    className="rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg focus:outline-none focus:border-accent-line"
                  >
                    {COWORKER_EFFORT_OPTIONS.map((eff) => (
                      <option key={eff || "default"} value={eff}>
                        {eff || "Default"}
                      </option>
                    ))}
                  </select>
                </label>

                <label className="flex flex-col gap-1 sm:col-span-2">
                  <span className="text-[11px] font-medium text-fg-secondary">
                    Skills (comma-separated)
                  </span>
                  <input
                    type="text"
                    value={form.skillsText}
                    onChange={(e) =>
                      setForm((prev) => ({ ...prev, skillsText: e.target.value }))
                    }
                    placeholder="architecture, testing, security"
                    className="rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent-line"
                  />
                </label>

                <label className="flex flex-col gap-1 sm:col-span-2">
                  <span className="text-[11px] font-medium text-fg-secondary">
                    SOUL.md
                  </span>
                  <textarea
                    aria-label="SOUL.md content"
                    value={form.soulMd}
                    onChange={(e) =>
                      setForm((prev) => ({ ...prev, soulMd: e.target.value }))
                    }
                    rows={7}
                    className="w-full rounded-lg border border-line bg-input p-2.5 font-mono text-xs text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent-line resize-y"
                  />
                </label>
              </div>
            </div>
          )}
        </div>

        {/* Footer */}
        <div className="px-4 py-3 border-t border-line-subtle bg-surface-subtle flex items-center justify-between gap-2">
          <span className="text-[11px] text-fg-muted">
            {form.scopeRoot ? `Repo-local: ${form.scopeRoot}` : "Scope: Global (~/.hydra/coworkers)"}
          </span>

          <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={onClose}
              className="rounded-lg border border-line bg-surface px-3 py-1.5 text-xs font-medium text-fg-secondary hover:bg-hover transition"
            >
              Cancel
            </button>
            {showEditableForm && (
              <button
                type="button"
                disabled={submitting}
                onClick={() => void handleCreate()}
                className="inline-flex items-center gap-1.5 rounded-lg bg-accent hover:bg-accent-hover px-3.5 py-1.5 text-xs font-medium text-accent-fg disabled:opacity-50 transition"
              >
                {submitting ? (
                  <Loader2 className="h-3.5 w-3.5 animate-spin" />
                ) : (
                  <UserPlus className="h-3.5 w-3.5" />
                )}
                <span>Save Coworker</span>
              </button>
            )}
          </div>
        </div>
      </div>
    </div>
  );
}
