// End-to-end smoke test of the browser client against a running server
// (BASE_URL, default http://localhost:8080) with the built-in seed fixture.
import { test, expect } from '@playwright/test';
import { readFile, writeFile } from 'node:fs/promises';

const STORAGE_KEY = 'splitshift.tab.v1';

function stepIs(index) {
  return new RegExp(`^Step ${index} / \\d+$`);
}

function terminalText(page) {
  return page.locator('.xterm-rows').innerText();
}

async function finalText(page) {
  return (await page.locator('#final-text-body').innerText()).trim();
}

async function shot(page, testInfo, name) {
  await page.screenshot({ path: testInfo.outputPath(`${name}.png`), fullPage: true });
}

// Open the app and wait until the first frame of a fresh replay is drawn.
async function openReplay(page) {
  await page.goto('/');
  await expect(page.locator('#step')).toHaveText(stepIs(0));
  await expect(page.locator('#kind')).toHaveText('base');
  await expect(page.locator('.xterm-rows')).toContainText('WO-48213', { useInnerText: true });
  await expect(page.locator('#final-text-body')).not.toHaveText('Loading…');
}

test('opens at the base step and steps with buttons, keys and the scrub slider', async ({ page }, testInfo) => {
  await openReplay(page);
  await expect(page.locator('#connection')).toHaveText('Connected');
  const base = await terminalText(page);
  await shot(page, testInfo, '01-base');

  await page.click('#next');
  await expect(page.locator('#step')).toHaveText(stepIs(1));
  await expect(page.locator('#kind')).toHaveText('fork');
  await expect(page.locator('#connection')).toHaveText('Offline');
  await expect.poll(() => terminalText(page)).not.toBe(base);

  await page.click('#prev');
  await expect(page.locator('#step')).toHaveText(stepIs(0));
  await expect.poll(() => terminalText(page)).toBe(base);

  await page.keyboard.press('ArrowRight');
  await expect(page.locator('#step')).toHaveText(stepIs(1));
  await page.keyboard.press('l');
  await expect(page.locator('#step')).toHaveText(stepIs(2));
  await page.keyboard.press('End');
  await expect(page.locator('#kind')).toHaveText('summary');
  await page.keyboard.press('Home');
  await expect(page.locator('#step')).toHaveText(stepIs(0));

  const scrub = page.locator('#scrub');
  await scrub.fill('4');
  await expect(page.locator('#step')).toHaveText(stepIs(4));
  await expect(scrub).toHaveValue('4');
  const atFour = await terminalText(page);
  expect(atFour).not.toBe(base);

  await page.keyboard.press(']');
  await expect(page.locator('#step')).toHaveText(stepIs(9));
  await page.keyboard.press('[');
  await expect(page.locator('#step')).toHaveText(stepIs(4));
  await expect.poll(() => terminalText(page)).toBe(atFour);
  await shot(page, testInfo, '02-scrubbed');
});

test('the last step shows both concurrent status values', async ({ page }, testInfo) => {
  await openReplay(page);
  await page.click('#last');
  await expect(page.locator('#kind')).toHaveText('summary');

  const rows = page.locator('.xterm-rows');
  await expect(rows).toContainText('complete', { useInnerText: true });
  await expect(rows).toContainText('needs_parts', { useInnerText: true });

  const text = page.locator('#final-text');
  await expect(text).toContainText('complete');
  await expect(text).toContainText('needs_parts');
  await expect(text).toContainText('F7');
  await expect(page.locator('#conflicts')).toContainText('status');
  await shot(page, testInfo, '03-last-step-conflict');
});

test('resolving with B converges both replicas on needs_parts', async ({ page }, testInfo) => {
  await openReplay(page);
  await page.click('#resolve-b');
  await expect(page.locator('#resolution')).toHaveText('Resolved with B');
  await expect(page.locator('#resolve-b')).toHaveAttribute('aria-pressed', 'true');

  const text = page.locator('#final-text');
  await expect(text).toContainText(/status: needs_parts/);
  await expect(text).toContainText(/converged: yes/i);

  await page.click('#last');
  await expect(page.locator('#connection')).toHaveText('Converged');
  await expect(page.locator('#conflicts-empty')).toBeVisible();
  await expect(page.locator('.xterm-rows')).toContainText('needs_parts', { useInnerText: true });
  await shot(page, testInfo, '04-resolved-b');

  await page.click('#clear-resolution');
  await expect(page.locator('#resolution')).toHaveText('No resolution');
  await expect(text).toContainText('complete');
});

test('the text view toggle switches the terminal to plain text', async ({ page }, testInfo) => {
  await openReplay(page);
  const lanes = await terminalText(page);
  await page.click('#view-toggle');
  await expect(page.locator('#view-toggle')).toHaveAttribute('aria-pressed', 'true');
  await expect.poll(() => terminalText(page)).not.toBe(lanes);
  await shot(page, testInfo, '05-text-view');
  await page.keyboard.press('t');
  await expect(page.locator('#view-toggle')).toHaveAttribute('aria-pressed', 'false');
  await expect.poll(() => terminalText(page)).toBe(lanes);
});

test('export downloads a replay that a new page can load', async ({ page, context }, testInfo) => {
  await openReplay(page);
  await page.click('#resolve-b');
  await expect(page.locator('#resolution')).toHaveText('Resolved with B');
  const expected = await finalText(page);

  const downloading = page.waitForEvent('download');
  await page.click('#export');
  const download = await downloading;
  expect(download.suggestedFilename()).toBe('splitshift-replay-WO-48213.json');
  const file = testInfo.outputPath(download.suggestedFilename());
  await download.saveAs(file);

  const replay = JSON.parse(await readFile(file, 'utf8'));
  expect(replay.schema).toBe('splitshift.replay.v1');
  expect(replay.resolution.choose).toBe('B');
  expect(replay.changes.map((change) => change.label)).toContain('R1');
  expect(replay.final.converged).toBe(true);

  const other = await context.newPage();
  await openReplay(other);
  await other.setInputFiles('#load-file', file);
  await expect(other.locator('#resolution')).toHaveText('Resolved with B');
  await expect.poll(() => finalText(other)).toBe(expected);
  await expect(other.locator('#error')).toBeHidden();
  await shot(other, testInfo, '06-loaded-replay');

  // A replay whose input was edited no longer matches its recorded changes.
  const tampered = structuredClone(replay);
  const edit = tampered.fixture.edits.find((e) => 'replacement_count' in e.set);
  edit.set.replacement_count = 3;
  const tamperedFile = testInfo.outputPath('tampered-replay.json');
  await writeFile(tamperedFile, JSON.stringify(tampered, null, 2));
  await other.setInputFiles('#load-file', tamperedFile);
  await expect(other.locator('#error')).toBeVisible();
  await expect(other.locator('#error-title')).toContainText('does not match');
  await expect.poll(() => finalText(other)).toBe(expected);
  await shot(other, testInfo, '07-tampered-replay');
});

test('a file that is not JSON shows a friendly error', async ({ page }, testInfo) => {
  await openReplay(page);
  const file = testInfo.outputPath('not-json.json');
  await writeFile(file, 'this is not json');
  await page.setInputFiles('#load-file', file);
  await expect(page.locator('#error')).toBeVisible();
  await expect(page.locator('#error-title')).toHaveText('That file is not valid JSON.');
  await page.click('#error-dismiss');
  await expect(page.locator('#error')).toBeHidden();
  await expect(page.locator('#step')).toHaveText(stepIs(0));
});

test('each page keeps its own replay', async ({ page, context }, testInfo) => {
  await openReplay(page);
  for (const index of [1, 2, 3]) {
    await page.click('#next');
    await expect(page.locator('#step')).toHaveText(stepIs(index));
  }

  const second = await context.newPage();
  await openReplay(second);
  await second.click('#last');
  await expect(second.locator('#kind')).toHaveText('summary');

  // The first page continues from its own step, not the second page's.
  await page.click('#next');
  await expect(page.locator('#step')).toHaveText(stepIs(4));

  // A reload keeps the tab's replay; the session id lives in sessionStorage.
  await page.reload();
  await expect(page.locator('#step')).toHaveText(stepIs(4));
  await second.reload();
  await expect(second.locator('#kind')).toHaveText('summary');
  await shot(page, testInfo, '08-first-page');
  await shot(second, testInfo, '08-second-page');
});

test('an unknown session is replaced without an error', async ({ page }) => {
  await openReplay(page);

  // The server forgot this tab's session (restart or idle timeout).
  await page.evaluate((key) => {
    const state = JSON.parse(sessionStorage.getItem(key));
    sessionStorage.setItem(key, JSON.stringify({ ...state, session: '0'.repeat(32) }));
  }, STORAGE_KEY);
  await page.reload();
  await expect(page.locator('#step')).toHaveText(stepIs(0));
  await expect(page.locator('#error')).toBeHidden();

  // The session disappears between two actions: the action still lands.
  await page.route('**/api/sessions/*/actions', (route) =>
    route.fulfill({
      status: 404,
      contentType: 'application/json',
      body: JSON.stringify({ error: { code: 'unknown_session', message: 'unknown session' } }),
    }),
    { times: 1 },
  );
  await page.click('#next');
  await expect(page.locator('#step')).toHaveText(stepIs(1));
  await expect(page.locator('#error')).toBeHidden();
});

test.describe('on a phone', () => {
  test.use({ viewport: { width: 375, height: 812 }, deviceScaleFactor: 2, hasTouch: true });

  test('fits a 375 px wide screen without horizontal scrolling', async ({ page }, testInfo) => {
    await openReplay(page);
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
    );
    expect(overflow).toBeLessThanOrEqual(0);
    const screen = await page.locator('#terminal .xterm-screen').boundingBox();
    expect(screen.x + screen.width).toBeLessThanOrEqual(375);
    await page.click('#last');
    await expect(page.locator('#kind')).toHaveText('summary');
    await shot(page, testInfo, '09-phone');
  });
});
