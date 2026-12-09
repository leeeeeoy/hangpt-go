import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { cpSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';

const [sourceArg, limit] = process.argv.slice(2);
if (process.argv.length !== 4 || !['phase1', '1', '2', '4'].includes(limit)) {
  throw new Error('Usage: node scripts/argon2id-http-experiment.mjs <source-directory> <phase1|1|2|4>');
}

const source = resolve(sourceArg);
const scratch = mkdtempSync(join(tmpdir(), 'hangpt-argon-http-'));
const project = 'hangpt-argon-http-' + process.pid + '-' + randomBytes(3).toString('hex');
const env = { ...process.env };
for (const key of ['APP_PORT', 'POSTGRES_PORT', 'POSTGRES_DB', 'POSTGRES_USER', 'POSTGRES_PASSWORD', 'JWT_SECRET']) {
  delete env[key];
}
const port = 18417;
const password = randomBytes(24).toString('hex');
const work = join(scratch, 'source');
const envFile = join(scratch, 'env');

function requireLocalDocker() {
  let host = env.DOCKER_CONTEXT ? undefined : env.DOCKER_HOST;
  if (!host) {
    const inspection = spawnSync('docker', ['context', 'inspect', '--format', '{{.Endpoints.docker.Host}}'],
      { env, encoding: 'utf8', timeout: 10000 });
    if (inspection.error) throw inspection.error;
    if (inspection.status !== 0) throw new Error('Unable to inspect the active Docker context');
    host = inspection.stdout.trim();
  }
  assert.match(host, /^(unix|npipe):\/\//, 'The HTTP experiment requires a local Docker socket');
}

function compose(args, input, timeout = 20000) {
  const res = spawnSync('docker', ['compose', '-p', project, '--env-file', envFile,
    '-f', 'compose.local.yaml', ...args], { cwd: work, env, input, encoding: 'utf8', timeout });
  if (res.error) throw res.error;
  if (res.status !== 0) throw new Error(`Docker Compose ${args[0]} failed (status ${res.status}): ${res.stderr}`);
  return res.stdout;
}

function replaceOnce(path, before, after) {
  const text = readFileSync(path, 'utf8');
  assert.equal(text.split(before).length, 2, `unexpected source layout: ${path}`);
  writeFileSync(path, text.replace(before, after));
}

function memory() {
  const values = compose(['exec', '-T', 'api', 'cat', '/sys/fs/cgroup/memory.current', '/sys/fs/cgroup/memory.peak'])
    .trim().split(/\s+/).map(Number);
  assert.equal(values.length, 2);
  assert.ok(values.every(value => Number.isSafeInteger(value) && value > 0));
  return { current: values[0], peak: values[1] };
}

async function login() {
  const start = performance.now();
  const response = await fetch(`http://127.0.0.1:${port}/auth/login`, {
    method: 'POST', headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ username: 'argon-fixture', password }),
    signal: AbortSignal.timeout(3000), redirect: 'error',
  });
  await response.arrayBuffer();
  return { status: response.status, id: response.headers.get('X-Request-ID'), ms: performance.now() - start };
}

let composeStarted = false;
try {
  requireLocalDocker();
  mkdirSync(work);
  for (const path of ['cmd', 'internal', 'db', 'go.mod', 'go.sum', 'Dockerfile', '.dockerignore', 'compose.local.yaml']) {
    cpSync(join(source, path), join(work, path), { recursive: true });
  }
  const init = join(work, 'cmd/api/main.go');
  if (limit === 'phase1') {
    assert.ok(readFileSync(init, 'utf8').includes('}, time.Now)'), 'phase1 requires the pre-semaphore source');
  } else {
    replaceOnce(init, '}, time.Now, 2)', `}, time.Now, ${limit})`);
  }
  replaceOnce(join(work, 'internal/auth/http.go'), 'verifyPassword: argon2id.ComparePasswordAndHash,',
    'verifyPassword: observeExperimentHash(argon2id.ComparePasswordAndHash),');
  writeFileSync(join(work, 'internal/auth/experiment_observe.go'), `package auth

import (
	"log"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

func observeExperimentHash(verify func(string, string) (bool, error)) func(string, string) (bool, error) {
	var active atomic.Int64
	return func(password, hash string) (bool, error) {
		log.Printf("experiment_hash_start active=%d", active.Add(1))
		start := time.Now()
		match, err := verify(password, hash)
		elapsed := time.Since(start)
		active.Add(-1)
		current, readErr := os.ReadFile("/sys/fs/cgroup/memory.current")
		if readErr != nil {
			log.Printf("experiment_memory_sample_failed")
		}
		log.Printf("experiment_hash_end us=%d current=%s", elapsed.Microseconds(), strings.TrimSpace(string(current)))
		return match, err
	}
}
`);
  writeFileSync(envFile, [
    `APP_PORT=${port}`, 'POSTGRES_PORT=15477', 'POSTGRES_DB=experiment', 'POSTGRES_USER=experiment',
    `POSTGRES_PASSWORD=${randomBytes(24).toString('hex')}`, `JWT_SECRET=${randomBytes(32).toString('hex')}`, '',
  ].join('\n'), { mode: 0o600 });
  composeStarted = true;
  compose(['up', '-d', '--build', '--wait', '--wait-timeout', '60'], undefined, 180000);
  compose(['exec', '-T', 'api', 'hangpt', 'create-admin', 'argon-fixture'], password + '\n');
  const warm = await fetch(`http://127.0.0.1:${port}/`, { signal: AbortSignal.timeout(3000), redirect: 'error' });
  assert.equal(warm.status, 200);
  await warm.arrayBuffer();

  const idle = memory();
  const rows = await Promise.all(Array.from({ length: 8 }, login));
  await sleep(500);
  const after = memory();
  const logs = compose(['logs', '--no-color', '--no-log-prefix', 'api']);
  const starts = Array.from(logs.matchAll(/experiment_hash_start active=(\d+)/g), match => Number(match[1]));
  const ends = Array.from(logs.matchAll(/experiment_hash_end us=(\d+) current=(\d+)/g),
    match => ({ ms: Number(match[1]) / 1000, memory: Number(match[2]) }));
  const httpLogs = logs.split('\n').filter(line => line.startsWith('{')).map(line => JSON.parse(line));
  const byID = new Map(httpLogs.map(entry => [entry.request_id, entry]));
  const http = Object.fromEntries([200, 401, 429, 503].map(status => {
    const times = rows.filter(row => row.status === status).map(row => row.ms);
    return [status, { count: times.length, ...percentiles(times) }];
  }));
  assert.ok(rows.every(row => byID.has(row.id) && Object.hasOwn(http, row.status)));
  assert.equal(http[401].count, 0, 'The experiment uses a valid password in every request');
  const limited = rows.filter(row => byID.get(row.id).login_rate_outcome === 'limited').length;
  const saturated = rows.filter(row => byID.get(row.id).login_hash_outcome === 'saturated').length;
  assert.equal(limited, http[429].count);
  assert.equal(saturated, http[503].count);
  assert.equal(starts.length, ends.length);
  assert.equal(ends.length, http[200].count + http[401].count);
  assert.ok(ends.length > 0 && after.peak >= idle.peak);
  const maxActive = Math.max(...starts);
  if (limit !== 'phase1') assert.ok(maxActive <= Number(limit));
  console.log(JSON.stringify({
    limit, sent: rows.length, http, limited, saturated,
    hash: { started: starts.length, completed: ends.length, maxActive, ...percentiles(ends.map(end => end.ms)) },
    memoryBytes: { idle: idle.current, maxSampleDuringHash: Math.max(...ends.map(end => end.memory)),
      peak: after.peak, after500ms: after.current },
  }));
} finally {
  try {
    if (composeStarted) compose(['down', '--volumes', '--rmi', 'local'], undefined, 60000);
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}

function percentiles(times) {
  times.sort((a, b) => a - b);
  const at = p => times.length ? Number(times[Math.ceil(times.length * p) - 1].toFixed(2)) : null;
  return { p50ms: at(0.50), p95ms: at(0.95) };
}
