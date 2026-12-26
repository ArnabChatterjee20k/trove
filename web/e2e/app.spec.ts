import { readFile } from "node:fs/promises";
import { expect, type Page, test } from "@playwright/test";

// The tests share one server, so they run in order: later ones need the account.
test.describe.configure({ mode: "serial" });

async function login(page: Page) {
  await page.goto("/");
  await page.getByLabel("Password").fill("e2e-test-password");
  await page.getByRole("button", { name: "Log in" }).click();
  await expect(page.getByRole("button", { name: "Log out" })).toBeVisible();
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
  await login(page);
  await page.getByRole("link", { name: "Connect one" }).click();
  await page.getByRole("button", { name: "Connect a Google account" }).click();
  await expect(page.getByText("owner@example.com")).toBeVisible();
  await expect(page.getByText("15 GB free of 15 GB")).toBeVisible();
  expect(new URL(page.url()).search).toBe("");
});

test("browse folders and download a file", async ({ page }) => {
  await login(page);
  await expect(page.getByRole("link", { name: "Budget" })).toHaveAttribute(
    "href",
    "https://docs.google.com/document/d/budget/edit",
  );
  await page.getByRole("link", { name: "Trip to Goa" }).click();
  const file = page.getByRole("link", { name: "packing list.txt" });
  const [download] = await Promise.all([
    page.waitForEvent("download"),
    file.click(),
  ]);
  expect(download.suggestedFilename()).toBe("packing list.txt");
  expect(await readFile(await download.path(), "utf8")).toBe(
    "sunscreen and a hat\n",
  );

  await page.goBack();
  await expect(page.getByRole("link", { name: "notes.txt" })).toBeVisible();
  await page.goForward();
  await page.reload();
  await expect(file).toBeVisible();
  await page.goBack();
  await expect(page.getByRole("link", { name: "notes.txt" })).toBeVisible();
});
