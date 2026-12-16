export {
  DEFAULT_DARK_THEME_ID,
  DEFAULT_LIGHT_THEME_ID,
  THEME_REGISTRY,
  getThemeById,
  getThemesByAppearance,
  resolveAppearanceFallback,
  resolveValidThemeId,
  type BuiltinThemeId,
  type ThemeAppearance,
  type ThemeDefinition,
  type ThemeId,
  type ThemePreviewSwatches,
} from "./registry.js";

export {
  DEFAULT_THEME_PREFERENCE,
  THEME_STORAGE_KEY,
  applyThemeToDocument,
  loadThemePreference,
  resolveEffectiveTheme,
  sanitizeThemePreference,
  saveThemePreference,
  type ThemeMode,
  type ThemePreference,
} from "./storage.js";

export {
  ThemeProvider,
  useTheme,
  type ThemeContextValue,
  type ThemeProviderProps,
} from "./ThemeProvider.js";
