import React, { useCallback, useMemo, useRef, useState } from "react";
import ReactMarkdown, { type Components } from "react-markdown";
import remarkGfm from "remark-gfm";
import { parseProjectFileLink, type ParsedFileLink } from "@actrls/protocol";

const SAFE_EXTERNAL_HREF_RE = /^(https?:|mailto:)/i;
const SAFE_IMAGE_SRC_RE = /^https?:/i;
const CONTROL_CHAR_RE = /[\u0000-\u001f\u007f]/;
const REMARK_PLUGINS = [remarkGfm];

export type ClassifiedMarkdownHref =
  | { kind: "file"; link: ParsedFileLink }
  | { kind: "external"; href: string }
  | { kind: "inert" };

export function classifyMarkdownHref(
  href: string | undefined,
  projectPath: string
): ClassifiedMarkdownHref {
  const trimmed = href?.trim() ?? "";
  if (!trimmed || CONTROL_CHAR_RE.test(trimmed)) {
    return { kind: "inert" };
  }
  const parsed = parseProjectFileLink(trimmed, projectPath);
  if (parsed) {
    return { kind: "file", link: parsed };
  }
  if (SAFE_EXTERNAL_HREF_RE.test(trimmed)) {
    return { kind: "external", href: trimmed };
  }
  return { kind: "inert" };
}

interface Props {
  markdown: string;
  projectPath: string;
  onOpenFileLink: (link: ParsedFileLink) => void;
}

function CodeBlock({ children, className }: { children: React.ReactNode; className?: string }) {
  const text = String(children ?? "").replace(/\n$/, "");
  const lines = text.split("\n").length;
  const [collapsed, setCollapsed] = useState(lines > 25);
  const [copied, setCopied] = useState(false);

  const copy = async () => {
    try {
      await navigator.clipboard.writeText(text);
      setCopied(true);
      setTimeout(() => setCopied(false), 1500);
    } catch {
      // ignore clipboard denial in insecure contexts
    }
  };

  return (
    <div className="my-2.5 rounded-lg border border-white/[0.08] bg-[#0D0F14] overflow-hidden">
      <div className="flex items-center justify-between px-3 py-1.5 bg-[#111318] border-b border-white/[0.05] text-[11px] text-zinc-400">
        <span className="font-mono">
          {className?.replace("language-", "") || "code"} ({lines} lines)
        </span>
        <div className="flex gap-2.5">
          {lines > 25 && (
            <button
              type="button"
              onClick={() => setCollapsed((c) => !c)}
              className="hover:text-zinc-100 transition"
            >
              {collapsed ? "Expand" : "Collapse"}
            </button>
          )}
          <button type="button" onClick={() => void copy()} className="hover:text-zinc-100 transition">
            {copied ? "Copied" : "Copy"}
          </button>
        </div>
      </div>
      {!collapsed && (
        <pre className="p-3 overflow-x-auto overscroll-x-contain text-xs leading-relaxed text-zinc-200 font-mono">
          <code>{text}</code>
        </pre>
      )}
    </div>
  );
}

const STATIC_MARKDOWN_COMPONENTS: Components = {
  pre({ children }) {
    return <>{children}</>;
  },
  code({ className, children }) {
    const isBlock = Boolean(className) || String(children).includes("\n");
    if (!isBlock) {
      return (
        <code className="rounded bg-white/[0.07] border border-white/[0.06] px-1.5 py-0.5 font-mono text-[12px] text-zinc-200">
          {children}
        </code>
      );
    }
    return <CodeBlock className={className}>{children}</CodeBlock>;
  },
  h1({ children }) {
    return <h1 className="text-lg font-semibold text-white mt-3 mb-1">{children}</h1>;
  },
  h2({ children }) {
    return <h2 className="text-base font-semibold text-white mt-3 mb-1">{children}</h2>;
  },
  h3({ children }) {
    return <h3 className="text-sm font-semibold text-white mt-2 mb-1">{children}</h3>;
  },
  p({ children }) {
    return <p className="leading-relaxed">{children}</p>;
  },
  ul({ children }) {
    return <ul className="list-disc pl-5 space-y-1">{children}</ul>;
  },
  ol({ children }) {
    return <ol className="list-decimal pl-5 space-y-1">{children}</ol>;
  },
  blockquote({ children }) {
    return (
      <blockquote className="border-l-2 border-slate-700 pl-3 text-slate-400 italic">
        {children}
      </blockquote>
    );
  },
  hr() {
    return <hr className="border-slate-800 my-3" />;
  },
  table({ children }) {
    return (
      <div className="overflow-x-auto overscroll-x-contain my-2">
        <table className="w-full border-collapse text-xs">{children}</table>
      </div>
    );
  },
  th({ children }) {
    return (
      <th className="border border-slate-800 bg-slate-900 px-2 py-1 text-left font-medium text-slate-200">
        {children}
      </th>
    );
  },
  td({ children }) {
    return <td className="border border-slate-800 px-2 py-1 text-slate-300">{children}</td>;
  },
};

function MarkdownContentInner({ markdown, projectPath, onOpenFileLink }: Props) {
  const projectPathRef = useRef(projectPath);
  projectPathRef.current = projectPath;
  const onOpenFileLinkRef = useRef(onOpenFileLink);
  onOpenFileLinkRef.current = onOpenFileLink;

  const urlTransform = useCallback((url: string, key: string): string => {
    const trimmed = url.trim();
    if (!trimmed || CONTROL_CHAR_RE.test(trimmed)) {
      return "";
    }
    if (key === "href") {
      return classifyMarkdownHref(trimmed, projectPathRef.current).kind !== "inert" ? trimmed : "";
    }
    if (SAFE_IMAGE_SRC_RE.test(trimmed)) {
      return trimmed;
    }
    return "";
  }, []);

  const components = useMemo<Components>(
    () => ({
      ...STATIC_MARKDOWN_COMPONENTS,
      a({ href, children }) {
        const classified = classifyMarkdownHref(href, projectPathRef.current);
        if (classified.kind === "file") {
          return (
            <button
              type="button"
              onClick={() => onOpenFileLinkRef.current(classified.link)}
              className="inline text-sky-400 underline decoration-sky-500/50 hover:text-sky-300 font-mono text-xs cursor-pointer"
            >
              {children}
            </button>
          );
        }
        if (classified.kind === "external") {
          return (
            <a
              href={classified.href}
              target="_blank"
              rel="noopener noreferrer"
              className="text-sky-400 underline hover:text-sky-300"
            >
              {children}
            </a>
          );
        }
        return <span className="text-slate-400">{children}</span>;
      },
    }),
    []
  );

  return (
    <div className="text-sm leading-relaxed text-slate-200 max-w-none break-words space-y-2">
      <ReactMarkdown
        remarkPlugins={REMARK_PLUGINS}
        urlTransform={urlTransform}
        components={components}
      >
        {markdown}
      </ReactMarkdown>
    </div>
  );
}

export const MarkdownContent = React.memo(MarkdownContentInner);
