import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import path from 'node:path';
import test from 'node:test';

const script = path.join(import.meta.dirname, 'check-lint.sh');
const repoRoot = path.resolve(import.meta.dirname, '..');
const golangciVersion = readFileSync(script, 'utf8').match(/^golangci_version=(.+)$/m)?.[1];
const goDirective = readFileSync(path.join(repoRoot, 'go.mod'), 'utf8').match(/^go \S+$/m)?.[0];

function check(t, files = {}) {
  const root = mkdtempSync(path.join(tmpdir(), 'olp-lint-'));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const env = { ...process.env, GIT_CONFIG_GLOBAL: '/dev/null', GIT_CONFIG_NOSYSTEM: '1' };
  const tree = {
    'go.mod': `module github.com/tyk-swe/olp\n\n${goDirective}\n`,
    'internal/gateway/gateway.go':
      'package gateway\n\nimport _ "github.com/tyk-swe/olp/internal/gateway/ingress"\n',
    'internal/gateway/fault/fault.go': 'package fault\n',
    'internal/gateway/fault/imports.txt': '',
    'internal/gateway/ingress/ingress.go':
      'package ingress\n\nimport _ "github.com/tyk-swe/olp/internal/gateway/fault"\n',
    'internal/gateway/ingress/imports.txt': 'fault\n',
    ...files
  };
  for (const [file, content] of Object.entries(tree)) {
    if (content === undefined) continue;
    mkdirSync(path.join(root, path.dirname(file)), { recursive: true });
    writeFileSync(path.join(root, file), content);
  }
  mkdirSync(path.join(root, 'scripts'), { recursive: true });
  copyFileSync(script, path.join(root, 'scripts', 'check-lint.sh'));
  mkdirSync(path.join(root, '.local', 'bin'), { recursive: true });
  writeFileSync(
    path.join(root, '.local', 'bin', `golangci-lint-${golangciVersion}`),
    '#!/usr/bin/env bash\nexit 0\n',
    { mode: 0o755 }
  );

  const git = (...args) => {
    const result = spawnSync(
      'git',
      ['-c', 'user.name=test', '-c', 'user.email=test@example.invalid', ...args],
      { cwd: root, env, encoding: 'utf8' }
    );
    assert.equal(result.status, 0, result.stderr);
  };
  git('init', '--quiet');
  git('add', '.');
  git('commit', '--quiet', '--message', 'fixture');

  return spawnSync('bash', ['scripts/check-lint.sh'], {
    cwd: root,
    env: { ...env, LINT_BASE: 'HEAD' },
    encoding: 'utf8'
  });
}

test('exact gateway imports.txt allowlists pass check-lint', (t) => {
  const result = check(t);
  assert.equal(result.status, 0, result.stderr);
});

test('a gateway package missing imports.txt is rejected', (t) => {
  const result = check(t, { 'internal/gateway/ingress/imports.txt': undefined });
  assert.equal(result.status, 1);
  assert.match(
    result.stderr,
    /declare which gateway packages github\.com\/tyk-swe\/olp\/internal\/gateway\/ingress may import in internal\/gateway\/ingress\/imports\.txt/
  );
});

test('an undeclared gateway import is rejected', (t) => {
  const result = check(t, { 'internal/gateway/ingress/imports.txt': '' });
  assert.equal(result.status, 1);
  assert.match(
    result.stderr,
    /github\.com\/tyk-swe\/olp\/internal\/gateway\/ingress must not import github\.com\/tyk-swe\/olp\/internal\/gateway\/fault/
  );
});

test('an unused entry in imports.txt is rejected', (t) => {
  const withExtra = check(t, { 'internal/gateway/ingress/imports.txt': 'fault\nevents\n' });
  assert.equal(withExtra.status, 1);
  assert.match(
    withExtra.stderr,
    /internal\/gateway\/ingress\/imports\.txt lists unused gateway import events/
  );

  const onEmptyPackage = check(t, { 'internal/gateway/fault/imports.txt': 'events\n' });
  assert.equal(onEmptyPackage.status, 1);
  assert.match(
    onEmptyPackage.stderr,
    /internal\/gateway\/fault\/imports\.txt lists unused gateway import events/
  );
});

test('duplicate and blank lines in imports.txt are rejected', (t) => {
  const duplicate = check(t, { 'internal/gateway/ingress/imports.txt': 'fault\nfault\n' });
  assert.equal(duplicate.status, 1);
  assert.match(
    duplicate.stderr,
    /internal\/gateway\/ingress\/imports\.txt lists duplicate gateway import fault/
  );

  const blank = check(t, { 'internal/gateway/ingress/imports.txt': 'fault\n\n' });
  assert.equal(blank.status, 1);
  assert.match(blank.stderr, /internal\/gateway\/ingress\/imports\.txt has an empty line/);
});

test('an import cycle across top-level internal modules is rejected', (t) => {
  const result = check(t, {
    'internal/alpha/a/a.go': 'package a\n\nimport _ "github.com/tyk-swe/olp/internal/beta/b"\n',
    'internal/beta/b/b.go': 'package b\n\nimport _ "github.com/tyk-swe/olp/internal/alpha/c"\n',
    'internal/alpha/c/c.go': 'package c\n'
  });
  assert.equal(result.status, 1);
  assert.match(result.stderr, /modules under internal\/ import each other in a cycle/);
});

test('a vendor branch in the gateway kernel is rejected', (t) => {
  const result = check(t, {
    'internal/gateway/kernel/kernel.go':
      'package kernel\n\ntype spec struct{ Kind string }\n\nfunc check(cfg spec) bool { return cfg.Kind == "openai" }\n',
    'internal/gateway/kernel/imports.txt': ''
  });
  assert.equal(result.status, 1);
  assert.match(result.stderr, /the kernel must not branch on a provider kind or vendor/);
});
