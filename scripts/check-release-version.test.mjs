import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { join, resolve } from 'node:path';
import test from 'node:test';
import { checkReleaseVersion, versionCopies } from './check-release-version.mjs';

const repoRoot = resolve(import.meta.dirname, '..');
const files = new Map(
  ['package.json', ...new Set(versionCopies.map(([file]) => file))].map((file) => [
    file,
    readFileSync(join(repoRoot, file), 'utf8')
  ])
);
const reader = (overrides = new Map()) => (file) => overrides.get(file) ?? files.get(file);

function replaceSingleCopy(text, extract, value) {
  const copy = extract(text);
  for (let index = text.indexOf(copy); index >= 0; index = text.indexOf(copy, index + 1)) {
    const changed = text.slice(0, index) + value + text.slice(index + copy.length);
    if (extract(changed) === value) return changed;
  }
  throw new Error('No replaceable copy');
}

function replaceNthMatch(text, pattern, occurrenceIndex, value) {
  const matches = Array.from(text.matchAll(pattern));
  const match = matches[occurrenceIndex];
  assert.ok(match, `Expected match at index ${occurrenceIndex}`);
  const full = match[0];
  const group = match[1];
  const groupOffset = full.lastIndexOf(group);
  const start = match.index + groupOffset;
  return text.slice(0, start) + value + text.slice(start + group.length);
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

test('a stale deploy/Dockerfile.runner version is rejected', () => {
  const stale = files
    .get('deploy/Dockerfile.runner')
    .replace(/^ARG OLP_VERSION=.+$/m, 'ARG OLP_VERSION=0.99.0');
  assert.throws(
    () => checkReleaseVersion(reader(new Map([['deploy/Dockerfile.runner', stale]]))),
    /deploy\/Dockerfile\.runner version 0\.99\.0 does not match workspace/
  );
});

test('a stale deploy/compose.yaml olp-runner tag is rejected in any occurrence', () => {
  const compose = files.get('deploy/compose.yaml');
  const pattern = /ghcr\.io\/tyk-swe\/olp-runner:([^}\s]+)/g;
  const matches = Array.from(compose.matchAll(pattern));
  assert.equal(matches.length, 3);

  for (let i = 0; i < matches.length; i++) {
    const stale = replaceNthMatch(compose, pattern, i, '0.99.0');
    assert.throws(
      () => checkReleaseVersion(reader(new Map([['deploy/compose.yaml', stale]]))),
      /deploy\/compose\.yaml version 0\.99\.0 does not match workspace/
    );
  }
});

test('missing deploy/compose.yaml olp-runner tags are rejected', () => {
  const withoutRunnerTags = files
    .get('deploy/compose.yaml')
    .replaceAll(/ghcr\.io\/tyk-swe\/olp-runner:[^}\s]+/g, 'example.com/custom-runner:latest');
  assert.throws(
    () => checkReleaseVersion(reader(new Map([['deploy/compose.yaml', withoutRunnerTags]]))),
    /deploy\/compose\.yaml has no matching version/
  );
});

test('every single-match version copy that disagrees with workspace version is rejected', () => {
  for (const [file, extract] of versionCopies) {
    const extracted = extract(files.get(file));
    if (Array.isArray(extracted)) continue;
    const changed = replaceSingleCopy(files.get(file), extract, '0.99.0');
    assert.throws(
      () => checkReleaseVersion(reader(new Map([[file, changed]]))),
      new RegExp(file.replaceAll('.', '\\.'))
    );
  }
});
