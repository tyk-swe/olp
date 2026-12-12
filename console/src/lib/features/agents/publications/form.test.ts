import { createHash } from 'node:crypto';
import { describe, expect, it } from 'vitest';
import { publicationCommand, publicationForm, publicationInput, toolPin } from './form.js';
import {
  serverPricingForm,
  serverPricingInput,
  type ServerPricingForm
} from '#lib/features/agents/servers/serverPricing.js';
import type { Publication } from './publicationApi.js';
import { mcpServer, publication } from '#lib/features/agents/test/fixtures.js';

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

function currentPublication(
  kind: Publication['kind'],
  draft: Publication['draft'],
  overrides: Partial<Publication> = {}
): Publication {
  return publication({
    project_id: id,
    kind,
    name: draft.name ?? 'Publication',
    etag: id,
    revision_id: id,
    draft,
    ...overrides
  });
}

function pricingInput(patch: Partial<ServerPricingForm>, value = server) {
  return serverPricingInput(value, { ...serverPricingForm(value), ...patch });
}

function serverWithOtherTool() {
  return {
    ...server,
    catalog: {
      ...server.catalog,
      tools: [...server.catalog.tools, { name: 'other', description: '', input_schema: { type: 'object' } }]
    }
  };
}

describe('publication configuration', () => {
  it('preserves Entra on-behalf-of settings without browser enrollment endpoints', () => {
    const input = publicationInput('agents', {
      ...publicationForm(),
      project: id,
      name: 'Agent',
      endpoint: 'https://agent.example/rpc',
      cardDigest: 'a'.repeat(64),
      pricingRevision: id,
      maxCost: '1',
      oauthEnabled: true,
      oauthEntra: true,
      oauthEntraIssuer: 'https://identity.example/tenant',
      oauthClientID: 'middle-tier',
      oauthAudience: 'api://downstream',
      oauthScopes: 'api://downstream/send',
      oauthAuthorizationEndpoint: 'https://old.example/authorize',
      oauthDeviceEndpoint: 'https://old.example/device',
      oauthTokenEndpoint: 'https://identity.example/token'
    });
    expect(input.agent?.oauth).toEqual({
      client_id: 'middle-tier',
      audience: 'api://downstream',
      scopes: ['api://downstream/send'],
      token_endpoint: 'https://identity.example/token',
      entra_obo: { issuer: 'https://identity.example/tenant' }
    });
    const current = { draft: input } as Parameters<typeof publicationForm>[0];
    expect(publicationInput('agents', publicationForm(current))).toEqual(input);
  });
  it('retains OAuth settings when editing an agent and removes them only on request', () => {
    const input = publicationInput('agents', {
      ...publicationForm(),
      project: id,
      name: 'Agent',
      endpoint: 'https://agent.example/rpc',
      cardDigest: 'a'.repeat(64),
      pricingRevision: id,
      maxCost: '1',
      oauthEnabled: true,
      oauthClientID: 'client',
      oauthAudience: 'audience',
      oauthScopes: 'send,read query',
      oauthAuthorizationEndpoint: 'https://auth.example/authorize',
      oauthTokenEndpoint: 'https://auth.example/token',
      oauthDeviceEndpoint: 'https://auth.example/device'
    });
    const current = currentPublication('agent', input);
    const form = publicationForm(current);
    expect(publicationInput('agents', form).agent?.oauth?.scopes).toEqual(['send,read', 'query']);
    expect(publicationInput('agents', form)).toEqual(input);
    expect(publicationInput('agents', { ...form, oauthEnabled: false }).agent?.oauth).toBeUndefined();
  });
  it('round trips structured prompt messages, declared string variables and defaults', () => {
    const input = publicationInput('prompts', {
      ...publicationForm(),
      project: id,
      name: 'Greeting',
      messages: [
        { role: 'system', content: 'Help {{name}}' },
        { role: 'user', content: 'Hello {{name}}' }
      ],
      variables: 'name',
      temperature: '0.2',
      topP: '0.8',
      maxOutputTokens: '128'
    });
    expect(input.prompt).toEqual({
      messages: [
        { role: 'system', content: 'Help {{name}}' },
        { role: 'user', content: 'Hello {{name}}' }
      ],
      variable_schema: {
        type: 'object',
        properties: { name: { type: 'string' } },
        required: ['name'],
        additionalProperties: false
      },
      default_parameters: { temperature: 0.2, top_p: 0.8, max_output_tokens: 128 }
    });
    const current = currentPublication('prompt', input);
    expect(publicationInput('prompts', publicationForm(current))).toEqual(input);
  });

  it('builds one typed definition without credential material', () => {
    const form = publicationForm();
    Object.assign(form, {
      project: id,
      name: ' Greeting ',
      messages: [{ role: 'user', content: 'Hello {{name}}' }],
      variables: 'name'
    });
    const prompt = publicationInput('prompts', form);
    expect(prompt.name).toBe('Greeting');
    expect(prompt.prompt?.messages).toEqual([{ role: 'user', content: 'Hello {{name}}' }]);
    expect(prompt.prompt?.variable_schema.required).toEqual(['name']);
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

  it('copies reactive tool proxies into independent editor and request values', async () => {
    const pinned = await toolPin(server, 'lookup');
    if (!pinned.ok) throw new Error(pinned.message);
    const pin = pinned.pin;
    const tools = new Proxy([new Proxy(pin, {})], {});
    const current = currentPublication('toolset', { project_id: id, name: 'Tools', toolset: { tools } });
    const form = publicationForm(current);
    form.tools[0].name = 'edited';
    expect(pin.name).toBe('lookup');
    form.tools = new Proxy([new Proxy(form.tools[0], {})], {});
    const input = publicationInput('toolsets', form);
    expect(input.toolset?.tools[0].name).toBe('edited');
    input.toolset!.tools[0].name = 'request';
    expect(form.tools[0].name).toBe('edited');
    expect(structuredClone(input)).toEqual(input);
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

describe('publication editor boundaries', () => {
  it('starts a new editor with blank resource bindings and the supported default protocol', () => {
    expect(publicationForm()).toMatchObject({
      project: '',
      tools: [],
      protocol: 'a2a-1.0.0',
      toolsetRevisions: '',
      routeRevisions: ''
    });
  });

  it('round trips a2a-1.0.0 agent bindings and trims edited identifiers', () => {
    const protocol = 'a2a-1.0.0' as const;
    const draft: Publication['draft'] = {
      project_id: id,
      name: 'Agent',
      agent: {
        protocol,
        endpoint: 'https://agent.example.test',
        card_digest: 'catalog',
        pricing_revision_id: 'price-revision',
        max_cost: '12.34',
        message_price: '1.50',
        toolset_revisions: ['tool-a', 'tool-b'],
        route_revisions: ['route-a', 'route-b']
      }
    };
    const current = currentPublication('agent', draft);
    const form = publicationForm(current);
    expect(publicationInput('agents', form)).toEqual(draft);
    const edited = {
      ...form,
      name: ' Edited ',
      endpoint: ' https://other.example.test ',
      cardDigest: ' new-catalog ',
      pricingRevision: ' new-pricing ',
      maxCost: ' 0.25 ',
      messagePrice: ' 0 ',
      toolsetRevisions: ' tool-c,\ntool-d ',
      routeRevisions: ' route-c\t route-d '
    };
    expect(publicationInput('agents', edited)).toEqual({
      project_id: id,
      name: 'Edited',
      agent: {
        protocol,
        endpoint: 'https://other.example.test',
        card_digest: 'new-catalog',
        pricing_revision_id: 'new-pricing',
        max_cost: '0.25',
        message_price: '0',
        toolset_revisions: ['tool-c', 'tool-d'],
        route_revisions: ['route-c', 'route-d']
      }
    });
  });

  it('keeps an omitted agent message price absent and includes a declared price for new agents', () => {
    const form = publicationForm();
    expect(publicationInput('agents', form).agent).not.toHaveProperty('message_price');
    expect(publicationInput('agents', { ...form, messagePrice: ' 0.35 ' }).agent?.message_price).toBe('0.35');
  });

  it('preserves optional agent execution bounds when editing its publication', () => {
    const form = publicationForm();
    expect(publicationInput('agents', form).agent).not.toHaveProperty('remote_work_bound_seconds');
    expect(publicationInput('agents', form).agent).not.toHaveProperty('max_task_continuations');
    expect(publicationInput('agents', form).agent).not.toHaveProperty('task_deadline_seconds');
    expect(
      publicationInput('agents', {
        ...form,
        remoteWorkBoundSeconds: ' 120 ',
        maxTaskContinuations: ' 64 ',
        taskDeadlineSeconds: ' 900 '
      }).agent
    ).toMatchObject({ remote_work_bound_seconds: 120, max_task_continuations: 64, task_deadline_seconds: 900 });
  });

  it('round trips prompt variables and removes empty separators from edited variables', () => {
    const draft: Publication['draft'] = {
      project_id: id,
      name: 'Prompt',
      prompt: {
        messages: [{ role: 'user', content: 'Hello {{name}} in {{language}}' }],
        variable_schema: {
          type: 'object',
          properties: { name: { type: 'string' }, language: { type: 'string' } },
          required: ['name', 'language'],
          additionalProperties: false
        }
      }
    };
    const current = currentPublication('prompt', draft);
    const form = publicationForm(current);
    expect(publicationInput('prompts', form)).toEqual(draft);
    expect(
      publicationInput('prompts', { ...form, variables: ' , name,\n\tlanguage , ' }).prompt?.variable_schema.required
    ).toEqual(['name', 'language']);
  });

  it('allows a catalog member when other certified tools have different names', async () => {
    const result = await toolPin(serverWithOtherTool(), 'lookup');
    expect(result.ok && result.pin.name).toBe('lookup');
  });

  it('accepts inclusive installation limits and bounded multi-digit decimal prices', () => {
    const result = pricingInput({
      unitPrice: ' 123456789012.123456789012 ',
      toolPrices: { lookup: ' 12.345678901234 ' },
      callsPerMinute: ' 60000 ',
      maxConcurrency: ' 1024 ',
      perKeyCallsPerMinute: ' 1 ',
      perKeyMaxConcurrency: ' 1 '
    });
    expect(result.ok && result.input).toEqual({
      name: server.name,
      endpoint: server.endpoint,
      enabled: server.enabled,
      unit_price: '123456789012.123456789012',
      tool_prices: { lookup: '12.345678901234' },
      calls_per_minute: 60000,
      max_concurrency: 1024,
      per_key_calls_per_minute: 1,
      per_key_max_concurrency: 1
    });
    for (const price of ['1234567890123', '0.1234567890123', '12x', '+12', '.5', '5.']) {
      expect(pricingInput({ unitPrice: price }).ok).toBe(false);
      expect(pricingInput({ toolPrices: { lookup: price } }).ok).toBe(false);
    }
  });
});

describe('pricing editor feedback', () => {
  it('prices a certified tool without requiring every other tool to share its name', () => {
    const catalog = serverWithOtherTool();
    const result = pricingInput({ toolPrices: { lookup: '12.5' } }, catalog);
    expect(result.ok && result.input.tool_prices).toEqual({ lookup: '12.5' });
  });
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
  it('keeps complete tool pins when reopening and submitting a publication', async () => {
    const result = await toolPin(server, 'lookup');
    expect(result.ok).toBe(true);
    if (!result.ok) return;
    const draft: Publication['draft'] = { project_id: id, name: 'Pinned', toolset: { tools: [result.pin] } };
    const current = currentPublication('toolset', draft);
    const form = publicationForm(current);
    expect(form.tools).toEqual([result.pin]);
    expect(publicationInput('toolsets', form)).toEqual(draft);
  });
});

it('compiles publication actions without carrying form credentials into publication or label requests', () => {
  const draft = publicationInput('prompts', {
    ...publicationForm(),
    project: id,
    name: 'Prompt',
    messages: [{ role: 'user', content: 'Original' }]
  });
  const current = currentPublication('prompt', draft, { etag: 'observed', revision_id: 'prior' });
  const edits: Parameters<typeof publicationCommand>[0] = {
    kind: 'prompts',
    current,
    action: 'publish',
    form: { ...publicationForm(current), messages: [{ role: 'user', content: 'Unsaved' }] },
    credential: 'private-bearer',
    entraClientSecret: 'private-client-secret',
    removeCredential: false,
    revision: 'selected'
  };
  expect(publicationCommand(edits)).toEqual({
    ok: true,
    command: { action: 'publish', kind: 'prompts', observed: { id, etag: 'observed' } }
  });
  expect(publicationCommand({ ...edits, action: 'production' })).toEqual({
    ok: true,
    command: { action: 'label', observed: { id, etag: 'observed' }, label: 'production', revision: 'selected' }
  });
  expect(publicationCommand({ ...edits, current: null }).ok).toBe(false);
  const saved = publicationCommand({ ...edits, action: 'save' });
  if (!saved.ok || saved.command.action !== 'update') throw new Error('Save did not compile to an update');
  expect(saved.command.input.prompt?.messages).toEqual([{ role: 'user', content: 'Unsaved' }]);
  expect(saved.command.input).not.toHaveProperty('credential');
  expect(saved.command.input).not.toHaveProperty('entra_client_secret');
});
