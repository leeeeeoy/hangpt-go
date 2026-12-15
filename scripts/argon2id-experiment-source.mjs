import assert from 'node:assert/strict';
import { cpSync, existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

function matchOnce(source, pattern, description) {
  const matches = [...source.matchAll(pattern)];
  assert.equal(matches.length, 1, `Expected one ${description}, found ${matches.length}`);
  return matches[0];
}

export function setExperimentHashLimit(source, limit) {
  assert.ok(['phase1', '1', '2', '4'].includes(limit), 'Expected phase1 or a hash slot limit of 1, 2 or 4');
  const call = matchOnce(source, /^[ \t]*authAPI\s*,\s*err\s*:=\s*auth\s*\.\s*New\s*\(/gm,
    'auth.New assignment in cmd/api/main.go');

  // Match only the known constructor arguments. The config literal is flat.
  const start = call.index + call[0].length;
  const config = source.slice(start).match(
    /^\s*queries\s*,\s*os\s*\.\s*Getenv\s*\(\s*"JWT_SECRET"\s*\)\s*,\s*ratelimit\s*\.\s*Config\s*\{[^{}]*\}\s*,/,
  );
  assert.ok(config, 'Unsupported auth.New arguments in cmd/api/main.go');
  const clockStart = start + config[0].length;
  const args = source.slice(clockStart).match(/^(\s*time\s*\.\s*Now)(?:(\s*,\s*)([0-9]+))?\s*,?\s*\)/);
  assert.ok(args, 'Unsupported auth.New arguments in cmd/api/main.go');

  const [, beforeSlots, separator, slots] = args;
  if (limit === 'phase1') {
    assert.equal(slots, undefined, 'phase1 requires the pre-semaphore source');
    return source;
  }
  assert.equal(slots, '2', 'Phase 2 requires the default hash slot limit of 2');
  const slotStart = clockStart + beforeSlots.length + separator.length;
  return source.slice(0, slotStart) + limit + source.slice(slotStart + slots.length);
}

export function prepareExperimentSource(source, work, limit) {
  mkdirSync(work);
  for (const path of ['cmd', 'internal', 'db', 'go.mod', 'go.sum', 'Dockerfile', '.dockerignore', 'compose.local.yaml']) {
    cpSync(join(source, path), join(work, path), { recursive: true });
  }

  const main = join(work, 'cmd/api/main.go');
  const updatedMain = setExperimentHashLimit(readFileSync(main, 'utf8'), limit);
  const login = join(work, 'internal/auth/login.go');
  const auth = existsSync(login) ? login : join(work, 'internal/auth/http.go');
  const authSource = readFileSync(auth, 'utf8');
  const verifier = /^[ \t]*verifyPassword:\s*(argon2id\s*\.\s*ComparePasswordAndHash)(?=\s*,)/gm;
  const field = matchOnce(authSource, verifier, `password verifier initializer in ${auth}`);
  const end = field.index + field[0].length;
  const start = end - field[1].length;

  writeFileSync(main, updatedMain);
  writeFileSync(auth, authSource.slice(0, start) + `observeExperimentHash(${field[1]})` + authSource.slice(end));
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
`, { flag: 'wx' });
}
