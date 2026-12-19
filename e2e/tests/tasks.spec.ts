import { spawnSync } from "node:child_process";
import { expect, loginAndUnlock, setMachineMode, test } from "../src/fixtures.js";

test.describe("Suite 5: Task Hub Live Events & Needs You Approval Flow", () => {
  test("pushes CLI-created task live to Workflow view, resolves Needs You approval via signed RPC, and creates task via UI modal", async ({
    page,
    qaEnv,
  }) => {
    await loginAndUnlock(page, qaEnv);
    await setMachineMode(page, "control");

    // Open Workflow (Task Hub) view.
    await page.getByRole("button", { name: "Workflow" }).first().click();
    await expect(page.getByTestId("tasks-main-pane")).toBeVisible();

    // Create a task through the isolated QA hydra CLI; qa-worker-bot has approval.on_start=true
    // so TaskHub emits live WS events AND opens a real Needs You approval ask.
    const cliTitle = "QA_CLI_LIVE_APPROVAL_TASK";
    const res = spawnSync(
      qaEnv.hydraBin,
      [
        "--sock",
        qaEnv.controlSockPath,
        "task",
        "create",
        "--type",
        "qa.check",
        "--title",
        cliTitle,
        "--bot",
        "qa-worker-bot",
      ],
      { encoding: "utf8" },
    );
    expect(res.status, `hydra task create failed: ${res.stdout}\n${res.stderr}`).toBe(0);

    // Task must appear in real time without manual reload.
    await expect(page.getByText(cliTitle).first()).toBeVisible();

    // Needs You banner must appear live with the approval ask, and Approve must resolve it via signed RPC.
    await expect(page.getByText(/Needs You \(1\)/)).toBeVisible();
    await expect(page.getByText(`Approve starting task "${cliTitle}"`)).toBeVisible();

    const approveBtn = page.getByRole("button", { name: "Approve", exact: true }).first();
    await expect(approveBtn).toBeVisible();
    await approveBtn.click();

    // After approval, the Needs You approval ask must disappear.
    await expect(page.getByText(`Approve starting task "${cliTitle}"`)).toBeHidden();

    // Also test creating a task directly from the Workflow UI New Task modal.
    await page.getByRole("button", { name: "New Task" }).click();
    const modal = page.getByRole("dialog", { name: "New Task" });
    await expect(modal).toBeVisible();

    const uiTitle = "QA_UI_MODAL_TASK";
    await modal.getByPlaceholder("Short, clear task title...").fill(uiTitle);
    await modal.getByRole("button", { name: "Create Task" }).click();
    await expect(modal).toBeHidden();

    await expect(page.getByText(uiTitle).first()).toBeVisible();
  });
});
