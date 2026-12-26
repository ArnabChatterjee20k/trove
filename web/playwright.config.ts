import { defineConfig } from "@playwright/test";

const address = "http://localhost:18080";

export default defineConfig({
  testDir: "e2e",
  forbidOnly: true,
  reporter: "line",
  use: { baseURL: address, timezoneId: "UTC", locale: "en-GB" },
  webServer: {
    command:
      "rm -rf test-results/data && mkdir -p test-results/data && ../bin/trove",
    env: {
      LISTEN: "127.0.0.1:18080",
      DATA_DIR: "test-results/data",
      TROVE_PASSWORD: "e2e-test-password",
    },
    url: `${address}/api/health`,
  },
});
