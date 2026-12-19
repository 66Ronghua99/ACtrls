import { DEFAULT_LOCALE, type Locale } from "./types.js";

/**
 * Non-sensitive UI display language preference stored in localStorage.
 * Never touches client signing keys or IndexedDB vault storage (Invariant #6).
 */
export const LOCALE_STORAGE_KEY = "hydra.locale";

/**
 * Strictly maps a BCP-47 language tag (e.g. `zh-CN`, `zh-Hans`, `zh`, `en-US`)
 * to a supported Locale, or returns `null` for unsupported / malformed values.
 */
export function normalizeLocale(input: unknown): Locale | null {
  if (typeof input !== "string") return null;
  const trimmed = input.trim().toLowerCase();
  if (!trimmed) return null;
  if (trimmed === "en" || trimmed.startsWith("en-")) {
    return "en";
  }
  if (trimmed === "zh" || trimmed.startsWith("zh-") || trimmed.startsWith("zh_")) {
    return "zh-CN";
  }
  return null;
}

/**
 * Strict whitelist check for persisted `localStorage` values.
 */
export function sanitizeStoredLocale(raw: unknown): Locale | null {
  if (typeof raw !== "string") return null;
  const trimmed = raw.trim().toLowerCase();
  if (trimmed === "en") return "en";
  if (trimmed === "zh-cn") return "zh-CN";
  return null;
}

export interface NavigatorLanguageLike {
  languages?: readonly string[];
  language?: string;
}

export function detectBrowserLocale(nav?: NavigatorLanguageLike | null): Locale {
  const target =
    nav !== undefined
      ? nav
      : typeof navigator !== "undefined"
        ? navigator
        : null;
  if (!target) return DEFAULT_LOCALE;

  if (Array.isArray(target.languages)) {
    for (const candidate of target.languages) {
      const normalized = normalizeLocale(candidate);
      if (normalized) return normalized;
    }
  }
  if (typeof target.language === "string") {
    const normalized = normalizeLocale(target.language);
    if (normalized) return normalized;
  }
  return DEFAULT_LOCALE;
}

function getDefaultStorage(): Storage | null {
  if (typeof window === "undefined") return null;
  try {
    return window.localStorage;
  } catch {
    return null;
  }
}

export function loadLocalePreference(
  storage?: Pick<Storage, "getItem"> | null,
  nav?: NavigatorLanguageLike | null
): Locale {
  const store = storage === undefined ? getDefaultStorage() : storage;
  if (store) {
    try {
      const raw = store.getItem(LOCALE_STORAGE_KEY);
      const parsed = sanitizeStoredLocale(raw);
      if (parsed) return parsed;
    } catch {
      // Ignore storage access errors (private browsing / restricted iframe)
    }
  }
  return detectBrowserLocale(nav);
}

export function saveLocalePreference(
  locale: Locale,
  storage?: Pick<Storage, "setItem"> | null
): void {
  const safeLocale = sanitizeStoredLocale(locale);
  if (!safeLocale) return;
  const store = storage === undefined ? getDefaultStorage() : storage;
  if (!store) return;
  try {
    store.setItem(LOCALE_STORAGE_KEY, safeLocale);
  } catch {
    // Ignore storage quota or security errors gracefully
  }
}

export function applyLocaleToDocument(
  locale: Locale,
  doc?: Pick<Document, "documentElement"> | null
): void {
  const targetDoc =
    doc !== undefined ? doc : typeof document !== "undefined" ? document : null;
  if (!targetDoc?.documentElement) return;
  const safeLocale = sanitizeStoredLocale(locale) ?? DEFAULT_LOCALE;
  targetDoc.documentElement.lang = safeLocale;
}

/**
 * Resolves the next Locale from a cross-tab `storage` event, or returns `null`
 * if the event does not affect `hydra.locale`.
 */
export function resolveLocaleFromStorageEvent(
  event: Pick<StorageEvent, "key" | "newValue">,
  storage?: Pick<Storage, "getItem"> | null,
  nav?: NavigatorLanguageLike | null
): Locale | null {
  if (event.key === null) {
    return loadLocalePreference(storage, nav);
  }
  if (event.key !== LOCALE_STORAGE_KEY) {
    return null;
  }
  const parsed = sanitizeStoredLocale(event.newValue);
  if (parsed) return parsed;
  return loadLocalePreference(storage, nav);
}
