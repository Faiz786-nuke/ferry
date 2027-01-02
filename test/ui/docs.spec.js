// Takes the pictures of the guide from the sample dashboard: make docs-images
import { test } from "@playwright/test";
import { open, pages, signIn } from "./pages.js";

const dir = process.env.DOCS_IMAGES;
test.skip(!dir, "only for make docs-images");

const moved = (tab) => async (page) => { await signIn(page); await open(page, "moved"); if (tab) await page.getByRole("link", { name: tab, exact: true }).click(); };

// name: [how to get there, height, options]
const pictures = {
  "sign-in": [pages.login, 620, { width: 1000 }],
  project: [pages.project, 860],
  overview: [pages.canary, 1000],
  "overview-dark": [pages.canary, 1000, { scheme: "dark" }],
  "overview-phone": [pages.canary, 844, { width: 390 }],
  approve: [pages.ready, 720],
  observing: [moved(), 820],
  differences: [pages.differences, 780],
  decisions: [pages.why, 860],
  "other-limits": [pages["why-what-if"], 620],
  performance: [pages.performance, 1040, { width: 1680 }],
  requests: [pages.requests, 760],
  request: [pages.request, 760],
  code: [pages.code, 1100],
  activity: [pages.activity, 760],
  people: [pages.people, 700],
};

for (const [name, [go, height, o = {}]] of Object.entries(pictures)) {
  test(name, async ({ page }) => {
    await page.setViewportSize({ width: o.width || 1440, height });
    await page.emulateMedia({ colorScheme: o.scheme || "light", reducedMotion: "reduce" });
    await go(page);
    await page.evaluate(() => document.fonts.ready);
    await page.waitForTimeout(1500); // the live figures arrive
    await page.screenshot({ path: `${dir}/${name}.png` });
  });
}
