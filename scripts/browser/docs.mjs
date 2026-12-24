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
    const nav = page.getByRole("navigation", { name: "Guides" });
    const active = nav.locator("a[aria-current]");
    assert.equal(await active.getAttribute("href"), file);
    const labels = await nav.locator("a").allTextContents();
    assert.equal(new Set(labels).size, labels.length);
    assert.ok(!labels.includes("Documentation site"));
    const count = await page.locator(".diagram").count();
    if (count) {
      await page.waitForFunction(n => document.querySelectorAll(".diagram svg").length === n,
        count, { timeout: 10000 }).catch(() => failures.push(file + " diagram missing"));
      if (await page.locator(".error-icon, .error-text").count()) failures.push(file + " diagram error");
    }
    for (const width of [375, 1440]) {
      await page.setViewportSize({ width, height: 900 });
      if (width === 375) {
        await nav.locator("details:not(.group) > summary").click();
        assert.equal(await nav.locator(".group[open]").count(), 1);
        assert.ok(await active.isVisible());
        await nav.locator("details:not(.group) > summary").click();
      } else {
        await active.waitFor({ state: "visible", timeout: 2000 });
        assert.ok(await active.evaluate(a => {
          const box = a.getBoundingClientRect(), nav = a.closest("nav").getBoundingClientRect();
          return box.top >= nav.top && box.bottom <= nav.bottom + 1;
        }), file);
      }
      if (await page.evaluate(() => document.documentElement.scrollWidth > innerWidth ||
        [...document.images].some(img => !img.naturalWidth))) failures.push(file + " layout or image " + width);
    }
  }
  assert.deepEqual(failures, []);
} finally {
  await browser.close();
}
