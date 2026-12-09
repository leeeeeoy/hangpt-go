import { readFile } from 'node:fs/promises';
import { Agent, request } from 'node:http';
import { setTimeout as sleep } from 'node:timers/promises';

const [port, username, passwordFile] = process.argv.slice(2);
if (process.argv.length !== 5 || !/^[0-9]{1,5}$/.test(port) || Number(port) < 1 || Number(port) > 65535 || !username || !passwordFile) {
  throw new Error('Usage: node scripts/login-baseline.mjs <local-port> <test-username> <password-file>');
}

const password = (await readFile(passwordFile, 'utf8')).replace(/\n$/, '').replace(/\r$/, '');
if (!password) throw new Error('The test password file is empty');

const url = 'http://127.0.0.1:' + Number(port) + '/auth/login';
const body = JSON.stringify({ username, password });
const agent = new Agent({ keepAlive: true });

function login(start) {
  const sentAt = performance.now();
  return new Promise((resolve, reject) => {
    const req = request(url, {
      agent,
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'Content-Length': Buffer.byteLength(body) },
      signal: AbortSignal.timeout(3000),
    }, response => {
      response.on('error', reject);
      response.on('end', () => {
        const status = response.statusCode;
        if (status !== 200 && status !== 429 && status !== 503) {
          reject(new Error('Unexpected login status: ' + status));
          return;
        }
        resolve({ status, startMs: sentAt - start, latencyMs: performance.now() - sentAt });
      });
      response.resume();
    });
    req.on('error', reject);
    req.end(body);
  });
}

async function measure(count, intervalMs, maxInFlight) {
  const start = performance.now();
  const rows = [];
  const pending = new Set();
  let peakInFlight = 0;
  let failure;

  for (let i = 0; i < count; i++) {
    const pause = start + i * intervalMs - performance.now();
    if (pause > 0) await sleep(pause);
    if (failure) break;
    if (pending.size >= maxInFlight) {
      failure = new Error('Stopped at the configured in-flight request limit');
      break;
    }
    const request = login(start)
      .then(row => rows.push(row))
      .catch(error => { failure ??= error; })
      .finally(() => pending.delete(request));
    pending.add(request);
    peakInFlight = Math.max(peakInFlight, pending.size);
  }

  await Promise.all(pending);
  if (failure) throw failure;
  const remaining = start + count * intervalMs - performance.now();
  if (remaining > 0) await sleep(remaining);
  return { rows, peakInFlight, elapsedMs: performance.now() - start };
}

function summarize(phase, { rows, peakInFlight, elapsedMs }, windowMs) {
  const responses = {};
  const latencyMs = {};
  for (const status of [200, 429, 503]) {
    const samples = rows.filter(row => row.status === status)
      .map(row => row.latencyMs).sort((a, b) => a - b);
    const percentile = p => samples.length ? Number(samples[Math.ceil(samples.length * p) - 1].toFixed(2)) : null;
    responses[status] = samples.length;
    latencyMs[status] = { p50: percentile(0.5), p95: percentile(0.95) };
  }
  console.log(JSON.stringify({
    phase, count: rows.length, responses, latencyMs, peakInFlight,
    elapsedMs: Number(elapsedMs.toFixed(2)),
    successesPerSecond: windowMs === null ? null : responses[200] * 1000 / windowMs,
  }));
}

summarize('burst', await measure(8, 0, 8), null);
await sleep(5200);
const sustained = await measure(160, 125, 4);
summarize('sustained', sustained, 20000);
summarize('sustained-after-first-5s', {
  rows: sustained.rows.filter(row => row.startMs >= 5000 && row.startMs < 20000),
  peakInFlight: sustained.peakInFlight,
  elapsedMs: sustained.elapsedMs - 5000,
}, 15000);
