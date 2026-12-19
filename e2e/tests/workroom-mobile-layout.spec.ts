import { expect, loginAndUnlock, setMachineMode, test } from "../src/fixtures.js";
import type { Locator, Page } from "@playwright/test";

const MOBILE_VIEWPORT = { width: 390, height: 844 };

async function mustBoundingBox(locator: Locator, label: string) {
  await expect(locator, `${label} should be visible`).toBeVisible();
  const box = await locator.boundingBox();
  expect(box, `${label} should have a boundingBox`).not.toBeNull();
  return box!;
}

async function expectNoHorizontalOverflow(page: Page, context: string): Promise<void> {
  const metrics = await page.evaluate(() => ({
    scrollWidth: document.documentElement.scrollWidth,
    innerWidth: window.innerWidth,
  }));
  expect(
    metrics.scrollWidth,
    `Horizontal overflow detected during ${context}: scrollWidth=${metrics.scrollWidth} > innerWidth=${metrics.innerWidth}`,
  ).toBeLessThanOrEqual(metrics.innerWidth);
}

async function expectSingleRowBar(
  locator: Locator,
  label: string,
  maxHeight = 48,
) {
  const box = await mustBoundingBox(locator, label);
  expect(box.height, `${label} must stay single-row (<= ${maxHeight}px)`).toBeLessThanOrEqual(
    maxHeight,
  );
  expect(
    box.x + box.width,
    `${label} right edge must stay within ${MOBILE_VIEWPORT.width}px`,
  ).toBeLessThanOrEqual(MOBILE_VIEWPORT.width + 0.5);

  const overflow = await locator.evaluate((el) => ({
    scrollWidth: el.scrollWidth,
    clientWidth: el.clientWidth,
  }));
  expect(
    overflow.scrollWidth,
    `${label} must not horizontally overflow internally (scrollWidth=${overflow.scrollWidth}, clientWidth=${overflow.clientWidth})`,
  ).toBeLessThanOrEqual(overflow.clientWidth + 1);

  return box;
}

async function verifyToolsMenuAnchoringAndActions(
  page: Page,
  context: string,
  opts: { verifyWatchToggle?: boolean } = {},
): Promise<void> {
  const toolsBtn = page.getByTestId("session-tools-menu-btn");
  const toolsBtnBox = await mustBoundingBox(toolsBtn, `${context}: session-tools-menu-btn`);
  await toolsBtn.click();

  const toolsMenu = page.getByTestId("session-tools-menu");
  const toolsMenuBox = await mustBoundingBox(toolsMenu, `${context}: session-tools-menu`);
  const verticalGap = toolsMenuBox.y - (toolsBtnBox.y + toolsBtnBox.height);

  expect(
    verticalGap,
    `${context}: tools menu must appear below its trigger button`,
  ).toBeGreaterThanOrEqual(0);
  expect(
    verticalGap,
    `${context}: tools menu gap (${verticalGap}px) must stay tightly anchored (<= 16px)`,
  ).toBeLessThanOrEqual(16);
  expect(toolsMenuBox.x).toBeGreaterThanOrEqual(0);
  expect(toolsMenuBox.x + toolsMenuBox.width).toBeLessThanOrEqual(MOBILE_VIEWPORT.width);
  expect(toolsMenuBox.y + toolsMenuBox.height).toBeLessThanOrEqual(MOBILE_VIEWPORT.height);

  // Clicking Watch alerts must take effect and close the menu.
  const watchItem = toolsMenu.getByRole("menuitem", { name: /Watch alerts/i });
  await expect(watchItem).toBeVisible();
  const initialWatchText = ((await watchItem.textContent()) ?? "").trim();
  await watchItem.click();
  await expect(toolsMenu).toBeHidden();

  // Reopen, optionally verify persisted toggle state, and close via Escape.
  await toolsBtn.click();
  await expect(toolsMenu).toBeVisible();
  if (opts.verifyWatchToggle) {
    await expect(toolsMenu.getByRole("menuitem", { name: /Watch alerts/i })).not.toHaveText(
      initialWatchText,
    );
  }
  await page.keyboard.press("Escape");
  await expect(toolsMenu).toBeHidden();
}

async function recruitMobileCoworker(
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
    .getByRole("combobox", { name: "CLI Permission" })
    .selectOption("workspace-write");
  await dialog
    .getByRole("textbox", { name: "SOUL.md content" })
    .fill(`# ${opts.name}\nRespond concisely to mobile layout checks.`);

  await dialog.getByRole("button", { name: "Save Coworker" }).click();
  await expect(dialog).toBeHidden();

  const closeProfileBtn = page.getByRole("button", { name: "Close coworker drawer" });
  await expect(closeProfileBtn).toBeVisible();
  await closeProfileBtn.click();
  await expect(closeProfileBtn).toBeHidden();
  await expect(page.getByTestId(`coworker-card-${opts.id}`)).toBeVisible();
}

function makeMultiLinePrompt(tag: string, lines = 8): string {
  const body = Array.from({ length: lines }, (_, i) => `- ${tag} line ${i + 1}`).join("\n");
  return `${tag}\n${body}`;
}

test.describe("Mobile 390×844 Coworkers & Embedded Member Live View Layout", () => {
  test.use({ viewport: MOBILE_VIEWPORT });

  test("verifies EN/zh-CN single-row headers (<=48px), zero overlap/gap with flex bottom nav, immersive member view <=96px chrome, overflowing embedded auto-scroll, single Abort button, embedded & standalone anchored tools menu, and 4-tab navigation with badges", async ({
    page,
    qaEnv,
  }) => {
    test.setTimeout(150_000);

    await loginAndUnlock(page, qaEnv);
    await setMachineMode(page, "control");

    const bottomNav = page.getByTestId("mobile-bottom-nav");
    const globalHeader = page.getByTestId("mobile-global-header");
    await expect(globalHeader).toBeVisible();
    await expect(bottomNav).toBeVisible();

    // Navigate to Coworkers via mobile bottom nav (resilient to badges & locale).
    await page.getByTestId("mobile-nav-coworkers").click();
    await expect(page.getByTestId("coworkers-view")).toBeVisible();

    // Recruit a coworker and create a workroom on mobile viewport.
    await recruitMobileCoworker(page, {
      id: "mob-dev",
      name: "Mobile Dev",
      title: "Frontend Engineer",
    });

    await page.getByTestId("coworkers-tab-workrooms").click();
    await page.getByTestId("btn-new-workroom").click();
    const roomModal = page.getByRole("dialog", { name: "New Workroom" });
    await expect(roomModal).toBeVisible();

    await roomModal.getByLabel("Workroom Title").fill("Mobile Layout Verification");
    await roomModal
      .getByLabel(/Goal/i)
      .fill("Verify 390x844 layout ergonomics, immersive member chat, and menu anchoring.");
    await roomModal
      .getByTestId("workroom-member-option-mob-dev")
      .getByRole("button")
      .first()
      .click();
    await roomModal.getByRole("button", { name: "Create Workroom" }).click();
    await expect(roomModal).toBeHidden();

    // =========================================================================
    // 1. Feed top bars stay single-row (<= 48px) with zero internal or document
    //    horizontal overflow in BOTH English and Simplified Chinese (zh-CN).
    // =========================================================================
    const coworkersTopBar = page.getByTestId("coworkers-top-bar");
    const stageHeader = page.getByTestId("workroom-stage-header");

    await expectSingleRowBar(globalHeader, "mobile-global-header (EN)", 48);
    await expectSingleRowBar(coworkersTopBar, "coworkers-top-bar (EN)", 48);
    await expectSingleRowBar(stageHeader, "workroom-stage-header (EN)", 48);
    await expectNoHorizontalOverflow(page, "Room Feed view (EN)");

    // Switch to zh-CN and re-verify single-row top bars & zero overflow.
    const localeToggle = page.getByTestId("mobile-header-locale-toggle");
    await localeToggle.click();
    await expect(coworkersTopBar).toContainText("协作室");
    await expectSingleRowBar(globalHeader, "mobile-global-header (zh-CN)", 48);
    await expectSingleRowBar(coworkersTopBar, "coworkers-top-bar (zh-CN)", 48);
    await expectSingleRowBar(stageHeader, "workroom-stage-header (zh-CN)", 48);
    await expectNoHorizontalOverflow(page, "Room Feed view (zh-CN)");

    // Switch back to EN for the remaining assertions.
    await localeToggle.click();
    await expect(coworkersTopBar).toContainText("Workrooms");

    // =========================================================================
    // 2. Feed Composer sits cleanly above mobile-bottom-nav with zero overlap
    //    and zero double-padding gap.
    // =========================================================================
    const bottomNavBox = await mustBoundingBox(bottomNav, "mobile-bottom-nav");
    const feedMainBox = await mustBoundingBox(page.locator("main").first(), "mobile main (Feed)");
    const feedInput = page.getByLabel("Workroom message input");
    const feedSendBtn = page.getByRole("button", { name: "Send", exact: true });
    const feedInputBox = await mustBoundingBox(feedInput, "Feed composer input");
    const feedSendBox = await mustBoundingBox(feedSendBtn, "Feed send button");

    expect(bottomNavBox.y + bottomNavBox.height).toBeLessThanOrEqual(MOBILE_VIEWPORT.height + 1);
    expect(
      Math.abs(bottomNavBox.y - (feedMainBox.y + feedMainBox.height)),
      "Feed main container must meet mobile-bottom-nav flush with zero overlap or double gap",
    ).toBeLessThanOrEqual(1);
    expect(
      feedInputBox.y + feedInputBox.height,
      "Feed input must not be occluded by mobile-bottom-nav",
    ).toBeLessThanOrEqual(bottomNavBox.y + 1);
    expect(
      feedSendBox.y + feedSendBox.height,
      "Feed send button must not be occluded by mobile-bottom-nav",
    ).toBeLessThanOrEqual(bottomNavBox.y + 1);

    // Kick off @mob-dev session so Member Live View mounts embedded SessionChatView.
    await feedInput.fill("@mob-dev seed mobile session [cw-send:@owner:MOBILE_SEED_ACK]");
    await expect(feedSendBtn).toBeEnabled();
    await feedSendBtn.click();

    await expect(
      page
        .locator('article[data-testid^="workroom-message-"]')
        .filter({ hasText: "MOBILE_SEED_ACK" })
        .first(),
    ).toBeVisible({ timeout: 25_000 });

    // =========================================================================
    // 3. Member Live View enters mobile immersive mode:
    //    - mobile-global-header, mobile-bottom-nav, coworkers-top-bar, workroom-stage-header hidden
    //    - member-view-control-bar + embedded SessionChatHeader combined height <= 96px
    // =========================================================================
    await page.getByTestId("perspective-tab-member").click();
    const memberView = page.getByTestId("coworkers-member-view");
    await expect(memberView).toBeVisible();

    await expect(globalHeader).toBeHidden();
    await expect(bottomNav).toBeHidden();
    await expect(coworkersTopBar).toBeHidden();
    await expect(stageHeader).toBeHidden();

    const memberControlBar = page.getByTestId("member-view-control-bar");
    const embeddedChatHeader = memberView.locator("header").first();
    const memberBarBox = await expectSingleRowBar(memberControlBar, "member-view-control-bar", 48);
    const embeddedHeaderBox = await mustBoundingBox(embeddedChatHeader, "embedded SessionChatHeader");

    expect(
      memberBarBox.height + embeddedHeaderBox.height,
      "Combined Member View top chrome must be <= 96px",
    ).toBeLessThanOrEqual(96);
    await expectNoHorizontalOverflow(page, "Member Live View");

    // Mobile right-rail drawer remains reachable from member-view-right-rail-btn.
    const memberRightRailBtn = page.getByTestId("member-view-right-rail-btn");
    await expect(memberRightRailBtn).toBeVisible();
    await memberRightRailBtn.click();
    const closeInfoDrawerBtn = page.getByRole("button", { name: "Close room info drawer" });
    await expect(closeInfoDrawerBtn).toBeVisible();
    await closeInfoDrawerBtn.click();
    await expect(closeInfoDrawerBtn).toBeHidden();

    // =========================================================================
    // 4. Embedded SessionChatView composer stays unclipped inside 844px viewport,
    //    and AFTER overflowing the message list (> clientHeight + 200px), sending
    //    a new message auto-scrolls the latest message visibly above the composer.
    // =========================================================================
    const memberComposer = memberView.locator("textarea").last();
    const memberSendBtn = memberView.locator('button[aria-label*="Send"]').last();
    const memberComposerBox = await mustBoundingBox(memberComposer, "Embedded SessionChatView composer");
    const memberSendBox = await mustBoundingBox(memberSendBtn, "Embedded SessionChatView send button");

    expect(memberComposerBox.y).toBeGreaterThanOrEqual(
      embeddedHeaderBox.y + embeddedHeaderBox.height,
    );
    expect(
      memberComposerBox.y + memberComposerBox.height,
      "Embedded composer must not overflow below 844px viewport",
    ).toBeLessThanOrEqual(MOBILE_VIEWPORT.height);
    expect(
      memberSendBox.y + memberSendBox.height,
      "Embedded send button must not overflow below 844px viewport",
    ).toBeLessThanOrEqual(MOBILE_VIEWPORT.height);

    // Fill the embedded message list with multi-line messages until it genuinely overflows.
    for (let i = 1; i <= 5; i += 1) {
      await memberComposer.fill(
        `${makeMultiLinePrompt(`OVERFLOW_FILL_${i}`, 8)} [cw-idle]`,
      );
      await expect(memberSendBtn).toBeEnabled();
      await memberSendBtn.click();
      await expect(memberView.getByText(`OVERFLOW_FILL_${i}`).last()).toBeVisible({
        timeout: 20_000,
      });
      await expect(page.getByTestId("member-view-abort-btn")).toBeHidden({ timeout: 20_000 });
    }

    const scrollContainer = memberView.locator("div.overflow-y-auto").first();
    const preOverflowMetrics = await scrollContainer.evaluate((el) => ({
      scrollHeight: el.scrollHeight,
      clientHeight: el.clientHeight,
      scrollTop: el.scrollTop,
    }));
    expect(
      preOverflowMetrics.scrollHeight,
      "Embedded message container must genuinely overflow before final send check",
    ).toBeGreaterThan(preOverflowMetrics.clientHeight + 200);

    // Send final probe message on the overflowing chat and verify it auto-scrolls into view.
    await memberComposer.fill(
      `${makeMultiLinePrompt("FINAL_OVERFLOW_PROBE_MSG", 6)} [cw-send:@owner:FINAL_OVERFLOW_REPLY_OK]`,
    );
    await expect(memberSendBtn).toBeEnabled();
    await memberSendBtn.click();

    await expect(page.getByTestId("member-view-abort-btn")).toBeHidden({ timeout: 20_000 });

    const finalProbeMsg = memberView.getByText("FINAL_OVERFLOW_PROBE_MSG").last();
    await expect(finalProbeMsg).toBeVisible({ timeout: 20_000 });
    await expect
      .poll(
        async () => {
          const metrics = await scrollContainer.evaluate((el) => ({
            scrollHeight: el.scrollHeight,
            scrollTop: el.scrollTop,
            clientHeight: el.clientHeight,
            distanceFromBottom: el.scrollHeight - el.scrollTop - el.clientHeight,
          }));
          const box = await finalProbeMsg.boundingBox();
          const compBox = await memberComposer.boundingBox();
          if (!box || !compBox) return false;
          return (
            metrics.distanceFromBottom <= 100 &&
            box.y >= embeddedHeaderBox.y + embeddedHeaderBox.height - 4 &&
            box.y < compBox.y
          );
        },
        {
          timeout: 15_000,
          message:
            "After overflowing, latest embedded message must stay auto-scrolled near bottom and visible above composer",
        },
      )
      .toBe(true);

    // Jump-to-latest pill must NOT falsely pop up when auto-scroll followed the send.
    await expect(
      memberView.getByRole("button", { name: /Jump to latest|Latest|回到底部/i }),
    ).toBeHidden();

    // =========================================================================
    // 6A. Embedded Member Live View `...` menu anchors directly below trigger
    //     (<= 16px), stays inside viewport, supports real click & Escape close.
    // =========================================================================
    await verifyToolsMenuAnchoringAndActions(page, "Embedded Member Live View");

    // =========================================================================
    // 5. While running in Member Live View, ONLY member-view-abort-btn is shown
    //    and duplicate session-stop-button MUST NOT appear.
    // =========================================================================
    await memberComposer.fill("Hold turn open for abort check [hang-ignore-cancel]");
    await expect(memberSendBtn).toBeEnabled();
    await memberSendBtn.click();

    const memberAbortBtn = page.getByTestId("member-view-abort-btn");
    await expect(memberAbortBtn).toBeVisible({ timeout: 15_000 });
    await expect(page.getByTestId("session-stop-button")).toHaveCount(0);

    await memberAbortBtn.click();
    await expect(memberAbortBtn).toBeHidden({ timeout: 20_000 });
    await expect(page.getByTestId("session-stop-button")).toHaveCount(0);

    // =========================================================================
    // 7. Returning to Feed restores global chrome & all 4 tabs switch cleanly
    //    (even when tabs display numeric badges) with zero overlap & zero gap.
    // =========================================================================
    await page.getByTestId("member-view-back-btn").click();

    await expect(globalHeader).toBeVisible();
    await expect(bottomNav).toBeVisible();
    await expect(coworkersTopBar).toBeVisible();
    await expect(stageHeader).toBeVisible();

    const tabChecks: Array<{ testId: string; name: string }> = [
      { testId: "mobile-nav-inbox", name: "Inbox" },
      { testId: "mobile-nav-workspace", name: "Workspace" },
      { testId: "mobile-nav-tasks", name: "Tasks" },
      { testId: "mobile-nav-coworkers", name: "Coworkers" },
    ];

    for (const tab of tabChecks) {
      await page.getByTestId(tab.testId).click();
      const navBox = await mustBoundingBox(bottomNav, `mobile-bottom-nav (${tab.name})`);
      const mainBox = await mustBoundingBox(page.locator("main").first(), `main (${tab.name})`);
      expect(
        Math.abs(navBox.y - (mainBox.y + mainBox.height)),
        `main container in ${tab.name} must meet mobile-bottom-nav flush (no overlap, no double gap)`,
      ).toBeLessThanOrEqual(1);
      await expectNoHorizontalOverflow(page, `${tab.name} tab`);
    }

    // =========================================================================
    // 6B. Standalone SessionChatView mobile `...` menu anchoring, click & Esc.
    // =========================================================================
    await page.getByTestId("mobile-nav-workspace").click();
    await page.getByRole("button", { name: /^New( Session)?$/i }).first().click();
    const newSessionDialog = page.getByRole("dialog", { name: "New Session" });
    await expect(newSessionDialog).toBeVisible();
    await newSessionDialog.getByLabel("CLI Agent").selectOption("agy");
    await newSessionDialog.locator("#hydra-project-path-input").fill(qaEnv.repoDir);
    await newSessionDialog.locator("textarea").fill("Standalone mobile menu anchor check");
    await newSessionDialog.getByRole("button", { name: "Create Session" }).click();
    await expect(newSessionDialog).toBeHidden();

    await expect(globalHeader).toBeHidden();
    await expect(bottomNav).toBeHidden();

    const standaloneComposer = page.locator("textarea").last();
    const standaloneCompBox = await mustBoundingBox(standaloneComposer, "Standalone composer");
    expect(standaloneCompBox.y + standaloneCompBox.height).toBeLessThanOrEqual(
      MOBILE_VIEWPORT.height,
    );

    await verifyToolsMenuAnchoringAndActions(page, "Standalone SessionChatView", {
      verifyWatchToggle: true,
    });

    await page.locator("header").getByRole("button", { name: "Back", exact: true }).click();
    await expect(globalHeader).toBeVisible();
    await expect(bottomNav).toBeVisible();
  });
});
