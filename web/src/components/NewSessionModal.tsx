import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { AtSign, FolderOpen, ImagePlus, Loader2, Slash, X } from "lucide-react";
import type {
  HydraClient,
  CLICatalog,
  FileTreeEntry,
  MachineInfo,
  SessionSummary,
  SlashCommand,
  VaultKeyManager,
} from "@hydra/protocol";
import { groupProjectsForMachine, splitProjectsByActivity } from "../views/sorting.js";
import { DirectoryPicker } from "./DirectoryPicker.js";
import { NewSessionAccountBar } from "./accounts/NewSessionAccountBar.js";
import { ComposerAttachmentBar } from "./ComposerAttachmentBar.js";
import {
  FileMentionPopover,
  type FileMentionPopoverHandle,
} from "./FileMentionPopover.js";
import {
  SlashCommandPopover,
  type SlashCommandPopoverHandle,
} from "./SlashCommandPopover.js";
import {
  detectActiveFileMention,
  removeMentionToken,
  type ActiveFileMention,
} from "../utils/fileMention.js";
import { useImeCompositionGuard } from "../utils/composerKeyboard.js";
import {
  applySlashCommand,
  detectActiveSlashTrigger,
  type ActiveSlashTrigger,
} from "../utils/slashCommand.js";
import {
  ALLOWED_IMAGE_MIMES,
  MAX_PROMPT_FILES,
  MAX_PROMPT_IMAGES,
  MAX_TOTAL_IMAGE_BYTES,
  fileDraftKey,
  processImageFile,
  revokeImageDraft,
  revokeImageDrafts,
  toProtocolAttachments,
  type ComposerFileDraft,
  type ComposerImageDraft,
} from "../utils/imageAttachment.js";
import { useTranslation } from "../i18n/index.js";

const SUPPORTED_CLIS = ["codex", "agy", "omp", "kimi-code"] as const;

interface Props {
  client: HydraClient;
  vault: VaultKeyManager;
  machines: MachineInfo[];
  sessions: SessionSummary[];
  defaultMachineId?: string;
  defaultAgent?: string;
  defaultProjectPath?: string;
  onClose: () => void;
  onRequestUnlock: () => void;
  onCreated: (session?: SessionSummary) => void;
}

export function NewSessionModal({
  client,
  vault,
  machines,
  sessions,
  defaultMachineId,
  defaultAgent,
  defaultProjectPath,
  onClose,
  onRequestUnlock,
  onCreated,
}: Props) {
  const { t } = useTranslation();
  const onlineMachines = useMemo(() => machines.filter((m) => m.online), [machines]);
  const selectedMachine = useMemo(() => {
    if (defaultMachineId) {
      return machines.find((m) => m.machine_id === defaultMachineId) ?? null;
    }
    return onlineMachines[0] ?? null;
  }, [machines, onlineMachines, defaultMachineId]);
  const targetMachine = selectedMachine?.online ? selectedMachine : null;
  const machineId = targetMachine?.machine_id ?? "";
  const [agent, setAgent] = useState(defaultAgent || "codex");
  const [projectPath, setProjectPath] = useState(defaultProjectPath || "");
  const [pickerOpen, setPickerOpen] = useState(!defaultProjectPath);
  const [permMode, setPermMode] = useState<"default" | "full-access">("default");
  const [model, setModel] = useState("");
  const [effort, setEffort] = useState("");
  const [catalog, setCatalog] = useState<CLICatalog | null>(null);
  const [catalogLoading, setCatalogLoading] = useState(false);
  const [catalogRefreshNonce, setCatalogRefreshNonce] = useState(0);
  const [prompt, setPrompt] = useState("");
  const [attachedImages, setAttachedImages] = useState<ComposerImageDraft[]>([]);
  const [attachedFiles, setAttachedFiles] = useState<ComposerFileDraft[]>([]);
  const [processingImages, setProcessingImages] = useState(false);
  const [activeMention, setActiveMention] = useState<ActiveFileMention | null>(null);
  const [activeSlash, setActiveSlash] = useState<ActiveSlashTrigger | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");

  const attachedImagesRef = useRef<ComposerImageDraft[]>([]);
  attachedImagesRef.current = attachedImages;
  const attachedFilesRef = useRef<ComposerFileDraft[]>([]);
  attachedFilesRef.current = attachedFiles;
  const unmountedRef = useRef(false);
  const processingImagesCountRef = useRef(0);
  const promptRef = useRef<HTMLTextAreaElement | null>(null);
  const imageInputRef = useRef<HTMLInputElement | null>(null);
  const mentionPopoverRef = useRef<FileMentionPopoverHandle | null>(null);
  const slashPopoverRef = useRef<SlashCommandPopoverHandle | null>(null);
  const projectCatalogKeyRef = useRef("");
  const promptIme = useImeCompositionGuard();

  useEffect(() => {
    unmountedRef.current = false;
    return () => {
      unmountedRef.current = true;
      revokeImageDrafts(attachedImagesRef.current);
    };
  }, []);

  useEffect(() => {
    // Clear attached project files when machine or project folder changes.
    attachedFilesRef.current = [];
    setAttachedFiles([]);
    setActiveMention(null);
    setActiveSlash(null);
  }, [machineId, projectPath]);

  const prevMachineIdRef = useRef(machineId);
  useEffect(() => {
    if (prevMachineIdRef.current !== machineId) {
      prevMachineIdRef.current = machineId;
      setProjectPath("");
      setPickerOpen(true);
    }
  }, [machineId]);

  useEffect(() => {
    if (!machineId || !agent) {
      setCatalog(null);
      projectCatalogKeyRef.current = "";
      return;
    }
    let cancelled = false;
    const baseKey = `${machineId}:${agent}`;
    projectCatalogKeyRef.current = "";
    setCatalogLoading(true);
    setModel("");
    setEffort("");
    void (async () => {
      try {
        const resp = await client.rpc<CLICatalog>(machineId, "get_cli_catalog", { agent });
        if (cancelled) return;
        if (!resp.error && resp.payload) {
          const payload = resp.payload;
          setCatalog((prev) => {
            if (prev && projectCatalogKeyRef.current === baseKey && prev.commands) {
              return { ...payload, commands: prev.commands };
            }
            return payload;
          });
          if (!payload.allow_full_access) {
            setPermMode("default");
          }
          if (payload.default_model) {
            setModel(payload.default_model);
          }
          if (payload.default_effort) {
            setEffort(payload.default_effort);
          }
        } else {
          setCatalog(null);
        }
      } catch {
        if (!cancelled) setCatalog(null);
      } finally {
        if (!cancelled) setCatalogLoading(false);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [client, machineId, agent, catalogRefreshNonce]);

  // Refresh project-scoped commands/skills (e.g. Codex repo skills) without resetting selected model/effort.
  useEffect(() => {
    const trimmedPath = projectPath.trim();
    if (!machineId || !agent || !trimmedPath) {
      return;
    }
    let cancelled = false;
    const baseKey = `${machineId}:${agent}`;
    const timer = setTimeout(() => {
      void (async () => {
        try {
          const resp = await client.rpc<CLICatalog>(machineId, "get_cli_catalog", {
            agent,
            project_path: trimmedPath,
          });
          if (cancelled || resp.error || !resp.payload) return;
          projectCatalogKeyRef.current = baseKey;
          setCatalog((prev) =>
            prev
              ? { ...prev, commands: resp.payload?.commands ?? prev.commands }
              : resp.payload ?? null
          );
        } catch {
          // Ignore transient errors while user edits projectPath.
        }
      })();
    }, 250);
    return () => {
      cancelled = true;
      clearTimeout(timer);
    };
  }, [client, machineId, agent, projectPath, catalogRefreshNonce]);

  useEffect(() => {
    const onKeyDown = (ev: KeyboardEvent) => {
      if (ev.key === "Escape" && !ev.defaultPrevented && !busy) {
        onClose();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [busy, onClose]);

  const availableCommands = useMemo(() => {
    const raw = catalog?.commands ?? [];
    if (agent === "codex") {
      // Cannot compact an empty brand-new thread.
      return raw.filter((c) => c.name !== "compact");
    }
    return raw;
  }, [agent, catalog]);
  const supportsSlashCommands = availableCommands.length > 0;
  const allowDollarSkill = agent === "codex";

  const activeModelObj = useMemo(
    () => catalog?.models.find((m) => m.id === model) ?? null,
    [catalog, model]
  );

  const availableEfforts = useMemo(() => {
    if (activeModelObj?.supported_efforts && activeModelObj.supported_efforts.length > 0) {
      return activeModelObj.supported_efforts;
    }
    return catalog?.efforts ?? [];
  }, [activeModelObj, catalog]);

  const recentPaths = useMemo(() => {
    if (!machineId) return [];
    const groups = groupProjectsForMachine(sessions, machineId, 1);
    const { active, inactive } = splitProjectsByActivity(groups);
    return [...active, ...inactive].map((g) => g.projectPath).filter(Boolean);
  }, [sessions, machineId]);

  const allowFullAccess = catalog ? catalog.allow_full_access : false;
  const nativeSupported = catalog ? catalog.native_supported : true;
  const supportsImages =
    nativeSupported && (catalog?.prompt_capabilities ? catalog.prompt_capabilities.image : true);
  const supportsFiles = nativeSupported && projectPath.trim().startsWith("/");

  useEffect(() => {
    if (!supportsImages && attachedImagesRef.current.length > 0) {
      revokeImageDrafts(attachedImagesRef.current);
      attachedImagesRef.current = [];
      setAttachedImages([]);
    }
    if (!nativeSupported && attachedFilesRef.current.length > 0) {
      attachedFilesRef.current = [];
      setAttachedFiles([]);
      setActiveMention(null);
    }
  }, [supportsImages, nativeSupported]);

  const attachedFilePathSet = useMemo(
    () => new Set(attachedFiles.filter((f) => !f.startLine).map((f) => f.path)),
    [attachedFiles]
  );

  const addImageFiles = useCallback(
    async (rawFiles: FileList | File[]) => {
      const list = Array.from(rawFiles);
      if (list.length === 0) return;
      if (!supportsImages) {
        setErr(t("newSession.errNoImageSupport"));
        return;
      }
      processingImagesCountRef.current += 1;
      setProcessingImages(true);
      setErr("");
      const processed: ComposerImageDraft[] = [];
      try {
        for (const file of list) {
          if (unmountedRef.current) {
            revokeImageDrafts(processed);
            return;
          }
          const draft = await processImageFile(file);
          if (unmountedRef.current) {
            revokeImageDraft(draft);
            revokeImageDrafts(processed);
            return;
          }
          processed.push(draft);
        }

        const current = attachedImagesRef.current;
        let count = current.length;
        let total = current.reduce((s, img) => s + img.sizeBytes, 0);
        const accepted: ComposerImageDraft[] = [];
        let limitErr = "";
        for (const draft of processed) {
          if (count >= MAX_PROMPT_IMAGES) {
            revokeImageDraft(draft);
            if (!limitErr) {
              limitErr = t("newSession.errMaxImages", { max: MAX_PROMPT_IMAGES });
            }
            continue;
          }
          if (total + draft.sizeBytes > MAX_TOTAL_IMAGE_BYTES) {
            revokeImageDraft(draft);
            if (!limitErr) limitErr = t("newSession.errTotalImageBytes");
            continue;
          }
          accepted.push(draft);
          count += 1;
          total += draft.sizeBytes;
        }
        if (limitErr) setErr(limitErr);
        if (accepted.length > 0) {
          const next = [...current, ...accepted];
          attachedImagesRef.current = next;
          setAttachedImages(next);
        }
      } catch (e2) {
        revokeImageDrafts(processed);
        if (!unmountedRef.current) {
          setErr(e2 instanceof Error ? e2.message : t("newSession.errAttachImage"));
        }
      } finally {
        if (!unmountedRef.current) {
          processingImagesCountRef.current = Math.max(0, processingImagesCountRef.current - 1);
          setProcessingImages(processingImagesCountRef.current > 0);
        }
      }
    },
    [supportsImages, t]
  );

  const handleSelectMention = useCallback(
    (entry: FileTreeEntry) => {
      const key = fileDraftKey(entry.path);
      const current = attachedFilesRef.current;
      if (!current.some((f) => f.id === key) && current.length < MAX_PROMPT_FILES) {
        const nextFiles = [...current, { id: key, path: entry.path }];
        attachedFilesRef.current = nextFiles;
        setAttachedFiles(nextFiles);
      }
      if (activeMention) {
        const next = removeMentionToken(prompt, activeMention);
        setPrompt(next.text);
        setActiveMention(null);
        requestAnimationFrame(() => {
          const el = promptRef.current;
          if (el) {
            el.focus();
            el.setSelectionRange(next.caret, next.caret);
          }
        });
      } else {
        setActiveMention(null);
      }
    },
    [activeMention, prompt]
  );

  const hasPromptOrAttachments =
    prompt.trim().length > 0 || attachedImages.length > 0 || attachedFiles.length > 0;

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    const trimmedPath = projectPath.trim();
    const trimmedPrompt = prompt.trim();
    const attachments = toProtocolAttachments(attachedImages, attachedFiles);
    if (!machineId || !trimmedPath || (!trimmedPrompt && attachments.length === 0)) return;
    if (!trimmedPath.startsWith("/")) {
      setErr(t("newSession.errAbsolutePath"));
      return;
    }
    if (!vault.isUnlocked()) {
      onRequestUnlock();
      return;
    }
    setBusy(true);
    setErr("");
    try {
      const payload: Record<string, unknown> = {
        agent,
        project_path: trimmedPath,
        text: trimmedPrompt,
        permission_mode: allowFullAccess ? permMode : "default",
      };
      if (attachments.length > 0) {
        payload.attachments = attachments;
      }
      if (model.trim()) {
        payload.model = model.trim();
      }
      if (effort.trim()) {
        payload.effort = effort.trim();
      }
      const signed = await vault.signWriteEnvelope(machineId, "create_session", payload);
      const resp = await client.rpc<SessionSummary>(machineId, "create_session", signed);
      if (resp.error) {
        setErr(`${resp.error.code}: ${resp.error.message}`);
      } else {
        revokeImageDrafts(attachedImagesRef.current);
        onCreated(resp.payload);
      }
    } catch (e2) {
      setErr(e2 instanceof Error ? e2.message : t("newSession.errCreateSession"));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-end sm:items-center justify-center bg-overlay backdrop-blur-xs p-0 sm:p-4"
      role="dialog"
      aria-modal="true"
      aria-label={t("newSession.dialogAria")}
    >
      <form
        onSubmit={submit}
        className="w-full sm:max-w-lg max-h-[92dvh] overflow-y-auto rounded-t-2xl sm:rounded-2xl border border-line bg-surface p-5 space-y-4 shadow-2xl safe-pb"
      >
        <div className="flex items-center justify-between">
          <h2 className="text-sm font-semibold tracking-tight text-fg">{t("newSession.heading")}</h2>
          <button
            type="button"
            disabled={busy}
            onClick={onClose}
            aria-label={t("common.close")}
            className="rounded-lg p-1.5 text-fg-muted hover:bg-hover hover:text-fg transition"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        {err && (
          <div
            role="alert"
            className="rounded-lg border border-danger-line bg-danger-subtle px-3 py-2 text-xs text-danger"
          >
            {err}
          </div>
        )}

        {!targetMachine ? (
          <p className="text-xs text-warning">
            {selectedMachine
              ? t("newSession.machineOffline", { name: selectedMachine.name })
              : t("newSession.noOnlineMachines")}
          </p>
        ) : (
          <>
            <div className="flex items-center justify-between gap-2 rounded-lg border border-line-subtle bg-surface-subtle px-3 py-2 text-xs">
              <span className="text-fg-muted">{t("newSession.machineLabel")}</span>
              <span className="inline-flex items-center gap-1.5 font-medium text-fg min-w-0">
                <span className="h-2 w-2 rounded-full bg-success-solid shrink-0" />
                <span className="truncate">{targetMachine.name}</span>
                {targetMachine.os && (
                  <span className="text-[11px] font-normal text-fg-muted shrink-0">
                    ({targetMachine.os})
                  </span>
                )}
              </span>
            </div>

            <div className="grid grid-cols-2 gap-3">
              <label className="block space-y-1.5">
                <span className="text-[11px] font-medium text-fg-muted">{t("newSession.cliAgent")}</span>
                <select
                  value={agent}
                  onChange={(e) => setAgent(e.target.value)}
                  className="w-full rounded-lg bg-input border border-line px-3 py-2 text-sm font-mono text-fg focus:border-line-strong focus:outline-none"
                >
                  {SUPPORTED_CLIS.map((cli) => (
                    <option key={cli} value={cli}>
                      {cli}
                    </option>
                  ))}
                </select>
              </label>

              <label className="block space-y-1.5">
                <span className="text-[11px] font-medium text-fg-muted">{t("newSession.permission")}</span>
                <select
                  value={allowFullAccess ? permMode : "default"}
                  onChange={(e) => setPermMode(e.target.value as "default" | "full-access")}
                  className="w-full rounded-lg bg-input border border-line px-3 py-2 text-sm text-fg focus:border-line-strong focus:outline-none"
                >
                  <option value="default">{t("newSession.permDefault")}</option>
                  <option value="full-access" disabled={!allowFullAccess}>
                    {allowFullAccess
                      ? t("newSession.permFullAccess")
                      : t("newSession.permFullAccessDisabled")}
                  </option>
                </select>
              </label>
            </div>

            <NewSessionAccountBar
              client={client}
              vault={vault}
              machine={targetMachine}
              agent={agent}
              onRequestUnlock={onRequestUnlock}
              onAccountSwitched={() => setCatalogRefreshNonce((n) => n + 1)}
            />

            <div className="grid grid-cols-2 gap-3">
              <label className="block space-y-1.5">
                <span className="text-[11px] font-medium text-fg-muted">
                  {catalogLoading ? t("newSession.modelLoading") : t("newSession.model")}
                </span>
                <select
                  value={model}
                  disabled={catalogLoading || !catalog || catalog.models.length === 0}
                  onChange={(e) => {
                    const nextModel = e.target.value;
                    setModel(nextModel);
                    const found = catalog?.models.find((m) => m.id === nextModel);
                    const nextEfforts = found?.supported_efforts ?? catalog?.efforts ?? [];
                    if (!nextModel) {
                      setEffort(catalog?.default_effort ?? "");
                    } else if (found?.default_effort) {
                      setEffort(found.default_effort);
                    } else if (effort && !nextEfforts.includes(effort)) {
                      setEffort("");
                    }
                  }}
                  className="w-full rounded-lg bg-input border border-line px-3 py-2 text-xs text-fg disabled:opacity-55 focus:border-line-strong focus:outline-none"
                >
                  <option value="">{t("newSession.cliDefault")}</option>
                  {(catalog?.models ?? []).map((m) => (
                    <option key={m.id} value={m.id}>
                      {m.name}
                    </option>
                  ))}
                </select>
              </label>

              <label className="block space-y-1.5">
                <span className="text-[11px] font-medium text-fg-muted">
                  {t("newSession.reasoningEffort")}
                </span>
                <select
                  value={effort}
                  disabled={catalogLoading || availableEfforts.length === 0}
                  onChange={(e) => setEffort(e.target.value)}
                  className="w-full rounded-lg bg-input border border-line px-3 py-2 text-xs text-fg disabled:opacity-55 focus:border-line-strong focus:outline-none"
                >
                  <option value="">{t("common.default")}</option>
                  {availableEfforts.map((eff) => (
                    <option key={eff} value={eff}>
                      {eff}
                    </option>
                  ))}
                </select>
              </label>
            </div>

            <div className="space-y-1.5">
              <div className="flex items-center justify-between gap-2">
                <label
                  htmlFor="hydra-project-path-input"
                  className="text-[11px] font-medium text-fg-muted"
                >
                  {t("newSession.projectFolder")}
                </label>
                <button
                  type="button"
                  onClick={() => setPickerOpen((v) => !v)}
                  aria-expanded={pickerOpen}
                  className={`inline-flex items-center gap-1 rounded-md border px-2 py-0.5 text-[11px] transition ${
                    pickerOpen
                      ? "border-line-strong bg-active text-fg"
                      : "border-line bg-surface-subtle text-fg-secondary hover:bg-hover hover:text-fg"
                  }`}
                >
                  <FolderOpen className="h-3 w-3" />
                  <span>{pickerOpen ? t("newSession.hideBrowser") : t("newSession.browse")}</span>
                </button>
              </div>
              <input
                id="hydra-project-path-input"
                type="text"
                list="hydra-known-project-paths"
                required
                value={projectPath}
                onChange={(e) => setProjectPath(e.target.value)}
                placeholder="/Users/you/path/to/project"
                className="w-full rounded-lg bg-input border border-line px-3 py-2 text-xs font-mono text-fg placeholder:text-fg-faint focus:border-line-strong focus:outline-none"
              />
              <datalist id="hydra-known-project-paths">
                {recentPaths.map((p) => (
                  <option key={p} value={p} />
                ))}
              </datalist>
              {pickerOpen && machineId && (
                <DirectoryPicker
                  client={client}
                  machineId={machineId}
                  selectedPath={projectPath}
                  recentPaths={recentPaths}
                  onSelectPath={(p) => setProjectPath(p)}
                  onClose={() => setPickerOpen(false)}
                />
              )}
            </div>

            <div className="space-y-1.5">
              <div className="flex items-center justify-between gap-2">
                <span className="text-[11px] font-medium text-fg-muted">
                  {t("newSession.initialPrompt")}
                </span>
                <div className="flex items-center gap-1">
                  <input
                    ref={imageInputRef}
                    type="file"
                    accept={ALLOWED_IMAGE_MIMES.join(",")}
                    multiple
                    className="hidden"
                    onChange={(e) => {
                      if (e.target.files && e.target.files.length > 0) {
                        void addImageFiles(e.target.files);
                      }
                      e.target.value = "";
                    }}
                  />
                  <button
                    type="button"
                    disabled={!supportsSlashCommands || busy}
                    onClick={() => {
                      const el = promptRef.current;
                      const trimmedStart = prompt.replace(/^\s+/, "");
                      let nextVal = prompt;
                      let nextCaret = 1;
                      if (trimmedStart.startsWith("/")) {
                        const leadLen = prompt.length - trimmedStart.length;
                        const spaceIdx = trimmedStart.search(/\s/);
                        nextCaret = leadLen + (spaceIdx < 0 ? trimmedStart.length : spaceIdx);
                      } else {
                        nextVal = `/${prompt}`;
                        nextCaret = 1;
                      }
                      setPrompt(nextVal);
                      setActiveMention(null);
                      setActiveSlash(detectActiveSlashTrigger(nextVal, nextCaret, allowDollarSkill));
                      requestAnimationFrame(() => {
                        el?.focus();
                        el?.setSelectionRange(nextCaret, nextCaret);
                      });
                    }}
                    title={
                      supportsSlashCommands
                        ? allowDollarSkill
                          ? t("newSession.cmdTitleDollar")
                          : t("newSession.cmdTitle")
                        : t("newSession.cmdNone")
                    }
                    className="inline-flex items-center gap-1 rounded-md border border-line bg-surface-subtle hover:bg-hover px-2 py-0.5 text-[11px] text-fg-secondary hover:text-fg disabled:opacity-40 transition"
                  >
                    <Slash className="h-3 w-3" />
                    <span>{t("newSession.cmdLabel")}</span>
                  </button>
                  <button
                    type="button"
                    disabled={
                      !supportsImages ||
                      busy ||
                      processingImages ||
                      attachedImages.length >= MAX_PROMPT_IMAGES
                    }
                    onClick={() => imageInputRef.current?.click()}
                    title={t("newSession.attachImageTitle", {
                      count: attachedImages.length,
                      max: MAX_PROMPT_IMAGES,
                    })}
                    className="inline-flex items-center gap-1 rounded-md border border-line bg-surface-subtle hover:bg-hover px-2 py-0.5 text-[11px] text-fg-secondary hover:text-fg disabled:opacity-40 transition"
                  >
                    {processingImages ? (
                      <Loader2 className="h-3 w-3 animate-spin" />
                    ) : (
                      <ImagePlus className="h-3 w-3" />
                    )}
                    <span>{t("newSession.imageLabel")}</span>
                  </button>
                  <button
                    type="button"
                    disabled={!supportsFiles || busy || attachedFiles.length >= MAX_PROMPT_FILES}
                    onClick={() => {
                      const el = promptRef.current;
                      const caret = el?.selectionStart ?? prompt.length;
                      const before = prompt.slice(0, caret);
                      const after = prompt.slice(caret);
                      const insert = before.length > 0 && !/\s$/.test(before) ? " @" : "@";
                      const nextVal = before + insert + after;
                      const nextCaret = before.length + insert.length;
                      setPrompt(nextVal);
                      setActiveSlash(null);
                      setActiveMention(detectActiveFileMention(nextVal, nextCaret));
                      requestAnimationFrame(() => {
                        el?.focus();
                        el?.setSelectionRange(nextCaret, nextCaret);
                      });
                    }}
                    title={
                      supportsFiles
                        ? t("newSession.attachFileTitle", {
                            count: attachedFiles.length,
                            max: MAX_PROMPT_FILES,
                          })
                        : t("newSession.selectFolderFirstTitle")
                    }
                    className="inline-flex items-center gap-1 rounded-md border border-line bg-surface-subtle hover:bg-hover px-2 py-0.5 text-[11px] text-fg-secondary hover:text-fg disabled:opacity-40 transition"
                  >
                    <AtSign className="h-3 w-3" />
                    <span>{t("newSession.fileLabel")}</span>
                  </button>
                </div>
              </div>

              <ComposerAttachmentBar
                images={attachedImages}
                files={attachedFiles}
                disabled={busy}
                onRemoveImage={(id) => {
                  const current = attachedImagesRef.current;
                  const target = current.find((img) => img.id === id);
                  if (target) revokeImageDraft(target);
                  const next = current.filter((img) => img.id !== id);
                  attachedImagesRef.current = next;
                  setAttachedImages(next);
                }}
                onRemoveFile={(id) => {
                  const next = attachedFilesRef.current.filter((f) => f.id !== id);
                  attachedFilesRef.current = next;
                  setAttachedFiles(next);
                }}
              />

              <div className="relative">
                {activeSlash && supportsSlashCommands && (
                  <SlashCommandPopover
                    ref={slashPopoverRef}
                    commands={availableCommands}
                    trigger={activeSlash.trigger}
                    query={activeSlash.query}
                    onSelect={(cmd: SlashCommand) => {
                      const next = applySlashCommand(prompt, activeSlash, cmd);
                      setPrompt(next.text);
                      setActiveSlash(null);
                      setActiveMention(null);
                      requestAnimationFrame(() => {
                        const el = promptRef.current;
                        el?.focus();
                        el?.setSelectionRange(next.caret, next.caret);
                      });
                    }}
                    onClose={() => setActiveSlash(null)}
                  />
                )}
                {!activeSlash && activeMention && supportsFiles && (
                  <FileMentionPopover
                    ref={mentionPopoverRef}
                    client={client}
                    machineId={machineId}
                    projectPath={projectPath.trim()}
                    query={activeMention.query}
                    attachedPaths={attachedFilePathSet}
                    onSelect={handleSelectMention}
                    onClose={() => setActiveMention(null)}
                  />
                )}
                <textarea
                  ref={promptRef}
                  rows={3}
                  value={prompt}
                  onChange={(e) => {
                    const val = e.target.value;
                    const caret = e.target.selectionStart ?? 0;
                    setPrompt(val);
                    const slash = supportsSlashCommands
                      ? detectActiveSlashTrigger(val, caret, allowDollarSkill)
                      : null;
                    if (slash) {
                      setActiveSlash(slash);
                      setActiveMention(null);
                    } else {
                      setActiveSlash(null);
                      setActiveMention(
                        supportsFiles ? detectActiveFileMention(val, caret) : null
                      );
                    }
                  }}
                  onClick={(e) => {
                    const val = e.currentTarget.value;
                    const caret = e.currentTarget.selectionStart ?? 0;
                    const slash = supportsSlashCommands
                      ? detectActiveSlashTrigger(val, caret, allowDollarSkill)
                      : null;
                    if (slash) {
                      setActiveSlash(slash);
                      setActiveMention(null);
                    } else {
                      setActiveSlash(null);
                      setActiveMention(
                        supportsFiles ? detectActiveFileMention(val, caret) : null
                      );
                    }
                  }}
                  onKeyUp={(e) => {
                    if (
                      e.key === "ArrowLeft" ||
                      e.key === "ArrowRight" ||
                      e.key === "Home" ||
                      e.key === "End"
                    ) {
                      const val = e.currentTarget.value;
                      const caret = e.currentTarget.selectionStart ?? 0;
                      const slash = supportsSlashCommands
                        ? detectActiveSlashTrigger(val, caret, allowDollarSkill)
                        : null;
                      if (slash) {
                        setActiveSlash(slash);
                        setActiveMention(null);
                      } else {
                        setActiveSlash(null);
                        setActiveMention(
                          supportsFiles ? detectActiveFileMention(val, caret) : null
                        );
                      }
                    }
                  }}
                  onPaste={(e) => {
                    const items = Array.from(e.clipboardData?.files ?? []).filter((f) =>
                      f.type.startsWith("image/")
                    );
                    if (items.length > 0) {
                      e.preventDefault();
                      void addImageFiles(items);
                    }
                  }}
                  onCompositionStart={promptIme.onCompositionStart}
                  onCompositionEnd={promptIme.onCompositionEnd}
                  onBlur={promptIme.onBlur}
                  onKeyDown={(e) => {
                    if (promptIme.isComposingKeyDown(e)) return;
                    if (activeSlash && slashPopoverRef.current?.handleKeyDown(e)) {
                      return;
                    }
                    if (activeMention && mentionPopoverRef.current?.handleKeyDown(e)) {
                      return;
                    }
                  }}
                  placeholder={
                    supportsSlashCommands
                      ? t("newSession.promptPlaceholderSlash")
                      : t("newSession.promptPlaceholderFiles")
                  }
                  className="w-full rounded-lg bg-input border border-line px-3 py-2 text-sm text-fg placeholder:text-fg-faint focus:border-line-strong focus:outline-none"
                />
              </div>
            </div>

            <div className="flex justify-end gap-2 pt-1">
              <button
                type="button"
                disabled={busy}
                onClick={onClose}
                className="rounded-lg px-3 py-2 text-xs text-fg-muted hover:text-fg transition"
              >
                {t("common.cancel")}
              </button>
              <button
                type="submit"
                disabled={busy || processingImages || !projectPath.trim() || !hasPromptOrAttachments}
                className="rounded-lg bg-accent hover:bg-accent-hover disabled:opacity-40 px-4 py-2 text-xs font-semibold text-accent-fg transition"
              >
                {busy ? t("common.creating") : t("newSession.createSession")}
              </button>
            </div>
          </>
        )}
      </form>
    </div>
  );
}
