import {
  createAgySession,
  expect,
  loginAndUnlock,
  setMachineMode,
  test,
  waitForTurnIdle,
} from "../src/fixtures.js";
import type { Locator, Page } from "@playwright/test";

function assistantReply(page: Page, ...tokens: string[]): Locator {
  let loc = page.locator("p").filter({ hasText: "FAKE_ACP_REPLY:" });
  for (const token of tokens) {
    loc = loc.filter({ hasText: token });
  }
  return loc;
}

async function dispatchImeKeyEvent(
  input: Locator,
  init: {
    key: string;
    isComposing?: boolean;
    keyCode?: number;
  },
): Promise<void> {
  await input.evaluate((el, cfg) => {
    const ev = new KeyboardEvent("keydown", {
      key: cfg.key,
      isComposing: cfg.isComposing ?? false,
      keyCode: cfg.keyCode ?? 0,
      which: cfg.keyCode ?? 0,
      bubbles: true,
      cancelable: true,
    });
    el.dispatchEvent(ev);
  }, init);
}

async function dispatchCompositionEvent(
  input: Locator,
  type: "compositionstart" | "compositionend",
  data?: string,
): Promise<void> {
  await input.evaluate(
    (el, payload) => {
      el.dispatchEvent(
        new CompositionEvent(payload.type, {
          bubbles: true,
          data: payload.data,
        }),
      );
    },
    { type, data },
  );
}

async function dispatchSafariLaggedCommitEnter(input: Locator, data: string): Promise<void> {
  await input.evaluate((el, committedText) => {
    el.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true }));
    el.dispatchEvent(
      new CompositionEvent("compositionend", {
        bubbles: true,
        data: committedText,
      }),
    );
    el.dispatchEvent(
      new KeyboardEvent("keydown", {
        key: "Enter",
        isComposing: false,
        bubbles: true,
        cancelable: true,
      }),
    );
  }, data);
}

async function openCoworkersAndCreateRoom(
  page: Page,
  coworker: { id: string; name: string; title: string },
  roomTitle: string,
): Promise<void> {
  const navBtn = page.getByRole("button", { name: /Coworkers/i }).first();
  await expect(navBtn).toBeVisible();
  await navBtn.click();
  await expect(page.getByTestId("coworkers-view")).toBeVisible();

  await page.getByTestId("coworkers-tab-roster").click();
  if (!(await page.getByTestId(`coworker-card-${coworker.id}`).isVisible().catch(() => false))) {
    await page.getByTestId("btn-recruit-coworker").click();
    const dialog = page.getByRole("dialog", { name: "Recruit Coworker" });
    await expect(dialog).toBeVisible();

    await dialog.getByRole("button", { name: "Custom Form" }).click();
    await dialog.getByLabel("Name", { exact: true }).fill(coworker.name);
    await dialog.getByLabel("Slug ID", { exact: true }).fill(coworker.id);
    await dialog.getByLabel("Title", { exact: true }).fill(coworker.title);
    await dialog.getByRole("combobox", { name: "Runtime CLI" }).selectOption("agy");
    await dialog
      .getByRole("textbox", { name: "SOUL.md content" })
      .fill(`# ${coworker.name}\nRespond concisely.`);
    await dialog.getByRole("button", { name: "Save Coworker" }).click();
    await expect(dialog).toBeHidden();

    const closeProfileBtn = page.getByRole("button", { name: "Close coworker drawer" });
    await expect(closeProfileBtn).toBeVisible();
    await closeProfileBtn.click();
    await expect(closeProfileBtn).toBeHidden();
    await expect(page.getByTestId(`coworker-card-${coworker.id}`)).toBeVisible();
  }

  await page.getByTestId("coworkers-tab-workrooms").click();
  await page.getByTestId("btn-new-workroom").click();
  const roomModal = page.getByRole("dialog", { name: "New Workroom" });
  await expect(roomModal).toBeVisible();

  await roomModal.getByLabel("Workroom Title").fill(roomTitle);
  await roomModal
    .getByLabel(/Goal/i)
    .fill("Verify Enter-to-send, Shift+Enter newline, and CJK IME safety.");
  await roomModal
    .getByTestId(`workroom-member-option-${coworker.id}`)
    .getByRole("button")
    .first()
    .click();

  await roomModal.getByRole("button", { name: "Create Workroom" }).click();
  await expect(roomModal).toBeHidden();
  await expect(page.getByLabel("Workroom message input")).toBeVisible();
}

test.describe("Issue #77: Composer Enter-to-Send, Popover Priority & CJK IME Safety", () => {
  test("SessionChatView (desktop): Enter sends, Shift+Enter inserts newline, empty Enter is blocked, Meta+Enter works, FileMentionPopover takes priority, and CJK IME / Safari guard prevent premature submission", async ({
    page,
    qaEnv,
  }) => {
    await loginAndUnlock(page, qaEnv);
    await setMachineMode(page, "control");

    const initTurn = "KB_CHAT_INIT [delay:20]";
    await createAgySession(page, qaEnv.repoDir, initTurn);
    await expect(assistantReply(page, initTurn)).toBeVisible();
    await waitForTurnIdle(page);

    const composer = page.locator("textarea").last();
    const submitBtn = page.getByTestId("composer-submit-button");
    await expect(composer).toBeVisible();
    await expect(composer).toHaveAttribute("placeholder", /Enter to send/i);
    await expect(composer).toHaveAttribute("placeholder", /Shift\+Enter for newline/i);

    // 1. Empty & whitespace-only Enter must NOT send and must NOT insert empty lines.
    await composer.click();
    await composer.press("Enter");
    await expect(composer).toHaveValue("");
    await expect(submitBtn).toBeDisabled();

    await composer.fill("   ");
    await composer.press("Enter");
    await expect(composer).toHaveValue("   ");
    await expect(submitBtn).toBeDisabled();
    await composer.fill("");

    // 2. Shift+Enter inserts newline without sending; plain Enter sends multiline payload.
    await composer.click();
    await composer.pressSequentially("KB_LINE_ONE");
    await composer.press("Shift+Enter");
    await composer.pressSequentially("KB_LINE_TWO [delay:20]");
    await expect(composer).toHaveValue("KB_LINE_ONE\nKB_LINE_TWO [delay:20]");
    await expect(assistantReply(page, "KB_LINE_ONE")).toHaveCount(0);

    await composer.press("Enter");
    await expect(composer).toHaveValue("");
    await expect(assistantReply(page, "KB_LINE_ONE", "KB_LINE_TWO [delay:20]")).toBeVisible();
    await waitForTurnIdle(page);

    // 3. Meta+Enter remains backward-compatible for submission.
    const metaPrompt = "KB_META_COMPAT [delay:20]";
    await composer.fill(metaPrompt);
    await composer.press("Meta+Enter");
    await expect(composer).toHaveValue("");
    await expect(assistantReply(page, metaPrompt)).toBeVisible();
    await waitForTurnIdle(page);

    // 4. FileMentionPopover (@): Shift+Enter inserts newline without selecting or sending;
    //    plain Enter selects file attachment without sending; next Enter sends.
    const mentionListbox = page.getByRole("listbox", { name: "Project file suggestions" });
    await composer.click();
    await composer.pressSequentially("Draft @README");
    await expect(mentionListbox).toBeVisible();
    await expect(mentionListbox).toContainText("README.md");

    await composer.press("Shift+Enter");
    await expect(composer).toHaveValue("Draft @README\n");
    await expect(page.getByRole("button", { name: "Remove README.md" })).toHaveCount(0);
    await expect(assistantReply(page, "Draft @README")).toHaveCount(0);

    await composer.fill("");
    await composer.click();
    await composer.pressSequentially("Review @README");
    await expect(mentionListbox).toBeVisible();
    await expect(mentionListbox).toContainText("README.md");

    await composer.press("Enter");
    await expect(mentionListbox).toBeHidden();
    await expect(page.getByRole("button", { name: "Remove README.md" })).toBeVisible();
    await expect(composer).toHaveValue(/Review/);
    await expect(assistantReply(page, "Review")).toHaveCount(0);

    await composer.pressSequentially(" KB_FILE_MENTION_SENT [delay:20]");
    await composer.press("Enter");
    await expect(composer).toHaveValue("");
    await expect(assistantReply(page, "KB_FILE_MENTION_SENT")).toBeVisible();
    await waitForTurnIdle(page);

    // 5. CJK IME composition safety (isComposing, Process, keyCode 229, and Safari lagged Enter).
    const imePrompt = "你好世界 KB_IME_SAFE [delay:20]";
    await composer.fill(imePrompt);
    await composer.focus();

    await dispatchCompositionEvent(composer, "compositionstart");
    await dispatchImeKeyEvent(composer, { key: "Enter", isComposing: true });
    await dispatchImeKeyEvent(composer, { key: "Process" });
    await dispatchImeKeyEvent(composer, { key: "Enter", keyCode: 229 });
    await dispatchCompositionEvent(composer, "compositionend", "你好世界");

    await expect(composer).toHaveValue(imePrompt);
    await expect(assistantReply(page, "KB_IME_SAFE")).toHaveCount(0);

    // Safari/WebKit order: compositionend immediately followed by lagged keydown(Enter) (<50ms).
    await dispatchSafariLaggedCommitEnter(composer, "你好世界");
    await expect(composer).toHaveValue(imePrompt);
    await expect(assistantReply(page, "KB_IME_SAFE")).toHaveCount(0);

    // Guard is consumed on the first lagged Enter; the subsequent real Enter must send immediately.
    await composer.press("Enter");
    await expect(composer).toHaveValue("");
    await expect(assistantReply(page, imePrompt)).toBeVisible();
    await waitForTurnIdle(page);
  });

  test("RoomFeedPanel (desktop): Enter sends, Shift+Enter inserts newline, empty Enter is blocked, and CJK IME / Safari guard prevent premature submission", async ({
    page,
    qaEnv,
  }) => {
    await loginAndUnlock(page, qaEnv);
    await setMachineMode(page, "control");

    await openCoworkersAndCreateRoom(
      page,
      { id: "kb-bot", name: "KB Bot", title: "Keyboard Tester" },
      "Keyboard Feed Room",
    );

    const feedInput = page.getByLabel("Workroom message input");
    const sendBtn = page.getByRole("button", { name: "Send", exact: true });
    await expect(feedInput).toHaveAttribute("placeholder", /Enter to send/i);
    await expect(feedInput).toHaveAttribute("placeholder", /Shift\+Enter for newline/i);

    // 1. Empty & whitespace-only Enter must NOT send and must NOT insert empty lines.
    await feedInput.click();
    await feedInput.press("Enter");
    await expect(feedInput).toHaveValue("");
    await expect(sendBtn).toBeDisabled();

    await feedInput.fill("   ");
    await feedInput.press("Enter");
    await expect(feedInput).toHaveValue("   ");
    await expect(sendBtn).toBeDisabled();
    await feedInput.fill("");

    // 2. Shift+Enter inserts newline without sending; plain Enter submits multiline message.
    await feedInput.click();
    await feedInput.pressSequentially("@kb-bot FEED_LINE_1");
    await feedInput.press("Shift+Enter");
    await feedInput.pressSequentially("FEED_LINE_2 [cw-send:@owner:FEED_ENTER_REPLY_OK]");
    await expect(feedInput).toHaveValue(
      "@kb-bot FEED_LINE_1\nFEED_LINE_2 [cw-send:@owner:FEED_ENTER_REPLY_OK]",
    );
    await expect(
      page.locator('article[data-testid^="workroom-message-"]').filter({ hasText: "FEED_LINE_1" }),
    ).toHaveCount(0);

    await feedInput.press("Enter");
    await expect(feedInput).toHaveValue("");
    await expect(
      page
        .locator('article[data-testid^="workroom-message-"]')
        .filter({ hasText: "FEED_LINE_1" })
        .filter({ hasText: "FEED_LINE_2" })
        .first(),
    ).toBeVisible();

    const feedReply = page
      .locator('article[data-testid^="workroom-message-"]')
      .filter({ hasText: "KB Bot" })
      .filter({ hasText: "FEED_ENTER_REPLY_OK" });
    await expect(feedReply.first()).toBeVisible({ timeout: 25_000 });
    await expect(page.getByTestId("rail-member-kb-bot")).toContainText("idle", {
      timeout: 20_000,
    });

    // 3. CJK IME composition safety & Safari lagged Enter guard in RoomFeedPanel.
    const imeFeedMsg = "@kb-bot 中文输入 FEED_IME_GUARD [cw-send:@owner:FEED_IME_REPLY_OK]";
    await feedInput.fill(imeFeedMsg);
    await feedInput.focus();

    await dispatchCompositionEvent(feedInput, "compositionstart");
    await dispatchImeKeyEvent(feedInput, { key: "Enter", isComposing: true });
    await dispatchImeKeyEvent(feedInput, { key: "Process" });
    await dispatchImeKeyEvent(feedInput, { key: "Enter", keyCode: 229 });
    await dispatchCompositionEvent(feedInput, "compositionend", "中文输入");

    await expect(feedInput).toHaveValue(imeFeedMsg);
    await expect(
      page
        .locator('article[data-testid^="workroom-message-"]')
        .filter({ hasText: "FEED_IME_GUARD" }),
    ).toHaveCount(0);

    await dispatchSafariLaggedCommitEnter(feedInput, "中文输入");
    await expect(feedInput).toHaveValue(imeFeedMsg);
    await expect(
      page
        .locator('article[data-testid^="workroom-message-"]')
        .filter({ hasText: "FEED_IME_GUARD" }),
    ).toHaveCount(0);

    // Subsequent normal Enter sends immediately.
    await feedInput.press("Enter");
    await expect(feedInput).toHaveValue("");
    const imeReply = page
      .locator('article[data-testid^="workroom-message-"]')
      .filter({ hasText: "KB Bot" })
      .filter({ hasText: "FEED_IME_REPLY_OK" });
    await expect(imeReply.first()).toBeVisible({ timeout: 25_000 });
  });
});

test.describe("Issue #77: Mobile Touch Coarse-Pointer Composer Policy", () => {
  test.use({
    viewport: { width: 390, height: 844 },
    hasTouch: true,
    isMobile: true,
  });

  test("plain Enter inserts newline instead of sending on (pointer: coarse) and (hover: none), while explicit Send button submits", async ({
    page,
    qaEnv,
  }) => {
    await loginAndUnlock(page, qaEnv);

    const matchesTouchCoarse = await page.evaluate(
      () => window.matchMedia("(pointer: coarse) and (hover: none)").matches,
    );
    expect(matchesTouchCoarse).toBe(true);

    // Open mobile Workspace tab and create a new agy session via the mobile "New" button.
    await page.getByRole("button", { name: "Workspace", exact: true }).click();
    await page.getByRole("button", { name: "New", exact: true }).click();
    const dialog = page.getByRole("dialog", { name: "New Session" });
    await expect(dialog).toBeVisible();
    await dialog.getByLabel("CLI Agent").selectOption("agy");
    await dialog.locator("#hydra-project-path-input").fill(qaEnv.repoDir);
    const mobileInit = "KB_MOBILE_INIT [delay:20]";
    await dialog.locator("textarea").fill(mobileInit);
    await dialog.getByRole("button", { name: "Create Session" }).click();
    await expect(dialog).toBeHidden();

    await expect(assistantReply(page, mobileInit)).toBeVisible();
    await waitForTurnIdle(page);

    const chatComposer = page.locator("textarea").last();
    await expect(chatComposer).toBeVisible();
    await chatComposer.click();
    await chatComposer.pressSequentially("MOBILE_CHAT_L1");
    await chatComposer.press("Enter");
    await chatComposer.pressSequentially("MOBILE_CHAT_L2 [delay:20]");

    // Plain Enter must insert a newline and NOT submit on touch coarse-pointer devices.
    await expect(chatComposer).toHaveValue("MOBILE_CHAT_L1\nMOBILE_CHAT_L2 [delay:20]");
    await expect(assistantReply(page, "MOBILE_CHAT_L1")).toHaveCount(0);

    // Explicit Send button submits the multiline message.
    await page.getByTestId("composer-submit-button").click();
    await expect(chatComposer).toHaveValue("");
    await expect(
      assistantReply(page, "MOBILE_CHAT_L1", "MOBILE_CHAT_L2 [delay:20]"),
    ).toBeVisible();
    await waitForTurnIdle(page);

    // Navigate back to mobile shell and verify RoomFeedPanel on coarse pointer too.
    await page.getByLabel("Back", { exact: true }).click();
    await openCoworkersAndCreateRoom(
      page,
      { id: "kb-mobile-bot", name: "KB Mobile Bot", title: "Mobile Tester" },
      "Mobile Touch Room",
    );

    const feedInput = page.getByLabel("Workroom message input");
    await feedInput.click();
    await feedInput.pressSequentially("@kb-mobile-bot MOBILE_FEED_L1");
    await feedInput.press("Enter");
    await feedInput.pressSequentially("MOBILE_FEED_L2 [cw-send:@owner:MOBILE_FEED_OK]");

    await expect(feedInput).toHaveValue(
      "@kb-mobile-bot MOBILE_FEED_L1\nMOBILE_FEED_L2 [cw-send:@owner:MOBILE_FEED_OK]",
    );
    await expect(
      page
        .locator('article[data-testid^="workroom-message-"]')
        .filter({ hasText: "MOBILE_FEED_L1" }),
    ).toHaveCount(0);

    await page.getByRole("button", { name: "Send", exact: true }).click();
    await expect(feedInput).toHaveValue("");
    await expect(
      page
        .locator('article[data-testid^="workroom-message-"]')
        .filter({ hasText: "KB Mobile Bot" })
        .filter({ hasText: "MOBILE_FEED_OK" })
        .first(),
    ).toBeVisible({ timeout: 25_000 });
  });
});
