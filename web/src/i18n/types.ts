export const SUPPORTED_LOCALES = ["en", "zh-CN"] as const;

export type Locale = (typeof SUPPORTED_LOCALES)[number];

export const DEFAULT_LOCALE: Locale = "en";

export interface LocaleOption {
  id: Locale;
  nativeLabel: string;
  englishLabel: string;
  shortLabel: string;
  htmlLang: string;
}

export const LOCALE_OPTIONS: readonly LocaleOption[] = [
  {
    id: "en",
    nativeLabel: "English",
    englishLabel: "English",
    shortLabel: "EN",
    htmlLang: "en",
  },
  {
    id: "zh-CN",
    nativeLabel: "简体中文",
    englishLabel: "Simplified Chinese",
    shortLabel: "中",
    htmlLang: "zh-CN",
  },
] as const;

export type TranslationParams = Record<string, string | number | undefined>;
