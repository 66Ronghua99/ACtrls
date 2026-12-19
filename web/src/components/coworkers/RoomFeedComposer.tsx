import React from "react";
import { Loader2, Send, Star, X } from "lucide-react";
import type { WorkroomMember, WorkroomMessage, WorkroomSummary } from "@hydra/protocol";
import type { ChatComposerKeyboardHandlers } from "../../utils/composerKeyboard.js";
import type { TranslateFn } from "../../i18n/index.js";

export interface RoomFeedComposerProps {
  workroom: WorkroomSummary;
  isArchived: boolean;
  writesDisabled: boolean;
  sending: boolean;
  error: string;
  quotedMsg: WorkroomMessage | null;
  draftBody: string;
  effectiveRecipients: ReadonlyArray<string>;
  recipientsFromMention: boolean;
  busyTargetedMembers: ReadonlyArray<WorkroomMember>;
  composerKeyboard: ChatComposerKeyboardHandlers;
  t: TranslateFn;
  onDraftBodyChange: (value: string) => void;
  onClearQuote: () => void;
  onToggleRecipient: (id: string) => void;
  onSend: () => void;
}

export function RoomFeedComposer({
  workroom,
  isArchived,
  writesDisabled,
  sending,
  error,
  quotedMsg,
  draftBody,
  effectiveRecipients,
  recipientsFromMention,
  busyTargetedMembers,
  composerKeyboard,
  t,
  onDraftBodyChange,
  onClearQuote,
  onToggleRecipient,
  onSend,
}: RoomFeedComposerProps) {
  return (
    <div className="border-t border-line-subtle bg-surface p-3 flex flex-col gap-2">
      {error && (
        <div
          role="alert"
          className="rounded-lg border border-danger-line bg-danger-subtle px-2.5 py-1.5 text-[11px] text-danger"
        >
          {error}
        </div>
      )}

      {quotedMsg && (
        <div className="flex items-center justify-between gap-2 rounded-lg border border-accent-line bg-accent-subtle/40 px-2.5 py-1.5 text-[11px]">
          <div className="min-w-0 truncate text-fg-secondary">
            <span className="font-mono font-medium text-accent-text">
              {t("feed.quoting", { id: quotedMsg.id })}
            </span>{" "}
            · {quotedMsg.body_md.slice(0, 100)}
          </div>
          <button
            type="button"
            onClick={onClearQuote}
            aria-label={t("feed.clearQuoteAria")}
            className="h-5 w-5 inline-flex items-center justify-center rounded text-fg-muted hover:text-fg shrink-0"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      )}

      {/* Recipient Selector */}
      <div className="flex flex-wrap items-center gap-1.5">
        <span className="text-[11px] font-medium text-fg-muted">{t("feed.toLabel")}</span>
        {workroom.members.map((m) => {
          const isLead = workroom.lead_coworker_id === m.coworker_id;
          const selected = effectiveRecipients.includes(m.coworker_id);
          return (
            <button
              key={m.coworker_id}
              type="button"
              disabled={isArchived}
              onClick={() => onToggleRecipient(m.coworker_id)}
              className={`inline-flex items-center gap-1 rounded-full border px-2 py-0.5 font-mono text-[11px] transition disabled:opacity-50 ${
                selected
                  ? "border-accent-line bg-accent-subtle text-accent-text font-medium"
                  : "border-line-subtle bg-surface-subtle text-fg-muted hover:text-fg"
              }`}
            >
              {isLead && <Star className="h-2.5 w-2.5 fill-current" />}
              <span>@{m.coworker_id}</span>
            </button>
          );
        })}
        <button
          type="button"
          disabled={isArchived}
          onClick={() => onToggleRecipient("all")}
          className={`rounded-full border px-2 py-0.5 font-mono text-[11px] transition disabled:opacity-50 ${
            effectiveRecipients.includes("all")
              ? "border-accent-line bg-accent-subtle text-accent-text font-medium"
              : "border-line-subtle bg-surface-subtle text-fg-muted hover:text-fg"
          }`}
        >
          @all
        </button>
        {recipientsFromMention && (
          <span
            data-testid="composer-mention-sync-hint"
            className="text-[10.5px] text-accent-text"
          >
            {t("feed.routedFromMention")}
          </span>
        )}
      </div>

      {busyTargetedMembers.length > 0 && (
        <div
          data-testid="composer-busy-queue-hint"
          className="rounded-lg border border-warning-line bg-warning-subtle/70 px-2.5 py-1.5 text-[11px] text-warning"
        >
          {busyTargetedMembers.length === 1
            ? t("feed.queuedDeliverySingle", {
                members: busyTargetedMembers.map((m) => `@${m.coworker_id}`).join(", "),
                status:
                  busyTargetedMembers[0]?.status === "waiting_input"
                    ? t("feed.memberStatusWaiting")
                    : t("feed.memberStatusRunning"),
              })
            : t("feed.queuedDeliveryMulti", {
                members: busyTargetedMembers.map((m) => `@${m.coworker_id}`).join(", "),
              })}
        </div>
      )}

      {/* Input & Send */}
      <div className="flex items-end gap-2">
        <textarea
          aria-label={t("feed.inputAria")}
          disabled={isArchived || writesDisabled || sending}
          value={draftBody}
          onChange={(e) => onDraftBodyChange(e.target.value)}
          onCompositionStart={composerKeyboard.onCompositionStart}
          onCompositionEnd={composerKeyboard.onCompositionEnd}
          onBlur={composerKeyboard.onBlur}
          onKeyDown={composerKeyboard.onKeyDown}
          rows={2}
          placeholder={
            isArchived ? t("feed.placeholderArchived") : t("feed.placeholderActive")
          }
          className="flex-1 rounded-xl border border-line bg-input px-3 py-2 text-xs text-fg placeholder:text-fg-faint focus:outline-none focus:border-accent-line resize-none disabled:opacity-60"
        />
        <button
          type="button"
          disabled={isArchived || writesDisabled || sending || !draftBody.trim()}
          onClick={onSend}
          title={t("feed.sendTitle")}
          className="inline-flex items-center gap-1.5 rounded-xl bg-accent hover:bg-accent-hover px-3.5 py-2 text-xs font-medium text-accent-fg disabled:opacity-50 transition shrink-0"
        >
          {sending ? (
            <Loader2 className="h-3.5 w-3.5 animate-spin" />
          ) : (
            <Send className="h-3.5 w-3.5" />
          )}
          <span>{t("common.send")}</span>
        </button>
      </div>
    </div>
  );
}
