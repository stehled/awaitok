import { chromium } from "playwright";
import { readdirSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";
import assert from "node:assert/strict";

const browser = await chromium.launch({ executablePath: process.env.AWAITOK_CHROMIUM });
try {
  const page = await browser.newPage();
  const failures = [];
  page.on("pageerror", e => failures.push(e.message));
  await page.route(/^https?:/, route => route.abort());
  for (const file of readdirSync("dist/site").filter(f => f.endsWith(".html"))) {
    await page.goto(pathToFileURL(resolve("dist/site", file)).href);
    const count = await page.locator(".diagram").count();
    if (count) {
      await page.waitForFunction(n => document.querySelectorAll(".diagram svg").length === n,
        count, { timeout: 10000 }).catch(() => failures.push(file + " diagram missing"));
      if (await page.locator(".error-icon, .error-text").count()) failures.push(file + " diagram error");
    }
    for (const width of [375, 1440]) {
      await page.setViewportSize({ width, height: 900 });
      if (await page.evaluate(() => document.documentElement.scrollWidth > innerWidth ||
        [...document.images].some(img => !img.naturalWidth))) failures.push(file + " layout or image " + width);
    }
  }
  assert.deepEqual(failures, []);
} finally {
  await browser.close();
}
