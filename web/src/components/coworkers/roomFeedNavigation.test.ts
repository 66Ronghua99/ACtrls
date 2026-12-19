import { describe, expect, it, vi } from "vitest";
import type { WorkroomMessage } from "@hydra/protocol";
import {
  FEED_BOTTOM_STICKY_PX,
  OWNER_JUMP_HIGHLIGHT_MS,
  computeOwnerViewportState,
  computePrependScrollTop,
  computeScrollTopForTarget,
  doMessagesMatchWorkroom,
  getOwnerAddressedMessageIds,
  isMessageAddressedToOwner,
  isNearFeedBottom,
  isOwnerRecipientToken,
  resolveNextOwnerJumpId,
  scrollContainerTo,
  shouldShowFeedJumpBottom,
} from "./roomFeedNavigation.js";

function makeMsg(
  id: number,
  overrides: Partial<WorkroomMessage> = {}
): WorkroomMessage {
  return {
    id,
    room_id: "rm-1",
    sender_type: "coworker",
    sender_id: "lead-bot",
    recipients: ["dev-bot"],
    kind: "message",
    body_md: `Message #${id}`,
    created_at: 1700000000 + id,
    ...overrides,
  };
}

describe("roomFeedNavigation @owner detection", () => {
  it("matches @owner, owner, mixed-case, whitespace, escalation, and completion", () => {
    expect(isOwnerRecipientToken("@owner")).toBe(true);
    expect(isOwnerRecipientToken("owner")).toBe(true);
    expect(isOwnerRecipientToken("@Owner")).toBe(true);
    expect(isOwnerRecipientToken("  OWNER  ")).toBe(true);
    expect(isOwnerRecipientToken("@all")).toBe(false);
    expect(isOwnerRecipientToken("all")).toBe(false);
    expect(isOwnerRecipientToken("staff-eng")).toBe(false);

    expect(isMessageAddressedToOwner(makeMsg(1, { recipients: ["@owner"] }))).toBe(true);
    expect(isMessageAddressedToOwner(makeMsg(2, { recipients: ["owner"] }))).toBe(true);
    expect(isMessageAddressedToOwner(makeMsg(3, { recipients: ["dev-bot", "@Owner"] }))).toBe(
      true
    );
    expect(
      isMessageAddressedToOwner(makeMsg(4, { kind: "escalation", recipients: ["all"] }))
    ).toBe(true);
    expect(
      isMessageAddressedToOwner(makeMsg(5, { kind: "completion", recipients: ["lead-bot"] }))
    ).toBe(true);
  });

  it("excludes Owner outgoing messages, @all broadcasts, coworker chatter, and context_refresh", () => {
    expect(
      isMessageAddressedToOwner(
        makeMsg(10, { sender_type: "owner", sender_id: "owner", recipients: ["@owner"] })
      )
    ).toBe(false);
    expect(
      isMessageAddressedToOwner(
        makeMsg(11, {
          sender_type: "owner",
          sender_id: "owner",
          kind: "escalation",
          recipients: ["all"],
        })
      )
    ).toBe(false);
    expect(isMessageAddressedToOwner(makeMsg(12, { recipients: ["all"] }))).toBe(false);
    expect(isMessageAddressedToOwner(makeMsg(13, { recipients: ["@all"] }))).toBe(false);
    expect(isMessageAddressedToOwner(makeMsg(14, { recipients: ["dev-bot"] }))).toBe(false);
    expect(
      isMessageAddressedToOwner(
        makeMsg(15, { kind: "context_refresh", recipients: ["@owner"] })
      )
    ).toBe(false);

    const list = [
      makeMsg(1, { sender_type: "owner", recipients: ["lead-bot"] }),
      makeMsg(2, { recipients: ["dev-bot"] }),
      makeMsg(3, { recipients: ["@Owner"] }),
      makeMsg(4, { recipients: ["all"] }),
      makeMsg(5, { kind: "escalation", recipients: ["all"] }),
      makeMsg(6, { kind: "context_refresh", recipients: ["@owner"] }),
      makeMsg(7, { kind: "completion", recipients: ["owner"] }),
    ];
    expect(getOwnerAddressedMessageIds(list)).toEqual([3, 5, 7]);
  });
});

describe("roomFeedNavigation prev/next jump resolution", () => {
  it("handles 0 and 1 @owner messages cleanly", () => {
    expect(
      resolveNextOwnerJumpId({
        ownerMessageIds: [],
        direction: "prev",
        activeId: null,
      })
    ).toBeNull();

    expect(
      resolveNextOwnerJumpId({
        ownerMessageIds: [42],
        direction: "prev",
        activeId: null,
      })
    ).toEqual({ targetId: 42, targetIndex: 0 });

    expect(
      resolveNextOwnerJumpId({
        ownerMessageIds: [42],
        direction: "next",
        activeId: 42,
      })
    ).toEqual({ targetId: 42, targetIndex: 0 });
  });

  it("does NOT skip the latest @owner message just above the viewport on first Up click from bottom", () => {
    // User is at bottom (msgs 25..30 visible); @owner messages [5, 18] are both above viewport
    const bottomViewport = {
      aboveIds: [5, 18],
      visibleIds: [],
      belowIds: [],
    };
    const firstUp = resolveNextOwnerJumpId({
      ownerMessageIds: [5, 18],
      direction: "prev",
      activeId: null,
      viewport: bottomViewport,
    });
    expect(firstUp).toEqual({ targetId: 18, targetIndex: 1 });

    // Rapid second Up while smooth scroll is still in flight (activeLocked = true) moves 18 -> 5
    const secondUp = resolveNextOwnerJumpId({
      ownerMessageIds: [5, 18],
      direction: "prev",
      activeId: 18,
      viewport: bottomViewport,
      activeLocked: true,
    });
    expect(secondUp).toEqual({ targetId: 5, targetIndex: 0 });

    // Third Up wraps around 5 -> 18
    const thirdUp = resolveNextOwnerJumpId({
      ownerMessageIds: [5, 18],
      direction: "prev",
      activeId: 5,
      viewport: { aboveIds: [], visibleIds: [5], belowIds: [18] },
    });
    expect(thirdUp).toEqual({ targetId: 18, targetIndex: 1 });
  });

  it("steps cleanly when an @owner message is already visible or when jumping from top/middle", () => {
    // At bottom with #29 visible -> Up goes to #18 directly
    expect(
      resolveNextOwnerJumpId({
        ownerMessageIds: [5, 18, 29],
        direction: "prev",
        activeId: 29,
        viewport: { aboveIds: [5, 18], visibleIds: [29], belowIds: [] },
      })
    ).toEqual({ targetId: 18, targetIndex: 1 });

    // At top with [5, 18] below viewport -> Down lands on #5 (does not skip #5)
    expect(
      resolveNextOwnerJumpId({
        ownerMessageIds: [5, 18],
        direction: "next",
        activeId: null,
        viewport: { aboveIds: [], visibleIds: [], belowIds: [5, 18] },
      })
    ).toEqual({ targetId: 5, targetIndex: 0 });

    // In the middle between #5 (above) and #18 (below)
    const midViewport = { aboveIds: [5], visibleIds: [], belowIds: [18] };
    expect(
      resolveNextOwnerJumpId({
        ownerMessageIds: [5, 18],
        direction: "prev",
        activeId: null,
        viewport: midViewport,
      })
    ).toEqual({ targetId: 5, targetIndex: 0 });
    expect(
      resolveNextOwnerJumpId({
        ownerMessageIds: [5, 18],
        direction: "next",
        activeId: null,
        viewport: midViewport,
      })
    ).toEqual({ targetId: 18, targetIndex: 1 });

    // No viewport geometry fallback: prev -> newest, next -> oldest
    expect(
      resolveNextOwnerJumpId({
        ownerMessageIds: [5, 18, 29],
        direction: "prev",
        activeId: null,
        viewport: null,
      })
    ).toEqual({ targetId: 29, targetIndex: 2 });
    expect(
      resolveNextOwnerJumpId({
        ownerMessageIds: [5, 18, 29],
        direction: "next",
        activeId: null,
        viewport: null,
      })
    ).toEqual({ targetId: 5, targetIndex: 0 });
  });

  it("classifies viewport items, computes scroll anchors, and falls back when scrollTo is absent", () => {
    expect(OWNER_JUMP_HIGHLIGHT_MS).toBe(1500);
    expect(FEED_BOTTOM_STICKY_PX).toBe(100);

    const rects = new Map([
      [1, { top: -200, bottom: -50 }],
      [2, { top: 80, bottom: 220 }],
      [3, { top: 550, bottom: 700 }],
    ]);
    expect(
      computeOwnerViewportState({ top: 100, bottom: 500, height: 400 }, [1, 2, 3], (id) =>
        rects.get(id)
      )
    ).toEqual({
      aboveIds: [1],
      visibleIds: [2],
      belowIds: [3],
    });
    expect(
      computeOwnerViewportState({ top: 0, bottom: 0, height: 0 }, [1, 2], (id) => rects.get(id))
    ).toBeNull();

    // Near bottom vs scrolled up
    expect(isNearFeedBottom({ scrollHeight: 1000, scrollTop: 550, clientHeight: 400 })).toBe(true);
    expect(
      shouldShowFeedJumpBottom({ scrollHeight: 1000, scrollTop: 550, clientHeight: 400 })
    ).toBe(false);
    expect(isNearFeedBottom({ scrollHeight: 1000, scrollTop: 200, clientHeight: 400 })).toBe(false);
    expect(
      shouldShowFeedJumpBottom({ scrollHeight: 1000, scrollTop: 200, clientHeight: 400 })
    ).toBe(true);
    // Short timeline without overflow never shows Jump to Bottom
    expect(
      shouldShowFeedJumpBottom({ scrollHeight: 350, scrollTop: 0, clientHeight: 400 })
    ).toBe(false);

    // Target & prepend scroll calculations
    expect(computeScrollTopForTarget(400, 100, 260, 16)).toBe(544);
    expect(computeScrollTopForTarget(0, 100, 80, 16)).toBe(0);
    expect(computePrependScrollTop(120, 800, 1450)).toBe(770);
    expect(computePrependScrollTop(120, 800, 750)).toBe(120);

    // scrollContainerTo with and without el.scrollTo
    const smoothSpy = vi.fn();
    const withScrollTo = { scrollTop: 0, scrollTo: smoothSpy };
    scrollContainerTo(withScrollTo, 320, "smooth");
    expect(smoothSpy).toHaveBeenCalledWith({ top: 320, behavior: "smooth" });
    scrollContainerTo(withScrollTo, 500, "instant");
    expect(withScrollTo.scrollTop).toBe(500);

    const withoutScrollTo = { scrollTop: 0 };
    scrollContainerTo(withoutScrollTo, 280, "smooth");
    expect(withoutScrollTo.scrollTop).toBe(280);
    scrollContainerTo(withoutScrollTo, -20, "smooth");
    expect(withoutScrollTo.scrollTop).toBe(0);

    // doMessagesMatchWorkroom guards stale room_id frames on room switch
    expect(doMessagesMatchWorkroom([], "rm-B")).toBe(true);
    expect(
      doMessagesMatchWorkroom([makeMsg(1, { room_id: "rm-B" })], "rm-B")
    ).toBe(true);
    expect(
      doMessagesMatchWorkroom([makeMsg(1, { room_id: "" })], "rm-B")
    ).toBe(true);
    expect(
      doMessagesMatchWorkroom([makeMsg(1, { room_id: "rm-A" })], "rm-B")
    ).toBe(false);
    expect(
      doMessagesMatchWorkroom(
        [makeMsg(1, { room_id: "rm-B" }), makeMsg(2, { room_id: "rm-A" })],
        "rm-B"
      )
    ).toBe(false);
  });
});
