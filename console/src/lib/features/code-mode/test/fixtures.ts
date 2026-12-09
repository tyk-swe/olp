import type { CodeAccount, CodeClientConfiguration, CodePool, CodeRoute } from '../api';

export function codeAccount(overrides: Partial<CodeAccount> = {}): CodeAccount {
  return {
    id: 'acc-1',
    project_id: 'atlas',
    provider_id: 'prov-1',
    credential_id: 'cred-1',
    name: 'Codex',
    principal: 'acct_1',
    adapter: 'codex',
    models: ['gpt-5.4'],
    enabled: true,
    eligible: true,
    draining: false,
    grant_state: 'current',
    health: 'healthy',
    remaining_pins: 0,
    last_activity_at: null,
    max_concurrency: null,
    extra_usage_enabled: null,
    allowance: null,
    allowance_signal: 'none',
    allowance_signal_reason: null,
    cooldowns: [],
    etag: 'etag-acc',
    ...overrides
  };
}

export function codePool(overrides: Partial<CodePool> = {}): CodePool {
  return {
    id: 'pool-1',
    project_id: 'atlas',
    name: 'Pool',
    kind: 'personal',
    owner_user_id: null,
    account_ids: ['acc-1'],
    account_weights: {},
    api_key_ids: [],
    etag: 'etag-pool',
    ...overrides
  };
}

export function codeRoute(overrides: Partial<CodeRoute> = {}): CodeRoute {
  return {
    id: 'route-1',
    project_id: 'atlas',
    slug: 'team-coding',
    pool_id: 'pool-1',
    models: ['gpt-5.4'],
    adapters: ['codex'],
    enabled: true,
    revision: 1,
    revision_id: 'rev-1',
    published_at: '2026-12-01T00:00:00Z',
    messages_to_codex: false,
    model_rewriting: false,
    paid_participation: false,
    etag: 'etag-1',
    ...overrides
  };
}

export function codeClientConfiguration(overrides: Partial<CodeClientConfiguration> = {}): CodeClientConfiguration {
  return {
    route_slug: 'team-coding',
    revision_id: 'rev-1',
    revision: 1,
    base_url: 'https://olp.example/code/team-coding',
    native_models: ['gpt-5.4'],
    models: [],
    adapters: ['codex'],
    client: 'codex',
    platform: 'linux',
    file: '~/.codex/config.toml',
    instructions: 'Merge into config.toml.',
    supported_clients: ['codex'],
    client_version: '0.171.0',
    model: 'gpt-5.4',
    plan_model: null,
    small_model: null,
    format: 'toml',
    configuration: 'model = "gpt-5.4"',
    qualification_gaps: [],
    ...overrides
  };
}
