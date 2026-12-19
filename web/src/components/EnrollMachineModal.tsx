import React, { useEffect, useRef, useState } from "react";
import { useTranslation } from "../i18n/index.js";

export interface EnrollModalState {
  command: string;
  fingerprint: string;
  expiresAt: number;
}

export interface EnrollMachineModalProps {
  enroll: EnrollModalState;
  onClose: () => void;
}

export function EnrollMachineModal({ enroll, onClose }: EnrollMachineModalProps) {
  const { t } = useTranslation();
  const [copied, setCopied] = useState(false);
  const copyTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const mountedRef = useRef(true);
  const copySeqRef = useRef(0);

  useEffect(() => {
    copySeqRef.current += 1;
    setCopied(false);
    if (copyTimerRef.current !== null) {
      clearTimeout(copyTimerRef.current);
      copyTimerRef.current = null;
    }
  }, [enroll.command]);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      copySeqRef.current += 1;
      if (copyTimerRef.current !== null) {
        clearTimeout(copyTimerRef.current);
        copyTimerRef.current = null;
      }
    };
  }, []);

  const handleCopy = () => {
    const clipboard = typeof navigator !== "undefined" ? navigator.clipboard : undefined;
    if (!clipboard?.writeText) return;
    const seq = ++copySeqRef.current;
    void clipboard
      .writeText(enroll.command)
      .then(() => {
        if (!mountedRef.current || copySeqRef.current !== seq) return;
        setCopied(true);
        if (copyTimerRef.current !== null) {
          clearTimeout(copyTimerRef.current);
        }
        copyTimerRef.current = setTimeout(() => {
          copyTimerRef.current = null;
          if (!mountedRef.current || copySeqRef.current !== seq) return;
          setCopied(false);
        }, 1500);
      })
      .catch(() => {});
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-end sm:items-center justify-center bg-overlay backdrop-blur-xs p-0 sm:p-4"
      role="dialog"
      aria-modal="true"
      aria-label={t("enroll.ariaLabel")}
    >
      <div className="w-full sm:max-w-lg rounded-t-2xl sm:rounded-2xl border border-line bg-surface p-5 space-y-3 shadow-2xl safe-pb">
        <h3 className="text-sm font-semibold tracking-tight text-fg">
          {t("enroll.title")}
        </h3>
        <p className="text-[11px] text-fg-muted font-mono break-all">
          {t("enroll.ownerFingerprint", { fingerprint: enroll.fingerprint })}
        </p>
        <pre className="rounded-lg border border-line-subtle bg-code p-3 text-xs font-mono text-code-fg overflow-x-auto whitespace-pre-wrap break-all">
          {enroll.command}
        </pre>
        <div className="flex justify-end gap-2 pt-1">
          <button
            type="button"
            onClick={handleCopy}
            className="rounded-lg bg-accent hover:bg-accent-hover px-3.5 py-2 text-xs font-semibold text-accent-fg transition"
          >
            {copied ? t("common.copied") : t("enroll.copyCommand")}
          </button>
          <button
            type="button"
            onClick={onClose}
            className="rounded-lg border border-line hover:bg-hover px-3.5 py-2 text-xs text-fg-secondary hover:text-fg transition"
          >
            {t("common.close")}
          </button>
        </div>
      </div>
    </div>
  );
}
