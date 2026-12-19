import React, {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useState,
} from "react";
import {
  DEFAULT_LOCALE,
  LOCALE_OPTIONS,
  type Locale,
  type LocaleOption,
  type TranslationParams,
} from "./types.js";
import type { MessageKey } from "./locales/en/index.js";
import { translate } from "./format.js";
import {
  applyLocaleToDocument,
  loadLocalePreference,
  resolveLocaleFromStorageEvent,
  sanitizeStoredLocale,
  saveLocalePreference,
} from "./storage.js";

export type TranslateFn = (key: MessageKey, params?: TranslationParams) => string;

export interface I18nContextValue {
  locale: Locale;
  locales: readonly LocaleOption[];
  setLocale: (next: Locale) => void;
  toggleLocale: () => void;
  t: TranslateFn;
}

export interface I18nProviderProps {
  children?: React.ReactNode;
  initialLocale?: Locale;
}

const useIsomorphicLayoutEffect =
  typeof window !== "undefined" ? useLayoutEffect : useEffect;

const DEFAULT_T: TranslateFn = (key, params) => translate(DEFAULT_LOCALE, key, params);

const DEFAULT_CONTEXT_VALUE: I18nContextValue = {
  locale: DEFAULT_LOCALE,
  locales: LOCALE_OPTIONS,
  setLocale: () => {},
  toggleLocale: () => {},
  t: DEFAULT_T,
};

const I18nContext = createContext<I18nContextValue>(DEFAULT_CONTEXT_VALUE);

export function I18nProvider({
  children,
  initialLocale,
}: I18nProviderProps): React.ReactElement {
  const [locale, setLocaleState] = useState<Locale>(() =>
    initialLocale ?? loadLocalePreference()
  );

  // Keep <html lang="..."> synced synchronously before paint.
  useIsomorphicLayoutEffect(() => {
    applyLocaleToDocument(locale);
  }, [locale]);

  // Synchronize explicit language changes across open browser tabs.
  useEffect(() => {
    if (typeof window === "undefined") return;
    const handleStorage = (event: StorageEvent) => {
      const next = resolveLocaleFromStorageEvent(event);
      if (next) {
        setLocaleState(next);
      }
    };
    window.addEventListener("storage", handleStorage);
    return () => window.removeEventListener("storage", handleStorage);
  }, []);

  const setLocale = useCallback((next: Locale) => {
    const safe = sanitizeStoredLocale(next);
    if (!safe) return;
    setLocaleState(safe);
    saveLocalePreference(safe);
  }, []);

  const toggleLocale = useCallback(() => {
    setLocaleState((prev) => {
      const next: Locale = prev === "zh-CN" ? "en" : "zh-CN";
      saveLocalePreference(next);
      return next;
    });
  }, []);

  const t = useCallback<TranslateFn>(
    (key, params) => translate(locale, key, params),
    [locale]
  );

  const value = useMemo<I18nContextValue>(
    () => ({
      locale,
      locales: LOCALE_OPTIONS,
      setLocale,
      toggleLocale,
      t,
    }),
    [locale, setLocale, toggleLocale, t]
  );

  return React.createElement(I18nContext.Provider, { value }, children);
}

function readI18nContext(): I18nContextValue {
  try {
    return useContext(I18nContext) ?? DEFAULT_CONTEXT_VALUE;
  } catch {
    // Graceful fallback when components are invoked outside a React render dispatcher
    // (e.g., direct function-call unit tests without a mocked useContext hook).
    return DEFAULT_CONTEXT_VALUE;
  }
}

export function useI18n(): I18nContextValue {
  return readI18nContext();
}

export function useTranslation(): I18nContextValue {
  return readI18nContext();
}
