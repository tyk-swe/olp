import { captureResult, type Result } from './result.js';

export type JsonRootType = 'object' | 'array' | 'any';

export type JsonValidationResult = { ok: true; value: unknown; empty: boolean } | { ok: false; error: string };

export function isJsonObject(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

export function parseJson(text: string): Result<unknown> {
  return captureResult<unknown>(() => JSON.parse(text));
}

export function parseJsonObject(text: string): Record<string, unknown> | null {
  const parsed = parseJson(text);
  return parsed.ok && isJsonObject(parsed.value) ? parsed.value : null;
}

export function parseJsonArray(text: string): unknown[] | null {
  const parsed = parseJson(text);
  return parsed.ok && Array.isArray(parsed.value) ? parsed.value : null;
}

export function validateJsonText(
  text: string,
  options: { rootType?: JsonRootType; allowEmpty?: boolean; requiredMessage?: string; rootTypeMessage?: string } = {}
): JsonValidationResult {
  const { rootType = 'any', allowEmpty = true, requiredMessage, rootTypeMessage } = options;
  if (!text.trim()) {
    if (allowEmpty) return { ok: true, value: undefined, empty: true };
    return { ok: false, error: requiredMessage ?? 'Enter valid JSON.' };
  }
  const parsed = parseJson(text);
  if (!parsed.ok) {
    const detail = parsed.error instanceof Error ? parsed.error.message : '';
    return { ok: false, error: detail ? `Invalid JSON: ${detail}` : 'Enter valid JSON.' };
  }
  if (rootType === 'object' && !isJsonObject(parsed.value)) {
    return { ok: false, error: rootTypeMessage ?? 'Enter a JSON object.' };
  }
  if (rootType === 'array' && !Array.isArray(parsed.value)) {
    return { ok: false, error: rootTypeMessage ?? 'Enter a JSON array.' };
  }
  return { ok: true, value: parsed.value, empty: false };
}

export function formatJsonText(
  text: string,
  rootType: JsonRootType = 'any'
): { ok: true; formatted: string } | { ok: false; error: string } {
  const checked = validateJsonText(text, { rootType, allowEmpty: false });
  if (!checked.ok) return checked;
  return { ok: true, formatted: JSON.stringify(checked.value, null, 2) };
}
