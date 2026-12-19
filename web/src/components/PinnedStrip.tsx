import React from "react";
import { Pin } from "lucide-react";
import type { SessionSummary } from "@hydra/protocol";
import { sessionCompositeKey } from "../views/sorting.js";
import { AgentIcon, shortAgentLabel, StatusDot } from "./AgentBadge.js";
import { useTranslation } from "../i18n/index.js";

interface Props {
  pinnedSessions: SessionSummary[];
  activeSessionKey?: string | null;
  onSelectSession: (s: SessionSummary) => void;
  className?: string;
}

/**
 * Compact single-row horizontal chip strip for resident/pinned sessions on mobile.
 * Renders nothing when no sessions are pinned so vertical space is never wasted.
 */
export function PinnedStrip({
  pinnedSessions,
  activeSessionKey,
  onSelectSession,
  className = "",
}: Props) {
  const { t } = useTranslation();
  if (pinnedSessions.length === 0) return null;

  return (
    <div
      aria-label={t("workspace.pinnedSessionsAria")}
      className={`flex items-center gap-1.5 overflow-x-auto no-scrollbar edge-fade-r pr-4 ${className}`}
    >
      <span className="inline-flex items-center text-fg-muted shrink-0 pr-0.5" aria-hidden="true">
        <Pin className="h-3.5 w-3.5" />
      </span>
      {pinnedSessions.map((s) => {
        const key = sessionCompositeKey(s);
        const isActive = activeSessionKey === key;
        return (
          <button
            key={key}
            type="button"
            onClick={() => onSelectSession(s)}
            className={`h-9 shrink-0 max-w-[210px] inline-flex items-center gap-1.5 rounded-lg border px-2.5 text-xs transition ${
              isActive
                ? "border-line-strong bg-elevated text-fg"
                : "border-line-subtle bg-surface text-fg-secondary hover:bg-elevated hover:text-fg"
            }`}
          >
            <StatusDot session={s} />
            <AgentIcon agent={s.agent_type} size="xs" decorative />
            <span className="font-mono text-[10px] text-fg-muted shrink-0">
              {shortAgentLabel(s.agent_type)}
            </span>
            <span className="truncate font-medium">
              {s.title || s.project_name || s.session_id}
            </span>
          </button>
        );
      })}
    </div>
  );
}
