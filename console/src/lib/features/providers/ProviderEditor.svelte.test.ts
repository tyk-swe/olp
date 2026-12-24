import { assert, expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import { SvelteURL } from 'svelte/reactivity';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountState, mountWithState, setFieldValue } from '#test/mount.js';
import BillingImportSection from '#lib/features/providers/billing/BillingImportSection.svelte';
import { ProviderEditor } from './providerEditor.svelte';
import ProviderDetail from './ProviderDetail.svelte';
import { toasts } from '#lib/components/toasts.svelte.js';

import ModelsPage from './provider-models/ModelsPage.svelte';
import { billingImport, provider as providerFixture, providerKind } from './test/fixtures';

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
  const checkbox = () => target.querySelector<HTMLInputElement>('tbody label.check-field input[type="checkbox"]');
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
