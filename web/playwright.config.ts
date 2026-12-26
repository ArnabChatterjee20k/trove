import { defineConfig } from "@playwright/test";

const address = "http://localhost:18080";

export default defineConfig({
  testDir: "e2e",
  forbidOnly: true,
  reporter: "line",
  use: { baseURL: address, timezoneId: "UTC", locale: "en-GB" },
  webServer: {
    command: "../bin/memorylane",
    env: { LISTEN: "127.0.0.1:18080" },
    url: `${address}/api/health`,
  },
});
