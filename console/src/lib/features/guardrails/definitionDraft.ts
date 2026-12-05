import { captureResult } from '#lib/editing/result.js';
import { formProblem, type Validation } from '#lib/editing/validation.js';
import { nativeObject, type NativeObject } from '#lib/nativeJson.js';
import { parseManagementJSON } from '#lib/management/nativeResponse.js';

export function validateDefinitionConfiguration(
  configuration: string
): Validation<NativeObject, never> {
  const parsed = captureResult(() => parseManagementJSON(configuration));
  if (!parsed.ok) return formProblem('Enter valid JSON for the configuration.');
  if (!nativeObject(parsed.value))
    return formProblem('Configuration must be a JSON object.');
  return { ok: true, value: parsed.value };
}
