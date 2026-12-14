import { parseJsonObject } from '#lib/editing/json.js';
import { formProblem, required, validated, type Validation } from '#lib/editing/validation.js';
import type { Activation, Command, Pair, Result } from './api.js';

export type PairDraft = { name: string; pairing: string; placement: Pair['pairing']['placement'] };
export type LoginField = 'method' | 'answer';
export type ActivationDraft = {
  billing: Activation['billing'] | '';
  protocol: Activation['protocol'] | '';
  models: string[];
};

function digest(value: unknown): value is string {
  return typeof value === 'string' && /^[a-f0-9]{64}$/.test(value);
}

function pairing(text: string): Pair['pairing'] | null {
  const parsed = parseJsonObject(text);
  if (!parsed || Object.keys(parsed).length !== 5) return null;
  const { build_digest, provider, placement, fingerprint, settings_digest } = parsed;
  if (!digest(build_digest) || !digest(fingerprint) || !digest(settings_digest)) return null;
  if (typeof provider !== 'string' || !provider.trim() || (placement !== 'paired' && placement !== 'managed'))
    return null;
  return { build_digest, provider, placement, fingerprint, settings_digest };
}

export function validatePair(projectId: string, draft: PairDraft): Validation<Pair, keyof PairDraft> {
  const name = draft.name.trim();
  const details = pairing(draft.pairing);
  const nameError = required(name, 'Enter an account name.');
  if (!details || draft.placement !== details.placement) {
    return {
      ok: false,
      fieldErrors: {
        name: nameError,
        pairing: details
          ? 'Use the selected placement when pairing.'
          : 'Paste only the public JSON printed by olp-runner pair.'
      }
    };
  }
  return validated({ name: nameError }, () => ({ project_id: projectId, name, pairing: details }));
}

export function approvalURL(raw?: string): URL | null {
  const url = raw && URL.parse(raw);
  if (!url || url.username || url.password) return null;
  if (url.protocol === 'https:') return url;
  const local = url.hostname === 'localhost' || url.hostname === '[::1]' || /^127(\.\d+){3}$/.test(url.hostname);
  return url.protocol === 'http:' && local ? url : null;
}

export function signInMethods(status: Result['status']) {
  return status.methods.flatMap((method, index) =>
    method.type === 'api' || method.type === 'oauth'
      ? [{ value: String(index), label: method.label || method.type }]
      : []
  );
}

export function validateLogin(
  status: Result['status'],
  pending: Result | undefined,
  value: string
): Validation<Command, LoginField> {
  if (!pending) {
    if (!signInMethods(status).some((option) => option.value === value))
      return { ok: false, fieldErrors: { method: 'Choose a sign-in method.' } };
    return { ok: true, value: { kind: 'start', method: Number(value) } };
  }
  const { step, prompt, url } = pending;
  if (!step || !prompt || (url && !approvalURL(url))) return formProblem('Cancel this sign-in and start again.');
  const answer = prompt.type === 'confirm' ? '' : value;
  if (prompt.type === 'select' && !prompt.options?.some((choice) => choice.value === answer)) {
    return { ok: false, fieldErrors: { answer: 'Choose a listed option.' } };
  }
  return validated(
    { answer: prompt.type === 'confirm' ? undefined : required(answer.trim(), 'Enter an answer.') },
    () => ({ kind: 'answer', step, answer })
  );
}

export function modelIds(status: Result['status'], protocol: ActivationDraft['protocol']) {
  return [...new Set(status.models.filter((model) => model.protocol === protocol).map((model) => model.id))];
}

export function validateActivation(
  status: Result['status'],
  draft: ActivationDraft
): Validation<Activation, keyof Activation> {
  const { protocol, models, billing } = draft;
  if (!protocol) return { ok: false, fieldErrors: { protocol: 'Choose a protocol.' } };
  const available = new Set(modelIds(status, protocol));
  if (!models.length || models.length > 100 || models.some((id) => !available.has(id)))
    return { ok: false, fieldErrors: { models: 'Select at least one model and up to 100 from this protocol.' } };
  if (protocol === 'gemini' && billing === 'metered')
    return { ok: false, fieldErrors: { billing: 'Google Gemini only supports included usage.' } };
  if (!billing) return { ok: false, fieldErrors: { billing: 'Choose how these models are billed.' } };
  return { ok: true, value: { protocol, models, billing } };
}
