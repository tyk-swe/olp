import { createHash } from 'node:crypto';
import { describe, expect, it } from 'vitest';
import { publicationForm, publicationInput, toolPin } from './form.js';
import {
  serverPricingForm,
  serverPricingInput,
  type ServerPricingForm
} from '#lib/features/agents/servers/serverPricing.js';
import { mcpServer } from '#lib/features/agents/test/fixtures.js';

const id = '0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607';
const server = mcpServer({
  id,
  project_id: id,
  name: 'Certified tools',
  etag: id,
  revision_id: id,
  certified_at: '2026-10-22T00:00:00Z',
  unit_price: '0.25',
  tool_prices: { lookup: '0.5' },
  calls_per_minute: 90,
  max_concurrency: 3,
  per_key_calls_per_minute: 45,
  per_key_max_concurrency: 2,
  catalog: {
    protocol_version: '2025-11-25',
    digest: 'a'.repeat(64),
    tools: [{ name: 'lookup', description: '', input_schema: { type: 'object' } }]
  }
});

function pricingInput(patch: Partial<ServerPricingForm>, value = server) {
  return serverPricingInput(value, { ...serverPricingForm(value), ...patch });
}

describe('publication configuration', () => {
  it('builds one typed definition without credential material', () => {
    const form = publicationForm();
    Object.assign(form, {
      project: id,
      name: ' Greeting ',
      messages: [{ role: 'user', content: 'Hello {{name}}' }],
      variables: [
        { name: 'name', type: 'string', required: true, defaultValue: '', enumOptions: '', description: '' },
        {
          name: 'tone',
          type: 'enum',
          required: false,
          defaultValue: 'formal',
          enumOptions: 'formal, casual',
          description: 'Reply tone'
        },
        {
          name: 'include_examples',
          type: 'boolean',
          required: false,
          defaultValue: 'true',
          enumOptions: '',
          description: ''
        },
        { name: 'count', type: 'integer', required: false, defaultValue: '3', enumOptions: '', description: '' },
        { name: 'items', type: 'array', required: false, defaultValue: 'a, b', enumOptions: '', description: '' }
      ]
    });
    const prompt = publicationInput('prompts', form);
    expect(prompt.name).toBe('Greeting');
    expect(prompt.prompt?.messages).toEqual([{ role: 'user', content: 'Hello {{name}}' }]);
    expect(prompt.prompt?.variable_schema.required).toEqual(['name']);
    expect(prompt.prompt?.variable_schema.properties).toEqual({
      name: { type: 'string' },
      tone: { type: 'enum', enum: ['formal', 'casual'], default: 'formal', description: 'Reply tone' },
      include_examples: { type: 'boolean', default: true },
      count: { type: 'integer', default: 3 },
      items: { type: 'array', default: ['a', 'b'] }
    });
    const hydrated = publicationForm({
      id,
      project_id: id,
      kind: 'prompt',
      name: 'Greeting',
      etag: id,
      revision_id: null,
      retired: false,
      draft: prompt
    });
    expect(hydrated.variables).toEqual(form.variables);
    form.toolsetRevisions = `${id},\n${id}`;
    const agent = publicationInput('agents', form);
    expect(agent.agent?.toolset_revisions).toEqual([id, id]);
    expect(agent).not.toHaveProperty('credential');
    expect(agent).not.toHaveProperty('prompt');
  });

  it('pins the exact certified revision and domain-stable alias', async () => {
    const pinned = await toolPin(server, 'lookup');
    if (!pinned.ok) throw new Error(pinned.message);
    const pin = pinned.pin;
    expect(pin).toEqual({
      server_id: id,
      revision_id: id,
      catalog_digest: 'a'.repeat(64),
      name: 'lookup',
      alias: `t_${id.replaceAll('-', '')}_${createHash('sha256').update('lookup').digest('hex').slice(0, 32)}`
    });
    const form = publicationForm();
    form.tools = [pin];
    const input = publicationInput('toolsets', form);
    input.toolset!.tools[0].name = 'changed';
    expect(form.tools[0].name).toBe('lookup');
  });

  it('refuses disabled, retired or undiscovered tools', async () => {
    for (const refused of [
      await toolPin({ ...server, enabled: false }, 'lookup'),
      await toolPin({ ...server, retired_at: '2026-10-22T00:00:00Z' }, 'lookup'),
      await toolPin(server, 'unknown')
    ]) {
      expect(refused.ok).toBe(false);
      if (!refused.ok) expect(refused.message.length).toBeGreaterThan(0);
    }
  });

  it('round trips server pricing and limits without credentials', () => {
    const form = serverPricingForm(server);
    expect(form).toEqual({
      unitPrice: '0.25',
      toolPrices: { lookup: '0.5' },
      callsPerMinute: '90',
      maxConcurrency: '3',
      perKeyCallsPerMinute: '45',
      perKeyMaxConcurrency: '2'
    });
    const result = serverPricingInput(server, form);
    if (!result.ok) throw new Error(result.message);
    const input = result.input;
    expect(input).toEqual({
      name: server.name,
      endpoint: server.endpoint,
      enabled: true,
      unit_price: '0.25',
      tool_prices: { lookup: '0.5' },
      calls_per_minute: 90,
      max_concurrency: 3,
      per_key_calls_per_minute: 45,
      per_key_max_concurrency: 2
    });
    expect(input).not.toHaveProperty('credential');
    form.toolPrices.lookup = '9';
    expect(server.tool_prices.lookup).toBe('0.5');
  });

  it('keeps unpriced, free and blank tool prices distinct', () => {
    const form = serverPricingForm({ ...server, unit_price: null, tool_prices: {} });
    expect(form.unitPrice).toBe('');
    const unpriced = serverPricingInput(server, form);
    expect(unpriced.ok && unpriced.input.unit_price).toBeNull();
    form.unitPrice = '0';
    const free = serverPricingInput(server, form);
    expect(free.ok && free.input.unit_price).toBe('0');
    form.toolPrices = { lookup: '  ' };
    const blank = serverPricingInput(server, form);
    expect(blank.ok && blank.input.tool_prices).toEqual({});
  });

  it('refuses malformed prices and limits outside installation bounds', () => {
    const base = serverPricingForm(server);
    const patches: Partial<ServerPricingForm>[] = [
      { unitPrice: '-1' },
      { unitPrice: '1e3' },
      { toolPrices: { lookup: '-0.5' } },
      { toolPrices: { absent: '1' } },
      { callsPerMinute: '0' },
      { callsPerMinute: '60001' },
      { maxConcurrency: '1025' },
      { perKeyCallsPerMinute: '1.5' },
      { perKeyMaxConcurrency: '' }
    ];
    for (const patch of patches) {
      const result = serverPricingInput(server, { ...base, ...patch });
      expect(result.ok).toBe(false);
      if (!result.ok) expect(result.message.length).toBeGreaterThan(0);
    }
  });
});

describe('pricing editor feedback', () => {
  it.each([
    ['callsPerMinute', 'Calls per minute'],
    ['maxConcurrency', 'Max concurrency'],
    ['perKeyCallsPerMinute', 'Per-key calls per minute'],
    ['perKeyMaxConcurrency', 'Per-key max concurrency']
  ] as const)('identifies the invalid %s field', (field, label) => {
    const result = pricingInput({ [field]: 'invalid' });
    expect(result.ok).toBe(false);
    if (!result.ok) expect(result.message).toContain(label);
  });
});
