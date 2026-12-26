import { expect, test } from "@playwright/test";

test("the app opens and talks to its server", async ({ page }) => {
  const problems: string[] = [];
  page.on("console", (message) => {
    if (message.type() === "error") problems.push(message.text());
  });
  await page.goto("/");
  await expect(page.getByRole("heading", { name: "Memorylane" })).toBeVisible();
  await expect(page.getByRole("status")).toContainText("server is running");
  expect(problems).toEqual([]);
});
