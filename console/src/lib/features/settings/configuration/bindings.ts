import { isJsonObject, parseJson } from '#lib/editing/json.js';
import { formProblem, type Validation } from '#lib/editing/validation.js';
import { parseExternalReference } from '#lib/features/providers/credentials/externalReference.js';
import type { ExternalCredentialReference } from '#lib/features/providers/credentials/credentials.js';
import { errorMessage } from '#lib/management/http.js';
import { isCodeBindings, type CodeBindings } from './api.js';

export type BindingInputs = {
  secretBindings: Record<string, string>;
  externalBindings: Record<string, ExternalCredentialReference>;
  codeBindings: CodeBindings;
};

export function parseBindingInputs(
  secrets: Readonly<Record<string, string>>,
  externalBindingsJSON: string,
  codeBindingsJSON: string
): Validation<BindingInputs, never> {
  const codeParsed = parseJson(codeBindingsJSON.trim() || '{}');
  if (!codeParsed.ok) return formProblem(errorMessage(codeParsed.error));
  if (!isCodeBindings(codeParsed.value))
    return formProblem('Code bindings must map credentials, users and api_keys to destination IDs.');
  const externalParsed = parseJson(externalBindingsJSON.trim() || '{}');
  if (!externalParsed.ok) return formProblem(errorMessage(externalParsed.error));
  if (!isJsonObject(externalParsed.value))
    return formProblem('External bindings must be an object keyed by artifact credential reference.');
  const entries: [string, ExternalCredentialReference][] = [];
  for (const [name, value] of Object.entries(externalParsed.value)) {
    const parsed = parseExternalReference(JSON.stringify(value));
    if (!parsed.ok) return formProblem(parsed.formError ?? 'Enter a valid external credential reference.');
    entries.push([name, parsed.value]);
  }
  const codeBindings = Object.fromEntries(
    Object.entries(codeParsed.value).filter(([, entry]) => entry !== null)
  ) as CodeBindings;
  return {
    ok: true,
    value: {
      secretBindings: Object.fromEntries(Object.entries(secrets).filter(([, value]) => value !== '')),
      externalBindings: Object.fromEntries(entries),
      codeBindings
    }
  };
}
