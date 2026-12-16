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
  THEME_REGISTRY,
  getThemeById,
  resolveAppearanceFallback,
  type ThemeAppearance,
  type ThemeDefinition,
  type ThemeId,
} from "./registry.js";
import {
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

export interface ThemeContextValue {
  preference: ThemePreference;
  resolvedTheme: ThemeDefinition;
  appearance: ThemeAppearance;
  systemAppearance: ThemeAppearance;
  themes: readonly ThemeDefinition[];
  setMode: (mode: ThemeMode) => void;
  setTheme: (themeId: ThemeId) => void;
  setSystemPair: (appearance: ThemeAppearance, themeId: ThemeId) => void;
}

export interface ThemeProviderProps {
  children?: React.ReactNode;
  registry?: readonly ThemeDefinition[];
}

const useIsomorphicLayoutEffect =
  typeof window !== "undefined" ? useLayoutEffect : useEffect;

const FALLBACK_THEME = resolveAppearanceFallback("dark", THEME_REGISTRY);

const DEFAULT_CONTEXT_VALUE: ThemeContextValue = {
  preference: DEFAULT_THEME_PREFERENCE,
  resolvedTheme: FALLBACK_THEME,
  appearance: FALLBACK_THEME.appearance,
  systemAppearance: "dark",
  themes: THEME_REGISTRY,
  setMode: () => {},
  setTheme: () => {},
  setSystemPair: () => {},
};

const ThemeContext = createContext<ThemeContextValue>(DEFAULT_CONTEXT_VALUE);

function detectSystemAppearance(): ThemeAppearance {
  if (
    typeof window === "undefined" ||
    typeof window.matchMedia !== "function"
  ) {
    return "dark";
  }
  try {
    return window.matchMedia("(prefers-color-scheme: light)").matches
      ? "light"
      : "dark";
  } catch {
    return "dark";
  }
}

function preferencesEqual(a: ThemePreference, b: ThemePreference): boolean {
  return (
    a.mode === b.mode &&
    a.themeId === b.themeId &&
    a.lightThemeId === b.lightThemeId &&
    a.darkThemeId === b.darkThemeId
  );
}

export function ThemeProvider({
  children,
  registry = THEME_REGISTRY,
}: ThemeProviderProps): React.ReactElement {
  const [preference, setPreference] = useState<ThemePreference>(() =>
    loadThemePreference(undefined, registry)
  );
  const [systemAppearance, setSystemAppearance] = useState<ThemeAppearance>(() =>
    detectSystemAppearance()
  );

  // Re-sanitize preference if a custom registry prop changes dynamically.
  useEffect(() => {
    setPreference((prev) => {
      const next = sanitizeThemePreference(prev, registry);
      return preferencesEqual(prev, next) ? prev : next;
    });
  }, [registry]);

  // Listen for OS light/dark appearance changes.
  useEffect(() => {
    if (
      typeof window === "undefined" ||
      typeof window.matchMedia !== "function"
    ) {
      return;
    }
    let mql: MediaQueryList;
    try {
      mql = window.matchMedia("(prefers-color-scheme: dark)");
    } catch {
      return;
    }

    const handleChange = (event?: MediaQueryListEvent) => {
      if (typeof event?.matches === "boolean") {
        setSystemAppearance(event.matches ? "dark" : "light");
      } else {
        setSystemAppearance(detectSystemAppearance());
      }
    };

    if (typeof mql.addEventListener === "function") {
      mql.addEventListener("change", handleChange);
      return () => mql.removeEventListener("change", handleChange);
    }

    // Legacy Safari (< 14) fallback.
    if (typeof mql.addListener === "function") {
      mql.addListener(handleChange);
      return () => mql.removeListener(handleChange);
    }
    return;
  }, []);

  // Synchronize theme preference across open tabs.
  useEffect(() => {
    if (typeof window === "undefined") {
      return;
    }
    const handleStorage = (event: StorageEvent) => {
      if (event.key === null) {
        const next = sanitizeThemePreference(null, registry);
        setPreference((prev) => (preferencesEqual(prev, next) ? prev : next));
        return;
      }
      if (event.key !== THEME_STORAGE_KEY) {
        return;
      }
      const next = sanitizeThemePreference(event.newValue, registry);
      setPreference((prev) => (preferencesEqual(prev, next) ? prev : next));
    };
    window.addEventListener("storage", handleStorage);
    return () => window.removeEventListener("storage", handleStorage);
  }, [registry]);

  const resolvedTheme = useMemo(
    () => resolveEffectiveTheme(preference, systemAppearance, registry),
    [preference, systemAppearance, registry]
  );

  useIsomorphicLayoutEffect(() => {
    applyThemeToDocument(resolvedTheme);
  }, [resolvedTheme]);

  const setMode = useCallback(
    (mode: ThemeMode) => {
      if (mode !== "system" && mode !== "fixed") return;
      setPreference((prev) => {
        const next = sanitizeThemePreference({ ...prev, mode }, registry);
        if (preferencesEqual(prev, next)) return prev;
        saveThemePreference(next);
        return next;
      });
    },
    [registry]
  );

  const setTheme = useCallback(
    (themeId: ThemeId) => {
      const match = getThemeById(themeId, registry);
      if (!match) return;
      setPreference((prev) => {
        const next = sanitizeThemePreference(
          { ...prev, mode: "fixed", themeId: match.id },
          registry
        );
        if (preferencesEqual(prev, next)) return prev;
        saveThemePreference(next);
        return next;
      });
    },
    [registry]
  );

  const setSystemPair = useCallback(
    (appearance: ThemeAppearance, themeId: ThemeId) => {
      const match = getThemeById(themeId, registry);
      if (!match || match.appearance !== appearance) return;
      setPreference((prev) => {
        const patch =
          appearance === "light"
            ? { lightThemeId: match.id }
            : { darkThemeId: match.id };
        const next = sanitizeThemePreference({ ...prev, ...patch }, registry);
        if (preferencesEqual(prev, next)) return prev;
        saveThemePreference(next);
        return next;
      });
    },
    [registry]
  );

  const value = useMemo<ThemeContextValue>(
    () => ({
      preference,
      resolvedTheme,
      appearance: resolvedTheme.appearance,
      systemAppearance,
      themes: registry,
      setMode,
      setTheme,
      setSystemPair,
    }),
    [
      preference,
      resolvedTheme,
      systemAppearance,
      registry,
      setMode,
      setTheme,
      setSystemPair,
    ]
  );

  return (
    <ThemeContext.Provider value={value}>{children}</ThemeContext.Provider>
  );
}

export function useTheme(): ThemeContextValue {
  return useContext(ThemeContext);
}
