// Signs in to the running demo through its real identity provider.
import { chromium } from "@playwright/test";
const browser = await chromium.launch({ channel: process.env.PW_CHANNEL || undefined });
const page = await browser.newPage();
await page.goto("http://localhost:8081/login");
await page.getByRole("button", { name: "Continue to sign in" }).click();
await page.locator("#login").fill("alex@example.com");
await page.locator("#password").fill("password"); // the demo's published password
await page.locator("#submit-login").click();
await page.getByRole("link", { name: "demo", exact: true }).click();
await page.getByRole("main").getByRole("link", { name: "orders-to-go", exact: true }).first().click();
console.log("signed in:", await page.getByRole("heading", { level: 1 }).innerText());
if (process.env.SHOT) await page.screenshot({ path: process.env.SHOT, fullPage: true });
await browser.close();
