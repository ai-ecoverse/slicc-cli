import puppeteer from 'puppeteer-core';

const [upstream] = process.argv.slice(2);
const STEP = 60000;
const browser = await puppeteer.connect({ browserWSEndpoint: upstream, defaultViewport: null, protocolTimeout: STEP });
try {
  const screens = await browser.screens();
  if (!Array.isArray(screens) || screens.length === 0) throw new Error(`browser.screens() returned no screen: ${JSON.stringify(screens)}`);
  const first = screens[0];
  if (typeof first.width !== 'number' || typeof first.height !== 'number') throw new Error(`browser.screens() returned a malformed screen: ${JSON.stringify(first)}`);
  console.log(`STOCKSCREENS count=${screens.length} width=${first.width} height=${first.height}`);
  console.log('stock screens ok');
} catch (error) {
  console.log(`STOCKSCREENS error=${JSON.stringify(String(error?.message ?? error))}`);
  process.exitCode = 1;
} finally {
  await browser.disconnect();
}
