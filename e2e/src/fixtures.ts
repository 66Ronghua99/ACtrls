import fs from "node:fs";
import path from "node:path";
import { test as base, expect, type Page } from "@playwright/test";
import {
  archiveQAArtifacts,
  startQAEnv,
  stopQAEnv,
  type QAEnvHandle,
} from "./qa-env.js";
import { generateTOTP } from "./totp.js";

export interface ErrorGuard {
  allowConsoleError(pattern: RegExp): void;
  allowHttpError(pattern: RegExp): void;
}

type WorkerFixtures = {
  qaEnv: QAEnvHandle;
};

type TestFixtures = {
  errorGuard: ErrorGuard;
};

export const test = base.extend<TestFixtures, WorkerFixtures>({
  qaEnv: [
    async ({}, use) => {
      const handle = await startQAEnv({
        mode: (process.env.HYDRA_QA_MODE as "fake" | "live-agy") || "fake",
        skipBuild: process.env.HYDRA_QA_SKIP_BUILD === "1",
      });
      try {
        await use(handle);
      } finally {
        const existingReport = path.join(handle.artifactsDir, "report.md");
        if (!fs.existsSync(existingReport)) {
          archiveQAArtifacts(handle, {
            status: "completed",
            summary: "Automated Playwright E2E worker run completed.",
          });
        }
        await stopQAEnv(handle);
      }
    },
    { scope: "worker", timeout: 180_000 },
  ],

  errorGuard: [
    async ({ page, qaEnv }, use, testInfo) => {
      const consoleErrors: string[] = [];
      const pageErrors: string[] = [];
      const serverErrors: string[] = [];
      const allowedConsole: RegExp[] = [];
      const allowedHttp: RegExp[] = [];

      const onConsole = (msg: { type(): string; text(): string; location(): { url: string } }) => {
        if (msg.type() !== "error") return;
        const text = msg.text();
        const url = msg.location()?.url ?? "";
        // Unauthenticated initial boot probes /api/auth/me and /api/auth/refresh before rendering LoginView.
        if (
          /status of 401 \(Unauthorized\)/.test(text) &&
          /\/api\/auth\/(me|refresh)(\?|$)/.test(url)
        ) {
          return;
        }
        // Best-effort external GitHub Releases update check may return 502 on rate-limited CI runners or offline hosts.
        if (
          /status of 502 \(Bad Gateway\)/.test(text) &&
          /\/api\/system\/updates(\?|$)/.test(url)
        ) {
          return;
        }
        if (allowedConsole.some((re) => re.test(text))) return;
        consoleErrors.push(url ? `${text} (${url})` : text);
      };
      const onPageError = (err: Error) => {
        pageErrors.push(err.stack || err.message || String(err));
      };
      const onResponse = (resp: { status(): number; url(): string }) => {
        if (resp.status() < 500) return;
        if (resp.status() === 502 && /\/api\/system\/updates(\?|$)/.test(resp.url())) {
          return;
        }
        const line = `${resp.status()} ${resp.url()}`;
        if (allowedHttp.some((re) => re.test(line))) return;
        serverErrors.push(line);
      };

      page.on("console", onConsole);
      page.on("pageerror", onPageError);
      page.on("response", onResponse);

      await use({
        allowConsoleError(pattern: RegExp) {
          allowedConsole.push(pattern);
        },
        allowHttpError(pattern: RegExp) {
          allowedHttp.push(pattern);
        },
      });

      page.off("console", onConsole);
      page.off("pageerror", onPageError);
      page.off("response", onResponse);

      const problems = [
        ...pageErrors.map((e) => `[pageerror] ${e}`),
        ...consoleErrors.map((e) => `[console.error] ${e}`),
        ...serverErrors.map((e) => `[http 5xx] ${e}`),
      ];

      if (testInfo.status !== testInfo.expectedStatus || problems.length > 0) {
        const shotName = `${testInfo.title.replace(/[^a-zA-Z0-9._-]+/g, "_")}-failure.png`;
        const shotPath = path.join(qaEnv.artifactsDir, shotName);
        await page.screenshot({ path: shotPath, fullPage: true }).catch(() => {});
        archiveQAArtifacts(qaEnv, {
          status: "failed",
          summary: [
            `Test: ${testInfo.title}`,
            `Status: ${testInfo.status}`,
            ...(problems.length > 0 ? ["", "### Captured Runtime Errors", ...problems.map((p) => `- ${p}`)] : []),
          ].join("\n"),
        });
      }

      expect(problems, `Unexpected browser/server errors:\n${problems.join("\n")}`).toEqual([]);
    },
    { auto: true },
  ],
});

export { expect };

export async function loginAndUnlock(page: Page, qaEnv: QAEnvHandle): Promise<void> {
  await page.goto(qaEnv.hubUrl, { waitUntil: "domcontentloaded" });

  await expect(page.getByRole("heading", { name: "Hydra" })).toBeVisible();
  await page.getByLabel("Owner Password").fill(qaEnv.password);
  await page.getByLabel("6-Digit TOTP Code").fill(generateTOTP(qaEnv.totpSecret));
  await page.getByRole("button", { name: "Sign In" }).click();

  // Wait for authenticated shell (desktop or mobile header).
  const unlockBtn = page.getByRole("button", {
    name: /^(Unlock Key|Unlocked|Unlock Signing Key|Signing Key Unlocked)$/i,
  });
  await expect(unlockBtn).toBeVisible();

  // Unlock signing key if not already unlocked via persisted IndexedDB key.
  const btnText = ((await unlockBtn.textContent()) ?? "").trim();
  const ariaLabel = ((await unlockBtn.getAttribute("aria-label")) ?? "").trim();
  const needsUnlock =
    /Unlock Key|Unlock Signing Key/i.test(btnText) || /Unlock Signing Key/i.test(ariaLabel);
  if (needsUnlock) {
    await unlockBtn.click();
    const dialog = page.getByRole("dialog", { name: "Unlock Control Signing Key" });
    await expect(dialog).toBeVisible();
    await dialog.getByPlaceholder("Vault Passphrase").fill(qaEnv.vaultPassphrase);
    await dialog.getByRole("button", { name: "Unlock", exact: true }).click();
    await expect(dialog).toBeHidden();
    await expect(
      page.getByRole("button", { name: /^(Unlocked|Signing Key Unlocked)$/i }),
    ).toBeVisible();
  }
}

export async function createAgySession(
  page: Page,
  projectPath: string,
  initialPrompt: string,
): Promise<void> {
  await page.getByRole("button", { name: "New Session" }).click();
  const dialog = page.getByRole("dialog", { name: "New Session" });
  await expect(dialog).toBeVisible();

  await dialog.getByLabel("CLI Agent").selectOption("agy");
  await dialog.locator("#hydra-project-path-input").fill(projectPath);
  await dialog.locator("textarea").fill(initialPrompt);
  await dialog.getByRole("button", { name: "Create Session" }).click();
  await expect(dialog).toBeHidden();
}

export async function sendChatTurn(page: Page, promptText: string): Promise<void> {
  const composer = page.locator("textarea").last();
  await expect(composer).toBeVisible();
  await composer.fill(promptText);
  const sendButton = page.locator('button[aria-label*="Send"], button[aria-label*="Queue"]').last();
  await expect(sendButton).toBeEnabled();
  await sendButton.click();
}

export async function waitForTurnIdle(page: Page): Promise<void> {
  await expect(page.getByRole("button", { name: /^(Stop|Abort)$/i })).toBeHidden();
}

export async function setMachineMode(page: Page, target: "readonly" | "control"): Promise<void> {
  const toReadOnlyBtn = page.getByRole("button", { name: "Switch machine to Read-Only mode" });
  const toControlBtn = page.getByRole("button", { name: "Switch machine to Control mode" });

  if (target === "readonly") {
    if (await toReadOnlyBtn.isVisible().catch(() => false)) {
      await toReadOnlyBtn.click();
    }
    await expect(toControlBtn).toBeVisible();
  } else {
    if (await toControlBtn.isVisible().catch(() => false)) {
      await toControlBtn.click();
    }
    await expect(toReadOnlyBtn).toBeVisible();
  }
}
