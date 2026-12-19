export {
  DEFAULT_LOCALE,
  LOCALE_OPTIONS,
  SUPPORTED_LOCALES,
  type Locale,
  type LocaleOption,
  type TranslationParams,
} from "./types.js";
export { EN_MESSAGES, type MessageKey } from "./locales/en/index.js";
export { ZH_CN_MESSAGES } from "./locales/zh-CN/index.js";
export {
  MESSAGES,
  extractPlaceholders,
  formatRelativeTimeCompact,
  formatRelativeTimeVerbose,
  translate,
} from "./format.js";
export {
  LOCALE_STORAGE_KEY,
  applyLocaleToDocument,
  detectBrowserLocale,
  loadLocalePreference,
  normalizeLocale,
  resolveLocaleFromStorageEvent,
  sanitizeStoredLocale,
  saveLocalePreference,
  type NavigatorLanguageLike,
} from "./storage.js";
export {
  I18nProvider,
  useI18n,
  useTranslation,
  type I18nContextValue,
  type I18nProviderProps,
  type TranslateFn,
} from "./I18nProvider.js";
