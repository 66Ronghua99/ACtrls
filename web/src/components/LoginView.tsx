import React, { useState } from "react";
import { Languages } from "lucide-react";
import type { HydraClient } from "@hydra/protocol";
import { useTranslation } from "../i18n/index.js";

interface Props {
  client: HydraClient;
  onLoggedIn: (meta: { vault_salt: string; owner_pubkey: string }) => void;
}

export function LoginView({ client, onLoggedIn }: Props) {
  const { t, locale, toggleLocale } = useTranslation();
  const [password, setPassword] = useState("");
  const [totp, setTotp] = useState("");
  const [recovery, setRecovery] = useState("");
  const [useRecovery, setUseRecovery] = useState(false);
  const [deviceLabel, setDeviceLabel] = useState(() => navigator.platform || "Web Browser");
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    setError("");
    setLoading(true);
    try {
      const res = await client.login({
        password,
        totp_code: useRecovery ? undefined : totp.trim(),
        recovery_code: useRecovery ? recovery.trim() : undefined,
        device_label: deviceLabel.trim() || "Web Browser",
      });
      setPassword("");
      setTotp("");
      setRecovery("");
      onLoggedIn({ vault_salt: res.vault_salt, owner_pubkey: res.owner_pubkey });
    } catch (err) {
      setError(err instanceof Error ? err.message : t("login.failed"));
    } finally {
      setLoading(false);
    }
  };

  return (
    <div className="min-h-dvh flex items-center justify-center p-4 bg-canvas">
      <form
        onSubmit={submit}
        className="w-full max-w-sm rounded-2xl border border-line bg-surface p-6 space-y-4 shadow-2xl"
      >
        <div className="flex items-start justify-between gap-3">
          <div>
            <h1 className="text-lg font-semibold tracking-tight text-fg">Hydra</h1>
            <p className="text-xs text-fg-muted mt-0.5">{t("login.tagline")}</p>
          </div>
          <button
            type="button"
            data-testid="login-locale-toggle"
            onClick={toggleLocale}
            aria-label={t("locale.toggleAria")}
            title={t("locale.switchTo", { lang: locale === "zh-CN" ? "English" : "简体中文" })}
            className="inline-flex items-center gap-1 rounded-lg border border-line bg-surface-subtle hover:bg-hover px-2 py-1 text-[11px] font-medium text-fg-secondary hover:text-fg transition shrink-0"
          >
            <Languages className="h-3.5 w-3.5" />
            <span>{locale === "zh-CN" ? "EN" : "中文"}</span>
          </button>
        </div>

        {error && (
          <div
            role="alert"
            className="rounded-lg bg-danger-subtle border border-danger-line px-3 py-2 text-xs text-danger"
          >
            {error}
          </div>
        )}

        <label className="block space-y-1.5">
          <span className="text-[11px] font-medium text-fg-muted">{t("login.ownerPassword")}</span>
          <input
            type="password"
            required
            autoComplete="current-password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            className="w-full rounded-lg bg-input border border-line px-3 py-2 text-sm text-fg placeholder:text-fg-faint focus:border-line-strong focus:outline-none"
          />
        </label>

        {!useRecovery ? (
          <label className="block space-y-1.5">
            <span className="text-[11px] font-medium text-fg-muted">{t("login.totpCode")}</span>
            <input
              type="text"
              inputMode="numeric"
              autoComplete="one-time-code"
              required
              maxLength={6}
              value={totp}
              onChange={(e) => setTotp(e.target.value)}
              placeholder="123456"
              className="w-full rounded-lg bg-input border border-line px-3 py-2 text-sm tracking-widest tabular-nums text-fg placeholder:text-fg-faint focus:border-line-strong focus:outline-none"
            />
          </label>
        ) : (
          <label className="block space-y-1.5">
            <span className="text-[11px] font-medium text-fg-muted">{t("login.recoveryCode")}</span>
            <input
              type="text"
              required
              autoComplete="off"
              value={recovery}
              onChange={(e) => setRecovery(e.target.value)}
              placeholder="ABCDE-12345"
              className="w-full rounded-lg bg-input border border-line px-3 py-2 text-sm font-mono text-fg placeholder:text-fg-faint focus:border-line-strong focus:outline-none"
            />
          </label>
        )}

        <label className="block space-y-1.5">
          <span className="text-[11px] font-medium text-fg-muted">{t("login.deviceName")}</span>
          <input
            type="text"
            value={deviceLabel}
            onChange={(e) => setDeviceLabel(e.target.value)}
            className="w-full rounded-lg bg-input border border-line px-3 py-2 text-sm text-fg placeholder:text-fg-faint focus:border-line-strong focus:outline-none"
          />
        </label>

        <button
          type="submit"
          disabled={loading}
          className="w-full rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 py-2.5 text-sm font-semibold text-accent-fg transition"
        >
          {loading ? t("login.signingIn") : t("login.signIn")}
        </button>

        <button
          type="button"
          onClick={() => {
            setError("");
            setUseRecovery((v) => !v);
          }}
          className="w-full text-center text-xs text-fg-muted hover:text-fg transition"
        >
          {useRecovery ? t("login.useTotpInstead") : t("login.useRecoveryInstead")}
        </button>
      </form>
    </div>
  );
}
