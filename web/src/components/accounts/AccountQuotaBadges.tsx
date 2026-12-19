import React from "react";
import type {
  CLIAccountQuota,
  CLIAccountQuotaBucket,
  CLIAccountStatus,
  CLIAccountStorageBackend,
} from "@hydra/protocol";
import {
  DEFAULT_LOCALE,
  translate,
  useTranslation,
  type Locale,
  type MessageKey,
} from "../../i18n/index.js";

const STORAGE_BACKEND_KEYS: Record<string, MessageKey> = {
  linux_file: "accounts.storage.linux_file",
  macos_keychain: "accounts.storage.macos_keychain",
  file: "accounts.storage.file",
  unsupported: "accounts.storage.unsupported",
};

const ACCOUNT_STATUS_KEYS: Record<string, MessageKey> = {
  valid: "accounts.status.valid",
  expiring: "accounts.status.expiring",
  expired: "accounts.status.expired",
  error: "accounts.status.error",
};

export function formatWindowLabel(
  window: string,
  locale: Locale = DEFAULT_LOCALE
): string {
  switch (window.toLowerCase()) {
    case "5h":
      return translate(locale, "accounts.window.5h");
    case "weekly":
    case "7d":
      return translate(locale, "accounts.window.7d");
    default:
      return window;
  }
}

export function quotaPercentage(remainingFraction: number): number {
  if (!Number.isFinite(remainingFraction)) return 0;
  return Math.round(Math.max(0, Math.min(1, remainingFraction)) * 100);
}

export function quotaToneClass(pct: number): string {
  if (pct <= 15) {
    return "border-danger-line bg-danger-subtle text-danger";
  }
  if (pct <= 40) {
    return "border-warning-line bg-warning-subtle text-warning";
  }
  return "border-success-line bg-success-subtle text-success";
}

export function quotaBarFillClass(pct: number): string {
  if (pct <= 15) return "bg-danger-solid";
  if (pct <= 40) return "bg-warning-solid";
  return "bg-success-solid";
}

export function formatResetTooltip(
  groupName: string,
  bucket: CLIAccountQuotaBucket,
  pct: number,
  locale: Locale = DEFAULT_LOCALE
): string {
  const parts: string[] = [];
  if (groupName) parts.push(groupName);
  if (bucket.name && bucket.name !== groupName) parts.push(bucket.name);
  parts.push(
    translate(locale, "accounts.quota.remaining", {
      window: formatWindowLabel(bucket.window, locale),
      pct,
    })
  );
  if (bucket.reset_time) {
    const parsed = new Date(bucket.reset_time);
    const resetLabel = Number.isNaN(parsed.getTime())
      ? bucket.reset_time
      : parsed.toLocaleString(locale);
    parts.push(translate(locale, "accounts.quota.resets", { time: resetLabel }));
  }
  if (bucket.description) {
    parts.push(bucket.description);
  }
  return parts.join(" · ");
}

export function storageBackendLabel(
  backend: CLIAccountStorageBackend,
  locale: Locale = DEFAULT_LOCALE
): string {
  if (Object.hasOwn(STORAGE_BACKEND_KEYS, backend)) {
    return translate(locale, STORAGE_BACKEND_KEYS[backend]!);
  }
  return backend;
}

export function accountStatusMeta(
  status: CLIAccountStatus,
  locale: Locale = DEFAULT_LOCALE
): {
  label: string;
  dotClass: string;
  pillClass: string;
} {
  const label = Object.hasOwn(ACCOUNT_STATUS_KEYS, status)
    ? translate(locale, ACCOUNT_STATUS_KEYS[status]!)
    : translate(locale, "accounts.status.unknown");
  switch (status) {
    case "valid":
      return {
        label,
        dotClass: "bg-success-solid",
        pillClass: "border-success-line bg-success-subtle text-success",
      };
    case "expiring":
      return {
        label,
        dotClass: "bg-warning-solid",
        pillClass: "border-warning-line bg-warning-subtle text-warning",
      };
    case "expired":
      return {
        label,
        dotClass: "bg-danger-solid",
        pillClass: "border-danger-line bg-danger-subtle text-danger",
      };
    case "error":
      return {
        label,
        dotClass: "bg-danger-solid",
        pillClass: "border-danger-line bg-danger-subtle text-danger",
      };
    default:
      return {
        label,
        dotClass: "bg-fg-faint",
        pillClass: "border-line bg-hover text-fg-muted",
      };
  }
}

export function isUnsupportedAccountsError(err?: { code?: string; message?: string } | null): boolean {
  if (!err) return false;
  if (err.code === "ERR_BAD_REQUEST" || err.code === "ERR_NOT_FOUND") {
    const msg = (err.message ?? "").toLowerCase();
    if (
      msg.includes("unknown action") ||
      msg.includes("unsupported action") ||
      msg.includes("not supported") ||
      msg.includes("list_cli_accounts")
    ) {
      return true;
    }
  }
  return false;
}

export function AccountStatusDot({
  status,
  message,
  className = "",
}: {
  status: CLIAccountStatus;
  message?: string;
  className?: string;
}) {
  const { locale } = useTranslation();
  const meta = accountStatusMeta(status, locale);
  const title = message ? `${meta.label}: ${message}` : meta.label;
  return (
    <span
      title={title}
      aria-label={title}
      className={`inline-block h-2 w-2 rounded-full shrink-0 ${meta.dotClass} ${className}`}
    />
  );
}

export function AccountStatusBadge({
  status,
  message,
}: {
  status: CLIAccountStatus;
  message?: string;
}) {
  const { locale } = useTranslation();
  const meta = accountStatusMeta(status, locale);
  return (
    <span
      title={message || meta.label}
      className={`inline-flex items-center gap-1 rounded-md border px-1.5 py-0.5 text-[10px] font-medium shrink-0 ${meta.pillClass}`}
    >
      <span className={`h-1.5 w-1.5 rounded-full ${meta.dotClass}`} />
      <span>{meta.label}</span>
    </span>
  );
}

export function AccountTierChip({ tier }: { tier?: string }) {
  const trimmed = tier?.trim();
  if (!trimmed) return null;
  return (
    <span className="inline-flex items-center rounded-md border border-accent-line bg-accent-subtle px-1.5 py-0.5 text-[10px] font-medium text-accent-text shrink-0 max-w-[140px] truncate">
      {trimmed}
    </span>
  );
}

export interface AccountQuotaBadgesProps {
  quota?: CLIAccountQuota;
  compact?: boolean;
  maxBuckets?: number;
}

export function AccountQuotaBadges({
  quota,
  compact = false,
  maxBuckets = compact ? 3 : 12,
}: AccountQuotaBadgesProps) {
  const { locale } = useTranslation();
  if (!quota || !Array.isArray(quota.groups) || quota.groups.length === 0) {
    return null;
  }

  const nonEmptyGroups = quota.groups.filter((g) => Array.isArray(g.buckets) && g.buckets.length > 0);
  if (nonEmptyGroups.length === 0) {
    return null;
  }

  if (compact) {
    const flattened: Array<{ groupName: string; bucket: CLIAccountQuotaBucket }> = [];
    for (const group of nonEmptyGroups) {
      for (const bucket of group.buckets) {
        flattened.push({ groupName: group.name, bucket });
      }
    }
    const visible = flattened.slice(0, maxBuckets);
    const hiddenCount = Math.max(0, flattened.length - visible.length);
    const showGroupPrefix = nonEmptyGroups.length > 1;

    return (
      <div className="inline-flex flex-wrap items-center gap-1">
        {visible.map(({ groupName, bucket }) => {
          const pct = quotaPercentage(bucket.remaining_fraction);
          const win = formatWindowLabel(bucket.window, locale);
          const tooltip = formatResetTooltip(groupName, bucket, pct, locale);
          return (
            <span
              key={`${groupName}:${bucket.id}:${bucket.window}`}
              title={tooltip}
              className={`inline-flex items-center gap-1 rounded border px-1.5 py-0.5 text-[10px] font-mono font-medium leading-none ${quotaToneClass(
                pct
              )}`}
            >
              {showGroupPrefix && groupName && (
                <span className="opacity-80 max-w-[64px] truncate font-sans">{groupName}</span>
              )}
              <span>{win}</span>
              <span>{pct}%</span>
            </span>
          );
        })}
        {hiddenCount > 0 && (
          <span className="text-[10px] text-fg-muted font-mono">+{hiddenCount}</span>
        )}
      </div>
    );
  }

  return (
    <div className="space-y-1.5">
      {nonEmptyGroups.map((group) => (
        <div key={group.name} className="flex flex-wrap items-center gap-1.5">
          {nonEmptyGroups.length > 1 && group.name && (
            <span
              title={group.description || group.name}
              className="text-[10.5px] font-medium text-fg-secondary min-w-[68px] truncate"
            >
              {group.name}
            </span>
          )}
          <div className="flex flex-wrap items-center gap-1.5">
            {group.buckets.slice(0, maxBuckets).map((bucket) => {
              const pct = quotaPercentage(bucket.remaining_fraction);
              const win = formatWindowLabel(bucket.window, locale);
              const tooltip = formatResetTooltip(group.name, bucket, pct, locale);
              return (
                <div
                  key={`${group.name}:${bucket.id}:${bucket.window}`}
                  title={tooltip}
                  className={`inline-flex items-center gap-1.5 rounded-md border px-2 py-0.5 text-[10.5px] font-mono ${quotaToneClass(
                    pct
                  )}`}
                >
                  <span className="font-medium">{win}</span>
                  <span className="w-10 h-1.5 rounded-full bg-canvas/60 overflow-hidden inline-block">
                    <span
                      className={`block h-full rounded-full ${quotaBarFillClass(pct)}`}
                      style={{ width: `${pct}%` }}
                    />
                  </span>
                  <span className="font-semibold">{pct}%</span>
                </div>
              );
            })}
          </div>
        </div>
      ))}
    </div>
  );
}
