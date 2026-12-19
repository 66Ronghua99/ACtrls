import React, { useMemo, useState } from "react";
import {
  AlertTriangle,
  Cpu,
  Globe,
  FolderGit2,
  Loader2,
  MessageSquarePlus,
  Plus,
  RotateCcw,
  Search,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
  Users,
  X,
} from "lucide-react";
import type { CoworkerDraftJob, CoworkerSummary } from "@hydra/protocol";
import {
  coworkerCompositeKey,
  coworkerPermissionBadgeClass,
  coworkerTrustBadgeClass,
  formatCoworkerScopeLabel,
  getCoworkerColorToken,
  getCoworkerInitials,
} from "./coworkerUtils.js";
import { useTranslation } from "../../i18n/index.js";

export type RosterScopeFilter = "all" | "global" | "repo";

export function filterRosterCoworkers(
  coworkers: ReadonlyArray<CoworkerSummary>,
  scopeFilter: RosterScopeFilter,
  query: string
): CoworkerSummary[] {
  const q = query.trim().toLowerCase();
  return coworkers.filter((c) => {
    if (scopeFilter === "global" && c.scope_root) return false;
    if (scopeFilter === "repo" && !c.scope_root) return false;
    if (!q) return true;
    const haystack = [
      c.name,
      c.id,
      c.title,
      c.description ?? "",
      c.runtime.cli,
      c.runtime.model ?? "",
      ...(c.skills ?? []),
    ]
      .join(" ")
      .toLowerCase();
    return haystack.includes(q);
  });
}

export interface TeamRosterPanelProps {
  coworkers: ReadonlyArray<CoworkerSummary>;
  draftJobs?: ReadonlyArray<CoworkerDraftJob>;
  loading?: boolean;
  error?: string;
  selectedCoworkerKey?: string | null;
  onSelectCoworker: (coworker: CoworkerSummary) => void;
  onRecruitClick: () => void;
  onStartWorkroomWith?: (coworker: CoworkerSummary) => void;
  onCancelDraftJob?: (jobId: string) => void;
  onDismissDraftJob?: (jobId: string) => void;
  onRetryDraftJob?: (job: CoworkerDraftJob) => void;
}

export function TeamRosterPanel({
  coworkers,
  draftJobs = [],
  loading = false,
  error,
  selectedCoworkerKey,
  onSelectCoworker,
  onRecruitClick,
  onStartWorkroomWith,
  onCancelDraftJob,
  onDismissDraftJob,
  onRetryDraftJob,
}: TeamRosterPanelProps) {
  const { t, locale } = useTranslation();
  const [scopeFilter, setScopeFilter] = useState<RosterScopeFilter>("all");
  const [search, setSearch] = useState("");

  const untrustedCount = useMemo(
    () => coworkers.filter((c) => c.trust_status !== "trusted").length,
    [coworkers]
  );

  const visibleDraftJobs = useMemo(
    () => draftJobs.filter((j) => j.status === "running" || j.status === "failed"),
    [draftJobs]
  );

  const runningDraftCount = useMemo(
    () => visibleDraftJobs.filter((j) => j.status === "running").length,
    [visibleDraftJobs]
  );

  const visibleCoworkers = useMemo(
    () => filterRosterCoworkers(coworkers, scopeFilter, search),
    [coworkers, scopeFilter, search]
  );

  return (
    <section
      aria-label={t("roster.title")}
      className="flex flex-col gap-3 rounded-2xl border border-line bg-surface p-4"
    >
      {/* Header */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2 min-w-0">
          <Users className="h-4 w-4 text-accent-text shrink-0" />
          <h2 className="text-sm font-semibold text-fg truncate">{t("roster.title")}</h2>
          <span className="rounded-full border border-line bg-elevated px-2 py-0.5 text-[11px] font-medium text-fg-secondary">
            {coworkers.length}
          </span>
          {untrustedCount > 0 && (
            <span
              data-testid="roster-untrusted-count"
              className="inline-flex items-center gap-1 rounded-full border border-warning-line bg-warning-subtle px-2 py-0.5 text-[11px] font-medium text-warning"
            >
              <ShieldAlert className="h-3 w-3" />
              {t("roster.needsTrustCount", { count: untrustedCount })}
            </span>
          )}
          {runningDraftCount > 0 && (
            <span
              data-testid="roster-generating-count"
              className="inline-flex items-center gap-1 rounded-full border border-accent-line bg-accent-subtle px-2 py-0.5 text-[11px] font-medium text-accent-text"
            >
              <Loader2 className="h-3 w-3 animate-spin" />
              {t("roster.generatingCount", { count: runningDraftCount })}
            </span>
          )}
        </div>

        <button
          type="button"
          onClick={onRecruitClick}
          className="inline-flex items-center gap-1.5 rounded-lg bg-accent hover:bg-accent-hover px-3 py-1.5 text-xs font-medium text-accent-fg transition shrink-0"
        >
          <Plus className="h-3.5 w-3.5" />
          <span>{t("coworkers.recruitCoworker")}</span>
        </button>
      </div>

      {/* Filters */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="inline-flex items-center rounded-lg border border-line-subtle bg-surface-subtle p-0.5">
          {(
            [
              { id: "all", label: t("roster.scopeAll") },
              { id: "global", label: t("roster.scopeGlobal") },
              { id: "repo", label: t("roster.scopeRepo") },
            ] as const
          ).map((tab) => {
            const active = scopeFilter === tab.id;
            return (
              <button
                key={tab.id}
                type="button"
                onClick={() => setScopeFilter(tab.id)}
                className={`rounded-md px-2.5 py-1 text-[11px] font-medium transition ${
                  active
                    ? "bg-surface text-fg shadow-xs border border-line-subtle"
                    : "text-fg-muted hover:text-fg"
                }`}
              >
                {tab.label}
              </button>
            );
          })}
        </div>

        <div className="relative flex-1 min-w-[160px] max-w-xs">
          <Search className="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 h-3.5 w-3.5 text-fg-faint" />
          <input
            type="text"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder={t("roster.filterPlaceholder")}
            aria-label={t("roster.filterAria")}
            className="w-full rounded-lg border border-line bg-input pl-8 pr-2.5 py-1.5 text-xs text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent-line"
          />
        </div>
      </div>

      {error && (
        <div
          role="alert"
          className="rounded-lg border border-danger-line bg-danger-subtle px-3 py-2 text-xs text-danger"
        >
          {error}
        </div>
      )}

      {visibleDraftJobs.length > 0 && (
        <div
          data-testid="coworker-draft-jobs"
          className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3"
        >
          {visibleDraftJobs.map((job) => {
            const isFailed = job.status === "failed";
            return (
              <div
                key={job.job_id}
                data-testid={`draft-job-card-${job.job_id}`}
                className={`rounded-xl border p-3.5 flex flex-col gap-2 bg-canvas ${
                  isFailed
                    ? "border-danger-line bg-danger-subtle/30"
                    : "border-accent-line/70 bg-accent-subtle/20"
                }`}
              >
                <div className="flex items-start justify-between gap-2">
                  <div className="flex items-center gap-2 min-w-0">
                    {isFailed ? (
                      <AlertTriangle className="h-4 w-4 text-danger shrink-0" />
                    ) : (
                      <Loader2 className="h-4 w-4 text-accent-text animate-spin shrink-0" />
                    )}
                    <span
                      className={`text-xs font-semibold truncate ${
                        isFailed ? "text-danger" : "text-accent-text"
                      }`}
                    >
                      {isFailed ? t("roster.generationFailed") : t("roster.generatingCoworker")}
                    </span>
                  </div>
                  <span className="inline-flex items-center gap-1 rounded-md border border-line-subtle bg-elevated px-1.5 py-0.5 text-[10px] font-mono text-fg-secondary shrink-0">
                    <Cpu className="h-2.5 w-2.5 text-fg-faint" />
                    {job.cli}
                    {job.model ? `/${job.model}` : ""}
                  </span>
                </div>

                <p className="text-[11px] text-fg-secondary line-clamp-2">
                  {job.prompt}
                </p>

                {isFailed && job.error && (
                  <p className="text-[11px] text-danger line-clamp-2">
                    {job.error}
                  </p>
                )}

                <div className="mt-auto pt-1 flex items-center justify-end gap-1.5">
                  {isFailed ? (
                    <>
                      {onRetryDraftJob && (
                        <button
                          type="button"
                          onClick={() => onRetryDraftJob(job)}
                          className="inline-flex items-center gap-1 rounded-md border border-line bg-surface hover:bg-hover px-2 py-1 text-[11px] font-medium text-fg transition"
                        >
                          <RotateCcw className="h-3 w-3" />
                          <span>{t("common.retry")}</span>
                        </button>
                      )}
                      {onDismissDraftJob && (
                        <button
                          type="button"
                          onClick={() => onDismissDraftJob(job.job_id)}
                          className="inline-flex items-center gap-1 rounded-md border border-line-subtle bg-surface-subtle hover:bg-hover px-2 py-1 text-[11px] font-medium text-fg-muted hover:text-fg transition"
                        >
                          <X className="h-3 w-3" />
                          <span>{t("common.dismiss")}</span>
                        </button>
                      )}
                    </>
                  ) : (
                    onCancelDraftJob && (
                      <button
                        type="button"
                        onClick={() => onCancelDraftJob(job.job_id)}
                        className="inline-flex items-center gap-1 rounded-md border border-line bg-surface hover:bg-hover px-2 py-1 text-[11px] font-medium text-fg-muted hover:text-fg transition"
                      >
                        <X className="h-3 w-3" />
                        <span>{t("common.cancel")}</span>
                      </button>
                    )
                  )}
                </div>
              </div>
            );
          })}
        </div>
      )}

      {loading && coworkers.length === 0 ? (
        <div className="rounded-xl border border-line-subtle bg-surface-subtle px-4 py-8 text-center text-xs text-fg-muted">
          {t("roster.loadingCoworkers")}
        </div>
      ) : visibleCoworkers.length === 0 && visibleDraftJobs.length === 0 ? (
        <div className="rounded-xl border border-dashed border-line bg-surface-subtle px-4 py-8 flex flex-col items-center gap-2 text-center">
          <Sparkles className="h-5 w-5 text-fg-faint" />
          <p className="text-xs font-medium text-fg-secondary">
            {coworkers.length === 0 ? t("roster.emptyTitle") : t("roster.emptyFilterTitle")}
          </p>
          <p className="text-[11px] text-fg-muted max-w-sm">{t("roster.emptyDesc")}</p>
          {coworkers.length === 0 && (
            <button
              type="button"
              onClick={onRecruitClick}
              className="mt-1 inline-flex items-center gap-1.5 rounded-lg bg-accent hover:bg-accent-hover px-3 py-1.5 text-xs font-medium text-accent-fg transition"
            >
              <Plus className="h-3.5 w-3.5" />
              <span>{t("coworkers.recruitCoworker")}</span>
            </button>
          )}
        </div>
      ) : (
        <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3">
          {visibleCoworkers.map((coworker) => {
            const key = coworkerCompositeKey(coworker);
            const selected = selectedCoworkerKey === key;
            const colorToken = getCoworkerColorToken(coworker.color, coworker.id);
            const isRepoLocal = Boolean(coworker.scope_root);
            const needsTrust = coworker.trust_status !== "trusted";
            const skills = coworker.skills ?? [];

            return (
              <div
                key={key}
                data-testid={`coworker-card-${coworker.id}`}
                className={`group rounded-xl border p-3.5 transition flex flex-col gap-2.5 bg-canvas ${
                  selected
                    ? "border-accent-line ring-1 ring-accent-line"
                    : needsTrust
                      ? "border-warning-line hover:bg-hover"
                      : "border-line hover:border-line-strong hover:bg-hover"
                }`}
              >
                <div className="flex items-start justify-between gap-2">
                  <button
                    type="button"
                    onClick={() => onSelectCoworker(coworker)}
                    className="flex items-start gap-2.5 min-w-0 text-left flex-1"
                  >
                    <div
                      className={`h-9 w-9 rounded-xl border flex items-center justify-center text-sm font-semibold shrink-0 ${colorToken.avatar}`}
                    >
                      {coworker.avatar?.trim() ||
                        getCoworkerInitials(coworker.name, coworker.id)}
                    </div>
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-1.5 min-w-0">
                        <span className="text-xs font-semibold text-fg truncate">
                          {coworker.name}
                        </span>
                        <span className="font-mono text-[10px] text-fg-faint truncate">
                          @{coworker.id}
                        </span>
                      </div>
                      <p className="text-[11px] text-fg-secondary truncate">
                        {coworker.title}
                      </p>
                    </div>
                  </button>

                  {onStartWorkroomWith && !needsTrust && (
                    <button
                      type="button"
                      title={t("roster.startWorkroomWith", { name: coworker.name })}
                      aria-label={t("roster.startWorkroomWith", { name: coworker.name })}
                      onClick={() => onStartWorkroomWith(coworker)}
                      className="h-7 w-7 inline-flex items-center justify-center rounded-lg border border-line-subtle bg-surface text-fg-muted hover:text-fg hover:bg-elevated transition shrink-0"
                    >
                      <MessageSquarePlus className="h-3.5 w-3.5" />
                    </button>
                  )}
                </div>

                {coworker.description && (
                  <p className="text-[11px] text-fg-muted line-clamp-2 leading-relaxed">
                    {coworker.description}
                  </p>
                )}

                {/* Badges row: Scope, CLI/Model, Permission, Trust */}
                <div className="flex flex-wrap items-center gap-1.5">
                  <span className="inline-flex items-center gap-1 rounded-md border border-line-subtle bg-surface-subtle px-1.5 py-0.5 text-[10px] text-fg-secondary">
                    {isRepoLocal ? (
                      <FolderGit2 className="h-2.5 w-2.5 text-fg-muted" />
                    ) : (
                      <Globe className="h-2.5 w-2.5 text-fg-muted" />
                    )}
                    <span className="truncate max-w-[110px]">
                      {formatCoworkerScopeLabel(coworker.scope_root, locale)}
                    </span>
                  </span>

                  <span className="inline-flex items-center gap-1 rounded-md border border-line bg-elevated px-1.5 py-0.5 font-mono text-[10px] text-fg-secondary">
                    <Cpu className="h-2.5 w-2.5 text-fg-muted" />
                    <span>
                      {coworker.runtime.cli}
                      {coworker.runtime.model ? ` · ${coworker.runtime.model}` : ""}
                    </span>
                  </span>

                  <span
                    className={`inline-flex items-center rounded-md border px-1.5 py-0.5 text-[10px] font-medium ${coworkerPermissionBadgeClass(
                      coworker.permissions.cli_permission
                    )}`}
                  >
                    {coworker.permissions.cli_permission}
                  </span>

                  {needsTrust ? (
                    <span
                      className={`inline-flex items-center gap-1 rounded-md border px-1.5 py-0.5 text-[10px] font-medium ${coworkerTrustBadgeClass(
                        coworker.trust_status
                      )}`}
                    >
                      <ShieldAlert className="h-2.5 w-2.5" />
                      <span>
                        {coworker.trust_status === "modified"
                          ? t("roster.needsReTrust")
                          : t("roster.needsTrust")}
                      </span>
                    </span>
                  ) : (
                    isRepoLocal && (
                      <span className="inline-flex items-center gap-1 rounded-md border border-success-line bg-success-subtle px-1.5 py-0.5 text-[10px] font-medium text-success">
                        <ShieldCheck className="h-2.5 w-2.5" />
                        <span>{t("roster.trusted")}</span>
                      </span>
                    )
                  )}
                </div>

                {/* Skills */}
                {skills.length > 0 && (
                  <div className="flex flex-wrap items-center gap-1 pt-0.5">
                    {skills.slice(0, 4).map((skill) => (
                      <span
                        key={skill}
                        className="rounded-full border border-line-subtle bg-surface px-2 py-0.5 text-[10px] text-fg-muted"
                      >
                        {skill}
                      </span>
                    ))}
                    {skills.length > 4 && (
                      <span className="text-[10px] text-fg-faint">
                        +{skills.length - 4}
                      </span>
                    )}
                  </div>
                )}

                {coworker.validation_error && (
                  <div className="flex items-start gap-1.5 rounded-lg border border-danger-line bg-danger-subtle px-2 py-1.5 text-[10.5px] text-danger">
                    <AlertTriangle className="h-3 w-3 shrink-0 mt-0.5" />
                    <span className="line-clamp-2">{coworker.validation_error}</span>
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}
    </section>
  );
}
