import { expect, test } from "@playwright/test";

test("log in, stay logged in after a reload, log out", async ({ page }) => {
  await page.goto("/");
  await page.getByLabel("Password").fill("wrong");
  await page.getByRole("button", { name: "Log in" }).click();
  await expect(page.getByRole("alert")).toHaveText("Wrong password.");

  await page.getByLabel("Password").fill("e2e-test-password");
  await page.getByRole("button", { name: "Log in" }).click();
  await expect(page.getByText("You're logged in")).toBeVisible();

  await page.reload();
  await page.getByRole("button", { name: "Log out" }).click();
  await expect(page.getByLabel("Password")).toBeVisible();
  await page.reload();
  await expect(page.getByLabel("Password")).toBeVisible();
});
