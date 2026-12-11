import type { SignedWriteEnvelope } from "./types.js";

const MAX_CANONICAL_JSON_DEPTH = 64;

function resolveToJSON(val: unknown): unknown {
  if (
    val !== null &&
    typeof val === "object" &&
    typeof (val as { toJSON?: unknown }).toJSON === "function"
  ) {
    return (val as { toJSON: () => unknown }).toJSON();
  }
  return val;
}

function serializeResolved(val: unknown, depth: number): string {
  if (depth > MAX_CANONICAL_JSON_DEPTH) {
    throw new Error(`Maximum JSON nesting depth (${MAX_CANONICAL_JSON_DEPTH}) exceeded`);
  }

  if (val === null || val === undefined) {
    return "null";
  }
  if (typeof val === "boolean") {
    return val ? "true" : "false";
  }
  if (typeof val === "number") {
    if (!Number.isFinite(val)) {
      throw new Error(`Non-finite canonical JSON number: ${String(val)}`);
    }
    if (Object.is(val, -0) || val === 0) {
      return "0";
    }
    return JSON.stringify(val);
  }
  if (typeof val === "string") {
    return JSON.stringify(val);
  }
  if (Array.isArray(val)) {
    const items = val.map((item) => {
      const resolved = resolveToJSON(item);
      if (resolved === undefined) {
        return "null";
      }
      return serializeResolved(resolved, depth + 1);
    });
    return "[" + items.join(",") + "]";
  }
  if (typeof val === "object") {
    const rec = val as Record<string, unknown>;
    // JS Array.prototype.sort() compares strings in UTF-16 code unit order,
    // matching Go's lessUTF16 / RFC 8785 Section 3.2.3.
    const keys = Object.keys(rec).sort();
    const parts: string[] = [];
    for (const k of keys) {
      const resolved = resolveToJSON(rec[k]);
      // Match JSON.stringify: omit object properties whose value is undefined.
      if (resolved === undefined) {
        continue;
      }
      parts.push(JSON.stringify(k) + ":" + serializeResolved(resolved, depth + 1));
    }
    return "{" + parts.join(",") + "}";
  }

  throw new Error(`Unsupported canonical JSON value type: ${typeof val}`);
}

function serializeCanonical(rawVal: unknown, depth: number): string {
  return serializeResolved(resolveToJSON(rawVal), depth);
}

/**
 * Produces UTF-8 bytes matching Go's protocol.CanonicalWriteBytes byte-for-byte.
 */
export function canonicalWriteBytes(
  env: Omit<SignedWriteEnvelope, "owner_sig">
): Uint8Array {
  if (
    !env.req_id ||
    !env.machine_id ||
    !env.action ||
    !env.nonce ||
    !Number.isFinite(env.issued_at) ||
    !Number.isInteger(env.issued_at) ||
    env.issued_at === 0
  ) {
    throw new Error("Missing required fields in signed write envelope");
  }

  const payload = env.payload === undefined ? null : env.payload;
  const payloadJSON = serializeCanonical(payload, 0);

  const canonical =
    `{"action":${JSON.stringify(env.action)}` +
    `,"issued_at":${serializeCanonical(env.issued_at, 0)}` +
    `,"machine_id":${JSON.stringify(env.machine_id)}` +
    `,"nonce":${JSON.stringify(env.nonce)}` +
    `,"payload":${payloadJSON}` +
    `,"req_id":${JSON.stringify(env.req_id)}}`;

  return new TextEncoder().encode(canonical);
}
