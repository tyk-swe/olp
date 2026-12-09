import type { ProviderResource, RetrievalBinding } from '../api';
import type { NativeEndpoint } from '../nativeLifecycle';

export function providerResource(overrides: Partial<ProviderResource> = {}): ProviderResource {
  return {
    id: 'context_cache_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
    kind: 'context_cache',
    provider_id: '00000000-0000-4000-8000-000000000001',
    provider_name: 'Vertex AI',
    api_key_id: '00000000-0000-4000-8000-000000000002',
    api_key_name: 'prod-key',
    route: 'gemini-main',
    state: 'active',
    upstream_id: 'cachedContents/123',
    upstream_model: 'gemini-2.5-pro',
    created_at: '2026-04-01T00:00:00Z',
    updated_at: '2026-04-01T01:00:00Z',
    expires_at: '2026-04-02T00:00:00Z',
    retained_settlement: {
      state: 'evidence_missing',
      missing_evidence: true,
      remote_terminated: false,
      last_error: 'awaiting usage interval',
      next_observation_at: '2026-04-01T02:00:00Z',
      models: ['gemini-2.5-flash']
    },
    ...overrides
  };
}

export function retrievalBinding(overrides: Partial<RetrievalBinding> = {}): RetrievalBinding {
  return {
    id: '00000000-0000-4000-8000-000000000010',
    project_id: '00000000-0000-4000-8000-000000000011',
    name: 'Docs KB',
    route: 'docs-search',
    target_id: '00000000-0000-4000-8000-000000000012',
    provider_id: '00000000-0000-4000-8000-000000000013',
    backend: 'bedrock_knowledge_base',
    backend_resource: 'KB123456',
    fields: { metadata: { tenant: 'tenant_id' } },
    key_grants: ['00000000-0000-4000-8000-000000000014'],
    enabled: true,
    revision_id: '00000000-0000-4000-8000-000000000021',
    revision: 1,
    etag: 'etag-1',
    retired_at: null,
    ...overrides
  };
}

export function nativeEndpoint(overrides: Partial<NativeEndpoint> = {}): NativeEndpoint {
  return {
    operation: 'fine_tuning',
    surface: 'openai',
    kind: 'fine_tuning_job',
    action: 'create',
    method: 'POST',
    pattern: '/v1/fine_tuning/jobs',
    ancestors: [],
    metered: true,
    ...overrides
  };
}
