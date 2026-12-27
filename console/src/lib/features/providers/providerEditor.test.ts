import { describe, expect, it } from 'vitest';
import type { components } from '#lib/management/schema.js';
import {
  buildCreateProviderInput,
  buildUpdateProviderInput,
  createProviderDraft,
  providerEditValues,
  type ProviderDraft
} from './providerEditor';
import { disableNotice, probeSummary } from './providerReadiness';
import { validateConnection } from './wizard/connectionValidation';
import { parseManualModelNames } from '#lib/features/providers/models/modelNames.js';
import { providerKind } from './test/fixtures';

const preset: components['schemas']['ProviderPresetResponse'] = {
  id: 'hosted',
  label: 'Hosted',
  description: '',
  documentation_label: 'Documentation',
  documentation_url: 'https://example.test/docs',
  endpoint: 'https://example.test/v1',
  auth_mode: 'api_key',
  discovery: true,
  maintainer: 'Maintainer',
  placeholder: false,
  profile_id: 'hosted-profile',
  profile_revision: 'v1'
};

const spec = providerKind({
  auth_modes: [
    { mode: 'api_key', label: 'API key', credential: 'required' },
    { mode: 'none', label: 'None', credential: 'forbidden' }
  ],
  presets: [preset]
});

const emptyOptions = { vendor_id: null, limits: null, credential_headers: [], models: {}, shared_token_quotas: [] };

function connectionErrors(draft: ProviderDraft, kind = spec, credentialAlreadyStored = false) {
  const checked = validateConnection(draft, kind, { credentialAlreadyStored });
  return checked.ok ? {} : checked.fieldErrors;
}

function completeDraft() {
  const draft = createProviderDraft(spec);
  draft.name = 'Service';
  draft.profileId = 'compatible-chat';
  draft.profileRevision = '1';
  draft.endpoint = 'https://example.test/v1';
  return draft;
}

function externalDraft(reference?: string) {
  const draft = completeDraft();
  draft.useExternalCredential = true;
  if (reference !== undefined) draft.externalCredentialReference = reference;
  return draft;
}

describe('provider editing', () => {
  it.each([
    { store: 'aws', secret_id: 'prod/provider', version: 'a1b2c3d4-e5f6-7890-abcd-ef1234567890', region: 'us-east-1' },
    { store: 'gcp', secret_id: 'projects/project/secrets/provider', version: '3' },
    {
      store: 'azure',
      secret_id: 'https://vault.vault.azure.net/secrets/provider',
      version: '0123456789abcdef0123456789abcdef'
    },
    {
      store: 'azure',
      secret_id: ' https://VAULT.VAULT.AZURE.NET/secrets/name ',
      version: '0123456789abcdef0123456789abcdef',
      region: null,
      field: null
    },
    { store: 'vault', secret_id: 'HTTPS://Vault.example.test/v1/secret/data/service', version: '1', field: 'api_key' }
  ])('accepts a version-pinned $store reference', (reference) => {
    expect(connectionErrors(externalDraft(JSON.stringify(reference)))).toEqual({});
  });

  it('passes through custom vault hosts, versions and extra fields', () => {
    const reference = {
      store: 'azure',
      secret_id: 'https://vault.internal/secrets/key',
      version: 'current',
      tenant: 'region'
    };
    const draft = externalDraft(JSON.stringify(reference));
    expect(buildCreateProviderInput(draft, spec).credential_reference).toEqual(reference);
  });

  it('keeps unrelated configuration when editing a saved provider', () => {
    const values = providerEditValues({
      name: 'Service',
      configuration: {
        kind: 'openai_compatible',
        auth_mode: 'api_key',
        profile_id: 'compatible-chat',
        profile_revision: '1',
        endpoint: 'https://old.example.test',
        options: { ...emptyOptions, vendor_id: 'hosted', semantic_headers: { 'X-Tenant': 'acme' } }
      }
    });
    values.name = '  Renamed  ';
    values.endpoint = '  https://new.example.test/v1  ';

    expect(buildUpdateProviderInput(values)).toMatchObject({
      name: 'Renamed',
      configuration: {
        kind: 'openai_compatible',
        profile_id: 'compatible-chat',
        profile_revision: '1',
        endpoint: 'https://new.example.test/v1',
        options: { vendor_id: 'hosted', semantic_headers: { 'X-Tenant': 'acme' } }
      }
    });
  });
});

describe('provider activation readiness', () => {
  it('reports disable notices and probe details', () => {
    expect(disableNotice(null)).toContain('No revision is serving traffic');
    expect(disableNotice(7)).toContain('Traffic stops routing to this provider shortly');
    expect(disableNotice(7)).not.toContain('runtime generation');
    expect(probeSummary({ detail: 'Connected', probe_type: 'discovery', discovered_models: 1 })).toContain(
      '1 model seen'
    );
    expect(probeSummary({ detail: 'Connected', probe_type: 'discovery', discovered_models: 2 })).toContain(
      '2 models seen'
    );
    expect(probeSummary({ detail: 'Connected', probe_type: 'discovery', discovered_models: null })).toBe(
      'Connected · discovery probe'
    );
    expect(parseManualModelNames(' model-a, model-b\n\n model-c ')).toEqual(['model-a', 'model-b', 'model-c']);
  });
});
