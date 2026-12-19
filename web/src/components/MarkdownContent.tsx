import React, { useCallback, useMemo, useRef, useState } from "react";
import ReactMarkdown, { type Components } from "react-markdown";
import remarkGfm from "remark-gfm";
import { parseProjectFileLink, type ParsedFileLink } from "@hydra/protocol";
import { MermaidBlock, isMermaidLanguage } from "./MermaidBlock.js";
import { useTranslation } from "../i18n/index.js";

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
  isStreaming?: boolean;
  onOpenFileLink: (link: ParsedFileLink) => void;
}

function CodeBlock({ children, className }: { children: React.ReactNode; className?: string }) {
  const { t } = useTranslation();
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
    <div className="my-2.5 rounded-lg border border-line bg-code overflow-hidden">
      <div className="flex items-center justify-between px-3 py-1.5 bg-code-header border-b border-line-subtle text-[11px] text-fg-muted">
        <span className="font-mono">
          {className?.replace("language-", "") || t("markdown.codeDefaultLang")} (
          {t("markdown.linesCount", { count: lines })})
        </span>
        <div className="flex gap-2.5">
          {lines > 25 && (
            <button
              type="button"
              onClick={() => setCollapsed((c) => !c)}
              className="hover:text-fg transition"
            >
              {collapsed ? t("markdown.expand") : t("markdown.collapse")}
            </button>
          )}
          <button type="button" onClick={() => void copy()} className="hover:text-fg transition">
            {copied ? t("markdown.copied") : t("common.copy")}
          </button>
        </div>
      </div>
      {!collapsed && (
        <pre className="p-3 overflow-x-auto overscroll-x-contain text-xs leading-relaxed text-code-fg font-mono">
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
  h1({ children }) {
    return <h1 className="text-lg font-semibold text-fg mt-3 mb-1">{children}</h1>;
  },
  h2({ children }) {
    return <h2 className="text-base font-semibold text-fg mt-3 mb-1">{children}</h2>;
  },
  h3({ children }) {
    return <h3 className="text-sm font-semibold text-fg mt-2 mb-1">{children}</h3>;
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
      <blockquote className="border-l-2 border-line-strong pl-3 text-fg-muted italic">
        {children}
      </blockquote>
    );
  },
  hr() {
    return <hr className="border-line my-3" />;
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
      <th className="border border-line bg-surface-subtle px-2 py-1 text-left font-medium text-fg">
        {children}
      </th>
    );
  },
  td({ children }) {
    return <td className="border border-line px-2 py-1 text-fg-secondary">{children}</td>;
  },
};

function MarkdownContentInner({ markdown, projectPath, isStreaming = false, onOpenFileLink }: Props) {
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
      code({ className, children }) {
        const raw = String(children ?? "");
        const isBlock = Boolean(className) || raw.includes("\n");
        if (!isBlock) {
          return (
            <code className="rounded bg-code-inline border border-line-subtle px-1.5 py-0.5 font-mono text-[12px] text-code-fg">
              {children}
            </code>
          );
        }
        if (isMermaidLanguage(className)) {
          return <MermaidBlock text={raw.replace(/\n$/, "")} isStreaming={isStreaming} />;
        }
        return <CodeBlock className={className}>{children}</CodeBlock>;
      },
      a({ href, children }) {
        const classified = classifyMarkdownHref(href, projectPathRef.current);
        if (classified.kind === "file") {
          return (
            <button
              type="button"
              onClick={() => onOpenFileLinkRef.current(classified.link)}
              className="inline text-accent-text underline decoration-accent-line hover:opacity-80 font-mono text-xs cursor-pointer transition"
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
              className="text-accent-text underline decoration-accent-line hover:opacity-80 transition"
            >
              {children}
            </a>
          );
        }
        return <span className="text-fg-muted">{children}</span>;
      },
    }),
    [isStreaming]
  );

  return (
    <div className="text-sm leading-relaxed text-fg-secondary max-w-none break-words space-y-2">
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
