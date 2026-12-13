import { parseJson } from '#lib/editing/json.js';
import { formProblem, type Validation } from '#lib/editing/validation.js';
import { EXTERNAL_CREDENTIAL_STORES } from '#lib/management/enums.js';
import type { ExternalCredentialReference } from './credentials.js';

const stores: readonly string[] = EXTERNAL_CREDENTIAL_STORES;
const component = /^[A-Za-z0-9_-]+$/;
const versionId = /^[A-Za-z0-9-]{32,64}$/;
const numericVersion = /^[1-9][0-9]{0,18}$/;
const awsRegion = /^[a-z]{2}(?:-[a-z]+)+-[0-9]+$/;

function clean(value: string | undefined, max: number): boolean {
  return (
    !!value && new TextEncoder().encode(value).length <= max && !/[\0\r\n\t]/.test(value) && value.trim() === value
  );
}

function parseUrl(value: string): URL | null {
  const trimmed = value.trim();
  if (trimmed.includes('\\') || /^[A-Za-z][A-Za-z0-9+.-]*:\/\/[^/]*@/.test(trimmed)) return null;
  try {
    return new URL(trimmed);
  } catch {
    return null;
  }
}

function plainUrl(url: URL): boolean {
  return !url.username && !url.password && !url.search && !url.hash;
}

function isAzureSecret(secretId: string): boolean {
  const url = parseUrl(secretId);
  if (!url || url.protocol !== 'https:' || url.port || !plainUrl(url)) return false;
  const [kind, name, ...rest] = url.pathname.slice(1).split('/');
  return (
    url.hostname.endsWith('.vault.azure.net') && kind === 'secrets' && component.test(name ?? '') && rest.length === 0
  );
}

function isVaultSecret(secretId: string): boolean {
  const url = parseUrl(secretId);
  if (
    !url ||
    !url.host ||
    !['https:', 'http:'].includes(url.protocol) ||
    !plainUrl(url) ||
    !url.pathname.startsWith('/v1/')
  )
    return false;
  return url.pathname
    .slice('/v1/'.length)
    .split('/')
    .every((part) => component.test(part));
}

function isGcpSecret(secretId: string): boolean {
  const [projects, project, secrets, secret, ...rest] = secretId.split('/');
  return (
    projects === 'projects' &&
    secrets === 'secrets' &&
    component.test(project ?? '') &&
    component.test(secret ?? '') &&
    rest.length === 0
  );
}

function storeIssue(reference: ExternalCredentialReference): string | null {
  const { store, secret_id, version, region, field } = reference;
  if (!clean(secret_id, 2048) || !clean(version, 128))
    return 'Choose a supported store, secret ID and immutable version.';
  switch (store) {
    case 'aws':
      return awsRegion.test(region ?? '') && versionId.test(version) && !field
        ? null
        : 'AWS references require a region and immutable version ID.';
    case 'gcp':
      return isGcpSecret(secret_id) && numericVersion.test(version) && !region && !field
        ? null
        : 'Google references require a project secret and numeric version.';
    case 'azure':
      return isAzureSecret(secret_id) && component.test(version) && version.length === 32 && !region && !field
        ? null
        : 'Azure references require a versioned vault secret.';
    case 'vault':
      return isVaultSecret(secret_id) && numericVersion.test(version) && clean(field, 128) && !region
        ? null
        : 'Vault KV v2 references require a version and field.';
  }
}

export function parseExternalReference(value: string): Validation<ExternalCredentialReference, never> {
  const parsed = parseJson(value);
  if (!parsed.ok) return formProblem('Enter a JSON object with store, secret_id and immutable version.');
  const reference = parsed.value;
  if (!reference || typeof reference !== 'object' || Array.isArray(reference))
    return formProblem('Enter an external credential reference object.');
  const fields = reference as Record<string, unknown>;
  if (
    !stores.includes(String(fields.store)) ||
    typeof fields.secret_id !== 'string' ||
    !fields.secret_id.trim() ||
    typeof fields.version !== 'string' ||
    !fields.version.trim()
  )
    return formProblem('Choose a supported store, secret ID and immutable version.');
  if (Object.keys(fields).some((key) => !['store', 'secret_id', 'version', 'region', 'field'].includes(key)))
    return formProblem('References accept store, secret_id, version, region and field only.');
  if (
    ['region', 'field'].some(
      (key) => fields[key] !== undefined && fields[key] !== null && typeof fields[key] !== 'string'
    )
  )
    return formProblem('Optional region and field must be strings.');
  const region = typeof fields.region === 'string' && fields.region.trim() ? fields.region.trim() : undefined;
  const field = typeof fields.field === 'string' && fields.field.trim() ? fields.field.trim() : undefined;
  const store = fields.store as ExternalCredentialReference['store'];
  const rawSecretId = fields.secret_id.trim();
  const normalizedSecretId =
    store === 'azure' || store === 'vault' ? (parseUrl(rawSecretId)?.href ?? rawSecretId) : rawSecretId;
  const typed: ExternalCredentialReference = {
    store,
    secret_id: normalizedSecretId,
    version: fields.version.trim(),
    ...(region ? { region } : {}),
    ...(field ? { field } : {})
  };
  const issue = storeIssue(typed);
  if (issue) return formProblem(issue);
  return { ok: true, value: typed };
}
