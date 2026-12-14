import React, { useEffect, useState } from "react";
import { BookOpen, Save, X } from "lucide-react";
import type { ACtrlsClient, BotMemoryResponse, VaultKeyManager } from "@actrls/protocol";

interface Props {
  client: ACtrlsClient;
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
        if (alive) setErr(e instanceof Error ? e.message : "Failed to load MEMORY.md");
      })
      .finally(() => {
        if (alive) setLoading(false);
      });
    return () => {
      alive = false;
    };
  }, [client, machineId, scopeRoot, botId]);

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
      setSavedMsg("Saved MEMORY.md");
    } catch (e) {
      setErr(e instanceof Error ? e.message : "Save failed");
    } finally {
      setSaving(false);
    }
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/65 backdrop-blur-xs p-4"
      onClick={onClose}
    >
      <div
        role="dialog"
        aria-label={`Memory for ${botId}`}
        onClick={(e) => e.stopPropagation()}
        className="w-full max-w-2xl rounded-2xl border border-white/[0.1] bg-[#10131B] shadow-2xl overflow-hidden flex flex-col max-h-[82vh]"
      >
        <div className="px-4 py-3 border-b border-white/[0.07] flex items-center justify-between">
          <div className="min-w-0">
            <div className="flex items-center gap-2 text-sm font-semibold text-zinc-100">
              <BookOpen className="h-4 w-4 text-emerald-400" />
              <span>{botId} · MEMORY.md</span>
            </div>
            {path && <div className="font-mono text-[10.5px] text-zinc-500 truncate">{path}</div>}
          </div>
          <button
            type="button"
            onClick={onClose}
            className="h-7 w-7 inline-flex items-center justify-center rounded-md text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        <div className="p-4 flex-1 flex flex-col gap-2 min-h-0">
          {err && (
            <div className="rounded-lg border border-rose-500/30 bg-rose-950/30 px-3 py-2 text-xs text-rose-200">
              {err}
            </div>
          )}
          {savedMsg && (
            <div className="rounded-lg border border-emerald-500/30 bg-emerald-950/30 px-3 py-1.5 text-xs text-emerald-200">
              {savedMsg}
            </div>
          )}
          {loading ? (
            <div className="text-xs text-zinc-500 py-8 text-center">Loading MEMORY.md...</div>
          ) : (
            <textarea
              value={content}
              onChange={(e) => setContent(e.target.value)}
              rows={16}
              className="flex-1 w-full rounded-xl border border-white/[0.08] bg-[#0B0D12] p-3 font-mono text-xs text-zinc-200 focus:outline-none focus:border-emerald-400/50"
            />
          )}
        </div>

        <div className="px-4 py-3 border-t border-white/[0.07] flex justify-end gap-2">
          <button
            type="button"
            onClick={onClose}
            className="h-8 rounded-lg border border-white/[0.08] px-3 text-xs text-zinc-300 hover:bg-white/[0.05]"
          >
            Close
          </button>
          <button
            type="button"
            disabled={saving || loading}
            onClick={() => void handleSave()}
            className="h-8 inline-flex items-center gap-1.5 rounded-lg bg-emerald-600 hover:bg-emerald-500 px-3.5 text-xs font-medium text-white disabled:opacity-50"
          >
            <Save className="h-3.5 w-3.5" />
            <span>{saving ? "Saving..." : "Save Memory"}</span>
          </button>
        </div>
      </div>
    </div>
  );
}
