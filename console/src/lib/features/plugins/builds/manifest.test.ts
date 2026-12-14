import { expect, it } from 'vitest';
import type { Manifest } from './api.js';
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
