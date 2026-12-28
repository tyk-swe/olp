import { readFileSync } from 'node:fs';
import { join } from 'node:path';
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
    reference_price: {
      currency: 'USD',
      operation: 'generation',
      input_per_million: '2.5',
      output_per_million: '10',
      cached_input_per_million: '1.25'
    },
    model: { id: 'model-1', upstream_model: 'gpt-4o', display_name: 'GPT-4o', enabled: true, capabilities: [] }
  },
  {
    provider_id: 'provider-2',
    provider_name: 'Anthropic',
    provider_kind: 'anthropic',
    available: true,
    lifecycle: null,
    metadata: emptyMetadata,
    reference_price: null,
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

it('exposes model-specific accessible names for Edit capabilities buttons and Create route links', () => {
  const { target } = mountWithState(ModelInventoryTable, {
    inventory,
    canManage: true,
    busy: false,
    updating: false,
    eligibilityVersion: 0,
    onEdit: vi.fn(),
    onToggle: vi.fn()
  });

  const editButtons = [...target.querySelectorAll<HTMLButtonElement>('button')].filter((button) =>
    button.textContent?.includes('Edit capabilities')
  );
  expect(editButtons).toHaveLength(2);
  expect(editButtons.map((button) => button.textContent?.replace(/\s+/g, ' ').trim())).toEqual([
    'Edit capabilities for GPT-4o',
    'Edit capabilities for Claude Sonnet 4'
  ]);
  expect(editButtons.map((button) => button.querySelector('.sr-only')?.textContent?.trim())).toEqual([
    'for GPT-4o',
    'for Claude Sonnet 4'
  ]);

  const routeLinks = [...target.querySelectorAll<HTMLAnchorElement>('a.table-link')].filter((link) =>
    link.textContent?.includes('Create route')
  );
  expect(routeLinks).toHaveLength(1);
  expect(routeLinks[0].textContent?.replace(/\s+/g, ' ').trim()).toBe('Create route for GPT-4o');
  expect(routeLinks[0].querySelector('.sr-only')?.textContent?.trim()).toBe('for GPT-4o');
});

it('renders inline reference prices and Unlisted fallback', () => {
  const { target } = mountWithState(ModelInventoryTable, {
    inventory,
    canManage: false,
    busy: false,
    updating: false,
    eligibilityVersion: 0,
    onEdit: vi.fn(),
    onToggle: vi.fn()
  });

  expect(target.textContent).toContain('Price (in / out / 1M)');
  const priceCells = [...target.querySelectorAll<HTMLTableCellElement>('td.price-cell')];
  expect(priceCells).toHaveLength(2);
  expect(priceCells[0].textContent).toContain('$2.50 / $10.00');
  expect(priceCells[0].textContent).toContain('Cached $1.25');
  expect(priceCells[1].textContent?.trim()).toBe('Unlisted');
});

it('enables row selection checkboxes for disabled models when canManage is true', () => {
  const { target } = mountWithState(ModelInventoryTable, {
    inventory,
    canManage: true,
    canPublish: false,
    busy: false,
    updating: false,
    eligibilityVersion: 0,
    onEdit: vi.fn(),
    onToggle: vi.fn()
  });

  const disabledRowCheckbox = target.querySelector<HTMLInputElement>('input[aria-label="Select claude-sonnet-4"]');
  expect(disabledRowCheckbox).not.toBeNull();
  expect(disabledRowCheckbox?.disabled).toBe(false);
});

it('gates row selection to eligible models when only canPublish is true', () => {
  const { target } = mountWithState(ModelInventoryTable, {
    inventory,
    canManage: false,
    canPublish: true,
    busy: false,
    updating: false,
    eligibilityVersion: 0,
    onEdit: vi.fn(),
    onToggle: vi.fn()
  });

  const disabledRowCheckbox = target.querySelector<HTMLInputElement>(
    'input[aria-label="Select claude-sonnet-4 for bulk route publishing"]'
  );
  expect(disabledRowCheckbox).not.toBeNull();
  expect(disabledRowCheckbox?.disabled).toBe(true);
});

it('applies desktop-fitting table and column layout classes without a 72rem floor', () => {
  const { target } = mountWithState(ModelInventoryTable, {
    inventory,
    canManage: true,
    canPublish: true,
    busy: false,
    updating: false,
    eligibilityVersion: 0,
    onEdit: vi.fn(),
    onToggle: vi.fn()
  });

  const table = target.querySelector<HTMLTableElement>('table.data-table.model-inventory-table');
  expect(table).not.toBeNull();

  const headerClasses = [...target.querySelectorAll<HTMLTableCellElement>('thead th')].map((th) => th.className.trim());
  expect(headerClasses).toEqual([
    'select-col',
    'model-col',
    'provider-col',
    'num-col',
    'num-col',
    'price-cell',
    'capabilities-col',
    'eligibility-col',
    'route-col'
  ]);

  expect(target.querySelectorAll('tbody td.model-col')).toHaveLength(2);
  expect(target.querySelectorAll('tbody td.provider-col')).toHaveLength(2);
  expect(target.querySelectorAll('tbody td.num-col')).toHaveLength(4);
  expect(target.querySelectorAll('tbody td.capabilities-col')).toHaveLength(2);
  expect(target.querySelectorAll('tbody td.eligibility-col')).toHaveLength(2);
  expect(target.querySelectorAll('tbody td.route-col')).toHaveLength(2);

  const source = readFileSync(
    join(process.cwd(), 'src/lib/features/providers/provider-models/ModelInventoryTable.svelte'),
    'utf8'
  );
  expect(source).not.toMatch(/min-width\s*:\s*72rem/);
  expect(source).toMatch(/min-width\s*:\s*56rem/);
});

it('keeps column layout classes aligned when row selection is disabled', () => {
  const { target } = mountWithState(ModelInventoryTable, {
    inventory,
    canManage: false,
    canPublish: false,
    busy: false,
    updating: false,
    eligibilityVersion: 0,
    onEdit: vi.fn(),
    onToggle: vi.fn()
  });

  expect(target.querySelector('table.data-table.model-inventory-table')).not.toBeNull();
  const headerClasses = [...target.querySelectorAll<HTMLTableCellElement>('thead th')].map((th) => th.className.trim());
  expect(headerClasses).toEqual([
    'model-col',
    'provider-col',
    'num-col',
    'num-col',
    'price-cell',
    'capabilities-col',
    'eligibility-col',
    'route-col'
  ]);
  expect(target.querySelectorAll('tbody td.select-col')).toHaveLength(0);
  expect(target.querySelectorAll('tbody td.model-col')).toHaveLength(2);
});

it('links listed prices to /pricing/sources and unlisted rows to /pricing/rate-cards', () => {
  const { target } = mountWithState(ModelInventoryTable, {
    inventory,
    canManage: false,
    busy: false,
    updating: false,
    eligibilityVersion: 0,
    onEdit: vi.fn(),
    onToggle: vi.fn()
  });

  const priceCells = [...target.querySelectorAll<HTMLTableCellElement>('td.price-cell')];
  const listedLink = priceCells[0].querySelector<HTMLAnchorElement>('a.table-link');
  const unlistedLink = priceCells[1].querySelector<HTMLAnchorElement>('a.table-link');

  expect(listedLink?.getAttribute('href')).toBe('/pricing/sources');
  expect(listedLink?.textContent?.trim()).toBe('$2.50 / $10.00');
  expect(unlistedLink?.getAttribute('href')).toBe('/pricing/rate-cards');
  expect(unlistedLink?.textContent?.trim()).toBe('Unlisted');
});

it('hides the Provider column when showProvider is false', () => {
  const { target } = mountWithState(ModelInventoryTable, {
    inventory,
    canManage: true,
    canPublish: true,
    showProvider: false,
    busy: false,
    updating: false,
    eligibilityVersion: 0,
    onEdit: vi.fn(),
    onToggle: vi.fn()
  });

  const headerClasses = [...target.querySelectorAll<HTMLTableCellElement>('thead th')].map((th) => th.className.trim());
  expect(headerClasses).toEqual([
    'select-col',
    'model-col',
    'num-col',
    'num-col',
    'price-cell',
    'capabilities-col',
    'eligibility-col',
    'route-col'
  ]);
  expect(target.querySelectorAll('tbody td.provider-col')).toHaveLength(0);
});
