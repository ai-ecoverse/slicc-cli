import assert from 'node:assert/strict';
import puppeteer from 'puppeteer-core';
import { chromium } from 'playwright-core';

const [endpoint, url, client] = process.argv.slice(2);
const pp = client === 'puppeteer';
const browser = pp ? await puppeteer.connect({ browserWSEndpoint: endpoint }) : await chromium.connectOverCDP(endpoint);
try {
  for (const options of [{}, { resetOnNavigation: false }]) {
    const page = pp ? await browser.newPage() : await browser.contexts()[0].newPage();
    await page.coverage.startCSSCoverage(options);
    await page.goto(url, { waitUntil: 'load' });
    const entries = await page.coverage.stopCSSCoverage();
    const sheets = entries.map((e) => [new URL(e.url).pathname, e.text.split('{')[0], e.ranges.length > 0]).sort();
    console.log(client, JSON.stringify(options), JSON.stringify(sheets));
    assert.deepEqual(sheets.map(([, rule, used]) => [rule, used]).sort(), [['.framed', true], ['.inline', true], ['.other', true], ['.used', true]]);
    await page.close();
  }
} finally {
  if (pp) await browser.disconnect();
  else await browser.close();
}
