import type { Build } from '#lib/domain/plugins/api.js';
import type { Runner } from '../runners/api.js';
import type { Share } from '../sharing/api.js';
import type { CodeAccount, CodeClientConfiguration, CodePool, CodeRoute } from '../api.js';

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

export function codeShare(overrides: Partial<Share> = {}): Share {
  return {
    id: 'offer',
    project_id: 'atlas',
    pool_id: 'pool-1',
    runner_id: 'paired',
    account_name: 'Laptop',
    billing: 'metered',
    provider: 'Provider',
    build_digest: 'a'.repeat(64),
    models: ['small'],
    offered_by: 'owner',
    offered_at: '2026-01-01T00:00:00Z',
    approved_at: null,
    approved_by: null,
    revoked_at: null,
    ...overrides
  };
}

export function pluginBuild(overrides: Partial<Build> = {}): Build {
  return {
    id: 'build',
    approved_by: 'owner',
    approved_at: '2025-01-01T00:00:00Z',
    revoked_at: null,
    etag: 'build-etag',
    digest: 'a'.repeat(64),
    bundle_digest: 'b'.repeat(64),
    egress_mode: 'allowlist',
    allowed_origins: ['https://existing.test'],
    manifest: {
      name: 'package',
      version: '1',
      source: 'npm:package',
      providers: ['sample'],
      permissions: { origins: [], files: [], executables: [] },
      pi: false,
      package_digest: 'c'.repeat(64),
      runtime_digest: 'd'.repeat(64)
    },
    ...overrides
  };
}
