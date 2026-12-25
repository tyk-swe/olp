import { validated, type FieldErrors, type Validation } from '#lib/editing/validation.js';
import {
  ConfigurationDraft,
  type ConfigurationPatch
} from '#lib/features/providers/configuration/configurationDraft.svelte.js';
import { ProviderCreateDraft, ProviderEditDraft } from './providerDraft.svelte';
import type { ExternalCredentialReference } from '#lib/features/providers/credentials/credentials.js';
import { parseExternalReference } from '#lib/features/providers/credentials/externalReference.js';
import { NativeNumber, nativeObject } from '#lib/nativeJson.js';
import type { Provider, ProviderKind, ProviderKindCapability, ProviderProfile } from '#lib/domain/providers/api.js';
import type { CreateProviderInput, ProviderAuthMode, UpdateProviderInput } from '#lib/features/providers/providers.js';
import { pluginOptionFields } from '#lib/features/providers/configuration/profiles.js';
import { requiresCredential } from '#lib/features/providers/configuration/providerKindSpec.js';
import { parseManualModelNames } from '#lib/features/providers/models/modelNames.js';
import { HEALTH_SETTINGS, type HealthSettingSpec } from '#lib/features/settings/validation.js';
import type { ConnectionField } from './wizard/connectionValidation';

export type ProviderEditValues = {
  document: ConfigurationDraft;
  profileId: string;
  profileRevision: string;
  options: Provider['configuration']['options'];
  name: string;
  endpoint: string;
  apiVersion: string;
  cloudRegion: string;
  cloudProject: string;
  deployment: string;
  authMode: ProviderAuthMode;
};

export type ProviderDraft = ProviderEditValues & {
  kind: ProviderKind;
  credential: string;
  useExternalCredential: boolean;
  externalCredentialReference: string;
  model: string;
  projectId: string;
  presetId: string;
  credentialHeaders: string;
};

export function emptyProviderOptions(): NonNullable<Provider['configuration']['options']> {
  return { vendor_id: null, limits: null, credential_headers: [], models: {}, shared_token_quotas: [] };
}

export function createProviderDraft(
  spec: ProviderKindCapability,
  configuration?: Provider['configuration']
): ProviderDraft {
  return new ProviderCreateDraft(
    configuration ?? {
      kind: spec.kind,
      auth_mode: spec.default_auth_mode,
      profile_id: '',
      profile_revision: '',
      endpoint: null,
      api_version: null,
      cloud_region: null,
      cloud_project: null,
      deployment: null,
      options: emptyProviderOptions()
    }
  );
}

export function selectPluginProfile(
  values: ProviderEditValues & { credential?: string },
  profile: Pick<ProviderProfile, 'id' | 'revision' | 'options_schema' | 'authentication'> | undefined
): void {
  const nextProfileId = profile?.id ?? '';
  const nextProfileRevision = profile?.revision ?? '';
  if (values.profileId !== nextProfileId || values.profileRevision !== nextProfileRevision) {
    values.credential = '';
  }
  const authentication = profile?.authentication[0];
  const previousProfileId = values.document.text(['profile_id']);
  const updates: ConfigurationPatch[] = [
    [['profile_id'], nextProfileId || undefined],
    ...(previousProfileId !== nextProfileId ? ([[['batch_storage'], null]] as ConfigurationPatch[]) : []),
    [['profile_revision'], nextProfileRevision || undefined],
    [['endpoint'], null],
    ...(authentication ? ([[['auth_mode'], authentication]] as ConfigurationPatch[]) : [])
  ];
  const options = values.document.at(['options', 'plugin_options']);
  if (nativeObject(options)) {
    const declared = pluginOptionFields(profile).map((option) => option.name);
    const kept = Object.entries(options).filter(([name]) => declared.includes(name));
    updates.push([['options', 'plugin_options'], kept.length ? Object.fromEntries(kept) : undefined]);
  }
  values.document.patch(updates);
}

export function buildCreateProviderInput(
  draft: ProviderDraft,
  spec: ProviderKindCapability,
  credentialReference?: ExternalCredentialReference
): CreateProviderInput {
  return {
    name: draft.name.trim(),
    project_id: draft.projectId || null,
    configuration: draft.document.configuration(),
    ...(draft.useExternalCredential && requiresCredential(spec, draft.authMode)
      ? {
          credential_reference:
            credentialReference ??
            (() => {
              const parsed = parseExternalReference(draft.externalCredentialReference);
              return parsed.ok ? parsed.value : undefined;
            })()
        }
      : {}),
    credential: requiresCredential(spec, draft.authMode) && !draft.useExternalCredential ? draft.credential : undefined,
    model: draft.model.trim() || undefined,
    display_name: draft.model.trim() ? draft.name.trim() : undefined
  };
}

export function providerEditValues(current: Pick<Provider, 'name' | 'configuration'>): ProviderEditValues {
  return new ProviderEditDraft(current.name, current.configuration, current.configuration.kind);
}

const HEALTH_ERROR_FIELD: Record<HealthSettingSpec['policyField'], ConnectionField> = {
  failure_threshold: 'healthFailureThreshold',
  failure_window_seconds: 'healthFailureWindowSeconds',
  circuit_open_seconds: 'healthCircuitOpenSeconds',
  rate_limit_cooldown_seconds: 'healthRateLimitCooldownSeconds',
  max_cooldown_seconds: 'healthMaxCooldownSeconds',
  credential_cooldown_seconds: 'healthCredentialCooldownSeconds'
};

function validateHealthPolicyDraft(values: ProviderEditValues): FieldErrors<ConnectionField> {
  const raw = values.document.at(['options', 'health_policy']);
  if (!nativeObject(raw)) return {};
  const errors: Partial<Record<ConnectionField, string>> = {};
  for (const spec of HEALTH_SETTINGS) {
    const value = raw[spec.policyField];
    if (value === undefined || value === null || value === '') continue;
    const numeric =
      value instanceof NativeNumber
        ? /^-?\d+$/.test(value.source)
          ? Number.parseInt(value.source, 10)
          : Number.NaN
        : typeof value === 'number'
          ? value
          : Number.NaN;
    const valid = Number.isInteger(numeric) && numeric >= spec.min && numeric <= spec.max;
    if (!valid) {
      const suffix = spec.unit === 'seconds' ? ' seconds' : '';
      errors[HEALTH_ERROR_FIELD[spec.policyField]] = `Use an integer from ${spec.min} to ${spec.max}${suffix}.`;
    }
  }
  return errors;
}

export function validateProviderSettings(values: ProviderEditValues) {
  return validated<UpdateProviderInput, ConnectionField>(
    { name: values.name.trim() ? undefined : 'Enter a provider name.', ...validateHealthPolicyDraft(values) },
    () => buildUpdateProviderInput(values)
  );
}

export function buildUpdateProviderInput(values: ProviderEditValues): UpdateProviderInput {
  return { name: values.name.trim(), configuration: values.document.configuration() };
}

export function validateModelNames(value: string): Validation<string[], 'manualModelNames'> {
  const names = parseManualModelNames(value);
  return validated(
    { manualModelNames: names.length ? undefined : 'Enter at least one upstream model identifier.' },
    () => names
  );
}
