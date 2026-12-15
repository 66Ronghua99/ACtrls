export type ThemeAppearance = "dark" | "light";
export type BuiltinThemeId = "dark" | "light";
export type ThemeId = BuiltinThemeId | (string & {});

export interface ThemePreviewSwatches {
  canvas: string;
  surface: string;
  elevated: string;
  accent: string;
  text: string;
}

export interface ThemeDefinition {
  id: ThemeId;
  name: string;
  description: string;
  appearance: ThemeAppearance;
  preview: ThemePreviewSwatches;
}

export const DEFAULT_DARK_THEME_ID: BuiltinThemeId = "dark";
export const DEFAULT_LIGHT_THEME_ID: BuiltinThemeId = "light";

const BUILTIN_DARK_THEME: ThemeDefinition = {
  id: DEFAULT_DARK_THEME_ID,
  name: "Hydra Dark",
  description: "Deep obsidian surfaces with soft indigo accents",
  appearance: "dark",
  preview: {
    canvas: "#090a0d",
    surface: "#111318",
    elevated: "#171a21",
    accent: "#7c8aff",
    text: "#f4f4f6",
  },
};

const BUILTIN_LIGHT_THEME: ThemeDefinition = {
  id: DEFAULT_LIGHT_THEME_ID,
  name: "Hydra Light",
  description: "Crisp daylight surfaces with high-contrast slate typography",
  appearance: "light",
  preview: {
    canvas: "#f8fafc",
    surface: "#ffffff",
    elevated: "#eef2f6",
    accent: "#4f46e5",
    text: "#0f172a",
  },
};

/**
 * Declarative registry of built-in themes.
 *
 * Adding a new theme only requires:
 *   1. Adding a `[data-theme="<id>"]` token block in `themes.css`.
 *   2. Appending its `ThemeDefinition` entry here.
 */
export const THEME_REGISTRY: readonly ThemeDefinition[] = [
  BUILTIN_DARK_THEME,
  BUILTIN_LIGHT_THEME,
];

export function getThemeById(
  id: string | null | undefined,
  registry: readonly ThemeDefinition[] = THEME_REGISTRY
): ThemeDefinition | undefined {
  if (!id) return undefined;
  return registry.find((theme) => theme.id === id);
}

export function getThemesByAppearance(
  appearance: ThemeAppearance,
  registry: readonly ThemeDefinition[] = THEME_REGISTRY
): ThemeDefinition[] {
  return registry.filter((theme) => theme.appearance === appearance);
}

export function resolveValidThemeId(
  id: string | null | undefined,
  fallback: ThemeId,
  registry: readonly ThemeDefinition[] = THEME_REGISTRY
): ThemeId {
  const direct = getThemeById(id, registry);
  if (direct) return direct.id;

  const fallbackMatch = getThemeById(fallback, registry);
  if (fallbackMatch) return fallbackMatch.id;

  if (registry.length > 0) return registry[0].id;
  return fallback;
}

export function resolveAppearanceFallback(
  appearance: ThemeAppearance,
  registry: readonly ThemeDefinition[] = THEME_REGISTRY
): ThemeDefinition {
  const preferredId =
    appearance === "light" ? DEFAULT_LIGHT_THEME_ID : DEFAULT_DARK_THEME_ID;
  const preferred = getThemeById(preferredId, registry);
  if (preferred && preferred.appearance === appearance) {
    return preferred;
  }

  const sameAppearance = registry.find(
    (theme) => theme.appearance === appearance
  );
  if (sameAppearance) {
    return sameAppearance;
  }

  if (registry.length > 0) {
    return registry[0];
  }

  return appearance === "light" ? BUILTIN_LIGHT_THEME : BUILTIN_DARK_THEME;
}
