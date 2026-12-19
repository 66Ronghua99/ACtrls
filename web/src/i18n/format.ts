import { DEFAULT_LOCALE, type Locale, type TranslationParams } from "./types.js";
import { EN_MESSAGES, type MessageKey } from "./locales/en/index.js";
import { ZH_CN_MESSAGES } from "./locales/zh-CN/index.js";

export const MESSAGES: Record<Locale, Record<MessageKey, string>> = {
  en: EN_MESSAGES,
  "zh-CN": ZH_CN_MESSAGES,
};

const PLACEHOLDER_RE = /\{\{([a-zA-Z0-9_]+)\}\}/g;

/**
 * Pure string translation with strict `Object.hasOwn` lookup on both message
 * catalogs and interpolation parameters to prevent prototype-chain pollution
 * (`__proto__`, `constructor`, `toString`). Never injects raw HTML.
 */
export function translate(
  locale: Locale,
  key: MessageKey | (string & {}),
  params?: TranslationParams
): string {
  const dict: Record<string, string> = Object.hasOwn(MESSAGES, locale)
    ? MESSAGES[locale]
    : EN_MESSAGES;

  let template: string;
  if (Object.hasOwn(dict, key)) {
    template = dict[key]!;
  } else if (Object.hasOwn(EN_MESSAGES, key)) {
    template = (EN_MESSAGES as Record<string, string>)[key]!;
  } else {
    template = String(key);
  }

  if (!params) return template;

  return template.replace(PLACEHOLDER_RE, (match, varName: string) => {
    if (!Object.hasOwn(params, varName)) {
      return match;
    }
    const val = params[varName];
    return val === undefined ? match : String(val);
  });
}

export function extractPlaceholders(template: string): string[] {
  const names = new Set<string>();
  PLACEHOLDER_RE.lastIndex = 0;
  let match: RegExpExecArray | null;
  while ((match = PLACEHOLDER_RE.exec(template)) !== null) {
    if (match[1]) names.add(match[1]);
  }
  return Array.from(names).sort();
}

export function formatRelativeTimeCompact(
  unixSec: number | undefined,
  locale: Locale = DEFAULT_LOCALE,
  nowMs = Date.now()
): string {
  if (!unixSec || unixSec <= 0) return "";
  const diffSec = Math.max(0, Math.floor(nowMs / 1000) - unixSec);
  if (diffSec < 60) return translate(locale, "time.now");
  const mins = Math.floor(diffSec / 60);
  if (mins < 60) return translate(locale, "time.minutesCompact", { count: mins });
  const hrs = Math.floor(mins / 60);
  if (hrs < 24) return translate(locale, "time.hoursCompact", { count: hrs });
  const days = Math.floor(hrs / 24);
  if (days < 30) return translate(locale, "time.daysCompact", { count: days });
  const months = Math.floor(days / 30);
  return translate(locale, "time.monthsCompact", { count: months });
}

export function formatRelativeTimeVerbose(
  ts?: number,
  locale: Locale = DEFAULT_LOCALE,
  nowMs = Date.now()
): string {
  if (!ts || !Number.isFinite(ts) || ts <= 0) return "—";
  const ms = ts < 1_000_000_000_000 ? ts * 1000 : ts;
  const diffSec = Math.max(0, Math.floor((nowMs - ms) / 1000));
  if (diffSec < 45) return translate(locale, "time.justNow");
  if (diffSec < 3600) {
    return translate(locale, "time.minutesAgo", { count: Math.floor(diffSec / 60) });
  }
  if (diffSec < 86400) {
    return translate(locale, "time.hoursAgo", { count: Math.floor(diffSec / 3600) });
  }
  if (diffSec < 86400 * 30) {
    return translate(locale, "time.daysAgo", { count: Math.floor(diffSec / 86400) });
  }
  try {
    return new Date(ms).toLocaleDateString(locale);
  } catch {
    return new Date(ms).toLocaleDateString();
  }
}
