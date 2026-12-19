import React, { useMemo } from "react";
import { Check, Languages, Monitor, Moon, Palette, SlidersHorizontal, Sun } from "lucide-react";
import { useTheme, type ThemeAppearance, type ThemeDefinition } from "../theme/index.js";
import { useTranslation } from "../i18n/index.js";

const SWATCH_KEYS = ["canvas", "surface", "elevated", "accent", "text"] as const;

function handleRadioGroupKeyDown(
  e: React.KeyboardEvent<HTMLDivElement>,
  count: number,
  currentIndex: number,
  onSelectIndex: (index: number) => void
): void {
  if (count <= 1) return;
  let nextIndex: number | null = null;
  if (e.key === "ArrowRight" || e.key === "ArrowDown") {
    nextIndex = (currentIndex + 1) % count;
  } else if (e.key === "ArrowLeft" || e.key === "ArrowUp") {
    nextIndex = (currentIndex - 1 + count) % count;
  } else if (e.key === "Home") {
    nextIndex = 0;
  } else if (e.key === "End") {
    nextIndex = count - 1;
  }
  if (nextIndex === null) return;
  e.preventDefault();
  onSelectIndex(nextIndex);
  const radios = e.currentTarget.querySelectorAll<HTMLButtonElement>('[role="radio"]');
  radios[nextIndex]?.focus();
}

interface ThemePresetCardProps {
  theme: ThemeDefinition;
  selected: boolean;
  isCurrentlyActive: boolean;
  tabIndex: number;
  onSelect: () => void;
}

function ThemePresetCard({
  theme,
  selected,
  isCurrentlyActive,
  tabIndex,
  onSelect,
}: ThemePresetCardProps) {
  const { t } = useTranslation();
  const { preview } = theme;
  const isLight = theme.appearance === "light";
  const swatchLabels: Record<(typeof SWATCH_KEYS)[number], string> = {
    canvas: t("appearance.swatch.canvas"),
    surface: t("appearance.swatch.surface"),
    elevated: t("appearance.swatch.elevated"),
    accent: t("appearance.swatch.accent"),
    text: t("appearance.swatch.text"),
  };

  return (
    <button
      type="button"
      role="radio"
      aria-checked={selected}
      tabIndex={tabIndex}
      data-theme-card={theme.id}
      onClick={onSelect}
      className={`group w-full rounded-xl border p-3 text-left transition focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-line ${
        selected
          ? "border-accent-line bg-accent-subtle ring-1 ring-accent-line"
          : "border-line-subtle bg-surface-subtle hover:border-line hover:bg-hover"
      }`}
    >
      {/* Mini UI Preview */}
      <div
        aria-hidden="true"
        className="rounded-lg p-2 mb-2.5 border border-line-subtle overflow-hidden"
        style={{ backgroundColor: preview.canvas }}
      >
        <div className="flex items-stretch gap-1.5 h-12">
          <div
            className="w-8 rounded-md p-1.5 flex flex-col gap-1 shrink-0"
            style={{ backgroundColor: preview.surface }}
          >
            <span
              className="h-1 w-4 rounded-full opacity-80"
              style={{ backgroundColor: preview.accent }}
            />
            <span
              className="h-1 w-full rounded-full opacity-35"
              style={{ backgroundColor: preview.text }}
            />
            <span
              className="h-1 w-3/4 rounded-full opacity-25"
              style={{ backgroundColor: preview.text }}
            />
          </div>
          <div
            className="flex-1 rounded-md p-1.5 flex flex-col justify-between min-w-0"
            style={{ backgroundColor: preview.surface }}
          >
            <div className="flex items-center justify-between gap-1">
              <span
                className="h-1.5 w-12 rounded-full opacity-85"
                style={{ backgroundColor: preview.text }}
              />
              <span
                className="h-2.5 w-6 rounded-sm"
                style={{ backgroundColor: preview.accent }}
              />
            </div>
            <div
              className="rounded px-1.5 py-1 flex items-center gap-1"
              style={{ backgroundColor: preview.elevated }}
            >
              <span
                className="h-1 w-10 rounded-full opacity-60"
                style={{ backgroundColor: preview.text }}
              />
              <span
                className="h-1 w-6 rounded-full opacity-35"
                style={{ backgroundColor: preview.text }}
              />
            </div>
          </div>
        </div>
      </div>

      {/* Header Row: Name + Badges + Checkmark */}
      <div className="flex items-start justify-between gap-2">
        <div className="min-w-0 space-y-0.5">
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="text-xs font-semibold text-fg truncate">{theme.name}</span>
            <span className="inline-flex items-center gap-1 rounded-md border border-line-subtle bg-elevated px-1.5 py-0.5 text-[10px] font-medium text-fg-muted">
              {isLight ? <Sun className="h-2.5 w-2.5" /> : <Moon className="h-2.5 w-2.5" />}
              <span>{isLight ? t("common.light") : t("common.dark")}</span>
            </span>
            {isCurrentlyActive && (
              <span className="rounded-md border border-success-line bg-success-subtle px-1.5 py-0.5 text-[10px] font-medium text-success">
                {t("common.active")}
              </span>
            )}
          </div>
          <p className="text-[11px] text-fg-muted leading-snug">{theme.description}</p>
        </div>

        <span
          aria-hidden="true"
          className={`mt-0.5 h-4 w-4 rounded-full inline-flex items-center justify-center shrink-0 transition ${
            selected
              ? "bg-accent text-accent-fg"
              : "border border-line bg-surface text-transparent"
          }`}
        >
          <Check className="h-2.5 w-2.5 stroke-[3]" />
        </span>
      </div>

      {/* Color Swatch Strip */}
      <div className="mt-2.5 flex items-center gap-1.5" aria-hidden="true">
        {SWATCH_KEYS.map((key) => (
          <span
            key={key}
            data-swatch={key}
            title={`${swatchLabels[key]}: ${preview[key]}`}
            className="h-3.5 w-3.5 rounded-full border border-line"
            style={{ backgroundColor: preview[key] }}
          />
        ))}
      </div>
    </button>
  );
}

export function AppearanceSection() {
  const { t, locale, locales, setLocale } = useTranslation();
  const {
    preference,
    resolvedTheme,
    appearance,
    systemAppearance,
    themes,
    setMode,
    setTheme,
    setSystemPair,
  } = useTheme();
  const formatAppearance = (a: ThemeAppearance): string =>
    a === "light" ? t("common.light") : t("common.dark");
  const activeLocaleIdx = Math.max(
    0,
    locales.findIndex((item) => item.id === locale)
  );

  const { lightThemes, darkThemes } = useMemo(() => {
    const light: ThemeDefinition[] = [];
    const dark: ThemeDefinition[] = [];
    for (const theme of themes) {
      if (theme.appearance === "light") {
        light.push(theme);
      } else {
        dark.push(theme);
      }
    }
    return { lightThemes: light, darkThemes: dark };
  }, [themes]);

  const isSystemMode = preference.mode === "system";

  return (
    <div data-testid="appearance-section" className="flex-1 min-h-0 flex flex-col">
      {/* Section Sub-Header */}
      <div className="shrink-0 flex flex-wrap items-center justify-between gap-2 border-b border-line-subtle px-5 py-3 bg-surface-subtle">
        <div className="flex items-center gap-2.5 min-w-0">
          <Palette className="h-3.5 w-3.5 text-accent-text shrink-0" />
          <div className="min-w-0">
            <h3 className="text-xs font-semibold tracking-tight text-fg truncate">
              {t("appearance.headerTitle")}
            </h3>
            <p className="text-[11px] text-fg-muted truncate">
              {isSystemMode
                ? t("appearance.followingOs", {
                    appearance: formatAppearance(systemAppearance),
                    theme: resolvedTheme.name,
                  })
                : t("appearance.fixedActive", { theme: resolvedTheme.name })}
            </p>
          </div>
        </div>

        <span
          data-testid="appearance-active-pill"
          className="inline-flex items-center gap-1.5 rounded-lg border border-line-subtle bg-elevated px-2.5 py-1 text-[11px] font-medium text-fg-secondary shrink-0"
        >
          {appearance === "light" ? (
            <Sun className="h-3 w-3 text-warning" />
          ) : (
            <Moon className="h-3 w-3 text-accent-text" />
          )}
          <span>{resolvedTheme.name}</span>
        </span>
      </div>

      {/* Scrollable Body */}
      <div className="flex-1 min-h-0 overflow-y-auto px-5 py-4 space-y-5">
        {/* Language Selector */}
        <div className="space-y-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <div className="inline-flex items-center gap-1.5 text-xs font-semibold text-fg">
                <Languages className="h-3.5 w-3.5 text-accent-text shrink-0" />
                <span>{t("locale.label")}</span>
              </div>
              <p className="text-[11px] text-fg-muted mt-0.5">{t("locale.description")}</p>
            </div>
          </div>

          <div
            data-testid="locale-selector"
            role="radiogroup"
            aria-label={t("locale.label")}
            onKeyDown={(e) =>
              handleRadioGroupKeyDown(e, locales.length, activeLocaleIdx, (idx) => {
                const chosen = locales[idx];
                if (chosen) setLocale(chosen.id);
              })
            }
            className="grid grid-cols-1 sm:grid-cols-2 gap-2"
          >
            {locales.map((item, idx) => {
              const selected = locale === item.id;
              return (
                <button
                  key={item.id}
                  type="button"
                  role="radio"
                  aria-checked={selected}
                  tabIndex={idx === activeLocaleIdx ? 0 : -1}
                  data-testid={`locale-option-${item.id}`}
                  onClick={() => setLocale(item.id)}
                  className={`rounded-xl border p-3 text-left transition ${
                    selected
                      ? "border-accent-line bg-accent-subtle text-fg"
                      : "border-line-subtle bg-surface-subtle text-fg-secondary hover:border-line hover:bg-hover"
                  }`}
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-xs font-semibold">{item.nativeLabel}</span>
                    {selected && (
                      <Check
                        className="h-3.5 w-3.5 text-accent-text shrink-0"
                        aria-hidden="true"
                      />
                    )}
                  </div>
                  <p className="text-[11px] text-fg-muted mt-0.5">{item.englishLabel}</p>
                </button>
              );
            })}
          </div>
        </div>

        {/* Mode Selector */}
        <div className="space-y-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <div className="text-xs font-semibold text-fg">{t("appearance.themeMode")}</div>
              <p className="text-[11px] text-fg-muted mt-0.5">
                {t("appearance.themeModeDesc")}
              </p>
            </div>
            <span className="inline-flex items-center gap-1 rounded-md border border-line-subtle bg-surface-subtle px-2 py-0.5 text-[10.5px] text-fg-muted">
              <Monitor className="h-3 w-3 shrink-0" />
              <span>{t("appearance.osLabel", { appearance: formatAppearance(systemAppearance) })}</span>
            </span>
          </div>

          <div
            role="radiogroup"
            aria-label={t("appearance.themeModeAria")}
            onKeyDown={(e) =>
              handleRadioGroupKeyDown(e, 2, isSystemMode ? 0 : 1, (idx) =>
                setMode(idx === 0 ? "system" : "fixed")
              )
            }
            className="grid grid-cols-1 sm:grid-cols-2 gap-2"
          >
            <button
              type="button"
              role="radio"
              aria-checked={isSystemMode}
              tabIndex={isSystemMode ? 0 : -1}
              onClick={() => setMode("system")}
              className={`rounded-xl border p-3 text-left transition ${
                isSystemMode
                  ? "border-accent-line bg-accent-subtle text-fg"
                  : "border-line-subtle bg-surface-subtle text-fg-secondary hover:border-line hover:bg-hover"
              }`}
            >
              <div className="flex items-center justify-between gap-2">
                <span className="inline-flex items-center gap-1.5 text-xs font-semibold">
                  <Monitor className="h-3.5 w-3.5 text-accent-text shrink-0" />
                  <span>{t("appearance.followSystem")}</span>
                </span>
                {isSystemMode && (
                  <Check className="h-3.5 w-3.5 text-accent-text shrink-0" aria-hidden="true" />
                )}
              </div>
              <p className="text-[11px] text-fg-muted mt-1 leading-snug">
                {t("appearance.followSystemDesc")}
              </p>
            </button>

            <button
              type="button"
              role="radio"
              aria-checked={!isSystemMode}
              tabIndex={!isSystemMode ? 0 : -1}
              onClick={() => setMode("fixed")}
              className={`rounded-xl border p-3 text-left transition ${
                !isSystemMode
                  ? "border-accent-line bg-accent-subtle text-fg"
                  : "border-line-subtle bg-surface-subtle text-fg-secondary hover:border-line hover:bg-hover"
              }`}
            >
              <div className="flex items-center justify-between gap-2">
                <span className="inline-flex items-center gap-1.5 text-xs font-semibold">
                  <SlidersHorizontal className="h-3.5 w-3.5 text-accent-text shrink-0" />
                  <span>{t("appearance.fixedTheme")}</span>
                </span>
                {!isSystemMode && (
                  <Check className="h-3.5 w-3.5 text-accent-text shrink-0" aria-hidden="true" />
                )}
              </div>
              <p className="text-[11px] text-fg-muted mt-1 leading-snug">
                {t("appearance.fixedThemeDesc")}
              </p>
            </button>
          </div>
        </div>

        {/* Registry-Driven Theme Presets */}
        {isSystemMode ? (
          <div className="space-y-4">
            {lightThemes.length > 0 && (() => {
              const activeIdx = Math.max(
                0,
                lightThemes.findIndex((t) => t.id === preference.lightThemeId)
              );
              return (
                <div className="space-y-2">
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-1.5 text-xs font-semibold text-fg">
                      <Sun className="h-3.5 w-3.5 text-warning shrink-0" />
                      <span>{t("appearance.daytimeLight")}</span>
                      {systemAppearance === "light" && (
                        <span className="rounded-md border border-success-line bg-success-subtle px-1.5 py-0.5 text-[10px] font-medium text-success">
                          {t("appearance.activeNow")}
                        </span>
                      )}
                    </div>
                    <span className="text-[11px] text-fg-muted">{t("appearance.usedWhenOsLight")}</span>
                  </div>

                  <div
                    role="radiogroup"
                    aria-label={t("appearance.daytimeLightAria")}
                    onKeyDown={(e) =>
                      handleRadioGroupKeyDown(e, lightThemes.length, activeIdx, (idx) =>
                        setSystemPair("light", lightThemes[idx].id)
                      )
                    }
                    className="grid grid-cols-1 sm:grid-cols-2 gap-2.5"
                  >
                    {lightThemes.map((theme, idx) => (
                      <ThemePresetCard
                        key={theme.id}
                        theme={theme}
                        selected={preference.lightThemeId === theme.id}
                        isCurrentlyActive={resolvedTheme.id === theme.id}
                        tabIndex={idx === activeIdx ? 0 : -1}
                        onSelect={() => setSystemPair("light", theme.id)}
                      />
                    ))}
                  </div>
                </div>
              );
            })()}

            {darkThemes.length > 0 && (() => {
              const activeIdx = Math.max(
                0,
                darkThemes.findIndex((t) => t.id === preference.darkThemeId)
              );
              return (
                <div className="space-y-2">
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-1.5 text-xs font-semibold text-fg">
                      <Moon className="h-3.5 w-3.5 text-accent-text shrink-0" />
                      <span>{t("appearance.nighttimeDark")}</span>
                      {systemAppearance === "dark" && (
                        <span className="rounded-md border border-success-line bg-success-subtle px-1.5 py-0.5 text-[10px] font-medium text-success">
                          {t("appearance.activeNow")}
                        </span>
                      )}
                    </div>
                    <span className="text-[11px] text-fg-muted">{t("appearance.usedWhenOsDark")}</span>
                  </div>

                  <div
                    role="radiogroup"
                    aria-label={t("appearance.nighttimeDarkAria")}
                    onKeyDown={(e) =>
                      handleRadioGroupKeyDown(e, darkThemes.length, activeIdx, (idx) =>
                        setSystemPair("dark", darkThemes[idx].id)
                      )
                    }
                    className="grid grid-cols-1 sm:grid-cols-2 gap-2.5"
                  >
                    {darkThemes.map((theme, idx) => (
                      <ThemePresetCard
                        key={theme.id}
                        theme={theme}
                        selected={preference.darkThemeId === theme.id}
                        isCurrentlyActive={resolvedTheme.id === theme.id}
                        tabIndex={idx === activeIdx ? 0 : -1}
                        onSelect={() => setSystemPair("dark", theme.id)}
                      />
                    ))}
                  </div>
                </div>
              );
            })()}
          </div>
        ) : (() => {
          const activeIdx = Math.max(
            0,
            themes.findIndex((t) => t.id === preference.themeId)
          );
          return (
            <div className="space-y-2">
              <div className="flex items-center justify-between gap-2">
                <div className="text-xs font-semibold text-fg">{t("appearance.themePresets")}</div>
                <span className="text-[11px] text-fg-muted tabular-nums">
                  {themes.length === 1
                    ? t("appearance.themeCountOne", { count: themes.length })
                    : t("appearance.themeCountMany", { count: themes.length })}
                </span>
              </div>

              <div
                role="radiogroup"
                aria-label={t("appearance.fixedPresetsAria")}
                onKeyDown={(e) =>
                  handleRadioGroupKeyDown(e, themes.length, activeIdx, (idx) =>
                    setTheme(themes[idx].id)
                  )
                }
                className="grid grid-cols-1 sm:grid-cols-2 gap-2.5"
              >
                {themes.map((theme, idx) => (
                  <ThemePresetCard
                    key={theme.id}
                    theme={theme}
                    selected={preference.themeId === theme.id}
                    isCurrentlyActive={resolvedTheme.id === theme.id}
                    tabIndex={idx === activeIdx ? 0 : -1}
                    onSelect={() => setTheme(theme.id)}
                  />
                ))}
              </div>
            </div>
          );
        })()}
      </div>

      {/* Section Footer */}
      <div className="shrink-0 flex items-center justify-between gap-2 border-t border-line-subtle bg-surface-subtle px-5 py-3">
        <span className="text-[11px] text-fg-muted">
          {t("appearance.footerNote")}
        </span>
      </div>
    </div>
  );
}
