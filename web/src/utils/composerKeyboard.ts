import { useCallback, useRef } from "react";
import type React from "react";

/**
 * Safari/WebKit fires `compositionend` BEFORE the committing Enter `keydown`.
 * Keep this window tight (50ms) so fast Chrome users committing via Space and
 * immediately pressing Enter are not swallowed, and clear it on the first
 * intercepted Enter or any non-Enter keydown.
 */
export const IME_POST_COMPOSITION_GUARD_MS = 50;

/**
 * Media query matching touch-primary devices without hover (phones / tablets
 * without a hardware pointing device), where the soft keyboard Return key
 * inserts a newline and users tap the explicit Send button.
 */
export const TOUCH_COARSE_POINTER_QUERY = "(pointer: coarse) and (hover: none)";

export interface ImeCompositionState {
  isComposing: boolean;
  lastCompositionEndAt: number | null;
}

export interface ComposerKeyboardEventLike {
  key: string;
  keyCode?: number;
  isComposing?: boolean;
  shiftKey?: boolean;
  ctrlKey?: boolean;
  metaKey?: boolean;
  altKey?: boolean;
  repeat?: boolean;
  nativeEvent?: {
    isComposing?: boolean;
    keyCode?: number;
  };
  preventDefault: () => void;
}

export type ComposerEnterAction = "submit" | "prevent" | "newline" | "ignore";

export function createImeCompositionState(): ImeCompositionState {
  return {
    isComposing: false,
    lastCompositionEndAt: null,
  };
}

export function markImeCompositionStart(state: ImeCompositionState): void {
  state.isComposing = true;
  state.lastCompositionEndAt = null;
}

export function markImeCompositionEnd(
  state: ImeCompositionState,
  now: number = Date.now()
): void {
  state.isComposing = false;
  state.lastCompositionEndAt = now;
}

export function resetImeCompositionState(state: ImeCompositionState): void {
  state.isComposing = false;
  state.lastCompositionEndAt = null;
}

export function hasModifierKey(
  e: Pick<ComposerKeyboardEventLike, "shiftKey" | "ctrlKey" | "metaKey" | "altKey">
): boolean {
  return Boolean(e.shiftKey || e.ctrlKey || e.metaKey || e.altKey);
}

/**
 * 5-layer CJK IME guard for `keydown` events:
 * 1. `nativeEvent.isComposing` / `e.isComposing`
 * 2. Tracked `compositionstart`/`compositionend` ref state
 * 3. `e.key === "Process"`
 * 4. Legacy `keyCode === 229`
 * 5. Safari/WebKit post-`compositionend` lag window (`<= guardMs`)
 *
 * The post-`compositionend` timestamp is consumed immediately when intercepting
 * the first lagged Enter or on any non-Enter keydown.
 */
export function isImeComposingKeyEvent(
  e: ComposerKeyboardEventLike,
  state: ImeCompositionState,
  now: number = Date.now(),
  guardMs: number = IME_POST_COMPOSITION_GUARD_MS
): boolean {
  const nativeIsComposing = Boolean(e.nativeEvent?.isComposing ?? e.isComposing);
  const keyCode = e.nativeEvent?.keyCode ?? e.keyCode;
  const activeIme =
    nativeIsComposing ||
    state.isComposing ||
    e.key === "Process" ||
    keyCode === 229;

  const hasRecentCompositionEnd =
    state.lastCompositionEndAt !== null &&
    now >= state.lastCompositionEndAt &&
    now - state.lastCompositionEndAt <= guardMs;

  if (activeIme) {
    // If Safari emits a lagged Enter after `compositionend` with keyCode 229,
    // consume the guard so a subsequent real Enter sends normally.
    if (e.key === "Enter" && !state.isComposing && state.lastCompositionEndAt !== null) {
      state.lastCompositionEndAt = null;
    }
    return true;
  }

  if (e.key === "Enter") {
    if (hasRecentCompositionEnd) {
      state.lastCompositionEndAt = null;
      return true;
    }
    state.lastCompositionEndAt = null;
    return false;
  }

  // Any non-Enter keydown clears the post-composition guard immediately.
  state.lastCompositionEndAt = null;
  return false;
}

export function isTouchCoarsePointerDevice(
  matchMediaFn?: (query: string) => { matches: boolean }
): boolean {
  const fn =
    matchMediaFn ??
    (typeof window !== "undefined" && typeof window.matchMedia === "function"
      ? window.matchMedia.bind(window)
      : undefined);
  if (!fn) return false;
  try {
    return Boolean(fn(TOUCH_COARSE_POINTER_QUERY)?.matches);
  } catch {
    return false;
  }
}

export interface ResolveComposerEnterOptions {
  canSubmit: boolean;
  isTouchCoarsePointer?: boolean;
}

/**
 * Decides how a chat `<textarea>` composer should handle a non-IME `keydown`.
 * Call `isImeComposingKeyEvent` and any open popover key handlers BEFORE this.
 */
export function resolveComposerEnterAction(
  e: ComposerKeyboardEventLike,
  options: ResolveComposerEnterOptions
): ComposerEnterAction {
  if (e.key !== "Enter") return "ignore";
  if (e.shiftKey) return "newline";
  if (e.altKey) return "ignore";

  const isModEnter = Boolean(e.metaKey || e.ctrlKey);
  const isTouch = Boolean(options.isTouchCoarsePointer);

  // On touch-only coarse-pointer devices, plain Enter inserts a newline;
  // Cmd/Ctrl+Enter remains accepted (e.g. tablet hardware keyboards).
  if (!isModEnter && isTouch) {
    return "newline";
  }

  if (e.repeat) {
    return "prevent";
  }

  return options.canSubmit ? "submit" : "prevent";
}

/**
 * Guards single-line `<input>` inside `<form>` (e.g. Workroom wake-member form)
 * so CJK IME committing Enter (including Safari lagged Enter) or key-repeat
 * never triggers premature form submission.
 *
 * Returns `true` if the Enter event was blocked (`preventDefault` called).
 */
export function handleImeSafeFormInputKeyDown(
  e: ComposerKeyboardEventLike,
  state: ImeCompositionState,
  now: number = Date.now(),
  guardMs: number = IME_POST_COMPOSITION_GUARD_MS
): boolean {
  const composing = isImeComposingKeyEvent(e, state, now, guardMs);
  if (e.key === "Enter" && (composing || e.repeat)) {
    e.preventDefault();
    return true;
  }
  return false;
}

export interface UseImeCompositionGuardOptions {
  now?: () => number;
  guardMs?: number;
}

export interface ImeCompositionGuardHandle {
  stateRef: React.MutableRefObject<ImeCompositionState>;
  onCompositionStart: () => void;
  onCompositionEnd: () => void;
  onBlur: () => void;
  isComposingKeyDown: (e: ComposerKeyboardEventLike) => boolean;
}

export function useImeCompositionGuard(
  options: UseImeCompositionGuardOptions = {}
): ImeCompositionGuardHandle {
  const { now = Date.now, guardMs = IME_POST_COMPOSITION_GUARD_MS } = options;
  const stateRef = useRef<ImeCompositionState>(createImeCompositionState());

  const onCompositionStart = useCallback(() => {
    markImeCompositionStart(stateRef.current);
  }, []);

  const onCompositionEnd = useCallback(() => {
    markImeCompositionEnd(stateRef.current, now());
  }, [now]);

  const onBlur = useCallback(() => {
    resetImeCompositionState(stateRef.current);
  }, []);

  const isComposingKeyDown = useCallback(
    (e: ComposerKeyboardEventLike) =>
      isImeComposingKeyEvent(e, stateRef.current, now(), guardMs),
    [now, guardMs]
  );

  return {
    stateRef,
    onCompositionStart,
    onCompositionEnd,
    onBlur,
    isComposingKeyDown,
  };
}

export interface UseChatComposerKeyboardOptions {
  canSubmit: boolean;
  onSubmit: () => void;
  /**
   * Optional handler invoked AFTER IME checks and BEFORE Enter-to-send (e.g.
   * slash-command or file-mention popovers). Return `true` to consume the key.
   */
  onBeforeEnter?: (e: React.KeyboardEvent<HTMLTextAreaElement>) => boolean;
  isTouchCoarsePointer?: () => boolean;
  now?: () => number;
  guardMs?: number;
}

export interface ChatComposerKeyboardHandlers {
  onCompositionStart: React.CompositionEventHandler<HTMLTextAreaElement>;
  onCompositionEnd: React.CompositionEventHandler<HTMLTextAreaElement>;
  onBlur: React.FocusEventHandler<HTMLTextAreaElement>;
  onKeyDown: React.KeyboardEventHandler<HTMLTextAreaElement>;
}

export function useChatComposerKeyboard(
  options: UseChatComposerKeyboardOptions
): ChatComposerKeyboardHandlers {
  const {
    canSubmit,
    onSubmit,
    onBeforeEnter,
    isTouchCoarsePointer = isTouchCoarsePointerDevice,
    now,
    guardMs,
  } = options;

  const ime = useImeCompositionGuard({ now, guardMs });

  const onKeyDown: React.KeyboardEventHandler<HTMLTextAreaElement> = (e) => {
    if (ime.isComposingKeyDown(e)) return;
    if (onBeforeEnter?.(e)) return;

    const action = resolveComposerEnterAction(e, {
      canSubmit,
      isTouchCoarsePointer: isTouchCoarsePointer(),
    });
    if (action === "submit") {
      e.preventDefault();
      onSubmit();
    } else if (action === "prevent") {
      e.preventDefault();
    }
  };

  return {
    onCompositionStart: ime.onCompositionStart,
    onCompositionEnd: ime.onCompositionEnd,
    onBlur: ime.onBlur,
    onKeyDown,
  };
}
