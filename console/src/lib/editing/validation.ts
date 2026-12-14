export type FieldErrors<Field extends string> = Partial<Readonly<Record<Field, string>>>;

export type Valid<Value> = { ok: true; value: Value };

export type Validation<Value, Field extends string> =
  Valid<Value> | { ok: false; fieldErrors: FieldErrors<Field>; formError?: string };

export function formProblem(formError: string): Validation<never, never> {
  return { ok: false, fieldErrors: {}, formError };
}

export function required(value: string, message: string): string | undefined {
  return value ? undefined : message;
}

type WholeNumberMessage = string | { readonly invalid: string; readonly outOfRange: string };

export function normalizeDecimal(text: string): string {
  const trimmed = text.trim();
  return trimmed.startsWith('.') ? `0${trimmed}` : trimmed;
}

export function wholeNumber(
  text: string,
  { min = 0, max = Number.MAX_SAFE_INTEGER }: { readonly min?: number; readonly max?: number },
  message: WholeNumberMessage
): string | undefined {
  const trimmed = text.trim();
  const invalid = typeof message === 'string' ? message : message.invalid;
  if (!/^\d+$/.test(trimmed)) return invalid;
  const value = Number(trimmed);
  if (!Number.isSafeInteger(value) || value < min || value > max) {
    return typeof message === 'string' ? message : message.outOfRange;
  }
  return undefined;
}

export function validated<Value, Field extends string>(
  fieldErrors: FieldErrors<Field>,
  value: () => Value
): Validation<Value, Field> {
  return Object.values(fieldErrors).some(Boolean) ? { ok: false, fieldErrors } : { ok: true, value: value() };
}

export function isSha256Hex(value: unknown): value is string {
  return typeof value === 'string' && /^[a-f0-9]{64}$/.test(value);
}
