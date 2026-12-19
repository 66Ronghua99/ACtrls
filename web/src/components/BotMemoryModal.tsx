import React, { useEffect, useState } from "react";
import { BookOpen, Save, X } from "lucide-react";
import type { HydraClient, BotMemoryResponse, VaultKeyManager } from "@hydra/protocol";
import { useTranslation } from "../i18n/index.js";

interface Props {
  client: HydraClient;
  vault: VaultKeyManager;
  machineId: string;
  scopeRoot: string;
  botId: string;
  onClose: () => void;
  onRequestUnlock: () => void;
}

export function BotMemoryModal({
  client,
  vault,
  machineId,
  scopeRoot,
  botId,
  onClose,
  onRequestUnlock,
}: Props) {
  const { t } = useTranslation();
  const [content, setContent] = useState("");
  const [path, setPath] = useState("");
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [err, setErr] = useState("");
  const [savedMsg, setSavedMsg] = useState("");

  useEffect(() => {
    let alive = true;
    setLoading(true);
    void client
      .rpc<BotMemoryResponse>(machineId, "get_bot_memory", {
        scope_root: scopeRoot,
        bot_id: botId,
      })
      .then((resp) => {
        if (!alive) return;
        if (resp.error) {
          setErr(resp.error.message);
        } else if (resp.payload) {
          setContent(resp.payload.content);
          setPath(resp.payload.path);
        }
      })
      .catch((e) => {
        if (alive) setErr(e instanceof Error ? e.message : t("botMemory.loadFailed"));
      })
      .finally(() => {
        if (alive) setLoading(false);
      });
    return () => {
      alive = false;
    };
  }, [client, machineId, scopeRoot, botId, t]);

  const handleSave = async () => {
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setSaving(true);
    setErr("");
    setSavedMsg("");
    try {
      const env = await vault.signWriteEnvelope(machineId, "save_bot_memory", {
        scope_root: scopeRoot,
        bot_id: botId,
        content,
      });
      const resp = await client.rpc<BotMemoryResponse>(machineId, "save_bot_memory", env);
      if (resp.error) {
        setErr(resp.error.message);
        return;
      }
      setSavedMsg(t("botMemory.savedNotice"));
    } catch (e) {
      setErr(e instanceof Error ? e.message : t("botMemory.saveFailed"));
    } finally {
      setSaving(false);
    }
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-overlay backdrop-blur-xs p-4"
      onClick={onClose}
    >
      <div
        role="dialog"
        aria-label={t("botMemory.dialogAria", { botId })}
        onClick={(e) => e.stopPropagation()}
        className="w-full max-w-2xl rounded-2xl border border-line bg-surface shadow-2xl overflow-hidden flex flex-col max-h-[82vh]"
      >
        <div className="px-4 py-3 border-b border-line-subtle flex items-center justify-between">
          <div className="min-w-0">
            <div className="flex items-center gap-2 text-sm font-semibold text-fg">
              <BookOpen className="h-4 w-4 text-success" />
              <span>{botId} · MEMORY.md</span>
            </div>
            {path && <div className="font-mono text-[10.5px] text-fg-muted truncate">{path}</div>}
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label={t("common.close")}
            className="h-7 w-7 inline-flex items-center justify-center rounded-md text-fg-muted hover:bg-hover hover:text-fg"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        <div className="p-4 flex-1 flex flex-col gap-2 min-h-0">
          {err && (
            <div className="rounded-lg border border-danger-line bg-danger-subtle px-3 py-2 text-xs text-danger">
              {err}
            </div>
          )}
          {savedMsg && (
            <div className="rounded-lg border border-success-line bg-success-subtle px-3 py-1.5 text-xs text-success">
              {savedMsg}
            </div>
          )}
          {loading ? (
            <div className="text-xs text-fg-muted py-8 text-center">{t("botMemory.loading")}</div>
          ) : (
            <textarea
              value={content}
              onChange={(e) => setContent(e.target.value)}
              rows={16}
              className="flex-1 w-full rounded-xl border border-line-subtle bg-code p-3 font-mono text-xs text-code-fg focus:outline-none focus:border-accent-line"
            />
          )}
        </div>

        <div className="px-4 py-3 border-t border-line-subtle flex justify-end gap-2">
          <button
            type="button"
            onClick={onClose}
            className="h-8 rounded-lg border border-line px-3 text-xs text-fg-secondary hover:bg-hover"
          >
            {t("common.close")}
          </button>
          <button
            type="button"
            disabled={saving || loading}
            onClick={() => void handleSave()}
            className="h-8 inline-flex items-center gap-1.5 rounded-lg bg-success-solid hover:opacity-90 px-3.5 text-xs font-medium text-accent-fg disabled:opacity-50"
          >
            <Save className="h-3.5 w-3.5" />
            <span>{saving ? t("botMemory.saving") : t("botMemory.saveButton")}</span>
          </button>
        </div>
      </div>
    </div>
  );
}
