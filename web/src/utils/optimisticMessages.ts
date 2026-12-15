import type { ContentMessage } from "@actrls/protocol";
import { fileDraftKey, type ComposerFileDraft } from "./imageAttachment.js";

export interface OptimisticUserMessage {
  id: string;
  sessionKey: string;
  markdown: string;
  timestamp: number;
  baseUserCount: number;
  /** Max message seq in the local message window at send time for monotonic reconciliation. */
  baseLastSeq?: number;
  /** Value of read_messages request sequence when this optimistic entry was queued. */
  afterReqSeq?: number;
}

export function countUserMessages(messages: readonly Pick<ContentMessage, "role">[]): number {
  let count = 0;
  for (const msg of messages) {
    if (msg.role === "user") {
      count += 1;
    }
  }
  return count;
}

export function maxMessageSeq(
  messages: readonly Partial<Pick<ContentMessage, "seq">>[]
): number {
  let maxSeq = 0;
  for (const msg of messages) {
    if (typeof msg.seq === "number" && Number.isFinite(msg.seq) && msg.seq > maxSeq) {
      maxSeq = msg.seq;
    }
  }
  return maxSeq;
}

export function maxUserMessageSeq(
  messages: readonly (Pick<ContentMessage, "role"> & Partial<Pick<ContentMessage, "seq">>)[]
): number {
  let maxSeq = 0;
  for (const msg of messages) {
    if (
      msg.role === "user" &&
      typeof msg.seq === "number" &&
      Number.isFinite(msg.seq) &&
      msg.seq > maxSeq
    ) {
      maxSeq = msg.seq;
    }
  }
  return maxSeq;
}

/**
 * Formats display markdown for an optimistic user bubble with backend parity:
 * raw trimmed text + "[Image]" / "[N images]" marker, falling back to concise
 * "@path" (or "@path#Lstart-Lend") mentions when text is empty and project files
 * are attached. Never exposes base64 image data.
 */
export function formatOptimisticUserMarkdown(
  text: string,
  imageCount: number,
  files: readonly Pick<ComposerFileDraft, "path" | "startLine" | "endLine">[] = []
): string {
  let body = text.trim();
  if (!body && files.length > 0) {
    const mentions: string[] = [];
    for (const file of files) {
      const ref = fileDraftKey(file.path, file.startLine, file.endLine);
      if (ref) {
        mentions.push(`@${ref}`);
      }
    }
    body = mentions.join(" ");
  }
  if (imageCount <= 0) {
    return body;
  }
  const marker = imageCount === 1 ? "[Image]" : `[${imageCount} images]`;
  if (!body) {
    return marker;
  }
  return `${body}\n\n${marker}`;
}

export function appendOptimisticUserMessage(
  existing: readonly OptimisticUserMessage[],
  params: {
    id: string;
    sessionKey: string;
    markdown: string;
    timestamp: number;
    baseUserCount: number;
    baseLastSeq?: number;
    afterReqSeq?: number;
  }
): OptimisticUserMessage[] {
  const sameSession = existing.filter((opt) => opt.sessionKey === params.sessionKey);
  if (!params.markdown.trim()) {
    return sameSession;
  }
  let baseUserCount = params.baseUserCount;
  let baseLastSeq = params.baseLastSeq;
  if (sameSession.length > 0) {
    const prev = sameSession[sameSession.length - 1];
    if (prev.baseUserCount + 1 > baseUserCount) {
      baseUserCount = prev.baseUserCount + 1;
    }
    if (typeof prev.baseLastSeq === "number") {
      const nextBaseLastSeq = prev.baseLastSeq + 1;
      if (typeof baseLastSeq !== "number" || nextBaseLastSeq > baseLastSeq) {
        baseLastSeq = nextBaseLastSeq;
      }
    }
  }
  return [
    ...sameSession,
    {
      id: params.id,
      sessionKey: params.sessionKey,
      markdown: params.markdown,
      timestamp: params.timestamp,
      baseUserCount,
      ...(typeof baseLastSeq === "number" ? { baseLastSeq } : {}),
      ...(typeof params.afterReqSeq === "number" ? { afterReqSeq: params.afterReqSeq } : {}),
    },
  ];
}

/**
 * Reconciles session-scoped optimistic user bubbles against authoritative server
 * messages by both user-message count (`serverUserCount > opt.baseUserCount`) and
 * monotonic user sequence (`serverMaxUserSeq > opt.baseLastSeq`), so:
 * - stale pre-send `read_messages` responses never drop newly queued bubbles,
 * - consecutive identical prompts reconcile one-by-one without duplicates, and
 * - `>= 80`-message sessions where the `limit: 80` sliding window keeps
 *   `countUserMessages` constant still evict immediately as soon as a newer user
 *   message (`seq > baseLastSeq`) appears on the server.
 *
 * When `readReqSeq` is provided from a `read_messages` response started strictly after
 * `opt.afterReqSeq` (`readReqSeq > opt.afterReqSeq`), that post-send server response is
 * authoritative (backend overlays pending prompts before `send_prompt` returns), so any
 * entry still absent on the server (e.g., fast `/compact` that finished without writing
 * to disk) is evicted immediately.
 */
export function reconcileOptimisticUserMessages(
  optimistic: readonly OptimisticUserMessage[],
  sessionKey: string,
  serverMessages: readonly (Pick<ContentMessage, "role"> & Partial<Pick<ContentMessage, "seq">>)[],
  readReqSeq?: number
): OptimisticUserMessage[] {
  if (optimistic.length === 0) {
    return [];
  }
  const serverUserCount = countUserMessages(serverMessages);
  const serverMaxUserSeq = maxUserMessageSeq(serverMessages);
  const next = optimistic.filter((opt) => {
    if (opt.sessionKey !== sessionKey) {
      return false;
    }
    if (serverUserCount > opt.baseUserCount) {
      return false;
    }
    if (typeof opt.baseLastSeq === "number" && serverMaxUserSeq > opt.baseLastSeq) {
      return false;
    }
    if (
      typeof readReqSeq === "number" &&
      typeof opt.afterReqSeq === "number" &&
      readReqSeq > opt.afterReqSeq
    ) {
      return false;
    }
    return true;
  });
  if (
    next.length === optimistic.length &&
    next.every((item, idx) => item === optimistic[idx])
  ) {
    return optimistic as OptimisticUserMessage[];
  }
  return next;
}
