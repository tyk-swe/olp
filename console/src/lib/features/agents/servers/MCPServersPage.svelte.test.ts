import { expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import type { ManagementOperation } from '#lib/management/requirements.js';
import { json, managerMembership, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, reportedError, setFieldValue, submitForm } from '#test/mount.js';
import { agentKeys } from '#lib/features/agents/agentKeys.js';
import type { MCPServer } from './serverApi.js';
import { mcpCatalogPreview, mcpServer } from '#lib/features/agents/test/fixtures.js';
import MCPServerEditor from './MCPServerEditor.svelte';
import MCPServersPage from './MCPServersPage.svelte';

const server = mcpServer();

const reviewedServer = mcpServer({
  name: 'Tools',
  etag: 'reviewed',
  revision_id: 'revision-1',
  certified_at: '2026-10-22T00:00:00Z',
  catalog: { protocol_version: '2025-11-25', digest: 'saved', tools: [] }
});

const preview = mcpCatalogPreview({ added: [{ name: 'search', description: 'Search', input_schema: {} }] });

function renderCatalogApproval(approve: () => Response) {
  const approvals = vi.fn(approve);
  const reads = vi.fn(() => reviewedServer);
  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/mcp-servers': () => ({ items: [reads()] }),
      'GET /api/v1/mcp-servers/server': () => reads(),
      '/api/v1/mcp-servers/*/catalog-preview': preview,
      '/api/v1/mcp-servers/*/catalog-approval': () => approvals()
    }),
    ['configure']
  );
  const { target } = mountWithState(MCPServersPage);
  const click = async (name: string) => {
    const button = await eventually(() => {
      const found = findButton(target, name);
      if (!found) throw new Error(`Missing button ${name}`);
      return found;
    });
    button.click();
    flushSync();
  };
  return { target, click, approvals, reads };
}

function setChecked(control: HTMLInputElement, checked: boolean) {
  control.checked = checked;
  control.dispatchEvent(new Event('change', { bubbles: true }));
  flushSync();
}

function serveEditor(reply: (request: Request) => unknown) {
  serve(routes({ 'POST /api/v1/mcp-servers': reply, 'PUT /api/v1/mcp-servers/server': reply }), ['read', 'configure']);
}

function mountEditor(
  current: MCPServer | null,
  options: { projects?: { id: string; name: string }[]; attach?: boolean } = {}
) {
  const saved = vi.fn();
  const { target } = mountWithState(
    MCPServerEditor,
    { current, projects: options.projects ?? [], onsaved: saved },
    { attach: options.attach }
  );
  return { target, saved };
}

function mountServers(operations: ManagementOperation[]) {
  serve(
    routes({ ...managerMembership, '/api/v1/mcp-servers': { items: [server] }, '/api/v1/mcp-servers/*': server }),
    operations
  );
  const { target } = mountWithState(MCPServersPage);
  const button = (name: string) => findButton(target, name);
  return { target, button };
}

it('keeps a refused approval visible after the server reloads', async () => {
  const page = renderCatalogApproval(() => {
    page.reads.mockReturnValue({ ...reviewedServer, etag: 'edited' });
    return problem(
      412,
      'The MCP server changed. Preview the live catalog again.',
      'https://openllmproxy.dev/problems/etag_mismatch'
    );
  });
  await page.click('Edit');
  await page.click('Preview live catalog');
  await page.click('Approve and certify');
  await eventually(() => expect(page.reads).toHaveBeenCalledTimes(4));
  await eventually(() =>
    expect(page.target.textContent).toContain('The MCP server changed. Preview the live catalog again.')
  );
  expect(page.target.textContent).not.toContain('Approve and certify');
});

it('asks before approval discards unsaved server edits', async () => {
  const confirm = vi.fn(() => false);
  vi.stubGlobal('confirm', confirm);
  const page = renderCatalogApproval(() => json(reviewedServer));
  await page.click('Edit');
  const name = await eventually(() => findControl(page.target, 'Name'));
  setFieldValue(name, 'Renamed');
  await page.click('Preview live catalog');
  await page.click('Approve and certify');
  expect(confirm).toHaveBeenCalledWith('Discard unsaved changes?');
  expect(page.approvals).not.toHaveBeenCalled();
  expect(name.value).toBe('Renamed');
});

it.each(['streamable_http', 'stdio'])(
  'registers a first %s MCP server with transport-specific configuration and free pricing',
  async (transport) => {
    const writes = vi.fn();
    serveEditor(async (request) => {
      writes(await request.json());
      return {
        ...server,
        transport,
        endpoint: transport === 'stdio' ? '' : server.endpoint,
        stdio: transport === 'stdio' ? { executable: 'tools', digest: 'a'.repeat(64) } : null,
        etag: 'certified',
        has_credential: transport !== 'stdio'
      };
    });
    const { target, saved } = mountEditor(null, { projects: [{ id: 'project', name: 'Project' }] });
    const fill = (label: string, value: string, select = false) =>
      setFieldValue(select ? findControl(target, label, HTMLSelectElement) : findControl(target, label), value);
    fill('Name', 'Tools');
    fill('Project', 'project', true);
    fill('Endpoint', 'https://tools.example.test/mcp');
    fill('Bearer credential', 'test-secret');
    fill('Price per call', '0');
    if (transport === 'stdio') {
      for (const label of ['Require individual grants', 'Enable delegation'])
        setChecked(findControl(target, label), true);
      fill('Entra client secret', 'test-client-secret');
      setFieldValue(findControl(target, 'PKCS8 Ed25519 private key', HTMLTextAreaElement), 'test-signing-key');
      fill('Transport', transport, true);
      fill('Approved executable', 'tools');
      fill('Executable SHA256', 'a'.repeat(64));
    }
    submitForm(target);
    await eventually(() => expect(saved).toHaveBeenCalled());
    expect(writes).toHaveBeenCalledWith(
      expect.objectContaining({
        name: 'Tools',
        project_id: 'project',
        transport,
        ...(transport === 'stdio'
          ? { stdio: { executable: 'tools', digest: 'a'.repeat(64) } }
          : { credential: 'test-secret' }),
        unit_price: '0'
      })
    );
    if (transport === 'stdio') {
      for (const field of [
        'endpoint',
        'credential',
        'oauth',
        'delegation',
        'delegation_private_key',
        'entra_client_secret'
      ]) {
        expect(writes.mock.calls[0][0]).not.toHaveProperty(field);
      }
      expect(target.querySelector('form')?.checkValidity()).toBe(true);
    }
    expect(
      [...target.querySelectorAll('input[type=password]')].every((input) => (input as HTMLInputElement).value === '')
    ).toBe(true);
  }
);

it.each(['OAuth', 'Entra', 'delegation'] as const)('omits secrets after disabling %s authentication', async (mode) => {
  const current: MCPServer = {
    ...server,
    oauth: {
      client_id: 'client',
      audience: 'tools',
      scopes: ['tools.read'],
      authorization_endpoint: 'https://auth.example.test/authorize',
      token_endpoint: 'https://auth.example.test/token',
      ...(mode !== 'delegation' ? { entra_obo: { issuer: 'https://auth.example.test' } } : {})
    },
    delegation: mode === 'delegation' ? { issuer: 'https://proxy.example.test', audience: 'tools' } : null
  };
  const writes = vi.fn<(request: Request) => void>();
  serveEditor((request) => {
    writes(request);
    return { ...current, etag: 'saved' };
  });
  const { target, saved } = mountEditor(current);
  const secret = target.querySelector<HTMLInputElement | HTMLTextAreaElement>(
    mode === 'delegation' ? 'textarea' : 'fieldset input[type=password]'
  );
  expect(secret).not.toBeNull();
  if (!secret) return;
  setFieldValue(secret, 'test-secret');
  const label =
    mode === 'delegation'
      ? 'Enable delegation'
      : mode === 'Entra'
        ? 'Entra delegated issuer'
        : 'Require individual grants';
  const control = findControl(target, label);
  if (mode === 'Entra') {
    setFieldValue(control, '');
  } else {
    setChecked(control, false);
  }
  submitForm(target);
  await eventually(() => expect(saved).toHaveBeenCalledOnce());
  const body = await writes.mock.calls[0][0].json();
  expect(body).not.toHaveProperty(mode === 'delegation' ? 'delegation_private_key' : 'entra_client_secret');
  if (mode === 'Entra') {
    expect(body.oauth).toHaveProperty('client_id', current.oauth?.client_id);
    expect(body.oauth).not.toHaveProperty('entra_obo');
    return;
  }
  expect(body).toHaveProperty(mode === 'delegation' ? 'delegation' : 'oauth', null);
});

it.each(['save', 'conflict', 'retire'] as const)(
  'keeps the selected server consistent during %s',
  async (operation) => {
    const retired = vi.fn();
    const writes = vi.fn<(request: Request) => void>();
    const load = vi.fn(() => json(server));
    const selected = () =>
      retired.mock.calls.length ? { ...server, retired_at: '2026-01-01T00:00:00Z', etag: 'retired' } : server;
    serve(
      routes({
        ...managerMembership,
        'DELETE /api/v1/mcp-servers/server': () => retired(),
        'PUT /api/v1/mcp-servers/server': (request) => {
          writes(request);
          return problem(412, 'Changed elsewhere', 'https://openllmproxy.dev/problems/etag_mismatch');
        },
        'GET /api/v1/mcp-servers': () => ({ items: [selected()] }),
        'GET /api/v1/mcp-servers/server': () => (retired.mock.calls.length ? selected() : load())
      }),
      ['read', 'configure']
    );
    const { target, client } = mountWithState(MCPServersPage);
    const button = (name: string) => findButton(target, name);
    await eventually(() => expect(button('Edit')).toBeDefined());
    button('Edit')?.click();
    await eventually(() => expect(findControl(target, 'Name').value).toBe('Original'));
    if (operation === 'retire') {
      button('Retire server')?.click();
      flushSync();
      button('Confirm retire server')?.click();
      await eventually(() => expect(target.textContent).toContain('Retired'));
      await eventually(() => expect(target.querySelector('form')).toBeNull());
      return;
    }
    const name = findControl(target, 'Name');
    setFieldValue(name, 'My draft');
    load.mockImplementation(() => json({ ...server, name: 'Other operator', etag: 'remote' }));
    if (operation === 'save') {
      await client.invalidateQueries({ queryKey: agentKeys.server(server.id) });
    }
    flushSync();
    expect(findControl(target, 'Name').value).toBe('My draft');
    submitForm(target);
    await eventually(() => expect(writes).toHaveBeenCalledOnce());
    expect(writes.mock.calls[0][0].headers.get('If-Match')).toBe('"before"');
    await eventually(() => expect(target.textContent).toContain('Changed elsewhere'));
    await eventually(() => expect(button('Reload')?.disabled).toBe(false));
    expect(findControl(target, 'Name').value).toBe('My draft');
    button('Reload')?.click();
    flushSync();
    expect(findControl(target, 'Name').value).toBe('Other operator');
  }
);

it('marks every invalid field and sends nothing until they are fixed', async () => {
  const writes = vi.fn<(body: unknown) => void>();
  serveEditor(async (request) => {
    writes(await request.json());
    return server;
  });
  const { target, saved } = mountEditor(null, { projects: [{ id: 'project', name: 'Project' }], attach: true });
  const checkboxes = () => [...target.querySelectorAll<HTMLInputElement>('fieldset input[type=checkbox]')];
  for (const checkbox of checkboxes()) checkbox.click();
  flushSync();
  const invalid = [
    ['Name', '   ', 'Enter a name.'],
    ['Endpoint', 'tools', 'Enter a full URL.'],
    ['Price per call', 'free', 'Use a non-negative decimal unit price, 0 for free, or blank for unpriced.'],
    ['Calls per minute', '0', 'Calls per minute must be a whole number from 1 to 60000.'],
    ['Concurrent calls', '2000', 'Max concurrency must be a whole number from 1 to 1024.'],
    ['Calls per minute per key', '', 'Per-key calls per minute must be a whole number from 1 to 60000.'],
    ['Concurrent calls per key', '1.5', 'Per-key max concurrency must be a whole number from 1 to 1024.'],
    ['Client ID', '', 'Enter the client ID.'],
    ['Audience', '', 'Enter the audience.'],
    ['Scopes separated by spaces', '  ', 'Enter at least one scope.'],
    ['Authorization endpoint', 'authorize', 'Enter a full URL.'],
    ['Token endpoint', '', 'Enter a full URL.'],
    ['Device authorization endpoint', 'device', 'Enter a full URL.'],
    ['Issuer', '', 'Enter a full URL.']
  ] as const;
  for (const [label, value] of invalid) setFieldValue(findControl(target, label), value);

  target.querySelector('form')?.requestSubmit();

  await eventually(() => expect(document.activeElement).toBe(findControl(target, 'Name')));
  for (const [label, , message] of invalid) expect(reportedError(findControl(target, label))).toBe(message);
  const project = findControl(target, 'Project', HTMLSelectElement);
  expect(reportedError(project)).toBe('Choose a project.');
  expect(writes).not.toHaveBeenCalled();

  for (const checkbox of checkboxes()) checkbox.click();
  flushSync();
  setFieldValue(project, 'project');
  for (const [label, value] of [
    ['Name', 'Tools'],
    ['Endpoint', 'https://tools.example.test/mcp'],
    ['Price per call', ' 0.5 '],
    ['Calls per minute', '30'],
    ['Concurrent calls', '4'],
    ['Calls per minute per key', '10'],
    ['Concurrent calls per key', '2']
  ])
    setFieldValue(findControl(target, label), value);
  target.querySelector('form')?.requestSubmit();

  await eventually(() => expect(saved).toHaveBeenCalledOnce());
  expect(writes).toHaveBeenCalledOnce();
  expect(writes.mock.calls[0][0]).toMatchObject({
    unit_price: '0.5',
    calls_per_minute: 30,
    max_concurrency: 4,
    per_key_calls_per_minute: 10,
    per_key_max_concurrency: 2
  });
});

it('marks a new stdio registration without an executable or digest', () => {
  const { target } = mountEditor(null, { attach: true });
  setFieldValue(findControl(target, 'Transport', HTMLSelectElement), 'stdio');
  setFieldValue(findControl(target, 'Executable SHA256'), 'ABC');

  target.querySelector('form')?.requestSubmit();
  flushSync();

  expect(reportedError(findControl(target, 'Approved executable'))).toBe('Enter the approved executable.');
  expect(reportedError(findControl(target, 'Executable SHA256'))).toBe('Enter 64 lowercase hexadecimal characters.');
});

it('marks the certified tool whose price is not a decimal', () => {
  const tools = ['search', 'fetch'].map((name) => ({ name, description: name, input_schema: {} }));
  const { target } = mountEditor({ ...server, catalog: { ...server.catalog, tools } }, { attach: true });
  setFieldValue(findControl(target, 'fetch price'), '1,5');

  target.querySelector('form')?.requestSubmit();
  flushSync();

  expect(reportedError(findControl(target, 'fetch price'))).toBe('Use a non-negative decimal price for fetch.');
  expect(reportedError(findControl(target, 'search price'))).toBeUndefined();
});

it.each([
  ['endpoint', 'Endpoint'],
  ['credential', 'Bearer credential'],
  ['per_key_max_concurrency', 'Concurrent calls per key'],
  ['oauth.entra_obo.issuer', 'Entra delegated issuer'],
  ['entra_client_secret', 'Entra client secret']
])('shows a save refused for %s on its field', async (field, label) => {
  serveEditor(() =>
    json(
      {
        type: 'https://openllmproxy.dev/problems/validation_failed',
        title: 'Validation failed',
        detail: 'Fix the field.',
        status: 422,
        errors: { [field]: [{ code: 'invalid', message: 'Not allowed.' }] }
      },
      422
    )
  );
  const { target } = mountEditor(
    {
      ...server,
      oauth: {
        client_id: 'client',
        audience: 'tools',
        scopes: ['tools.read'],
        token_endpoint: 'https://auth.example.test/token'
      }
    },
    { attach: true }
  );

  target.querySelector('form')?.requestSubmit();

  await eventually(() => expect(document.activeElement).toBe(findControl(target, label)));
  expect(reportedError(findControl(target, label))).toBe('Not allowed.');
  expect(target.querySelector('[role=alert]')).toBeNull();
});

it('allows a new bearer credential after removing the previous one without leaving the editor', async () => {
  const writes = vi.fn<(request: Request) => void>();
  serveEditor((request) => {
    writes(request);
    return { ...server, etag: 'without-credential' };
  });
  const { target, saved } = mountEditor({ ...server, has_credential: true });
  setChecked(findControl(target, 'Remove stored bearer credential'), true);
  submitForm(target);
  await eventually(() => expect(saved).toHaveBeenCalledOnce());
  expect(await writes.mock.calls[0][0].json()).toHaveProperty('credential', null);
  const credential = target.querySelector<HTMLInputElement>('input[type=password]');
  expect(credential?.disabled).toBe(false);
  if (!credential) return;
  setFieldValue(credential, 'replacement');
  submitForm(target);
  await eventually(() => expect(saved).toHaveBeenCalledTimes(2));
  expect(await writes.mock.calls[1][0].json()).toHaveProperty('credential', 'replacement');
  expect(writes.mock.calls[1][0].headers.get('If-Match')).toBe('"without-credential"');
});

it('offers read-only members inspection but no server create or edit controls', async () => {
  const { target, button } = mountServers(['read']);
  await eventually(() => expect(button('View')).toBeDefined());

  expect(button('New server')).toBeUndefined();
  expect(button('Edit')).toBeUndefined();
  expect(target.querySelector('form')).toBeNull();
});

it('offers projects that loaded before the new server form opened', async () => {
  serve(routes({ ...managerMembership, 'GET /api/v1/projects': problem(403, 'Forbidden') }), ['read', 'configure']);
  const { target, client } = mountWithState(MCPServersPage);
  await eventually(() => {
    expect(target.textContent).toContain('No MCP servers yet');
    expect(client.isFetching()).toBe(0);
  });

  findButton(target, 'New server')?.click();
  flushSync();

  await eventually(() =>
    expect([...target.querySelectorAll('option')].map((option) => option.textContent?.trim())).toContain('Project')
  );
});

it('keeps an edited server draft when the operator declines to discard it', async () => {
  const decline = vi.fn(() => false);
  vi.stubGlobal('confirm', decline);
  const { target, button } = mountServers(['read', 'configure']);
  await eventually(() => expect(button('Edit')).toBeDefined());
  button('Edit')?.click();
  await eventually(() => expect(findControl(target, 'Name').value).toBe('Original'));
  const name = () => findControl(target, 'Name');
  setFieldValue(name(), 'My draft');

  target.querySelector<HTMLButtonElement>('dialog [aria-label="Close"]')?.click();
  flushSync();

  expect(decline).toHaveBeenCalledOnce();
  expect(name().value).toBe('My draft');
});
