#!/usr/bin/env node
import { isMain } from './is-main.mjs';

export const MAJOR_OFFSET = 6;
export const LOWEST_MAJOR = 7;

const release = /^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$/;
const id = '(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)';
const semver = new RegExp(`^(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)(?:-(${id}(?:\\.${id})*))?(?:\\+[0-9A-Za-z-]+(?:\\.[0-9A-Za-z-]+)*)?$`);

export function isRelease(version) {
  return release.test(String(version));
}

export function sliccyVersion(cli) {
  const match = String(cli).match(release);
  if (!match) throw new Error(`${cli} is not a release version x.y.z`);
  const major = Number(match[1]) + MAJOR_OFFSET;
  if (major < LOWEST_MAJOR) throw new Error(`slicc ${cli} would be sliccy@${major}.${match[2]}.${match[3]}, below ${LOWEST_MAJOR}.0.0, which is SLICC six's range`);
  return `${major}.${match[2]}.${match[3]}`;
}

function parse(version) {
  const match = String(version).match(semver);
  if (!match) return null;
  return { core: [match[1], match[2], match[3]].map(BigInt), pre: match[4] ? match[4].split('.') : [] };
}

function comparePre(a, b) {
  if (!a.length || !b.length) return b.length - a.length;
  for (let i = 0; i < Math.max(a.length, b.length); i += 1) {
    if (i >= a.length) return -1;
    if (i >= b.length) return 1;
    const x = /^[0-9]+$/.test(a[i]) ? BigInt(a[i]) : null;
    const y = /^[0-9]+$/.test(b[i]) ? BigInt(b[i]) : null;
    if (x !== null && y !== null) {
      if (x !== y) return x < y ? -1 : 1;
    } else if (x !== null || y !== null) {
      return x !== null ? -1 : 1;
    } else if (a[i] !== b[i]) {
      return a[i] < b[i] ? -1 : 1;
    }
  }
  return 0;
}

export function compareVersions(a, b) {
  const x = parse(a);
  const y = parse(b);
  if (!x || !y) return null;
  for (let i = 0; i < 3; i += 1) {
    if (x.core[i] !== y.core[i]) return x.core[i] < y.core[i] ? -1 : 1;
  }
  return Math.sign(comparePre(x.pre, y.pre));
}

if (isMain(import.meta.url)) {
  try {
    process.stdout.write(`${sliccyVersion(process.argv[2] ?? '')}\n`);
  } catch (error) {
    process.stderr.write(`sliccy-version: ${error.message}\n`);
    process.exit(2);
  }
}
