import React, { useEffect, useRef, useState } from "react";
import {
  AlertTriangle,
  BookOpen,
  CheckCircle2,
  Eye,
  FileEdit,
  Loader2,
  RefreshCw,
  Save,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
  Trash2,
  X,
} from "lucide-react";
import {
  ActionDeleteCoworker,
  ActionTrustCoworker,
  ActionUpdateCoworker,
  type CoworkerDetail,
  type CoworkerSummary,
  type DeleteCoworkerResponse,
  type HydraClient,
  type TrustCoworkerRequest,
  type TrustCoworkerResponse,
  type UpdateCoworkerRequest,
  type UpdateCoworkerResponse,
  type VaultKeyManager,
} from "@hydra/protocol";
import { MarkdownContent } from "../MarkdownContent.js";
import {
  COWORKER_CLI_OPTIONS,
  COWORKER_EFFORT_OPTIONS,
  COWORKER_PERMISSION_OPTIONS,
  coworkerPermissionBadgeClass,
  dispatchSignedCoworkerAction,
  formatCoworkerScopeLabel,
  formatSkillsInput,
  getCoworkerColorToken,
  getCoworkerInitials,
  parseSkillsInput,
} from "./coworkerUtils.js";
import { useTranslation } from "../../i18n/index.js";

export interface CoworkerEditorFields {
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

export function buildUpdateCoworkerPayload(
  summary: Pick<CoworkerSummary, "id" | "scope_root">,
  fields: CoworkerEditorFields
): UpdateCoworkerRequest {
  return {
    id: summary.id,
    scope_root: summary.scope_root || undefined,
    name: fields.name.trim(),
    title: fields.title.trim(),
    avatar: fields.avatar.trim() || undefined,
    color: fields.color.trim() || undefined,
    description: fields.description.trim(),
    runtime: {
      cli: fields.cli.trim(),
      model: fields.model.trim() || undefined,
      effort: fields.effort.trim() || undefined,
    },
    permissions: {
      cli_permission: fields.cliPermission,
    },
    skills: parseSkillsInput(fields.skillsText),
    soul_md: fields.soulMd,
    memory_md: fields.memoryMd,
  };
}

export function buildTrustCoworkerPayload(
  summary: Pick<CoworkerSummary, "id" | "scope_root" | "config_hash">
): TrustCoworkerRequest {
  return {
    id: summary.id,
    scope_root: summary.scope_root,
    config_hash: summary.config_hash,
    trusted: true,
  };
}

export function canSaveCoworkerProfile(state: {
  loading: boolean;
  saving: boolean;
  detailLoaded: boolean;
}): boolean {
  return !state.loading && !state.saving && state.detailLoaded;
}

export function resolveTrustPreviewSoul(
  loadedSoulMd: string,
  soulPreview?: string
): string {
  return loadedSoulMd || soulPreview || "(empty SOUL.md)";
}

function initFieldsFromSummary(
  summary: CoworkerSummary,
  detail?: CoworkerDetail | null
): CoworkerEditorFields {
  return {
    name: summary.name,
    title: summary.title,
    avatar: summary.avatar ?? "",
    color: summary.color ?? "",
    description: summary.description ?? "",
    cli: summary.runtime.cli || "agy",
    model: summary.runtime.model ?? "",
    effort: summary.runtime.effort ?? "",
    cliPermission: summary.permissions.cli_permission || "default",
    skillsText: formatSkillsInput(summary.skills),
    soulMd: detail?.soul_md ?? summary.soul_preview ?? "",
    memoryMd: detail?.memory_md ?? "",
  };
}

export interface CoworkerProfileDrawerProps {
  client: HydraClient;
  vault: VaultKeyManager;
  machineId: string;
  coworker: CoworkerSummary;
  initialDetail?: CoworkerDetail | null;
  onClose: () => void;
  onUpdated: (detail: CoworkerDetail) => void;
  onDeleted: (coworkerId: string, scopeRoot: string) => void;
  onTrusted?: (summary: CoworkerSummary) => void;
  onRequestUnlock: () => void;
}

export function CoworkerProfileDrawer({
  client,
  vault,
  machineId,
  coworker,
  initialDetail,
  onClose,
  onUpdated,
  onDeleted,
  onTrusted,
  onRequestUnlock,
}: CoworkerProfileDrawerProps) {
  const { t, locale } = useTranslation();
  const [summary, setSummary] = useState<CoworkerSummary>(
    initialDetail?.summary ?? coworker
  );
  const [fields, setFields] = useState<CoworkerEditorFields>(() =>
    initFieldsFromSummary(initialDetail?.summary ?? coworker, initialDetail)
  );
  const [loadedSoulMd, setLoadedSoulMd] = useState<string>(
    initialDetail?.soul_md ?? ""
  );
  const [detailLoaded, setDetailLoaded] = useState<boolean>(Boolean(initialDetail));
  const [loading, setLoading] = useState(!initialDetail);
  const [reloadSeq, setReloadSeq] = useState(0);
  const [saving, setSaving] = useState(false);
  const [trusting, setTrusting] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [activeDoc, setActiveDoc] = useState<"soul" | "memory">("soul");
  const [docMode, setDocMode] = useState<"edit" | "preview">("edit");
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");

  const coworkerRef = useRef(coworker);
  coworkerRef.current = coworker;
  const initialDetailRef = useRef(initialDetail);
  initialDetailRef.current = initialDetail;
  const lastReloadSeqRef = useRef(0);

  const coworkerId = coworker.id;
  const coworkerScopeRoot = coworker.scope_root;

  useEffect(() => {
    let alive = true;
    const isManualRetry = reloadSeq !== lastReloadSeqRef.current;
    lastReloadSeqRef.current = reloadSeq;
    const targetSummary = coworkerRef.current;
    const matchingDetail =
      !isManualRetry &&
      initialDetailRef.current &&
      initialDetailRef.current.summary.id === coworkerId &&
      initialDetailRef.current.summary.scope_root === coworkerScopeRoot
        ? initialDetailRef.current
        : null;

    setSummary(matchingDetail?.summary ?? targetSummary);
    setFields(
      initFieldsFromSummary(matchingDetail?.summary ?? targetSummary, matchingDetail)
    );
    setLoadedSoulMd(matchingDetail?.soul_md ?? "");
    setDetailLoaded(Boolean(matchingDetail));
    setConfirmDelete(false);
    setError("");
    setNotice("");

    if (matchingDetail) {
      setLoading(false);
      return;
    }

    setLoading(true);
    void client
      .getCoworker(machineId, {
        id: coworkerId,
        scope_root: coworkerScopeRoot || undefined,
      })
      .then((resp) => {
        if (!alive) return;
        if (resp.error) {
          setDetailLoaded(false);
          setError(resp.error.message);
          return;
        }
        if (resp.payload?.coworker) {
          const detail = resp.payload.coworker;
          setSummary(detail.summary);
          setFields(initFieldsFromSummary(detail.summary, detail));
          setLoadedSoulMd(detail.soul_md);
          setDetailLoaded(true);
          return;
        }
        setDetailLoaded(false);
        setError(t("profile.errLoad"));
      })
      .catch((e) => {
        if (alive) {
          setDetailLoaded(false);
          setError(e instanceof Error ? e.message : t("profile.errLoad"));
        }
      })
      .finally(() => {
        if (alive) setLoading(false);
      });

    return () => {
      alive = false;
    };
  }, [client, machineId, coworkerId, coworkerScopeRoot, reloadSeq, t]);

  const colorToken = getCoworkerColorToken(fields.color || summary.color, summary.id);
  const needsTrust = summary.trust_status !== "trusted" && Boolean(summary.scope_root);
  const parsedSkills = parseSkillsInput(fields.skillsText);
  const saveAllowed = canSaveCoworkerProfile({ loading, saving, detailLoaded });

  const handleSave = async () => {
    if (!detailLoaded) return;
    if (!fields.name.trim()) {
      setError(t("profile.errNameRequired"));
      return;
    }
    setSaving(true);
    setError("");
    setNotice("");
    const payload = buildUpdateCoworkerPayload(summary, fields);
    const res = await dispatchSignedCoworkerAction<UpdateCoworkerResponse>({
      client,
      vault,
      machineId,
      action: ActionUpdateCoworker,
      payload,
      onRequestUnlock,
    });
    setSaving(false);
    if (res.locked) return;
    if (!res.ok) {
      setError(res.error ?? t("profile.errSave"));
      return;
    }
    if (res.payload?.coworker) {
      setSummary(res.payload.coworker.summary);
      setFields(initFieldsFromSummary(res.payload.coworker.summary, res.payload.coworker));
      setLoadedSoulMd(res.payload.coworker.soul_md);
      setDetailLoaded(true);
      onUpdated(res.payload.coworker);
    }
    setNotice(t("profile.noticeSaved"));
  };

  const handleTrust = async () => {
    setTrusting(true);
    setError("");
    setNotice("");
    const res = await dispatchSignedCoworkerAction<TrustCoworkerResponse>({
      client,
      vault,
      machineId,
      action: ActionTrustCoworker,
      payload: buildTrustCoworkerPayload(summary),
      onRequestUnlock,
    });
    setTrusting(false);
    if (res.locked) return;
    if (!res.ok) {
      setError(res.error ?? t("profile.errTrust"));
      return;
    }
    if (res.payload?.coworker) {
      setSummary(res.payload.coworker);
      onTrusted?.(res.payload.coworker);
    }
    setNotice(t("profile.noticeTrusted"));
  };

  const handleDelete = async () => {
    setDeleting(true);
    setError("");
    const res = await dispatchSignedCoworkerAction<DeleteCoworkerResponse>({
      client,
      vault,
      machineId,
      action: ActionDeleteCoworker,
      payload: {
        id: summary.id,
        scope_root: summary.scope_root || undefined,
      },
      onRequestUnlock,
    });
    setDeleting(false);
    if (res.locked) return;
    if (!res.ok) {
      setError(res.error ?? t("profile.errDelete"));
      return;
    }
    onDeleted(summary.id, summary.scope_root);
  };

  const currentDocValue = activeDoc === "soul" ? fields.soulMd : fields.memoryMd;
  const setCurrentDocValue = (val: string) => {
    if (activeDoc === "soul") {
      setFields((prev) => ({ ...prev, soulMd: val }));
    } else {
      setFields((prev) => ({ ...prev, memoryMd: val }));
    }
  };

  return (
    <div
      className="fixed inset-0 z-50 flex justify-end bg-overlay backdrop-blur-xs"
      onClick={onClose}
    >
      <aside
        role="dialog"
        aria-label={t("profile.dialogAria", { name: summary.name })}
        onClick={(e) => e.stopPropagation()}
        className="w-full max-w-2xl h-full border-l border-line bg-surface shadow-2xl flex flex-col overflow-hidden"
      >
        {/* Header */}
        <div className="px-4 py-3 border-b border-line-subtle flex items-center justify-between gap-3 bg-surface-subtle">
          <div className="flex items-center gap-2.5 min-w-0">
            <div
              className={`h-9 w-9 rounded-xl border flex items-center justify-center text-sm font-semibold shrink-0 ${colorToken.avatar}`}
            >
              {fields.avatar.trim() || getCoworkerInitials(fields.name, summary.id)}
            </div>
            <div className="min-w-0">
              <div className="flex items-center gap-2 min-w-0">
                <h2 className="text-sm font-semibold text-fg truncate">
                  {fields.name || summary.name}
                </h2>
                <span className="font-mono text-[11px] text-fg-muted shrink-0">
                  @{summary.id}
                </span>
                <span className="rounded-md border border-line-subtle bg-surface px-1.5 py-0.5 text-[10px] text-fg-secondary shrink-0">
                  {formatCoworkerScopeLabel(summary.scope_root, locale)}
                </span>
              </div>
              <p className="text-[11px] text-fg-muted truncate">
                {fields.title || summary.title}
              </p>
            </div>
          </div>

          <button
            type="button"
            onClick={onClose}
            aria-label={t("profile.closeAria")}
            className="h-7 w-7 inline-flex items-center justify-center rounded-md text-fg-muted hover:bg-hover hover:text-fg shrink-0"
          >
            <X className="h-4 w-4" />
          </button>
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

          {notice && (
            <div className="rounded-lg border border-success-line bg-success-subtle px-3 py-2 text-xs text-success flex items-center gap-2">
              <CheckCircle2 className="h-3.5 w-3.5 shrink-0" />
              <span>{notice}</span>
            </div>
          )}

          {/* Repo-local Trust / Re-Trust Review Panel */}
          {needsTrust && (
            <section
              data-testid="coworker-trust-review"
              className="rounded-xl border border-warning-line bg-warning-subtle p-3.5 flex flex-col gap-2.5"
            >
              <div className="flex items-start justify-between gap-2">
                <div className="flex items-start gap-2 min-w-0">
                  <ShieldAlert className="h-4 w-4 text-warning shrink-0 mt-0.5" />
                  <div className="min-w-0">
                    <h3 className="text-xs font-semibold text-warning">
                      {summary.trust_status === "modified"
                        ? t("profile.reTrustHeading")
                        : t("profile.untrustedHeading")}
                    </h3>
                    <p className="text-[11px] text-fg-secondary mt-0.5">
                      {t("profile.trustReviewDesc")}
                    </p>
                  </div>
                </div>
              </div>

              <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
                <span className="rounded-md border border-line bg-surface px-2 py-0.5 font-mono text-fg-secondary">
                  cli: {summary.runtime.cli}
                </span>
                <span
                  className={`rounded-md border px-2 py-0.5 font-medium ${coworkerPermissionBadgeClass(
                    summary.permissions.cli_permission
                  )}`}
                >
                  permission: {summary.permissions.cli_permission}
                </span>
                <span className="rounded-md border border-line bg-surface px-2 py-0.5 font-mono text-[10px] text-fg-muted">
                  hash: {summary.config_hash.slice(0, 12)}
                </span>
              </div>

              <div className="rounded-lg border border-line bg-canvas p-2.5 max-h-36 overflow-y-auto">
                <div className="text-[10px] font-medium uppercase tracking-wide text-fg-muted mb-1">
                  {t("profile.soulPreviewHeading")}
                </div>
                <pre className="whitespace-pre-wrap font-mono text-[11px] text-fg-secondary leading-relaxed">
                  {resolveTrustPreviewSoul(loadedSoulMd, summary.soul_preview)}
                </pre>
              </div>

              <div className="flex items-center justify-end">
                <button
                  type="button"
                  disabled={trusting}
                  onClick={() => void handleTrust()}
                  className="inline-flex items-center gap-1.5 rounded-lg bg-accent hover:bg-accent-hover px-3 py-1.5 text-xs font-medium text-accent-fg disabled:opacity-50 transition"
                >
                  {trusting ? (
                    <Loader2 className="h-3.5 w-3.5 animate-spin" />
                  ) : (
                    <ShieldCheck className="h-3.5 w-3.5" />
                  )}
                  <span>
                    {summary.trust_status === "modified"
                      ? t("profile.reTrustBtn")
                      : t("profile.trustBtn")}
                  </span>
                </button>
              </div>
            </section>
          )}

          {loading ? (
            <div className="flex items-center justify-center py-10 text-xs text-fg-muted gap-2">
              <Loader2 className="h-4 w-4 animate-spin" />
              <span>{t("profile.loadingDocs")}</span>
            </div>
          ) : !detailLoaded ? (
            <div
              data-testid="coworker-load-failed"
              className="rounded-xl border border-line bg-canvas p-6 flex flex-col items-center justify-center gap-3 text-center"
            >
              <p className="text-xs text-fg-secondary">{t("profile.loadFailedDesc")}</p>
              <button
                type="button"
                onClick={() => setReloadSeq((s) => s + 1)}
                className="inline-flex items-center gap-1.5 rounded-lg border border-line bg-surface hover:bg-hover px-3 py-1.5 text-xs font-medium text-fg transition"
              >
                <RefreshCw className="h-3.5 w-3.5" />
                <span>{t("profile.retryLoad")}</span>
              </button>
            </div>
          ) : (
            <>
              {/* Metadata Form */}
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <label className="flex flex-col gap-1">
                  <span className="text-[11px] font-medium text-fg-secondary">
                    {t("profile.fieldName")}
                  </span>
                  <input
                    type="text"
                    value={fields.name}
                    onChange={(e) =>
                      setFields((prev) => ({ ...prev, name: e.target.value }))
                    }
                    className="rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg focus:outline-none focus:border-accent-line"
                  />
                </label>

                <label className="flex flex-col gap-1">
                  <span className="text-[11px] font-medium text-fg-secondary">
                    {t("profile.fieldTitle")}
                  </span>
                  <input
                    type="text"
                    value={fields.title}
                    onChange={(e) =>
                      setFields((prev) => ({ ...prev, title: e.target.value }))
                    }
                    className="rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg focus:outline-none focus:border-accent-line"
                  />
                </label>

                <label className="flex flex-col gap-1 sm:col-span-2">
                  <span className="text-[11px] font-medium text-fg-secondary">
                    {t("profile.fieldDesc")}
                  </span>
                  <input
                    type="text"
                    value={fields.description}
                    onChange={(e) =>
                      setFields((prev) => ({ ...prev, description: e.target.value }))
                    }
                    placeholder={t("profile.fieldDescPlaceholder")}
                    className="rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent-line"
                  />
                </label>

                <label className="flex flex-col gap-1">
                  <span className="text-[11px] font-medium text-fg-secondary">
                    {t("profile.fieldCli")}
                  </span>
                  <select
                    value={fields.cli}
                    onChange={(e) =>
                      setFields((prev) => ({ ...prev, cli: e.target.value }))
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
                    {t("profile.fieldModel")}
                  </span>
                  <input
                    type="text"
                    value={fields.model}
                    onChange={(e) =>
                      setFields((prev) => ({ ...prev, model: e.target.value }))
                    }
                    placeholder="e.g. gemini-4-neon"
                    className="rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent-line"
                  />
                </label>

                <label className="flex flex-col gap-1">
                  <span className="text-[11px] font-medium text-fg-secondary">
                    {t("profile.fieldEffort")}
                  </span>
                  <select
                    value={fields.effort}
                    onChange={(e) =>
                      setFields((prev) => ({ ...prev, effort: e.target.value }))
                    }
                    className="rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg focus:outline-none focus:border-accent-line"
                  >
                    {COWORKER_EFFORT_OPTIONS.map((eff) => (
                      <option key={eff || "default"} value={eff}>
                        {eff || t("common.default")}
                      </option>
                    ))}
                  </select>
                </label>

                <label className="flex flex-col gap-1">
                  <span className="text-[11px] font-medium text-fg-secondary">
                    {t("profile.fieldPermission")}
                  </span>
                  <select
                    value={fields.cliPermission}
                    onChange={(e) =>
                      setFields((prev) => ({ ...prev, cliPermission: e.target.value }))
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

                <label className="flex flex-col gap-1 sm:col-span-2">
                  <span className="text-[11px] font-medium text-fg-secondary">
                    {t("profile.fieldSkills")}
                  </span>
                  <input
                    type="text"
                    value={fields.skillsText}
                    onChange={(e) =>
                      setFields((prev) => ({ ...prev, skillsText: e.target.value }))
                    }
                    placeholder={t("profile.fieldSkillsPlaceholder")}
                    className="rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent-line"
                  />
                  {parsedSkills.length > 0 && (
                    <div className="flex flex-wrap gap-1 pt-1">
                      {parsedSkills.map((skill) => (
                        <span
                          key={skill}
                          className="rounded-full border border-line-subtle bg-surface-subtle px-2 py-0.5 text-[10px] text-fg-secondary"
                        >
                          {skill}
                        </span>
                      ))}
                    </div>
                  )}
                </label>
              </div>

              {/* Online Markdown Editors: SOUL.md & MEMORY.md */}
              <div className="rounded-xl border border-line bg-canvas overflow-hidden flex flex-col">
                <div className="px-3 py-2 border-b border-line-subtle bg-surface-subtle flex flex-wrap items-center justify-between gap-2">
                  <div className="inline-flex items-center gap-1">
                    <button
                      type="button"
                      onClick={() => setActiveDoc("soul")}
                      className={`inline-flex items-center gap-1.5 rounded-md px-2.5 py-1 text-xs font-medium transition ${
                        activeDoc === "soul"
                          ? "bg-surface text-fg border border-line-subtle"
                          : "text-fg-muted hover:text-fg"
                      }`}
                    >
                      <Sparkles className="h-3.5 w-3.5 text-accent-text" />
                      <span>SOUL.md</span>
                    </button>
                    <button
                      type="button"
                      onClick={() => setActiveDoc("memory")}
                      className={`inline-flex items-center gap-1.5 rounded-md px-2.5 py-1 text-xs font-medium transition ${
                        activeDoc === "memory"
                          ? "bg-surface text-fg border border-line-subtle"
                          : "text-fg-muted hover:text-fg"
                      }`}
                    >
                      <BookOpen className="h-3.5 w-3.5 text-success" />
                      <span>MEMORY.md</span>
                    </button>
                  </div>

                  <div className="inline-flex items-center rounded-md border border-line-subtle bg-surface p-0.5">
                    <button
                      type="button"
                      onClick={() => setDocMode("edit")}
                      className={`inline-flex items-center gap-1 rounded px-2 py-0.5 text-[11px] font-medium transition ${
                        docMode === "edit"
                          ? "bg-elevated text-fg"
                          : "text-fg-muted hover:text-fg"
                      }`}
                    >
                      <FileEdit className="h-3 w-3" />
                      <span>{t("profile.docEdit")}</span>
                    </button>
                    <button
                      type="button"
                      onClick={() => setDocMode("preview")}
                      className={`inline-flex items-center gap-1 rounded px-2 py-0.5 text-[11px] font-medium transition ${
                        docMode === "preview"
                          ? "bg-elevated text-fg"
                          : "text-fg-muted hover:text-fg"
                      }`}
                    >
                      <Eye className="h-3 w-3" />
                      <span>{t("profile.docPreview")}</span>
                    </button>
                  </div>
                </div>

                {docMode === "edit" ? (
                  <textarea
                    aria-label={
                      activeDoc === "soul"
                        ? t("profile.soulEditorAria")
                        : t("profile.memoryEditorAria")
                    }
                    value={currentDocValue}
                    onChange={(e) => setCurrentDocValue(e.target.value)}
                    rows={12}
                    placeholder={
                      activeDoc === "soul"
                        ? t("profile.soulPlaceholder")
                        : t("profile.memoryPlaceholder")
                    }
                    className="w-full bg-canvas p-3 font-mono text-xs text-fg placeholder:text-fg-faint focus:outline-none resize-y leading-relaxed"
                  />
                ) : (
                  <div className="p-3.5 min-h-[220px] max-h-[360px] overflow-y-auto text-xs text-fg">
                    {currentDocValue.trim() ? (
                      <MarkdownContent
                        markdown={currentDocValue}
                        projectPath={summary.scope_root || ""}
                        onOpenFileLink={() => {}}
                      />
                    ) : (
                      <p className="text-fg-faint italic">
                        {activeDoc === "soul" ? t("profile.soulEmpty") : t("profile.memoryEmpty")}
                      </p>
                    )}
                  </div>
                )}
              </div>
            </>
          )}
        </div>

        {/* Footer */}
        <div className="px-4 py-3 border-t border-line-subtle bg-surface-subtle flex flex-wrap items-center justify-between gap-2">
          <div>
            {confirmDelete ? (
              <div className="flex items-center gap-2">
                <span className="text-[11px] text-danger font-medium">
                  {t("profile.deleteConfirmPrompt", { id: summary.id })}
                </span>
                <button
                  type="button"
                  disabled={deleting}
                  onClick={() => void handleDelete()}
                  className="inline-flex items-center gap-1 rounded-lg bg-danger-solid px-2.5 py-1 text-xs font-medium text-accent-fg disabled:opacity-50"
                >
                  {deleting && <Loader2 className="h-3 w-3 animate-spin" />}
                  <span>{t("profile.confirmDelete")}</span>
                </button>
                <button
                  type="button"
                  onClick={() => setConfirmDelete(false)}
                  className="rounded-lg border border-line bg-surface px-2.5 py-1 text-xs text-fg-secondary hover:bg-hover"
                >
                  {t("common.cancel")}
                </button>
              </div>
            ) : (
              <button
                type="button"
                onClick={() => setConfirmDelete(true)}
                className="inline-flex items-center gap-1.5 rounded-lg border border-danger-line bg-danger-subtle px-2.5 py-1.5 text-xs font-medium text-danger hover:opacity-90 transition"
              >
                <Trash2 className="h-3.5 w-3.5" />
                <span>{t("common.delete")}</span>
              </button>
            )}
          </div>

          <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={onClose}
              className="rounded-lg border border-line bg-surface px-3 py-1.5 text-xs font-medium text-fg-secondary hover:bg-hover transition"
            >
              {t("common.close")}
            </button>
            <button
              type="button"
              disabled={!saveAllowed}
              onClick={() => void handleSave()}
              className="inline-flex items-center gap-1.5 rounded-lg bg-accent hover:bg-accent-hover px-3.5 py-1.5 text-xs font-medium text-accent-fg disabled:opacity-50 transition"
            >
              {saving ? (
                <Loader2 className="h-3.5 w-3.5 animate-spin" />
              ) : (
                <Save className="h-3.5 w-3.5" />
              )}
              <span>{t("profile.saveChanges")}</span>
            </button>
          </div>
        </div>
      </aside>
    </div>
  );
}
