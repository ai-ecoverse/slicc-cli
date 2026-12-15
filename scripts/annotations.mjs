#!/usr/bin/env node
import { readFileSync, writeFileSync } from 'node:fs';
import { isMain } from './is-main.mjs';

const pkg = new URL('../node_modules/@ai-ecoverse/mcpcat/package.json', import.meta.url);
const target = new URL('../internal/framebuster/annotations.json', import.meta.url);

const strip = (fn) => fn.toString().replaceAll('/* @__PURE__ */ ', '');

export async function bundle() {
  const mod = await import('@ai-ecoverse/mcpcat/annotations');
  const { version } = JSON.parse(readFileSync(pkg, 'utf8'));
  return `${JSON.stringify(
    {
      mcpcat: version,
      annotationsVersion: mod.annotationsVersion,
      bytes: mod.ANNOTATION_BYTES,
      keys: mod.ANNOTATION_KEYS,
      api: strip(mod.annotationApi),
      editor: strip(mod.annotationEditor),
      accept: strip(mod.acceptAnnotation),
    },
    null,
    1
  )}\n`;
}

if (isMain(import.meta.url)) {
  const text = await bundle();
  if (process.argv.includes('--check')) {
    if (readFileSync(target, 'utf8') !== text) {
      console.error('internal/framebuster/annotations.json is stale: run node scripts/annotations.mjs');
      process.exit(1);
    }
  } else writeFileSync(target, text);
}
