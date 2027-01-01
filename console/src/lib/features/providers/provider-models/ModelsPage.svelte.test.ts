import { beforeEach, describe, expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import { SvelteURL } from 'svelte/reactivity';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import type { ProviderModelInventory } from '#lib/domain/providers/api.js';
import { provider as providerFixture, providerModel } from '#lib/features/providers/test/fixtures.js';
import ModelsPage from './ModelsPage.svelte';

const modelsUrl = new SvelteURL('http://localhost/models');
const gotoMock = vi.fn(async (target: string | URL) => {
  modelsUrl.href = new URL(String(target), 'http://localhost').href;
});

vi.mock('$app/state', () => ({
  page: {
    get url() {
      return modelsUrl;
    }
  }
}));

vi.mock('$app/navigation', () => ({ goto: (target: string | URL) => gotoMock(target) }));

beforeEach(() => {
  modelsUrl.href = 'http://localhost/models';
  gotoMock.mockClear();
});

const cap = [{ operation: 'generation', surface: 'openai', mode: 'unary', source: 'certified' as const }];

function inventoryEntry(overrides: {
  id: string;
  upstream: string;
  enabled: boolean;
  available: boolean;
  providerId?: string;
  providerName?: string;
  referencePrice?: ProviderModelInventory['reference_price'];
}): ProviderModelInventory {
  return {
    available: overrides.available,
    lifecycle: null,
    metadata: {
      canonical_model: null,
      context_length: 128000,
      max_output_tokens: 16384,
      input_modalities: ['text'],
      output_modalities: ['text'],
      supported_parameters: null,
      quantization: null,
      region: null,
      deployment: null,
      data_collection: null,
      zero_data_retention: null,
      source: null,
      observed_at: null
    },
    provider_id: overrides.providerId ?? 'provider-1',
    provider_kind: 'openai_compatible',
    provider_name: overrides.providerName ?? 'OpenAI',
    reference_price: overrides.referencePrice ?? null,
    model: providerModel({
      id: overrides.id,
      upstream_model: overrides.upstream,
      display_name: overrides.upstream,
      enabled: overrides.enabled,
      capabilities: cap
    })
  };
}

describe('ModelsPage bulk route publishing', () => {
  it('selects all models when canManage is true and publishes only eligible routes in one batch from the drawer', async () => {
    const items: ProviderModelInventory[] = [
      inventoryEntry({ id: 'm1', upstream: 'gpt-4o', enabled: true, available: true }),
      inventoryEntry({ id: 'm2', upstream: 'gpt-4o-mini', enabled: true, available: true }),
      inventoryEntry({ id: 'm3', upstream: 'gpt-4-disabled', enabled: false, available: true }),
      inventoryEntry({ id: 'm4', upstream: 'gpt-4-offline', enabled: true, available: false })
    ];
    const publishBatch = vi.fn<(request: Request) => Response>(() =>
      json(
        {
          created: [
            { id: 'r1', slug: 'openai/gpt-4o', state: 'active' },
            { id: 'r2', slug: 'openai/gpt-4o-mini', state: 'active' }
          ],
          skipped: [],
          runtime_generation: { sequence: 12 }
        },
        201
      )
    );

    serve(
      routes({
        'GET /api/v1/provider-models': { items, next_cursor: null },
        'GET /api/v1/providers/provider-1': providerFixture({
          id: 'provider-1',
          name: 'OpenAI',
          project_id: 'project-1'
        }),
        'POST /api/v1/routes/batch': publishBatch
      }),
      ['read', 'configure']
    );

    const { target } = mountWithState(ModelsPage, {}, { attach: true });

    await eventually(() => expect(target.textContent).toContain('gpt-4o'));

    const disabledCheckbox = target.querySelector<HTMLInputElement>('input[aria-label="Select gpt-4-disabled"]');
    const unavailableCheckbox = target.querySelector<HTMLInputElement>('input[aria-label="Select gpt-4-offline"]');
    expect(disabledCheckbox?.disabled).toBe(false);
    expect(unavailableCheckbox?.disabled).toBe(false);

    const selectAll = target.querySelector<HTMLInputElement>('input[aria-label="Select all models on this page"]')!;
    selectAll.click();
    flushSync();

    await eventually(() => expect(target.textContent).toContain('4 models selected'));
    expect(disabledCheckbox?.checked).toBe(true);
    expect(unavailableCheckbox?.checked).toBe(true);

    clickButton(target, 'Publish routes');
    flushSync();

    await eventually(() => expect(document.querySelector('dialog[open]')).not.toBeNull());
    const dialog = document.querySelector('dialog[open]') as HTMLElement;
    await eventually(() =>
      expect(dialog.querySelector<HTMLInputElement>('input[aria-label="Route slug for gpt-4o"]')?.value).toBe(
        'openai/gpt-4o'
      )
    );

    const secondSlug = dialog.querySelector<HTMLInputElement>('input[aria-label="Route slug for gpt-4o-mini"]')!;
    setFieldValue(secondSlug, 'openai/gpt-4o-mini-fast');
    flushSync();

    await eventually(() => expect(findButton(dialog, 'Publish 2 routes')?.disabled).toBe(false));
    clickButton(dialog, 'Publish 2 routes');

    await eventually(() => expect(publishBatch).toHaveBeenCalledTimes(1));
    expect(await publishBatch.mock.calls[0][0].json()).toMatchObject({
      conflict_policy: 'skip_existing',
      routes: [
        { slug: 'openai/gpt-4o', project_id: 'project-1', targets: [{ provider_model: 'gpt-4o' }] },
        { slug: 'openai/gpt-4o-mini-fast', project_id: 'project-1', targets: [{ provider_model: 'gpt-4o-mini' }] }
      ]
    });

    await eventually(() => expect(target.textContent).not.toContain('models selected'));
  });

  it('uses the refreshed availability and capabilities of a selected model after enabling it', async () => {
    const item = inventoryEntry({ id: 'm1', upstream: 'gpt-4o', enabled: false, available: false });
    item.model.capabilities = [];
    const active = providerFixture({ id: item.provider_id, state: 'active', pending_activation: false });
    serve(
      routes({
        'GET /api/v1/provider-models': () => ({ items: [item], next_cursor: null }),
        'GET /api/v1/providers/provider-1': active,
        'PATCH /api/v1/providers/provider-1/models/m1': () => {
          item.model.enabled = true;
          item.model.capabilities = cap;
          return { ...active, etag: 'second', pending_activation: true };
        },
        'POST /api/v1/providers/provider-1/activate': () => {
          item.available = true;
          return { runtime_generation: { sequence: 15 } };
        }
      }),
      ['read', 'configure']
    );

    const { target } = mountWithState(ModelsPage, {}, { attach: true });
    await eventually(() => expect(target.textContent).toContain('gpt-4o'));
    target.querySelector<HTMLInputElement>('input[aria-label="Select gpt-4o"]')!.click();
    flushSync();
    expect(findButton(target, 'Publish routes')?.disabled).toBe(true);
    target.querySelector<HTMLInputElement>('.check-field input')!.click();
    await eventually(() => expect(target.textContent).toContain('Create route'));
    await eventually(() => expect(findButton(target, 'Disable selected')?.disabled).toBe(false));
    expect(findButton(target, 'Publish routes')?.disabled).toBe(false);
  });

  it('bulk enables disabled models for a provider with one batch PATCH and one activate call', async () => {
    const items: ProviderModelInventory[] = [
      inventoryEntry({ id: 'm1', upstream: 'gpt-4o', enabled: false, available: true }),
      inventoryEntry({ id: 'm2', upstream: 'gpt-4o-mini', enabled: false, available: true })
    ];
    const batchPatch = vi.fn<(request: Request) => Promise<Response>>(async (request) => {
      expect(request.headers.get('If-Match')).toBe('"etag-1"');
      expect(await request.json()).toEqual({ model_ids: ['m1', 'm2'], enabled: true });
      return json(
        providerFixture({
          id: 'provider-1',
          name: 'OpenAI',
          state: 'active',
          pending_activation: false,
          etag: 'etag-2'
        })
      );
    });
    const activate = vi.fn<(request: Request) => Response>((request) => {
      expect(request.headers.get('If-Match')).toBe('"etag-2"');
      return json({ runtime_generation: { sequence: 15 } });
    });

    serve(
      routes({
        'GET /api/v1/provider-models': { items, next_cursor: null },
        'GET /api/v1/providers/provider-1': providerFixture({
          id: 'provider-1',
          name: 'OpenAI',
          state: 'active',
          pending_activation: false,
          etag: 'etag-1'
        }),
        'PATCH /api/v1/providers/provider-1/models': batchPatch,
        'POST /api/v1/providers/provider-1/activate': activate
      }),
      ['read', 'configure']
    );

    const { target } = mountWithState(ModelsPage, {}, { attach: true });
    await eventually(() => expect(target.textContent).toContain('gpt-4o'));

    const selectAll = target.querySelector<HTMLInputElement>('input[aria-label="Select all models on this page"]')!;
    selectAll.click();
    flushSync();

    await eventually(() => expect(findButton(target, 'Enable selected')?.disabled).toBe(false));
    expect(findButton(target, 'Disable selected')?.disabled).toBe(true);
    expect(findButton(target, 'Publish routes')?.disabled).toBe(true);

    clickButton(target, 'Enable selected');

    await eventually(() => expect(batchPatch).toHaveBeenCalledTimes(1));
    await eventually(() => expect(activate).toHaveBeenCalledTimes(1));
    await eventually(() => expect(target.textContent).not.toContain('models selected'));
  });

  it('removes saved models from the retry selection when activation fails after a successful PATCH', async () => {
    const item = inventoryEntry({ id: 'm1', upstream: 'gpt-4o', enabled: false, available: true });
    const active = providerFixture({ id: item.provider_id, state: 'active', pending_activation: false });
    serve(
      routes({
        'GET /api/v1/provider-models': () => ({ items: [item], next_cursor: null }),
        'GET /api/v1/providers/provider-1': active,
        'PATCH /api/v1/providers/provider-1/models': () => {
          item.model.enabled = true;
          return { ...active, etag: 'second', pending_activation: true };
        },
        'POST /api/v1/providers/provider-1/activate': () => problem(422, 'Activation blocked.')
      }),
      ['read', 'configure']
    );

    const { target } = mountWithState(ModelsPage, {}, { attach: true });
    await eventually(() => expect(target.textContent).toContain('gpt-4o'));
    target.querySelector<HTMLInputElement>('input[aria-label="Select gpt-4o"]')!.click();
    flushSync();
    clickButton(target, 'Enable selected');

    await eventually(() => expect(target.textContent).toContain('OpenAI: Activation blocked.'));
    expect(target.querySelector<HTMLInputElement>('input[aria-label="Select gpt-4o"]')?.checked).toBe(false);
    expect(findButton(target, 'Enable selected')).toBeUndefined();
  });

  it('bulk disables across providers and preserves clear conflict feedback when one provider returns 412', async () => {
    const items: ProviderModelInventory[] = [
      inventoryEntry({
        id: 'm1',
        upstream: 'gpt-4o',
        enabled: true,
        available: true,
        providerId: 'p1',
        providerName: 'OpenAI'
      }),
      inventoryEntry({
        id: 'm2',
        upstream: 'claude-4',
        enabled: true,
        available: true,
        providerId: 'p2',
        providerName: 'Anthropic'
      })
    ];
    const patchP1 = vi.fn(() =>
      json(providerFixture({ id: 'p1', name: 'OpenAI', state: 'active', pending_activation: false, etag: 'p1-v2' }))
    );
    const activateP1 = vi.fn(() => json({ runtime_generation: { sequence: 20 } }));
    const patchP2 = vi.fn(() =>
      json(
        {
          type: 'https://openllmproxy.dev/problems/precondition_failed',
          title: 'Precondition failed',
          status: 412,
          detail: 'The provider changed since it was loaded.'
        },
        412
      )
    );

    serve(
      routes({
        'GET /api/v1/provider-models': { items, next_cursor: null },
        'GET /api/v1/providers/p1': providerFixture({
          id: 'p1',
          name: 'OpenAI',
          state: 'active',
          pending_activation: false,
          etag: 'p1-v1'
        }),
        'GET /api/v1/providers/p2': providerFixture({
          id: 'p2',
          name: 'Anthropic',
          state: 'active',
          pending_activation: false,
          etag: 'p2-v1'
        }),
        'PATCH /api/v1/providers/p1/models': patchP1,
        'POST /api/v1/providers/p1/activate': activateP1,
        'PATCH /api/v1/providers/p2/models': patchP2
      }),
      ['read', 'configure']
    );

    const { target } = mountWithState(ModelsPage, {}, { attach: true });
    await eventually(() => expect(target.textContent).toContain('claude-4'));

    const selectAll = target.querySelector<HTMLInputElement>('input[aria-label="Select all models on this page"]')!;
    selectAll.click();
    flushSync();

    await eventually(() => expect(findButton(target, 'Disable selected')?.disabled).toBe(false));
    clickButton(target, 'Disable selected');

    await eventually(() => expect(patchP1).toHaveBeenCalledTimes(1));
    await eventually(() => expect(activateP1).toHaveBeenCalledTimes(1));
    await eventually(() => expect(patchP2).toHaveBeenCalledTimes(1));
    await eventually(() =>
      expect(target.textContent).toContain('Anthropic: The provider changed since it was loaded.')
    );
    await eventually(() => expect(target.textContent).toContain('1 model selected'));
  });

  it('restores focus to the select-all checkbox or search input when Clear selection unmounts the bulk bar', async () => {
    const items: ProviderModelInventory[] = [
      inventoryEntry({ id: 'm1', upstream: 'gpt-4o', enabled: true, available: true })
    ];
    serve(
      (request) => {
        const url = new URL(request.url);
        if (url.pathname === '/api/v1/provider-models') {
          const surfaceFilter = url.searchParams.get('surface');
          const filtered = surfaceFilter === 'anthropic' ? [] : items;
          return json({ items: filtered, next_cursor: null });
        }
        return json({ items: [], next_cursor: null });
      },
      ['read', 'configure']
    );

    const { target } = mountWithState(ModelsPage, {}, { attach: true });
    await eventually(() => expect(target.textContent).toContain('gpt-4o'));

    const selectAll = target.querySelector<HTMLInputElement>('input[aria-label="Select all models on this page"]')!;
    selectAll.click();
    flushSync();

    const clearBtn = await eventually(() => {
      const btn = findButton(target, 'Clear selection');
      expect(btn).toBeDefined();
      return btn!;
    });
    clearBtn.focus();
    clearBtn.click();
    flushSync();

    await eventually(() => expect(document.activeElement).toBe(selectAll));

    // When the table has no matching rows, Clear selection falls back to the search input
    selectAll.click();
    flushSync();
    await eventually(() => expect(findButton(target, 'Clear selection')).toBeDefined());

    const surfaceSelect = findControl(target, 'Client surface', HTMLSelectElement);
    const status = target.querySelector('p.sr-only[role="status"]');
    expect(status).not.toBeNull();
    expect(status?.getAttribute('aria-atomic')).toBe('true');
    expect(status?.textContent).toBe('');

    surfaceSelect.focus();
    setFieldValue(surfaceSelect, 'anthropic');
    await eventually(() => expect(target.textContent).toContain('No matching models'));
    await eventually(() => expect(status?.textContent).toBe('No matching models'));
    expect(document.activeElement).toBe(surfaceSelect);

    const searchInput = target.querySelector<HTMLInputElement>('.filter-bar input[type="search"]')!;
    const clearBtnEmpty = findButton(target, 'Clear selection')!;
    clearBtnEmpty.focus();
    clearBtnEmpty.click();
    flushSync();

    await eventually(() => expect(document.activeElement).toBe(searchInput));
  });

  it('keeps focus on Enable selected while in flight with aria-disabled and restores focus to select-all on full success', async () => {
    const items: ProviderModelInventory[] = [
      inventoryEntry({ id: 'm1', upstream: 'gpt-4o', enabled: false, available: true }),
      inventoryEntry({ id: 'm2', upstream: 'gpt-4o-mini', enabled: false, available: true })
    ];
    let resolvePatch!: (response: Response) => void;
    const batchPatch = vi.fn<() => Promise<Response>>(
      () =>
        new Promise((resolve) => {
          resolvePatch = resolve;
        })
    );
    const activate = vi.fn(() => json({ runtime_generation: { sequence: 15 } }));

    serve(
      routes({
        'GET /api/v1/provider-models': () => ({ items, next_cursor: null }),
        'GET /api/v1/providers/provider-1': providerFixture({
          id: 'provider-1',
          name: 'OpenAI',
          state: 'active',
          pending_activation: false,
          etag: 'etag-1'
        }),
        'PATCH /api/v1/providers/provider-1/models': batchPatch,
        'POST /api/v1/providers/provider-1/activate': activate
      }),
      ['read', 'configure']
    );

    const { target } = mountWithState(ModelsPage, {}, { attach: true });
    await eventually(() => expect(target.textContent).toContain('gpt-4o'));

    const selectAll = target.querySelector<HTMLInputElement>('input[data-select-all]')!;
    selectAll.click();
    flushSync();

    const enableBtn = await eventually(() => {
      const btn = findButton(target, 'Enable selected');
      expect(btn?.disabled).toBe(false);
      return btn!;
    });

    enableBtn.focus();
    expect(document.activeElement).toBe(enableBtn);
    enableBtn.click();
    flushSync();

    await eventually(() => expect(batchPatch).toHaveBeenCalledTimes(1));
    expect(document.activeElement).toBe(enableBtn);
    expect(enableBtn.disabled).toBe(false);
    expect(enableBtn.getAttribute('aria-disabled')).toBe('true');
    expect(enableBtn.getAttribute('aria-busy')).toBe('true');
    expect(findButton(target, 'Disable selected')?.disabled).toBe(true);
    expect(findButton(target, 'Clear selection')?.disabled).toBe(true);

    // Duplicate click or Enter key press while busy must be blocked
    enableBtn.click();
    enableBtn.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));
    flushSync();
    expect(batchPatch).toHaveBeenCalledTimes(1);

    items.forEach((entry) => {
      entry.model.enabled = true;
    });
    resolvePatch(
      json(
        providerFixture({
          id: 'provider-1',
          name: 'OpenAI',
          state: 'active',
          pending_activation: false,
          etag: 'etag-2'
        })
      )
    );

    await eventually(() => expect(activate).toHaveBeenCalledTimes(1));
    await eventually(() => expect(target.textContent).not.toContain('models selected'));
    await eventually(() => expect(document.activeElement).toBe(selectAll));
  });

  it('moves focus to FormErrorSummary when bulk save partially fails or fails completely', async () => {
    const items: ProviderModelInventory[] = [
      inventoryEntry({
        id: 'm1',
        upstream: 'gpt-4o',
        enabled: true,
        available: true,
        providerId: 'p1',
        providerName: 'OpenAI'
      }),
      inventoryEntry({
        id: 'm2',
        upstream: 'claude-4',
        enabled: true,
        available: true,
        providerId: 'p2',
        providerName: 'Anthropic'
      })
    ];

    serve(
      routes({
        'GET /api/v1/provider-models': () => ({ items, next_cursor: null }),
        'GET /api/v1/providers/p1': providerFixture({
          id: 'p1',
          name: 'OpenAI',
          state: 'active',
          pending_activation: false,
          etag: 'p1-v1'
        }),
        'GET /api/v1/providers/p2': providerFixture({
          id: 'p2',
          name: 'Anthropic',
          state: 'active',
          pending_activation: false,
          etag: 'p2-v1'
        }),
        'PATCH /api/v1/providers/p1/models': () =>
          json(
            providerFixture({ id: 'p1', name: 'OpenAI', state: 'active', pending_activation: false, etag: 'p1-v2' })
          ),
        'POST /api/v1/providers/p1/activate': () => json({ runtime_generation: { sequence: 20 } }),
        'PATCH /api/v1/providers/p2/models': () => problem(412, 'The provider changed since it was loaded.')
      }),
      ['read', 'configure']
    );

    const { target } = mountWithState(ModelsPage, {}, { attach: true });
    await eventually(() => expect(target.textContent).toContain('claude-4'));

    target.querySelector<HTMLInputElement>('input[data-select-all]')!.click();
    flushSync();

    const disableBtn = await eventually(() => {
      const btn = findButton(target, 'Disable selected');
      expect(btn?.disabled).toBe(false);
      return btn!;
    });
    disableBtn.focus();
    disableBtn.click();

    await eventually(() => {
      const summary = target.querySelector<HTMLElement>('[data-error-summary]');
      expect(summary?.textContent).toContain('Anthropic: The provider changed since it was loaded.');
      expect(document.activeElement).toBe(summary);
    });

    // Retry with only the failing model left selected (complete failure)
    const retryDisableBtn = findButton(target, 'Disable selected')!;
    retryDisableBtn.focus();
    retryDisableBtn.click();

    await eventually(() => {
      const summary = target.querySelector<HTMLElement>('[data-error-summary]');
      expect(summary?.textContent).toContain('Anthropic: The provider changed since it was loaded.');
      expect(document.activeElement).toBe(summary);
    });
  });

  it('moves focus to FormErrorSummary when batch PATCH succeeds on all targets but activation fails', async () => {
    const item = inventoryEntry({ id: 'm1', upstream: 'gpt-4o', enabled: false, available: true });
    const active = providerFixture({ id: item.provider_id, state: 'active', pending_activation: false });
    serve(
      routes({
        'GET /api/v1/provider-models': () => ({ items: [item], next_cursor: null }),
        'GET /api/v1/providers/provider-1': active,
        'PATCH /api/v1/providers/provider-1/models': () => {
          item.model.enabled = true;
          return { ...active, etag: 'second', pending_activation: true };
        },
        'POST /api/v1/providers/provider-1/activate': () => problem(422, 'Activation blocked.')
      }),
      ['read', 'configure']
    );

    const { target } = mountWithState(ModelsPage, {}, { attach: true });
    await eventually(() => expect(target.textContent).toContain('gpt-4o'));

    target.querySelector<HTMLInputElement>('input[aria-label="Select gpt-4o"]')!.click();
    flushSync();

    const enableBtn = findButton(target, 'Enable selected')!;
    enableBtn.focus();
    enableBtn.click();

    await eventually(() => {
      const summary = target.querySelector<HTMLElement>('[data-error-summary]');
      expect(summary?.textContent).toContain('OpenAI: Activation blocked.');
      expect(document.activeElement).toBe(summary);
    });
    expect(findButton(target, 'Enable selected')).toBeUndefined();
  });
});

describe('ModelsPage provider filtering and refresh', () => {
  const providerA = providerFixture({
    id: '11111111-1111-1111-1111-111111111111',
    name: 'OpenAI Production US-East',
    etag: 'etag-a'
  });
  const providerB = providerFixture({
    id: '22222222-2222-2222-2222-222222222222',
    name: 'Anthropic Production',
    etag: 'etag-b'
  });

  it('restores the provider filter from ?provider= and syncs URL updates when changing or clearing it', async () => {
    modelsUrl.href = `http://localhost/models?provider=${providerA.id}`;
    const requestedProviderIds: (string | null)[] = [];

    serve(
      routes({
        'GET /api/v1/providers': { items: [providerA, providerB], next_cursor: null },
        'GET /api/v1/provider-models': (request) => {
          const url = new URL(request.url);
          const pid = url.searchParams.get('provider_id');
          requestedProviderIds.push(pid);
          const items =
            pid === providerA.id
              ? [
                  inventoryEntry({
                    id: 'm1',
                    upstream: 'gpt-4o',
                    enabled: true,
                    available: true,
                    providerId: providerA.id,
                    providerName: providerA.name
                  })
                ]
              : pid === providerB.id
                ? [
                    inventoryEntry({
                      id: 'm2',
                      upstream: 'claude-sonnet-4',
                      enabled: true,
                      available: true,
                      providerId: providerB.id,
                      providerName: providerB.name
                    })
                  ]
                : [
                    inventoryEntry({
                      id: 'm1',
                      upstream: 'gpt-4o',
                      enabled: true,
                      available: true,
                      providerId: providerA.id,
                      providerName: providerA.name
                    }),
                    inventoryEntry({
                      id: 'm2',
                      upstream: 'claude-sonnet-4',
                      enabled: true,
                      available: true,
                      providerId: providerB.id,
                      providerName: providerB.name
                    })
                  ];
          return { items, next_cursor: null };
        }
      }),
      ['read', 'configure']
    );

    const { target } = mountWithState(ModelsPage, {}, { attach: true });
    await eventually(() => expect(target.textContent).toContain('gpt-4o'));
    expect(requestedProviderIds).toContain(providerA.id);

    const providerSelect = findControl(target, 'Provider', HTMLSelectElement);
    expect(providerSelect.value).toBe(providerA.id);

    const addProviderLink = [...target.querySelectorAll<HTMLAnchorElement>('a')].find((link) =>
      link.textContent?.includes('Add provider')
    );
    expect(addProviderLink?.getAttribute('href')).toBe('/providers/new');

    setFieldValue(providerSelect, providerB.id);
    await eventually(() => expect(target.textContent).toContain('claude-sonnet-4'));
    expect(modelsUrl.searchParams.get('provider')).toBe(providerB.id);

    setFieldValue(providerSelect, '');
    await eventually(() => expect(target.textContent).toContain('gpt-4o'));
    expect(modelsUrl.searchParams.has('provider')).toBe(false);
  });

  it('refreshes the active filtered provider in place when Refresh models is clicked', async () => {
    modelsUrl.href = `http://localhost/models?provider=${providerA.id}`;
    const discover = vi.fn(async (request: Request) => {
      expect(request.headers.get('If-Match')).toBe('"etag-a"');
      expect(await request.json()).toEqual({ models: [] });
      return json({ ...providerA, model_count: 2, etag: 'etag-a2' });
    });

    serve(
      routes({
        'GET /api/v1/providers': { items: [providerA, providerB], next_cursor: null },
        [`GET /api/v1/providers/${providerA.id}`]: providerA,
        [`POST /api/v1/providers/${providerA.id}/discovery`]: discover,
        'GET /api/v1/provider-models': {
          items: [
            inventoryEntry({
              id: 'm1',
              upstream: 'gpt-4o',
              enabled: true,
              available: true,
              providerId: providerA.id,
              providerName: providerA.name
            })
          ],
          next_cursor: null
        }
      }),
      ['read', 'configure']
    );

    const { target } = mountWithState(ModelsPage, {}, { attach: true });
    await eventually(() => expect(target.textContent).toContain('gpt-4o'));

    clickButton(target, 'Refresh models');
    await eventually(() => expect(discover).toHaveBeenCalledTimes(1));
    expect(document.querySelector('dialog[open]')).toBeNull();
  });

  it('opens a compact provider picker dialog when Refresh models is clicked with no active provider filter', async () => {
    const discoverB = vi.fn(async (request: Request) => {
      expect(request.headers.get('If-Match')).toBe('"etag-b"');
      expect(await request.json()).toEqual({ models: [] });
      return json({ ...providerB, model_count: 1, etag: 'etag-b2' });
    });

    serve(
      routes({
        'GET /api/v1/providers': { items: [providerA, providerB], next_cursor: null },
        [`GET /api/v1/providers/${providerB.id}`]: providerB,
        [`POST /api/v1/providers/${providerB.id}/discovery`]: discoverB,
        'GET /api/v1/provider-models': { items: [], next_cursor: null }
      }),
      ['read', 'configure']
    );

    const { target } = mountWithState(ModelsPage, {}, { attach: true });
    await eventually(() => expect(findButton(target, 'Refresh models')).toBeDefined());

    clickButton(target, 'Refresh models');
    const dialog = await eventually(() => {
      const open = document.querySelector<HTMLElement>('dialog[open]');
      expect(open).not.toBeNull();
      return open!;
    });

    const picker = await eventually(() => {
      const select = findControl(dialog, 'Provider', HTMLSelectElement);
      expect(select.options.length).toBe(2);
      return select;
    });
    setFieldValue(picker, providerB.id);
    flushSync();

    clickButton(dialog, 'Refresh models');
    await eventually(() => expect(discoverB).toHaveBeenCalledTimes(1));
    await eventually(() => expect(document.querySelector('dialog[open]')).toBeNull());
  });

  it('surfaces provider load errors on the filter while keeping ?provider= selectable and allows Cancel in the refresh dialog', async () => {
    modelsUrl.href = `http://localhost/models?provider=${providerA.id}`;

    serve(
      routes({
        'GET /api/v1/providers': () => problem(503, 'Provider directory unavailable.'),
        'GET /api/v1/provider-models': { items: [], next_cursor: null }
      }),
      ['read', 'configure']
    );

    const { target } = mountWithState(ModelsPage, {}, { attach: true });

    const providerSelect = await eventually(() => {
      const select = findControl(target, 'Provider', HTMLSelectElement);
      expect(select.getAttribute('aria-invalid')).toBe('true');
      return select;
    });
    expect(target.textContent).toContain('Provider directory unavailable.');
    expect(providerSelect.value).toBe(providerA.id);
    expect(findButton(target, 'Refresh models')?.disabled).toBe(false);

    // Clear provider filter so Refresh models opens RefreshProviderModelsDialog
    setFieldValue(providerSelect, '');
    flushSync();

    clickButton(target, 'Refresh models');
    const dialog = await eventually(() => {
      const open = document.querySelector<HTMLElement>('dialog[open]');
      expect(open).not.toBeNull();
      return open!;
    });

    await eventually(() => expect(dialog.textContent).toContain('Provider directory unavailable.'));
    expect(findButton(dialog, 'Reload')).toBeDefined();
    expect(findButton(dialog, 'Cancel')).toBeDefined();

    clickButton(dialog, 'Cancel');
    flushSync();
    await eventually(() => expect(document.querySelector('dialog[open]')).toBeNull());
  });

  it('recovers via Reload in RefreshProviderModelsDialog, disables duplicate requests while fetching, and clears the filter error', async () => {
    let deferNext = false;
    let resolveRetry!: (response: Response) => void;
    const listProviders = vi.fn<() => Response | Promise<Response>>(() => {
      if (!deferNext) {
        return problem(503, 'Provider directory unavailable.');
      }
      return new Promise<Response>((resolve) => {
        resolveRetry = resolve;
      });
    });

    serve(
      routes({
        'GET /api/v1/providers': listProviders,
        'GET /api/v1/provider-models': { items: [], next_cursor: null }
      }),
      ['read', 'configure']
    );

    const { target } = mountWithState(ModelsPage, {}, { attach: true });

    await eventually(() => {
      const select = findControl(target, 'Provider', HTMLSelectElement);
      expect(select.getAttribute('aria-invalid')).toBe('true');
      expect(target.textContent).toContain('Provider directory unavailable.');
    });

    clickButton(target, 'Refresh models');
    const dialog = await eventually(() => {
      const open = document.querySelector<HTMLElement>('dialog[open]');
      expect(open).not.toBeNull();
      return open!;
    });

    const reloadBtn = await eventually(() => {
      expect(dialog.textContent).toContain('Provider directory unavailable.');
      const btn = findButton(dialog, 'Reload');
      expect(btn).toBeDefined();
      expect(btn?.disabled).toBe(false);
      return btn!;
    });

    deferNext = true;
    const callsBeforeRetry = listProviders.mock.calls.length;
    reloadBtn.click();
    flushSync();

    await eventually(() => expect(listProviders.mock.calls.length).toBe(callsBeforeRetry + 1));
    await eventually(() => expect(dialog.textContent).toContain('Loading providers…'));
    expect(findButton(dialog, 'Reload')).toBeUndefined();

    resolveRetry(json({ items: [providerA, providerB], next_cursor: null }));

    await eventually(() => {
      const picker = findControl(dialog, 'Provider', HTMLSelectElement);
      expect(picker.options.length).toBe(2);
      expect(picker.value).toBe(providerA.id);
    });

    // Filter error on ModelsPage clears and options populate after refetch succeeds
    await eventually(() => {
      const filterSelect = findControl(target, 'Provider', HTMLSelectElement);
      expect(filterSelect.getAttribute('aria-invalid')).toBeNull();
      expect([...filterSelect.options].map((option) => option.textContent)).toContain(providerA.name);
      expect(target.textContent).not.toContain('Provider directory unavailable.');
    });
  });
});
