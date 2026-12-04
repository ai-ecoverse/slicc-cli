import assert from 'node:assert/strict';
import { chromium } from 'playwright-core';
import puppeteer from 'puppeteer-core';

const [endpoint, url, which, title] = process.argv.slice(2);
const ws = endpoint.startsWith('ws');

async function visit(page) {
  await page.goto(url);
  assert.equal(await page.title(), title);
  await page.close();
}

async function playwright(connectOptions, contextOptions) {
  const browser = await chromium.connectOverCDP(endpoint, connectOptions);
  const context = contextOptions ? await browser.newContext(contextOptions) : browser.contexts()[0];
  await visit(await context.newPage());
  if (contextOptions) {
    await context.close();
  }
}

async function puppeteerControl(ownContext) {
  const browser = await puppeteer.connect({ ...(ws ? { browserWSEndpoint: endpoint } : { browserURL: endpoint }), defaultViewport: null });
  try {
    const context = ownContext ? await browser.createBrowserContext() : browser.defaultBrowserContext();
    await visit(await context.newPage());
    if (ownContext) {
      await context.close();
    }
  } finally {
    await browser.disconnect();
  }
}

async function playwrightPermissions() {
  const browser = await chromium.connectOverCDP(endpoint);
  const context = await browser.newContext();
  const origin = new URL(url).origin;
  await context.grantPermissions(['geolocation']);
  await context.grantPermissions(['clipboard-read'], { origin });
  await context.clearPermissions();
  await context.grantPermissions(['notifications'], { origin });
  await visit(await context.newPage());
  await context.clearPermissions();
  await context.close();
}

async function puppeteerPermissions() {
  const browser = await puppeteer.connect({ ...(ws ? { browserWSEndpoint: endpoint } : { browserURL: endpoint }), defaultViewport: null });
  try {
    const context = await browser.createBrowserContext();
    const origin = new URL(url).origin;
    await context.overridePermissions(origin, ['geolocation']);
    await context.setPermission(origin, { permission: { name: 'notifications' }, state: 'granted' });
    await context.setPermission('*', { permission: { name: 'geolocation' }, state: 'denied' });
    await context.clearPermissionOverrides();
    await visit(await context.newPage());
    await context.close();
  } finally {
    await browser.disconnect();
  }
}

async function playwrightDownloadCancel() {
  const browser = await chromium.connectOverCDP(endpoint);
  const context = await browser.newContext({ acceptDownloads: true });
  const page = await context.newPage();
  await page.goto(new URL('/download', url).href);
  const [download] = await Promise.all([page.waitForEvent('download', { timeout: 30000 }), page.click('#dl')]);
  await download.cancel();
  assert.equal(await download.failure(), 'canceled');
  await page.close();
  await context.close();
}

const controls = {
  'playwright-download-cancel': playwrightDownloadCancel,
  'playwright-permissions': playwrightPermissions,
  'puppeteer-permissions': puppeteerPermissions,
  'playwright-connect': () => playwright(undefined, undefined),
  'playwright-connect-no-defaults': () => playwright({ noDefaults: true }, undefined),
  'playwright-new-context': () => playwright(undefined, {}),
  'playwright-new-context-downloads': () => playwright(undefined, { acceptDownloads: true }),
  'playwright-new-context-no-downloads': () => playwright(undefined, { acceptDownloads: false }),
  'puppeteer-connect': () => puppeteerControl(false),
  'puppeteer-browser-context': () => puppeteerControl(true),
};

await controls[which]();
console.log(`${which} ok`);
process.exit(0);
