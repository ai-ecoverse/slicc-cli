#!/usr/bin/env node
import { execFileSync } from 'node:child_process';
import { existsSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { isMain } from './is-main.mjs';

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const usage = 'usage: shard-times.mjs [--out <file>] (--run <CI run id> [--repo <owner/name>] | <platform>=<go test -v log>...)';

export function parseLog(text) {
  const times = {};
  const ran = new Set();
  const groups = new Map();
  for (const raw of text.split(/\r?\n/)) {
    const stamp = raw.match(/^(\S+Z) /);
    const at = Date.parse(stamp?.[1]);
    const line = raw.slice(stamp?.[0].length ?? 0);
    const start = line.match(/^=== RUN\s+(Test\w+)\s*$/);
    if (start) groups.set(start[1], { start: at, parallel: false });
    const pause = line.match(/^=== PAUSE\s+(Test\w+)\//);
    if (pause && groups.has(pause[1])) groups.get(pause[1]).parallel = true;
    const m = line.match(/^\s*--- (PASS|FAIL|SKIP): (Test\w+)(\/\S+)? \(([0-9.]+)s\)/);
    if (!m) continue;
    const [, result, name, child, seconds] = m;
    if (!child) {
      times[name] = Math.max(times[name] ?? 0, Number(seconds));
      if (result !== 'SKIP') ran.add(name);
    }
    const group = groups.get(name);
    if (group?.parallel) {
      if (!Number.isFinite(at - group.start)) throw new Error(`need timestamped logs to measure parallel subtests of ${name}`);
      times[name] = Math.max(times[name] ?? 0, (at - group.start) / 1000);
    }
  }
  return { times, ran };
}

export function platformOf(jobName) {
  return /^(ci \/ )?test \([0-9]+\)$/.test(String(jobName)) ? 'linux' : '';
}

export function merge(existing, logs) {
  const out = { ...existing };
  const fresh = {};
  for (const [os, text] of logs) {
    const { times, ran } = parseLog(text);
    const f = (fresh[os] ??= { times: {}, ran: new Set() });
    for (const [n, sec] of Object.entries(times)) {
      if (ran.has(n) || !f.ran.has(n)) f.times[n] = sec;
    }
    for (const n of ran) f.ran.add(n);
  }
  for (const [os, { times, ran }] of Object.entries(fresh)) {
    if (Object.keys(times).length === 0) throw new Error(`no test timings in the ${os} logs; run go test with -v`);
    const before = existing[os] ?? {};
    const pick = (n) => (ran.has(n) || typeof before[n] !== 'number' ? times[n] : before[n]);
    out[os] = Object.fromEntries(
      Object.keys(times)
        .sort()
        .map((n) => [n, Math.round(pick(n) * 10) / 10]),
    );
  }
  return Object.fromEntries(Object.keys(out).sort().map((os) => [os, out[os]]));
}

function gh(args) {
  return execFileSync('gh', args, { encoding: 'utf8', maxBuffer: 256 * 1024 * 1024 });
}

function runLogs(run, repo) {
  const jobs = JSON.parse(gh(['api', '--paginate', '--slurp', `repos/${repo}/actions/runs/${run}/jobs?per_page=100`])).flatMap((p) => p.jobs);
  const logs = [];
  for (const job of jobs) {
    const os = platformOf(job.name);
    if (!os) continue;
    if (job.status !== 'completed') throw new Error(`${job.name} has not finished`);
    const path = `repos/${repo}/actions/jobs/${job.id}/logs`;
    let text;
    try {
      text = gh(['api', '--allow-escape-sequences', path]);
    } catch {
      text = gh(['api', path]);
    }
    logs.push([os, text]);
  }
  if (logs.length === 0) throw new Error(`run ${run} has no test jobs`);
  return logs;
}

if (isMain(import.meta.url)) {
  const args = process.argv.slice(2);
  let out = join(root, 'test', 'integration', 'shard-times.json');
  let run = '';
  let repo = 'ai-ecoverse/slicc-cli';
  const files = [];
  try {
    for (let i = 0; i < args.length; i += 1) {
      const a = args[i];
      if (a === '--out' || a === '--run' || a === '--repo') {
        const v = args[++i];
        if (!v) throw new Error(`${a} needs a value`);
        if (a === '--out') out = v;
        else if (a === '--run') run = v;
        else repo = v;
      } else if (/^[a-z0-9]+=./.test(a)) {
        const at = a.indexOf('=');
        files.push([a.slice(0, at), a.slice(at + 1)]);
      } else throw new Error(`unknown argument ${a}`);
    }
    if (Boolean(run) === files.length > 0) throw new Error('give either --run or log files');
    const logs = run ? runLogs(run, repo) : files.map(([os, f]) => [os, readFileSync(f, 'utf8')]);
    const existing = existsSync(out) ? JSON.parse(readFileSync(out, 'utf8')) : {};
    const merged = merge(existing, logs);
    writeFileSync(out, JSON.stringify(merged, null, 2) + '\n');
    for (const [os, times] of Object.entries(merged)) {
      const total = Object.values(times).reduce((a, b) => a + b, 0);
      process.stdout.write(`${os}: ${Object.keys(times).length} tests, ${Math.round(total)} s\n`);
    }
  } catch (err) {
    process.stderr.write(`shard-times: ${err.message}\n${usage}\n`);
    process.exit(2);
  }
}
