import type { components } from '#lib/management/schema.js';
export type AttributionPolicy = components['schemas']['AttributionPolicy'];
export type AttributionForm = { required: string; defaults: { id: string; key: string; value: string }[] };
export const MAX_ATTRIBUTION_KEYS = 32;
export function validAttributionKey(key: string): boolean {
  return /^[A-Za-z0-9_][A-Za-z0-9_.:/-]{0,63}$/.test(key);
}
export function validAttributionValue(value: string): boolean {
  const characters = [...value];
  return characters.length > 0 && characters.length <= 256 && characters.every((c) => c >= ' ' && c !== '\u007f');
}
export function attributionForm(policy?: AttributionPolicy | null): AttributionForm {
  return {
    required: policy?.required_attribution_keys?.join(', ') ?? '',
    defaults: Object.entries(policy?.attribution_defaults ?? {}).map(([key, value]) => ({
      id: crypto.randomUUID(),
      key,
      value
    }))
  };
}
function requiredKeys(form: AttributionForm) {
  return form.required.split(/[,\s]+/).filter(Boolean);
}
export function attributionError(form: AttributionForm): string {
  const required = requiredKeys(form);
  const pins = form.defaults.map(({ key }) => key.trim());
  const keys = [...required, ...pins];
  if (keys.includes('delegation_pair')) return 'The delegation_pair key is reserved and cannot be required or pinned.';
  if (new Set(keys).size > MAX_ATTRIBUTION_KEYS)
    return `Use at most ${MAX_ATTRIBUTION_KEYS} distinct required or pinned attribution keys.`;
  if (new Set(required).size !== required.length || new Set(pins).size !== pins.length)
    return 'Attribution requirements and defaults must each have unique keys.';
  if (!keys.every(validAttributionKey))
    return 'Use up to 64 letters, digits, underscores, dots, colons, slashes or hyphens. Start with a letter, digit or underscore.';
  if (form.defaults.some(({ value }) => !validAttributionValue(value.trim())))
    return 'Use 1–256 characters without control characters for pinned values.';
  return '';
}
export function attributionInput(form: AttributionForm): AttributionPolicy | null {
  const required = requiredKeys(form);
  if (!required.length && !form.defaults.length) return null;
  return {
    required_attribution_keys: required,
    attribution_defaults: Object.fromEntries(form.defaults.map(({ key, value }) => [key.trim(), value.trim()]))
  };
}
