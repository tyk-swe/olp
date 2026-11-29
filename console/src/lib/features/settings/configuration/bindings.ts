import { isJsonObject, parseJson } from '#lib/editing/json.js';
import { captureResult } from '#lib/editing/result.js';
import { formProblem, type Validation } from '#lib/editing/validation.js';
import { parseExternalReference } from '#lib/features/providers/index.js';
import { errorMessage } from '#lib/management/http.js';
import { isCodeBindings, type CodeBindings } from './api.js';

export type BindingInputs = {
  secretBindings: Record<string, string>;
  externalBindings: Record<string, ReturnType<typeof parseExternalReference>>;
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
    return formProblem(
      'Code bindings must map credentials, users and api_keys to destination IDs.'
    );
  const externalParsed = parseJson(externalBindingsJSON.trim() || '{}');
  if (!externalParsed.ok)
    return formProblem(errorMessage(externalParsed.error));
  if (!isJsonObject(externalParsed.value))
    return formProblem(
      'External bindings must be an object keyed by artifact credential reference.'
    );
  const externalObject = externalParsed.value;
  const externalBindings = captureResult(() =>
    Object.fromEntries(
      Object.entries(externalObject).map(([name, value]) => [
        name,
        parseExternalReference(JSON.stringify(value))
      ])
    )
  );
  if (!externalBindings.ok)
    return formProblem(errorMessage(externalBindings.error));
  return {
    ok: true,
    value: {
      secretBindings: Object.fromEntries(
        Object.entries(secrets).filter(([, value]) => value !== '')
      ),
      externalBindings: externalBindings.value,
      codeBindings: codeParsed.value
    }
  };
}
