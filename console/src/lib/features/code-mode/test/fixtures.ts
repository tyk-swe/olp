import type { Runner } from '../runners/api.js';
import type { CodeAccount, CodePool, CodeRoute } from '../api.js';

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
    translation: false,
    model_rewriting: false,
    paid_participation: false,
    etag: 'etag-1',
    ...overrides
  };
}

type RunnerDetails = NonNullable<CodeAccount['runner']>;

export function codeRunnerAccount({
  runner,
  ...account
}: Omit<Partial<CodeAccount>, 'runner'> & { runner?: Partial<RunnerDetails> } = {}): CodeAccount {
  return codeAccount({
    name: 'Laptop',
    adapter: 'magpie-chat-' + 'a'.repeat(32),
    ...account,
    credential_id: null,
    runner: {
      billing: 'included',
      placement: 'paired',
      provider: 'sample',
      online: true,
      build_digest: 'a'.repeat(64),
      ...runner
    }
  });
}

export function codeRunner(overrides: Partial<Runner> = {}): Runner {
  return {
    id: 'runner',
    project_id: 'project',
    owner_id: 'owner',
    name: 'Local',
    package_name: 'package',
    version: '1',
    provider: 'sample',
    placement: 'managed',
    build_id: 'build',
    execution_mode: 'external',
    runtime_state: 'offline',
    desired_state: 'running',
    last_active_at: null,
    last_error: null,
    blocked_origins: [],
    egress_mode: 'allowlist',
    allowed_origins: [],
    build_digest: 'a'.repeat(64),
    online: true,
    signed_in: false,
    status: null,
    discovered_at: null,
    profile_id: null,
    revoked_at: null,
    ...overrides
  };
}
