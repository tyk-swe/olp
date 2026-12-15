import { describe, expect, it } from 'vitest';
import type { ProviderPreset } from '#lib/features/providers/models/models.js';
import type { Provider } from '#lib/domain/providers/api.js';
import {
  buildCreateProviderInput,
  buildUpdateProviderInput,
  createProviderDraft,
  providerEditValues,
  selectPluginProfile,
  type ProviderDraft,
  type ProviderEditValues
} from './providerEditor';
import {
  activationReady,
  disableNotice,
  probeSummary,
  providerStatus,
  providerStatusTone,
  type ProviderReadiness
} from './providerReadiness';
import { validateConnection } from './wizard/connectionValidation';
import { parseManualModelNames } from '#lib/features/providers/models/modelNames.js';
import { choiceDraft, providerChoices } from './configuration/providerChoices';
import { providerKind, providerProfile } from './test/fixtures';

const preset: ProviderPreset = {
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
  it('requires the name, profile, endpoint, and credential before creating a provider', () => {
    const draft = createProviderDraft(spec);
    expect(connectionErrors(draft)).toEqual({
      name: 'Enter a provider name.',
      profileId: 'Choose an API profile.',
      endpoint: 'Enter the endpoint.',
      credential: 'Enter the credential.'
    });

    draft.name = '  Service  ';
    draft.profileId = 'compatible-chat';
    draft.profileRevision = '1';
    draft.endpoint = '  https://example.test/v1  ';
    draft.credential = 'secret';
    draft.model = '  model-id  ';
    draft.credentialHeaders = ' X-Token, X-Tenant\nX-Other ';

    expect(connectionErrors(draft)).toEqual({});
    expect(buildCreateProviderInput(draft, spec)).toMatchObject({
      name: 'Service',
      project_id: null,
      credential: 'secret',
      model: 'model-id',
      display_name: 'Service',
      configuration: {
        kind: 'openai_compatible',
        profile_id: 'compatible-chat',
        profile_revision: '1',
        endpoint: 'https://example.test/v1',
        auth_mode: 'api_key',
        options: { credential_headers: ['X-Token', 'X-Tenant', 'X-Other'] }
      }
    });
  });

  it('trims and clears shared connection fields the same way when creating and editing', () => {
    const configuration: Provider['configuration'] = {
      kind: 'openai_compatible',
      auth_mode: 'api_key',
      profile_id: 'compatible-chat',
      profile_revision: '1'
    };
    const drafts: ProviderEditValues[] = [
      createProviderDraft(spec, configuration),
      providerEditValues({ name: 'Service', configuration })
    ];

    for (const draft of drafts) {
      draft.endpoint = '  https://example.test/v1  ';
      draft.apiVersion = '  2026-01-01  ';
      draft.cloudRegion = '  us-east-1  ';
      draft.cloudProject = '  project-a  ';
      draft.deployment = '  deployment-a  ';

      expect(draft.document.configuration()).toMatchObject({
        endpoint: 'https://example.test/v1',
        api_version: '2026-01-01',
        cloud_region: 'us-east-1',
        cloud_project: 'project-a',
        deployment: 'deployment-a'
      });

      draft.endpoint = '   ';
      draft.apiVersion = '   ';
      draft.cloudRegion = '   ';
      draft.cloudProject = '   ';
      draft.deployment = '   ';

      expect(draft.document.configuration()).toMatchObject({
        endpoint: null,
        api_version: null,
        cloud_region: null,
        cloud_project: null,
        deployment: null
      });
    }
  });

  it('resets batch storage only when the profile changes and keeps the edit kind locked', () => {
    const batchStorage = { input_uri_prefix: 's3://batch-input/', output_uri_prefix: 's3://batch-output/' };
    const configuration: Provider['configuration'] = {
      kind: 'openai_compatible',
      auth_mode: 'api_key',
      profile_id: 'batch-profile',
      profile_revision: '1',
      batch_storage: batchStorage
    };
    const drafts: ProviderEditValues[] = [
      createProviderDraft(spec, configuration),
      providerEditValues({ name: 'Service', configuration })
    ];

    for (const draft of drafts) {
      draft.profileId = 'batch-profile';
      expect(draft.document.configuration().batch_storage).toEqual(batchStorage);
      draft.profileId = 'next-batch-profile';
      expect(draft.document.configuration().batch_storage).toBeNull();
    }

    const edit = providerEditValues({ name: 'Service', configuration });
    edit.document.set(['kind'], 'anthropic');
    expect(() => buildUpdateProviderInput(edit)).toThrow('The connector kind is fixed for an existing provider.');
  });

  it('asks for the values a kind requires and keeps a stored credential', () => {
    const search: typeof spec = {
      ...spec,
      kind: 'azure_ai_search',
      fields: [
        { field: 'cloud_region', label: 'Region', required: true },
        { field: 'api_version', label: 'API version', required: false },
        { field: 'model', label: 'Index name', required: true }
      ],
      presets: []
    };
    const draft = createProviderDraft(search);
    draft.name = 'Search';

    expect(connectionErrors(draft, search, true)).toEqual({
      profileId: 'Choose an API profile.',
      cloudRegion: 'Enter the cloud region.',
      model: 'Enter an upstream model ID.'
    });
  });

  it('sends an external credential reference instead of a pasted secret', () => {
    const draft = externalDraft();
    draft.credential = 'secret from an earlier selection';
    expect(connectionErrors(draft)).toHaveProperty('externalCredentialReference');

    const reference = {
      store: 'vault',
      secret_id: 'https://vault.example.test/v1/secret/data/service',
      version: '1',
      field: 'api_key'
    };
    draft.externalCredentialReference = JSON.stringify(reference);

    expect(connectionErrors(draft)).toEqual({});
    expect(buildCreateProviderInput(draft, spec)).toMatchObject({
      credential: undefined,
      credential_reference: reference
    });
  });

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

  it.each([
    ['not JSON', 'Enter a JSON object with store, secret_id and immutable version.'],
    [
      '{"store":"vault","secret_id":"service-key","version":""}',
      'Choose a supported store, secret ID and immutable version.'
    ],
    ['{"store":"vault","secret_id":"service-key","version":"1"}', 'Enter a Vault field.'],
    ['{"store":"aws","secret_id":"service-key","version":"current"}', 'Enter an AWS region.']
  ])('rejects an invalid external credential reference before submission', (reference, issue) => {
    expect(connectionErrors(externalDraft(reference))).toEqual({ externalCredentialReference: issue });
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

  it('clears stale credentials and undeclared options when selecting a plugin profile', () => {
    const draft = createProviderDraft(
      { ...spec, kind: 'plugin' },
      {
        kind: 'plugin',
        auth_mode: 'static_credential',
        endpoint: 'https://old.example.test',
        profile_id: 'old-profile',
        profile_revision: 'old-revision',
        options: { ...emptyOptions, plugin_options: { keep: 'value', remove: 'stale' } }
      }
    );
    draft.credential = 'secret';

    selectPluginProfile(draft, {
      id: 'new-profile',
      revision: 'new-revision',
      authentication: ['grant'],
      options_schema: { properties: { keep: { type: 'string' } } }
    });

    expect(draft).toMatchObject({
      profileId: 'new-profile',
      profileRevision: 'new-revision',
      endpoint: '',
      authMode: 'grant',
      credential: ''
    });
    expect(draft.document.configuration().options?.plugin_options).toEqual({ keep: 'value' });
  });

  it('replaces preset settings and credentials but preserves custom names when switching providers', () => {
    const selected = { ...preset, auth_mode: 'none' as const };
    const presetSpec = { ...spec, presets: [selected] };
    const direct = providerKind({ kind: 'anthropic', label: 'Direct', fields: [] });
    const profiles = [
      providerProfile({ kind: direct.kind, id: 'other' }),
      providerProfile({ kind: direct.kind, id: 'anthropic-messages', revision: 'custom' })
    ];
    const choices = providerChoices([presetSpec, direct], [], profiles);
    const hosted = choiceDraft(choices.find((option) => option.id === selected.id)!);
    expect(buildCreateProviderInput(hosted, presetSpec)).toMatchObject({
      name: selected.label,
      configuration: {
        kind: presetSpec.kind,
        endpoint: selected.endpoint,
        auth_mode: selected.auth_mode,
        profile_id: selected.profile_id,
        profile_revision: selected.profile_revision,
        options: { vendor_id: selected.id }
      }
    });
    hosted.name = 'Custom name';
    hosted.credential = 'secret';
    hosted.externalCredentialReference = 'reference';
    hosted.useExternalCredential = true;
    hosted.model = 'old-model';
    hosted.credentialHeaders = 'X-Token';
    const next = choiceDraft(
      choices.find((option) => option.id === direct.kind)!,
      hosted,
      selected.label
    );
    expect(next).toMatchObject({
      name: hosted.name,
      kind: direct.kind,
      profileId: profiles[1].id,
      profileRevision: profiles[1].revision,
      endpoint: '',
      credential: '',
      externalCredentialReference: '',
      useExternalCredential: false,
      credentialHeaders: '',
      model: ''
    });
  });
});

const ready: ProviderReadiness = {
  state: 'draft',
  connector_ready: true,
  enabled_model_count: 1,
  last_probe_at: '2026-01-02T00:00:00Z',
  last_probe_status: 'succeeded',
  updated_at: '2026-01-01T00:00:00Z'
};

describe('provider activation readiness', () => {
  it('permits activation only for a ready draft or active provider with pending changes', () => {
    const cases: [ProviderReadiness | null, boolean][] = [
      [ready, true],
      [{ ...ready, state: 'active', pending_activation: true }, true],
      [{ ...ready, state: 'active', pending_activation: false }, false],
      [{ ...ready, state: 'disabled' }, false],
      [{ ...ready, connector_ready: false }, false],
      [{ ...ready, enabled_model_count: 0 }, false],
      [{ ...ready, last_probe_at: null }, true],
      [{ ...ready, last_probe_status: 'failed' }, true],
      [null, false]
    ];
    for (const [value, expected] of cases) expect(activationReady(value)).toBe(expected);
  });

  it('describes disabled, active and pending revisions with matching tones', () => {
    const cases: [Parameters<typeof providerStatus>[0], string, ReturnType<typeof providerStatusTone>][] = [
      [{ state: 'disabled', active_revision: 2, pending_activation: true }, 'Disabled · not serving', 'danger'],
      [
        { state: 'active', active_revision: 2, pending_activation: true },
        'Revision 2 live · changes pending',
        'warning'
      ],
      [{ state: 'active', active_revision: 2, pending_activation: false }, 'Revision 2 active', 'success'],
      [{ state: 'draft', pending_activation: false }, 'Draft', 'warning']
    ];
    for (const [state, label, tone] of cases) {
      expect(providerStatus(state)).toBe(label);
      expect(providerStatusTone(state)).toBe(tone);
    }
  });

  it('reports disable generations and probe details', () => {
    expect(disableNotice(null)).toContain('No revision is serving traffic');
    expect(disableNotice(7)).toContain('generation 7');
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
