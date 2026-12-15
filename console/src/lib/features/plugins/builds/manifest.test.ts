import { validatePermissions } from './permissions.js';
import { validateSource } from './stage.js';
import { expect, it } from 'vitest';
import type { Manifest } from '#lib/domain/plugins/api.js';
import { validateManifest } from './manifest.js';

const manifest: Manifest = {
  name: 'fixture',
  version: '2',
  source: 'npm:fixture@2',
  pi: false,
  package_digest: 'ab'.repeat(32),
  runtime_digest: 'cd'.repeat(32),
  providers: ['second', 'first'],
  permissions: { origins: ['https://example.test'], files: [], executables: ['/opt/tool'] }
};

it('preserves the staged build including export order and empty grants', () => {
  expect(validateManifest(JSON.stringify(manifest))).toEqual({ ok: true, value: manifest });
});

it.each([
  { package_digest: 'a'.repeat(63) },
  { runtime_digest: 'z'.repeat(64) },
  { providers: [] },
  { providers: ['valid', 1] },
  { permissions: { ...manifest.permissions, files: [null] } },
  { permissions: { ...manifest.permissions, extra: ['unreviewed'] } },
  { settings: {} }
])('rejects incomplete or unreviewable manifest data %j', (changes) => {
  expect(validateManifest(JSON.stringify({ ...manifest, ...changes })).ok).toBe(false);
});

it('rejects ambiguous origins and duplicate HTTPS endpoints', () => {
  for (const value of [
    'http://api.test',
    'https://api.test/path',
    'https://user@api.test',
    'https://api.test?query',
    'https://*.test',
    ''
  ]) {
    expect(validatePermissions('allowlist', [value]).ok).toBe(false);
  }
  expect(validatePermissions('allowlist', ['https://api.test', 'https://API.test:443']).ok).toBe(false);
  expect(validatePermissions('allowlist', [' https://api.test:8443 '])).toEqual({
    ok: true,
    value: { egress_mode: 'allowlist', allowed_origins: ['https://api.test:8443'] }
  });
});

it('normalizes scoped npm sources and requires a Git reference', () => {
  expect(validateSource('@sample/plugin@2', true)).toEqual({
    ok: true,
    value: { source: 'npm:@sample/plugin@2', include_pi: true }
  });
  expect(validateSource('https://git.test/owner/repo', false).ok).toBe(false);
  expect(validateSource('https://git.test/owner/repo#main', false).ok).toBe(true);
});
