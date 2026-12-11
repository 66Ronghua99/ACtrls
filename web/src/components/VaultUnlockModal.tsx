import React, { useEffect, useState } from "react";
import type { VaultKeyManager } from "@actrls/protocol";

interface Props {
  vault: VaultKeyManager;
  vaultSalt: string;
  ownerPubKey: string;
  onUnlocked: () => void;
  onClose: () => void;
}

export function VaultUnlockModal({
  vault,
  vaultSalt,
  ownerPubKey,
  onUnlocked,
  onClose,
}: Props) {
  const [passphrase, setPassphrase] = useState("");
  const [remember, setRemember] = useState(true);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");

  useEffect(() => {
    const onKeyDown = (ev: KeyboardEvent) => {
      if (ev.key === "Escape" && !busy) {
        onClose();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [busy, onClose]);

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setErr("");
    try {
      await vault.unlockWithPassphrase(passphrase, vaultSalt, remember, ownerPubKey);
      setPassphrase("");
      onUnlocked();
    } catch (e2) {
      setErr(e2 instanceof Error ? e2.message : "Failed to derive signing key");
    } finally {
      setBusy(false);
    }
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/70 p-4"
      role="dialog"
      aria-modal="true"
      aria-label="Unlock Control Signing Key"
    >
      <form
        onSubmit={submit}
        className="w-full max-w-sm rounded-2xl border border-slate-800 bg-slate-900 p-5 space-y-4 shadow-2xl"
      >
        <h2 className="text-base font-semibold text-white">Unlock Control Signing Key</h2>
        <p className="text-xs text-slate-400">
          Control commands (send prompt, abort, create session, mode switch, tmux keys) are signed
          locally with your Ed25519 key and verified independently by each agent-server.
        </p>
        {err && (
          <div
            role="alert"
            className="rounded-lg bg-red-950/60 border border-red-800 px-3 py-2 text-xs text-red-200"
          >
            {err}
          </div>
        )}
        <input
          type="password"
          required
          autoFocus
          autoComplete="off"
          placeholder="Vault Passphrase"
          value={passphrase}
          onChange={(e) => setPassphrase(e.target.value)}
          className="w-full rounded-lg bg-slate-950 border border-slate-700 px-3 py-2 text-sm text-white focus:border-sky-500 focus:outline-none"
        />
        <label className="flex items-start gap-2 text-xs text-slate-300 cursor-pointer">
          <input
            type="checkbox"
            checked={remember}
            onChange={(e) => setRemember(e.target.checked)}
            className="mt-0.5"
          />
          <span>
            Remember on this trusted device (stored as non-extractable Web Crypto key in IndexedDB;
            uncheck for RAM-only session)
          </span>
        </label>
        <div className="flex justify-end gap-2">
          <button
            type="button"
            disabled={busy}
            onClick={onClose}
            className="px-3 py-1.5 text-xs text-slate-400 hover:text-slate-200 disabled:opacity-50"
          >
            Cancel
          </button>
          <button
            type="submit"
            disabled={busy}
            className="rounded-lg bg-sky-600 hover:bg-sky-500 disabled:opacity-50 px-4 py-1.5 text-xs font-medium text-white transition"
          >
            {busy ? "Deriving..." : "Unlock"}
          </button>
        </div>
      </form>
    </div>
  );
}
