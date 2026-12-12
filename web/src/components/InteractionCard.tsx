import React, { useEffect, useState } from "react";
import { AlertTriangle, Check, HelpCircle, Send } from "lucide-react";
import type { PendingInteraction } from "@actrls/protocol";

export interface InteractionAnswerPayload {
  interaction_id: string;
  decision?: string;
  answers?: Record<string, string[]>;
  custom_texts?: Record<string, string>;
}

interface Props {
  interactions: PendingInteraction[];
  submittingId: string | null;
  onRespond: (payload: InteractionAnswerPayload) => void;
}

export function InteractionCard({ interactions, submittingId, onRespond }: Props) {
  const active = interactions[0];
  const [selectedByQ, setSelectedByQ] = useState<Record<string, string[]>>({});
  const [customByQ, setCustomByQ] = useState<Record<string, string>>({});

  useEffect(() => {
    setSelectedByQ({});
    setCustomByQ({});
  }, [active?.interaction_id]);

  if (!active) return null;

  const busy = submittingId === active.interaction_id;
  const total = interactions.length;

  if (active.kind === "question" && active.questions && active.questions.length > 0) {
    const toggleOption = (qId: string, optId: string, multi: boolean) => {
      setSelectedByQ((prev) => {
        const cur = prev[qId] ?? [];
        if (multi) {
          return {
            ...prev,
            [qId]: cur.includes(optId) ? cur.filter((x) => x !== optId) : [...cur, optId],
          };
        }
        return { ...prev, [qId]: cur.includes(optId) ? [] : [optId] };
      });
    };

    const canSubmit = active.questions.every((q) => {
      const hasSel = (selectedByQ[q.id]?.length ?? 0) > 0;
      const hasCustom = (customByQ[q.id]?.trim().length ?? 0) > 0;
      return hasSel || hasCustom;
    });

    return (
      <section
        role="region"
        aria-label="Agent question"
        className="rounded-xl border border-amber-500/35 bg-[#151311] p-3 space-y-3 shadow-lg"
      >
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-1.5 text-xs font-semibold text-amber-200 min-w-0">
            <HelpCircle className="h-4 w-4 text-amber-400 shrink-0" />
            <span className="truncate">{active.title || "Agent 提问，等待回复"}</span>
          </div>
          {total > 1 && (
            <span className="rounded-full bg-amber-500/20 px-2 py-0.5 text-[10px] font-mono text-amber-200 shrink-0">
              1 / {total}
            </span>
          )}
        </div>

        <div className="space-y-3 max-h-[38dvh] overflow-y-auto pr-0.5">
          {active.questions.map((q) => {
            const chosen = selectedByQ[q.id] ?? [];
            return (
              <div key={q.id} className="space-y-1.5">
                {q.header && (
                  <div className="text-[10.5px] font-semibold uppercase tracking-wide text-amber-300/80">
                    {q.header}
                  </div>
                )}
                <p className="text-xs text-zinc-100 leading-relaxed">{q.prompt}</p>
                {q.options.length > 0 && (
                  <div className="grid grid-cols-1 gap-1.5">
                    {q.options.map((opt) => {
                      const isSelected = chosen.includes(opt.id);
                      return (
                        <button
                          key={opt.id}
                          type="button"
                          disabled={busy}
                          onClick={() => toggleOption(q.id, opt.id, Boolean(q.multi_select))}
                          className={`w-full text-left rounded-lg border px-2.5 py-2 transition flex items-start justify-between gap-2 ${
                            isSelected
                              ? "border-amber-400/60 bg-amber-500/15 text-zinc-50"
                              : "border-white/[0.08] bg-[#0D0F14] text-zinc-200 hover:border-white/[0.18]"
                          }`}
                        >
                          <div className="min-w-0">
                            <div className="text-xs font-medium">{opt.label}</div>
                            {opt.description && (
                              <div className="text-[11px] text-zinc-400 mt-0.5">
                                {opt.description}
                              </div>
                            )}
                          </div>
                          {isSelected && <Check className="h-3.5 w-3.5 text-amber-300 shrink-0 mt-0.5" />}
                        </button>
                      );
                    })}
                  </div>
                )}
                {(q.allow_custom_text || q.options.length === 0) && (
                  <input
                    type="text"
                    disabled={busy}
                    value={customByQ[q.id] ?? ""}
                    onChange={(e) =>
                      setCustomByQ((prev) => ({ ...prev, [q.id]: e.target.value }))
                    }
                    placeholder="或输入自定义回答..."
                    className="w-full rounded-lg border border-white/[0.09] bg-[#090A0D] px-2.5 py-1.5 text-xs text-zinc-100 placeholder:text-zinc-500 focus:border-amber-400/50 focus:outline-none"
                  />
                )}
              </div>
            );
          })}
        </div>

        <div className="flex justify-end">
          <button
            type="button"
            disabled={busy || !canSubmit}
            onClick={() =>
              onRespond({
                interaction_id: active.interaction_id,
                answers: selectedByQ,
                custom_texts: customByQ,
              })
            }
            className="inline-flex items-center gap-1.5 rounded-lg bg-amber-400 hover:bg-amber-300 disabled:opacity-40 px-3.5 py-1.5 text-xs font-semibold text-zinc-950 transition"
          >
            <Send className="h-3.5 w-3.5" />
            <span>{busy ? "提交中..." : "提交回答"}</span>
          </button>
        </div>
      </section>
    );
  }

  // Approval card (command execution, file change, permissions)
  const options =
    active.options && active.options.length > 0
      ? active.options
      : [
          { id: "accept", label: "允许一次", style: "primary" as const },
          { id: "decline", label: "拒绝", style: "danger" as const },
        ];

  return (
    <section
      role="region"
      aria-label="Approval required"
      className="rounded-xl border border-amber-500/35 bg-[#151311] p-3 space-y-2.5 shadow-lg"
    >
      <div className="flex items-center justify-between gap-2">
        <div className="flex items-center gap-1.5 text-xs font-semibold text-amber-200 min-w-0">
          <AlertTriangle className="h-4 w-4 text-amber-400 shrink-0" />
          <span className="truncate">{active.title || "等待审批确认"}</span>
        </div>
        {total > 1 && (
          <span className="rounded-full bg-amber-500/20 px-2 py-0.5 text-[10px] font-mono text-amber-200 shrink-0">
            1 / {total}
          </span>
        )}
      </div>

      {active.summary && (
        <pre className="max-h-28 overflow-auto rounded-lg border border-white/[0.07] bg-[#090A0D] px-2.5 py-2 font-mono text-[11.5px] leading-snug text-zinc-100 whitespace-pre-wrap break-all">
          {active.summary}
        </pre>
      )}
      {active.detail && active.detail !== active.summary && (
        <p className="text-[11px] text-zinc-400 break-words">{active.detail}</p>
      )}

      <div className="flex flex-wrap items-center gap-2">
        {options.map((opt) => {
          const styleClass =
            opt.style === "primary"
              ? "bg-emerald-500/90 hover:bg-emerald-400 text-zinc-950 font-semibold border-transparent"
              : opt.style === "danger"
                ? "border-rose-500/35 bg-rose-950/40 hover:bg-rose-900/50 text-rose-200"
                : "border-white/[0.12] bg-[#1A1D24] hover:bg-white/[0.1] text-zinc-100";
          return (
            <button
              key={opt.id}
              type="button"
              disabled={busy}
              onClick={() =>
                onRespond({
                  interaction_id: active.interaction_id,
                  decision: opt.id,
                })
              }
              className={`min-h-9 rounded-lg border px-3 py-1.5 text-xs transition disabled:opacity-45 ${styleClass}`}
            >
              {busy ? "..." : opt.label}
            </button>
          );
        })}
      </div>
    </section>
  );
}
