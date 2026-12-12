import type { Provider, ProviderKindCapability, ProviderProfile } from '#lib/domain/providers/api.js';
import type { BillingImport } from '#lib/features/providers/billing/billing.js';
import type { ProviderModel } from '#lib/features/providers/models/models.js';
import type { GrantEnrollment, GrantEnrollmentCompletion } from '#lib/features/providers/credentials/grants.js';

export function provider(overrides: Partial<Provider> = {}): Provider {
  return {
    id: 'provider',
    etag: 'provider-version',
    name: 'Service',
    configuration: {
      kind: 'openai_compatible',
      auth_mode: 'api_key',
      profile_id: 'compatible-chat',
      profile_revision: '1',
      endpoint: 'https://example.test/v1'
    },
    capability_count: 0,
    certified_capability_count: 0,
    enabled_model_count: 0,
    model_count: 0,
    connector_ready: false,
    pending_activation: true,
    project_id: null,
    project_name: null,
    state: 'draft',
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...overrides
  };
}

export function providerKind(overrides: Partial<ProviderKindCapability> = {}): ProviderKindCapability {
  return {
    kind: 'openai_compatible',
    label: 'Compatible provider',
    description: '',
    default_auth_mode: 'api_key',
    auth_modes: [{ mode: 'api_key', label: 'API key', credential: 'required' }],
    fields: [{ field: 'endpoint', label: 'Endpoint', required: true }],
    presets: [],
    ...overrides
  };
}

export function providerProfile(overrides: Partial<ProviderProfile> = {}): ProviderProfile {
  return {
    id: 'compatible-chat',
    revision: '1',
    label: 'OpenAI-compatible Chat',
    kind: 'openai_compatible',
    dialect: 'openai-chat',
    dialect_revision: 'v1',
    hosting: 'direct-openai',
    authentication: ['api_key'],
    transport: 'http',
    operations: ['generation'],
    semantic_headers: [],
    query_settings: [],
    documentation: '',
    strict: true,
    operation_dialects: {},
    default_schemas: {},
    ...overrides
  };
}

export function providerModel(overrides: Partial<ProviderModel> = {}): ProviderModel {
  return {
    id: 'model',
    display_name: 'Fixture model',
    upstream_model: 'fixture',
    enabled: false,
    capabilities: [],
    ...overrides
  };
}

export function billingImport(overrides: Partial<BillingImport> = {}): BillingImport {
  return {
    provider_id: 'provider',
    source: 'openai_costs',
    enabled: true,
    scope: {},
    credential_configured: true,
    etag: 'initial',
    status: {
      next_import_at: null,
      last_import_at: null,
      last_success_at: null,
      last_error_code: null,
      imported_from: null,
      imported_through: null,
      source_revision: null
    },
    ...overrides
  };
}

export function grantEnrollment(overrides: Partial<GrantEnrollment> = {}): GrantEnrollment {
  return {
    id: 'enrollment-id',
    provider_id: 'provider',
    slot_id: 'slot-id',
    expires_at: '2026-01-01T00:00:00Z',
    authorization_url: 'https://example.test/authorize',
    ...overrides
  };
}

export function grantCompletion(overrides: Partial<GrantEnrollmentCompletion> = {}): GrantEnrollmentCompletion {
  return {
    provider_id: 'provider',
    credential_id: 'credential-id',
    credential_version: 2,
    etag: 'new-version',
    principal: 'operator',
    ...overrides
  };
}
