import { isSha256Hex } from '#lib/editing/validation.js';
import { validRouteSlug } from '#lib/routeIdentity.js';
import { limitForm, limitsInput, limitsError, type LimitForm } from '#lib/features/budgets/limitForm.js';
import type { components } from '#lib/management/schema.js';

export type EndUserPolicy = components['schemas']['EndUserPolicy'];
export type PolicyForm = {
  enabled: boolean;
  limitTemplate: string;
  defaults: LimitForm;
  overrides: { id: string; digest: string; limits: LimitForm }[];
  blocked: string;
};

export function policyForm(policy?: EndUserPolicy | null): PolicyForm {
  return {
    enabled: Boolean(policy),
    limitTemplate: policy?.limit_template ?? '',
    defaults: limitForm(policy?.defaults, ''),
    overrides: Object.entries(policy?.overrides ?? {}).map(([digest, limits]) => ({
      id: crypto.randomUUID(),
      digest,
      limits: limitForm(limits, '')
    })),
    blocked: policy?.blocked?.join('\n') ?? ''
  };
}

export function policyError(form: PolicyForm): string {
  if (!form.enabled) return '';
  const limitTemplate = form.limitTemplate.trim();
  if (limitTemplate && !validRouteSlug(limitTemplate)) return 'Enter a valid template name.';
  const digests = form.overrides.map(({ digest }) => digest.trim().toLowerCase());
  const blocked = form.blocked
    .split(/\s+/)
    .map((entry) => entry.toLowerCase())
    .filter(Boolean);
  if (digests.length > 256 || blocked.length > 256) return 'Use at most 256 overrides and 256 blocked end-user hashes.';
  if ([...digests, ...blocked].some((digest) => !isSha256Hex(digest)))
    return 'Enter SHA-256 end-user hashes; look them up in Usage or Requests.';
  if (new Set(digests).size !== digests.length || new Set(blocked).size !== blocked.length)
    return 'Each end-user hash can appear only once in each list.';
  for (const limits of [form.defaults, ...form.overrides.map(({ limits }) => limits)]) {
    const error = limitsError(limits);
    if (error) return error;
  }
  return '';
}

export function policyInput(form: PolicyForm): EndUserPolicy | null {
  if (!form.enabled) return null;
  const limitTemplate = form.limitTemplate.trim();
  return {
    ...(limitTemplate ? { limit_template: limitTemplate } : {}),
    defaults: limitsInput(form.defaults),
    overrides: Object.fromEntries(
      form.overrides.map(({ digest, limits }) => [digest.trim().toLowerCase(), limitsInput(limits)])
    ),
    blocked: form.blocked
      .split(/\s+/)
      .map((entry) => entry.toLowerCase())
      .filter(Boolean)
  };
}
