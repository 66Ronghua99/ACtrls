import type {
  ActionCancelQueuedPrompt,
  ActionInsertQueuedPrompt,
  HydraClient,
  QueuedPromptActionRequest,
  QueuedPromptActionResponse,
  QueuedPromptView,
  SendPromptResponse,
  SessionLiveState,
  SessionQueueUpdatedEvent,
  SessionSummary,
  VaultKeyManager,
  WireFrame,
} from "@hydra/protocol";
import { translate, type Locale, type MessageKey } from "../i18n/index.js";

export interface PromptQueueState {
  items: QueuedPromptView[];
  paused: boolean;
  pauseReason: string;
}

export const EMPTY_PROMPT_QUEUE_STATE: PromptQueueState = {
  items: [],
  paused: false,
  pauseReason: "",
};

/**
 * Pure monotonic cursor guarding prompt queue state reconciliation against
 * out-of-order HTTP RPC responses (`get_session_live_state`, `send_prompt`,
 * `insert_queued_prompt`, `cancel_queued_prompt`) racing with real-time
 * `session.queue_updated` WebSocket events and session switches.
 */
export interface PromptQueueSyncCursor {
  /** Incremented on session reset, WS queue events, and committed HTTP RPC snapshots. */
  readonly syncGen: number;
  /** Incremented on session reset, WS queue events, and every started mutation RPC. */
  readonly mutationSeq: number;
  /** Incremented on session reset and every started get_session_live_state RPC. */
  readonly liveStateSeq: number;
}

export interface LiveStateQueueSyncToken {
  readonly kind: "live_state";
  readonly syncGen: number;
  readonly mutationSeq: number;
  readonly liveStateSeq: number;
}

export interface MutationQueueSyncToken {
  readonly kind: "mutation";
  readonly syncGen: number;
  readonly mutationSeq: number;
}

export function createPromptQueueSyncCursor(): PromptQueueSyncCursor {
  return { syncGen: 0, mutationSeq: 0, liveStateSeq: 0 };
}

export function resetPromptQueueSync(cursor: PromptQueueSyncCursor): PromptQueueSyncCursor {
  return {
    syncGen: cursor.syncGen + 1,
    mutationSeq: cursor.mutationSeq + 1,
    liveStateSeq: cursor.liveStateSeq + 1,
  };
}

export function recordQueueEventSync(cursor: PromptQueueSyncCursor): PromptQueueSyncCursor {
  return {
    syncGen: cursor.syncGen + 1,
    mutationSeq: cursor.mutationSeq + 1,
    liveStateSeq: cursor.liveStateSeq,
  };
}

export function beginLiveStateQueueSync(cursor: PromptQueueSyncCursor): {
  cursor: PromptQueueSyncCursor;
  token: LiveStateQueueSyncToken;
} {
  const liveStateSeq = cursor.liveStateSeq + 1;
  return {
    cursor: {
      syncGen: cursor.syncGen,
      mutationSeq: cursor.mutationSeq,
      liveStateSeq,
    },
    token: {
      kind: "live_state",
      syncGen: cursor.syncGen,
      mutationSeq: cursor.mutationSeq,
      liveStateSeq,
    },
  };
}

export function commitLiveStateQueueSync(
  cursor: PromptQueueSyncCursor,
  token: LiveStateQueueSyncToken
): {
  cursor: PromptQueueSyncCursor;
  applied: boolean;
} {
  if (
    token.syncGen !== cursor.syncGen ||
    token.mutationSeq !== cursor.mutationSeq ||
    token.liveStateSeq !== cursor.liveStateSeq
  ) {
    return { cursor, applied: false };
  }
  return {
    cursor: {
      syncGen: cursor.syncGen + 1,
      mutationSeq: cursor.mutationSeq,
      liveStateSeq: cursor.liveStateSeq,
    },
    applied: true,
  };
}

export function beginMutationQueueSync(cursor: PromptQueueSyncCursor): {
  cursor: PromptQueueSyncCursor;
  token: MutationQueueSyncToken;
} {
  const mutationSeq = cursor.mutationSeq + 1;
  return {
    cursor: {
      syncGen: cursor.syncGen,
      mutationSeq,
      liveStateSeq: cursor.liveStateSeq,
    },
    token: {
      kind: "mutation",
      syncGen: cursor.syncGen,
      mutationSeq,
    },
  };
}

export function commitMutationQueueSync(
  cursor: PromptQueueSyncCursor,
  token: MutationQueueSyncToken
): {
  cursor: PromptQueueSyncCursor;
  applied: boolean;
} {
  if (token.syncGen !== cursor.syncGen || token.mutationSeq !== cursor.mutationSeq) {
    return { cursor, applied: false };
  }
  return {
    cursor: {
      syncGen: cursor.syncGen + 1,
      mutationSeq: cursor.mutationSeq,
      liveStateSeq: cursor.liveStateSeq,
    },
    applied: true,
  };
}

const PAUSE_REASON_KEYS: Record<string, MessageKey> = {
  pending_interaction: "chat.queue.pauseReason.pendingInteraction",
  turn_error: "chat.queue.pauseReason.turnError",
  turn_aborted: "chat.queue.pauseReason.turnAborted",
  dispatch_failed: "chat.queue.pauseReason.dispatchFailed",
  runtime_error: "chat.queue.pauseReason.runtimeError",
  session_error: "chat.queue.pauseReason.sessionError",
};

export function formatQueuePauseReason(reason?: string, locale: Locale = "en"): string {
  if (typeof reason !== "string") return "";
  const trimmed = reason.trim();
  if (!trimmed) return "";
  if (Object.hasOwn(PAUSE_REASON_KEYS, trimmed)) {
    return translate(locale, PAUSE_REASON_KEYS[trimmed]!);
  }
  return trimmed;
}

function normalizeQueueState(
  rawItems: readonly QueuedPromptView[] | undefined | null,
  rawPaused?: boolean,
  rawPauseReason?: string
): PromptQueueState {
  const items = Array.isArray(rawItems) ? [...rawItems] : [];
  const paused = items.length > 0 && Boolean(rawPaused);
  const pauseReason = paused && typeof rawPauseReason === "string" ? rawPauseReason.trim() : "";
  return { items, paused, pauseReason };
}

export function applyQueueFromLiveState(
  live: Pick<SessionLiveState, "queued_prompts" | "queue_paused" | "queue_pause_reason">
): PromptQueueState {
  return normalizeQueueState(live.queued_prompts, live.queue_paused, live.queue_pause_reason);
}

export function applyQueueUpdatedEvent(
  ev: Pick<SessionQueueUpdatedEvent, "queued_prompts" | "queue_paused" | "pause_reason">
): PromptQueueState {
  return normalizeQueueState(ev.queued_prompts, ev.queue_paused, ev.pause_reason);
}

export function applyQueueActionResponse(
  resp: Pick<QueuedPromptActionResponse, "queued_prompts" | "queue_paused" | "pause_reason">
): PromptQueueState {
  return normalizeQueueState(resp.queued_prompts, resp.queue_paused, resp.pause_reason);
}

export function applySendPromptQueueResponse(
  prev: PromptQueueState,
  resp: SendPromptResponse
): PromptQueueState {
  if (Array.isArray(resp.queued_prompts)) {
    return normalizeQueueState(resp.queued_prompts, resp.queue_paused, resp.pause_reason);
  }
  if (!resp.queued) {
    return prev;
  }
  if (!resp.queued_prompt) {
    const paused =
      typeof resp.queue_paused === "boolean" ? resp.queue_paused : prev.paused;
    const pauseReason =
      typeof resp.pause_reason === "string"
        ? resp.pause_reason
        : paused
          ? prev.pauseReason
          : "";
    return normalizeQueueState(prev.items, paused, pauseReason);
  }
  const incoming = resp.queued_prompt;
  const existingIdx = prev.items.findIndex((item) => item.queue_id === incoming.queue_id);
  const nextItems =
    existingIdx >= 0
      ? prev.items.map((item, i) => (i === existingIdx ? incoming : item))
      : [...prev.items, incoming];
  const paused =
    typeof resp.queue_paused === "boolean"
      ? resp.queue_paused
      : incoming.state === "paused"
        ? true
        : prev.paused;
  const pauseReason =
    typeof resp.pause_reason === "string"
      ? resp.pause_reason
      : paused
        ? prev.pauseReason
        : "";
  return normalizeQueueState(nextItems, paused, pauseReason);
}

export function patchSessionsQueueCount(
  sessionsByMachine: Record<string, SessionSummary[]>,
  frameMachineId: string | undefined,
  payload: unknown
): Record<string, SessionSummary[]> {
  if (!payload || typeof payload !== "object") {
    return sessionsByMachine;
  }
  const ev = payload as Partial<SessionQueueUpdatedEvent>;
  const targetMachineId =
    typeof ev.machine_id === "string" && ev.machine_id ? ev.machine_id : frameMachineId;
  if (
    !targetMachineId ||
    typeof ev.agent_type !== "string" ||
    !ev.agent_type ||
    typeof ev.session_id !== "string" ||
    !ev.session_id
  ) {
    return sessionsByMachine;
  }
  const list = sessionsByMachine[targetMachineId];
  if (!list) {
    return sessionsByMachine;
  }
  const nextCount = Array.isArray(ev.queued_prompts) ? ev.queued_prompts.length : 0;
  let changed = false;
  const nextList = list.map((item) => {
    if (item.agent_type === ev.agent_type && item.session_id === ev.session_id) {
      if ((item.queued_prompt_count ?? 0) === nextCount) {
        return item;
      }
      changed = true;
      return { ...item, queued_prompt_count: nextCount };
    }
    return item;
  });
  if (!changed) {
    return sessionsByMachine;
  }
  return { ...sessionsByMachine, [targetMachineId]: nextList };
}

export interface ComposerQueueHintParams {
  isActiveTurn: boolean;
  hasPendingInteractions: boolean;
  controlMode: SessionSummary["control_mode"];
  supportsSlashCommands?: boolean;
  allowDollarSkill?: boolean;
  supportsFileContext?: boolean;
  queuePaused?: boolean;
  locale?: Locale;
}

export interface ComposerQueuePresentation {
  willQueue: boolean;
  placeholder: string;
  submitLabel: string;
  submitTitle: string;
}

export function getComposerQueuePresentation(
  params: ComposerQueueHintParams
): ComposerQueuePresentation {
  const locale: Locale = params.locale ?? "en";

  if (params.hasPendingInteractions) {
    return {
      willQueue: false,
      placeholder: translate(locale, "chat.composer.pendingInteractionPlaceholder"),
      submitLabel: translate(locale, "common.send"),
      submitTitle: translate(locale, "common.send"),
    };
  }

  const willQueue =
    params.isActiveTurn &&
    params.controlMode !== "local_tmux" &&
    params.controlMode !== "local_readonly";

  if (willQueue) {
    return {
      willQueue: true,
      placeholder: params.queuePaused
        ? translate(locale, "chat.composer.queuePausedPlaceholder")
        : translate(locale, "chat.composer.queuePlaceholder"),
      submitLabel: translate(locale, "chat.composer.queueLabel"),
      submitTitle: params.queuePaused
        ? translate(locale, "chat.composer.queuePausedTitle")
        : translate(locale, "chat.composer.queueTitle"),
    };
  }

  const placeholder = params.supportsSlashCommands
    ? params.allowDollarSkill
      ? translate(locale, "chat.composer.sendSlashDollarPlaceholder")
      : translate(locale, "chat.composer.sendSlashPlaceholder")
    : params.supportsFileContext
      ? translate(locale, "chat.composer.sendFilesPlaceholder")
      : translate(locale, "chat.composer.sendNextPlaceholder");

  return {
    willQueue: false,
    placeholder,
    submitLabel: translate(locale, "common.send"),
    submitTitle: translate(locale, "chat.composer.sendTitle"),
  };
}

export function matchesQueueEventSession(
  frameMachineId: string | undefined,
  ev: Partial<SessionQueueUpdatedEvent> | undefined,
  session: Pick<SessionSummary, "machine_id" | "agent_type" | "session_id">
): ev is SessionQueueUpdatedEvent {
  if (!ev || typeof ev !== "object") return false;
  const mid = ev.machine_id || frameMachineId;
  return (
    mid === session.machine_id &&
    ev.agent_type === session.agent_type &&
    ev.session_id === session.session_id
  );
}

export async function executeSignedQueuedPromptAction(params: {
  client: Pick<HydraClient, "rpc">;
  vault: Pick<VaultKeyManager, "signWriteEnvelope">;
  machineId: string;
  agent: string;
  sessionId: string;
  queueId: string;
  action: typeof ActionInsertQueuedPrompt | typeof ActionCancelQueuedPrompt;
}): Promise<WireFrame<QueuedPromptActionResponse>> {
  const payload: QueuedPromptActionRequest = {
    agent: params.agent,
    session_id: params.sessionId,
    queue_id: params.queueId,
  };
  const signed = await params.vault.signWriteEnvelope(params.machineId, params.action, payload);
  return params.client.rpc<QueuedPromptActionResponse>(params.machineId, params.action, signed);
}
