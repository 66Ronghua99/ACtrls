import React from "react";
import {
  ArrowRight,
  ChevronDown,
  ChevronRight,
  CornerUpRight,
  RefreshCw,
  Star,
} from "lucide-react";
import type { ParsedFileLink, WorkroomMessage, WorkroomSummary } from "@hydra/protocol";
import { MarkdownContent } from "../MarkdownContent.js";
import {
  formatRelativeTime,
  getCoworkerColorToken,
  getCoworkerInitials,
} from "./coworkerUtils.js";
import { isMessageAddressedToOwner, isOwnerRecipientToken } from "./roomFeedNavigation.js";
import {
  formatRecipientBadge,
  getMessageDeliveryStatus,
  kindBadgeLabel,
  resolveSenderLabel,
} from "./roomFeedHelpers.js";
import type { Locale, TranslateFn } from "../../i18n/index.js";

export interface RoomFeedMessageCardProps {
  msg: WorkroomMessage;
  workroom: WorkroomSummary;
  primaryPath: string;
  isArchived: boolean;
  expanded: boolean;
  referencedMsg?: WorkroomMessage;
  isJumpHighlighted: boolean;
  locale: Locale;
  t: TranslateFn;
  onToggleRefreshMarker: (msgId: number) => void;
  onQuoteForward: (msg: WorkroomMessage) => void;
  onOpenFileLink?: (link: ParsedFileLink) => void;
  registerMessageNode: (msgId: number, node: HTMLElement | null) => void;
}

export function RoomFeedMessageCard({
  msg,
  workroom,
  primaryPath,
  isArchived,
  expanded,
  referencedMsg,
  isJumpHighlighted,
  locale,
  t,
  onToggleRefreshMarker,
  onQuoteForward,
  onOpenFileLink,
  registerMessageNode,
}: RoomFeedMessageCardProps) {
  if (msg.kind === "context_refresh") {
    const sender = resolveSenderLabel(msg, workroom, locale);
    return (
      <div
        data-testid={`context-refresh-marker-${msg.id}`}
        className="rounded-xl border border-line-subtle bg-surface-subtle px-3 py-2 flex flex-col gap-1.5"
      >
        <button
          type="button"
          onClick={() => onToggleRefreshMarker(msg.id)}
          aria-expanded={expanded}
          className="flex items-center justify-between gap-2 text-left w-full"
        >
          <div className="flex items-center gap-1.5 min-w-0 text-[11px] font-medium text-fg-secondary">
            <RefreshCw className="h-3 w-3 text-info shrink-0" />
            <span>{t("feed.contextRefreshed")}</span>
            <span className="text-fg-muted font-normal truncate">· {sender.label}</span>
          </div>
          <div className="flex items-center gap-1.5 text-[10.5px] text-fg-muted shrink-0">
            <span>{formatRelativeTime(msg.created_at, Date.now(), locale)}</span>
            {expanded ? (
              <ChevronDown className="h-3.5 w-3.5" />
            ) : (
              <ChevronRight className="h-3.5 w-3.5" />
            )}
          </div>
        </button>
        {expanded && (
          <div className="pt-1.5 border-t border-line-subtle text-xs text-fg-secondary">
            <MarkdownContent
              markdown={msg.body_md || t("feed.noHandoffSummary")}
              projectPath={primaryPath}
              onOpenFileLink={onOpenFileLink ?? (() => {})}
            />
          </div>
        )}
      </div>
    );
  }

  const sender = resolveSenderLabel(msg, workroom, locale);
  const senderToken = getCoworkerColorToken(sender.color, msg.sender_id);
  const kindBadge = kindBadgeLabel(msg.kind, locale);
  const deliveryStatus = getMessageDeliveryStatus(msg, workroom, locale);
  const isOwner = msg.sender_type === "owner";
  const isToOwner = isMessageAddressedToOwner(msg);

  const cardToneClass = isOwner
    ? "border-accent-line bg-accent-subtle/30"
    : isToOwner
      ? msg.kind === "escalation"
        ? "border-warning-line border-l-[3px] border-l-warning-solid bg-warning-subtle/35"
        : msg.kind === "completion"
          ? "border-success-line border-l-[3px] border-l-success-solid bg-success-subtle/35"
          : "border-info-line border-l-[3px] border-l-info-solid bg-info-subtle/30"
      : "border-line bg-surface";

  const jumpHighlightClass = isJumpHighlighted
    ? msg.kind === "escalation"
      ? "ring-2 ring-warning-solid/80 ring-offset-1 ring-offset-canvas"
      : msg.kind === "completion"
        ? "ring-2 ring-success-solid/80 ring-offset-1 ring-offset-canvas"
        : "ring-2 ring-info-solid/80 ring-offset-1 ring-offset-canvas"
    : "";

  const leadToYouToneClass =
    msg.kind === "escalation"
      ? "border-warning-line bg-warning-subtle text-warning"
      : msg.kind === "completion"
        ? "border-success-line bg-success-subtle text-success"
        : "border-info-line bg-info-subtle text-info";

  return (
    <article
      ref={(node) => registerMessageNode(msg.id, node)}
      data-testid={`workroom-message-${msg.id}`}
      data-workroom-msg-id={msg.id}
      data-addressed-to-owner={isToOwner ? "true" : undefined}
      className={`rounded-xl border p-3.5 flex flex-col gap-2 transition-shadow ${cardToneClass} ${jumpHighlightClass}`}
    >
      {/* From -> To Header */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-1.5 min-w-0">
          <span
            className={`inline-flex items-center gap-1 rounded-md border px-1.5 py-0.5 text-[11px] font-semibold ${senderToken.badge}`}
          >
            {sender.isLead && <Star className="h-2.5 w-2.5 fill-current" />}
            <span>{sender.avatar || getCoworkerInitials(sender.label, msg.sender_id)}</span>
            <span>{sender.label}</span>
          </span>

          <ArrowRight className="h-3 w-3 text-fg-faint shrink-0" />

          <div className="flex flex-wrap items-center gap-1">
            {(msg.recipients && msg.recipients.length > 0 ? msg.recipients : ["all"]).map(
              (r, idx) => {
                const formatted = formatRecipientBadge(r, workroom);
                const isOwnerRecipient = isOwnerRecipientToken(r);
                const ownerPillClass =
                  msg.kind === "escalation"
                    ? "border-warning-line bg-warning-subtle text-warning font-semibold"
                    : msg.kind === "completion"
                      ? "border-success-line bg-success-subtle text-success font-semibold"
                      : "border-info-line bg-info-subtle text-info font-semibold";
                return (
                  <span
                    key={`${r}-${idx}`}
                    data-recipient={isOwnerRecipient ? "owner" : undefined}
                    className={`inline-flex items-center gap-0.5 rounded-md border px-1.5 py-0.5 font-mono text-[10.5px] ${
                      isOwnerRecipient
                        ? ownerPillClass
                        : "border-line-subtle bg-surface-subtle text-fg-secondary"
                    }`}
                  >
                    {formatted.isLead && (
                      <Star className="h-2.5 w-2.5 text-accent-text fill-current" />
                    )}
                    <span>{formatted.label}</span>
                  </span>
                );
              }
            )}
          </div>

          {isToOwner && sender.isLead && (
            <span
              data-testid={`lead-to-owner-badge-${msg.id}`}
              className={`inline-flex items-center gap-1 rounded-md border px-1.5 py-0.5 text-[10px] font-semibold ${leadToYouToneClass}`}
            >
              <Star className="h-2.5 w-2.5 fill-current" />
              <span>{t("feed.leadToYou")}</span>
            </span>
          )}

          {kindBadge && (
            <span
              className={`rounded-md border px-1.5 py-0.5 text-[10px] font-medium ${kindBadge.className}`}
            >
              {kindBadge.label}
            </span>
          )}

          {deliveryStatus && (
            <span
              data-testid={`msg-delivery-status-${msg.id}`}
              className={`rounded-md border px-1.5 py-0.5 text-[10px] font-medium ${
                deliveryStatus.state === "delivered"
                  ? "border-success-line/60 bg-success-subtle/60 text-success"
                  : deliveryStatus.state === "queued"
                    ? "border-warning-line bg-warning-subtle text-warning"
                    : "border-line bg-elevated text-fg-muted"
              }`}
            >
              {deliveryStatus.label}
            </span>
          )}
        </div>

        <div className="flex items-center gap-2 shrink-0">
          <span className="font-mono text-[10px] text-fg-faint">#{msg.id}</span>
          <span className="text-[10.5px] text-fg-muted">
            {formatRelativeTime(msg.created_at, Date.now(), locale)}
          </span>
          {!isArchived && (
            <button
              type="button"
              onClick={() => onQuoteForward(msg)}
              title={t("feed.quoteForwardTitle")}
              className="inline-flex items-center gap-1 rounded-md border border-line-subtle bg-canvas hover:bg-hover px-1.5 py-0.5 text-[10.5px] text-fg-muted hover:text-fg transition"
            >
              <CornerUpRight className="h-3 w-3" />
              <span>{t("feed.quoteForward")}</span>
            </button>
          )}
        </div>
      </div>

      {/* Quoted ref_msg_id block */}
      {msg.ref_msg_id !== undefined && msg.ref_msg_id > 0 && (
        <div
          data-testid={`quoted-ref-${msg.id}`}
          className="rounded-lg border-l-2 border-accent-line bg-surface-subtle px-2.5 py-1.5 text-[11px] text-fg-muted"
        >
          <div className="font-mono text-[10px] text-fg-secondary">
            Re: #{msg.ref_msg_id}
            {referencedMsg
              ? ` · ${resolveSenderLabel(referencedMsg, workroom, locale).label}`
              : ""}
          </div>
          {referencedMsg && (
            <p className="line-clamp-2 text-fg-muted mt-0.5">{referencedMsg.body_md}</p>
          )}
        </div>
      )}

      {/* Markdown Body */}
      <div className="text-xs text-fg leading-relaxed">
        <MarkdownContent
          markdown={msg.body_md}
          projectPath={primaryPath}
          onOpenFileLink={onOpenFileLink ?? (() => {})}
        />
      </div>
    </article>
  );
}
