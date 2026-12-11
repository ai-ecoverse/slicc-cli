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
    leg: { type: 'string' },
    cli: { type: 'string' },
    'dry-run': { type: 'boolean', default: false },
    'require-registry': { type: 'boolean', default: false },
  },
});
const dryRun = values['dry-run'];
const tag = values.tag;
const cli = values.cli ?? '';

const platforms = ['darwin', 'linux', 'windows'].flatMap((os) => ['amd64', 'arm64'].map((arch) => `@ai-ecoverse/slicc-${os}-${arch}`));
const legs = {
  slicc: ['@ai-ecoverse/slicc', '@ai-ecoverse/wasi-slicc', ...platforms],
  sliccy: ['sliccy'],
};
const companions = new Set(['@ai-ecoverse/slicc-jerk']);
const otherDeps = ['dependencies', 'peerDependencies', 'bundleDependencies', 'bundledDependencies', 'devDependencies'];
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
  return spawnSync(process.env.REAL_NPM || 'npm', args, { encoding: 'utf8', shell: process.platform === 'win32', ...options });
}

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, Math.max(0, ms)));

function plain(text) {
  const flat = String(text ?? '').replace(/[\u0000-\u001f\u007f-\u009f\u2028\u2029]+/g, ' ').trim().slice(0, 200);
  return flat || 'no reason given';
}

function minimumNpm() {
  const res = npm(['--version']);
  const found = (res.stdout ?? '').trim();
  const match = res.status === 0 ? found.match(/^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$/) : null;
  const [major, minor] = match ? [Number(match[1]), Number(match[2])] : [0, 0];
  const ok = major > 12 || (major === 12 && minor >= 2) || (major === 11 && minor >= 21);
  if (!ok) {
    fail(`npm ${plain(found)} can't move dist-tags through trusted publishing, which needs a stable ${distTagNpm}; nothing was published. Update the npm this runs (in the release job, node_modules/npm from package-lock.json)`);
  }
}

function npmDryRun() {
  const res = npm(['config', 'get', 'dry-run']);
  const value = (res.stdout ?? '').trim();
  if (res.status !== 0 || value !== 'false') {
    fail(`npm's dry-run config is ${plain(value)}, but npm-publish.mjs wasn't given --dry-run; refusing, since npm dist-tag ignores that config and would write. Pass --dry-run, or unset npm_config_dry_run`);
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
    await sleep(delay);
  }
}

function registry() {
  const configured = process.env.npm_config_registry || npm(['config', 'get', 'registry']).stdout.trim();
  return (configured || 'https://registry.npmjs.org/').replace(/\/+$/, '');
}

async function getJSON(url, timeoutMs) {
  try {
    const res = await fetch(url, {
      headers: { accept: 'application/json', 'cache-control': 'no-cache' },
      signal: AbortSignal.timeout(Math.max(1, timeoutMs)),
    });
    if (!res.ok) return { why: `HTTP ${res.status}`, status: res.status };
    return { body: await res.json() };
  } catch (error) {
    return { why: error.name === 'TimeoutError' ? `no answer in ${Math.round(timeoutMs / 1000)} s` : error.cause?.code ?? error.cause?.message ?? error.message };
  }
}

const docURL = (base, name, version) => `${base}/${name.replace('/', '%2f')}/${version}`;

function seconds(name, fallback, least) {
  const value = Number(process.env[name] ?? fallback);
  return Number.isFinite(value) ? Math.max(least, value) : fallback;
}

const pollMs = () => seconds('SLICC_REGISTRY_POLL_SECONDS', 30, 1) * 1000;

async function requireDependencies(pkg) {
  const deps = Object.entries(pkg.optionalDependencies || {}).filter(([name]) => !companions.has(name));
  if (!deps.length) return '';
  const base = registry();
  const waitSeconds = seconds('SLICC_REGISTRY_WAIT_SECONDS', 5400, 0);
  const start = Date.now();
  const deadline = start + waitSeconds * 1000;
  const waited = (what, names) => waits.push(`registry wait ${Math.round((Date.now() - start) / 1000)} s of ${waitSeconds} s, ${what} ${names.join(', ')}`);
  let late = [];
  for (;;) {
    const timeoutMs = Math.min(30000, Math.max(1000, deadline - Date.now()));
    const answers = await Promise.all(deps.map(async ([name, version]) => {
      const { body, why } = await getJSON(docURL(base, name, version), timeoutMs);
      if (why) return plain(why);
      return body?.version === version ? '' : plain(`answers ${body?.version ?? 'no version'}`);
    }));
    const missing = deps.flatMap(([name, version], i) => (answers[i] ? [`${name}@${version} (${answers[i]})`] : []));
    if (!missing.length) break;
    late = deps.flatMap(([name, version], i) => (answers[i] ? [`${name}@${version}`] : []));
    if (Date.now() >= deadline) {
      if (!dryRun) {
        waited('still missing', late);
        return missing.join(', ');
      }
      fail(`refusing to publish ${pkg.name}@${pkg.version}; not on the registry: ${missing.join(', ')}`, 3);
    }
    process.stdout.write(`waiting for ${missing.join(', ')} to appear on the registry\n`);
    await sleep(Math.min(pollMs(), Math.max(1000, deadline - Date.now())));
  }
  if (late.length) waited('last to appear', late);
  process.stdout.write(`every optional dependency of ${pkg.name}@${pkg.version} is on the registry\n`);
  return '';
}

function checkLeg(packages) {
  const names = legs[values.leg];
  if (!names) fail(`--leg must be ${Object.keys(legs).join(' or ')}`, 2);
  const valid = values.leg === 'sliccy' || !dryRun ? isRelease(cli) : compareVersions(cli, cli) !== null;
  if (!valid) fail(`--cli must be this release's slicc version${values.leg === 'sliccy' || !dryRun ? ', x.y.z' : ''}, not ${plain(JSON.stringify(cli))}`, 2);
  const want = values.leg === 'sliccy' ? sliccyVersion(cli) : cli;
  if (tag !== 'latest') {
    fail(`refusing to publish ${names[0]} with the tag ${tag}; it only goes to latest${values.leg === 'sliccy' ? ', and next follows it' : ''}`);
  }
  const got = packages.map(({ pkg }) => pkg.name);
  const expected = names.map((name) => `${name}@${want}`);
  const found = packages.map(({ pkg }) => `${plain(JSON.stringify(pkg.name))}@${plain(pkg.version)}`);
  if (got.length !== names.length || !names.every((name) => got.includes(name))) {
    fail(`refusing to publish ${values.dir}: the ${values.leg} leg of slicc ${cli} is exactly ${expected.join(', ')}, and it holds ${found.join(', ')}`);
  }
  for (const { pkg } of packages) {
    for (const field of ['tag', 'publishConfig', 'scripts']) {
      if (pkg[field] !== undefined) fail(`refusing to publish ${pkg.name}@${pkg.version}; its package.json sets ${field}, which would change how it is published`);
    }
    if (values.leg === 'sliccy') checkSliccy(pkg);
    else if (pkg.version !== want) fail(`refusing to publish ${pkg.name}@${pkg.version}; this release is slicc ${cli}`);
  }
}

function checkSliccy(pkg) {
  const refuse = (why) => fail(`refusing to publish ${pkg.name}@${pkg.version}; ${why}`);
  if (!isRelease(pkg.version)) refuse('its version must be a release x.y.z, with no prerelease or build part');
  if (Number(pkg.version.split('.')[0]) < LOWEST_MAJOR) refuse(`its major must be ${LOWEST_MAJOR} or more, since the majors below are SLICC six`);
  const want = sliccyVersion(cli);
  if (pkg.version !== want) refuse(`this release is slicc ${cli}, which is ${pkg.name}@${want} (slicc's major + ${MAJOR_OFFSET}, the same minor and patch)`);
  const extra = otherDeps.filter((field) => pkg[field] !== undefined);
  if (extra.length) refuse(`it sets ${extra.join(', ')}; it may only have optionalDependencies on the platform packages`);
  const pins = Object.entries(pkg.optionalDependencies || {}).filter(([name]) => !companions.has(name));
  const strays = pins.filter(([name]) => !platforms.includes(name)).map(([name]) => name);
  if (strays.length) refuse(`${strays.join(', ')} is not a platform package`);
  const absent = platforms.filter((name) => !pins.some(([pin]) => pin === name));
  if (absent.length) refuse(`it doesn't pin ${absent.join(', ')}; it must pin all ${platforms.length} platform packages`);
  const off = pins.filter(([, version]) => version !== cli).map(([name, version]) => `${name}@${plain(version)}`);
  if (off.length) refuse(`its platform pins ${off.join(', ')} aren't this release's slicc ${cli}`);
}

function npmTag(pkg) {
  if (dryRun && tag === 'latest' && pkg.version.includes('-')) return 'dry-run';
  return tag;
}

const sliccy = {
  deadline: 0,
  wrote: [],
  observed: 'not read yet',
};

const left = () => sliccy.deadline - Date.now();

function stop(why, hint = '') {
  const V = sliccyVersion(cli);
  const wrote = sliccy.wrote.length ? `This sliccy run ran ${sliccy.wrote.join(', then ')}` : 'This sliccy run wrote nothing to npm';
  const message = `${why}. ${wrote}. Last observed dist-tags: ${sliccy.observed}. ${hint}`
    + `Nothing more is moved automatically. Before any manual change, read npm dist-tag ls sliccy and git ls-remote --tags origin again. `
    + `If latest or next is newer than ${V}, or either can't be read for certain, move nothing and investigate. `
    + `If v${cli} isn't origin's newest release tag, or sliccy@${V} isn't on npm, leave the tags to the next release. `
    + `Only once sliccy@${V}'s provenance names ai-ecoverse/slicc-cli at the commit of origin's v${cli}, run npm dist-tag add sliccy@${V} <tag> for each tag that is older than ${V} or absent from a successful read, and for no other`;
  annotate('sliccy not released', message, 'error');
  fail(`FAIL ${message}`, 4);
}

function git(args) {
  const repo = process.env.SLICC_RELEASE_REPO || root;
  return spawnSync('git', ['-C', repo, ...args], {
    encoding: 'utf8',
    timeout: Math.max(5000, Math.min(60000, left())),
    env: { ...process.env, GIT_TERMINAL_PROMPT: '0' },
  });
}

function releaseTags() {
  const remote = git(['ls-remote', '--tags', 'origin', 'refs/tags/v*']);
  if (remote.status !== 0) return { why: `can't list origin's release tags (${plain(remote.stderr || remote.error?.message)})` };
  const tags = new Map();
  for (const line of remote.stdout.split('\n')) {
    const [sha, ref] = line.trim().split(/\s+/);
    const name = ref?.replace(/^refs\/tags\/v/, '');
    if (!sha || !name) continue;
    if (name.endsWith('^{}')) tags.set(name.slice(0, -3), sha);
    else if (!tags.has(name)) tags.set(name, sha);
  }
  const at = tags.get(cli);
  if (!at) return { why: `origin has no release tag v${cli}` };
  const head = git(['rev-parse', 'HEAD^{commit}']);
  if (head.status !== 0 || head.stdout.trim() !== at) return { why: `origin's v${cli} is ${at}, but this checkout is ${plain(head.stdout || head.stderr)}` };
  const local = git(['rev-parse', '-q', '--verify', `refs/tags/v${cli}^{commit}`]);
  if (local.status === 0 && local.stdout.trim() !== at) return { why: `the local tag v${cli} is ${plain(local.stdout)}, but origin's is ${at}` };
  const newest = [...tags.keys()].filter(isRelease).reduce((top, version) => (compareVersions(version, top) > 0 ? version : top), cli);
  return { newest };
}

function stillNewest() {
  const { why, newest } = releaseTags();
  if (why) stop(why);
  if (newest !== cli) stop(`origin has the release tag v${newest}, newer than v${cli}`);
}

async function readTags() {
  const url = `${registry()}/-/package/sliccy/dist-tags`;
  let why = '';
  while (left() > 0) {
    const got = await getJSON(url, Math.min(30000, Math.max(1000, left())));
    if (got.why) why = got.why;
    else if (!got.body || typeof got.body !== 'object' || Array.isArray(got.body)) why = 'the answer is not a JSON object';
    else {
      const tags = got.body;
      sliccy.observed = ['latest', 'next'].map((name) => `${name} ${plain(JSON.stringify(tags[name] ?? null))}`).join(', ');
      for (const name of ['latest', 'next']) {
        if (typeof tags[name] !== 'string' || compareVersions(tags[name], tags[name]) === null) stop(`sliccy@${name} on the registry is ${tags[name] === undefined ? 'missing' : plain(JSON.stringify(tags[name]))}, not a version`);
        if (compareVersions(tags[name], sliccyVersion(cli)) > 0) stop(`sliccy@${name} on the registry is ${tags[name]}, newer than ${sliccyVersion(cli)}`);
      }
      return tags;
    }
    await sleep(Math.min(pollMs(), left()));
  }
  stop(`can't read sliccy's dist-tags from the registry (${plain(why)})`);
}

async function onRegistry(V) {
  const url = docURL(registry(), 'sliccy', V);
  let why = '';
  while (left() > 0) {
    const got = await getJSON(url, Math.min(30000, Math.max(1000, left())));
    if (got.status === 404) return false;
    if (!got.why && got.body?.version === V) return true;
    why = got.why ?? `it answers ${plain(got.body?.version)}`;
    await sleep(Math.min(pollMs(), left()));
  }
  stop(`can't tell whether sliccy@${V} is on the registry (${plain(why)})`);
}

async function until(names, V) {
  for (;;) {
    const tags = await readTags();
    if (names.every((name) => tags[name] === V)) return;
    if (left() <= 0) stop(`the registry doesn't show ${names.map((name) => `sliccy@${name}`).join(' and ')} on ${V} within the time left`);
    await sleep(Math.min(pollMs(), left()));
  }
}

async function releaseSliccy(dir, pkg) {
  const V = pkg.version;
  const start = Date.now();
  sliccy.deadline = start + (seconds('SLICC_REGISTRY_WAIT_SECONDS', 5400, 0) + seconds('SLICC_TAG_WAIT_SECONDS', 120, 0)) * 1000;
  const first = releaseTags();
  if (first.why) fail(`refusing to publish sliccy@${V}: ${first.why}`);
  if (first.newest !== cli) {
    const message = `sliccy@${V} not published or promoted; origin's newest release tag is v${first.newest}, newer than v${cli}`;
    warn(`${tag}: ${message}`);
    annotate(`sliccy@${tag} not published`, `${message}. sliccy@latest and sliccy@next stay where they are.`);
    skipped.push(`sliccy@${V}`);
    return;
  }
  if (await onRegistry(V)) {
    already += 1;
    const tags = await readTags();
    if (tags.latest === V && tags.next === V) {
      process.stdout.write(`sliccy@${V} is already published, with latest and next on it\n`);
      moves.push(`latest and next on sliccy@${V}`);
      return;
    }
    stop(`sliccy@${V} is already on npm, but its dist-tags aren't both on it; this script promotes only a version it publishes itself`);
  }
  const late = await requireDependencies(pkg);
  if (late) {
    const message = `sliccy@${V} not published; not on the registry: ${late}`;
    warn(`${tag}: ${message}`);
    annotate(`sliccy@${tag} not published`, `${message}. sliccy@latest and sliccy@next stay where they are until the next release.`);
    skipped.push(`sliccy@${V}`);
    return;
  }
  await readTags();
  stillNewest();
  if (left() <= 0) stop(`no time is left to publish sliccy@${V}`);
  const args = ['publish', dir, '--access', 'public', '--tag', 'latest', '--provenance'];
  const res = npm(args);
  if (res.stdout) process.stdout.write(res.stdout);
  if (res.stderr) process.stderr.write(res.stderr);
  sliccy.wrote.push(`npm publish sliccy@${V} --tag latest (exit ${res.status ?? 'none'})`);
  if (res.status !== 0) stop(`npm publish sliccy@${V} --tag latest failed, and isn't retried, since a retry could move latest after a newer release; whether it reached the registry is unknown`);
  await until(['latest'], V);
  for (let attempt = 1; ; attempt += 1) {
    stillNewest();
    const tags = await readTags();
    if (tags.next === V) break;
    if (left() <= 0) stop(`no time is left to move sliccy@next to ${V}`);
    const move = npm(['dist-tag', 'add', `sliccy@${V}`, 'next']);
    if (move.stdout) process.stdout.write(move.stdout);
    if (move.stderr) process.stderr.write(move.stderr);
    sliccy.wrote.push(`npm dist-tag add sliccy@${V} next (exit ${move.status ?? 'none'})`);
    if (move.status === 0) break;
    if (attempt === 3) {
      stop(`npm dist-tag add sliccy@${V} next failed 3 times`, `If npm says the trusted publisher can't manage dist-tags, turn on "Allow npm dist-tag" for sliccy's trusted publisher (ai-ecoverse/slicc-cli, ci.yml) in the package's settings on npmjs.com. `);
    }
    await sleep(Math.min(pollMs(), left()));
  }
  await until(['latest', 'next'], V);
  process.stdout.write(`sliccy@${V} is published, and the registry shows latest and next on it\n`);
  moves.push(`latest and next on sliccy@${V}`);
}

const packages = readdirSync(values.dir)
  .map((entry) => join(values.dir, entry))
  .map((dir) => ({ dir, pkg: JSON.parse(readFileSync(join(dir, 'package.json'), 'utf8')) }))
  .sort((a, b) => Number(Boolean(a.pkg.optionalDependencies)) - Number(Boolean(b.pkg.optionalDependencies)));

if (packages.length === 0) fail(`no packages in ${values.dir}`);
checkLeg(packages);

if (!dryRun) {
  minimumNpm();
  npmDryRun();
}
let already = 0;
const skipped = [];
const waits = [];
const moves = [];
if (values.leg === 'sliccy' && !dryRun) {
  await releaseSliccy(packages[0].dir, packages[0].pkg);
} else {
  for (const { dir, pkg } of packages) {
    if (!dryRun && published(pkg.name, pkg.version)) {
      process.stdout.write(`${pkg.name}@${pkg.version} is already published\n`);
      already += 1;
      continue;
    }
    if (values['require-registry'] && values.leg === 'sliccy') await requireDependencies(pkg);
    const args = ['publish', dir, '--access', 'public', '--tag', npmTag(pkg)];
    args.push(dryRun ? '--dry-run' : '--provenance');
    await publishPackage(pkg, args);
    if (values.leg === 'sliccy') moves.push(`latest and next would move to ${pkg.name}@${pkg.version}`);
  }
}
const counts = dryRun ? `checked ${packages.length}` : `published ${packages.length - already - skipped.length}, ${already} already published`;
const tail = [...moves, ...waits].map((line) => `; ${line}`).join('');
if (skipped.length) {
  process.stdout.write(`npm-publish: PARTIAL ${tag}: ${counts}, skipped ${skipped.join(', ')} of ${packages.length} packages${tail}\n`);
} else {
  process.stdout.write(`npm-publish: PASS ${tag}: ${counts} of ${packages.length} packages${tail}\n`);
}
