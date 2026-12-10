import assert from 'node:assert/strict';
import puppeteer from 'puppeteer-core';
import { chromium } from 'playwright-core';

const [endpoint, url, client] = process.argv.slice(2);
const pp = client === 'puppeteer';
const browser = pp ? await puppeteer.connect({ browserWSEndpoint: endpoint }) : await chromium.connectOverCDP(endpoint);
try {
  const jsPage = pp ? await browser.newPage() : await browser.contexts()[0].newPage();
  try {
    await jsPage.coverage.startJSCoverage();
  } catch (error) {
    assert.match(String(error), /slicc: refused:/);
  }
  await jsPage.goto(url, { waitUntil: 'load' });
  let jsEntries;
  try {
    jsEntries = await jsPage.coverage.stopJSCoverage();
  } catch (error) {
    assert.match(String(error), /slicc: refused:|not enabled|not started/i);
    jsEntries = [];
  }
  assert.equal(jsEntries.length, 0);
  console.log(client, 'JS entries', jsEntries.length);
  await jsPage.close();
  for (const options of [{}, { resetOnNavigation: false }]) {
    const page = pp ? await browser.newPage() : await browser.contexts()[0].newPage();
    await page.coverage.startCSSCoverage(options);
    await page.goto(url, { waitUntil: 'load' });
    const entries = await page.coverage.stopCSSCoverage();
    const sheets = entries.map((e) => [new URL(e.url).pathname, e.text.split('{')[0], e.ranges.length > 0]).sort();
    console.log(client, JSON.stringify(options), JSON.stringify(sheets));
    assert.deepEqual(sheets, [['/a.css', '.used', true], ['/b.css', '.other', true], ['/c.css', '.framed', true], ['/cov', '.inline', true]]);
    await page.close();
  }
  const page = pp ? await browser.newPage() : await browser.contexts()[0].newPage();
  const revalidate = `/revalidate/${client}/`;
  await page.goto(new URL(revalidate, url).href, { waitUntil: 'load' });
  await page.coverage.startCSSCoverage();
  await page.reload({ waitUntil: 'load' });
  assert.equal(await page.evaluate(() => globalThis.etagLoaded), true);
  const validated = await page.coverage.stopCSSCoverage();
  assert.deepEqual(validated.map((e) => [new URL(e.url).pathname, e.text, e.ranges.length > 0]), [[revalidate + 'etag.css', '.etag{color:blue}', true]]);
  console.log(client, 'reload', validated.length, 'used sheet');
  await page.close();
} finally {
  if (pp) await browser.disconnect();
  else await browser.close();
}
