import React, { useState } from "react";
import type { ACtrlsClient } from "@actrls/protocol";

interface Props {
  client: ACtrlsClient;
  onLoggedIn: (meta: { vault_salt: string; owner_pubkey: string }) => void;
}

export function LoginView({ client, onLoggedIn }: Props) {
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
      setError(err instanceof Error ? err.message : "Login failed");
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
        <div>
          <h1 className="text-lg font-semibold tracking-tight text-fg">Hydra</h1>
          <p className="text-xs text-fg-muted mt-0.5">Personal Coding Agent Control Plane</p>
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
          <span className="text-[11px] font-medium text-fg-muted">Owner Password</span>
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
            <span className="text-[11px] font-medium text-fg-muted">6-Digit TOTP Code</span>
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
            <span className="text-[11px] font-medium text-fg-muted">Single-Use Recovery Code</span>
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
          <span className="text-[11px] font-medium text-fg-muted">Device Name</span>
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
          {loading ? "Signing in..." : "Sign In"}
        </button>

        <button
          type="button"
          onClick={() => {
            setError("");
            setUseRecovery((v) => !v);
          }}
          className="w-full text-center text-xs text-fg-muted hover:text-fg transition"
        >
          {useRecovery ? "Use Authenticator TOTP instead" : "Lost authenticator? Use recovery code"}
        </button>
      </form>
    </div>
  );
}
