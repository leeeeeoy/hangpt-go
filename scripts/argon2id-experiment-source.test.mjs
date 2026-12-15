import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { test } from 'node:test';

import { prepareExperimentSource, setExperimentHashLimit } from './argon2id-experiment-source.mjs';

const root = fileURLToPath(new URL('..', import.meta.url));
const phase1Ref = '48231fd5b2f2f6851e9779a57b7adcc0355f297c';
const mainPath = 'cmd/api/main.go';
const authPath = 'internal/auth/http.go';
const loginPath = 'internal/auth/login.go';
const observerPath = 'internal/auth/experiment_observe.go';
const verifier = 'verifyPassword: argon2id.ComparePasswordAndHash,';
const observed = 'verifyPassword: observeExperimentHash(argon2id.ComparePasswordAndHash),';

function scratch(t) {
  const dir = mkdtempSync(join(tmpdir(), 'hangpt-argon-source-test-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  return dir;
}

function extractArchive(ref, dir) {
  const archive = execFileSync('git', ['archive', ref], { cwd: root });
  execFileSync('tar', ['-xf', '-', '-C', dir], { input: archive });
}

const oldLayout = `func run() {
  authAPI, err := auth.New(queries, os.Getenv("JWT_SECRET"), ratelimit.Config{
    IPBurst: 2,
  }, time.Now, 2)
}
`;

test('one-line constructor arguments change only the final slot count', () => {
  for (const slots of ['1', '2', '4']) {
    const expected = oldLayout.replace('time.Now, 2)', `time.Now, ${slots})`);
    assert.equal(setExperimentHashLimit(oldLayout, slots), expected);
  }
});

test('extra spaces, line breaks and a trailing comma survive the edit', () => {
  const source = `\tauthAPI, err :=
    auth.New(
      queries,
      os.Getenv ( "JWT_SECRET" ),
      ratelimit.Config{IPBurst: 2},
      time.Now  ,

      2 ,
    )`;
  assert.equal(setExperimentHashLimit(source, '4'), source.replace('      2 ,', '      4 ,'));
});

test('missing, duplicate and unsupported auth.New calls fail closed', () => {
  assert.throws(() => setExperimentHashLimit('', '2'), /auth\.New assignment.*found 0/);
  assert.throws(() => setExperimentHashLimit(oldLayout + oldLayout, '2'), /auth\.New assignment.*found 2/);
  const unknownLimit = oldLayout.replace('time.Now, 2)', 'time.Now, customLimit)');
  assert.throws(() => setExperimentHashLimit(unknownLimit, '1'), /Unsupported auth\.New arguments/);
  const differentBaseline = oldLayout.replace('time.Now, 2)', 'time.Now, 8)');
  assert.throws(() => setExperimentHashLimit(differentBaseline, '1'), /default hash slot limit of 2/);
});

test('benchmark preparation copies and instruments the real Phase 1 archive', t => {
  const dir = scratch(t);
  extractArchive(phase1Ref, dir);
  const work = join(dir, 'prepared');
  const main = readFileSync(join(dir, mainPath), 'utf8');
  const auth = readFileSync(join(dir, authPath), 'utf8');

  prepareExperimentSource(dir, work, 'phase1');
  assert.throws(() => setExperimentHashLimit(main, '2'), /default hash slot limit of 2/);
  assert.equal(readFileSync(join(work, mainPath), 'utf8'), main);
  assert.equal(readFileSync(join(work, authPath), 'utf8'), auth.replace(verifier, observed));
  assert.match(readFileSync(join(work, observerPath), 'utf8'), /func observeExperimentHash\(/);
  assert.ok(auth.includes(verifier));
  assert.equal(readFileSync(join(dir, authPath), 'utf8'), auth);
});

test('benchmark preparation copies and instruments the current production source', t => {
  const dir = scratch(t);
  const main = readFileSync(join(root, mainPath), 'utf8');
  const auth = readFileSync(join(root, authPath), 'utf8');
  const login = readFileSync(join(root, loginPath), 'utf8');
  assert.throws(() => setExperimentHashLimit(main, 'phase1'), /requires the pre-semaphore source/);
  assert.ok(login.includes(verifier));

  for (const slots of ['1', '2', '4']) {
    const work = join(dir, slots);
    prepareExperimentSource(root, work, slots);
    const preparedMain = readFileSync(join(work, mainPath), 'utf8');
    const slotArgument = /time\s*\.\s*Now\s*,\s*([0-9]+)\s*,?\s*\)/;
    assert.equal(preparedMain.match(slotArgument)?.[1], slots);
    assert.equal(preparedMain.replace(slotArgument, match => match.replace(slots, '2')), main);
    assert.equal(readFileSync(join(work, authPath), 'utf8'), auth);
    assert.equal(readFileSync(join(work, loginPath), 'utf8'), login.replace(verifier, observed));
    assert.match(readFileSync(join(work, observerPath), 'utf8'), /func observeExperimentHash\(/);
  }
  assert.equal(readFileSync(join(root, mainPath), 'utf8'), main);
  assert.equal(readFileSync(join(root, authPath), 'utf8'), auth);
  assert.equal(readFileSync(join(root, loginPath), 'utf8'), login);
});

test('missing or duplicate password verifier fields fail source preparation', t => {
  const dir = scratch(t);
  extractArchive(phase1Ref, dir);
  const path = join(dir, authPath);
  const auth = readFileSync(path, 'utf8');
  assert.ok(auth.includes(verifier));

  writeFileSync(path, auth.replace(verifier, ''));
  assert.throws(() => prepareExperimentSource(dir, join(dir, 'missing'), 'phase1'), /verifier initializer.*found 0/);

  writeFileSync(path, auth.replace(verifier, `${verifier}\n\t\t${verifier}`));
  assert.throws(() => prepareExperimentSource(dir, join(dir, 'duplicate'), 'phase1'), /verifier initializer.*found 2/);
});
