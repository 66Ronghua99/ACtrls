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
import type { ReleaseCommit, SystemUpdatesResponse } from "@actrls/protocol";
import {
  formatIsoTime,
  groupReleaseCommits,
  isValidExternalHttpUrl,
  shortCommit,
  type UpdateTab,
} from "../../utils/systemUpdates.js";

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
  h1: ({ children }) => <h1 className="text-sm font-semibold text-zinc-100 mt-2 mb-1">{children}</h1>,
  h2: ({ children }) => <h2 className="text-xs font-semibold text-zinc-100 mt-2.5 mb-1">{children}</h2>,
  h3: ({ children }) => <h3 className="text-xs font-medium text-zinc-200 mt-2 mb-0.5">{children}</h3>,
  p: ({ children }) => <p className="text-xs text-zinc-300 leading-relaxed">{children}</p>,
  ul: ({ children }) => <ul className="list-disc pl-4 space-y-1 text-xs text-zinc-300">{children}</ul>,
  ol: ({ children }) => <ol className="list-decimal pl-4 space-y-1 text-xs text-zinc-300">{children}</ol>,
  code: ({ children }) => (
    <code className="rounded bg-white/[0.07] border border-white/[0.06] px-1 py-0.5 font-mono text-[11px] text-zinc-200">
      {children}
    </code>
  ),
  a: ({ href, children }) =>
    isValidExternalHttpUrl(href) ? (
      <a
        href={href}
        target="_blank"
        rel="noopener noreferrer"
        className="text-sky-400 underline hover:text-sky-300"
      >
        {children}
      </a>
    ) : (
      <span className="text-zinc-400">{children}</span>
    ),
  img: ({ alt }) => (alt ? <span className="text-zinc-400">[{alt}]</span> : null),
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
        <span className="text-[11px] text-zinc-500 tabular-nums">{commits.length}</span>
      </div>
      <ul className="rounded-xl border border-white/[0.07] bg-[#0D0F14] divide-y divide-white/[0.05]">
        {commits.map((c, idx) => (
          <li
            key={`${c.sha}-${idx}`}
            className="px-3 py-2 flex items-start justify-between gap-2.5 text-xs"
          >
            <div className="min-w-0 flex items-start gap-2">
              <code className="shrink-0 rounded bg-white/[0.06] px-1.5 py-0.5 font-mono text-[10.5px] text-zinc-400">
                {shortCommit(c.sha)}
              </code>
              <span className="text-zinc-200 break-words leading-snug">{c.subject}</span>
            </div>
            {c.date && (
              <span className="shrink-0 text-[10.5px] text-zinc-500 font-mono hidden sm:inline">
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
        <div className="rounded-xl border border-white/[0.06] bg-[#0D0F14] p-6 text-center text-xs text-zinc-400 flex items-center justify-center gap-2">
          <Loader2 className="h-3.5 w-3.5 animate-spin" />
          <span>Checking latest official Release...</span>
        </div>
      );
    }

    if (!releaseData) {
      return (
        <div className="rounded-xl border border-white/[0.06] bg-[#0D0F14] p-6 text-center text-xs text-zinc-500">
          Release metadata unavailable. Click Refresh to retry.
        </div>
      );
    }

    if (!releaseData.available || !releaseData.manifest) {
      return (
        <div className="rounded-xl border border-dashed border-white/[0.09] bg-[#0D0F14] p-6 text-center space-y-1.5">
          <div className="text-xs font-semibold text-zinc-200">
            No Official Release Published Yet
          </div>
          <p className="text-[11.5px] text-zinc-500">
            No formal GitHub Release manifest was found for this repository. You can switch to the
            Dev tab to check rolling development builds.
          </p>
        </div>
      );
    }

    return (
      <div className="rounded-xl border border-white/[0.07] bg-[#0D0F14] p-4 space-y-3">
        <div className="flex flex-wrap items-start justify-between gap-2">
          <div className="space-y-0.5">
            <div className="flex flex-wrap items-center gap-2">
              <Sparkles className="h-3.5 w-3.5 text-indigo-400 shrink-0" />
              <span className="text-sm font-semibold text-zinc-100 font-mono">
                {releaseData.manifest.version}
              </span>
              <span
                className={`rounded-md border px-2 py-0.5 text-[10.5px] font-medium ${
                  releaseUpdateAvailable
                    ? "border-amber-500/35 bg-amber-500/15 text-amber-300"
                    : "border-emerald-500/30 bg-emerald-500/15 text-emerald-300"
                }`}
              >
                {releaseUpdateAvailable ? "Update available" : "Up to date"}
              </span>
            </div>
            <div className="text-[11px] text-zinc-500 font-mono">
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
              className="inline-flex items-center gap-1 rounded-lg border border-white/[0.08] bg-white/[0.03] hover:bg-white/[0.07] px-2.5 py-1 text-[11px] text-zinc-300 hover:text-zinc-100 transition"
            >
              <span>Release Page</span>
              <ExternalLink className="h-3 w-3" />
            </a>
          )}
        </div>

        {releaseData.manifest.notes?.trim() ? (
          <div
            data-testid="release-notes"
            className="rounded-lg border border-white/[0.06] bg-[#090A0D] p-3 space-y-1.5 max-h-56 overflow-y-auto"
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
          <p className="text-xs text-zinc-500">No release notes provided for this version.</p>
        )}
      </div>
    );
  }

  /* Dev Tab — Strictly Manual Check Only */
  if (!devData && !devLoading) {
    return (
      <div className="rounded-xl border border-dashed border-white/[0.1] bg-[#0D0F14] p-6 text-center space-y-3">
        <div className="inline-flex h-9 w-9 items-center justify-center rounded-xl border border-sky-500/25 bg-sky-500/10 text-sky-300 mx-auto">
          <Wrench className="h-4 w-4" />
        </div>
        <div className="space-y-1">
          <h3 className="text-xs font-semibold text-zinc-100">
            Rolling Development Builds (`dev-latest`)
          </h3>
          <p className="text-[11.5px] text-zinc-400 max-w-md mx-auto leading-relaxed">
            Dev pre-releases are never polled in the background. Query on demand to inspect the
            latest commits on <code className="font-mono text-zinc-300">dev</code> and optionally
            update your fleet.
          </p>
        </div>
        <button
          type="button"
          onClick={onCheckDevUpdates}
          className="h-8 inline-flex items-center gap-1.5 rounded-lg bg-sky-500/20 border border-sky-400/35 hover:bg-sky-500/30 px-3.5 text-xs font-semibold text-sky-200 transition"
        >
          <GitCommitHorizontal className="h-3.5 w-3.5" />
          <span>Check Latest Dev Updates</span>
        </button>
      </div>
    );
  }

  if (devLoading && !devData) {
    return (
      <div className="rounded-xl border border-white/[0.06] bg-[#0D0F14] p-6 text-center text-xs text-zinc-400 flex items-center justify-center gap-2">
        <Loader2 className="h-3.5 w-3.5 animate-spin" />
        <span>Fetching latest dev build metadata...</span>
      </div>
    );
  }

  if (!devData?.available || !devData.manifest) {
    return (
      <div className="rounded-xl border border-dashed border-white/[0.09] bg-[#0D0F14] p-6 text-center space-y-3">
        <div className="text-xs font-semibold text-zinc-200">No Dev Pre-Release Published Yet</div>
        <p className="text-[11.5px] text-zinc-500">
          No <code className="font-mono">dev-latest</code> manifest was found yet.
        </p>
        <button
          type="button"
          disabled={devLoading}
          onClick={onCheckDevUpdates}
          className="h-7 inline-flex items-center gap-1.5 rounded-lg border border-white/[0.1] bg-white/[0.04] hover:bg-white/[0.08] px-3 text-xs text-zinc-200 transition"
        >
          <RefreshCw className={`h-3 w-3 ${devLoading ? "animate-spin" : ""}`} />
          <span>Check Latest Dev Updates</span>
        </button>
      </div>
    );
  }

  return (
    <div className="rounded-xl border border-white/[0.07] bg-[#0D0F14] p-4 space-y-3">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="space-y-0.5">
          <div className="flex flex-wrap items-center gap-2">
            <GitCommitHorizontal className="h-3.5 w-3.5 text-sky-400 shrink-0" />
            <span className="text-sm font-semibold text-zinc-100 font-mono">
              {devData.manifest.version}
            </span>
            <span
              className={`rounded-md border px-2 py-0.5 text-[10.5px] font-medium ${
                devUpdateAvailable
                  ? "border-sky-500/35 bg-sky-500/15 text-sky-300"
                  : "border-emerald-500/30 bg-emerald-500/15 text-emerald-300"
              }`}
            >
              {devUpdateAvailable ? "Update available" : "Up to date"}
            </span>
          </div>
          <div className="text-[11px] text-zinc-500 font-mono">
            {devData.manifest.built_at && formatIsoTime(devData.manifest.built_at)}
            {devData.manifest.commit
              ? ` · ${shortCommit(devData.manifest.commit, devData.manifest.short_commit)}`
              : ""}
            {devData.manifest.base_tag ? ` · base ${devData.manifest.base_tag}` : ""}
          </div>
        </div>

        <div className="flex items-center gap-1.5">
          {isValidExternalHttpUrl(devData.manifest.release_url) && (
            <a
              href={devData.manifest.release_url}
              target="_blank"
              rel="noopener noreferrer"
              className="inline-flex items-center gap-1 rounded-lg border border-white/[0.08] bg-white/[0.03] hover:bg-white/[0.07] px-2.5 py-1 text-[11px] text-zinc-300 hover:text-zinc-100 transition"
            >
              <span>Pre-Release</span>
              <ExternalLink className="h-3 w-3" />
            </a>
          )}
          <button
            type="button"
            disabled={devLoading}
            onClick={onCheckDevUpdates}
            className="inline-flex items-center gap-1 rounded-lg border border-white/[0.08] bg-white/[0.03] hover:bg-white/[0.07] px-2.5 py-1 text-[11px] text-zinc-300 hover:text-zinc-100 disabled:opacity-40 transition"
          >
            <RefreshCw className={`h-3 w-3 ${devLoading ? "animate-spin" : ""}`} />
            <span>Check Again</span>
          </button>
        </div>
      </div>

      {devCommitCount > 0 ? (
        <div data-testid="dev-commits" className="space-y-3 max-h-64 overflow-y-auto pr-0.5">
          <CommitGroupBlock
            title="Features (feat)"
            badgeClass="border-emerald-500/30 bg-emerald-500/15 text-emerald-300"
            commits={groupedDevCommits.feat}
          />
          <CommitGroupBlock
            title="Fixes (fix)"
            badgeClass="border-amber-500/30 bg-amber-500/15 text-amber-300"
            commits={groupedDevCommits.fix}
          />
          <CommitGroupBlock
            title="Other"
            badgeClass="border-white/[0.12] bg-white/[0.05] text-zinc-300"
            commits={groupedDevCommits.other}
          />
        </div>
      ) : (
        <div className="rounded-lg border border-white/[0.06] bg-[#090A0D] px-3 py-2.5 text-xs text-zinc-400 flex items-center gap-2">
          <CheckCircle2 className="h-3.5 w-3.5 text-emerald-400 shrink-0" />
          <span>
            {devUpdateAvailable
              ? "Hub already matches this dev commit; one or more connected machines can still be updated below."
              : "Up to date — no new commits since your currently running build."}
          </span>
        </div>
      )}
    </div>
  );
}
