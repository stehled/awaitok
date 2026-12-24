import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { chromium } from "playwright";

const origin = "http://localhost:8081";
const browser = await chromium.launch({ executablePath: process.env.AWAITOK_CHROMIUM });
const failures = [];
async function open(javaScriptEnabled = true) {
  const page = await browser.newPage({ javaScriptEnabled, viewport: { width: 390, height: 844 }, hasTouch: true });
  page.setDefaultTimeout(5000);
  page.on("pageerror", error => failures.push(error.message));
  page.on("dialog", async dialog => {
    failures.push(dialog.message());
    await dialog.dismiss();
  });
  return page;
}

async function checkInboxRefresh() {
  const page = await open();
  await page.clock.install();
  await page.goto(origin);
  const count = await page.locator(".entry").count();
  const response = await page.request.post(origin + "/demo/sample", { headers: { Origin: origin } });
  assert(response.ok());
  const check = page.waitForRequest(request => request.method() === "HEAD");
  await page.clock.fastForward(10000);
  await check;
  await page.locator(".entry").nth(count).locator(".preview").first().waitFor();
  await page.close();
}

async function checkScreens(page) {
  for (const route of ["/", "/history", "/delivery"]) {
    await page.goto(origin + route);
    for (const detail of [false, true]) {
      if (detail) await page.locator(".entry").first().tap();
      for (const width of [320, 390, 768, 1280]) {
        await page.setViewportSize({ width, height: 844 });
        assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth),
          "horizontal overflow at " + page.url() + " width " + width);
      }
    }
  }
}

async function review(page, js) {
  await page.goto(origin);
  if (!await page.locator(".entry").count()) await page.locator(".demo button").click();
  await page.locator(".entry").first().tap();
  const link = page.getByRole("link", { name: "Edit payload" });
  await link.tap();
  assert.equal(await page.locator(".decisions,dialog").count(), 0);
  const title = page.locator('[name="edit:/title"]');
  await title.fill("Discard this");
  await page.getByText("Discard edits").tap();
  assert(!await page.locator("main").getByText("Discard this").count());
  await link.tap();
  const draft = '</textarea><img src=x onerror="alert(1)">';
  const content = page.locator('[name="edit:/content"]');
  await title.fill("");
  await content.fill(draft);
  await page.locator(".editor button").tap();
  await page.locator("[aria-invalid=true]").waitFor();
  assert.equal(await content.inputValue(), draft);
  assert.equal(await page.locator(".decisions,img").count(), 0);
  await title.fill("Updated title");
  await page.locator(".editor button").tap();
  await page.locator(".changed").first().waitFor();
  assert.equal(await page.locator("img").count(), 0);
  assert.equal(await page.locator(".copy").count() > 0, js);
  const id = page.url().split("/").pop();
  await page.locator('.decisions [value="approve"]').tap();
  await page.waitForURL(origin + "/");
  await page.goto(origin + "/history/" + id);
  await page.getByText("approved · Revision 2", { exact: true }).waitFor();
}

async function checkFixtures(page) {
  // Synthetic responses from the real Go handlers. Also test escaping without
  // CSP to catch markup injection that a browser policy might otherwise hide.
  const response = await page.goto(origin);
  const csp = response.headers()["content-security-policy"];
  assert.match(csp, /script-src 'sha256-/);
  for (const protectedPage of [true, false]) {
    for (let i = 0; i < 4; i++) {
      const body = await readFile(join(process.env.AWAITOK_BROWSER_FIXTURES, "page" + i + ".html"));
      const url = origin + "/fixture/" + protectedPage + "/" + i;
      await page.route(url, route => route.fulfill({
        contentType: "text/html", body,
        headers: protectedPage ? { "Content-Security-Policy": csp } : {},
      }));
      await page.goto(url);
      assert.equal(await page.locator("img,[onerror],[onload],script:not([integrity])").count(), 0);
      assert.equal(await page.locator("script").count(), 1);
      assert(await page.locator(".copy").count() > 0, "embedded script failed to run");
    }
  }
}

try {
  const page = await open();
  await checkScreens(page);
  await checkInboxRefresh();
  await checkFixtures(page);
  await review(page, true);
  await review(await open(false), false);
  assert.deepEqual(failures, []);
  console.log("PASS: responsive layout, schema/input escaping, draft isolation and approval with and without JavaScript");
} finally {
  await browser.close();
}
