export interface ParsedFileLink {
  path: string;
  startLine?: number;
  endLine?: number;
}

const BLOCKED_SCHEMES_RE =
  /^(https?|mailto|tel|javascript|data|vbscript|blob|about|ftp|ftps|ws|wss|ssh):/i;
const ANY_AUTHORITY_SCHEME_RE = /^[a-zA-Z][a-zA-Z0-9+.-]*:\/\//;
const FILE_SCHEME_RE = /^file:\/\//i;
const ANY_URI_SCHEME_RE = /^[a-zA-Z][a-zA-Z0-9+.-]*:/;

/**
 * Intercepts file:// links and relative project file links (with optional #L10-L20 or :42 anchors).
 * Returns null for external/unsafe URLs (http/https/mailto/tel/javascript/data/vbscript/ftp/etc.)
 * or pure anchor links (#section).
 */
export function parseProjectFileLink(
  href: string,
  projectPath: string
): ParsedFileLink | null {
  if (!href) return null;

  let raw = href.trim();
  if (!raw || raw.startsWith("#") || raw.startsWith("//")) return null;
  if (/[\u0000-\u001f\u007f]/.test(raw)) return null;
  if (BLOCKED_SCHEMES_RE.test(raw)) return null;
  if (ANY_AUTHORITY_SCHEME_RE.test(raw) && !FILE_SCHEME_RE.test(raw)) {
    return null;
  }

  let startLine: number | undefined;
  let endLine: number | undefined;

  const hashIdx = raw.indexOf("#");
  if (hashIdx >= 0) {
    const frag = raw.slice(hashIdx + 1);
    raw = raw.slice(0, hashIdx);
    const m = /^L(\d+)(?:-L?(\d+))?$/i.exec(frag);
    if (m) {
      startLine = parseInt(m[1], 10);
      endLine = m[2] ? parseInt(m[2], 10) : startLine;
    }
  }

  if (!raw) return null;

  if (FILE_SCHEME_RE.test(raw)) {
    raw = raw.replace(FILE_SCHEME_RE, "");
    if (/^localhost\//i.test(raw)) {
      raw = raw.slice("localhost".length);
    }

    const colonMatch = /:(\d+)(?:-(\d+))?$/.exec(raw);
    if (colonMatch) {
      if (startLine === undefined) {
        startLine = parseInt(colonMatch[1], 10);
        endLine = colonMatch[2] ? parseInt(colonMatch[2], 10) : startLine;
      }
      raw = raw.slice(0, colonMatch.index);
    }

    try {
      raw = decodeURIComponent(raw);
    } catch {
      return null;
    }

    const normProj = projectPath.replace(/\/+$/, "");
    if (normProj && raw.startsWith(normProj + "/")) {
      raw = raw.slice(normProj.length + 1);
    }
  } else {
    const colonMatch = /:(\d+)(?:-(\d+))?$/.exec(raw);
    if (colonMatch) {
      if (startLine === undefined) {
        startLine = parseInt(colonMatch[1], 10);
        endLine = colonMatch[2] ? parseInt(colonMatch[2], 10) : startLine;
      }
      raw = raw.slice(0, colonMatch.index);
    }

    // Reject any remaining non-file URI scheme (e.g. custom:foo, urn:isbn:123).
    if (ANY_URI_SCHEME_RE.test(raw)) {
      return null;
    }

    try {
      raw = decodeURIComponent(raw);
    } catch {
      return null;
    }

    raw = raw.replace(/^(\.\/)+/, "");
  }

  if (!raw) return null;

  if (startLine !== undefined) {
    return { path: raw, startLine, endLine: endLine ?? startLine };
  }
  return { path: raw };
}
