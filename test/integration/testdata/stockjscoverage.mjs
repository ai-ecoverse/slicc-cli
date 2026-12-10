import assert from 'node:assert/strict';
import puppeteer from 'puppeteer-core';
import { chromium } from 'playwright-core';

const [endpoint, url, client] = process.argv.slice(2);
const pp = client === 'puppeteer';
const browser = pp ? await puppeteer.connect({browserWSEndpoint: endpoint}) : await chromium.connectOverCDP(endpoint);
const rows = [['default', undefined], ['retain', {resetOnNavigation: false}], ['anonymous', {reportAnonymousScripts: true}]];
if (pp) rows.push(['raw-functions', {includeRawScriptCoverage: true, useBlockCoverage: false}]);
const missing = [];
try {
  for (const [row, options] of rows) {
    const page = pp ? await browser.newPage() : await browser.contexts()[0].newPage();
    try {
      await page.goto(url + '/start');
      let started = true;
      try {
        await page.coverage.startJSCoverage(options);
      } catch (err) {
        if (!String(err).includes('slicc: refused:')) throw err;
        started = false;
      }
      await page.goto(url + '/covered', {waitUntil: 'load'});
      assert.equal(await page.evaluate(() => inlineUsed() + externalUsed()), 33);
      const entries = await page.coverage.stopJSCoverage().catch(err => {
        if (started || !/slicc: refused:|not enabled|not started/i.test(String(err))) throw err;
        return [];
      });
      let fixtureRows = 0;
      for (const [path, used] of [['/covered', 'inlineUsed'], ['/external.js', 'externalUsed']]) {
        const e = entries.find(({url: name}) => name === url + path);
        if (!e) continue;
        const source = pp ? e.text : e.source;
        assert.ok(source?.includes('function ' + used + '()'), path + ': missing source');
        if (pp) assert.ok(e.ranges.some(r => r.end > r.start), path + ': missing range');
        if (!pp || options?.includeRawScriptCoverage) {
          const functions = pp ? e.rawScriptCoverage.functions : e.functions;
          assert.ok(functions.some(f => f.functionName === used && f.ranges.some(r => r.count > 0)), path + ': missing call count');
        }
        fixtureRows++;
      }
      console.log('STOCK', client, row, 'start=' + (started ? 'ok' : 'refused'), 'fixture=' + fixtureRows + '/2');
      if (!started || fixtureRows !== 2) missing.push(row);
    } finally {
      await page.close();
    }
  }
  assert.deepEqual(missing, [], 'stock rows missing coverage: ' + missing.join(', '));
} finally {
  if (pp) await browser.disconnect();
  else await browser.close();
}
