import { parseJson } from '#lib/editing/json.js';
import { formProblem, type Validation } from '#lib/editing/validation.js';
import { EXTERNAL_CREDENTIAL_STORES } from '#lib/management/enums.js';
import type { ExternalCredentialReference } from './credentials.js';

const stores: readonly string[] = EXTERNAL_CREDENTIAL_STORES;
export function parseExternalReference(value: string): Validation<ExternalCredentialReference, never> {
  const parsed = parseJson(value);
  if (!parsed.ok) return formProblem('Enter a JSON object with store, secret_id and immutable version.');
  const reference = parsed.value;
  if (!reference || typeof reference !== 'object' || Array.isArray(reference))
    return formProblem('Enter an external credential reference object.');
  const fields = reference as Record<string, unknown>;
  if (
    typeof fields.store !== 'string' ||
    !stores.includes(fields.store) ||
    typeof fields.secret_id !== 'string' ||
    !fields.secret_id.trim() ||
    typeof fields.version !== 'string' ||
    !fields.version.trim()
  )
    return formProblem('Choose a supported store, secret ID and immutable version.');
  const region = typeof fields.region === 'string' && fields.region.trim() ? fields.region.trim() : undefined;
  const field = typeof fields.field === 'string' && fields.field.trim() ? fields.field.trim() : undefined;
  const store = fields.store as ExternalCredentialReference['store'];
  if (store === 'aws' && !region) return formProblem('Enter an AWS region.');
  if (store === 'vault' && !field) return formProblem('Enter a Vault field.');
  const typed: ExternalCredentialReference = {
    store,
    ...fields,
    secret_id: fields.secret_id.trim(),
    version: fields.version.trim(),
    ...(region ? { region } : {}),
    ...(field ? { field } : {})
  };
  return { ok: true, value: typed };
}
