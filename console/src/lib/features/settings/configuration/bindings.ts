import { isJsonObject, parseJson } from '#lib/editing/json.js';
import { validated, type Validation } from '#lib/editing/validation.js';
import { parseExternalReference } from '#lib/features/providers/credentials/externalReference.js';
import type { ExternalCredentialReference } from '#lib/features/providers/credentials/credentials.js';
import { errorMessage } from '#lib/management/http.js';
import { isCodeBindings, type CodeBindings } from './api.js';

export type BindingField = 'externalBindings' | 'codeBindings';

export type BindingInputs = {
  secretBindings: Record<string, string>;
  externalBindings: Record<string, ExternalCredentialReference>;
  codeBindings: CodeBindings;
};

export function parseBindingInputs(
  secrets: Readonly<Record<string, string>>,
  externalBindingsJSON: string,
  codeBindingsJSON: string
): Validation<BindingInputs, BindingField> {
  const fieldErrors: Partial<Record<BindingField, string>> = {};
  let codeBindings: CodeBindings = {};
  const codeParsed = parseJson(codeBindingsJSON.trim() || '{}');
  if (!codeParsed.ok) {
    fieldErrors.codeBindings = errorMessage(codeParsed.error);
  } else if (!isCodeBindings(codeParsed.value)) {
    fieldErrors.codeBindings = 'Code bindings must map credentials, users and api_keys to destination IDs.';
  } else {
    codeBindings = Object.fromEntries(
      Object.entries(codeParsed.value).filter(([, entry]) => entry !== null)
    ) as CodeBindings;
  }

  const entries: [string, ExternalCredentialReference][] = [];
  const externalParsed = parseJson(externalBindingsJSON.trim() || '{}');
  if (!externalParsed.ok) {
    fieldErrors.externalBindings = errorMessage(externalParsed.error);
  } else if (!isJsonObject(externalParsed.value)) {
    fieldErrors.externalBindings = 'External bindings must be an object keyed by artifact credential reference.';
  } else {
    for (const [name, value] of Object.entries(externalParsed.value)) {
      const parsed = parseExternalReference(JSON.stringify(value));
      if (!parsed.ok) {
        fieldErrors.externalBindings = parsed.formError ?? 'Enter a valid external credential reference.';
        break;
      }
      entries.push([name, parsed.value]);
    }
  }

  return validated(fieldErrors, () => ({
    secretBindings: Object.fromEntries(Object.entries(secrets).filter(([, value]) => value !== '')),
    externalBindings: Object.fromEntries(entries),
    codeBindings
  }));
}
