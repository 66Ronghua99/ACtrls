import React, { useMemo } from "react";
import ReactMarkdown, { type Components } from "react-markdown";
import remarkGfm from "remark-gfm";
import {
  CheckCircle2,
  ExternalLink,
  GitCommitHorizontal,
  Loader2,
  RefreshCw,
  Sparkles,
  Wrench,
} from "lucide-react";
import type { ReleaseCommit, SystemUpdatesResponse } from "@hydra/protocol";
import {
  formatIsoTime,
  groupReleaseCommits,
  isValidExternalHttpUrl,
  shortCommit,
  type UpdateTab,
} from "../../utils/systemUpdates.js";
import { useTranslation } from "../../i18n/index.js";

export interface UpdateChannelDetailsProps {
  activeTab: UpdateTab;
  releaseData: SystemUpdatesResponse | null;
  releaseLoading: boolean;
  releaseUpdateAvailable: boolean;
  devData: SystemUpdatesResponse | null;
  devLoading: boolean;
  devUpdateAvailable: boolean;
  onCheckDevUpdates: () => void;
}

const REMARK_PLUGINS = [remarkGfm];

const RELEASE_NOTES_COMPONENTS: Components = {
  h1: ({ children }) => <h1 className="text-sm font-semibold text-fg mt-2 mb-1">{children}</h1>,
  h2: ({ children }) => <h2 className="text-xs font-semibold text-fg mt-2.5 mb-1">{children}</h2>,
  h3: ({ children }) => <h3 className="text-xs font-medium text-fg-secondary mt-2 mb-0.5">{children}</h3>,
  p: ({ children }) => <p className="text-xs text-fg-secondary leading-relaxed">{children}</p>,
  ul: ({ children }) => <ul className="list-disc pl-4 space-y-1 text-xs text-fg-secondary">{children}</ul>,
  ol: ({ children }) => <ol className="list-decimal pl-4 space-y-1 text-xs text-fg-secondary">{children}</ol>,
  code: ({ children }) => (
    <code className="rounded bg-code-inline border border-line-subtle px-1 py-0.5 font-mono text-[11px] text-code-fg">
      {children}
    </code>
  ),
  a: ({ href, children }) =>
    isValidExternalHttpUrl(href) ? (
      <a
        href={href}
        target="_blank"
        rel="noopener noreferrer"
        className="text-info underline hover:opacity-80"
      >
        {children}
      </a>
    ) : (
      <span className="text-fg-muted">{children}</span>
    ),
  img: ({ alt }) => (alt ? <span className="text-fg-muted">[{alt}]</span> : null),
};

export function safeUrlTransform(url: string): string {
  return isValidExternalHttpUrl(url) ? url.trim() : "";
}

function CommitGroupBlock({
  title,
  badgeClass,
  commits,
}: {
  title: string;
  badgeClass: string;
  commits: ReleaseCommit[];
}) {
  if (commits.length === 0) return null;
  return (
    <div className="space-y-1.5">
      <div className="flex items-center gap-2">
        <span className={`rounded-md border px-2 py-0.5 text-[10.5px] font-semibold ${badgeClass}`}>
          {title}
        </span>
        <span className="text-[11px] text-fg-muted tabular-nums">{commits.length}</span>
      </div>
      <ul className="rounded-xl border border-line-subtle bg-surface-subtle divide-y divide-line-subtle">
        {commits.map((c, idx) => (
          <li
            key={`${c.sha}-${idx}`}
            className="px-3 py-2 flex items-start justify-between gap-2.5 text-xs"
          >
            <div className="min-w-0 flex items-start gap-2">
              <code className="shrink-0 rounded bg-elevated px-1.5 py-0.5 font-mono text-[10.5px] text-fg-muted">
                {shortCommit(c.sha)}
              </code>
              <span className="text-fg-secondary break-words leading-snug">{c.subject}</span>
            </div>
            {c.date && (
              <span className="shrink-0 text-[10.5px] text-fg-muted font-mono hidden sm:inline">
                {c.date.slice(0, 10)}
              </span>
            )}
          </li>
        ))}
      </ul>
    </div>
  );
}

export function UpdateChannelDetails({
  activeTab,
  releaseData,
  releaseLoading,
  releaseUpdateAvailable,
  devData,
  devLoading,
  devUpdateAvailable,
  onCheckDevUpdates,
}: UpdateChannelDetailsProps) {
  const { t } = useTranslation();
  const groupedDevCommits = useMemo(
    () => groupReleaseCommits(devData?.commits_since_current),
    [devData?.commits_since_current]
  );
  const devCommitCount =
    groupedDevCommits.feat.length +
    groupedDevCommits.fix.length +
    groupedDevCommits.other.length;

  if (activeTab === "release") {
    if (releaseLoading && !releaseData) {
      return (
        <div className="rounded-xl border border-line-subtle bg-surface-subtle p-6 text-center text-xs text-fg-muted flex items-center justify-center gap-2">
          <Loader2 className="h-3.5 w-3.5 animate-spin" />
          <span>{t("updates.details.checkingRelease")}</span>
        </div>
      );
    }

    if (!releaseData) {
      return (
        <div className="rounded-xl border border-line-subtle bg-surface-subtle p-6 text-center text-xs text-fg-muted">
          {t("updates.details.releaseUnavailable")}
        </div>
      );
    }

    if (!releaseData.available || !releaseData.manifest) {
      return (
        <div className="rounded-xl border border-dashed border-line bg-surface-subtle p-6 text-center space-y-1.5">
          <div className="text-xs font-semibold text-fg">
            {t("updates.details.noReleaseTitle")}
          </div>
          <p className="text-[11.5px] text-fg-muted">{t("updates.details.noReleaseDesc")}</p>
        </div>
      );
    }

    return (
      <div className="rounded-xl border border-line-subtle bg-surface-subtle p-4 space-y-3">
        <div className="flex flex-wrap items-start justify-between gap-2">
          <div className="space-y-0.5">
            <div className="flex flex-wrap items-center gap-2">
              <Sparkles className="h-3.5 w-3.5 text-accent-text shrink-0" />
              <span className="text-sm font-semibold text-fg font-mono">
                {releaseData.manifest.version}
              </span>
              <span
                className={`rounded-md border px-2 py-0.5 text-[10.5px] font-medium ${
                  releaseUpdateAvailable
                    ? "border-warning-line bg-warning-subtle text-warning"
                    : "border-success-line bg-success-subtle text-success"
                }`}
              >
                {releaseUpdateAvailable
                  ? t("updates.targets.updateAvailable")
                  : t("updates.targets.upToDate")}
              </span>
            </div>
            <div className="text-[11px] text-fg-muted font-mono">
              {releaseData.manifest.built_at && formatIsoTime(releaseData.manifest.built_at)}
              {releaseData.manifest.commit
                ? ` · ${shortCommit(
                    releaseData.manifest.commit,
                    releaseData.manifest.short_commit
                  )}`
                : ""}
            </div>
          </div>

          {isValidExternalHttpUrl(releaseData.manifest.release_url) && (
            <a
              href={releaseData.manifest.release_url}
              target="_blank"
              rel="noopener noreferrer"
              className="inline-flex items-center gap-1 rounded-lg border border-line bg-surface hover:bg-hover px-2.5 py-1 text-[11px] text-fg-secondary hover:text-fg transition"
            >
              <span>{t("updates.details.releasePage")}</span>
              <ExternalLink className="h-3 w-3" />
            </a>
          )}
        </div>

        {releaseData.manifest.notes?.trim() ? (
          <div
            data-testid="release-notes"
            className="rounded-lg border border-line-subtle bg-canvas p-3 space-y-1.5 max-h-56 overflow-y-auto"
          >
            <ReactMarkdown
              remarkPlugins={REMARK_PLUGINS}
              urlTransform={safeUrlTransform}
              components={RELEASE_NOTES_COMPONENTS}
            >
              {releaseData.manifest.notes}
            </ReactMarkdown>
          </div>
        ) : (
          <p className="text-xs text-fg-muted">{t("updates.details.noReleaseNotes")}</p>
        )}
      </div>
    );
  }

  /* Dev Tab — Strictly Manual Check Only */
  if (!devData && !devLoading) {
    return (
      <div className="rounded-xl border border-dashed border-line bg-surface-subtle p-6 text-center space-y-3">
        <div className="inline-flex h-9 w-9 items-center justify-center rounded-xl border border-info-line bg-info-subtle text-info mx-auto">
          <Wrench className="h-4 w-4" />
        </div>
        <div className="space-y-1">
          <h3 className="text-xs font-semibold text-fg">{t("updates.details.devTitle")}</h3>
          <p className="text-[11.5px] text-fg-muted max-w-md mx-auto leading-relaxed">
            {t("updates.details.devDescPrefix")}
            <code className="font-mono text-fg-secondary">dev</code>
            {t("updates.details.devDescSuffix")}
          </p>
        </div>
        <button
          type="button"
          onClick={onCheckDevUpdates}
          className="h-8 inline-flex items-center gap-1.5 rounded-lg bg-info-subtle border border-info-line hover:opacity-90 px-3.5 text-xs font-semibold text-info transition"
        >
          <GitCommitHorizontal className="h-3.5 w-3.5" />
          <span>{t("updates.details.checkDev")}</span>
        </button>
      </div>
    );
  }

  if (devLoading && !devData) {
    return (
      <div className="rounded-xl border border-line-subtle bg-surface-subtle p-6 text-center text-xs text-fg-muted flex items-center justify-center gap-2">
        <Loader2 className="h-3.5 w-3.5 animate-spin" />
        <span>{t("updates.details.fetchingDev")}</span>
      </div>
    );
  }

  if (!devData?.available || !devData.manifest) {
    return (
      <div className="rounded-xl border border-dashed border-line bg-surface-subtle p-6 text-center space-y-3">
        <div className="text-xs font-semibold text-fg">{t("updates.details.noDevTitle")}</div>
        <p className="text-[11.5px] text-fg-muted">
          {t("updates.details.noDevDescPrefix")}
          <code className="font-mono">dev-latest</code>
          {t("updates.details.noDevDescSuffix")}
        </p>
        <button
          type="button"
          disabled={devLoading}
          onClick={onCheckDevUpdates}
          className="h-7 inline-flex items-center gap-1.5 rounded-lg border border-line bg-surface hover:bg-hover px-3 text-xs text-fg-secondary hover:text-fg transition"
        >
          <RefreshCw className={`h-3 w-3 ${devLoading ? "animate-spin" : ""}`} />
          <span>{t("updates.details.checkDev")}</span>
        </button>
      </div>
    );
  }

  return (
    <div className="rounded-xl border border-line-subtle bg-surface-subtle p-4 space-y-3">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="space-y-0.5">
          <div className="flex flex-wrap items-center gap-2">
            <GitCommitHorizontal className="h-3.5 w-3.5 text-info shrink-0" />
            <span className="text-sm font-semibold text-fg font-mono">
              {devData.manifest.version}
            </span>
            <span
              className={`rounded-md border px-2 py-0.5 text-[10.5px] font-medium ${
                devUpdateAvailable
                  ? "border-info-line bg-info-subtle text-info"
                  : "border-success-line bg-success-subtle text-success"
              }`}
            >
              {devUpdateAvailable
                ? t("updates.targets.updateAvailable")
                : t("updates.targets.upToDate")}
            </span>
          </div>
          <div className="text-[11px] text-fg-muted font-mono">
            {devData.manifest.built_at && formatIsoTime(devData.manifest.built_at)}
            {devData.manifest.commit
              ? ` · ${shortCommit(devData.manifest.commit, devData.manifest.short_commit)}`
              : ""}
            {devData.manifest.base_tag
              ? t("updates.details.baseTag", { tag: devData.manifest.base_tag })
              : ""}
          </div>
        </div>

        <div className="flex items-center gap-1.5">
          {isValidExternalHttpUrl(devData.manifest.release_url) && (
            <a
              href={devData.manifest.release_url}
              target="_blank"
              rel="noopener noreferrer"
              className="inline-flex items-center gap-1 rounded-lg border border-line bg-surface hover:bg-hover px-2.5 py-1 text-[11px] text-fg-secondary hover:text-fg transition"
            >
              <span>{t("updates.details.preRelease")}</span>
              <ExternalLink className="h-3 w-3" />
            </a>
          )}
          <button
            type="button"
            disabled={devLoading}
            onClick={onCheckDevUpdates}
            className="inline-flex items-center gap-1 rounded-lg border border-line bg-surface hover:bg-hover px-2.5 py-1 text-[11px] text-fg-secondary hover:text-fg disabled:opacity-40 transition"
          >
            <RefreshCw className={`h-3 w-3 ${devLoading ? "animate-spin" : ""}`} />
            <span>{t("updates.details.checkAgain")}</span>
          </button>
        </div>
      </div>

      {devCommitCount > 0 ? (
        <div data-testid="dev-commits" className="space-y-3 max-h-64 overflow-y-auto pr-0.5">
          <CommitGroupBlock
            title={t("updates.details.commitsFeat")}
            badgeClass="border-success-line bg-success-subtle text-success"
            commits={groupedDevCommits.feat}
          />
          <CommitGroupBlock
            title={t("updates.details.commitsFix")}
            badgeClass="border-warning-line bg-warning-subtle text-warning"
            commits={groupedDevCommits.fix}
          />
          <CommitGroupBlock
            title={t("updates.details.commitsOther")}
            badgeClass="border-line bg-elevated text-fg-secondary"
            commits={groupedDevCommits.other}
          />
        </div>
      ) : (
        <div className="rounded-lg border border-line-subtle bg-canvas px-3 py-2.5 text-xs text-fg-muted flex items-center gap-2">
          <CheckCircle2 className="h-3.5 w-3.5 text-success shrink-0" />
          <span>
            {devUpdateAvailable
              ? t("updates.details.devHubUpToDate")
              : t("updates.details.devAllUpToDate")}
          </span>
        </div>
      )}
    </div>
  );
}
