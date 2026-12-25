import { validated, type FieldErrors, type Validation } from '#lib/editing/validation.js';
import type { ProviderKindCapability, ProviderVendor, ProviderProfile } from '#lib/domain/providers/api.js';
import type { ExternalCredentialReference } from '#lib/features/providers/credentials/credentials.js';
import { parseExternalReference } from '#lib/features/providers/credentials/externalReference.js';
import { buildCreateProviderInput, type ProviderDraft } from '../providerEditor';
import { requiresCredential, requiresProbeModel } from '#lib/features/providers/configuration/providerKindSpec.js';
import type { CreateProviderInput } from '../providers';

export type ConnectionField =
  | 'name'
  | 'authMode'
  | 'profileId'
  | 'endpoint'
  | 'apiVersion'
  | 'cloudRegion'
  | 'cloudProject'
  | 'deployment'
  | 'model'
  | 'credentialHeaders'
  | 'credential'
  | 'externalCredentialReference'
  | 'configuration'
  | 'healthFailureThreshold'
  | 'healthFailureWindowSeconds'
  | 'healthCircuitOpenSeconds'
  | 'healthRateLimitCooldownSeconds'
  | 'healthMaxCooldownSeconds'
  | 'healthCredentialCooldownSeconds';

type Context = {
  credentialAlreadyStored: boolean;
  profiles?: readonly ProviderProfile[];
  vendors?: readonly ProviderVendor[];
};

const kindFields = {
  endpoint: { field: 'endpoint', missing: 'Enter the endpoint.' },
  api_version: { field: 'apiVersion', missing: 'Enter the API version.' },
  cloud_region: { field: 'cloudRegion', missing: 'Enter the cloud region.' },
  cloud_project: { field: 'cloudProject', missing: 'Enter the cloud project.' },
  deployment: { field: 'deployment', missing: 'Enter the deployment.' },
  model: { field: 'model', missing: 'Enter an upstream model ID.' }
} as const;

function isKindField(field: string): field is keyof typeof kindFields {
  return Object.hasOwn(kindFields, field);
}

function missingKindFields(
  draft: ProviderDraft,
  spec: ProviderKindCapability,
  profiles?: readonly ProviderProfile[]
): FieldErrors<ConnectionField> {
  const profile = profiles?.find((item) => item.id === draft.profileId && item.revision === draft.profileRevision);
  return Object.fromEntries(
    spec.fields.flatMap(({ field, required }) => {
      if (!required || !isKindField(field)) return [];
      if (profile?.hosting === 'azure-v1' && (field === 'deployment' || field === 'api_version')) return [];
      const kind = kindFields[field];
      return draft[kind.field].trim() ? [] : [[kind.field, kind.missing]];
    })
  );
}

function credentialCheck(
  draft: ProviderDraft,
  spec: ProviderKindCapability,
  alreadyStored: boolean
): { errors: FieldErrors<ConnectionField>; reference?: ExternalCredentialReference } {
  if (!requiresCredential(spec, draft.authMode)) return { errors: {} };
  if (!draft.useExternalCredential)
    return { errors: alreadyStored || draft.credential.trim() ? {} : { credential: 'Enter the credential.' } };
  const reference = parseExternalReference(draft.externalCredentialReference);
  if (reference.ok) return { errors: {}, reference: reference.value };
  return {
    errors: { externalCredentialReference: reference.formError ?? 'Enter a valid external credential reference.' }
  };
}

export function validateConnection(
  draft: ProviderDraft,
  spec: ProviderKindCapability,
  { credentialAlreadyStored, profiles, vendors }: Context
): Validation<CreateProviderInput, ConnectionField> {
  const issue = draft.document.issue;
  if (issue) return { ok: false, fieldErrors: { configuration: issue } };
  const probeModelMissing = requiresProbeModel(draft, spec, profiles, vendors) && !draft.model.trim();
  const credential = credentialCheck(draft, spec, credentialAlreadyStored);
  return validated<CreateProviderInput, ConnectionField>(
    {
      name: draft.name.trim() ? undefined : 'Enter a provider name.',
      profileId:
        !draft.profileId || !draft.profileRevision
          ? draft.kind === 'plugin'
            ? 'Choose a plugin profile.'
            : 'Choose an API profile.'
          : undefined,
      ...(probeModelMissing ? { model: kindFields.model.missing } : {}),
      ...missingKindFields(draft, spec, profiles),
      ...credential.errors
    },
    () => buildCreateProviderInput(draft, spec, credential.reference)
  );
}

export const settingsServerFields = {
  name: 'name',
  'configuration.auth_mode': 'authMode',
  'configuration.cloud_region': 'cloudRegion',
  'configuration.cloud_project': 'cloudProject',
  'configuration.api_version': 'apiVersion',
  'configuration.deployment': 'deployment',
  'configuration.profile_id': 'profileId',
  'configuration.profile_revision': 'profileId',
  'configuration.endpoint': 'endpoint',
  'configuration.options.health_policy.failure_threshold': 'healthFailureThreshold',
  'configuration.options.health_policy.failure_window_seconds': 'healthFailureWindowSeconds',
  'configuration.options.health_policy.circuit_open_seconds': 'healthCircuitOpenSeconds',
  'configuration.options.health_policy.rate_limit_cooldown_seconds': 'healthRateLimitCooldownSeconds',
  'configuration.options.health_policy.max_cooldown_seconds': 'healthMaxCooldownSeconds',
  'configuration.options.health_policy.credential_cooldown_seconds': 'healthCredentialCooldownSeconds'
} as const;

export function connectionServerFields(
  draft: ProviderDraft,
  spec: ProviderKindCapability
): Readonly<Record<string, ConnectionField>> {
  return {
    ...settingsServerFields,
    model: 'model',
    display_name: 'name',

    ...(draft.authMode === 'headers' ? { 'configuration.options.credential_headers': 'credentialHeaders' } : {}),
    ...(requiresCredential(spec, draft.authMode)
      ? draft.useExternalCredential
        ? { credential_reference: 'externalCredentialReference' }
        : { credential: 'credential' }
      : {})
  };
}
