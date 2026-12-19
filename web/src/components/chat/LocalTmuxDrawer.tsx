import React, { useCallback, useEffect, useRef, useState } from "react";
import type { HydraClient, VaultKeyManager } from "@hydra/protocol";
import { useTranslation } from "../../i18n/index.js";

export const TMUX_QUICK_KEYS = ["y", "n", "Enter", "C-c"] as const;

export interface LocalTmuxDrawerProps {
  client: HydraClient;
  vault: VaultKeyManager;
  machineId: string;
  paneId: string;
  onRequestUnlock: () => void;
  onSessionChanged: () => void;
  onError: (message: string) => void;
}

export function LocalTmuxDrawer({
  client,
  vault,
  machineId,
  paneId,
  onRequestUnlock,
  onSessionChanged,
  onError,
}: LocalTmuxDrawerProps) {
  const { t } = useTranslation();
  const [tmuxTail, setTmuxTail] = useState("");
  const [tmuxLoading, setTmuxLoading] = useState(false);
  const [tmuxBusyKey, setTmuxBusyKey] = useState<string | null>(null);
  const tmuxReqSeqRef = useRef(0);
  const refreshTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const unmountedRef = useRef(false);

  const clearRefreshTimer = useCallback(() => {
    if (refreshTimerRef.current !== null) {
      clearTimeout(refreshTimerRef.current);
      refreshTimerRef.current = null;
    }
  }, []);

  useEffect(() => {
    unmountedRef.current = false;
    return () => {
      unmountedRef.current = true;
      tmuxReqSeqRef.current += 1;
      clearRefreshTimer();
    };
  }, [clearRefreshTimer]);

  const loadTmuxTail = useCallback(async () => {
    if (!paneId) return;
    const reqId = ++tmuxReqSeqRef.current;
    setTmuxLoading(true);
    try {
      const resp = await client.rpc<{ output: string }>(machineId, "tmux_tail", {
        pane_id: paneId,
        lines: 20,
      });
      if (unmountedRef.current || reqId !== tmuxReqSeqRef.current) return;
      if (resp.error) {
        onError(`${resp.error.code}: ${resp.error.message}`);
      } else {
        setTmuxTail(resp.payload?.output ?? "");
      }
    } catch (e) {
      if (unmountedRef.current || reqId !== tmuxReqSeqRef.current) return;
      onError(e instanceof Error ? e.message : t("chat.tmux.fetchFailed"));
    } finally {
      if (!unmountedRef.current && reqId === tmuxReqSeqRef.current) {
        setTmuxLoading(false);
      }
    }
  }, [client, machineId, onError, paneId, t]);

  useEffect(() => {
    void loadTmuxTail();
  }, [loadTmuxTail]);

  const sendTmuxKey = async (key: (typeof TMUX_QUICK_KEYS)[number]) => {
    if (!paneId) return;
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setTmuxBusyKey(key);
    onError("");
    try {
      const signed = await vault.signWriteEnvelope(machineId, "tmux_send_keys", {
        pane_id: paneId,
        key,
      });
      const resp = await client.rpc(machineId, "tmux_send_keys", signed);
      if (unmountedRef.current) return;
      if (resp.error) {
        onError(`${resp.error.code}: ${resp.error.message}`);
      } else {
        clearRefreshTimer();
        refreshTimerRef.current = setTimeout(() => {
          refreshTimerRef.current = null;
          if (!unmountedRef.current) {
            void loadTmuxTail();
          }
        }, 250);
        onSessionChanged();
      }
    } catch (e) {
      if (unmountedRef.current) return;
      onError(e instanceof Error ? e.message : t("chat.tmux.sendKeyFailed"));
    } finally {
      if (!unmountedRef.current) {
        setTmuxBusyKey(null);
      }
    }
  };

  return (
    <section className="shrink-0 border-b border-line-subtle bg-surface-subtle px-3 py-2.5 space-y-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="text-[11px] font-mono text-warning">
          {t("chat.tmux.banner", { pane: paneId })}
        </span>
        <div className="flex flex-wrap items-center gap-1.5">
          {TMUX_QUICK_KEYS.map((key) => (
            <button
              key={key}
              type="button"
              disabled={tmuxBusyKey !== null}
              onClick={() => void sendTmuxKey(key)}
              className="rounded border border-line bg-surface hover:bg-hover disabled:opacity-50 px-2 py-0.5 text-[11px] font-mono text-fg transition"
            >
              {key}
            </button>
          ))}
          <button
            type="button"
            disabled={tmuxLoading}
            onClick={() => void loadTmuxTail()}
            className="rounded border border-line bg-surface hover:bg-hover px-2 py-0.5 text-[11px] text-fg-muted hover:text-fg disabled:opacity-50 transition"
          >
            {tmuxLoading ? "..." : t("common.refresh")}
          </button>
        </div>
      </div>
      <pre className="max-h-44 overflow-auto rounded-lg border border-line-subtle bg-code p-2.5 font-mono text-[11px] leading-4 text-code-fg whitespace-pre-wrap break-all">
        {tmuxTail || (tmuxLoading ? t("chat.tmux.capturing") : t("chat.tmux.empty"))}
      </pre>
    </section>
  );
}
