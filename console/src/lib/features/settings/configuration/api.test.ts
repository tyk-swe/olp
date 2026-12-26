import { describe, expect, it } from 'vitest';
import { json, route, serve } from '#lib/session/test/transport.js';
import {
  applyConfiguration,
  exportConfiguration,
  importLiteLLMConfiguration,
  importPortkeyConfiguration,
  isCodeBindings,
  missingSecretBindings,
  pinningProviders,
  planConfiguration,
  type CodeBindings,
  type ConfigurationDocument,
  type ConfigurationPlan,
  type ExternalCredentialReference,
  type LiteLLMImportResponse,
  type PortkeyImportResponse
} from './api';
import type { ProblemDetails } from '#lib/management/http.js';

type PortableProvider = ConfigurationDocument['providers'][number];

function provider(name: string, configuration: PortableProvider['configuration']): PortableProvider {
  return {
    name,
    project: 'Coding',
    configuration,
    models: [],
    slots: [
      {
        name: 'default',
        credential_ref: `${name}/default`,
        enabled: true,
        is_default: true,
        position: 0,
        priority: 0,
        weight: 1,
        limits: { max_concurrency: null, requests_per_minute: null, tokens_per_minute: null },
        restrictions: { allowed_api_keys: [], allowed_models: [], allowed_routes: [] }
      }
    ]
  };
}

const configuration: PortableProvider['configuration'] = {
  kind: 'openai_compatible',
  auth_mode: 'api_key',
  profile_id: 'compatible-chat',
  profile_revision: '1',
  endpoint: 'https://fixture.example'
};
const account = '10000000-0000-4000-8000-000000000001';
const document: ConfigurationDocument = {
  api_version: 'openllmproxy.dev/config/v2',
  projects: [{ name: 'Coding' }],
  providers: [provider('Metered', configuration), provider('Archived', configuration)],
  routes: [],
  pricing: null,
  code: {
    accounts: [
      {
        id: account,
        project: 'Coding',
        provider: 'Subscription',
        credential_ref: 'coding/account',
        name: 'Coding account',
        enabled: true,
        models: ['fixture-native']
      }
    ],
    pools: [
      {
        id: '10000000-0000-4000-8000-000000000002',
        project: 'Coding',
        name: 'Personal pool',
        kind: 'personal',
        owner_ref: 'coding/owner',
        accounts: { [account]: 3 },
        api_key_refs: ['coding/key']
      }
    ]
  }
};
const secretBindings = { 'Metered/default': 'fixture-secret' };
const externalBindings: Record<string, ExternalCredentialReference> = {
  'Archived/default': { store: 'vault', secret_id: 'fixture/credential', version: '3', field: 'api_key' }
};
const codeBindings: CodeBindings = {
  credentials: { 'coding/account': '10000000-0000-4000-8000-000000000003' },
  users: { 'coding/owner': '10000000-0000-4000-8000-000000000004' },
  api_keys: { 'coding/key': '10000000-0000-4000-8000-000000000005' }
};
const plan: ConfigurationPlan = {
  digest: 'a'.repeat(64),
  actions: [
    { kind: 'code_pool', key: 'Personal pool', action: 'create', detail: '' },
    { kind: 'credential', key: 'Subscription/default', action: 'enroll', detail: 'grant_enrollment_required' },
    { kind: 'credential', key: 'Metered/default', action: 'bind', detail: '' }
  ],
  blockers: [
    { kind: 'credential', key: 'Metered/default', action: 'blocker', detail: 'secret_binding_required' },
    { kind: 'plugin', key: 'fixture-plugin', action: 'blocker', detail: 'plugin_not_installed' },
    { kind: 'network_credential', key: 'Subscription/network', action: 'blocker', detail: 'secret_binding_required' }
  ],
  conflicts: [{ kind: 'route', key: 'occupied-route', action: 'conflict', detail: 'project_mismatch' }]
};
const requestId = '10000000-0000-4000-8000-000000000006';
const litellmResponse: LiteLLMImportResponse = {
  document,
  required_credentials: [
    {
      credential_ref: 'Metered/default',
      provider: 'Metered',
      source_env: 'OPENAI_API_KEY',
      inline_secret_stripped: false
    }
  ],
  warnings: [
    {
      path: 'general_settings.master_key',
      code: 'unsupported_key',
      message: 'general_settings.master_key is not imported; configure API keys in OpenLLMProxy.'
    }
  ]
};
const portkeyResponse: PortkeyImportResponse = {
  document,
  required_credentials: [{ credential_ref: 'Metered/default', provider: 'Metered', inline_secret_stripped: true }],
  warnings: [{ path: 'cache', code: 'unsupported_key', message: 'cache is not imported by OpenLLMProxy.' }]
};
const operations = [
  { name: 'export', execute: (signal?: AbortSignal) => exportConfiguration(signal) },
  { name: 'import litellm', execute: (signal?: AbortSignal) => importLiteLLMConfiguration('model_list: []', signal) },
  { name: 'import portkey', execute: (signal?: AbortSignal) => importPortkeyConfiguration('{}', signal) },
  {
    name: 'plan',
    execute: (signal?: AbortSignal) =>
      planConfiguration(document, secretBindings, signal, externalBindings, codeBindings)
  },
  {
    name: 'apply',
    execute: (signal?: AbortSignal) =>
      applyConfiguration(document, secretBindings, requestId, signal, externalBindings, codeBindings)
  }
] as const;

describe('configuration API', () => {
  it('translates LiteLLM config.yaml via the import endpoint', async () => {
    serve(async (request) => {
      route(request, 'POST', '/api/v1/configuration/import/litellm');
      expect(await request.json()).toEqual({ yaml: 'model_list:\n  - model_name: gpt-4o\n' });
      return json(litellmResponse);
    });
    expect(await importLiteLLMConfiguration('model_list:\n  - model_name: gpt-4o\n')).toEqual(litellmResponse);
  });
  it('translates Portkey config.json via the import endpoint', async () => {
    serve(async (request) => {
      route(request, 'POST', '/api/v1/configuration/import/portkey');
      expect(await request.json()).toEqual({ json: '{"provider":"openai"}' });
      return json(portkeyResponse);
    });
    expect(await importPortkeyConfiguration('{"provider":"openai"}')).toEqual(portkeyResponse);
  });
  it('applies the reviewed bindings with the caller idempotency key', async () => {
    serve(async (request) => {
      route(request, 'POST', '/api/v1/configuration/apply');
      expect(request.headers.get('Idempotency-Key')).toBe(requestId);
      expect(await request.json()).toEqual({
        document,
        secret_bindings: secretBindings,
        external_credential_bindings: externalBindings,
        code_bindings: codeBindings
      });
      return json(plan);
    });
    expect(
      await applyConfiguration(document, secretBindings, requestId, undefined, externalBindings, codeBindings)
    ).toEqual(plan);
  });

  it.each(operations)('preserves API refusal details for $name', async ({ execute }) => {
    const problem: ProblemDetails = {
      type: 'urn:olp:problem:configuration',
      title: 'Promotion refused',
      status: 422,
      detail: 'A destination binding is unavailable',
      instance: '/api/v1/configuration',
      errors: {
        'code_bindings.credentials': [{ code: 'unavailable', message: 'Enroll a current destination credential' }]
      }
    };
    serve(() => json(problem, problem.status));
    await expect(execute()).rejects.toMatchObject({ name: 'ApiProblem', problem });
  });

  it.each(operations)('rejects a missing JSON response for $name', async ({ execute }) => {
    serve(() => new Response(null, { status: 204 }));
    await expect(execute()).rejects.toMatchObject({
      problem: { status: 502, type: 'urn:olp:problem:invalid-api-response' }
    });
  });

  it.each(operations)('forwards cancellation to the $name transport', async ({ execute }) => {
    const controller = new AbortController();
    serve((request) => {
      if (request.signal.aborted) return Promise.reject(request.signal.reason);
      return new Promise<Response>((_resolve, reject) => {
        request.signal.addEventListener('abort', () => reject(request.signal.reason), { once: true });
      });
    });
    const pending = execute(controller.signal);
    controller.abort();
    await expect(pending).rejects.toMatchObject({ name: 'AbortError' });
  });
});

describe('configuration destination bindings', () => {
  it.each([
    {},
    codeBindings,
    { credentials: {} },
    { credentials: null },
    { users: {} },
    { users: null, api_keys: null },
    { api_keys: {} }
  ])('accepts declared string-valued binding maps %j', (value) => expect(isCodeBindings(value)).toBe(true));

  it.each([
    null,
    undefined,
    false,
    0,
    '',
    'bindings',
    [],
    { credentials: [] },
    { credentials: 'credential' },
    { users: { owner: 42 } },
    { api_keys: { key: false } },
    { credentials: { first: 'valid', second: null } },
    { credentials: {}, unknown: {} }
  ])('refuses malformed or undeclared bindings %j', (value) => {
    expect(isCodeBindings(value)).toBe(false);
  });
});

describe('configuration plan requirements', () => {
  it('selects missing secret references without other blockers', () => {
    expect(missingSecretBindings(plan)).toEqual(['Metered/default', 'Subscription/network']);
  });

  it('finds every plugin provider pinning the selected digest', () => {
    const digest = `sha256:${'a'.repeat(64)}`;
    const plugin: PortableProvider['configuration'] = {
      kind: 'plugin',
      auth_mode: 'grant',
      profile_id: 'fixture-coding',
      profile_revision: digest
    };
    const artifact: ConfigurationDocument = {
      ...document,
      providers: [
        provider('First pinned', plugin),
        provider('Other build', { ...plugin, profile_revision: `sha256:${'b'.repeat(64)}` }),
        provider('Non-plugin', { ...configuration, profile_revision: digest }),
        provider('Second pinned', plugin)
      ]
    };
    expect(pinningProviders(artifact, digest)).toEqual(['First pinned', 'Second pinned']);
    expect(pinningProviders(artifact, `sha256:${'c'.repeat(64)}`)).toEqual([]);
  });
});

it.each(['{', '{"document":{},"document":{}}'])(
  'reports an invalid export response for malformed native JSON',
  async (body) => {
    serve(() => new Response(body, { headers: { 'Content-Type': 'application/json' } }));
    await expect(exportConfiguration()).rejects.toMatchObject({
      problem: { type: 'urn:olp:problem:invalid-api-response', status: 502 }
    });
  }
);
