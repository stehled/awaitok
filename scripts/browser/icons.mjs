// Regenerate the PNG icons after editing favicon.svg or app.svg.
// From the repository root run node scripts/browser/icons.mjs
import { readFile } from "node:fs/promises";
import { chromium } from "playwright";

const dir = "internal/webui/assets/";
const browser = await chromium.launch({ executablePath: process.env.AWAITOK_CHROMIUM });
try {
  for (const [source, name, size] of [
    ["favicon.svg", "icon-192.png", 192],
    ["favicon.svg", "icon-512.png", 512],
    ["app.svg", "icon-maskable-512.png", 512],
    ["app.svg", "apple-touch-icon.png", 180],
  ]) {
    const page = await browser.newPage({ viewport: { width: size, height: size } });
    const svg = await readFile(dir + source, "utf8");
    await page.setContent("<style>body{margin:0}svg{display:block}</style>" + svg);
    await page.screenshot({ path: dir + name, omitBackground: true });
    await page.close();
  }
} finally {
  await browser.close();
}
