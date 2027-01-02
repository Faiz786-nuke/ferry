// How to get to every page of the sample dashboard.
import { expect } from "@playwright/test";

export async function signIn(page) {
  await page.goto("/login");
  await page.getByRole("button", { name: "Continue to sign in" }).click();
  await expect(page.getByRole("heading", { name: "Projects", exact: true })).toBeVisible();
}

export async function open(page, name) {
  await page.getByRole("link", { name: "webshop", exact: true }).click();
  if (name) await page.getByRole("main").getByRole("link", { name, exact: true }).first().click();
}

export const pages = {
  login: async (page) => page.goto("/login"),
  projects: signIn,
  project: async (page) => { await signIn(page); await open(page); },
  canary: async (page) => { await signIn(page); await open(page, "orders-to-go"); },
  blocked: async (page) => { await signIn(page); await open(page, "blocked-move"); },
  ready: async (page) => { await signIn(page); await open(page, "ready-move"); },
  asked: async (page) => { await signIn(page); await open(page, "asked-move"); },
  observing: async (page) => { await signIn(page); await open(page, "moved"); },
  why: async (page) => { await signIn(page); await open(page, "went-back"); await page.getByRole("link", { name: "Decisions", exact: true }).click(); },
  "why-what-if": async (page) => { await pages.why(page); await page.getByLabel("Rise in failures that matters").fill("5"); await page.getByRole("button", { name: "Try these limits" }).click(); },
  performance: async (page) => { await signIn(page); await open(page, "moved"); await page.getByRole("link", { name: "Performance", exact: true }).click(); },
  "performance-empty": async (page) => { await signIn(page); await open(page, "draft-move"); await page.getByRole("link", { name: "Performance", exact: true }).click(); },
  differences: async (page) => { await signIn(page); await open(page, "blocked-move"); await page.getByRole("link", { name: "Differences", exact: true }).click(); },
  "differences-empty": async (page) => { await signIn(page); await open(page, "draft-move"); await page.getByRole("link", { name: "Differences", exact: true }).click(); },
  requests: async (page) => { await pages.canary(page); await page.getByRole("link", { name: "Requests", exact: true }).click(); await expect(page.getByRole("heading", { name: "What Ferry keeps" })).toBeVisible(); },
  "requests-empty": async (page) => { await signIn(page); await open(page, "draft-move"); await page.getByRole("link", { name: "Requests", exact: true }).click(); },
  request: async (page) => { await pages.requests(page); await page.getByRole("link", { name: "GET /orders/{id}", exact: true }).first().click(); await expect(page.getByRole("heading", { name: "Why it went there" })).toBeVisible(); },
  code: async (page) => { await pages.canary(page); await page.getByRole("link", { name: "Code", exact: true }).click(); await expect(page.getByRole("heading", { name: "The two codebases" })).toBeVisible(); },
  "code-empty": async (page) => { await signIn(page); await open(page, "draft-move"); await page.getByRole("link", { name: "Code", exact: true }).click(); },
  activity: async (page) => { await signIn(page); await open(page); await page.getByRole("link", { name: "Activity", exact: true }).click(); },
  people: async (page) => { await signIn(page); await open(page); await page.getByRole("link", { name: "People and tokens" }).click(); },
  "not-found": async (page) => { await signIn(page); await page.goto("/nothing-here"); },
};
