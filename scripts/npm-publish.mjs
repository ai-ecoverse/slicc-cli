#!/usr/bin/env node
import { spawnSync } from 'node:child_process';
import { readdirSync, readFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { parseArgs } from 'node:util';
import { fileURLToPath } from 'node:url';
import { compareVersions, isRelease, LOWEST_MAJOR, MAJOR_OFFSET, sliccyVersion } from './sliccy-version.mjs';

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const { values } = parseArgs({
  options: {
    dir: { type: 'string', default: join(root, 'dist', 'npm') },
    tag: { type: 'string', default: 'latest' },
    'dry-run': { type: 'boolean', default: false },
    'require-registry': { type: 'boolean', default: false },
  },
});
const dryRun = values['dry-run'];
const tag = values.tag;

const guarded = {
  sliccy: { tag: 'latest', follow: 'next', skipLate: true },
};
const companions = new Set(['@ai-ecoverse/slicc-jerk']);
const platformPackage = /^@ai-ecoverse\/slicc-(darwin|linux|windows)-(amd64|arm64)$/;
const distTagNpm = 'npm 11.21.0 or newer in 11.x, or 12.2.0 or newer';

function fail(message, code = 1) {
  process.stderr.write(`npm-publish: ${message}\n`);
  process.exit(code);
}

function warn(message) {
  const line = `npm-publish: WARN ${message}\n`;
  process.stdout.write(line);
  process.stderr.write(line);
}

function annotate(title, message, level = 'warning') {
  if (!process.env.GITHUB_ACTIONS) return;
  const data = message.replace(/%/g, '%25').replace(/\r/g, '%0D').replace(/\n/g, '%0A');
  process.stdout.write(`::${level} title=${title}::${data}\n`);
}

function npm(args, options = {}) {
  return spawnSync('npm', args, { encoding: 'utf8', shell: process.platform === 'win32', ...options });
}

function minimumNpm() {
  const found = (npm(['--version']).stdout ?? '').trim();
  const match = found.match(/^([0-9]+)\.([0-9]+)\.([0-9]+)/);
  const [major, minor] = match ? [Number(match[1]), Number(match[2])] : [0, 0];
  const ok = major > 12 || (major === 12 && minor >= 2) || (major === 11 && minor >= 21);
  if (!ok) {
    fail(`npm ${plain(found)} can't move dist-tags through trusted publishing, which needs ${distTagNpm}; nothing was published. Update the npm this runs (in the release job, node_modules/npm from package-lock.json)`);
  }
}

function published(name, version) {
  const res = npm(['view', `${name}@${version}`, 'version']);
  return res.status === 0 && res.stdout.trim() === version;
}

async function publishPackage(pkg, args) {
  for (let attempt = 1; attempt <= 3; attempt += 1) {
    const res = npm(args);
    if (res.stdout) process.stdout.write(res.stdout);
    if (res.stderr) process.stderr.write(res.stderr);
    if (res.status === 0) return;
    if (dryRun) fail(`npm publish ${pkg.name}@${pkg.version} failed`);
    if (published(pkg.name, pkg.version)) {
      process.stdout.write(`${pkg.name}@${pkg.version} is published after the publish error\n`);
      return;
    }
    const output = `${res.stdout ?? ''}\n${res.stderr ?? ''}`;
    const conflict = /TLOG_CREATE_ENTRY_ERROR/i.test(output)
      || (/\b409\b/.test(output) && /transparency\s+log|sigstore|rekor/i.test(output));
    if (!conflict) fail(`npm publish ${pkg.name}@${pkg.version} failed`);
    if (attempt === 3) fail(`npm publish ${pkg.name}@${pkg.version} failed after ${attempt} attempts`);
    const delay = 5000 * 2 ** (attempt - 1);
    process.stdout.write(`retrying npm publish ${pkg.name}@${pkg.version} in ${delay / 1000} s after the transparency log conflict\n`);
    await new Promise((resolve) => setTimeout(resolve, delay));
  }
}

function registry() {
  const configured = process.env.npm_config_registry || npm(['config', 'get', 'registry']).stdout.trim();
  return (configured || 'https://registry.npmjs.org/').replace(/\/+$/, '');
}

function plain(text) {
  const flat = String(text ?? '').replace(/[\u0000-\u001f\u007f-\u009f\u2028\u2029]+/g, ' ').trim().slice(0, 200);
  return flat || 'no reason given';
}

async function onRegistry(base, name, version, timeoutMs) {
  const why = await probe(base, name, version, timeoutMs);
  return why === null ? '' : plain(why);
}

async function probe(base, name, version, timeoutMs) {
  try {
    const res = await fetch(`${base}/${name.replace('/', '%2f')}/${version}`, {
      headers: { accept: 'application/json', 'cache-control': 'no-cache' },
      signal: AbortSignal.timeout(timeoutMs),
    });
    if (!res.ok) return `HTTP ${res.status}`;
    const got = (await res.json()).version;
    return got === version ? null : `answers ${got ?? 'no version'}`;
  } catch (error) {
    return error.name === 'TimeoutError' ? `no answer in ${Math.round(timeoutMs / 1000)} s` : error.cause?.code ?? error.cause?.message ?? error.message;
  }
}

function seconds(name, fallback, least) {
  const value = Number(process.env[name] ?? fallback);
  return Number.isFinite(value) ? Math.max(least, value) : fallback;
}

const pollMs = () => seconds('SLICC_REGISTRY_POLL_SECONDS', 30, 1) * 1000;

async function requireDependencies(pkg) {
  const deps = Object.entries(pkg.optionalDependencies || {}).filter(([name]) => !companions.has(name));
  if (!guarded[pkg.name]?.tag || !deps.length) return '';
  const base = registry();
  const waitSeconds = seconds('SLICC_REGISTRY_WAIT_SECONDS', 5400, 0);
  const waitMs = waitSeconds * 1000;
  const start = Date.now();
  const deadline = start + waitMs;
  const waited = (what, names) => waits.push(`registry wait ${Math.round((Date.now() - start) / 1000)} s of ${waitSeconds} s, ${what} ${names.join(', ')}`);
  let late = [];
  for (;;) {
    const timeoutMs = Math.min(30000, Math.max(1000, deadline - Date.now()));
    const answers = await Promise.all(deps.map(([name, version]) => onRegistry(base, name, version, timeoutMs)));
    const missing = deps.flatMap(([name, version], i) => (answers[i] ? [`${name}@${version} (${answers[i]})`] : []));
    if (!missing.length) break;
    late = deps.flatMap(([name, version], i) => (answers[i] ? [`${name}@${version}`] : []));
    if (Date.now() >= deadline) {
      if (!dryRun && guarded[pkg.name].skipLate) {
        waited('still missing', late);
        return missing.join(', ');
      }
      fail(`refusing to publish ${pkg.name}@${pkg.version}; not on the registry: ${missing.join(', ')}`, 3);
    }
    process.stdout.write(`waiting for ${missing.join(', ')} to appear on the registry\n`);
    await new Promise((resolve) => setTimeout(resolve, Math.min(pollMs(), Math.max(1000, deadline - Date.now()))));
  }
  if (late.length) waited('last to appear', late);
  process.stdout.write(`every optional dependency of ${pkg.name}@${pkg.version} is on the registry\n`);
  return '';
}

async function distTags(name) {
  const url = `${registry()}/-/package/${name.replace('/', '%2f')}/dist-tags`;
  let why = '';
  for (let attempt = 1; attempt <= 3; attempt += 1) {
    try {
      const res = await fetch(url, {
        headers: { accept: 'application/json', 'cache-control': 'no-cache' },
        signal: AbortSignal.timeout(30000),
      });
      if (res.status === 404) return {};
      if (res.ok) {
        const tags = await res.json();
        if (tags && typeof tags === 'object' && !Array.isArray(tags)) return tags;
        why = 'the answer is not a JSON object';
      } else {
        why = `HTTP ${res.status}`;
      }
    } catch (error) {
      why = error.name === 'TimeoutError' ? 'no answer in 30 s' : error.cause?.code ?? error.cause?.message ?? error.message;
    }
    if (attempt < 3) await new Promise((resolve) => setTimeout(resolve, pollMs()));
  }
  fail(`can't read the dist-tags of ${name} from the registry (${plain(why)}); refusing to go on, since latest and next must never move backwards`);
}

function newer(pkg, tags, name) {
  const value = tags[name];
  if (value === undefined) return false;
  const order = typeof value === 'string' ? compareVersions(value, pkg.version) : null;
  if (order === null) fail(`${pkg.name}@${name} on the registry is ${plain(JSON.stringify(value))}, not a version; refusing to go on`);
  return order > 0;
}

async function follow(pkg, rule, tags) {
  const { name, version } = pkg;
  const was = tags[rule.follow];
  if (newer(pkg, tags, rule.tag)) {
    process.stdout.write(`${name}@${rule.follow} stays on ${was ?? 'nothing'}: ${name}@${rule.tag} is ${tags[rule.tag]}, newer than ${version}\n`);
    moves.push(`${rule.follow} kept on ${was ?? 'nothing'}`);
    return;
  }
  if (was === version) {
    process.stdout.write(`${name}@${rule.follow} is already ${version}\n`);
    moves.push(`${rule.follow} already ${name}@${version}`);
    return;
  }
  if (newer(pkg, tags, rule.follow)) {
    process.stdout.write(`${name}@${rule.follow} stays on ${was}, newer than ${version}\n`);
    moves.push(`${rule.follow} kept on ${was}`);
    return;
  }
  for (let attempt = 1; attempt <= 3; attempt += 1) {
    const res = npm(['dist-tag', 'add', `${name}@${version}`, rule.follow]);
    if (res.stdout) process.stdout.write(res.stdout);
    if (res.stderr) process.stderr.write(res.stderr);
    if (res.status === 0) {
      process.stdout.write(`moved ${name}@${rule.follow} from ${was ?? 'nothing'} to ${version}\n`);
      moves.push(`${rule.follow} moved to ${name}@${version}`);
      return;
    }
    if (attempt < 3) {
      process.stdout.write(`retrying npm dist-tag add ${name}@${version} ${rule.follow} in ${pollMs() / 1000} s\n`);
      await new Promise((resolve) => setTimeout(resolve, pollMs()));
    }
  }
  const message = `${name}@${version} is on npm, but npm dist-tag add ${name}@${version} ${rule.follow} failed 3 times, so ${name}@${rule.follow} is still ${was ?? 'unset'}. `
    + `If npm says the trusted publisher can't manage dist-tags, turn on "Allow npm dist-tag" for ${name}'s trusted publisher (ai-ecoverse/slicc-cli, ci.yml) in the package's settings on npmjs.com. `
    + `The next release moves ${rule.follow}; until then a maintainer can run npm dist-tag add ${name}@${version} ${rule.follow}`;
  annotate(`${name}@${rule.follow} not moved`, message, 'error');
  fail(`FAIL ${message}`, 4);
}

function check(pkg) {
  const rule = guarded[pkg.name];
  if (!rule?.tag) return;
  const refuse = (why) => fail(`refusing to publish ${pkg.name}@${pkg.version}; ${why}`);
  if (tag !== rule.tag) fail(`refusing to publish ${pkg.name} with the tag ${tag}; it only goes to ${rule.tag}, and ${rule.follow} follows it`);
  if (!isRelease(pkg.version)) refuse('its version must be a release x.y.z, with no prerelease or build part');
  if (Number(pkg.version.split('.')[0]) < LOWEST_MAJOR) refuse(`its major must be ${LOWEST_MAJOR} or more, since the majors below are SLICC six`);
  const pins = Object.entries(pkg.optionalDependencies || {}).filter(([name]) => !companions.has(name));
  if (!pins.length) refuse('it pins no platform package, so it names no slicc version');
  const strays = pins.filter(([name]) => !platformPackage.test(name)).map(([name]) => name);
  if (strays.length) refuse(`${strays.join(', ')} is not a platform package`);
  const clis = [...new Set(pins.map(([, version]) => version))];
  if (clis.length !== 1) refuse(`its platform packages pin different versions: ${clis.join(', ')}`);
  let want;
  try {
    want = sliccyVersion(clis[0]);
  } catch (error) {
    refuse(`its platform packages pin ${clis[0]}: ${error.message}`);
  }
  if (want !== pkg.version) refuse(`its platform packages pin slicc ${clis[0]}, which is ${pkg.name}@${want} (slicc's major + ${MAJOR_OFFSET}, the same minor and patch)`);
}

function npmTag(pkg) {
  if (dryRun && !guarded[pkg.name]?.tag && tag === 'latest' && pkg.version.includes('-')) return 'dry-run';
  return tag;
}

const packages = readdirSync(values.dir)
  .map((entry) => join(values.dir, entry))
  .map((dir) => ({ dir, pkg: JSON.parse(readFileSync(join(dir, 'package.json'), 'utf8')) }))
  .sort((a, b) => Number(Boolean(a.pkg.optionalDependencies)) - Number(Boolean(b.pkg.optionalDependencies)));

if (packages.length === 0) fail(`no packages in ${values.dir}`);
for (const { pkg } of packages) check(pkg);

if (!dryRun) minimumNpm();
let already = 0;
const skipped = [];
const waits = [];
const moves = [];
for (const { dir, pkg } of packages) {
  const rule = guarded[pkg.name];
  if (!dryRun && published(pkg.name, pkg.version)) {
    process.stdout.write(`${pkg.name}@${pkg.version} is already published\n`);
    already += 1;
    if (rule?.follow) await follow(pkg, rule, await distTags(pkg.name));
    continue;
  }
  const late = !dryRun || values['require-registry'] ? await requireDependencies(pkg) : '';
  const stays = rule?.follow ? `${pkg.name}@${tag} and ${pkg.name}@${rule.follow} stay on their previous versions` : `${pkg.name}@${tag} stays on its previous version`;
  if (late) {
    const message = `${pkg.name}@${pkg.version} not published; not on the registry: ${late}`;
    warn(`${tag}: ${message}`);
    annotate(`${pkg.name}@${tag} not published`, `${message}. ${stays} until the next release.`);
    skipped.push(`${pkg.name}@${pkg.version}`);
    continue;
  }
  let tags = {};
  if (!dryRun && rule?.follow) {
    tags = await distTags(pkg.name);
    if (newer(pkg, tags, rule.tag)) {
      const message = `${pkg.name}@${pkg.version} not published; ${pkg.name}@${tag} is already ${tags[tag]}, a newer release`;
      warn(`${tag}: ${message}`);
      annotate(`${pkg.name}@${tag} not published`, `${message}. ${stays}.`);
      skipped.push(`${pkg.name}@${pkg.version}`);
      continue;
    }
  }
  const args = ['publish', dir, '--access', 'public', '--tag', npmTag(pkg)];
  args.push(dryRun ? '--dry-run' : '--provenance');
  await publishPackage(pkg, args);
  if (rule?.follow && dryRun) moves.push(`${rule.follow} would move to ${pkg.name}@${pkg.version}`);
  else if (rule?.follow) await follow(pkg, rule, { ...tags, [rule.tag]: pkg.version });
}
const counts = dryRun ? `checked ${packages.length}` : `published ${packages.length - already - skipped.length}, ${already} already published`;
const tail = [...moves, ...waits].map((line) => `; ${line}`).join('');
if (skipped.length) {
  process.stdout.write(`npm-publish: PARTIAL ${tag}: ${counts}, skipped ${skipped.join(', ')} of ${packages.length} packages${tail}\n`);
} else {
  process.stdout.write(`npm-publish: PASS ${tag}: ${counts} of ${packages.length} packages${tail}\n`);
}
