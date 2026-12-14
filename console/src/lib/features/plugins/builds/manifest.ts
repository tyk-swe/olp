import { isJsonObject, parseJsonObject } from '#lib/editing/json.js';
import type { Validation } from '#lib/editing/validation.js';
import type { Manifest } from './api';

export const serverFields = {
  manifest: 'manifest',
  name: 'manifest',
  version: 'manifest',
  source: 'manifest',
  package_digest: 'manifest',
  runtime_digest: 'manifest',
  pi: 'manifest',
  providers: 'manifest',
  permissions: 'manifest'
} as const;

function strings(value: unknown): value is string[] {
  return Array.isArray(value) && value.every((item: unknown) => typeof item === 'string' && item.trim() !== '');
}

function digest(value: unknown): value is string {
  return typeof value === 'string' && /^[a-f0-9]{64}$/.test(value);
}

function invalid(manifest: string): Validation<Manifest, 'manifest'> {
  return { ok: false, fieldErrors: { manifest } };
}

export function validateManifest(text: string): Validation<Manifest, 'manifest'> {
  const data = parseJsonObject(text);
  if (!data) return invalid('Paste the JSON object printed by olp-runner stage.');
  const { name, source, version, pi, providers, package_digest, runtime_digest, permissions } = data;
  if (
    typeof name !== 'string' ||
    !name.trim() ||
    typeof source !== 'string' ||
    !source.trim() ||
    typeof version !== 'string' ||
    typeof pi !== 'boolean'
  ) {
    return invalid('Check the package name, source, version and Pi flag.');
  }
  if (!digest(package_digest) || !digest(runtime_digest))
    return invalid('Both SHA-256 digests must have 64 lowercase hexadecimal characters.');
  if (!strings(providers) || !providers.length || providers.length > 128)
    return invalid('Include between 1 and 128 provider IDs.');
  if (!isJsonObject(permissions)) return invalid('Include the permissions object from the staged build.');
  const { origins, executables, files } = permissions;
  if (!strings(origins) || !strings(executables) || !strings(files))
    return invalid('Origins, executables and files must each be an array of strings.');
  const value = {
    name,
    source,
    version,
    pi,
    providers,
    package_digest,
    runtime_digest,
    permissions: { origins, executables, files }
  };
  if (
    Object.keys(data).length !== Object.keys(value).length ||
    Object.keys(permissions).length !== Object.keys(value.permissions).length
  ) {
    return invalid('Unexpected fields. Paste only the staged manifest without credentials or account settings.');
  }
  return { ok: true, value };
}
