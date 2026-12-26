import { defineConfig } from "@playwright/test";

const address = "http://localhost:18080";
const google = "http://127.0.0.1:18081";

export default defineConfig({
  testDir: "e2e",
  forbidOnly: true,
  reporter: "line",
  use: { baseURL: address, timezoneId: "UTC", locale: "en-GB" },
  webServer: [
    { command: "../bin/fakegoogle", url: `${google}/health` },
    {
      command:
        "rm -rf test-results/data && mkdir -p test-results/data && ../bin/trove",
      env: {
        LISTEN: "127.0.0.1:18080",
        DATA_DIR: "test-results/data",
        TROVE_PASSWORD: "e2e-test-password",
        TROVE_KEY: "00".repeat(32),
        PUBLIC_URL: address,
        FAKE_GOOGLE_URL: google,
        GOOGLE_CLIENT_ID: "fake-client",
        GOOGLE_CLIENT_SECRET: "fake-client-secret",
      },
      url: `${address}/api/health`,
    },
  ],
});
