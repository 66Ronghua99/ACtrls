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
      className="fixed inset-0 z-50 flex items-end sm:items-center justify-center bg-overlay backdrop-blur-xs p-0 sm:p-4"
      role="dialog"
      aria-modal="true"
      aria-label="Unlock Control Signing Key"
    >
      <form
        onSubmit={submit}
        className="w-full sm:max-w-sm rounded-t-2xl sm:rounded-2xl border border-line bg-surface p-5 space-y-4 shadow-2xl safe-pb"
      >
        <h2 className="text-sm font-semibold tracking-tight text-fg">
          Unlock Control Signing Key
        </h2>
        <p className="text-xs text-fg-muted leading-relaxed">
          Control commands (send prompt, abort, create session, mode switch, tmux keys) are signed
          locally with your Ed25519 key and verified independently by each agent-server.
        </p>
        {err && (
          <div
            role="alert"
            className="rounded-lg bg-danger-subtle border border-danger-line px-3 py-2 text-xs text-danger"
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
          className="w-full rounded-lg bg-input border border-line px-3 py-2 text-sm text-fg placeholder:text-fg-faint focus:border-line-strong focus:outline-none"
        />
        <label className="flex items-start gap-2 text-xs text-fg-muted cursor-pointer">
          <input
            type="checkbox"
            checked={remember}
            onChange={(e) => setRemember(e.target.checked)}
            className="mt-0.5 accent-accent"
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
            className="rounded-lg px-3 py-2 text-xs text-fg-muted hover:text-fg disabled:opacity-50 transition"
          >
            Cancel
          </button>
          <button
            type="submit"
            disabled={busy}
            className="rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 px-4 py-2 text-xs font-semibold text-accent-fg transition"
          >
            {busy ? "Deriving..." : "Unlock"}
          </button>
        </div>
      </form>
    </div>
  );
}
