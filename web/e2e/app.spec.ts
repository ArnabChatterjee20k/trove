import { mkdir, readFile, writeFile } from "node:fs/promises";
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

test("see files as pictures, also after a reload", async ({ page }) => {
  await login(page);
  await page.getByRole("link", { name: "Trip to Goa" }).click();
  await page.getByRole("button", { name: "Show pictures" }).click();
  const picture = page.getByRole("listitem").filter({ hasText: "beach 1" });
  const width = () =>
    picture
      .locator("img")
      .evaluate((img: HTMLImageElement) => img.naturalWidth);
  await expect.poll(width).toBe(220);
  await page.reload();
  await expect.poll(width).toBe(220);
  await expect(picture.locator("img")).toHaveAttribute("src", /\?v=2020-/);
  await page.getByRole("button", { name: "Show list" }).click();
  await expect(picture.locator("img")).toHaveCount(0);
});

test("look at a picture and a text file", async ({ page }) => {
  await login(page);
  const [tab] = await Promise.all([
    page.waitForEvent("popup"),
    page.getByRole("link", { name: "recipe.txt" }).click(),
  ]);
  await expect(tab.getByText("bread and jam")).toBeVisible();
  await tab.close();

  await page.getByRole("link", { name: "Trip to Goa" }).click();
  await page.getByRole("link", { name: "beach 1.png" }).click();
  const viewer = page.getByRole("dialog", { name: "beach 1.png" });
  await expect
    .poll(() =>
      viewer.locator("img").evaluate((i: HTMLImageElement) => i.naturalWidth),
    )
    .toBe(220);
  const [download] = await Promise.all([
    page.waitForEvent("download"),
    viewer.getByRole("link", { name: "Download" }).click(),
  ]);
  expect(download.suggestedFilename()).toBe("beach 1.png");
  await viewer.getByRole("button", { name: "Close" }).click();
  await expect(viewer).toBeHidden();
});

test("get an older version back", async ({ page }) => {
  await login(page);
  await page.getByRole("button", { name: "Change notes.txt" }).click();
  await page.getByRole("button", { name: "Older versions" }).click();
  const [download] = await Promise.all([
    page.waitForEvent("download"),
    page.locator(".versions a").click(),
  ]);
  expect(await readFile(await download.path(), "utf8")).toBe(
    "remember the bread\n",
  );
});

test("download a folder", async ({ page }) => {
  await login(page);
  await page.getByRole("button", { name: "Change Trip to Goa" }).click();
  const [download] = await Promise.all([
    page.waitForEvent("download"),
    page.getByRole("link", { name: "Download as ZIP" }).click(),
  ]);
  expect(download.suggestedFilename()).toBe("Trip to Goa.zip");
  const zip = await readFile(await download.path());
  expect(zip.includes("sunscreen and a hat\n")).toBe(true);
});

test("closing a picture stops loading it", async ({ page }) => {
  await login(page);
  await page.getByRole("link", { name: "Trip to Goa" }).click();
  await page.route("**/preview?*", () => {}); // never answers
  await Promise.all([
    page.waitForRequest("**/preview?*"),
    page.getByRole("link", { name: "beach 1.png" }).click(),
  ]);
  await Promise.all([
    page.waitForEvent("requestfailed", { timeout: 5000 }),
    page.getByRole("dialog").getByRole("button", { name: "Close" }).click(),
  ]);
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

test("upload a file of several pieces while browsing", async ({ page }) => {
  await login(page);
  const content = Buffer.alloc(9 * 1024 * 1024 + 5, "a wave on the beach ");
  await page.getByLabel("Upload files").setInputFiles([
    { name: "beach.mp4", mimeType: "video/mp4", buffer: content },
    { name: "empty.txt", mimeType: "text/plain", buffer: Buffer.alloc(0) },
  ]);
  await page.getByRole("link", { name: "Trip to Goa" }).click();
  const list = page.getByRole("region", { name: "Uploads" });
  await expect(list.getByText("Uploaded", { exact: true })).toHaveCount(2);

  await page.getByRole("link", { name: "All files" }).click();
  await page.getByRole("link", { name: "beach.mp4" }).click();
  const viewer = page.getByRole("dialog", { name: "beach.mp4" });
  await expect(viewer.getByRole("alert")).toBeVisible(); // it is no real video
  const [download] = await Promise.all([
    page.waitForEvent("download"),
    viewer.getByRole("link", { name: "Download" }).click(),
  ]);
  expect(content.equals(await readFile(await download.path()))).toBe(true);
});

test("a file is listed even if the last answer was lost", async ({ page }) => {
  await login(page);
  await page.route(
    "**/api/uploads/*",
    async (route) => {
      await route.fetch();
      await route.abort();
    },
    { times: 1 },
  );
  await page.getByLabel("Upload files").setInputFiles({
    name: "lost.txt",
    mimeType: "text/plain",
    buffer: Buffer.from("not lost"),
  });
  await expect(page.getByText("Uploaded", { exact: true })).toBeVisible();
  await expect(page.getByRole("link", { name: "lost.txt" })).toBeVisible();
});

test("search in every folder and open a result", async ({ page }) => {
  await login(page);
  const words = page.getByRole("searchbox");
  await words.fill("GOA/50%");
  await words.press("Enter");
  await expect(page.getByText("Nothing has this name.")).toBeVisible();
  await words.fill("list packing");
  await words.press("Enter");
  await expect(page.getByText("in Trip to Goa")).toBeVisible();
  await page.reload();
  await expect(page.getByRole("link", { name: "packing list" })).toBeVisible();

  await words.fill("goa");
  await words.press("Enter");
  await page.getByRole("link", { name: "Trip to Goa" }).click();
  await expect(page.getByText("in Trip to Goa")).toBeHidden();
  await expect(page.getByRole("link", { name: "packing list" })).toBeVisible();
  await page.goBack();
  await expect(words).toHaveValue("goa");
});

test("odd searches survive a reload", async ({ page }) => {
  await login(page);
  const words = page.getByRole("searchbox");
  for (const odd of ["index.html", "..", "a/../b", "50%&q=x#y"]) {
    await words.fill(odd);
    await words.press("Enter");
    await expect(page.getByText(`Results for “${odd}”`)).toBeVisible();
    await page.reload();
    await expect(words).toHaveValue(odd);
  }
  await page.goto("/folder/%FF/%FF");
  await expect(page.getByRole("alert")).toBeVisible();
});

test("old results don't show under a new search", async ({ page }) => {
  await login(page);
  const words = page.getByRole("searchbox");
  const notes = page.getByRole("link", { name: "notes.txt" });
  await words.fill("notes");
  await words.press("Enter");
  await expect(notes).toBeVisible();
  await page.route("**/api/search*", () => {}); // never answers
  await words.fill("budget");
  await words.press("Enter");
  await expect(page.getByText("Results for “budget”")).toBeVisible();
  await expect(notes).toBeHidden();
});

test("a second account joins the same list", async ({ page }) => {
  await login(page);
  await page.getByRole("link", { name: "Accounts" }).click();
  await page.getByRole("button", { name: "Connect a Google account" }).click();
  await expect(page.getByText("100 GB free of 100 GB")).toBeVisible();
  await page.getByRole("link", { name: "Files" }).click();
  await expect(page.getByRole("link", { name: "tax 2025.pdf" })).toBeVisible();
  await expect(page.getByRole("link", { name: "notes.txt" })).toBeVisible();

  const row = page.getByRole("listitem").filter({ hasText: "here.txt" });
  const file = {
    name: "here.txt",
    mimeType: "text/plain",
    buffer: Buffer.from("x"),
  };
  await page.getByLabel("Account").selectOption("to owner@example.com");
  await page.getByLabel("Upload files").setInputFiles(file);
  await expect(row.getByText("owner@example.com")).toBeVisible();
  await page.getByLabel("Account").selectOption({ index: 0 });
  await page
    .getByLabel("Upload files")
    .setInputFiles({ ...file, name: "roomy here.txt" });
  await expect(
    row.filter({ hasText: "roomy" }).getByText("second@example.com"),
  ).toBeVisible();
});

test("make a folder and upload a folder twice", async ({ page }, info) => {
  const from = info.outputPath("Photos");
  await mkdir(`${from}/2025`, { recursive: true });
  await writeFile(`${from}/cover.jpg`, "cover");
  await writeFile(`${from}/2025/beach.jpg`, "beach");

  await login(page);
  page.on("dialog", (dialog) => dialog.accept("Family"));
  await page.getByRole("button", { name: "New folder" }).click();
  await expect(page.getByText("This folder is empty.")).toBeVisible();
  await page.getByLabel("Upload folder").setInputFiles(from);
  await expect(page.getByText("2 uploaded")).toBeVisible();
  await page.getByRole("link", { name: "Photos", exact: true }).click();
  await expect(page.getByRole("link", { name: "cover.jpg" })).toBeVisible();
  await page.getByRole("link", { name: "2025" }).click();
  await expect(page.getByRole("link", { name: "beach.jpg" })).toBeVisible();

  await page.getByRole("link", { name: "Family" }).click();
  await page.getByRole("button", { name: "Close" }).click();
  await page.getByLabel("Upload folder").setInputFiles(from);
  await expect(page.getByText("0 uploaded, 2 already there")).toBeVisible();
  await expect(page.getByRole("link", { name: "Photos" })).toHaveCount(1);
});

test("rename, move, trash and restore a file", async ({ page }) => {
  await login(page);
  const row = (name: string) => page.getByRole("link", { name });
  await page.getByRole("button", { name: "Change notes.txt" }).click();
  await page.getByLabel("Name", { exact: true }).fill("shopping.txt");
  await page.getByRole("button", { name: "Rename" }).click();
  await expect(row("shopping.txt")).toBeVisible();
  await expect(row("notes.txt")).toBeHidden();

  await page.getByRole("button", { name: "Change shopping.txt" }).click();
  await page.getByRole("button", { name: "Move to another folder" }).click();
  await row("Trip to Goa").click();
  await page.getByRole("button", { name: "Move here" }).click();
  await expect(row("shopping.txt")).toBeVisible();
  await expect(page.getByRole("button", { name: "Move here" })).toBeHidden();

  await page.getByRole("button", { name: "Change shopping.txt" }).click();
  await page.getByRole("button", { name: "Move to trash" }).click();
  await expect(row("packing list.txt")).toBeVisible();
  await expect(row("shopping.txt")).toBeHidden();

  await page.getByRole("link", { name: "Trash" }).click();
  await page.getByRole("button", { name: "Restore shopping.txt" }).click();
  await expect(page.getByText("The trash is empty.")).toBeVisible();
  await page.getByRole("link", { name: "Files", exact: true }).click();
  await row("Trip to Goa").click();
  await expect(row("shopping.txt")).toBeVisible();
});

test("keep a second copy of a folder", async ({ page }) => {
  await login(page);
  await page.getByRole("button", { name: "Change Family" }).click();
  await page.getByRole("button", { name: "Keep a second copy" }).click();
  await page
    .getByRole("button", { name: /^Copy to (owner|second)@example\.com$/ })
    .click();
  await page
    .getByRole("dialog")
    .getByRole("link", { name: "Accounts" })
    .click();
  await expect(page.getByText(/^Complete on /)).toBeVisible();
  await expect(page.getByText(/Family/)).toBeVisible();

  await page.getByRole("link", { name: "Files", exact: true }).click();
  await page.getByRole("link", { name: /^Copies from / }).click();
  await page.getByRole("link", { name: "Family" }).click();
  await page.getByRole("link", { name: "Photos" }).click();
  await expect(page.getByRole("link", { name: "cover.jpg" })).toBeVisible();

  page.on("dialog", (dialog) => dialog.accept());
  await page.getByRole("link", { name: "Accounts" }).click();
  await page.getByRole("button", { name: "Stop copying" }).click();
  await expect(page.getByText("Second copies")).toBeHidden();
});

test("second copies stay up to date on the page", async ({ page }) => {
  await login(page);
  const keep = async () => {
    await page.getByRole("button", { name: "Change Family" }).click();
    await page.getByRole("button", { name: "Keep a second copy" }).click();
  };
  await keep();
  await page.getByRole("button", { name: /^Copy to / }).click();
  await expect(page.getByText("Trove is making the copy")).toBeVisible();
  await page.getByRole("button", { name: "Close" }).click();
  await keep();
  await expect(page.getByText(/ has a copy\.$/)).toBeVisible();
  await page.getByRole("button", { name: "Close" }).click();

  // One failed request doesn't freeze the page.
  await page.route("**/api/copies", (route) => route.abort(), { times: 1 });
  await page.getByRole("link", { name: "Accounts" }).click();
  await expect(page.getByRole("alert")).toBeVisible();
  await expect(page.getByText(/^Complete on /)).toBeVisible();
  await expect(page.getByRole("alert")).toBeHidden();

  page.on("dialog", (dialog) => dialog.accept());
  await page
    .getByRole("listitem")
    .filter({ hasText: /^second@example\.com/ })
    .getByRole("button", { name: "Disconnect" })
    .click();
  await expect(page.getByText("Second copies")).toBeHidden();
});
