import assert from "node:assert/strict";

// Run against an authenticated Puppeteer page showing the main application.
// This changes only the selected engagement and search, never task execution.
export async function checkEngagementSelector(page) {
  const trigger = 'button[aria-label="Current engagement"]';
  const input = '[cmdk-input]';
  const options = '[cmdk-item]';
  await page.keyboard.press("Escape");
  await page.click(trigger);
  await page.waitForSelector(options, { timeout: 10000 });
  const names = () => page.$$eval(options, (items) => items.map((item) => item.textContent));
  const all = await names();
  assert.ok(all.length > 1, "Smoke check requires multiple engagements");
  await page.click(options);
  await page.click(trigger);
  await page.waitForFunction((count) => document.querySelectorAll('[cmdk-item]').length === count, { timeout: 5000 }, all.length);
  assert.deepEqual(await names(), all, "Blank search lost engagements after selection");

  await page.click(input);
  await page.keyboard.type("   ");
  assert.deepEqual(await names(), all, "Whitespace-only search must preserve engagements");
  await page.$eval(input, (element) => element.select());
  await page.keyboard.type("__no_engagement_smoke_match__");
  await page.waitForFunction(() => document.querySelector('[cmdk-empty]')?.textContent === 'No engagements match.', { timeout: 10000 });
  assert.deepEqual(await names(), [], "No-match query must return no engagements");
  await page.$eval(input, (element) => element.select());
  await page.keyboard.press("Backspace");
  await page.waitForFunction((count) => document.querySelectorAll('[cmdk-item]').length === count, { timeout: 10000 }, all.length);
  assert.deepEqual(await names(), all, "Clearing search must restore all engagements");
  await page.keyboard.press("Escape");
  return { engagements: all.length, checks: ["reselect", "whitespace", "no-match", "clear"] };
}
