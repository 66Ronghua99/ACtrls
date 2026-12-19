import { spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { expect, loginAndUnlock, setMachineMode, test } from "../src/fixtures.js";
import type { QAEnvHandle } from "../src/qa-env.js";
import type { Locator, Page } from "@playwright/test";

function listWorkroomTokenIds(qaEnv: QAEnvHandle): Set<string> {
  const tokensDir = path.join(qaEnv.agentConfigDir, "workrooms", "_tokens");
  if (!fs.existsSync(tokensDir)) return new Set();
  return new Set(
    fs
      .readdirSync(tokensDir)
      .filter((f) => f.endsWith(".tok"))
      .map((f) => f.slice(0, -4)),
  );
}

function postCoworkerMessageViaCLI(
  qaEnv: QAEnvHandle,
  opts: {
    roomId: string;
    coworkerId: string;
    to: string;
    kind?: "message" | "handoff" | "escalation";
    body: string;
  },
): void {
  const sockPath = path.join(qaEnv.agentConfigDir, "coworker.sock");
  const tokenFile = path.join(qaEnv.agentConfigDir, "workrooms", "_tokens", `${opts.roomId}.tok`);
  const args = [
    "coworker",
    "--sock",
    sockPath,
    "--room",
    opts.roomId,
    "--coworker",
    opts.coworkerId,
    "--token-file",
    tokenFile,
    "send",
    "--to",
    opts.to,
    "--kind",
    opts.kind ?? "message",
    "--body-file",
    "-",
  ];
  const res = spawnSync(qaEnv.hydraBin, args, {
    input: opts.body,
    encoding: "utf8",
  });
  if (res.error) {
    throw new Error(`hydra coworker send failed to spawn: ${res.error.message}`);
  }
  if (res.status !== 0) {
    throw new Error(
      `hydra coworker send exited with code ${res.status}:\n${res.stdout}\n${res.stderr}`,
    );
  }
}

function makeTallBody(tag: string, lines: number = 7): string {
  const bullets = Array.from({ length: lines }, (_, i) => `- ${tag} detail line ${i + 1}`).join(
    "\n",
  );
  return `${tag}\n\n${bullets}`;
}

async function recruitCoworker(
  page: Page,
  opts: { id: string; name: string; title: string },
): Promise<void> {
  await page.getByTestId("coworkers-tab-roster").click();
  if (await page.getByTestId(`coworker-card-${opts.id}`).isVisible().catch(() => false)) {
    return;
  }
  await page.getByTestId("btn-recruit-coworker").click();
  const dialog = page.getByRole("dialog", { name: "Recruit Coworker" });
  await expect(dialog).toBeVisible();

  await dialog.getByRole("button", { name: "Custom Form" }).click();
  await dialog.getByLabel("Name", { exact: true }).fill(opts.name);
  await dialog.getByLabel("Slug ID", { exact: true }).fill(opts.id);
  await dialog.getByLabel("Title", { exact: true }).fill(opts.title);
  await dialog.getByRole("combobox", { name: "Runtime CLI" }).selectOption("agy");
  await dialog
    .getByRole("textbox", { name: "SOUL.md content" })
    .fill(`# ${opts.name}\nRespond concisely.`);
  await dialog.getByRole("button", { name: "Save Coworker" }).click();
  await expect(dialog).toBeHidden();

  const closeProfileBtn = page.getByRole("button", { name: "Close coworker drawer" });
  await expect(closeProfileBtn).toBeVisible();
  await closeProfileBtn.click();
  await expect(closeProfileBtn).toBeHidden();
  await expect(page.getByTestId(`coworker-card-${opts.id}`)).toBeVisible();
}

async function sendOwnerFeedMessage(page: Page, text: string): Promise<void> {
  const input = page.getByLabel("Workroom message input");
  await expect(input).toBeVisible();
  await input.fill(text);
  const sendBtn = page.getByRole("button", { name: "Send", exact: true });
  await expect(sendBtn).toBeEnabled();
  await sendBtn.click();
  await expect(input).toHaveValue("");
}

async function getTimelineScrollMetrics(timeline: Locator): Promise<{
  scrollTop: number;
  scrollHeight: number;
  clientHeight: number;
  distanceFromBottom: number;
}> {
  return timeline.evaluate((el) => ({
    scrollTop: el.scrollTop,
    scrollHeight: el.scrollHeight,
    clientHeight: el.clientHeight,
    distanceFromBottom: el.scrollHeight - el.scrollTop - el.clientHeight,
  }));
}

async function expectCardVisibleInTimeline(timeline: Locator, card: Locator): Promise<void> {
  await expect
    .poll(async () => {
      const cBox = await timeline.boundingBox();
      const mBox = await card.boundingBox();
      if (!cBox || !mBox) return false;
      const visibleTop = Math.max(cBox.y, mBox.y);
      const visibleBottom = Math.min(cBox.y + cBox.height, mBox.y + mBox.height);
      const overlap = visibleBottom - visibleTop;
      return overlap >= Math.min(mBox.height * 0.5, 40) && mBox.y >= cBox.y - 4;
    })
    .toBe(true);
}

test.describe("Issue #76: Workroom Feed Auto-Scroll, @owner Highlighting & Quick Prev/Next Jump", () => {
  test("auto-scrolls to bottom on open & perspective switch, keeps sticky bottom, prevents yank when scrolled up, distinguishes @owner messages, and navigates prev/next without skipping", async ({
    page,
    qaEnv,
  }) => {
    test.setTimeout(120_000);

    await loginAndUnlock(page, qaEnv);
    await setMachineMode(page, "control");

    const navBtn = page.getByRole("button", { name: /Coworkers/i }).first();
    await expect(navBtn).toBeVisible();
    await navBtn.click();
    await expect(page.getByTestId("coworkers-view")).toBeVisible();

    await recruitCoworker(page, { id: "lead-fox", name: "Lead Fox", title: "Room Lead" });
    await recruitCoworker(page, { id: "helper-bee", name: "Helper Bee", title: "Engineer" });

    const beforeRoomIds = listWorkroomTokenIds(qaEnv);

    await page.getByTestId("coworkers-tab-workrooms").click();
    await page.getByTestId("btn-new-workroom").click();
    const roomModal = page.getByRole("dialog", { name: "New Workroom" });
    await expect(roomModal).toBeVisible();

    await roomModal.getByLabel("Workroom Title").fill("Feed Nav Audit Room");
    await roomModal
      .getByLabel(/Goal/i)
      .fill("Verify feed auto-scroll, @owner highlights, and prev/next jump nav.");
    await roomModal.getByTestId("workroom-member-option-lead-fox").getByRole("button").first().click();
    await roomModal
      .getByTestId("workroom-member-option-helper-bee")
      .getByRole("button")
      .first()
      .click();

    const leadBtn = roomModal
      .getByTestId("workroom-member-option-lead-fox")
      .getByRole("button", { name: /Lead/i });
    if (await leadBtn.isVisible().catch(() => false)) {
      const txt = ((await leadBtn.textContent()) ?? "").trim();
      if (txt === "Set Lead") {
        await leadBtn.click();
      }
    }

    await roomModal.getByRole("button", { name: "Create Workroom" }).click();
    await expect(roomModal).toBeHidden();

    const rightRail = page.getByTestId("workrooms-right-rail");
    await expect(rightRail.getByTestId("lead-badge-lead-fox")).toBeVisible();

    // Seed the first Owner message so the dispatcher materializes the room's UDS token file.
    await sendOwnerFeedMessage(page, "@lead-fox OWNER_SELF_1: kick off feed audit [cw-idle]");
    await expect(
      page.locator('article[data-testid^="workroom-message-"]').filter({ hasText: "OWNER_SELF_1" }),
    ).toBeVisible();

    let roomId = "";
    await expect
      .poll(() => {
        const after = listWorkroomTokenIds(qaEnv);
        for (const id of after) {
          if (!beforeRoomIds.has(id)) {
            roomId = id;
            return id;
          }
        }
        return "";
      })
      .not.toBe("");

    // Seed a genuinely long timeline with 3 @owner messages, internal coworker chatter,
    // @all broadcasts, and Owner's own messages (resetting autonomous turn counter).

    postCoworkerMessageViaCLI(qaEnv, {
      roomId,
      coworkerId: "lead-fox",
      to: "@owner",
      kind: "message",
      body: makeTallBody("OWNER_TARGET_1_LEAD: Initial checkpoint ready for boss review", 6),
    });

    postCoworkerMessageViaCLI(qaEnv, {
      roomId,
      coworkerId: "lead-fox",
      to: "@helper-bee",
      kind: "message",
      body: makeTallBody("INTERNAL_CHATTER_1 [cw-idle]", 6),
    });

    postCoworkerMessageViaCLI(qaEnv, {
      roomId,
      coworkerId: "helper-bee",
      to: "@all",
      kind: "message",
      body: makeTallBody("BROADCAST_ALL_1 [cw-idle]", 6),
    });

    postCoworkerMessageViaCLI(qaEnv, {
      roomId,
      coworkerId: "helper-bee",
      to: "@owner",
      kind: "message",
      body: makeTallBody("OWNER_TARGET_2_MEMBER: QA findings ready for boss", 6),
    });

    // Owner follow-up keeps autonomous turn counter well below soft-escalate threshold
    // and proves Owner's own messages are never counted as @owner targets.
    await sendOwnerFeedMessage(page, "@lead-fox OWNER_SELF_2: acknowledged, proceed [cw-idle]");

    postCoworkerMessageViaCLI(qaEnv, {
      roomId,
      coworkerId: "lead-fox",
      to: "@owner",
      kind: "escalation",
      body: makeTallBody("OWNER_TARGET_3_ESCALATION: Final release sign-off needed", 6),
    });

    // Tall tail cluster AFTER OWNER_TARGET_3_ESCALATION so the latest @owner card
    // genuinely scrolls ABOVE the viewport when positioned at the bottom.
    postCoworkerMessageViaCLI(qaEnv, {
      roomId,
      coworkerId: "lead-fox",
      to: "@helper-bee",
      kind: "message",
      body: makeTallBody("TAIL_FILLER_1 [cw-idle]", 8),
    });
    postCoworkerMessageViaCLI(qaEnv, {
      roomId,
      coworkerId: "helper-bee",
      to: "@lead-fox",
      kind: "message",
      body: makeTallBody("TAIL_FILLER_2 [cw-idle]", 8),
    });
    await sendOwnerFeedMessage(page, makeTallBody("@helper-bee TAIL_OWNER_SELF_3 [cw-idle]", 6));
    postCoworkerMessageViaCLI(qaEnv, {
      roomId,
      coworkerId: "helper-bee",
      to: "@all",
      kind: "message",
      body: makeTallBody("TAIL_FILLER_4_ALL [cw-idle]", 8),
    });

    await expect(
      page
        .locator('article[data-testid^="workroom-message-"]')
        .filter({ hasText: "TAIL_FILLER_4_ALL" }),
    ).toBeVisible({ timeout: 20_000 });
    await expect(rightRail.getByTestId("rail-member-lead-fox")).toContainText("idle", {
      timeout: 20_000,
    });
    await expect(rightRail.getByTestId("rail-member-helper-bee")).toContainText("idle", {
      timeout: 20_000,
    });

    const timeline = page.getByTestId("room-feed-timeline");
    await expect(timeline).toBeVisible();

    // Verify genuine vertical scroll overflow (> 500px beyond clientHeight).
    const initialMetrics = await getTimelineScrollMetrics(timeline);
    expect(initialMetrics.scrollHeight - initialMetrics.clientHeight).toBeGreaterThan(500);

    // 1. Auto-scroll to bottom on fresh open (reload -> Coworkers -> Feed) AND on Member View -> Feed switch.
    await page.reload({ waitUntil: "domcontentloaded" });
    await expect(
      page.getByRole("button", { name: /^(Unlocked|Signing Key Unlocked)$/i }),
    ).toBeVisible();
    await page.getByRole("button", { name: /Coworkers/i }).first().click();
    await expect(page.getByTestId("coworkers-view")).toBeVisible();
    await page.getByRole("button", { name: /Feed Nav Audit Room/i }).first().click();
    await expect(timeline).toBeVisible();
    await expect(
      page
        .locator('article[data-testid^="workroom-message-"]')
        .filter({ hasText: "TAIL_FILLER_4_ALL" }),
    ).toBeVisible({ timeout: 20_000 });

    await expect
      .poll(async () => (await getTimelineScrollMetrics(timeline)).distanceFromBottom)
      .toBeLessThanOrEqual(2);
    await expect(page.getByTestId("feed-jump-bottom-btn")).toBeHidden();

    // Switch into Member View and back to Feed: must auto-scroll to bottom again.
    await rightRail.getByTestId("rail-member-lead-fox").getByRole("button").first().click();
    await expect(page.getByTestId("coworkers-member-view")).toBeVisible();
    await page.getByTestId("perspective-tab-feed").click();
    await expect(timeline).toBeVisible();

    await expect
      .poll(async () => (await getTimelineScrollMetrics(timeline)).distanceFromBottom)
      .toBeLessThanOrEqual(2);
    await expect(page.getByTestId("feed-jump-bottom-btn")).toBeHidden();

    // 2. Sticky bottom on live incoming message while at bottom.
    postCoworkerMessageViaCLI(qaEnv, {
      roomId,
      coworkerId: "helper-bee",
      to: "@lead-fox",
      kind: "message",
      body: makeTallBody("LIVE_STICKY_BOTTOM_MSG [cw-idle]", 5),
    });
    await expect(
      page
        .locator('article[data-testid^="workroom-message-"]')
        .filter({ hasText: "LIVE_STICKY_BOTTOM_MSG" }),
    ).toBeVisible({ timeout: 15_000 });
    await expect
      .poll(async () => (await getTimelineScrollMetrics(timeline)).distanceFromBottom)
      .toBeLessThanOrEqual(2);

    // 3. Scroll up (> 100px from bottom): Latest button appears, new live message must NOT yank scrollTop,
    //    and clicking Latest returns to bottom.
    await timeline.evaluate((el) => {
      el.scrollTop = 100;
      el.dispatchEvent(new Event("scroll", { bubbles: false }));
    });
    await expect(page.getByTestId("feed-jump-bottom-btn")).toBeVisible();

    const scrollBeforeLiveMsg = await getTimelineScrollMetrics(timeline);
    expect(scrollBeforeLiveMsg.distanceFromBottom).toBeGreaterThan(200);

    postCoworkerMessageViaCLI(qaEnv, {
      roomId,
      coworkerId: "lead-fox",
      to: "@helper-bee",
      kind: "message",
      body: makeTallBody("LIVE_NO_YANK_MSG [cw-idle]", 5),
    });
    await expect(
      page
        .locator('article[data-testid^="workroom-message-"]')
        .filter({ hasText: "LIVE_NO_YANK_MSG" }),
    ).toBeVisible({ timeout: 15_000 });

    const scrollAfterLiveMsg = await getTimelineScrollMetrics(timeline);
    expect(Math.abs(scrollAfterLiveMsg.scrollTop - scrollBeforeLiveMsg.scrollTop)).toBeLessThanOrEqual(
      2,
    );
    expect(scrollAfterLiveMsg.distanceFromBottom).toBeGreaterThan(200);
    await expect(page.getByTestId("feed-jump-bottom-btn")).toBeVisible();

    // Click Latest -> smoothly scrolls back to bottom and hides Latest button.
    await page.getByTestId("feed-jump-bottom-btn").click();
    await expect
      .poll(async () => (await getTimelineScrollMetrics(timeline)).distanceFromBottom)
      .toBeLessThanOrEqual(2);
    await expect(page.getByTestId("feed-jump-bottom-btn")).toBeHidden();

    // Wait for coworkers to settle idle after live filler messages.
    await expect(rightRail.getByTestId("rail-member-lead-fox")).toContainText("idle", {
      timeout: 20_000,
    });
    await expect(rightRail.getByTestId("rail-member-helper-bee")).toContainText("idle", {
      timeout: 20_000,
    });

    // 4. @owner visual distinction: check attributes, recipient pills, and Lead -> You badge.
    const ownerCard1 = page
      .locator('article[data-testid^="workroom-message-"]')
      .filter({ hasText: "OWNER_TARGET_1_LEAD" })
      .first();
    const ownerCard2 = page
      .locator('article[data-testid^="workroom-message-"]')
      .filter({ hasText: "OWNER_TARGET_2_MEMBER" })
      .first();
    const ownerCard3 = page
      .locator('article[data-testid^="workroom-message-"]')
      .filter({ hasText: "OWNER_TARGET_3_ESCALATION" })
      .first();

    const internalCard = page
      .locator('article[data-testid^="workroom-message-"]')
      .filter({ hasText: "INTERNAL_CHATTER_1" })
      .first();
    const broadcastCard = page
      .locator('article[data-testid^="workroom-message-"]')
      .filter({ hasText: "BROADCAST_ALL_1" })
      .first();
    const ownerSelfCard = page
      .locator('article[data-testid^="workroom-message-"]')
      .filter({ hasText: "TAIL_OWNER_SELF_3" })
      .first();

    // Exactly 3 cards marked addressed-to-owner.
    await expect(timeline.locator('article[data-addressed-to-owner="true"]')).toHaveCount(3);

    for (const card of [ownerCard1, ownerCard2, ownerCard3]) {
      await expect(card).toHaveAttribute("data-addressed-to-owner", "true");
      await expect(card.locator('[data-recipient="owner"]')).toBeVisible();
    }

    // Lead -> You badge shown on Lead messages (#1 and #3), absent on non-Lead (#2).
    const id1 = await ownerCard1.getAttribute("data-workroom-msg-id");
    const id2 = await ownerCard2.getAttribute("data-workroom-msg-id");
    const id3 = await ownerCard3.getAttribute("data-workroom-msg-id");
    expect(id1).toBeTruthy();
    expect(id2).toBeTruthy();
    expect(id3).toBeTruthy();

    await expect(ownerCard1.getByTestId(`lead-to-owner-badge-${id1}`)).toContainText("Lead → You");
    await expect(ownerCard2.getByTestId(`lead-to-owner-badge-${id2}`)).toHaveCount(0);
    await expect(ownerCard3.getByTestId(`lead-to-owner-badge-${id3}`)).toContainText("Lead → You");

    // Non-@owner messages must NOT have data-addressed-to-owner.
    for (const nonOwnerCard of [internalCard, broadcastCard, ownerSelfCard]) {
      await expect(nonOwnerCard).not.toHaveAttribute("data-addressed-to-owner", "true");
    }

    // 5. Prev/Next (@owner jump nav): confirm latest @owner (#3) is scrolled ABOVE viewport at bottom,
    //    first click on prev jumps to #3 (does NOT skip it), then cycles #2 -> #1 -> #3 and next #1 -> #2.
    const jumpNav = page.getByTestId("owner-jump-nav");
    const jumpCounter = page.getByTestId("owner-jump-counter");
    const prevBtn = page.getByTestId("owner-jump-prev");
    const nextBtn = page.getByTestId("owner-jump-next");

    await expect(jumpNav).toBeVisible();
    await expect(jumpCounter).toHaveText("– / 3");

    // Verify OWNER_TARGET_3_ESCALATION is strictly above the visible viewport while at bottom.
    const isCard3AboveViewport = await page.evaluate(
      ({ msgId }) => {
        const container = document.querySelector('[data-testid="room-feed-timeline"]');
        const card = document.querySelector(`[data-workroom-msg-id="${msgId}"]`);
        if (!container || !card) return false;
        return card.getBoundingClientRect().bottom <= container.getBoundingClientRect().top + 1;
      },
      { msgId: id3 },
    );
    expect(isCard3AboveViewport).toBe(true);

    // First click on ↑ from bottom MUST land on #3 (3 / 3), NOT skip to #2!
    await prevBtn.click();
    await expect(jumpCounter).toHaveText("3 / 3");
    await expectCardVisibleInTimeline(timeline, ownerCard3);

    // Second click on ↑ -> #2 (2 / 3)
    await prevBtn.click();
    await expect(jumpCounter).toHaveText("2 / 3");
    await expectCardVisibleInTimeline(timeline, ownerCard2);

    // Third click on ↑ -> #1 (1 / 3)
    await prevBtn.click();
    await expect(jumpCounter).toHaveText("1 / 3");
    await expectCardVisibleInTimeline(timeline, ownerCard1);

    // Fourth click on ↑ -> wrap around to #3 (3 / 3)
    await prevBtn.click();
    await expect(jumpCounter).toHaveText("3 / 3");
    await expectCardVisibleInTimeline(timeline, ownerCard3);

    // Click ↓ -> wrap forward to #1 (1 / 3)
    await nextBtn.click();
    await expect(jumpCounter).toHaveText("1 / 3");
    await expectCardVisibleInTimeline(timeline, ownerCard1);

    // Click ↓ -> advance to #2 (2 / 3)
    await nextBtn.click();
    await expect(jumpCounter).toHaveText("2 / 3");
    await expectCardVisibleInTimeline(timeline, ownerCard2);
  });
});
