import { test, expect } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";

const widths = { phone: 360, tablet: 768, desktop: 1440, wide: 1920 };
const shots = process.env.SHOTS;

async function signIn(page) {
  await page.goto("/login");
  await page.getByRole("button", { name: "Continue to sign in" }).click();
  await expect(page.getByRole("heading", { name: "Projects", exact: true })).toBeVisible();
}

async function open(page, name) {
  await page.getByRole("link", { name: "webshop", exact: true }).click();
  if (name) await page.getByRole("main").getByRole("link", { name, exact: true }).first().click();
}

const pages = {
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

for (const [name, go] of Object.entries(pages)) {
  for (const scheme of ["light", "dark"]) {
    test(`${name} is accessible in ${scheme}`, async ({ page }) => {
      test.slow(); // every panel is checked too, which takes a while on a small computer
      await page.emulateMedia({ colorScheme: scheme });
      await go(page);
      const check = async (what) => {
        await page.waitForTimeout(300); // panels fade in
        const { violations } = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa", "best-practice"]).analyze();
        expect(violations.map((v) => `${what}: ${v.id}: ${v.nodes.map((n) => n.target).join(" ")}`)).toEqual([]);
      };
      await check("page");
      const count = await page.locator("details > summary").count();
      for (let i = 0; i < count; i++) {
        await page.locator("details > summary").nth(i).click();
        await check(`panel ${i}`);
        await page.keyboard.press("Escape");
      }
    });
  }
  for (const [device, width] of Object.entries(widths)) {
    test(`${name} fits a ${device}`, async ({ page }) => {
      const errors = [];
      page.on("console", (m) => m.type() === "error" && !m.text().includes("404") && errors.push(m.text()));
      await page.setViewportSize({ width, height: 900 });
      await go(page);
      await page.evaluate(() => document.fonts.ready);
      const wide = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
      expect(wide, "page scrolls sideways").toBeLessThanOrEqual(0);
      for (const b of await page.locator("button:visible, summary:visible, select:visible, a.button:visible, .tabs a:visible, .sidebar a:visible, .segments:visible").all()) {
        expect((await b.boundingBox()).height, "touch target height").toBeGreaterThanOrEqual(device === "phone" ? 44 : 32);
      }
      expect(errors).toEqual([]);
      if (shots) await page.screenshot({ path: `${shots}/${name}-${device}.png`, fullPage: true });
    });
  }
}

test("other limits can be tried without JavaScript", async ({ browser }) => {
  const page = await (await browser.newContext({ javaScriptEnabled: false })).newPage();
  await pages.why(page);
  await expect(page.getByRole("heading", { name: /^Ferry went back to the old service at/ })).toBeVisible();
  const rows = await page.getByRole("row").count();
  await page.getByLabel("Rise in failures that matters").fill("5");
  await page.getByRole("button", { name: "Try these limits" }).click();
  await expect(page.getByRole("heading", { name: /^With these limits, Ferry would have waited at/ })).toBeVisible();
  await expect(page.getByLabel("Rise in failures that matters")).toHaveValue("5");
  expect(await page.getByRole("row").count()).toBe(rows);
  await page.getByRole("link", { name: "Use the migration's own limits" }).click();
  await expect(page.getByRole("heading", { name: /^Ferry went back/ })).toBeVisible();
  await page.goto(page.url().split("?")[0] + "?max_latency_ratio=0.5&max_errors_percent=x");
  await expect(page.getByRole("alert")).toContainText("must be a number");
  await expect(page.getByRole("alert")).toContainText("between 1 and 100");
  await page.context().close();
});

test("performance before and after can be read and downloaded without JavaScript", async ({ browser }) => {
  const page = await (await browser.newContext({ javaScriptEnabled: false })).newPage();
  await pages.performance(page);
  await expect(page.getByRole("heading", { name: /^Typical requests are \d+% faster/ })).toBeVisible();
  const table = page.getByRole("region", { name: "Table of response times" });
  await expect(table.getByRole("row", { name: /Typical request/ })).toContainText("ms");
  await expect(page.getByRole("region", { name: "Table of routes" }).getByRole("row")).toHaveCount(4);
  const [download] = await Promise.all([page.waitForEvent("download"), page.getByRole("link", { name: "Download report" }).click()]);
  expect(download.suggestedFilename()).toBe("moved-performance.md");
  const text = await (await download.createReadStream()).setEncoding("utf8").toArray();
  expect(text.join("")).toContain("# Performance of moved");
  await page.context().close();
});

test("a phone shows before, after and change without scrolling sideways", async ({ page }) => {
  await page.setViewportSize({ width: 360, height: 800 });
  await pages.performance(page);
  for (const name of ["Table of response times", "Table of routes"]) {
    const table = page.getByRole("region", { name });
    expect(await table.evaluate((e) => e.scrollWidth - e.clientWidth), name).toBeLessThanOrEqual(0);
  }
});

test("the overview shows the rollback guard and leads to the reports", async ({ page }) => {
  await signIn(page);
  await open(page, "orders-to-go");
  await expect(page.locator("#guard")).toContainText("of the evidence it takes to go back");
  await page.getByRole("link", { name: "Full performance report" }).click();
  await expect(page.locator(".tabs [aria-current]")).toHaveText("Performance");
  await expect(page.getByRole("heading", { name: /^So far: / })).toBeVisible();
  await page.getByRole("link", { name: "Decisions", exact: true }).click();
  await expect(page.getByRole("heading", { name: "Try other limits" })).toBeVisible();
});

test("the whole flow works with only a keyboard", async ({ page }) => {
  await signIn(page);
  await open(page, "draft-move");
  await page.keyboard.press("Tab");
  await expect(page.getByRole("link", { name: "Skip to content" })).toBeFocused();
  const start = page.locator("summary", { hasText: "Start comparing" });
  for (let i = 0; i < 50 && !(await start.evaluate((e) => e === document.activeElement)); i++) await page.keyboard.press("Tab");
  await expect(start).toBeFocused();
  const outline = await start.evaluate((e) => getComputedStyle(e).outlineStyle);
  expect(outline, "focus must be visible").not.toBe("none");
  await page.keyboard.press("Enter");
  await page.keyboard.press("Tab");
  await page.keyboard.type("keyboard test");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("status")).toContainText("Comparing");
  await expect(page.locator("#history")).toContainText("keyboard test");
});

test("a bad configuration explains itself and keeps the input", async ({ page }) => {
  await signIn(page);
  await open(page);
  await page.locator("summary", { hasText: "New migration" }).click();
  await page.getByLabel("Name").fill("bad");
  await page.getByRole("radio", { name: "JSON", exact: true }).check();
  await page.getByLabel("Configuration (JSON)").fill('{"legacy":{"url":"http://169.254.169.254"}}');
  await page.getByRole("button", { name: "Create migration" }).click();
  await expect(page.getByRole("alert").first()).toContainText("legacy.url");
  await expect(page.getByLabel("Name")).toHaveValue("bad");
});

test("live updates don't disturb someone who is typing", async ({ page }) => {
  await signIn(page);
  await open(page, "orders-to-go");
  await page.locator("summary", { hasText: "Roll back" }).click();
  const reason = page.locator("#reason-rollback");
  await reason.fill("half a sentence");
  await page.waitForTimeout(4500);
  await expect(reason).toHaveValue("half a sentence");
  await expect(reason).toBeFocused();
});

test("people are told when the numbers are old", async ({ page, context }) => {
  await signIn(page);
  await open(page, "orders-to-go");
  await context.setOffline(true);
  await expect(page.locator("#stale")).toBeVisible({ timeout: 6000 });
  await context.setOffline(false);
  await expect(page.locator("#stale")).toBeHidden({ timeout: 6000 });
});

test("pages work without JavaScript", async ({ browser }) => {
  const page = await (await browser.newContext({ javaScriptEnabled: false })).newPage();
  await signIn(page);
  await open(page, "ready-move");
  await expect(page.getByText("Approve the database switch").first()).toBeVisible();
});

test("an action happens in place and is confirmed", async ({ page }) => {
  await signIn(page);
  await open(page, "ready-move");
  await page.locator("summary", { hasText: "Pause" }).click();
  await page.keyboard.press("Escape");
  await expect(page.locator("summary", { hasText: "Pause" })).toBeFocused();
  await page.locator("summary", { hasText: "Pause" }).click();
  await page.getByRole("button", { name: "Pause" }).last().click();
  await expect(page.locator("#toasts")).toContainText("Migration paused");
  await expect(page.getByRole("status")).toContainText("(paused)");
  await page.locator("summary", { hasText: "Resume" }).click();
  await page.locator("form.act").getByRole("button", { name: "Resume" }).click();
  await expect(page.getByRole("status")).not.toContainText("(paused)");
});

test("the guided form writes the configuration", async ({ page }) => {
  await signIn(page);
  await open(page);
  await page.locator("summary", { hasText: "New migration" }).click();
  await page.getByLabel("Name").fill("guided-move");
  await page.getByLabel("Old service address").fill("http://orders-a:3000");
  await page.getByLabel("New service address").fill("http://orders-b:8080");
  await page.getByRole("button", { name: "Add route" }).click();
  await page.getByLabel("Method of route 2").selectOption("POST");
  await page.getByLabel("Path of route 2").fill("/orders");
  await page.getByText("Keep all other requests").click();
  await page.getByRole("radio", { name: "JSON", exact: true }).check();
  const spec = JSON.parse(await page.getByLabel("Configuration (JSON)").inputValue());
  expect(spec).toEqual({ legacy: { url: "http://orders-a:3000" }, candidate: { url: "http://orders-b:8080" }, unlisted_stay_on_old: true,
    routes: [{ method: "GET", path: "/orders/{id}", read_only: true }, { method: "POST", path: "/orders", read_only: false }] });
  await page.getByRole("button", { name: "Create migration" }).click();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("guided-move");
});

test("migrations can be filtered and found", async ({ page }) => {
  await signIn(page);
  await open(page);
  await page.getByRole("radio", { name: "Done", exact: true }).check();
  await expect(page.locator(".migration:visible")).toHaveCount(1);
  await page.getByLabel("Find a migration").fill("blocked");
  await expect(page.locator("#nothing")).toBeVisible();
  await page.getByRole("radio", { name: "All", exact: true }).check();
  await page.getByLabel("Find a migration").fill("BLOCKED");
  await expect(page.locator(".migration:visible")).toHaveCount(1);
});

test("the chart shows both services at the pointer", async ({ page }) => {
  await signIn(page);
  await open(page, "orders-to-go");
  await page.locator("#chart").hover();
  await expect(page.locator(".tip")).toContainText("Old service");
  await expect(page.locator(".tip")).toContainText("New service");
  await page.getByRole("radio", { name: "Response time", exact: true }).check();
  await page.locator("#chart").focus();
  await page.keyboard.press("ArrowLeft");
  await expect(page.locator(".tip")).toContainText("ms");
});

test("a chosen theme stays", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "light" });
  await signIn(page);
  await page.locator(".account summary").click();
  await page.getByRole("radio", { name: "Dark", exact: true }).check();
  await page.reload();
  expect(await page.evaluate(() => getComputedStyle(document.body).backgroundColor)).toBe("rgb(13, 17, 23)");
});

test("requests queue in front of Ferry during a database switch", async ({ page }) => {
  await signIn(page);
  await open(page, "ready-move");
  await page.route("**/m/*", async (route) => {
    const response = await route.fetch();
    await route.fulfill({ response, body: (await response.text()).replace('data-mode="split"', 'data-mode="hold"') });
  });
  // Counts drawn pixels on both sides of Ferry.
  const drawn = () => page.locator(".flow canvas").evaluate((c) => {
    const count = (x, w) => c.getContext("2d").getImageData(x * c.width, 0, w * c.width, c.height).data.filter((v, i) => i % 4 === 3 && v > 99).length;
    return { before: count(0, .37), after: count(.47, .5) };
  });
  expect((await drawn()).after).toBeGreaterThan(0);
  await expect.poll(async () => (await drawn()).after, { timeout: 12000 }).toBe(0);
  expect((await drawn()).before).toBeGreaterThan(100);
  if (shots) await page.screenshot({ path: `${shots}/hold.png` });
  await page.unrouteAll({ behavior: "ignoreErrors" });
});

test("the traffic changes color with the theme", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "light" });
  await signIn(page);
  await open(page, "orders-to-go");
  // The average brightness of the solid pixels before Ferry: dark ink in light mode, light in dark mode.
  const brightness = () => page.locator(".flow canvas").evaluate((c) => {
    const d = c.getContext("2d").getImageData(0, 0, c.width * .37, c.height).data;
    let sum = 0, n = 0;
    for (let i = 0; i < d.length; i += 4) if (d[i + 3] > 240) { sum += d[i]; n++; }
    return n ? sum / n : -1;
  });
  await expect.poll(async () => { const b = await brightness(); return b >= 0 && b < 80; }).toBe(true);
  await page.locator(".account summary").click();
  await page.getByRole("radio", { name: "Dark", exact: true }).check();
  await expect.poll(brightness).toBeGreaterThan(200);
});

test("the page fills a wide screen, with the navigation at the left", async ({ page }) => {
  await page.setViewportSize({ width: 1920, height: 1000 });
  await signIn(page);
  await open(page, "orders-to-go");
  const nav = await page.locator(".sidebar").boundingBox(), channel = await page.locator(".channel").boundingBox(), side = await page.locator(".side").boundingBox();
  expect(nav.x).toBe(0);
  expect(channel.x - (nav.x + nav.width)).toBeLessThanOrEqual(24);
  expect(1920 - (channel.x + channel.width)).toBeLessThanOrEqual(24);
  expect(1920 - (side.x + side.width)).toBeLessThanOrEqual(24);
  await expect(page.locator(".sidebar [aria-current]")).toContainText("orders-to-go");
  await page.locator(".sidebar").getByRole("link", { name: /^moved/ }).click();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("moved");
});

test("the overview says what the next step waits for", async ({ page }) => {
  await signIn(page);
  await open(page, "orders-to-go");
  await expect(page.locator("#needs")).toContainText(/About \d+ min/);
  await expect(page.locator("#needs")).toContainText("Time at this share");
  await page.locator(".sidebar").getByRole("link", { name: /^ready-move/ }).click();
  await expect(page.locator("#needs")).toContainText("Someone else approves it");
});

test("a requested switch says who has to act", async ({ page }) => {
  await pages.asked(page);
  const note = page.locator("#approval");
  await expect(note).toContainText("You requested the database switch. Someone else has to approve it.");
  await expect(note.getByRole("listitem")).toHaveText(["robin@example.com"]);
  await expect(page.locator("#actions")).not.toContainText("Approve the database switch");
  await page.getByRole("link", { name: "Performance", exact: true }).click();
  await expect(note).toContainText("Someone else has to approve it");
  await pages.ready(page);
  await expect(note).toContainText("sam@example.com requested the database switch, and you can approve it.");
  await pages.canary(page);
  await expect(note).toBeEmpty();
});

test("differences are grouped by route and never show a value", async ({ page }) => {
  await pages.differences(page);
  await expect(page.getByRole("heading", { name: "57 of 9,400 answers differ" })).toBeVisible();
  const table = page.getByRole("region", { name: "Differences of GET /orders/{id}" });
  await expect(table.getByRole("row")).toHaveCount(4);
  await expect(table.getByRole("row", { name: /items\.\*\.price differs/ })).toContainText("41");
  await expect(page.locator("#answers")).toContainText("3,100 compared, all match");
});

test("a request can be found by the ID of its trace and followed to its cause", async ({ browser }) => {
  const page = await (await browser.newContext({ javaScriptEnabled: false })).newPage();
  await pages.requests(page);
  await page.getByRole("link", { name: /^Problems/ }).click();
  await expect(page.locator("#requests tbody tr")).toHaveCount(3);
  await page.getByLabel("Request ID or trace ID").fill("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01");
  await page.getByRole("button", { name: "Find" }).click();
  await expect(page.getByRole("heading", { name: "The new service failed, and the user got the old one's answer" })).toBeVisible();
  await expect(page.locator(".way li")).toHaveCount(2);
  await expect(page.locator(".chain")).toContainText("ferry-worker");
  await page.goto(page.url().replace(/[^/]+$/, "not-a-kept-one"));
  await expect(page.getByRole("main")).toContainText("The log of ferry-proxy has a line for every request");
});

test("the code of both services is next to each other", async ({ page }) => {
  await pages.code(page);
  const route = page.locator(".route-code[open]");
  await expect(route).toHaveCount(1);
  const [old, now] = await route.locator(".sides > div").all();
  await expect(old.locator("figcaption").first()).toContainText(".js");
  await expect(now.locator("figcaption").first()).toContainText(".go");
  expect((await now.boundingBox()).x).toBeGreaterThan((await old.boundingBox()).x + 100);
  expect((await now.boundingBox()).y).toBe((await old.boundingBox()).y);
});

test("people and tokens can be managed without JavaScript", async ({ browser }) => {
  const page = await (await browser.newContext({ javaScriptEnabled: false })).newPage();
  await pages.people(page);
  const someone = `new-${Date.now()}@example.com`;
  await page.getByLabel("Email address").fill(someone);
  await page.getByLabel("Role", { exact: true }).first().selectOption("viewer");
  await page.getByRole("button", { name: "Add person" }).click();
  const role = page.getByLabel(`Role of ${someone}`), row = page.locator(".people li", { hasText: someone });
  await expect(role).toHaveValue("viewer");
  await role.selectOption("operator");
  await row.getByRole("button", { name: "Save role" }).click();
  await expect(role).toHaveValue("operator");
  await row.locator("summary").click();
  await row.getByRole("button", { name: "Remove" }).click();
  await expect(row).toHaveCount(0);

  const token = `t-${Date.now()}`;
  await page.getByLabel("Name", { exact: true }).fill(token);
  await page.getByRole("button", { name: "Create token" }).click();
  await expect(page.locator(".secret")).toContainText(/^ferry_|\w{20,}/);
  await page.getByRole("link", { name: "People and tokens" }).click();
  await expect(page.locator(".secret")).toHaveCount(0);
  const made = page.locator(".tokens li", { hasText: token });
  await made.locator("summary").click();
  await made.getByRole("button", { name: "Revoke" }).click();
  await expect(made).toContainText("Revoked");
  await page.getByRole("link", { name: "Activity", exact: true }).click();
  await expect(page.getByText(`${someone} removed`)).toBeVisible();
  await page.context().close();
});
