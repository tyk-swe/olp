import { expect, it, vi } from 'vitest';
import { mountWithState } from '#test/mount.js';
import type { ProviderModelInventory } from '#lib/domain/providers/api.js';
import ModelInventoryTable from './ModelInventoryTable.svelte';

const emptyMetadata: ProviderModelInventory['metadata'] = {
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
};

const inventory: ProviderModelInventory[] = [
  {
    provider_id: 'provider-1',
    provider_name: 'OpenAI',
    provider_kind: 'openai',
    available: true,
    lifecycle: null,
    metadata: emptyMetadata,
    model: { id: 'model-1', upstream_model: 'gpt-4o', display_name: 'GPT-4o', enabled: true, capabilities: [] }
  },
  {
    provider_id: 'provider-2',
    provider_name: 'Anthropic',
    provider_kind: 'anthropic',
    available: true,
    lifecycle: null,
    metadata: emptyMetadata,
    model: {
      id: 'model-2',
      upstream_model: 'claude-sonnet-4',
      display_name: 'Claude Sonnet 4',
      enabled: false,
      capabilities: []
    }
  }
];

it('exposes unique checkbox accessible names with visible state text first', () => {
  const { target } = mountWithState(ModelInventoryTable, {
    inventory,
    canManage: true,
    busy: false,
    updating: false,
    eligibilityVersion: 0,
    onEdit: vi.fn(),
    onToggle: vi.fn()
  });

  const labels = [...target.querySelectorAll<HTMLLabelElement>('label.check-field')];
  expect(labels).toHaveLength(2);

  const normalized = labels.map((label) => label.textContent?.replace(/\s+/g, ' ').trim());
  expect(normalized).toEqual(['Enabled for GPT-4o', 'Disabled for Claude Sonnet 4']);

  const srTexts = labels.map((label) => label.querySelector('.sr-only')?.textContent?.trim());
  expect(srTexts).toEqual(['for GPT-4o', 'for Claude Sonnet 4']);
});
