import { describe, expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState, setFieldValue } from '#test/mount.js';
import type { ProviderModelInventory } from '#lib/domain/providers/api.js';
import { provider as providerFixture, providerModel } from '#lib/features/providers/test/fixtures.js';
import ModelsPage from './ModelsPage.svelte';

const cap = [{ operation: 'generation', surface: 'openai', mode: 'unary', source: 'certified' as const }];

function inventoryEntry(overrides: {
  id: string;
  upstream: string;
  enabled: boolean;
  available: boolean;
  providerId?: string;
  providerName?: string;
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
  it('selects only eligible models and publishes routes in one batch from the drawer', async () => {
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

    const disabledCheckbox = target.querySelector<HTMLInputElement>(
      'input[aria-label="Select gpt-4-disabled for bulk route publishing"]'
    );
    const unavailableCheckbox = target.querySelector<HTMLInputElement>(
      'input[aria-label="Select gpt-4-offline for bulk route publishing"]'
    );
    expect(disabledCheckbox?.disabled).toBe(true);
    expect(unavailableCheckbox?.disabled).toBe(true);

    const selectAll = target.querySelector<HTMLInputElement>(
      'input[aria-label="Select all eligible models on this page"]'
    )!;
    selectAll.click();
    flushSync();

    await eventually(() => expect(target.textContent).toContain('2 models selected'));
    expect(disabledCheckbox?.checked).toBe(false);
    expect(unavailableCheckbox?.checked).toBe(false);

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

    const selectAll = target.querySelector<HTMLInputElement>(
      'input[aria-label="Select all eligible models on this page"]'
    )!;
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

    const surfaceSelect = target.querySelector<HTMLSelectElement>('.filter-bar select')!;
    setFieldValue(surfaceSelect, 'anthropic');
    await eventually(() => expect(target.textContent).toContain('No matching models'));

    const searchInput = target.querySelector<HTMLInputElement>('.filter-bar input[type="search"]')!;
    const clearBtnEmpty = findButton(target, 'Clear selection')!;
    clearBtnEmpty.focus();
    clearBtnEmpty.click();
    flushSync();

    await eventually(() => expect(document.activeElement).toBe(searchInput));
  });
});
