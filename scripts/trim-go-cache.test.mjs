import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  rmSync,
  truncateSync,
  utimesSync,
  writeFileSync
} from 'node:fs';
import { tmpdir } from 'node:os';
import path from 'node:path';
import test from 'node:test';

const script = path.join(import.meta.dirname, 'trim-go-cache.mjs');
const hour = 60 * 60 * 1000;
const gib = 1024 ** 3;

function cache(t) {
  const dir = mkdtempSync(path.join(tmpdir(), 'olp-go-cache-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const age = (file, hoursAgo) => {
    const used = new Date(Date.now() - hoursAgo * hour);
    utimesSync(file, used, used);
  };
  const sparse = (file, size) => {
    writeFileSync(file, '');
    truncateSync(file, size);
  };
  return {
    dir,
    age,
    add: (name, { hoursAgo, size = gib, executable = false }) => {
      const file = path.join(dir, name.slice(0, 2), name);
      mkdirSync(path.dirname(file), { recursive: true });
      if (executable) {
        mkdirSync(file);
        sparse(path.join(file, 'olp'), size);
      } else {
        sparse(file, size);
      }
      age(file, hoursAgo);
    },
    has: (name) => existsSync(path.join(dir, name.slice(0, 2), name)),
    run: (...args) => {
      const result = spawnSync('node', [script, ...args], { encoding: 'utf8' });
      assert.equal(result.status, 0, result.stderr);
      return result.stdout;
    }
  };
}

test('drops the least recently used entries until the cache fits the cap', (t) => {
  const go = cache(t);
  go.add('00oldest-d', { hoursAgo: 72 });
  go.add('01binary-d', { hoursAgo: 48, executable: true });
  go.add('02middle-d', { hoursAgo: 24 });
  go.add('03recent-a', { hoursAgo: 12 });
  go.add('04newest-d', { hoursAgo: 6 });

  assert.match(go.run('--max-gib', '3', go.dir), /trimmed 2048 MiB in 2 entries/);

  assert.deepEqual(
    ['00oldest-d', '01binary-d', '02middle-d', '03recent-a', '04newest-d'].map(go.has),
    [false, false, true, true, true]
  );
});

test('keeps entries used in the last two hours even when the cache stays over the cap', (t) => {
  const go = cache(t);
  go.add('00old-d', { hoursAgo: 30 });
  go.add('01building-d', { hoursAgo: 2.5 });
  go.add('02fresh-d', { hoursAgo: 0 });

  go.run('--max-gib', '1', go.dir);

  assert.deepEqual(['00old-d', '01building-d', '02fresh-d'].map(go.has), [false, true, true]);
});

test('scans at most once an hour', (t) => {
  const go = cache(t);
  go.add('00first-d', { hoursAgo: 50 });
  go.add('01second-d', { hoursAgo: 40 });
  go.run('--max-gib', '1', go.dir);
  go.add('02third-d', { hoursAgo: 30 });

  assert.equal(go.run('--max-gib', '1', go.dir), '');
  assert.equal(go.has('01second-d'), true);

  go.age(path.join(go.dir, 'olp-trim.txt'), 2);
  go.run('--max-gib', '1', go.dir);
  assert.deepEqual(['01second-d', '02third-d'].map(go.has), [false, true]);
});

test('drops every entry a CI job left unused and keeps what it touched', (t) => {
  const go = cache(t);
  const lint = cache(t);
  const started = Math.floor((Date.now() - 3 * hour) / 1000);
  go.add('00stale-d', { hoursAgo: 10 });
  go.add('01previous-run-a', { hoursAgo: 3.5 });
  go.add('02built-d', { hoursAgo: 1 });
  lint.add('00stale-a', { hoursAgo: 20 });
  const missing = path.join(lint.dir, 'missing');

  go.run('--unused-since', String(started), go.dir, lint.dir, missing);

  assert.deepEqual(
    ['00stale-d', '01previous-run-a', '02built-d'].map(go.has),
    [false, true, true]
  );
  assert.equal(lint.has('00stale-a'), false);
});
