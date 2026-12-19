import React, { useEffect, useState } from "react";
import { AlertTriangle, Check, ChevronDown, ChevronUp, HelpCircle, Send } from "lucide-react";
import type { InteractionOption, PendingInteraction } from "@hydra/protocol";
import { translate, useTranslation, type Locale } from "../i18n/index.js";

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
  onCancel?: (interactionId: string) => void;
}

export function shouldOfferPreviewToggle(summary?: string, detail?: string): boolean {
  const isLong = (text?: string) => {
    if (!text) return false;
    return text.length > 120 || text.split("\n").length > 3;
  };
  if (isLong(summary)) return true;
  if (detail && detail !== summary && isLong(detail)) return true;
  return false;
}

export interface ApprovalOptionAppearance {
  buttonClass: string;
  badgeLabel: string | null;
  badgeClass: string;
  title?: string;
}

export function approvalOptionAppearance(
  opt: InteractionOption,
  locale: Locale = "en"
): ApprovalOptionAppearance {
  if (opt.scope === "session") {
    return {
      buttonClass: "border-warning-line bg-warning-subtle hover:bg-elevated text-warning font-semibold",
      badgeLabel: translate(locale, "chat.interaction.scopeSession"),
      badgeClass:
        "rounded border border-warning-line bg-surface px-1 py-0.5 text-[9.5px] font-mono uppercase tracking-wide text-warning",
      title: opt.description || translate(locale, "chat.interaction.scopeSessionTitle"),
    };
  }
  if (opt.scope === "once") {
    return {
      buttonClass: "border-success-line bg-success-subtle hover:bg-elevated text-success font-semibold",
      badgeLabel: translate(locale, "chat.interaction.scopeOnce"),
      badgeClass:
        "rounded border border-success-line bg-surface px-1 py-0.5 text-[9.5px] font-mono uppercase tracking-wide text-success",
      title: opt.description || translate(locale, "chat.interaction.scopeOnceTitle"),
    };
  }
  if (opt.scope === "reject") {
    return {
      buttonClass: "border-danger-line bg-danger-subtle hover:bg-elevated text-danger",
      badgeLabel: null,
      badgeClass: "",
      title: opt.description || translate(locale, "chat.interaction.scopeRejectTitle"),
    };
  }
  const buttonClass =
    opt.style === "primary"
      ? "border-success-line bg-success-subtle hover:bg-elevated text-success font-semibold"
      : opt.style === "danger"
        ? "border-danger-line bg-danger-subtle hover:bg-elevated text-danger"
        : "border-line bg-elevated hover:bg-active text-fg";
  return {
    buttonClass,
    badgeLabel: null,
    badgeClass: "",
    title: opt.description,
  };
}

export function InteractionCard({ interactions, submittingId, onRespond, onCancel }: Props) {
  const { t, locale } = useTranslation();
  const active = interactions[0];
  const [selectedByQ, setSelectedByQ] = useState<Record<string, string[]>>({});
  const [customByQ, setCustomByQ] = useState<Record<string, string>>({});
  const [previewExpanded, setPreviewExpanded] = useState(false);

  useEffect(() => {
    setSelectedByQ({});
    setCustomByQ({});
    setPreviewExpanded(false);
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
        aria-label={t("chat.interaction.questionRegionAria")}
        className="rounded-xl border border-warning-line bg-surface p-3 space-y-3 shadow-lg"
      >
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-1.5 text-xs font-semibold text-warning min-w-0">
            <HelpCircle className="h-4 w-4 text-warning shrink-0" />
            <span className="truncate">
              {active.title || t("chat.interaction.questionDefaultTitle")}
            </span>
          </div>
          {total > 1 && (
            <span className="rounded-full border border-warning-line bg-warning-subtle px-2 py-0.5 text-[10px] font-mono text-warning shrink-0">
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
                  <div className="text-[10.5px] font-semibold uppercase tracking-wide text-warning">
                    {q.header}
                  </div>
                )}
                <p className="text-xs text-fg leading-relaxed">{q.prompt}</p>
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
                              ? "border-warning-line bg-warning-subtle text-fg"
                              : "border-line bg-surface-subtle text-fg-secondary hover:border-line-strong hover:text-fg"
                          }`}
                        >
                          <div className="min-w-0">
                            <div className="text-xs font-medium">{opt.label}</div>
                            {opt.description && (
                              <div className="text-[11px] text-fg-muted mt-0.5">
                                {opt.description}
                              </div>
                            )}
                          </div>
                          {isSelected && <Check className="h-3.5 w-3.5 text-warning shrink-0 mt-0.5" />}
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
                    placeholder={t("chat.interaction.customPlaceholder")}
                    className="w-full rounded-lg border border-line bg-input px-2.5 py-1.5 text-xs text-fg placeholder:text-fg-faint focus:border-warning-line focus:outline-none"
                  />
                )}
              </div>
            );
          })}
        </div>

        <div className="flex items-center justify-end gap-2">
          <button
            type="button"
            data-testid="interaction-question-cancel"
            disabled={busy}
            onClick={() =>
              onCancel
                ? onCancel(active.interaction_id)
                : onRespond({
                    interaction_id: active.interaction_id,
                    decision: "cancel",
                  })
            }
            className="inline-flex items-center gap-1 rounded-lg border border-line bg-elevated hover:bg-active disabled:opacity-40 px-3 py-1.5 text-xs font-medium text-fg-secondary transition"
          >
            {t("common.cancel")}
          </button>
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
            className="inline-flex items-center gap-1.5 rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 px-3.5 py-1.5 text-xs font-semibold text-accent-fg transition"
          >
            <Send className="h-3.5 w-3.5" />
            <span>{busy ? t("chat.interaction.submitting") : t("chat.interaction.submitAnswer")}</span>
          </button>
        </div>
      </section>
    );
  }

  // Approval card (command execution, file change, permissions)
  const options: InteractionOption[] =
    active.options && active.options.length > 0
      ? active.options
      : [
          {
            id: "accept",
            label: t("chat.interaction.allowOnce"),
            style: "primary",
            scope: "once",
          },
          {
            id: "decline",
            label: t("chat.interaction.decline"),
            style: "danger",
            scope: "reject",
          },
        ];
  const canTogglePreview = shouldOfferPreviewToggle(active.summary, active.detail);

  return (
    <section
      role="region"
      aria-label={t("chat.interaction.approvalRegionAria")}
      className="rounded-xl border border-warning-line bg-surface p-3 space-y-2.5 shadow-lg"
    >
      <div className="flex items-center justify-between gap-2">
        <div className="flex items-center gap-1.5 text-xs font-semibold text-warning min-w-0">
          <AlertTriangle className="h-4 w-4 text-warning shrink-0" />
          <span className="truncate">
            {active.title || t("chat.interaction.approvalDefaultTitle")}
          </span>
        </div>
        {total > 1 && (
          <span className="rounded-full border border-warning-line bg-warning-subtle px-2 py-0.5 text-[10px] font-mono text-warning shrink-0">
            1 / {total}
          </span>
        )}
      </div>

      {active.summary && (
        <pre
          data-testid="interaction-summary-preview"
          className={`${
            previewExpanded ? "max-h-[60dvh]" : "max-h-28"
          } overflow-auto rounded-lg border border-line-subtle bg-code px-2.5 py-2 font-mono text-[11.5px] leading-snug text-code-fg whitespace-pre-wrap break-all`}
        >
          {active.summary}
        </pre>
      )}
      {active.detail && active.detail !== active.summary && (
        <pre
          data-testid="interaction-detail-preview"
          className={`${
            previewExpanded ? "max-h-[60dvh]" : "max-h-20"
          } overflow-auto rounded-lg border border-line-subtle bg-surface-subtle px-2.5 py-1.5 font-mono text-[11px] leading-snug text-fg-muted whitespace-pre-wrap break-words`}
        >
          {active.detail}
        </pre>
      )}
      {canTogglePreview && (
        <div>
          <button
            type="button"
            data-testid="interaction-preview-toggle"
            aria-expanded={previewExpanded}
            onClick={() => setPreviewExpanded((prev) => !prev)}
            className="inline-flex items-center gap-1 text-[11px] font-medium text-accent-text hover:underline"
          >
            {previewExpanded ? (
              <>
                <ChevronUp className="h-3 w-3" />
                <span>{t("chat.interaction.collapsePreview")}</span>
              </>
            ) : (
              <>
                <ChevronDown className="h-3 w-3" />
                <span>{t("chat.interaction.expandPreview")}</span>
              </>
            )}
          </button>
        </div>
      )}

      <div className="flex flex-wrap items-center gap-2">
        {options.map((opt) => {
          const appearance = approvalOptionAppearance(opt, locale);
          return (
            <button
              key={opt.id}
              type="button"
              disabled={busy}
              title={appearance.title}
              data-option-scope={opt.scope ?? ""}
              onClick={() =>
                onRespond({
                  interaction_id: active.interaction_id,
                  decision: opt.id,
                })
              }
              className={`min-h-9 inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs transition disabled:opacity-45 ${appearance.buttonClass}`}
            >
              <span>{busy ? "..." : opt.label}</span>
              {!busy && appearance.badgeLabel && (
                <span data-testid="option-scope-badge" className={appearance.badgeClass}>
                  {appearance.badgeLabel}
                </span>
              )}
            </button>
          );
        })}
      </div>
    </section>
  );
}
