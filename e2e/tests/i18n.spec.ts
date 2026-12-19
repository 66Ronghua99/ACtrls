import { spawnSync } from "node:child_process";
import {
  createAgySession,
  expect,
  loginAndUnlock,
  setMachineMode,
  test,
  waitForTurnIdle,
} from "../src/fixtures.js";
import { generateTOTP } from "../src/totp.js";
import type { Page } from "@playwright/test";

async function expectNoRawI18nLeaks(page: Page): Promise<void> {
  const bodyText = await page.locator("body").innerText();
  expect(bodyText).not.toMatch(/\{\{[a-zA-Z0-9_]+\}\}/);
  expect(bodyText).not.toMatch(
    /\b(nav|coworkers|workrooms|workroom|feed|rightRail|roster|settings|appearance|login|tasks|workflow|botMemory|newSession|dirPicker|accounts|skills|networkAccel|updates|stall|markdown|media|mermaid)\.[a-zA-Z]+\b/,
  );
}

test.describe("Issue #10: Global i18n (EN / zh-CN) Switching, Persistence & Content Boundary", () => {
  test("switches EN <-> zh-CN live across Login, Header, Settings, Chat, Co-Workers & Workrooms, persists across reload, syncs across tabs, and preserves user content verbatim", async ({
    page,
    context,
    qaEnv,
  }) => {
    test.setTimeout(120_000);

    // 1. Login page: default EN -> live toggle to zh-CN -> toggle back to EN before sign-in.
    await page.goto(qaEnv.hubUrl, { waitUntil: "domcontentloaded" });
    await expect(page.getByRole("heading", { name: "Hydra" })).toBeVisible();
    await expect(page.getByRole("button", { name: "Sign In" })).toBeVisible();
    expect(await page.evaluate(() => document.documentElement.lang)).toBe("en");

    await page.getByTestId("login-locale-toggle").click();
    await expect(page.getByText("个人编码 Agent 远程控制面板")).toBeVisible();
    await expect(page.getByLabel("Owner 密码")).toBeVisible();
    await expect(page.getByLabel("6 位动态验证码 (TOTP)")).toBeVisible();
    await expect(page.getByRole("button", { name: "登录" })).toBeVisible();
    await expect(page.getByRole("heading", { name: "Hydra" })).toBeVisible();
    expect(await page.evaluate(() => document.documentElement.lang)).toBe("zh-CN");
    expect(await page.evaluate(() => window.localStorage.getItem("hydra.locale"))).toBe("zh-CN");
    await expectNoRawI18nLeaks(page);

    await page.getByTestId("login-locale-toggle").click();
    await expect(page.getByRole("button", { name: "Sign In" })).toBeVisible();
    expect(await page.evaluate(() => document.documentElement.lang)).toBe("en");
    expect(await page.evaluate(() => window.localStorage.getItem("hydra.locale"))).toBe("en");

    // 2. Sign in, unlock Ed25519 key, and create real user data (Session + Coworker + Workroom).
    await loginAndUnlock(page, qaEnv);
    await setMachineMode(page, "control");

    const userPrompt = "I18N_USER_PROMPT_KEEP_VERBATIM [delay:20]";
    await createAgySession(page, qaEnv.repoDir, userPrompt);
    await expect(page.getByText(`FAKE_ACP_REPLY: ${userPrompt}`)).toBeVisible();
    await waitForTurnIdle(page);

    // Recruit a coworker and create a Workroom with an @owner escalation so banner & Lead->You render.
    await page.getByRole("button", { name: /Coworkers/i }).first().click();
    await expect(page.getByTestId("coworkers-view")).toBeVisible();

    await page.getByTestId("coworkers-tab-roster").click();
    for (const cw of [
      { id: "i18n-pilot", name: "Pilot Alice", title: "Release Architect" },
      { id: "i18n-helper", name: "Helper Bob", title: "QA Engineer" },
    ]) {
      if (!(await page.getByTestId(`coworker-card-${cw.id}`).isVisible().catch(() => false))) {
        await page.getByTestId("btn-recruit-coworker").click();
        const recruitDialog = page.getByRole("dialog", { name: "Recruit Coworker" });
        await expect(recruitDialog).toBeVisible();
        await recruitDialog.getByRole("button", { name: "Custom Form" }).click();
        await recruitDialog.getByLabel("Name", { exact: true }).fill(cw.name);
        await recruitDialog.getByLabel("Slug ID", { exact: true }).fill(cw.id);
        await recruitDialog.getByLabel("Title", { exact: true }).fill(cw.title);
        await recruitDialog.getByRole("combobox", { name: "Runtime CLI" }).selectOption("agy");
        await recruitDialog
          .getByRole("textbox", { name: "SOUL.md content" })
          .fill(`# ${cw.name}\nKeep user content verbatim.`);
        await recruitDialog.getByRole("button", { name: "Save Coworker" }).click();
        await expect(recruitDialog).toBeHidden();
        await page.getByRole("button", { name: "Close coworker drawer" }).click();
      }
    }

    await page.getByTestId("coworkers-tab-workrooms").click();
    await page.getByTestId("btn-new-workroom").click();
    const roomModal = page.getByRole("dialog", { name: "New Workroom" });
    await expect(roomModal).toBeVisible();
    await roomModal.getByLabel("Workroom Title").fill("I18N Preservation Room");
    await roomModal.getByLabel(/Goal/i).fill("Verify user content is never translated.");
    await roomModal
      .getByTestId("workroom-member-option-i18n-pilot")
      .getByRole("button")
      .first()
      .click();
    await roomModal
      .getByTestId("workroom-member-option-i18n-helper")
      .getByRole("button")
      .first()
      .click();
    const pilotLeadBtn = roomModal
      .getByTestId("workroom-member-option-i18n-pilot")
      .getByRole("button", { name: /Lead/i });
    if (await pilotLeadBtn.isVisible().catch(() => false)) {
      if (((await pilotLeadBtn.textContent()) ?? "").trim() === "Set Lead") {
        await pilotLeadBtn.click();
      }
    }
    await roomModal.getByRole("button", { name: "Create Workroom" }).click();
    await expect(roomModal).toBeHidden();

    const feedInput = page.getByLabel("Workroom message input");
    await feedInput.fill(
      "@i18n-pilot status ping [cw-send:@owner|escalation:USER_BODY_KEEP_VERBATIM] [cw-idle]",
    );
    await page.getByRole("button", { name: "Send", exact: true }).click();
    await expect(page.getByText("USER_BODY_KEEP_VERBATIM").first()).toBeVisible({
      timeout: 25_000,
    });
    await expect(page.getByTestId("rail-member-i18n-pilot")).toContainText("idle", {
      timeout: 20_000,
    });
    await expect(page.getByTestId("workroom-action-banner")).toBeVisible();

    // 3. Switch to zh-CN via desktop header toggle and verify Glossary copy + user content preservation.
    await page.getByTestId("header-locale-toggle").click();
    expect(await page.evaluate(() => document.documentElement.lang)).toBe("zh-CN");
    expect(await page.evaluate(() => window.localStorage.getItem("hydra.locale"))).toBe("zh-CN");

    // Primary shell & sidebar navigation in Chinese; brand & machine name untouched.
    await expect(page.getByRole("button", { name: "收件箱" }).first()).toBeVisible();
    await expect(page.getByRole("button", { name: "任务流" }).first()).toBeVisible();
    await expect(page.getByRole("button", { name: /AI 同事/ }).first()).toBeVisible();
    await expect(page.getByRole("button", { name: "新建会话" })).toBeVisible();
    await expect(page.getByRole("button", { name: "已解锁" })).toBeVisible();
    await expect(page.getByText("Hydra").first()).toBeVisible();
    await expect(page.getByText(qaEnv.machineName).first()).toBeVisible();

    // Co-Workers & Workrooms glossary copy in Chinese; user room/member/message verbatim.
    await expect(page.getByRole("heading", { name: "AI 同事" })).toBeVisible();
    await expect(page.getByTestId("coworkers-tab-workrooms")).toContainText("协作室");
    await expect(page.getByTestId("coworkers-tab-roster")).toContainText("团队阵容");
    await expect(page.getByTestId("btn-new-workroom")).toContainText("新建协作室");
    await expect(page.getByTestId("perspective-tab-feed")).toContainText("协作动态");
    await expect(page.getByTestId("workroom-action-banner")).toContainText("待拍板");
    await expect(page.getByTestId("workroom-acknowledge-btn")).toContainText("已阅");
    await expect(page.getByTestId("workroom-archive-btn")).toContainText("归档");
    await expect(page.getByText("负责人 → 你").first()).toBeVisible();
    await expect(page.getByTestId("rail-member-i18n-pilot")).toContainText("空闲");
    await expect(page.getByLabel("协作室消息输入框")).toHaveAttribute(
      "placeholder",
      /输入指令或回复.*Enter 发送.*Shift\+Enter 换行/,
    );

    // User-authored Workroom data must NEVER be translated.
    await expect(page.getByText("I18N Preservation Room").first()).toBeVisible();
    await expect(page.getByText("Pilot Alice").first()).toBeVisible();
    await expect(page.getByText("USER_BODY_KEEP_VERBATIM").first()).toBeVisible();
    await expectNoRawI18nLeaks(page);

    // Exercise Acknowledge button in Chinese mode to verify live signed action + clean state.
    await page.getByTestId("workroom-acknowledge-btn").click();
    await expect(page.getByTestId("workroom-action-banner")).toBeHidden();

    // Team Roster in Chinese; user coworker title & CLI name untouched.
    await page.getByTestId("coworkers-tab-roster").click();
    await expect(page.getByTestId("btn-recruit-coworker")).toContainText("招募同事");
    await expect(page.getByTestId("coworker-card-i18n-pilot")).toContainText("Pilot Alice");
    await expect(page.getByTestId("coworker-card-i18n-pilot")).toContainText("Release Architect");
    await expect(page.getByTestId("coworker-card-i18n-pilot")).toContainText("agy");
    await expect(page.getByTestId("coworker-card-i18n-pilot")).toContainText("全局");
    await expectNoRawI18nLeaks(page);

    // Session Chat in Chinese; project name, CLI badge, user prompt & assistant reply untouched.
    const expandBtn = page.getByRole("button", { name: "展开 demo-repo" });
    if (await expandBtn.isVisible().catch(() => false)) {
      await expandBtn.click();
    }
    await page.getByText(userPrompt).first().click();
    const chatComposer = page.locator("textarea").last();
    await expect(chatComposer).toHaveAttribute(
      "placeholder",
      /输入指令.*Enter 发送.*Shift\+Enter 换行/,
    );
    await expect(page.getByText("demo-repo").first()).toBeVisible();
    await expect(page.locator("span", { hasText: /^agy$/ }).first()).toBeVisible();
    await expect(page.getByText(`FAKE_ACP_REPLY: ${userPrompt}`)).toBeVisible();
    await expectNoRawI18nLeaks(page);

    // Settings Modal -> AppearanceSection language selector in Chinese.
    await page.getByRole("button", { name: "设置" }).first().click();
    const settingsDialog = page.getByRole("dialog", { name: "设置" });
    await expect(settingsDialog).toBeVisible();
    await settingsDialog.getByRole("button", { name: "外观与语言" }).click();
    await expect(settingsDialog.getByTestId("locale-selector")).toBeVisible();
    await expect(settingsDialog.getByTestId("locale-option-zh-CN")).toHaveAttribute(
      "aria-checked",
      "true",
    );
    await expect(settingsDialog.getByTestId("locale-option-en")).toHaveAttribute(
      "aria-checked",
      "false",
    );
    await expectNoRawI18nLeaks(page);
    await settingsDialog.getByRole("button", { name: "关闭设置" }).click();
    await expect(settingsDialog).toBeHidden();

    // 4. Reload persistence: zh-CN remains active across full page reload.
    await page.reload({ waitUntil: "domcontentloaded" });
    await expect(page.getByRole("button", { name: "已解锁" })).toBeVisible();
    await expect(page.getByRole("button", { name: "新建会话" })).toBeVisible();
    await expect(page.getByRole("button", { name: /AI 同事/ }).first()).toBeVisible();
    expect(await page.evaluate(() => document.documentElement.lang)).toBe("zh-CN");
    expect(await page.evaluate(() => window.localStorage.getItem("hydra.locale"))).toBe("zh-CN");

    // 5. Cross-tab storage sync: open a second tab in zh-CN, switch to EN in Tab 1 Settings,
    //    and verify Tab 2 updates live without reload.
    const page2 = await context.newPage();
    try {
      await page2.goto(qaEnv.hubUrl, { waitUntil: "domcontentloaded" });
      await expect(page2.getByRole("button", { name: /AI 同事/ }).first()).toBeVisible();
      expect(await page2.evaluate(() => document.documentElement.lang)).toBe("zh-CN");

      await page.getByRole("button", { name: "设置" }).first().click();
      const settings2 = page.getByRole("dialog", { name: "设置" });
      await expect(settings2).toBeVisible();
      await settings2.getByRole("button", { name: "外观与语言" }).click();
      await settings2.getByTestId("locale-option-en").click();

      // Tab 1 switches immediately to English.
      await expect(page.getByRole("dialog", { name: "Settings" })).toBeVisible();
      await expect(page.getByTestId("locale-option-en")).toHaveAttribute("aria-checked", "true");
      expect(await page.evaluate(() => document.documentElement.lang)).toBe("en");
      expect(await page.evaluate(() => window.localStorage.getItem("hydra.locale"))).toBe("en");

      // Tab 2 synchronizes live via window storage event!
      await expect(page2.getByRole("button", { name: /Coworkers/i }).first()).toBeVisible();
      await expect(page2.getByRole("button", { name: "New Session" })).toBeVisible();
      await expect
        .poll(() => page2.evaluate(() => document.documentElement.lang))
        .toBe("en");
    } finally {
      await page2.close();
    }
  });

  test("renders Workflow/Tasks/Bots/NeedsYou, NewSessionModal + DirectoryPicker, and all Settings sections (Machine & Skills, CLI Accounts, System Updates) cleanly in zh-CN with zero raw status enums", async ({
    page,
    qaEnv,
  }) => {
    test.setTimeout(120_000);

    await loginAndUnlock(page, qaEnv);
    await setMachineMode(page, "control");

    // Switch to zh-CN via desktop header toggle.
    await page.getByTestId("header-locale-toggle").click();
    expect(await page.evaluate(() => document.documentElement.lang)).toBe("zh-CN");

    // 1. Workflow / Tasks / Bots / Needs You / NewTaskModal / Workflow Graph in zh-CN.
    await page.getByRole("button", { name: /任务流/ }).first().click();
    await expect(page.getByTestId("tasks-main-pane")).toBeVisible();
    await expect(page.getByRole("heading", { name: "任务流" })).toBeVisible();
    await expect(page.getByText("任务驱动的自动化 Bot 流水线")).toBeVisible();
    await expect(page.getByRole("button", { name: "列表" })).toBeVisible();
    await expect(page.getByRole("button", { name: "关系图" })).toBeVisible();
    await expect(page.getByText("概览：")).toBeVisible();

    // Expand seeded Workflow Bots panel and verify Chinese labels + BotMemoryModal + verbatim Bot name.
    const botsToggle = page.getByRole("button", { name: /任务流 Bot/ });
    await expect(botsToggle).toBeVisible();
    await expect(botsToggle).toContainText("已启用");
    await botsToggle.click();
    await expect(page.getByText("QA Worker Bot").first()).toBeVisible();
    const memoryBtn = page.getByRole("button", { name: "QA Worker Bot 的记忆" });
    await expect(memoryBtn).toBeVisible();
    await memoryBtn.click();
    const memoryDialog = page.getByRole("dialog", { name: "qa-worker-bot 的记忆" });
    await expect(memoryDialog).toBeVisible();
    await expect(memoryDialog.getByRole("button", { name: "保存记忆" })).toBeVisible();
    await expectNoRawI18nLeaks(page);
    await memoryDialog.getByRole("button", { name: "关闭" }).last().click();
    await expect(memoryDialog).toBeHidden();
    const botsRegionText = await page.getByTestId("tasks-main-pane").innerText();
    expect(botsRegionText).not.toMatch(/\b(waiting_human|pending_approval|needs_you|gate_checking)\b/);
    await expectNoRawI18nLeaks(page);

    // Open New Task modal in zh-CN and verify localized labels.
    await page.getByRole("button", { name: /新建任务/ }).first().click();
    const newTaskDialog = page.getByRole("dialog", { name: "新建任务" });
    await expect(newTaskDialog).toBeVisible();
    await expect(newTaskDialog.getByText("派发任务")).toBeVisible();
    await expect(newTaskDialog.getByText("作用域 / 项目")).toBeVisible();
    await expect(newTaskDialog.getByText("任务类型")).toBeVisible();
    await expect(newTaskDialog.getByPlaceholder("简明清晰的任务标题...")).toBeVisible();
    await expect(newTaskDialog.getByRole("button", { name: "创建任务" })).toBeVisible();
    await expectNoRawI18nLeaks(page);
    await newTaskDialog.getByRole("button", { name: "取消" }).click();
    await expect(newTaskDialog).toBeHidden();

    // Dispatch a live CLI task to trigger Needs You approval in zh-CN and resolve it in Chinese UI.
    const cliTaskTitle = "I18N_TASK_KEEP_VERBATIM";
    const taskRes = spawnSync(
      qaEnv.hydraBin,
      [
        "--sock",
        qaEnv.controlSockPath,
        "task",
        "create",
        "--type",
        "qa.check",
        "--title",
        cliTaskTitle,
        "--bot",
        "qa-worker-bot",
      ],
      { encoding: "utf8" },
    );
    expect(taskRes.status, `hydra task create failed: ${taskRes.stdout}\n${taskRes.stderr}`).toBe(0);

    await expect(page.getByText(cliTaskTitle).first()).toBeVisible({ timeout: 20_000 });
    await expect(page.getByText(/待你处理（\d+）/)).toBeVisible({ timeout: 20_000 });
    const tasksTextWithAsk = await page.getByTestId("tasks-main-pane").innerText();
    expect(tasksTextWithAsk).not.toMatch(/\b(waiting_human|pending_approval|needs_you)\b/);
    await expectNoRawI18nLeaks(page);

    // Approve in zh-CN mode so the approval resolves cleanly and leaves no pending ask.
    const approveBtn = page.getByRole("button", { name: "批准", exact: true }).first();
    await expect(approveBtn).toBeVisible();
    await approveBtn.click();
    await expect(page.getByText(`Approve starting task "${cliTaskTitle}"`)).toBeHidden({
      timeout: 20_000,
    });

    // Switch to Workflow Graph view in zh-CN and verify localized legend/controls + verbatim title.
    await page.getByRole("button", { name: "关系图" }).click();
    await expect(page.getByText("流转").first()).toBeVisible();
    await expect(page.getByText("返工").first()).toBeVisible();
    await expect(page.getByText(cliTaskTitle).first()).toBeVisible();
    await expectNoRawI18nLeaks(page);

    // 2. New Session Modal + DirectoryPicker in zh-CN.
    await page.getByRole("button", { name: "新建会话" }).click();
    const newSessionDialog = page.getByRole("dialog", { name: "新建会话" });
    await expect(newSessionDialog).toBeVisible();
    await expect(newSessionDialog.getByText("新建 Agent 会话")).toBeVisible();
    await expect(newSessionDialog.getByText("CLI 代理")).toBeVisible();
    await expect(newSessionDialog.getByText("权限模式")).toBeVisible();
    await expect(newSessionDialog.getByText("项目目录")).toBeVisible();
    await expect(newSessionDialog.getByRole("button", { name: "创建会话" })).toBeVisible();

    const browseBtn = newSessionDialog.getByRole("button", { name: "浏览..." });
    if (await browseBtn.isVisible().catch(() => false)) {
      await browseBtn.click();
    }
    await expect(newSessionDialog.getByPlaceholder("筛选目录...")).toBeVisible();
    await expect(newSessionDialog.getByRole("button", { name: "选择此目录" })).toBeVisible();
    await expectNoRawI18nLeaks(page);
    await newSessionDialog.getByRole("button", { name: "取消" }).click();
    await expect(newSessionDialog).toBeHidden();

    // 3. Settings Modal: Machine & Skills, CLI Accounts, and System Updates in zh-CN.
    await page.getByRole("button", { name: "设置" }).first().click();
    const settingsDialog = page.getByRole("dialog", { name: "设置" });
    await expect(settingsDialog).toBeVisible();

    // Machine & Skills tab
    await settingsDialog.getByRole("button", { name: "主机与 Skills" }).click();
    await expect(settingsDialog.getByText("网络与代理加速").first()).toBeVisible({
      timeout: 15_000,
    });
    await expect(settingsDialog.getByText("直连").first()).toBeVisible();
    await expect(settingsDialog.getByRole("button", { name: "保存网络配置" })).toBeVisible();
    await expect(settingsDialog.getByText(qaEnv.machineName).first()).toBeVisible();
    await expectNoRawI18nLeaks(page);

    // CLI Accounts tab
    await settingsDialog.getByRole("button", { name: "CLI 账号" }).click();
    await expect(
      settingsDialog.getByText(`CLI 账号 — ${qaEnv.machineName}`).first(),
    ).toBeVisible({ timeout: 15_000 });
    await expect(settingsDialog.getByText("账号管理未启用").first()).toBeVisible();
    await expectNoRawI18nLeaks(page);

    // System Updates tab
    await settingsDialog.getByRole("button", { name: "系统更新" }).click();
    await expect(settingsDialog.getByRole("tab", { name: "正式版" }).first()).toBeVisible({
      timeout: 15_000,
    });
    await expect(settingsDialog.getByRole("tab", { name: "开发版" }).first()).toBeVisible();
    await expect(settingsDialog.getByText("更新加速 — Hub 与主机").first()).toBeVisible();
    await expectNoRawI18nLeaks(page);

    await settingsDialog.getByRole("button", { name: "关闭设置" }).click();
    await expect(settingsDialog).toBeHidden();
  });
});

test.describe("Issue #10: Auto-Detect navigator.language=zh-CN on First Visit", () => {
  test.use({
    locale: "zh-CN",
  });

  test("automatically renders Login and authenticated shell in zh-CN when localStorage has no saved locale", async ({
    page,
    qaEnv,
  }) => {
    await page.goto(qaEnv.hubUrl, { waitUntil: "domcontentloaded" });

    // Confirm localStorage does NOT have hydra.locale pre-seeded.
    expect(await page.evaluate(() => window.localStorage.getItem("hydra.locale"))).toBeNull();
    expect(await page.evaluate(() => document.documentElement.lang)).toBe("zh-CN");

    await expect(page.getByText("个人编码 Agent 远程控制面板")).toBeVisible();
    await page.getByLabel("Owner 密码").fill(qaEnv.password);
    await page.getByLabel("6 位动态验证码 (TOTP)").fill(generateTOTP(qaEnv.totpSecret));
    await page.getByRole("button", { name: "登录" }).click();

    await expect(page.getByRole("button", { name: "收件箱" }).first()).toBeVisible();
    await expect(page.getByRole("button", { name: /AI 同事/ }).first()).toBeVisible();
    await expect(page.getByRole("button", { name: "新建会话" })).toBeVisible();
    await expect(page.getByText(qaEnv.machineName).first()).toBeVisible();
    await expectNoRawI18nLeaks(page);
  });
});

test.describe("Issue #10: Mobile Header Locale Toggle", () => {
  test.use({
    viewport: { width: 390, height: 844 },
    hasTouch: true,
    isMobile: true,
  });

  test("toggles EN <-> zh-CN cleanly from mobile header and updates bottom navigation", async ({
    page,
    qaEnv,
  }) => {
    await loginAndUnlock(page, qaEnv);

    const mobileToggle = page.getByTestId("mobile-header-locale-toggle");
    await expect(mobileToggle).toBeVisible();
    expect(await page.evaluate(() => document.documentElement.lang)).toBe("en");

    await mobileToggle.click();
    expect(await page.evaluate(() => document.documentElement.lang)).toBe("zh-CN");
    await expect(page.getByRole("button", { name: /收件箱/ })).toBeVisible();
    await expect(page.getByRole("button", { name: /工作区/ })).toBeVisible();
    await expect(page.getByRole("button", { name: /任务流/ })).toBeVisible();
    await expect(page.getByRole("button", { name: /AI 同事/ })).toBeVisible();
    await expectNoRawI18nLeaks(page);

    await mobileToggle.click();
    expect(await page.evaluate(() => document.documentElement.lang)).toBe("en");
    await expect(page.getByRole("button", { name: /Inbox/ })).toBeVisible();
    await expect(page.getByRole("button", { name: /Workspace/ })).toBeVisible();
    await expect(page.getByRole("button", { name: /Workflow/ })).toBeVisible();
    await expect(page.getByRole("button", { name: /Coworkers/ })).toBeVisible();
  });
});
