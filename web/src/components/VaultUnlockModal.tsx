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
      className="fixed inset-0 z-50 flex items-end sm:items-center justify-center bg-black/75 backdrop-blur-xs p-0 sm:p-4"
      role="dialog"
      aria-modal="true"
      aria-label="Unlock Control Signing Key"
    >
      <form
        onSubmit={submit}
        className="w-full sm:max-w-sm rounded-t-2xl sm:rounded-2xl border border-white/[0.08] bg-[#111318] p-5 space-y-4 shadow-2xl safe-pb"
      >
        <h2 className="text-sm font-semibold tracking-tight text-zinc-100">
          Unlock Control Signing Key
        </h2>
        <p className="text-xs text-zinc-400 leading-relaxed">
          Control commands (send prompt, abort, create session, mode switch, tmux keys) are signed
          locally with your Ed25519 key and verified independently by each agent-server.
        </p>
        {err && (
          <div
            role="alert"
            className="rounded-lg bg-rose-950/40 border border-rose-500/30 px-3 py-2 text-xs text-rose-200"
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
          className="w-full rounded-lg bg-[#090A0D] border border-white/[0.08] px-3 py-2 text-sm text-zinc-100 focus:border-white/25 focus:outline-none"
        />
        <label className="flex items-start gap-2 text-xs text-zinc-400 cursor-pointer">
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
            className="rounded-lg px-3 py-2 text-xs text-zinc-400 hover:text-zinc-100 disabled:opacity-50 transition"
          >
            Cancel
          </button>
          <button
            type="submit"
            disabled={busy}
            className="rounded-lg bg-zinc-100 hover:bg-white disabled:opacity-40 px-4 py-2 text-xs font-semibold text-zinc-950 transition"
          >
            {busy ? "Deriving..." : "Unlock"}
          </button>
        </div>
      </form>
    </div>
  );
}
