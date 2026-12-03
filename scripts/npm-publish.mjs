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

const platforms = ['darwin', 'linux', 'windows'].flatMap((os) => ['amd64', 'arm64'].map((arch) => `@ai-ecoverse/slicc-${os}-${arch}`));
const known = new Set(['@ai-ecoverse/slicc', '@ai-ecoverse/wasi-slicc', 'sliccy', ...platforms]);
const guarded = {
  sliccy: { tag: 'latest', tags: ['latest', 'next'], skipLate: true },
};
const companions = new Set(['@ai-ecoverse/slicc-jerk']);
const otherDeps = ['dependencies', 'peerDependencies', 'bundleDependencies', 'bundledDependencies', 'devDependencies'];
const provenance = 'https://slsa.dev/provenance/v1';
const repositoryUrl = 'git+https://github.com/ai-ecoverse/slicc-cli.git';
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

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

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

function plain(text) {
  const flat = String(text ?? '').replace(/[\u0000-\u001f\u007f-\u009f\u2028\u2029]+/g, ' ').trim().slice(0, 200);
  return flat || 'no reason given';
}

function reason(error, timeoutMs) {
  return error.name === 'TimeoutError' ? `no answer in ${Math.round(timeoutMs / 1000)} s` : error.cause?.code ?? error.cause?.message ?? error.message;
}

async function getJSON(url, timeoutMs) {
  try {
    const res = await fetch(url, {
      headers: { accept: 'application/json', 'cache-control': 'no-cache' },
      signal: AbortSignal.timeout(timeoutMs),
    });
    if (!res.ok) return { why: `HTTP ${res.status}`, status: res.status };
    return { body: await res.json() };
  } catch (error) {
    return { why: reason(error, timeoutMs) };
  }
}

const docURL = (base, name, version) => `${base}/${name.replace('/', '%2f')}/${version}`;

async function onRegistry(base, name, version, timeoutMs) {
  const { body, why } = await getJSON(docURL(base, name, version), timeoutMs);
  if (why) return plain(why);
  return body?.version === version ? '' : plain(`answers ${body?.version ?? 'no version'}`);
}

function seconds(name, fallback, least) {
  const value = Number(process.env[name] ?? fallback);
  return Number.isFinite(value) ? Math.max(least, value) : fallback;
}

const pollMs = () => seconds('SLICC_REGISTRY_POLL_SECONDS', 30, 1) * 1000;
const tagWaitMs = () => seconds('SLICC_TAG_WAIT_SECONDS', 120, 0) * 1000;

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
    await sleep(Math.min(pollMs(), Math.max(1000, deadline - Date.now())));
  }
  if (late.length) waited('last to appear', late);
  process.stdout.write(`every optional dependency of ${pkg.name}@${pkg.version} is on the registry\n`);
  return '';
}

function git(args) {
  const repo = process.env.SLICC_RELEASE_REPO || root;
  const res = spawnSync('git', ['-C', repo, ...args], { encoding: 'utf8', timeout: 60000, env: { ...process.env, GIT_TERMINAL_PROMPT: '0' } });
  if (res.status !== 0) {
    fail(`can't list slicc-cli's release tags (git ${args.join(' ')}: ${plain(res.stderr || res.error?.message)}); refusing to move sliccy's dist-tags without them`);
  }
  return res.stdout;
}

function releaseTags() {
  const local = git(['tag', '--list', 'v*']).split('\n').map((line) => line.trim());
  const remote = git(['ls-remote', '--tags', '--refs', 'origin', 'refs/tags/v*']).split('\n').map((line) => line.split('refs/tags/')[1]?.trim());
  return [...new Set([...local, ...remote])].filter((name) => name && isRelease(name.slice(1))).map((name) => name.slice(1));
}

function newest(pkg, cli) {
  const tags = releaseTags();
  if (!tags.includes(cli)) fail(`slicc-cli has no release tag v${cli}, the slicc version ${pkg.name}@${pkg.version} runs; refusing to move ${pkg.name}'s dist-tags`);
  return tags.reduce((top, version) => (compareVersions(version, top) > 0 ? version : top), cli);
}

function cliOf(pkg) {
  return Object.entries(pkg.optionalDependencies).find(([name]) => platforms.includes(name))[1];
}

async function readTags(pkg) {
  const url = `${registry()}/-/package/${pkg.name.replace('/', '%2f')}/dist-tags`;
  let why = '';
  for (let attempt = 1; attempt <= 3; attempt += 1) {
    const got = await getJSON(url, 30000);
    if (got.why) why = got.why;
    else if (!got.body || typeof got.body !== 'object' || Array.isArray(got.body)) why = 'the answer is not a JSON object';
    else return checkTags(pkg, got.body);
    if (attempt < 3) await sleep(pollMs());
  }
  fail(`can't read the dist-tags of ${pkg.name} from the registry (${plain(why)}); refusing to go on without them`);
}

function checkTags(pkg, tags) {
  for (const name of guarded[pkg.name].tags) {
    const value = tags[name];
    if (typeof value !== 'string' || compareVersions(value, value) === null) {
      fail(`${pkg.name}@${name} on the registry is ${value === undefined ? 'missing' : plain(JSON.stringify(value))}, not a version; refusing to go on, since ${pkg.name} has had both tags for a long time`);
    }
    if (compareVersions(value, pkg.version) > 0) {
      const message = `${pkg.name}@${name} on the registry is ${value}, newer than ${pkg.version}, the mapping of slicc-cli's newest release tag; something outside this release wrote it. Nothing was moved; check ${pkg.name}'s dist-tags`;
      annotate(`${pkg.name}@${name} is ahead`, message, 'error');
      fail(`FAIL ${message}`, 4);
    }
  }
  return tags;
}

const observed = (pkg, tags) => guarded[pkg.name].tags.map((name) => `${name} ${tags[name]}`).join(', ');

function mismatch(pkg, body) {
  if (!body || typeof body !== 'object') return 'the answer is not a JSON object';
  if (body.name !== pkg.name || body.version !== pkg.version) return `it answers ${plain(`${body.name}@${body.version}`)}`;
  const want = Object.entries(pkg.optionalDependencies).filter(([name]) => platforms.includes(name)).sort();
  const pins = Object.entries(body.optionalDependencies || {}).filter(([name]) => !companions.has(name)).sort();
  if (JSON.stringify(pins) !== JSON.stringify(want)) return `its platform pins are ${plain(JSON.stringify(Object.fromEntries(pins)))}, not this release's`;
  const extra = otherDeps.filter((field) => body[field] && Object.keys(body[field]).length);
  if (extra.length) return `it has ${extra.join(', ')}`;
  if (body.repository?.url !== repositoryUrl) return `its repository is ${plain(body.repository?.url)}`;
  if (body.dist?.attestations?.provenance?.predicateType !== provenance) return 'it has no provenance attestation';
  return '';
}

async function verifyArtifact(pkg) {
  const base = registry();
  const deadline = Date.now() + tagWaitMs();
  for (;;) {
    const { body, why } = await getJSON(docURL(base, pkg.name, pkg.version), 30000);
    if (!why) {
      const wrong = mismatch(pkg, body);
      if (!wrong) break;
      fail(`refusing to move ${pkg.name}'s dist-tags: ${pkg.name}@${pkg.version} on the registry is not this release's artifact; ${wrong}`);
    }
    if (Date.now() >= deadline) fail(`refusing to move ${pkg.name}'s dist-tags: can't read ${pkg.name}@${pkg.version} from the registry (${plain(why)})`);
    await sleep(Math.min(pollMs(), Math.max(1000, deadline - Date.now())));
  }
  process.stdout.write(`${pkg.name}@${pkg.version} on the registry pins this release's platform packages and has provenance\n`);
}

function moveFailed(pkg, name, tags, why) {
  const message = `${pkg.name}@${pkg.version} is on npm, but ${why}; last observed ${observed(pkg, tags)}. `
    + `If npm says the trusted publisher can't manage dist-tags, turn on "Allow npm dist-tag" for ${pkg.name}'s trusted publisher (ai-ecoverse/slicc-cli, ci.yml) in the package's settings on npmjs.com. `
    + `The next release moves both tags. To repair by hand, first check npm dist-tag ls ${pkg.name} and that v${cliOf(pkg)} is still slicc-cli's newest release, then run npm dist-tag add ${pkg.name}@${pkg.version} ${name} for each tag that is behind`;
  annotate(`${pkg.name}@${name} not moved`, message, 'error');
  fail(`FAIL ${message}`, 4);
}

function stillNewest(pkg, cli) {
  const top = newest(pkg, cli);
  if (compareVersions(top, cli) > 0) {
    const message = `slicc-cli's release v${top} appeared while ${pkg.name}@${pkg.version} (slicc ${cli}) was being released; nothing more was moved, and the newer release moves ${pkg.name}'s tags`;
    annotate(`${pkg.name} superseded`, message, 'error');
    fail(`FAIL ${message}`, 4);
  }
}

async function promote(pkg, cli, name) {
  let tags = {};
  for (let attempt = 1; attempt <= 3; attempt += 1) {
    stillNewest(pkg, cli);
    tags = await readTags(pkg);
    if (tags[name] === pkg.version) return;
    const res = npm(['dist-tag', 'add', `${pkg.name}@${pkg.version}`, name]);
    if (res.stdout) process.stdout.write(res.stdout);
    if (res.stderr) process.stderr.write(res.stderr);
    if (res.status === 0) {
      process.stdout.write(`moved ${pkg.name}@${name} from ${tags[name]} to ${pkg.version}\n`);
      return;
    }
    if (attempt < 3) {
      process.stdout.write(`retrying npm dist-tag add ${pkg.name}@${pkg.version} ${name} in ${pollMs() / 1000} s\n`);
      await sleep(pollMs());
    }
  }
  moveFailed(pkg, name, tags, `npm dist-tag add ${pkg.name}@${pkg.version} ${name} failed 3 times`);
}

async function settle(pkg, names) {
  const deadline = Date.now() + tagWaitMs();
  for (;;) {
    const tags = await readTags(pkg);
    const behind = names.filter((name) => tags[name] !== pkg.version);
    if (!behind.length) return tags;
    if (Date.now() >= deadline) return tags;
    await sleep(Math.min(pollMs(), Math.max(1000, deadline - Date.now())));
  }
}

async function releaseGuarded(dir, pkg, rule) {
  const cli = cliOf(pkg);
  const top = newest(pkg, cli);
  const stays = `${pkg.name}@${rule.tags.join(` and ${pkg.name}@`)} stay where they are`;
  if (compareVersions(top, cli) > 0) {
    const message = `${pkg.name}@${pkg.version} not published or promoted; slicc-cli's newest release is v${top} (${pkg.name}@${sliccyVersion(top)}), newer than slicc ${cli}`;
    warn(`${tag}: ${message}`);
    annotate(`${pkg.name}@${tag} not published`, `${message}. ${stays}.`);
    skipped.push(`${pkg.name}@${pkg.version}`);
    return;
  }
  let fresh = false;
  if (published(pkg.name, pkg.version)) {
    process.stdout.write(`${pkg.name}@${pkg.version} is already published\n`);
    already += 1;
  } else {
    const late = await requireDependencies(pkg);
    if (late) {
      const message = `${pkg.name}@${pkg.version} not published; not on the registry: ${late}`;
      warn(`${tag}: ${message}`);
      annotate(`${pkg.name}@${tag} not published`, `${message}. ${stays} until the next release.`);
      skipped.push(`${pkg.name}@${pkg.version}`);
      return;
    }
    stillNewest(pkg, cli);
    await readTags(pkg);
    await publishPackage(pkg, ['publish', dir, '--access', 'public', '--tag', tag, '--provenance']);
    fresh = true;
  }
  await verifyArtifact(pkg);
  if (fresh) await settle(pkg, [tag]);
  for (const name of rule.tags) await promote(pkg, cli, name);
  const tags = await settle(pkg, rule.tags);
  const behind = rule.tags.filter((name) => tags[name] !== pkg.version);
  if (behind.length) moveFailed(pkg, behind[0], tags, `the registry still doesn't show ${behind.map((name) => `${pkg.name}@${name}`).join(' and ')} on ${pkg.version} after ${tagWaitMs() / 1000} s`);
  moves.push(`${rule.tags.join(' and ')} on ${pkg.name}@${pkg.version}`);
}

function check(pkg) {
  if (!known.has(pkg.name)) fail(`refusing to publish ${plain(JSON.stringify(pkg.name))}; npm-publish.mjs only publishes ${[...known].join(', ')}`);
  for (const field of ['tag', 'publishConfig']) {
    if (pkg[field] !== undefined) fail(`refusing to publish ${pkg.name}@${pkg.version}; its package.json sets ${field}, which would override how it is published`);
  }
  const rule = guarded[pkg.name];
  if (!rule?.tag) return;
  const refuse = (why) => fail(`refusing to publish ${pkg.name}@${pkg.version}; ${why}`);
  if (tag !== rule.tag) fail(`refusing to publish ${pkg.name} with the tag ${tag}; it only goes to ${rule.tag}, and ${rule.tags.filter((name) => name !== rule.tag).join(', ')} follows it`);
  if (!isRelease(pkg.version)) refuse('its version must be a release x.y.z, with no prerelease or build part');
  if (Number(pkg.version.split('.')[0]) < LOWEST_MAJOR) refuse(`its major must be ${LOWEST_MAJOR} or more, since the majors below are SLICC six`);
  const extra = otherDeps.filter((field) => pkg[field] !== undefined);
  if (extra.length) refuse(`it sets ${extra.join(', ')}; it may only have optionalDependencies on the platform packages`);
  const pins = Object.entries(pkg.optionalDependencies || {}).filter(([name]) => !companions.has(name));
  const strays = pins.filter(([name]) => !platforms.includes(name)).map(([name]) => name);
  if (strays.length) refuse(`${strays.join(', ')} is not a platform package`);
  const absent = platforms.filter((name) => !pins.some(([pin]) => pin === name));
  if (absent.length) refuse(`it doesn't pin ${absent.join(', ')}; it must pin all ${platforms.length} platform packages`);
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

if (!dryRun) {
  minimumNpm();
  npmDryRun();
}
let already = 0;
const skipped = [];
const waits = [];
const moves = [];
for (const { dir, pkg } of packages) {
  const rule = guarded[pkg.name];
  if (rule?.tags && !dryRun) {
    await releaseGuarded(dir, pkg, rule);
    continue;
  }
  if (!dryRun && published(pkg.name, pkg.version)) {
    process.stdout.write(`${pkg.name}@${pkg.version} is already published\n`);
    already += 1;
    continue;
  }
  if (values['require-registry']) await requireDependencies(pkg);
  const args = ['publish', dir, '--access', 'public', '--tag', npmTag(pkg)];
  args.push(dryRun ? '--dry-run' : '--provenance');
  await publishPackage(pkg, args);
  if (rule?.tags) moves.push(`${rule.tags.join(' and ')} would move to ${pkg.name}@${pkg.version}`);
}
const counts = dryRun ? `checked ${packages.length}` : `published ${packages.length - already - skipped.length}, ${already} already published`;
const tail = [...moves, ...waits].map((line) => `; ${line}`).join('');
if (skipped.length) {
  process.stdout.write(`npm-publish: PARTIAL ${tag}: ${counts}, skipped ${skipped.join(', ')} of ${packages.length} packages${tail}\n`);
} else {
  process.stdout.write(`npm-publish: PASS ${tag}: ${counts} of ${packages.length} packages${tail}\n`);
}
