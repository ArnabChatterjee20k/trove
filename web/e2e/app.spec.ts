import { expect, type Page, test } from "@playwright/test";

async function login(page: Page) {
  await page.getByLabel("Password").fill("e2e-test-password");
  await page.getByRole("button", { name: "Log in" }).click();
  await expect(page.getByRole("heading", { name: "Accounts" })).toBeVisible();
}

test("log in, stay logged in after a reload, log out", async ({ page }) => {
  await page.goto("/");
  await page.getByLabel("Password").fill("wrong");
  await page.getByRole("button", { name: "Log in" }).click();
  await expect(page.getByRole("alert")).toHaveText("Wrong password.");

  await login(page);

  await page.reload();
  await page.getByRole("button", { name: "Log out" }).click();
  await expect(page.getByLabel("Password")).toBeVisible();
  await page.reload();
  await expect(page.getByLabel("Password")).toBeVisible();
});

test("connect a Google account and see its space", async ({ page }) => {
  await page.goto("/");
  await login(page);
  await page.getByRole("button", { name: "Connect a Google account" }).click();
  await expect(page.getByText("owner@example.com")).toBeVisible();
  await expect(page.getByText("15 GB free of 15 GB")).toBeVisible();
  expect(new URL(page.url()).search).toBe("");
});
