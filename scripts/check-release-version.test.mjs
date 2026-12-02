import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { checkReleaseVersion, versionCopies } from './check-release-version.mjs';

const files = new Map(
  ['package.json', ...versionCopies.map(([file]) => file)].map((file) => [file, readFileSync(file, 'utf8')])
);
const reader = (overrides = new Map()) => (file) => overrides.get(file) ?? files.get(file);

function replaceCopy(text, extract, value) {
  const copy = extract(text);
  for (let index = text.indexOf(copy); index >= 0; index = text.indexOf(copy, index + 1)) {
    const changed = text.slice(0, index) + value + text.slice(index + copy.length);
    if (extract(changed) === value) return changed;
  }
  throw new Error('No replaceable copy');
}

test('unmodified workspace version copies agree and match their release tag', () => {
  const version = checkReleaseVersion(reader());
  assert.equal(checkReleaseVersion(reader(), `v${version}`), version);
  assert.throws(() => checkReleaseVersion(reader(), 'v0.99.99'), /Tag must equal/);
});

test('a non-0.x workspace version is rejected', () => {
  const bumped = files.get('package.json').replace(/"version": "[^"]+"/, '"version": "1.0.0"');
  assert.throws(
    () => checkReleaseVersion(reader(new Map([['package.json', bumped]]))),
    /Expected a 0\.x\.y workspace version/
  );
});

test('a copy that disagrees with the workspace version is rejected', () => {
  for (const [file, extract] of versionCopies) {
    const changed = replaceCopy(files.get(file), extract, '0.99.0');
    assert.throws(() => checkReleaseVersion(reader(new Map([[file, changed]]))), new RegExp(file));
  }
});

test('publishing refuses an existing release and fails closed when the release list is unavailable', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'olp-release-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  writeFileSync(
    join(dir, 'gh'),
    '#!/bin/sh\n[ "$1" = api ] || exit 9\nprintf "%s\\n" "$OLP_TEST_RELEASE_TAGS"\nexit "${OLP_TEST_RELEASE_EXIT:-0}"\n',
    { mode: 0o700 }
  );
  const run = (tags, status) =>
    spawnSync('bash', ['scripts/release-tag.sh', 'require-unpublished', 'v0.12.3'], {
      encoding: 'utf8',
      env: {
        ...process.env,
        PATH: `${dir}:${process.env.PATH}`,
        GITHUB_REPOSITORY: 'test/repository',
        OLP_TEST_RELEASE_TAGS: tags,
        OLP_TEST_RELEASE_EXIT: status
      }
    });
  assert.equal(run('v0.12.30\nv0.12.2', '0').status, 0);
  const existing = run('v0.12.2\nv0.12.3', '0');
  assert.equal(existing.status, 1);
  assert.match(existing.stderr, /already exists/);
  assert.notEqual(run('', '9').status, 0);
});

test('released image selection follows the published tag when the workspace version differs', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'olp-release-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const workspaceVersion = JSON.parse(files.get('package.json')).version;
  const released = workspaceVersion === '0.12.3' ? 'v0.12.4' : 'v0.12.3';
  writeFileSync(join(dir, 'gh'), `#!/bin/sh\n[ "$1 $2" = 'release view' ] || exit 9\nprintf '%s\\n' '${released}'\n`, {
    mode: 0o700
  });
  const result = spawnSync('bash', ['scripts/release-tag.sh', 'latest'], {
    encoding: 'utf8',
    env: { ...process.env, PATH: `${dir}:${process.env.PATH}`, GITHUB_REPOSITORY: 'test/repository' }
  });
  assert.equal(result.status, 0, result.stderr);
  assert.equal(result.stdout.trim(), released);
});

test('promoting an older patch leaves the shared image tag protected by a newer release or draft', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'olp-release-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  writeFileSync(join(dir, 'gh'), '#!/bin/sh\n[ "$1" = api ] || exit 9\nprintf "%s\\n" v0.3.0 v0.2.10 v0.2.2\n', {
    mode: 0o700
  });
  const alias = (tag) => {
    const result = spawnSync('bash', ['scripts/release-tag.sh', 'minor-alias', tag], {
      encoding: 'utf8',
      env: { ...process.env, PATH: `${dir}:${process.env.PATH}`, GITHUB_REPOSITORY: 'test/repository' }
    });
    assert.equal(result.status, 0, result.stderr);
    return result.stdout.trim();
  };
  assert.equal(alias('v0.2.9'), '');
  assert.equal(alias('v0.2.11'), '0.2');
});
