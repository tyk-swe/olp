import { assert, expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import { json, route, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import {
  clickButton,
  findButton,
  findControl,
  mountState,
  mountWithState,
  reportedError,
  setFieldValue,
  submitForm
} from '#test/mount.js';
import type { BillingImport } from './billing';
import BillingImportSection from './BillingImportSection.svelte';
import { networkCredentialPath } from './configurationDraft.svelte';
import type {
  ProviderKindCapability,
  Provider
} from '#lib/domain/providers/api.js';
import { ProviderEditor } from './providerEditor.svelte';
import ProviderDetail from './ProviderDetail.svelte';
import { toasts } from '#lib/components/toasts.svelte.js';
import { providerKeys } from '#lib/domain/providers/providerKeys.js';
import ModelsPage from './provider-models/ModelsPage.svelte';

const provider: Provider = {
  id: 'provider',
  etag: 'original',
  name: 'Service',
  configuration: {
    kind: 'openai_compatible',
    auth_mode: 'api_key',
    endpoint: 'https://provider.example.test'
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
  updated_at: '2026-01-01T00:00:00Z'
};

const spec: ProviderKindCapability = {
  kind: 'openai_compatible',
  label: 'Compatible',
  description: '',
  default_auth_mode: 'api_key',
  auth_modes: [{ mode: 'api_key', label: 'API key', credential: 'required' }],
  fields: [{ field: 'endpoint', label: 'Endpoint', required: true }],
  presets: []
};

it('toggles route eligibility without replacing declarations from a stale inventory', async () => {
  const write = vi.fn(async (request: Request) => {
    route(request, 'PATCH', '/api/v1/providers/provider/models/model');
    expect(request.headers.get('If-Match')).toBe('"current-provider"');
    expect(await request.json()).toEqual({ enabled: true });
    return json({ ...provider, etag: 'saved-provider' });
  });
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'PATCH') return write(request);
      if (path === '/api/v1/providers/provider')
        return json({ ...provider, etag: 'current-provider' });
      return json({
        items: [
          {
            provider_id: provider.id,
            provider_name: provider.name,
            provider_kind: provider.configuration.kind,
            metadata: {
              canonical_model: null,
              context_length: null,
              data_collection: null,
              deployment: null,
              input_modalities: [],
              max_output_tokens: null,
              observed_at: null,
              output_modalities: [],
              quantization: null,
              region: null,
              source: null,
              supported_parameters: null,
              zero_data_retention: null
            },
            model: {
              id: 'model',
              display_name: 'Fixture model',
              upstream_model: 'fixture',
              enabled: write.mock.calls.length > 0,
              capabilities: [
                {
                  operation: 'generation',
                  surface: 'openai',
                  mode: 'unary',
                  source: 'certified'
                }
              ]
            }
          }
        ]
      });
    },
    ['read', 'configure']
  );
  const { target } = mountWithState(
    ModelsPage,
    { BulkRoutes: () => ({}) },
    { attach: true }
  );
  const checkbox = () =>
    target.querySelector<HTMLInputElement>('tbody input[type="checkbox"]');
  await eventually(() => expect(checkbox()?.disabled).toBe(false));
  expect(checkbox()?.checked).toBe(false);
  checkbox()?.click();
  await eventually(() => expect(write).toHaveBeenCalledOnce());
  await eventually(() =>
    expect(checkbox()?.closest('label')?.textContent).toContain('Enabled')
  );
});

async function providerEditorState() {
  const { value: state } = mountState(
    () => new ProviderEditor(() => provider.id),
    {
      configureClient: (client) =>
        client.setQueryDefaults(providerKeys.modelsOf(provider.id), {
          retry: false
        })
    }
  );
  await eventually(() => expect(state.view.draft?.name).toBe(provider.name));
  return state;
}

it('retains a confirmed activation receipt and retries only reads after a refresh failure', async () => {
  const activate = vi.fn();
  let refuseRead = false;
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/provider-kinds') return json({ items: [spec] });
      if (path.endsWith('/activate')) {
        activate(request.headers.get('Idempotency-Key'));
        refuseRead = true;
        return json({ runtime_generation: { sequence: 3 } });
      }
      if (refuseRead) return json({ message: 'Read unavailable' }, 503);
      return json({ provider, items: [], next_cursor: null });
    },
    ['read', 'configure']
  );
  const state = await providerEditorState();
  await state.activate();
  expect(state.view.refreshPending).toBe(true);
  expect(toasts.items.map((toast) => toast.message)).toEqual([
    'Activated in runtime generation 3.'
  ]);
  expect(state.view.refreshError).not.toBe('');
  await state.activate();
  expect(activate).toHaveBeenCalledTimes(1);
  refuseRead = false;
  await state.retryRefresh();
  expect(state.view.refreshPending).toBe(false);
  expect(state.view.refreshError).toBe('');
  expect(activate).toHaveBeenCalledTimes(1);
  expect(toasts.items).toHaveLength(1);
});

it('keeps an uncertain activation request identity when retrying', async () => {
  const activate = vi.fn();
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/provider-kinds') return json({ items: [spec] });
      if (path.endsWith('/activate')) {
        activate(
          request.headers.get('Idempotency-Key'),
          request.headers.get('If-Match')
        );
        if (activate.mock.calls.length === 1)
          return json({ message: 'Uncertain response' }, 503);
        return json({ runtime_generation: { sequence: 4 } });
      }
      return json({ provider, items: [], next_cursor: null });
    },
    ['read', 'configure']
  );
  const state = await providerEditorState();
  await state.activate();
  await state.activate();
  expect(activate).toHaveBeenCalledTimes(2);
  expect(activate.mock.calls[0][0]).toBeTruthy();
  expect(activate.mock.calls[1]).toEqual(activate.mock.calls[0]);
});

it('preserves a dirty draft while acknowledging its own network credential write', async () => {
  let etag = provider.etag;
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/provider-kinds') return json({ items: [spec] });
      if (path.endsWith('/network-credentials') && request.method === 'POST') {
        etag = 'credential-saved';
        return json({ credential_id: 'network-credential', etag });
      }
      return json({
        provider: { ...provider, etag },
        items: [],
        next_cursor: null
      });
    },
    ['read', 'configure']
  );
  const state = await providerEditorState();
  state.view.draft!.name = 'Unsaved name';
  state.touch();
  await state.stageNetworkCredential('{"password":"secret"}');
  expect(state.view.draft?.name).toBe('Unsaved name');
  expect(state.view.draft?.document.text(networkCredentialPath)).toBe(
    'network-credential'
  );
  expect(state.view.dirty).toBe(true);
  expect(state.view.concurrentNotice).toBeNull();
});

it('uses the reloaded version and a fresh request identity after explicitly discarding an uncertain activation', async () => {
  let etag = provider.etag;
  const activate = vi.fn();
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/provider-kinds') return json({ items: [spec] });
      if (path.endsWith('/activate')) {
        activate(
          request.headers.get('Idempotency-Key'),
          request.headers.get('If-Match')
        );
        if (activate.mock.calls.length === 1)
          return json({ message: 'Uncertain response' }, 503);
        return json({ runtime_generation: { sequence: 5 } });
      }
      return json({
        provider: { ...provider, etag },
        items: [],
        next_cursor: null
      });
    },
    ['read', 'configure']
  );
  const state = await providerEditorState();
  await state.activate();
  etag = 'reloaded-version';
  await state.reload();
  await state.activate();
  expect(activate).toHaveBeenCalledTimes(2);
  expect(activate.mock.calls[1][0]).not.toBe(activate.mock.calls[0][0]);
  expect(activate.mock.calls[1][1]).toBe(`"${etag}"`);
});

it('clears a billing import delete conflict after loading the new version', async () => {
  const initial: BillingImport = {
    provider_id: provider.id,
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
    }
  };
  const read = vi
    .fn(() => json({ ...initial, enabled: false, etag: 'refreshed' }))
    .mockReturnValueOnce(json(initial));
  serve(
    (request) => {
      if (request.method === 'GET') return read();
      route(
        request,
        'DELETE',
        `/api/v1/providers/${provider.id}/billing-import`
      );
      return json(
        {
          type: 'https://openllmproxy.dev/problems/etag_mismatch',
          title: 'The import changed',
          status: 412
        },
        412
      );
    },
    ['read', 'configure']
  );

  const { target } = mountWithState(
    BillingImportSection,
    {
      provider: {
        ...provider,
        configuration: { ...provider.configuration, kind: 'openai' }
      },
      canManage: true
    },
    { attach: true }
  );

  await eventually(() =>
    expect(findButton(target, 'Run now')).toHaveProperty('disabled', false)
  );
  findButton(target, 'Remove')?.click();
  await eventually(() => expect(findButton(document, 'Delete')).toBeDefined());
  findButton(document, 'Delete')?.click();
  await eventually(() => expect(findButton(target, 'Reload')).toBeDefined());
  findButton(target, 'Reload')?.click();
  await eventually(() => {
    expect(target.querySelector('dd')?.textContent).toBe('No');
    expect(target.querySelector('[role="alert"]')).toBeNull();
    expect(findButton(target, 'Run now')).toHaveProperty('disabled', true);
  });
  const enabled = target.querySelector<HTMLInputElement>(
    'input[type="checkbox"]'
  );
  enabled?.click();
  flushSync();
  expect(findButton(target, 'Run now')).toHaveProperty('disabled', true);
});

it('reports a refused billing import at the field that holds the problem', async () => {
  const writes = vi.fn();
  const warnings = vi.spyOn(console, 'warn');
  serve(
    (request) => {
      if (request.method === 'GET')
        return json({ title: 'Not found', status: 404 }, 404);
      writes();
      return json(
        {
          title: 'Validation failed',
          status: 422,
          errors: {
            'scope.project_ids': [
              { code: 'invalid', message: 'This project is not billable.' }
            ]
          }
        },
        422
      );
    },
    ['read', 'configure']
  );
  const { target } = mountWithState(
    BillingImportSection,
    {
      provider: {
        ...provider,
        configuration: { ...provider.configuration, kind: 'openai' }
      },
      canManage: true
    },
    { attach: true }
  );
  const key = await eventually(() => {
    const found = target.querySelector<HTMLInputElement>(
      'input[type="password"]'
    );
    expect(found).not.toBeNull();
    return found!;
  });
  const scope = target.querySelector('textarea')!;

  setFieldValue(scope, 'not-a-project');
  submitForm(target);
  await eventually(() => expect(document.activeElement).toBe(key));
  expect(reportedError(key)).toBe(
    'An admin key is required to create the import.'
  );
  expect(reportedError(scope)).toBe('not-a-project is not a valid project ID.');
  expect(writes).not.toHaveBeenCalled();

  setFieldValue(key, 'sk-admin-fixture');
  setFieldValue(scope, 'proj_fixture');
  submitForm(target);
  await eventually(() => expect(document.activeElement).toBe(scope));
  expect(reportedError(scope)).toBe('This project is not billable.');
  expect(reportedError(key)).toBeUndefined();
  expect(target.querySelector('[role="alert"]')).toBeNull();
  expect(warnings).not.toHaveBeenCalled();
});

it('leaves nothing of a removed billing import in the form', async () => {
  const stored: BillingImport = {
    provider_id: provider.id,
    source: 'aws_cur',
    enabled: false,
    scope: {
      payer_account_id: '111111111111',
      bucket: 'cost-reports',
      report_prefix: 'reports/monthly',
      region: 'us-east-1',
      linked_account_ids: ['222222222222']
    },
    credential_configured: true,
    etag: 'stored',
    status: {
      next_import_at: null,
      last_import_at: null,
      last_success_at: null,
      last_error_code: null,
      imported_from: null,
      imported_through: null,
      source_revision: null
    }
  };
  let removed = false;
  serve(
    (request) => {
      if (request.method === 'GET')
        return removed
          ? json({ title: 'Not found', status: 404 }, 404)
          : json(stored);
      route(
        request,
        'DELETE',
        `/api/v1/providers/${provider.id}/billing-import`
      );
      removed = true;
      return new Response(null, { status: 204 });
    },
    ['read', 'configure']
  );
  const { target } = mountWithState(
    BillingImportSection,
    {
      provider: {
        ...provider,
        configuration: { ...provider.configuration, kind: 'bedrock' }
      },
      canManage: true
    },
    { attach: true }
  );
  await eventually(() =>
    expect(findButton(target, 'Remove')).toHaveProperty('disabled', false)
  );
  findControl(target, 'Replace billing credential').click();
  flushSync();
  setFieldValue(target.querySelector('#aws-auth')!, 'workload');

  clickButton(target, 'Remove');
  await eventually(() => assert.isDefined(findButton(document, 'Delete')));
  clickButton(document, 'Delete');
  await eventually(() => expect(findButton(target, 'Remove')).toBeUndefined());

  const typed = [
    ...target.querySelectorAll<HTMLInputElement | HTMLTextAreaElement>(
      'input:not([type="checkbox"]), textarea'
    )
  ];
  expect(typed.length).toBeGreaterThan(0);
  expect(typed.map((field) => field.value)).toEqual(typed.map(() => ''));
  expect(target.querySelector<HTMLSelectElement>('#aws-auth')?.value).toBe(
    'static'
  );
  expect(findControl(target, 'Enabled').checked).toBe(true);
});

it('opens configuration editing only once provider capabilities load', async () => {
  let reachable = false;
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/provider-kinds')
        return reachable
          ? json({ items: [spec] })
          : json({ title: 'Unavailable', status: 500 }, 500);
      return json({ provider, items: [], next_cursor: null });
    },
    ['read', 'configure']
  );
  const { target } = mountWithState(
    ProviderDetail,
    { providerId: provider.id },
    {
      attach: true,
      configureClient: (client) =>
        client.setDefaultOptions({ queries: { retry: false } })
    }
  );
  const endpoint = () =>
    [...target.querySelectorAll('input')].find(
      (input) => input.value === provider.configuration.endpoint
    );
  await eventually(() => assert.isDefined(findButton(target, 'Save draft')));
  expect(target.textContent).toContain(
    'Provider capabilities could not be loaded.'
  );
  expect(endpoint()).toBeUndefined();
  expect(findButton(target, 'Save draft')?.disabled).toBe(true);

  reachable = true;
  clickButton(target, 'Retry');
  await eventually(() => assert.isDefined(endpoint()));
  await eventually(() =>
    expect(findButton(target, 'Save draft')?.disabled).toBe(false)
  );
});
