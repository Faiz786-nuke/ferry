import { defineConfig } from "@playwright/test";

export default defineConfig({
  timeout: 20_000,
  fullyParallel: true,
  workers: 4,
  reporter: "list",
  outputDir: "../results/ui",
  use: { baseURL: "http://127.0.0.1:4173", channel: process.env.PW_CHANNEL || undefined },
  webServer: { command: "go run ../uiserver", url: "http://127.0.0.1:4173/healthz", timeout: 60_000 },
});
