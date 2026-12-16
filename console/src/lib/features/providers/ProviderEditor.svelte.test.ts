import { assert, expect, it, onTestFinished, vi } from 'vitest';
import { flushSync } from 'svelte';
import { SvelteURL } from 'svelte/reactivity';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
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
import BillingImportSection from '#lib/features/providers/billing/BillingImportSection.svelte';
import { networkCredentialPath } from '#lib/features/providers/configuration/configurationDraft.svelte.js';
import { ProviderEditor } from './providerEditor.svelte';
import ProviderDetail from './ProviderDetail.svelte';
import { toasts } from '#lib/components/toasts.svelte.js';

import ModelsPage from './provider-models/ModelsPage.svelte';
import { billingImport, provider as providerFixture, providerKind, providerModel } from './test/fixtures';

const providerUrl = new SvelteURL('http://localhost/providers/provider');
vi.mock('$app/state', () => ({
  page: {
    get url() {
      return providerUrl;
    }
  }
}));

const provider = providerFixture({ etag: 'original' });
const spec = providerKind({ label: 'Compatible' });

it.each([false, true])('toggles eligibility with pending activation set to %s', async (pending) => {
  const activate = vi.fn((request: Request) => {
    expect(request.headers.get('If-Match')).toBe('"saved-provider"');
    return json({ runtime_generation: { sequence: 1 } });
  });
  const write = vi.fn(async (request: Request) => {
    expect(request.headers.get('If-Match')).toBe('"current-provider"');
    expect(await request.json()).toEqual({ enabled: true });
    return json({ ...provider, etag: 'saved-provider' });
  });
  serve(
    routes({
      'PATCH /api/v1/providers/provider/models/model': write,
      'GET /api/v1/providers/provider': {
        ...provider,
        state: 'active',
        pending_activation: pending,
        etag: 'current-provider'
      },
      'POST /api/v1/providers/provider/activate': activate,
      'GET /api/v1/provider-models': () => ({
        items: [
          {
            available: !pending,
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
              capabilities: [{ operation: 'generation', surface: 'openai', mode: 'unary', source: 'certified' }]
            }
          }
        ]
      })
    }),
    ['read', 'configure']
  );
  const { target } = mountWithState(ModelsPage, {}, { attach: true });
  const checkbox = () => target.querySelector<HTMLInputElement>('tbody input[type="checkbox"]');
  await eventually(() => expect(checkbox()?.disabled).toBe(false));
  const link = () => target.querySelector('a[href="/routes/new?model=model"]');
  expect(link()).toBeNull();
  expect(checkbox()?.checked).toBe(false);
  checkbox()?.click();
  await eventually(() => expect(checkbox()?.closest('label')?.textContent).toContain('Enabled'));
  await eventually(() => expect(checkbox()?.disabled).toBe(false));
  expect(activate).toHaveBeenCalledTimes(pending ? 0 : 1);
  expect(Boolean(link())).toBe(!pending);
  if (pending) expect(toasts.items.at(-1)?.message).toContain('Save & apply in Settings');
});

async function providerEditorState() {
  const { value: state } = mountState(() => new ProviderEditor(() => provider.id));
  await eventually(() => expect(state.view.draft?.name).toBe(provider.name));
  return state;
}

function serveProviderEditor(
  endpoints: Parameters<typeof routes>[0] = {},
  current: () => typeof provider = () => provider
) {
  serve(
    routes({
      'GET /api/v1/provider-kinds': { items: [spec] },
      'GET /api/v1/provider-vendors': [],
      [`GET /api/v1/providers/${provider.id}/models`]: () => ({ provider: current(), items: [], next_cursor: null }),
      ...endpoints
    }),
    ['read', 'configure']
  );
}

it('loads provider details only as their panels open and keeps the network draft on collapse', async () => {
  const openapi = vi.fn(() => ({ components: { schemas: {} } }));
  const versions = vi.fn(() => ({ items: [] }));
  const network = vi.fn(() => ({ items: [] }));
  const slots = vi.fn(() => ({ items: [], etag: 'pool', health: {} }));
  serveProviderEditor({
    'GET /api/v1/openapi.json': openapi,
    'GET /api/v1/providers/provider/credentials': versions,
    'GET /api/v1/providers/provider/network-credentials': network,
    'GET /api/v1/providers/provider/credential-slots': slots
  });
  const { target } = mountWithState(ProviderDetail, { providerId: provider.id });
  const panel = (label: string) => {
    const summary = [...target.querySelectorAll('summary')].find((item) => item.textContent === label);
    assert(summary, label);
    return summary;
  };
  const advanced = await eventually(() => panel('Advanced settings'));
  expect(openapi).not.toHaveBeenCalled();
  expect(versions).not.toHaveBeenCalled();
  expect(network).not.toHaveBeenCalled();
  expect(slots).not.toHaveBeenCalled();

  advanced.click();
  await eventually(() => expect(openapi).toHaveBeenCalledOnce());
  expect(network).not.toHaveBeenCalled();

  const connection = await eventually(() => panel('Network connection'));
  connection.click();
  await eventually(() => expect(network).toHaveBeenCalledOnce());
  panel('Add or revoke network credentials').click();
  const secret = findControl(target, 'Network credential JSON (write only)', HTMLTextAreaElement);
  setFieldValue(secret, 'draft');
  connection.click();
  panel('Credential versions').click();
  await eventually(() => expect(versions).toHaveBeenCalledOnce());
  expect(slots).not.toHaveBeenCalled();
  panel('Billing, commitments & credential pool').click();
  await eventually(() => expect(slots).toHaveBeenCalledOnce());
  connection.click();
  await eventually(() =>
    expect(findControl(target, 'Network credential JSON (write only)', HTMLTextAreaElement).value).toBe('draft')
  );
  expect(network).toHaveBeenCalledOnce();
});

it('enables models across inventory pages and applies the updated provider', async () => {
  const active = { ...provider, state: 'active', pending_activation: false };
  const activate = vi.fn((request: Request) => {
    expect(request.headers.get('If-Match')).toBe('"updated"');
    return json({ runtime_generation: { sequence: 1 } });
  });
  serveProviderEditor({
    'GET /api/v1/providers/provider/models': (request) =>
      new URL(request.url).searchParams.has('cursor')
        ? { provider: active, items: [providerModel({ id: 'second', upstream_model: 'second' })] }
        : { provider: active, items: [providerModel()], next_cursor: 'more' },
    'PATCH /api/v1/providers/provider/models/second': async (request) => {
      expect(await request.json()).toEqual({ enabled: true });
      return { ...active, etag: 'updated' };
    },
    'POST /api/v1/providers/provider/activate': activate
  });
  providerUrl.search = '?view=models';
  onTestFinished(() => {
    providerUrl.search = '';
  });
  const { target } = mountWithState(ProviderDetail, { providerId: provider.id }, { attach: true });
  await eventually(() => expect(target.textContent).toContain('second'));
  setFieldValue(target.querySelector<HTMLInputElement>('input[type=search]')!, 'second');
  clickButton(target, 'Enable');
  await eventually(() => expect(activate).toHaveBeenCalledOnce());
});

it('saves disabled provider edits before explicit reactivation', async () => {
  const disabled = providerFixture({ state: 'disabled', enabled_model_count: 1, connector_ready: true });
  const updated = { ...disabled, name: 'Edited', etag: 'saved' };
  const save = vi.fn(() => json(updated));
  const activate = vi.fn<(request: Request) => Response>(() => json({ runtime_generation: { sequence: 2 } }));
  serveProviderEditor(
    { 'PATCH /api/v1/providers/provider': save, 'POST /api/v1/providers/provider/activate': activate },
    () => (save.mock.calls.length ? updated : disabled)
  );
  const { target } = mountWithState(ProviderDetail, { providerId: disabled.id }, { attach: true });
  const ready = () => eventually(() => expect(findButton(target, 'Reactivate')?.disabled).toBe(false));
  await ready();
  setFieldValue(findControl(target, 'Provider name'), 'Edited');
  expect(findButton(target, 'Reactivate')?.disabled).toBe(true);
  clickButton(target, 'Save');
  await ready();
  expect(activate).not.toHaveBeenCalled();
  clickButton(target, 'Reactivate');
  await eventually(() => expect(activate).toHaveBeenCalledOnce());
  expect(activate.mock.calls[0][0].headers.get('If-Match')).toBe('"saved"');
});

it.each(['settings', 'credential'])('applies the version returned by an active provider %s change', async (change) => {
  const active = providerFixture({
    state: 'active',
    enabled_model_count: 1,
    pending_activation: false,
    connector_ready: true
  });
  const activate = vi.fn((request: Request) =>
    json({ runtime_generation: { sequence: 2 }, etag: request.headers.get('If-Match') })
  );
  serveProviderEditor(
    {
      'PATCH /api/v1/providers/provider': async (request) => ({
        ...active,
        ...(await request.json()),
        etag: 'settings'
      }),
      'POST /api/v1/providers/provider/credentials': { provider_id: active.id, etag: 'credential' },
      'POST /api/v1/providers/provider/activate': activate
    },
    () => active
  );
  const { target } = mountWithState(ProviderDetail, { providerId: active.id }, { attach: true });
  await eventually(() => expect(findButton(target, 'Save & apply')?.disabled).toBe(false));
  if (change === 'settings') {
    setFieldValue(findControl(target, 'Provider name'), 'Edited');
    clickButton(target, 'Save & apply');
  } else {
    setFieldValue(findControl(target, 'Update API key'), 'new-key');
    clickButton(target, 'Update & apply');
  }
  await eventually(() => expect(activate).toHaveBeenCalledOnce());
  expect(activate.mock.calls[0][0].headers.get('If-Match')).toBe(`"${change}"`);
});

it('retains a confirmed activation receipt and retries only reads after a refresh failure', async () => {
  const activate = vi.fn();
  let refuseRead = false;
  serveProviderEditor({
    [`POST /api/v1/providers/${provider.id}/activate`]: (request) => {
      activate(request.headers.get('Idempotency-Key'));
      refuseRead = true;
      return { runtime_generation: { sequence: 3 } };
    },
    [`GET /api/v1/providers/${provider.id}/models`]: () =>
      refuseRead ? problem(503, 'Read unavailable') : { provider, items: [], next_cursor: null }
  });
  const state = await providerEditorState();
  await state.activate();
  expect(state.view.refreshPending).toBe(true);
  expect(toasts.items.map((toast) => toast.message)).toEqual(['Activated in runtime generation 3.']);
  expect(state.view.refreshError).not.toBe('');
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
  serveProviderEditor({
    [`POST /api/v1/providers/${provider.id}/activate`]: (request) => {
      activate(request.headers.get('Idempotency-Key'), request.headers.get('If-Match'));
      if (activate.mock.calls.length === 1) return problem(503, 'Uncertain response');
      return { runtime_generation: { sequence: 4 } };
    }
  });
  const state = await providerEditorState();
  await state.activate();
  await state.activate();
  expect(activate).toHaveBeenCalledTimes(2);
  expect(activate.mock.calls[0][0]).toBeTruthy();
  expect(activate.mock.calls[1]).toEqual(activate.mock.calls[0]);
});

it('preserves a dirty draft while acknowledging its own network credential write', async () => {
  let etag = provider.etag;
  serveProviderEditor(
    {
      [`POST /api/v1/providers/${provider.id}/network-credentials`]: () => {
        etag = 'credential-saved';
        return { credential_id: 'network-credential', etag };
      }
    },
    () => ({ ...provider, etag })
  );
  const state = await providerEditorState();
  state.view.draft!.name = 'Unsaved name';
  state.touch();
  await state.stageNetworkCredential('{"password":"secret"}');
  expect(state.view.draft?.name).toBe('Unsaved name');
  expect(state.view.draft?.document.text(networkCredentialPath)).toBe('network-credential');
  expect(state.view.dirty).toBe(true);
  expect(state.view.concurrentNotice).toBeNull();
});

it('uses the reloaded version and a fresh request identity after explicitly discarding an uncertain activation', async () => {
  let etag = provider.etag;
  const activate = vi.fn();
  serveProviderEditor(
    {
      [`POST /api/v1/providers/${provider.id}/activate`]: (request) => {
        activate(request.headers.get('Idempotency-Key'), request.headers.get('If-Match'));
        if (activate.mock.calls.length === 1) return problem(503, 'Uncertain response');
        return { runtime_generation: { sequence: 5 } };
      }
    },
    () => ({ ...provider, etag })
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

it.each(['changed scope', 'staged credential'])(
  'keeps a billing draft on its original version across Run now with a %s',
  async (scenario) => {
    const path = `/api/v1/providers/${provider.id}/billing-import`;
    let stored = billingImport({ scope: { project_ids: ['proj_initial'] } });
    const write = vi.fn();
    serve(
      routes({
        [`GET ${path}`]: () => stored,
        [`POST ${path}/run`]: () => {
          stored = { ...stored, etag: crypto.randomUUID() };
          return stored;
        },
        [`PUT ${path}`]: (request) => {
          const match = request.headers.get('If-Match');
          write(match);
          if (match !== `"${stored.etag}"`)
            return problem(412, 'The import changed', 'https://openllmproxy.dev/problems/etag_mismatch');
          stored = { ...stored, etag: crypto.randomUUID() };
          return stored;
        }
      }),
      ['read', 'configure']
    );
    const { target } = mountWithState(
      BillingImportSection,
      { provider: { ...provider, configuration: { ...provider.configuration, kind: 'openai' } }, canManage: true },
      { attach: true }
    );
    const scope = () => findControl(target, 'OpenAI project IDs', HTMLTextAreaElement);
    const ready = () => eventually(() => expect(findButton(target, 'Save import')?.disabled).toBe(false));
    await eventually(() => expect(scope().value).toBe('proj_initial'));
    setFieldValue(scope(), 'proj_local');
    const remoteProject = scenario === 'changed scope' ? 'proj_remote' : 'proj_initial';
    if (scenario === 'staged credential') setFieldValue(findControl(target, 'Admin key'), 'replacement-fixture');
    stored = billingImport({ scope: { project_ids: [remoteProject] }, etag: 'remote' });
    clickButton(target, 'Run now');
    await ready();
    expect(scope().value).toBe('proj_local');
    clickButton(target, 'Save import');
    await eventually(() => expect(write).toHaveBeenCalledWith('"initial"'));
    await eventually(() => expect(findButton(target, 'Reload')).toBeDefined());
    clickButton(target, 'Reload');
    await eventually(() => expect(scope().value).toBe(remoteProject));
    expect(findControl(target, 'Admin key').value).toBe('');

    clickButton(target, 'Run now');
    await ready();
    const scheduled = stored.etag;
    clickButton(target, 'Save import');
    await ready();
    const saved = stored.etag;
    clickButton(target, 'Save import');
    await ready();
    expect(write.mock.calls).toEqual([['"initial"'], [`"${scheduled}"`], [`"${saved}"`]]);
  }
);

it('clears a billing import delete conflict after loading the new version', async () => {
  const initial = billingImport();
  const read = vi.fn(() => billingImport({ enabled: false, etag: 'refreshed' })).mockReturnValueOnce(initial);
  serve(
    routes({
      [`GET /api/v1/providers/${provider.id}/billing-import`]: () => read(),
      [`DELETE /api/v1/providers/${provider.id}/billing-import`]: problem(
        412,
        'The import changed',
        'https://openllmproxy.dev/problems/etag_mismatch'
      )
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    BillingImportSection,
    { provider: { ...provider, configuration: { ...provider.configuration, kind: 'openai' } }, canManage: true },
    { attach: true }
  );

  await eventually(() => expect(findButton(target, 'Run now')).toHaveProperty('disabled', false));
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
  const enabled = target.querySelector<HTMLInputElement>('input[type="checkbox"]');
  enabled?.click();
  flushSync();
  expect(findButton(target, 'Run now')).toHaveProperty('disabled', true);
});

it('reports a refused billing import at the field that holds the problem', async () => {
  const writes = vi.fn();
  serve(
    routes({
      [`GET /api/v1/providers/${provider.id}/billing-import`]: problem(404, 'Not found'),
      [`PUT /api/v1/providers/${provider.id}/billing-import`]: () => {
        writes();
        return json(
          {
            title: 'Validation failed',
            status: 422,
            errors: { 'scope.project_ids': [{ code: 'invalid', message: 'This project is not billable.' }] }
          },
          422
        );
      }
    }),
    ['read', 'configure']
  );
  const { target } = mountWithState(
    BillingImportSection,
    { provider: { ...provider, configuration: { ...provider.configuration, kind: 'openai' } }, canManage: true },
    { attach: true }
  );
  const key = await eventually(() => {
    const found = target.querySelector<HTMLInputElement>('input[type="password"]');
    expect(found).not.toBeNull();
    return found!;
  });
  const scope = target.querySelector('textarea')!;

  setFieldValue(scope, 'not-a-project');
  submitForm(target);
  await eventually(() => expect(document.activeElement).toBe(key));
  expect(reportedError(key)).toBe('An admin key is required to create the import.');
  expect(reportedError(scope)).toBeUndefined();
  expect(writes).not.toHaveBeenCalled();

  setFieldValue(key, 'sk-admin-fixture');
  setFieldValue(scope, 'proj_fixture');
  submitForm(target);
  await eventually(() => expect(document.activeElement).toBe(scope));
  expect(reportedError(scope)).toBe('This project is not billable.');
  expect(reportedError(key)).toBeUndefined();
  expect(target.querySelector('[role="alert"]')).toBeNull();
});

it('leaves nothing of a removed billing import in the form', async () => {
  const stored = billingImport({
    source: 'aws_cur',
    enabled: false,
    scope: {
      payer_account_id: '111111111111',
      bucket: 'cost-reports',
      report_prefix: 'reports/monthly',
      region: 'us-east-1',
      linked_account_ids: ['222222222222']
    },
    etag: 'stored'
  });
  let removed = false;
  serve(
    routes({
      [`GET /api/v1/providers/${provider.id}/billing-import`]: () => (removed ? problem(404, 'Not found') : stored),
      [`DELETE /api/v1/providers/${provider.id}/billing-import`]: () => {
        removed = true;
      }
    }),
    ['read', 'configure']
  );
  const { target } = mountWithState(
    BillingImportSection,
    { provider: { ...provider, configuration: { ...provider.configuration, kind: 'bedrock' } }, canManage: true },
    { attach: true }
  );
  await eventually(() => expect(findButton(target, 'Remove')).toHaveProperty('disabled', false));
  findControl(target, 'Replace billing credential').click();
  flushSync();
  setFieldValue(findControl(target, 'Authentication', HTMLSelectElement), 'workload');

  clickButton(target, 'Remove');
  await eventually(() => assert.isDefined(findButton(document, 'Delete')));
  clickButton(document, 'Delete');
  await eventually(() => expect(findButton(target, 'Remove')).toBeUndefined());

  const typed = [
    ...target.querySelectorAll<HTMLInputElement | HTMLTextAreaElement>('input:not([type="checkbox"]), textarea')
  ];
  expect(typed.length).toBeGreaterThan(0);
  expect(typed.map((field) => field.value)).toEqual(typed.map(() => ''));
  expect(findControl(target, 'Authentication', HTMLSelectElement).value).toBe('static');
  expect(findControl(target, 'Enabled').checked).toBe(true);
});

it('opens configuration editing only once provider capabilities load', async () => {
  let reachable = false;
  serveProviderEditor({
    'GET /api/v1/provider-kinds': () => (reachable ? { items: [spec] } : problem(500, 'Unavailable'))
  });
  const { target } = mountWithState(ProviderDetail, { providerId: provider.id }, { attach: true });
  const endpoint = () =>
    [...target.querySelectorAll('input')].find((input) => input.value === provider.configuration.endpoint);
  await eventually(() => assert.isDefined(findButton(target, 'Save & apply')));
  expect(target.textContent).toContain('Provider capabilities could not be loaded.');
  expect(endpoint()).toBeUndefined();
  expect(findButton(target, 'Save & apply')?.disabled).toBe(true);

  reachable = true;
  clickButton(target, 'Retry');
  await eventually(() => assert.isDefined(endpoint()));
  await eventually(() => expect(findButton(target, 'Save & apply')?.disabled).toBe(false));
});
