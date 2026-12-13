import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { AtSign, FolderOpen, ImagePlus, Loader2, Slash, X } from "lucide-react";
import type {
  ACtrlsClient,
  CLICatalog,
  FileTreeEntry,
  MachineInfo,
  SessionSummary,
  SlashCommand,
  VaultKeyManager,
} from "@actrls/protocol";
import { groupProjectsForMachine, splitProjectsByActivity } from "../views/sorting.js";
import { DirectoryPicker } from "./DirectoryPicker.js";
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

const SUPPORTED_CLIS = ["codex", "agy", "omp", "kimi-code"] as const;

interface Props {
  client: ACtrlsClient;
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
  const onlineMachines = useMemo(() => machines.filter((m) => m.online), [machines]);
  const initialMachine =
    defaultMachineId && onlineMachines.some((m) => m.machine_id === defaultMachineId)
      ? defaultMachineId
      : onlineMachines[0]?.machine_id ?? "";

  const [machineId, setMachineId] = useState(initialMachine);
  const [agent, setAgent] = useState(defaultAgent || "codex");
  const [projectPath, setProjectPath] = useState(defaultProjectPath || "");
  const [pickerOpen, setPickerOpen] = useState(!defaultProjectPath);
  const [permMode, setPermMode] = useState<"default" | "full-access">("default");
  const [model, setModel] = useState("");
  const [effort, setEffort] = useState("");
  const [catalog, setCatalog] = useState<CLICatalog | null>(null);
  const [catalogLoading, setCatalogLoading] = useState(false);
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

  useEffect(() => {
    if (onlineMachines.length === 0) {
      if (machineId !== "") setMachineId("");
      return;
    }
    if (!onlineMachines.some((m) => m.machine_id === machineId)) {
      const next =
        defaultMachineId && onlineMachines.some((m) => m.machine_id === defaultMachineId)
          ? defaultMachineId
          : onlineMachines[0].machine_id;
      setMachineId(next);
      setProjectPath("");
      setPickerOpen(true);
    }
  }, [onlineMachines, machineId, defaultMachineId]);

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
  }, [client, machineId, agent]);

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
  }, [client, machineId, agent, projectPath]);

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
        setErr("This CLI does not support image attachments.");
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
            if (!limitErr) limitErr = `At most ${MAX_PROMPT_IMAGES} images can be attached.`;
            continue;
          }
          if (total + draft.sizeBytes > MAX_TOTAL_IMAGE_BYTES) {
            revokeImageDraft(draft);
            if (!limitErr) limitErr = "Total attached images exceed the 6 MB limit.";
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
          setErr(e2 instanceof Error ? e2.message : "Failed to attach image");
        }
      } finally {
        if (!unmountedRef.current) {
          processingImagesCountRef.current = Math.max(0, processingImagesCountRef.current - 1);
          setProcessingImages(processingImagesCountRef.current > 0);
        }
      }
    },
    [supportsImages]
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
      setErr("Project path must be an absolute path starting with '/', or pick a folder with Browse.");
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
      setErr(e2 instanceof Error ? e2.message : "Failed to create session");
    } finally {
      setBusy(false);
    }
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-end sm:items-center justify-center bg-black/75 backdrop-blur-xs p-0 sm:p-4"
      role="dialog"
      aria-modal="true"
      aria-label="New Session"
    >
      <form
        onSubmit={submit}
        className="w-full sm:max-w-lg max-h-[92dvh] overflow-y-auto rounded-t-2xl sm:rounded-2xl border border-white/[0.08] bg-[#111318] p-5 space-y-4 shadow-2xl safe-pb"
      >
        <div className="flex items-center justify-between">
          <h2 className="text-sm font-semibold tracking-tight text-zinc-100">New Agent Session</h2>
          <button
            type="button"
            disabled={busy}
            onClick={onClose}
            aria-label="Close"
            className="rounded-lg p-1.5 text-zinc-400 hover:bg-white/[0.06] hover:text-zinc-100 transition"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        {err && (
          <div
            role="alert"
            className="rounded-lg border border-rose-500/30 bg-rose-950/40 px-3 py-2 text-xs text-rose-200"
          >
            {err}
          </div>
        )}

        {onlineMachines.length === 0 ? (
          <p className="text-xs text-amber-300">
            No online machines available. Connect an agent-server before creating a session.
          </p>
        ) : (
          <>
            <label className="block space-y-1.5">
              <span className="text-[11px] font-medium text-zinc-400">Machine</span>
              <select
                value={machineId}
                onChange={(e) => {
                  setMachineId(e.target.value);
                  setProjectPath("");
                  setPickerOpen(true);
                }}
                required
                className="w-full rounded-lg bg-[#090A0D] border border-white/[0.08] px-3 py-2 text-sm text-zinc-100 focus:border-white/25 focus:outline-none"
              >
                {onlineMachines.map((m) => (
                  <option key={m.machine_id} value={m.machine_id}>
                    {m.name} ({m.os})
                  </option>
                ))}
              </select>
            </label>

            <div className="grid grid-cols-2 gap-3">
              <label className="block space-y-1.5">
                <span className="text-[11px] font-medium text-zinc-400">CLI Agent</span>
                <select
                  value={agent}
                  onChange={(e) => setAgent(e.target.value)}
                  className="w-full rounded-lg bg-[#090A0D] border border-white/[0.08] px-3 py-2 text-sm font-mono text-zinc-100 focus:border-white/25 focus:outline-none"
                >
                  {SUPPORTED_CLIS.map((cli) => (
                    <option key={cli} value={cli}>
                      {cli}
                    </option>
                  ))}
                </select>
              </label>

              <label className="block space-y-1.5">
                <span className="text-[11px] font-medium text-zinc-400">Permission</span>
                <select
                  value={allowFullAccess ? permMode : "default"}
                  onChange={(e) => setPermMode(e.target.value as "default" | "full-access")}
                  className="w-full rounded-lg bg-[#090A0D] border border-white/[0.08] px-3 py-2 text-sm text-zinc-100 focus:border-white/25 focus:outline-none"
                >
                  <option value="default">Default (Ask to confirm)</option>
                  <option value="full-access" disabled={!allowFullAccess}>
                    {allowFullAccess ? "Full Access" : "Full Access (Disabled)"}
                  </option>
                </select>
              </label>
            </div>

            <div className="grid grid-cols-2 gap-3">
              <label className="block space-y-1.5">
                <span className="text-[11px] font-medium text-zinc-400">
                  Model {catalogLoading ? "(loading...)" : ""}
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
                  className="w-full rounded-lg bg-[#090A0D] border border-white/[0.08] px-3 py-2 text-xs text-zinc-100 disabled:opacity-55 focus:border-white/25 focus:outline-none"
                >
                  <option value="">CLI Default</option>
                  {(catalog?.models ?? []).map((m) => (
                    <option key={m.id} value={m.id}>
                      {m.name}
                    </option>
                  ))}
                </select>
              </label>

              <label className="block space-y-1.5">
                <span className="text-[11px] font-medium text-zinc-400">Reasoning Effort</span>
                <select
                  value={effort}
                  disabled={catalogLoading || availableEfforts.length === 0}
                  onChange={(e) => setEffort(e.target.value)}
                  className="w-full rounded-lg bg-[#090A0D] border border-white/[0.08] px-3 py-2 text-xs text-zinc-100 disabled:opacity-55 focus:border-white/25 focus:outline-none"
                >
                  <option value="">Default</option>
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
                  htmlFor="actrls-project-path-input"
                  className="text-[11px] font-medium text-zinc-400"
                >
                  Project Folder
                </label>
                <button
                  type="button"
                  onClick={() => setPickerOpen((v) => !v)}
                  aria-expanded={pickerOpen}
                  className={`inline-flex items-center gap-1 rounded-md border px-2 py-0.5 text-[11px] transition ${
                    pickerOpen
                      ? "border-white/20 bg-white/[0.09] text-zinc-100"
                      : "border-white/[0.08] bg-white/[0.03] text-zinc-300 hover:bg-white/[0.07] hover:text-zinc-100"
                  }`}
                >
                  <FolderOpen className="h-3 w-3" />
                  <span>{pickerOpen ? "Hide Browser" : "Browse..."}</span>
                </button>
              </div>
              <input
                id="actrls-project-path-input"
                type="text"
                list="actrls-known-project-paths"
                required
                value={projectPath}
                onChange={(e) => setProjectPath(e.target.value)}
                placeholder="/Users/you/path/to/project"
                className="w-full rounded-lg bg-[#090A0D] border border-white/[0.08] px-3 py-2 text-xs font-mono text-zinc-100 focus:border-white/25 focus:outline-none"
              />
              <datalist id="actrls-known-project-paths">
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
                <span className="text-[11px] font-medium text-zinc-400">Initial Prompt</span>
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
                          ? "Insert slash command or skill (/ or $)"
                          : "Insert slash command or skill (/)"
                        : "No slash commands reported for this CLI yet"
                    }
                    className="inline-flex items-center gap-1 rounded-md border border-white/[0.08] bg-white/[0.03] hover:bg-white/[0.07] px-2 py-0.5 text-[11px] text-zinc-300 disabled:opacity-40 transition"
                  >
                    <Slash className="h-3 w-3" />
                    <span>Cmd</span>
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
                    title={`Attach image (${attachedImages.length}/${MAX_PROMPT_IMAGES})`}
                    className="inline-flex items-center gap-1 rounded-md border border-white/[0.08] bg-white/[0.03] hover:bg-white/[0.07] px-2 py-0.5 text-[11px] text-zinc-300 disabled:opacity-40 transition"
                  >
                    {processingImages ? (
                      <Loader2 className="h-3 w-3 animate-spin" />
                    ) : (
                      <ImagePlus className="h-3 w-3" />
                    )}
                    <span>Image</span>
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
                        ? `Attach project file (${attachedFiles.length}/${MAX_PROMPT_FILES})`
                        : "Select a project folder first to attach files"
                    }
                    className="inline-flex items-center gap-1 rounded-md border border-white/[0.08] bg-white/[0.03] hover:bg-white/[0.07] px-2 py-0.5 text-[11px] text-zinc-300 disabled:opacity-40 transition"
                  >
                    <AtSign className="h-3 w-3" />
                    <span>File</span>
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
                  onKeyDown={(e) => {
                    if (e.nativeEvent.isComposing) return;
                    if (activeSlash && slashPopoverRef.current?.handleKeyDown(e)) {
                      return;
                    }
                    if (activeMention && mentionPopoverRef.current?.handleKeyDown(e)) {
                      return;
                    }
                  }}
                  placeholder={
                    supportsSlashCommands
                      ? "Describe the task to start... (/ commands & skills, @ files, paste images)"
                      : "Describe the task to start... (@ for project files, paste images)"
                  }
                  className="w-full rounded-lg bg-[#090A0D] border border-white/[0.08] px-3 py-2 text-sm text-zinc-100 placeholder:text-zinc-600 focus:border-white/25 focus:outline-none"
                />
              </div>
            </div>

            <div className="flex justify-end gap-2 pt-1">
              <button
                type="button"
                disabled={busy}
                onClick={onClose}
                className="rounded-lg px-3 py-2 text-xs text-zinc-400 hover:text-zinc-100 transition"
              >
                Cancel
              </button>
              <button
                type="submit"
                disabled={busy || processingImages || !projectPath.trim() || !hasPromptOrAttachments}
                className="rounded-lg bg-zinc-100 hover:bg-white disabled:opacity-40 px-4 py-2 text-xs font-semibold text-zinc-950 transition"
              >
                {busy ? "Creating..." : "Create Session"}
              </button>
            </div>
          </>
        )}
      </form>
    </div>
  );
}
