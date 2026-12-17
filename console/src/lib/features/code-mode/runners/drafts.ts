import type { Build, RegistryItem } from '#lib/domain/plugins/api.js';
import { activeBuilds } from '#lib/domain/plugins/queries.js';
import { parseJsonObject } from '#lib/editing/json.js';
import { isSha256Hex, formProblem, required, validated, type Validation } from '#lib/editing/validation.js';
import type { Activation, Command, Managed, Pair, Result, Runner, Upgrade } from './api.js';

export type RunnerSelection = { buildId: string; local: boolean };
export type PairDraft = { name: string; pairing: string; placement: Pair['pairing']['placement'] };
export type LoginField = 'method' | 'answer';
export type ActivationDraft = {
  billing: Activation['billing'] | '';
  protocol: Activation['protocol'] | '';
  models: string[];
};

function pairing(text: string): Pair['pairing'] | null {
  const parsed = parseJsonObject(text);
  if (!parsed) return null;
  const { build_digest, provider, placement, fingerprint, settings_digest } = parsed;
  if (!isSha256Hex(build_digest) || !isSha256Hex(fingerprint) || !isSha256Hex(settings_digest)) return null;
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

export function availableBuilds(builds: Build[], managed: boolean) {
  return activeBuilds(builds).filter((build) =>
    managed ? !!build.bundle_digest : build.egress_mode !== 'public_https'
  );
}

export function upgrades(builds: Build[], runner: Runner) {
  const current = builds.find((build) => build.id === runner.build_id);
  return availableBuilds(builds, true).filter(
    (build) =>
      build.manifest.name === runner.package_name &&
      build.manifest.providers.includes(runner.provider) &&
      build.id !== runner.build_id &&
      (!current || Date.parse(build.approved_at) > Date.parse(current.approved_at))
  );
}

export function buildOptions(builds: Build[], packages?: ReadonlyMap<string, RegistryItem>) {
  return builds.map(({ id, manifest, digest, community_package }) => {
    const name = packages?.get(community_package ?? '')?.name ?? manifest.name;
    return { value: id, label: `${manifest.version ? `${name}@${manifest.version}` : name} · ${digest.slice(0, 12)}` };
  });
}

export type LaunchDraft = { buildId: string; provider: string; name: string; options: string };
export const upgradeFields = { build_id: 'buildId', options: 'options' } as const;
export const launchFields = { ...upgradeFields, provider: 'provider', name: 'name' } as const;

export function validateUpgrade(
  draft: Pick<LaunchDraft, 'buildId' | 'options'>,
  choices: Build[]
): Validation<Upgrade, 'options' | 'buildId'> {
  const build_id = draft.buildId.trim();
  if (build_id && !choices.some((build) => build.id === build_id))
    return { ok: false, fieldErrors: { buildId: 'Choose an available upgrade.' } };
  if (!build_id && !draft.options.trim()) return formProblem('Choose a newer build or enter options.');
  return runnerSettings(build_id, draft.options);
}

function runnerSettings(build_id: string, text: string): Validation<Upgrade, 'options'> {
  const options = text.trim() ? parseJsonObject(text) : undefined;
  if (options === null) return { ok: false, fieldErrors: { options: 'Enter a JSON object.' } };
  return { ok: true, value: { ...(build_id ? { build_id } : {}), ...(options ? { options } : {}) } };
}

export function validateLaunch(
  project_id: string,
  draft: LaunchDraft,
  choices: Build[] | undefined
): Validation<Managed, keyof LaunchDraft> {
  const build_id = draft.buildId.trim();
  const provider = draft.provider.trim();
  const name = draft.name.trim();
  const selected = choices?.find((build) => build.id === build_id);
  const settings = runnerSettings(build_id, draft.options);
  if (!settings.ok) return settings;
  return validated(
    {
      buildId: !build_id || (choices && !selected) ? 'Choose an approved build.' : undefined,
      provider:
        !provider || (choices && !selected?.manifest.providers.includes(provider))
          ? 'Choose an exported provider.'
          : undefined,
      name: required(name, 'Enter an account name.')
    },
    () => ({ ...settings.value, project_id, build_id, provider, name })
  );
}
