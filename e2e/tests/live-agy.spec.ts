import fs from "node:fs";
import path from "node:path";
import { archiveQAArtifacts } from "../src/qa-env.js";
import { expect, loginAndUnlock, setMachineMode, test, waitForTurnIdle } from "../src/fixtures.js";

test.describe("Layer B: Real Subscription Live Smoke (agy)", () => {
  test.skip(
    process.env.HYDRA_QA_MODE !== "live-agy",
    "Opt-in real-subscription smoke test; run with `pnpm --dir e2e test:live-agy`.",
  );

  test("runs real agy CLI at low thinking level, creates a file in disposable repo, verifies UI & Git Diff, and archives screenshot", async ({
    page,
    qaEnv,
  }) => {
    test.setTimeout(150_000);

    await loginAndUnlock(page, qaEnv);
    await setMachineMode(page, "control");
    await expect(page.getByText(qaEnv.machineName).first()).toBeVisible();

    // Open New Session modal and wait for real agy catalog to load.
    await page.getByRole("button", { name: "New Session" }).click();
    const dialog = page.getByRole("dialog", { name: "New Session" });
    await expect(dialog).toBeVisible();

    await dialog.getByLabel("CLI Agent").selectOption("agy");

    const modelSelect = dialog.getByLabel(/Model/i);
    await expect(modelSelect).toBeEnabled({ timeout: 25_000 });

    // Prefer a lightweight/fast model or low-thinking option to minimize subscription quota usage.
    const modelOptions = await modelSelect.locator("option").evaluateAll((opts) =>
      opts.map((o) => ({
        value: (o as HTMLOptionElement).value,
        label: (o.textContent ?? "").trim(),
      })),
    );
    const preferredModel =
      modelOptions.find((o) => /flash|lite/i.test(`${o.value} ${o.label}`)) ??
      modelOptions.find((o) => /low/i.test(`${o.value} ${o.label}`)) ??
      modelOptions.find((o) => /carbon/i.test(`${o.value} ${o.label}`));
    let chosenModel = "CLI Default";
    if (preferredModel?.value) {
      await modelSelect.selectOption(preferredModel.value);
      chosenModel = `${preferredModel.label} (${preferredModel.value})`;
    }

    const effortSelect = dialog.getByLabel("Reasoning Effort");
    let chosenEffort = "Default";
    if (await effortSelect.isEnabled().catch(() => false)) {
      const effortOptions = await effortSelect.locator("option").evaluateAll((opts) =>
        opts.map((o) => ({
          value: (o as HTMLOptionElement).value,
          label: (o.textContent ?? "").trim(),
        })),
      );
      const lowEffort = effortOptions.find((o) => /^low$/i.test(o.value) || /\blow\b/i.test(o.label));
      if (lowEffort?.value) {
        await effortSelect.selectOption(lowEffort.value);
        chosenEffort = lowEffort.label;
      }
    }

    await dialog.locator("#hydra-project-path-input").fill(qaEnv.repoDir);
    const livePrompt =
      'Create a file named qa_live_ok.txt in the current working directory with exact content "HYDRA_LIVE_AGY_OK" (no extra text), then reply with ONLY the exact token HYDRA_LIVE_AGY_OK.';
    await dialog.locator("textarea").fill(livePrompt);
    await dialog.getByRole("button", { name: "Create Session" }).click();
    await expect(dialog).toBeHidden({ timeout: 30_000 });

    // Approve tool permission card if agy asks for write confirmation in default permission mode.
    const deadline = Date.now() + 90_000;
    while (Date.now() < deadline) {
      const replyVisible = await page
        .locator("p, code, pre")
        .filter({ hasText: "HYDRA_LIVE_AGY_OK" })
        .nth(1)
        .isVisible()
        .catch(() => false);
      const stopHidden = await page
        .getByRole("button", { name: /^(Stop|Abort)$/i })
        .isHidden()
        .catch(() => true);
      if (replyVisible && stopHidden) {
        break;
      }
      const allowBtn = page.getByRole("button", { name: /Allow once/i }).first();
      if (await allowBtn.isVisible().catch(() => false)) {
        await allowBtn.click();
      }
      await page.waitForTimeout(500);
    }

    await waitForTurnIdle(page);
    await expect(page.getByText("HYDRA_LIVE_AGY_OK").nth(1)).toBeVisible({ timeout: 30_000 });

    // Verify real file creation on disk inside the disposable QA repo.
    const createdPath = path.join(qaEnv.repoDir, "qa_live_ok.txt");
    expect(fs.existsSync(createdPath), `Expected real agy to create ${createdPath}`).toBe(true);
    expect(fs.readFileSync(createdPath, "utf8").trim()).toBe("HYDRA_LIVE_AGY_OK");

    // Capture screenshot of the live agy chat view.
    fs.mkdirSync(qaEnv.artifactsDir, { recursive: true });
    const chatShot = path.join(qaEnv.artifactsDir, "live-agy-chat.png");
    await page.screenshot({ path: chatShot, fullPage: true });

    // Open File Tree + Git Diff to verify the real agy change surfaces in Hydra's read-only viewer.
    await page.getByRole("button", { name: "Toggle File Tree sidebar" }).click();
    await expect(page.getByRole("button", { name: "qa_live_ok.txt", exact: true })).toBeVisible();
    await page.getByRole("button", { name: "Open Git Diff tab" }).click();
    await expect(page.getByText("Loading git status and diff...")).toBeHidden({ timeout: 20_000 });
    await expect(page.getByText(/qa_live_ok\.txt/).nth(1)).toBeVisible();

    const diffShot = path.join(qaEnv.artifactsDir, "live-agy-diff.png");
    await page.screenshot({ path: diffShot, fullPage: true });

    archiveQAArtifacts(qaEnv, {
      status: "passed",
      summary: [
        "Real `agy` subscription live smoke PASSED.",
        `- **Model selected**: ${chosenModel}`,
        `- **Reasoning Effort**: ${chosenEffort}`,
        `- **Created File**: \`qa_live_ok.txt\` verified on disk & in File Tree / Git Diff`,
        `- **Screenshots**: \`live-agy-chat.png\`, \`live-agy-diff.png\``,
      ].join("\n"),
    });
  });
});
