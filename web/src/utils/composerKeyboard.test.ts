import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import {
  IME_POST_COMPOSITION_GUARD_MS,
  TOUCH_COARSE_POINTER_QUERY,
  createImeCompositionState,
  handleImeSafeFormInputKeyDown,
  hasModifierKey,
  isImeComposingKeyEvent,
  isTouchCoarsePointerDevice,
  markImeCompositionEnd,
  markImeCompositionStart,
  resetImeCompositionState,
  resolveComposerEnterAction,
  useChatComposerKeyboard,
  type ChatComposerKeyboardHandlers,
  type ComposerKeyboardEventLike,
} from "./composerKeyboard.js";

function makeKeyEvent(
  overrides: Partial<Omit<ComposerKeyboardEventLike, "preventDefault">> = {}
): ComposerKeyboardEventLike & { preventDefault: ReturnType<typeof vi.fn> } {
  const preventDefault = vi.fn();
  return {
    key: "Enter",
    shiftKey: false,
    ctrlKey: false,
    metaKey: false,
    altKey: false,
    repeat: false,
    nativeEvent: {
      isComposing: false,
      keyCode: 13,
    },
    ...overrides,
    preventDefault,
  };
}

describe("composerKeyboard pure helpers", () => {
  it("resolves desktop Enter, Shift+Enter, Cmd/Ctrl+Enter, Alt+Enter, repeat, and disabled states", () => {
    // Plain Enter on desktop sends when canSubmit is true, prevents blank newline when false
    expect(
      resolveComposerEnterAction(makeKeyEvent({ key: "Enter" }), {
        canSubmit: true,
        isTouchCoarsePointer: false,
      })
    ).toBe("submit");
    expect(
      resolveComposerEnterAction(makeKeyEvent({ key: "Enter" }), {
        canSubmit: false,
        isTouchCoarsePointer: false,
      })
    ).toBe("prevent");

    // Shift+Enter always inserts a newline (never submits)
    expect(
      resolveComposerEnterAction(makeKeyEvent({ key: "Enter", shiftKey: true }), {
        canSubmit: true,
        isTouchCoarsePointer: false,
      })
    ).toBe("newline");
    expect(
      resolveComposerEnterAction(
        makeKeyEvent({ key: "Enter", metaKey: true, shiftKey: true }),
        { canSubmit: true, isTouchCoarsePointer: false }
      )
    ).toBe("newline");
    expect(
      resolveComposerEnterAction(
        makeKeyEvent({ key: "Enter", ctrlKey: true, shiftKey: true }),
        { canSubmit: true, isTouchCoarsePointer: false }
      )
    ).toBe("newline");

    // Cmd+Enter and Ctrl+Enter remain accepted send shortcuts
    expect(
      resolveComposerEnterAction(makeKeyEvent({ key: "Enter", metaKey: true }), {
        canSubmit: true,
        isTouchCoarsePointer: false,
      })
    ).toBe("submit");
    expect(
      resolveComposerEnterAction(makeKeyEvent({ key: "Enter", ctrlKey: true }), {
        canSubmit: true,
        isTouchCoarsePointer: false,
      })
    ).toBe("submit");
    expect(
      resolveComposerEnterAction(makeKeyEvent({ key: "Enter", metaKey: true }), {
        canSubmit: false,
        isTouchCoarsePointer: false,
      })
    ).toBe("prevent");

    // Alt/Option+Enter does not submit
    expect(
      resolveComposerEnterAction(makeKeyEvent({ key: "Enter", altKey: true }), {
        canSubmit: true,
        isTouchCoarsePointer: false,
      })
    ).toBe("ignore");

    // Repeated Enter keydown is prevented to avoid duplicate sends
    expect(
      resolveComposerEnterAction(makeKeyEvent({ key: "Enter", repeat: true }), {
        canSubmit: true,
        isTouchCoarsePointer: false,
      })
    ).toBe("prevent");
    expect(
      resolveComposerEnterAction(
        makeKeyEvent({ key: "Enter", metaKey: true, repeat: true }),
        { canSubmit: true, isTouchCoarsePointer: false }
      )
    ).toBe("prevent");

    // Non-Enter keys are ignored
    expect(
      resolveComposerEnterAction(makeKeyEvent({ key: "a" }), {
        canSubmit: true,
        isTouchCoarsePointer: false,
      })
    ).toBe("ignore");
  });

  it("handles touch coarse-pointer devices: plain Enter inserts newline while Cmd/Ctrl+Enter sends", () => {
    expect(
      resolveComposerEnterAction(makeKeyEvent({ key: "Enter" }), {
        canSubmit: true,
        isTouchCoarsePointer: true,
      })
    ).toBe("newline");
    expect(
      resolveComposerEnterAction(makeKeyEvent({ key: "Enter", metaKey: true }), {
        canSubmit: true,
        isTouchCoarsePointer: true,
      })
    ).toBe("submit");
    expect(
      resolveComposerEnterAction(makeKeyEvent({ key: "Enter", ctrlKey: true }), {
        canSubmit: true,
        isTouchCoarsePointer: true,
      })
    ).toBe("submit");

    const queries: string[] = [];
    expect(
      isTouchCoarsePointerDevice((q) => {
        queries.push(q);
        return { matches: true };
      })
    ).toBe(true);
    expect(queries).toEqual([TOUCH_COARSE_POINTER_QUERY]);
    expect(isTouchCoarsePointerDevice(() => ({ matches: false }))).toBe(false);
    expect(
      isTouchCoarsePointerDevice(() => {
        throw new Error("unsupported");
      })
    ).toBe(false);
    // Node/SSR default (no window.matchMedia) -> desktop (false)
    expect(isTouchCoarsePointerDevice()).toBe(false);
  });

  it("detects modifier keys accurately", () => {
    expect(hasModifierKey({})).toBe(false);
    expect(hasModifierKey({ shiftKey: true })).toBe(true);
    expect(hasModifierKey({ ctrlKey: true })).toBe(true);
    expect(hasModifierKey({ metaKey: true })).toBe(true);
    expect(hasModifierKey({ altKey: true })).toBe(true);
  });

  it("enforces all 5 CJK IME guard layers", () => {
    const state = createImeCompositionState();

    // Layer 1: nativeEvent.isComposing / e.isComposing
    expect(
      isImeComposingKeyEvent(
        makeKeyEvent({ nativeEvent: { isComposing: true, keyCode: 13 } }),
        state,
        1000
      )
    ).toBe(true);
    expect(
      isImeComposingKeyEvent(
        makeKeyEvent({ isComposing: true, nativeEvent: undefined }),
        state,
        1000
      )
    ).toBe(true);

    // Layer 2: tracked compositionstart -> compositionend state
    markImeCompositionStart(state);
    expect(isImeComposingKeyEvent(makeKeyEvent(), state, 1000)).toBe(true);
    resetImeCompositionState(state);
    expect(isImeComposingKeyEvent(makeKeyEvent(), state, 1000)).toBe(false);

    // Layer 3: key === "Process"
    expect(
      isImeComposingKeyEvent(makeKeyEvent({ key: "Process" }), state, 1000)
    ).toBe(true);

    // Layer 4: legacy keyCode === 229
    expect(
      isImeComposingKeyEvent(
        makeKeyEvent({ nativeEvent: { isComposing: false, keyCode: 229 } }),
        state,
        1000
      )
    ).toBe(true);
    expect(
      isImeComposingKeyEvent(
        makeKeyEvent({ keyCode: 229, nativeEvent: undefined }),
        state,
        1000
      )
    ).toBe(true);
  });

  it("enforces Safari 50ms post-compositionend window and clears immediately after first lagged Enter, non-Enter key, or blur", () => {
    expect(IME_POST_COMPOSITION_GUARD_MS).toBe(50);

    // Case 1: Safari lagged Enter at +10ms is blocked, then immediate second Enter at +20ms sends
    const state1 = createImeCompositionState();
    markImeCompositionStart(state1);
    markImeCompositionEnd(state1, 1000);
    expect(isImeComposingKeyEvent(makeKeyEvent({ key: "Enter" }), state1, 1010)).toBe(
      true
    );
    expect(state1.lastCompositionEndAt).toBeNull();
    // Second Enter still within original 50ms window must NOT be swallowed
    expect(isImeComposingKeyEvent(makeKeyEvent({ key: "Enter" }), state1, 1020)).toBe(
      false
    );

    // Case 2: Exact boundary +50ms is still guarded; +51ms is allowed
    const stateBoundary = createImeCompositionState();
    markImeCompositionEnd(stateBoundary, 1000);
    expect(isImeComposingKeyEvent(makeKeyEvent({ key: "Enter" }), stateBoundary, 1050)).toBe(
      true
    );
    markImeCompositionEnd(stateBoundary, 2000);
    expect(isImeComposingKeyEvent(makeKeyEvent({ key: "Enter" }), stateBoundary, 2051)).toBe(
      false
    );

    // Case 3: Safari lagged Enter carrying keyCode 229 also consumes lastCompositionEndAt
    const state229 = createImeCompositionState();
    markImeCompositionStart(state229);
    markImeCompositionEnd(state229, 1000);
    expect(
      isImeComposingKeyEvent(
        makeKeyEvent({ key: "Enter", nativeEvent: { isComposing: false, keyCode: 229 } }),
        state229,
        1005
      )
    ).toBe(true);
    expect(state229.lastCompositionEndAt).toBeNull();
    expect(isImeComposingKeyEvent(makeKeyEvent({ key: "Enter" }), state229, 1020)).toBe(
      false
    );

    // Case 4: Non-Enter keydown (e.g. Space or letter) clears guard immediately so fast Enter sends
    const stateNonEnter = createImeCompositionState();
    markImeCompositionEnd(stateNonEnter, 1000);
    expect(isImeComposingKeyEvent(makeKeyEvent({ key: " " }), stateNonEnter, 1005)).toBe(
      false
    );
    expect(stateNonEnter.lastCompositionEndAt).toBeNull();
    expect(isImeComposingKeyEvent(makeKeyEvent({ key: "Enter" }), stateNonEnter, 1025)).toBe(
      false
    );

    // Case 5: Blur resets both isComposing and lastCompositionEndAt
    const stateBlur = createImeCompositionState();
    markImeCompositionStart(stateBlur);
    resetImeCompositionState(stateBlur);
    expect(stateBlur.isComposing).toBe(false);
    expect(stateBlur.lastCompositionEndAt).toBeNull();
    expect(isImeComposingKeyEvent(makeKeyEvent({ key: "Enter" }), stateBlur, 1005)).toBe(
      false
    );

    markImeCompositionEnd(stateBlur, 1000);
    resetImeCompositionState(stateBlur);
    expect(isImeComposingKeyEvent(makeKeyEvent({ key: "Enter" }), stateBlur, 1005)).toBe(
      false
    );
  });

  it("guards single-line form inputs (Workroom wake form) against IME and repeat Enter", () => {
    const state = createImeCompositionState();

    // Active composition blocks Enter and calls preventDefault
    markImeCompositionStart(state);
    const activeEv = makeKeyEvent({ key: "Enter" });
    expect(handleImeSafeFormInputKeyDown(activeEv, state, 1000)).toBe(true);
    expect(activeEv.preventDefault).toHaveBeenCalledTimes(1);

    // Safari lagged Enter after compositionend blocks once, then allows second Enter
    markImeCompositionEnd(state, 1000);
    const laggedEv = makeKeyEvent({ key: "Enter" });
    expect(handleImeSafeFormInputKeyDown(laggedEv, state, 1010)).toBe(true);
    expect(laggedEv.preventDefault).toHaveBeenCalledTimes(1);

    const realEnter = makeKeyEvent({ key: "Enter" });
    expect(handleImeSafeFormInputKeyDown(realEnter, state, 1025)).toBe(false);
    expect(realEnter.preventDefault).not.toHaveBeenCalled();

    // keyCode 229 and repeat Enter are blocked
    const ev229 = makeKeyEvent({
      key: "Enter",
      nativeEvent: { isComposing: false, keyCode: 229 },
    });
    expect(handleImeSafeFormInputKeyDown(ev229, state, 1050)).toBe(true);
    expect(ev229.preventDefault).toHaveBeenCalledTimes(1);

    const repeatEv = makeKeyEvent({ key: "Enter", repeat: true });
    expect(handleImeSafeFormInputKeyDown(repeatEv, state, 1100)).toBe(true);
    expect(repeatEv.preventDefault).toHaveBeenCalledTimes(1);
  });
});

describe("useChatComposerKeyboard hook integration", () => {
  it("coordinates IME guard, popover precedence, Shift+Enter, Enter submit, and blur reset", () => {
    let nowMs = 1000;
    const onSubmit = vi.fn();
    let popoverConsumes = false;
    const onBeforeEnter = vi.fn(() => popoverConsumes);
    let captured: ChatComposerKeyboardHandlers | null = null;

    function Harness() {
      captured = useChatComposerKeyboard({
        canSubmit: true,
        onBeforeEnter,
        onSubmit,
        isTouchCoarsePointer: () => false,
        now: () => nowMs,
      });
      return React.createElement("textarea");
    }

    renderToStaticMarkup(React.createElement(Harness));
    expect(captured).not.toBeNull();
    const handlers = captured!;

    // 1. IME compositionstart -> Enter does NOT hit popover or submit or preventDefault
    handlers.onCompositionStart({} as React.CompositionEvent<HTMLTextAreaElement>);
    const imeEv = makeKeyEvent({ key: "Enter" });
    handlers.onKeyDown(imeEv as unknown as React.KeyboardEvent<HTMLTextAreaElement>);
    expect(onBeforeEnter).not.toHaveBeenCalled();
    expect(onSubmit).not.toHaveBeenCalled();
    expect(imeEv.preventDefault).not.toHaveBeenCalled();

    // 2. Safari compositionend -> lagged Enter at +15ms ignored, second Enter at +25ms submits
    handlers.onCompositionEnd({} as React.CompositionEvent<HTMLTextAreaElement>);
    nowMs = 1015;
    const laggedEv = makeKeyEvent({ key: "Enter" });
    handlers.onKeyDown(laggedEv as unknown as React.KeyboardEvent<HTMLTextAreaElement>);
    expect(onSubmit).not.toHaveBeenCalled();
    expect(laggedEv.preventDefault).not.toHaveBeenCalled();

    nowMs = 1025;
    const sendEv = makeKeyEvent({ key: "Enter" });
    handlers.onKeyDown(sendEv as unknown as React.KeyboardEvent<HTMLTextAreaElement>);
    expect(sendEv.preventDefault).toHaveBeenCalledTimes(1);
    expect(onSubmit).toHaveBeenCalledTimes(1);

    // 3. Popover open consumes plain Enter before submit
    popoverConsumes = true;
    const popoverEv = makeKeyEvent({ key: "Enter" });
    handlers.onKeyDown(popoverEv as unknown as React.KeyboardEvent<HTMLTextAreaElement>);
    expect(onSubmit).toHaveBeenCalledTimes(1);

    // 4. Shift+Enter bypasses popover (when popover passes through) and inserts newline
    popoverConsumes = false;
    const shiftEv = makeKeyEvent({ key: "Enter", shiftKey: true });
    handlers.onKeyDown(shiftEv as unknown as React.KeyboardEvent<HTMLTextAreaElement>);
    expect(shiftEv.preventDefault).not.toHaveBeenCalled();
    expect(onSubmit).toHaveBeenCalledTimes(1);

    // 5. Blur mid-composition resets IME state so next Enter sends
    handlers.onCompositionStart({} as React.CompositionEvent<HTMLTextAreaElement>);
    handlers.onBlur({} as React.FocusEvent<HTMLTextAreaElement>);
    const postBlurEv = makeKeyEvent({ key: "Enter" });
    handlers.onKeyDown(postBlurEv as unknown as React.KeyboardEvent<HTMLTextAreaElement>);
    expect(postBlurEv.preventDefault).toHaveBeenCalledTimes(1);
    expect(onSubmit).toHaveBeenCalledTimes(2);
  });
});
