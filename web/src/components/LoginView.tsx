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
    <div className="min-h-screen flex items-center justify-center p-4 bg-slate-950">
      <form
        onSubmit={submit}
        className="w-full max-w-sm rounded-2xl border border-slate-800 bg-slate-900/90 p-6 space-y-4 shadow-xl"
      >
        <div>
          <h1 className="text-xl font-semibold text-white">ACtrls</h1>
          <p className="text-sm text-slate-400">Personal Coding Agent Control Plane</p>
        </div>

        {error && (
          <div
            role="alert"
            className="rounded-lg bg-red-950/60 border border-red-800 px-3 py-2 text-xs text-red-200"
          >
            {error}
          </div>
        )}

        <label className="block space-y-1">
          <span className="text-xs text-slate-300">Owner Password</span>
          <input
            type="password"
            required
            autoComplete="current-password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            className="w-full rounded-lg bg-slate-950 border border-slate-700 px-3 py-2 text-sm text-white focus:border-sky-500 focus:outline-none"
          />
        </label>

        {!useRecovery ? (
          <label className="block space-y-1">
            <span className="text-xs text-slate-300">6-Digit TOTP Code</span>
            <input
              type="text"
              inputMode="numeric"
              autoComplete="one-time-code"
              required
              maxLength={6}
              value={totp}
              onChange={(e) => setTotp(e.target.value)}
              placeholder="123456"
              className="w-full rounded-lg bg-slate-950 border border-slate-700 px-3 py-2 text-sm tracking-widest text-white focus:border-sky-500 focus:outline-none"
            />
          </label>
        ) : (
          <label className="block space-y-1">
            <span className="text-xs text-slate-300">Single-Use Recovery Code</span>
            <input
              type="text"
              required
              autoComplete="off"
              value={recovery}
              onChange={(e) => setRecovery(e.target.value)}
              placeholder="ABCDE-12345"
              className="w-full rounded-lg bg-slate-950 border border-slate-700 px-3 py-2 text-sm font-mono text-white focus:border-sky-500 focus:outline-none"
            />
          </label>
        )}

        <label className="block space-y-1">
          <span className="text-xs text-slate-300">Device Name</span>
          <input
            type="text"
            value={deviceLabel}
            onChange={(e) => setDeviceLabel(e.target.value)}
            className="w-full rounded-lg bg-slate-950 border border-slate-700 px-3 py-2 text-sm text-white focus:border-sky-500 focus:outline-none"
          />
        </label>

        <button
          type="submit"
          disabled={loading}
          className="w-full rounded-lg bg-sky-600 hover:bg-sky-500 disabled:opacity-50 py-2.5 text-sm font-medium text-white transition"
        >
          {loading ? "Signing in..." : "Sign In"}
        </button>

        <button
          type="button"
          onClick={() => {
            setError("");
            setUseRecovery((v) => !v);
          }}
          className="w-full text-center text-xs text-slate-400 hover:text-slate-200"
        >
          {useRecovery ? "Use Authenticator TOTP instead" : "Lost authenticator? Use recovery code"}
        </button>
      </form>
    </div>
  );
}
