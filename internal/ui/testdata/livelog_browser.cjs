// The browser check of livelog.js (Spec 8.6 "Job log viewer and live log",
// Spec 7.4) for TestLiveLogBrowser: node livelog_browser.cjs <page URL>
// <mode>. CommonJS, so that require() finds the pre-installed Playwright
// through NODE_PATH. It prints one line of JSON and exits 1 on a failed
// check, 3 when Chromium does not start.
//
// Modes:
//   - ok: the stream sends one log event and the event end: the module
//     removes the stored lines at the open of the stream, shows the streamed
//     line, then the final status and the reload link;
//   - refused: the stream answers 503 (too-many-streams): the stored lines
//     stay, and the module shows that the live log is not available and the
//     reload link.
"use strict";

const { chromium } = require("playwright");

async function main() {
  const [url, mode] = process.argv.slice(2);
  let browser;
  try {
    browser = await chromium.launch();
  } catch (e) {
    process.stdout.write(JSON.stringify({ launch: String(e) }) + "\n");
    process.exit(3);
  }
  const failures = [];
  const errors = [];
  try {
    const page = await browser.newPage();
    page.on("pageerror", (e) => errors.push(String(e)));
    await page.goto(url);
    const status = page.getByTestId("live-status");
    await status.waitFor({ state: "visible", timeout: 10000 }).catch(() => failures.push("the live status stays hidden"));
    const statusText = (await status.textContent()) ?? "";
    const reloadVisible = await page.getByTestId("live-reload").isVisible();
    const logText = (await page.getByTestId("log").textContent()) ?? "";
    if (!reloadVisible) failures.push("the reload link is hidden");
    if (mode === "ok") {
      if (!statusText.includes("status success")) failures.push("status text: " + statusText);
      if (!logText.includes("streamed line")) failures.push("no streamed line: " + logText);
      if (logText.includes("stored line")) failures.push("the stored lines stay after the open of the stream");
    } else {
      if (!statusText.includes("not available")) failures.push("status text: " + statusText);
      if (!logText.includes("stored line")) failures.push("the stored lines are gone: " + JSON.stringify(logText));
    }
    if (errors.length > 0) failures.push("page errors: " + errors.join("; "));
  } finally {
    await browser.close();
  }
  process.stdout.write(JSON.stringify({ mode, failures }) + "\n");
  process.exit(failures.length === 0 ? 0 : 1);
}

main().catch((e) => {
  process.stdout.write(JSON.stringify({ error: String(e) }) + "\n");
  process.exit(1);
});
