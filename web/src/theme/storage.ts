import {
  DEFAULT_DARK_THEME_ID,
  DEFAULT_LIGHT_THEME_ID,
  THEME_REGISTRY,
  getThemeById,
  resolveAppearanceFallback,
  resolveValidThemeId,
  type ThemeAppearance,
  type ThemeDefinition,
  type ThemeId,
} from "./registry.js";

/**
 * Non-sensitive UI appearance preference key in localStorage.
 * Must NEVER touch IndexedDB or client signing keys.
 */
export const THEME_STORAGE_KEY = "hydra.theme.v1";

export type ThemeMode = "system" | "fixed";

export interface ThemePreference {
  mode: ThemeMode;
  themeId: ThemeId;
  lightThemeId: ThemeId;
  darkThemeId: ThemeId;
}

export const DEFAULT_THEME_PREFERENCE: ThemePreference = {
  mode: "system",
  themeId: DEFAULT_DARK_THEME_ID,
  lightThemeId: DEFAULT_LIGHT_THEME_ID,
  darkThemeId: DEFAULT_DARK_THEME_ID,
};

function parseRawObject(raw: unknown): Record<string, unknown> | null {
  if (typeof raw === "string") {
    try {
      const parsed: unknown = JSON.parse(raw);
      if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
        return parsed as Record<string, unknown>;
      }
      return null;
    } catch {
      return null;
    }
  }
  if (raw && typeof raw === "object" && !Array.isArray(raw)) {
    return raw as Record<string, unknown>;
  }
  return null;
}

function resolvePairedThemeId(
  rawId: unknown,
  appearance: ThemeAppearance,
  fallbackId: ThemeId,
  registry: readonly ThemeDefinition[]
): ThemeId {
  if (typeof rawId !== "string") return fallbackId;
  const candidate = getThemeById(rawId, registry);
  if (candidate && candidate.appearance === appearance) {
    return candidate.id;
  }
  return fallbackId;
}

export function sanitizeThemePreference(
  raw: unknown,
  registry: readonly ThemeDefinition[] = THEME_REGISTRY
): ThemePreference {
  const obj = parseRawObject(raw);
  const defaultDark = resolveAppearanceFallback("dark", registry);
  const defaultLight = resolveAppearanceFallback("light", registry);

  const mode: ThemeMode =
    obj?.mode === "fixed" || obj?.mode === "system"
      ? obj.mode
      : DEFAULT_THEME_PREFERENCE.mode;

  const themeId = resolveValidThemeId(
    typeof obj?.themeId === "string" ? obj.themeId : undefined,
    defaultDark.id,
    registry
  );

  const lightThemeId = resolvePairedThemeId(
    obj?.lightThemeId,
    "light",
    defaultLight.id,
    registry
  );

  const darkThemeId = resolvePairedThemeId(
    obj?.darkThemeId,
    "dark",
    defaultDark.id,
    registry
  );

  return {
    mode,
    themeId,
    lightThemeId,
    darkThemeId,
  };
}

export function resolveEffectiveTheme(
  pref: ThemePreference,
  systemAppearance: ThemeAppearance,
  registry: readonly ThemeDefinition[] = THEME_REGISTRY
): ThemeDefinition {
  if (pref.mode === "fixed") {
    const fixed = getThemeById(pref.themeId, registry);
    if (fixed) return fixed;
    return resolveAppearanceFallback(systemAppearance, registry);
  }

  const pairedId =
    systemAppearance === "light" ? pref.lightThemeId : pref.darkThemeId;
  const paired = getThemeById(pairedId, registry);
  if (paired && paired.appearance === systemAppearance) {
    return paired;
  }

  return resolveAppearanceFallback(systemAppearance, registry);
}

export function loadThemePreference(
  storage?: Pick<Storage, "getItem"> | null,
  registry: readonly ThemeDefinition[] = THEME_REGISTRY
): ThemePreference {
  if (storage === null) {
    return sanitizeThemePreference(null, registry);
  }
  try {
    const target =
      storage !== undefined
        ? storage
        : typeof window !== "undefined"
          ? window.localStorage
          : null;
    if (!target) {
      return sanitizeThemePreference(null, registry);
    }
    const raw = target.getItem(THEME_STORAGE_KEY);
    return sanitizeThemePreference(raw, registry);
  } catch {
    return sanitizeThemePreference(null, registry);
  }
}

export function saveThemePreference(
  pref: ThemePreference,
  storage?: Pick<Storage, "setItem"> | null
): void {
  if (storage === null) {
    return;
  }
  try {
    const target =
      storage !== undefined
        ? storage
        : typeof window !== "undefined"
          ? window.localStorage
          : null;
    if (!target) {
      return;
    }
    target.setItem(THEME_STORAGE_KEY, JSON.stringify(pref));
  } catch {
    // Ignore storage quota or privacy-mode failures.
  }
}

export function applyThemeToDocument(
  theme: ThemeDefinition,
  root?: HTMLElement | null
): void {
  if (root === null) {
    return;
  }
  const target =
    root !== undefined
      ? root
      : typeof document !== "undefined"
        ? document.documentElement
        : null;
  if (!target) {
    return;
  }
  target.dataset.theme = theme.id;
  target.dataset.appearance = theme.appearance;
  target.style.colorScheme = theme.appearance;
}
