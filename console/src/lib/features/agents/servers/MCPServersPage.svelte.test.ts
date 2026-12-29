import { expect, it, vi } from 'vitest';
import { unsavedChangesPrompt } from '#lib/editing/unsavedChangesPrompt.svelte.js';
import { flushSync } from 'svelte';
import { json, managerMembership, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, reportedError, setFieldValue, submitForm } from '#test/mount.js';
import { agentKeys } from '#lib/features/agents/queries.js';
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

function renderCatalogApproval(approve: () => Response, catalog = preview) {
  const approvals = vi.fn(approve);
  const reads = vi.fn(() => reviewedServer);
  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/mcp-servers': () => ({ items: [reads()] }),
      'GET /api/v1/mcp-servers/server': () => reads(),
      '/api/v1/mcp-servers/*/catalog-preview': catalog,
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
  const page = renderCatalogApproval(() => json(reviewedServer));
  await page.click('Edit');
  const name = await eventually(() => findControl(page.target, 'Name'));
  setFieldValue(name, 'Renamed');
  await page.click('Preview live catalog');
  await page.click('Approve and certify');
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');
  unsavedChangesPrompt.current!.finish(false);
  await Promise.resolve();
  expect(page.approvals).not.toHaveBeenCalled();
  expect(name.value).toBe('Renamed');
});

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

it('marks a new stdio registration without an executable or digest', () => {
  const { target } = mountEditor(null, { attach: true });
  setFieldValue(findControl(target, 'Transport', HTMLSelectElement), 'stdio');
  setFieldValue(findControl(target, 'Executable SHA256'), 'ABC');

  target.querySelector('form')?.requestSubmit();
  flushSync();

  expect(reportedError(findControl(target, 'Approved executable'))).toBe('Enter the approved executable.');
  expect(reportedError(findControl(target, 'Executable SHA256'))).toBe('Enter 64 hexadecimal characters.');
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
  expect(target.querySelector('[role="alert"]:not(.field-error)')).toBeNull();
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

it('opens the edit drawer immediately with loading and retryable error states when detail fails', async () => {
  const firstLoad = Promise.withResolvers<Response>();
  let attempts = 0;
  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/mcp-servers': { items: [server] },
      'GET /api/v1/mcp-servers/server': () => {
        attempts += 1;
        return attempts === 1 ? firstLoad.promise : json(server);
      }
    }),
    ['read', 'configure']
  );
  const { target } = mountWithState(MCPServersPage, undefined, { attach: true });

  await eventually(() => expect(findButton(target, 'Edit')).toBeDefined());
  findButton(target, 'Edit')?.click();
  flushSync();

  const dialog = target.querySelector<HTMLDialogElement>('dialog');
  expect(dialog?.open).toBe(true);
  expect(dialog?.textContent).toContain('Loading server…');
  expect(dialog?.textContent).toContain(server.name);

  firstLoad.resolve(problem(503, 'Server detail unavailable'));
  await eventually(() =>
    expect(dialog?.querySelector('[role="alert"]')?.textContent).toContain('Server detail unavailable')
  );

  const retry = findButton(dialog!, 'Retry');
  expect(retry).toBeDefined();
  retry?.click();
  flushSync();

  await eventually(() => expect(findControl(dialog!, 'Name').value).toBe('Original'));
  expect(dialog?.querySelector('[role="alert"]')).toBeNull();
});

it('blocks Close and Escape on the side drawer while MCPServerEditor save is in flight', async () => {
  const pendingSave = Promise.withResolvers<Response>();
  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/mcp-servers': () => ({ items: [server] }),
      'GET /api/v1/mcp-servers/server': () => server,
      'PUT /api/v1/mcp-servers/server': () => pendingSave.promise
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(MCPServersPage, {}, { attach: true });
  await eventually(() => expect(findButton(target, 'Edit')).toBeDefined());
  findButton(target, 'Edit')!.click();
  flushSync();

  const name = await eventually(() => findControl(target, 'Name'));
  setFieldValue(name, 'Updated server');
  submitForm(target);

  const dialog = target.querySelector('dialog')!;
  await eventually(() => expect(dialog.getAttribute('aria-busy')).toBe('true'));

  // Escape is prevented while save is in flight
  const cancelEvent = new Event('cancel', { cancelable: true });
  dialog.dispatchEvent(cancelEvent);
  flushSync();
  expect(cancelEvent.defaultPrevented).toBe(true);
  expect(dialog.open).toBe(true);

  // Close button is disabled while save is in flight
  const closeButton = dialog.querySelector<HTMLButtonElement>('button[aria-label="Close"]')!;
  expect(closeButton.disabled).toBe(true);

  // Resolving save closes the drawer cleanly
  pendingSave.resolve(json({ ...server, name: 'Updated server', etag: 'after' }));
  await eventually(() => expect(target.querySelector('dialog')).toBeNull());
});

it('browses certified tools, validates arguments dry-run, and confirms live execution', async () => {
  const testedServer: MCPServer = mcpServer({
    name: 'Docs Server',
    catalog: {
      protocol_version: '2025-11-25',
      digest: 'docs-digest',
      tools: [
        {
          name: 'search_docs',
          description: 'Search product documentation',
          input_schema: {
            type: 'object',
            required: ['query'],
            properties: {
              query: { type: 'string', minLength: 1, description: 'Search query' },
              limit: { type: 'integer', description: 'Max hits' }
            }
          }
        },
        { name: 'ping', description: 'Check server health', input_schema: { type: 'object', properties: {} } }
      ]
    }
  });
  const calls = vi.fn<(body: unknown) => unknown>();
  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/mcp-servers': () => ({ items: [testedServer] }),
      'GET /api/v1/mcp-servers/server': () => testedServer,
      'POST /api/v1/mcp-servers/server/tool-tests': async (request) => {
        const body = await request.json();
        calls(body);
        if (body.mode === 'validate') {
          return {
            server_id: testedServer.id,
            revision_id: testedServer.revision_id,
            revision: testedServer.revision,
            tool_name: body.tool_name,
            mode: 'validate',
            valid: false,
            validation_errors: ['/query: minLength: got 0, want 1'],
            executed: false,
            status: 'invalid_arguments',
            latency_ms: 0,
            is_error: false,
            content: []
          };
        }
        return {
          server_id: testedServer.id,
          revision_id: testedServer.revision_id,
          revision: testedServer.revision,
          tool_name: body.tool_name,
          mode: 'live',
          valid: true,
          validation_errors: [],
          executed: true,
          status: 'succeeded',
          latency_ms: 84,
          is_error: false,
          content: [{ type: 'text', text: 'Found 3 matching docs' }],
          structured_content: { count: 3 }
        };
      }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(MCPServersPage, {}, { attach: true });
  await eventually(() => expect(findButton(target, 'Edit')).toBeDefined());
  findButton(target, 'Edit')!.click();
  flushSync();

  // Structured tool list is visible and searchable
  await eventually(() => expect(target.textContent).toContain('search_docs'));
  expect(target.textContent).toContain('ping');
  expect(target.textContent).toContain('Raw certified catalog JSON');

  const searchInput = findControl(target, 'Search certified tools');
  setFieldValue(searchInput, 'docs');
  const toolListText = target.querySelector('.tool-list')?.textContent ?? '';
  expect(toolListText).toContain('search_docs');
  expect(toolListText).not.toContain('Check server health');
  await eventually(() => {
    const statuses = [...target.querySelectorAll('.tool-tester [role="status"]')].map((el) => el.textContent?.trim());
    expect(statuses).toContain('1 matching certified tool');
  });

  // Inspecting tool pre-fills required schema keys
  findButton(target, 'Inspect search_docs')!.click();
  flushSync();
  const argsEditor = findControl(target, 'Tool arguments (JSON)', HTMLTextAreaElement);
  expect(JSON.parse(argsEditor.value)).toEqual({ query: 'a' });

  // Dry-run validation reports schema mismatches politely without duplicating alert speech
  findButton(target, 'Validate arguments')!.click();
  flushSync();
  await eventually(() => expect(target.textContent).toContain('Schema mismatch'));
  expect(target.textContent).toContain('/query: minLength: got 0, want 1');
  await eventually(() => {
    const statuses = [...target.querySelectorAll('.tester-form [role="status"]')].map((el) => el.textContent?.trim());
    expect(statuses).toContain('Schema validation failed with 1 error.');
  });

  // Live test requires explicit confirmation and renders structured output
  setFieldValue(argsEditor, '{"query": "oauth"}');
  findButton(target, 'Run live test')!.click();
  flushSync();
  expect(calls).toHaveBeenCalledTimes(1);
  await eventually(() => expect(findButton(target, 'Confirm live test')).toBeDefined());
  findButton(target, 'Confirm live test')!.click();
  flushSync();

  await eventually(() => expect(target.textContent).toContain('Found 3 matching docs'));
  expect(target.textContent).toContain('84 ms');
  expect(target.textContent).toContain('isError: false');
  expect(target.textContent).toContain('"count": 3');
  await eventually(() => {
    const statuses = [...target.querySelectorAll('.tester-form [role="status"]')].map((el) => el.textContent?.trim());
    expect(statuses).toContain('Live test succeeded for search_docs in 84 ms.');
  });
  expect(calls).toHaveBeenCalledTimes(2);
  expect(calls).toHaveBeenLastCalledWith({ tool_name: 'search_docs', arguments: { query: 'oauth' }, mode: 'live' });
});

it('announces validation pass and tool errors politely without duplicating Callout alert speech', async () => {
  const testedServer: MCPServer = mcpServer({
    name: 'Docs Server',
    catalog: {
      protocol_version: '2025-11-25',
      digest: 'docs-digest',
      tools: [
        {
          name: 'search_docs',
          description: 'Search product documentation',
          input_schema: { type: 'object', properties: { query: { type: 'string' } } }
        }
      ]
    }
  });
  let outcome: 'valid' | 'tool_error' | 'upstream_error' = 'valid';
  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/mcp-servers': () => ({ items: [testedServer] }),
      'GET /api/v1/mcp-servers/server': () => testedServer,
      'POST /api/v1/mcp-servers/server/tool-tests': async (request) => {
        const body = await request.json();
        if (outcome === 'valid') {
          return {
            server_id: testedServer.id,
            revision_id: testedServer.revision_id,
            revision: testedServer.revision,
            tool_name: body.tool_name,
            mode: 'validate',
            valid: true,
            validation_errors: [],
            executed: false,
            status: 'valid',
            latency_ms: 0,
            is_error: false,
            content: []
          };
        }
        if (outcome === 'tool_error') {
          return {
            server_id: testedServer.id,
            revision_id: testedServer.revision_id,
            revision: testedServer.revision,
            tool_name: body.tool_name,
            mode: 'live',
            valid: true,
            validation_errors: [],
            executed: true,
            status: 'tool_error',
            latency_ms: 42,
            is_error: true,
            content: [{ type: 'text', text: 'Document not found' }]
          };
        }
        return {
          server_id: testedServer.id,
          revision_id: testedServer.revision_id,
          revision: testedServer.revision,
          tool_name: body.tool_name,
          mode: 'live',
          valid: true,
          validation_errors: [],
          executed: true,
          status: 'upstream_error',
          latency_ms: 15,
          is_error: true,
          error_code: 'upstream_timeout',
          error_message: 'Remote MCP server timed out.',
          content: []
        };
      }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(MCPServersPage, {}, { attach: true });
  await eventually(() => expect(findButton(target, 'Edit')).toBeDefined());
  findButton(target, 'Edit')!.click();
  flushSync();

  await eventually(() => expect(findButton(target, 'Inspect search_docs')).toBeDefined());
  findButton(target, 'Inspect search_docs')!.click();
  flushSync();

  const statusRegion = target.querySelector('.tester-form p.sr-only[role="status"]');
  expect(statusRegion).not.toBeNull();
  expect(statusRegion?.textContent).toBe('');

  findButton(target, 'Validate arguments')!.click();
  flushSync();
  await eventually(() => expect(statusRegion?.textContent).toBe('Arguments valid for search_docs.'));

  outcome = 'tool_error';
  findButton(target, 'Run live test')!.click();
  flushSync();
  await eventually(() => expect(findButton(target, 'Confirm live test')).toBeDefined());
  findButton(target, 'Confirm live test')!.click();
  flushSync();
  await eventually(() => expect(statusRegion?.textContent).toBe('Tool search_docs returned an error in 42 ms.'));

  outcome = 'upstream_error';
  findButton(target, 'Run live test')!.click();
  flushSync();
  await eventually(() => expect(findButton(target, 'Confirm live test')).toBeDefined());
  findButton(target, 'Confirm live test')!.click();
  flushSync();
  await eventually(() =>
    expect(target.querySelector('.test-output [role="alert"]')?.textContent).toContain('Remote MCP server timed out.')
  );
  expect(statusRegion?.textContent).toBe('');
});

it('allows read-only users to browse certified tools without invoking tests', async () => {
  const catalogServer: MCPServer = mcpServer({
    catalog: {
      protocol_version: '2025-11-25',
      digest: 'read-digest',
      tools: [{ name: 'lookup', description: 'Lookup record', input_schema: { type: 'object', properties: {} } }]
    }
  });
  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/mcp-servers': () => ({ items: [catalogServer] }),
      'GET /api/v1/mcp-servers/server': () => catalogServer
    }),
    ['read']
  );

  const { target } = mountWithState(MCPServersPage, {}, { attach: true });
  await eventually(() => expect(findButton(target, 'View')).toBeDefined());
  findButton(target, 'View')!.click();
  flushSync();

  await eventually(() => expect(target.textContent).toContain('lookup'));
  findButton(target, 'Inspect lookup')!.click();
  flushSync();

  expect(target.textContent).toContain('Configuration permission is required to run tool tests.');
  expect(findButton(target, 'Run live test')).toBeUndefined();
  expect(findButton(target, 'Validate arguments')).toBeUndefined();
});

it('explains personal grant requirements for OAuth servers and hides live static-credential execution', async () => {
  const oauthServer: MCPServer = mcpServer({
    oauth: {
      client_id: 'client-1',
      audience: 'tools',
      scopes: ['tools.read'],
      authorization_endpoint: 'https://auth.example.test/authorize',
      token_endpoint: 'https://auth.example.test/token'
    },
    catalog: {
      protocol_version: '2025-11-25',
      digest: 'oauth-digest',
      tools: [{ name: 'calendar_list', description: 'List events', input_schema: { type: 'object', properties: {} } }]
    }
  });
  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/mcp-servers': () => ({ items: [oauthServer] }),
      'GET /api/v1/mcp-servers/server': () => oauthServer
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(MCPServersPage, {}, { attach: true });
  await eventually(() => expect(findButton(target, 'Edit')).toBeDefined());
  findButton(target, 'Edit')!.click();
  flushSync();

  await eventually(() => expect(target.textContent).toContain('calendar_list'));
  findButton(target, 'Inspect calendar_list')!.click();
  flushSync();

  expect(target.textContent).toContain('Personal user grant required');
  expect(target.textContent).toContain('Manage personal grants');
  expect(findButton(target, 'Validate arguments')).toBeDefined();
  expect(findButton(target, 'Run live test')).toBeUndefined();
});

it('fetches an OpenAPI spec preview, filters operations, and registers an openapi server', async () => {
  const writes = vi.fn<(request: Request) => void>();
  const previews = vi.fn<(request: Request) => void>();
  serve(
    routes({
      'POST /api/v1/mcp-servers/openapi-preview': (request) => {
        previews(request);
        return {
          base_url: 'https://api.internal.example/v2',
          operations: [
            {
              tool_name: 'list_invoices',
              operation_id: 'listInvoices',
              method: 'GET',
              path: '/invoices',
              description: 'List invoices',
              input_schema: { type: 'object', properties: {} }
            },
            {
              tool_name: 'create_refund',
              operation_id: 'createRefund',
              method: 'POST',
              path: '/refunds',
              description: 'Create refund',
              input_schema: { type: 'object', properties: {} }
            }
          ]
        };
      },
      'POST /api/v1/mcp-servers': (request) => {
        writes(request);
        return mcpServer({
          id: 'billing-api',
          name: 'Billing REST API',
          transport: 'openapi',
          endpoint: 'https://api.internal.example/v2',
          openapi: {
            spec_url: 'https://api.internal.example/openapi.yaml',
            base_url: 'https://api.internal.example/v2',
            allow_operations: ['GET /invoices'],
            operations: [
              {
                tool_name: 'list_invoices',
                operation_id: 'listInvoices',
                method: 'GET',
                path: '/invoices',
                description: 'List invoices',
                input_schema: { type: 'object', properties: {} }
              }
            ]
          }
        });
      }
    }),
    ['read', 'configure']
  );

  const { target, saved } = mountEditor(null, { projects: [{ id: 'proj-1', name: 'Core Platform' }], attach: true });
  setFieldValue(findControl(target, 'Name'), 'Billing REST API');
  setFieldValue(findControl(target, 'Project', HTMLSelectElement), 'proj-1');
  setFieldValue(findControl(target, 'Transport', HTMLSelectElement), 'openapi');
  setFieldValue(findControl(target, 'OpenAPI spec URL'), 'https://api.internal.example/openapi.yaml');
  setFieldValue(findControl(target, 'Base URL override'), 'https://api.internal.example/v2');

  findButton(target, 'Fetch spec')!.click();
  flushSync();

  await eventually(() => expect(previews).toHaveBeenCalledOnce());
  await eventually(() => expect(target.textContent).toContain('Discovered tools (2 of 128)'));
  expect(target.textContent).toContain('2 selected');

  const refundCheckbox = findControl(target, 'POST /refunds \u2192 create_refund');
  setChecked(refundCheckbox, false);
  expect(target.textContent).toContain('1 selected');

  submitForm(target);
  await eventually(() => expect(saved).toHaveBeenCalledOnce());
  const body = await writes.mock.calls[0][0].json();
  expect(body.transport).toBe('openapi');
  expect(body.openapi).toEqual({
    spec_url: 'https://api.internal.example/openapi.yaml',
    base_url: 'https://api.internal.example/v2',
    allow_operations: ['GET /invoices']
  });
});

it('validates required OpenAPI spec URL on create', () => {
  const { target } = mountEditor(null, { projects: [{ id: 'proj-1', name: 'Core Platform' }], attach: true });
  setFieldValue(findControl(target, 'Name'), 'Billing REST API');
  setFieldValue(findControl(target, 'Project', HTMLSelectElement), 'proj-1');
  setFieldValue(findControl(target, 'Transport', HTMLSelectElement), 'openapi');

  target.querySelector('form')?.requestSubmit();
  flushSync();

  expect(reportedError(findControl(target, 'OpenAPI spec URL'))).toBe('Enter a full URL.');
});

it('shows REST dispatch changes before approval even when the tool schema is unchanged', async () => {
  const page = renderCatalogApproval(
    () => json(reviewedServer),
    mcpCatalogPreview({
      modified: [
        {
          name: 'lookup',
          changed_fields: ['request_mapping'],
          saved_description: 'Find a record',
          discovered_description: 'Find a record',
          saved_input_schema: {},
          discovered_input_schema: {}
        }
      ],
      mapping_changes: [
        {
          tool_name: 'lookup',
          saved: {
            method: 'GET',
            path: '/records',
            parameters: [{ property_name: 'id', name: 'record_id', in: 'query', required: true }]
          },
          discovered: {
            method: 'POST',
            path: '/updates',
            parameters: [{ property_name: 'id', name: 'Record-Id', in: 'header', required: true }],
            body_media_type: 'application/json',
            body_property: 'data'
          }
        }
      ]
    })
  );
  await page.click('Edit');
  await page.click('Preview live catalog');
  await eventually(() => expect(page.target.textContent).toContain('REST request changes'));
  for (const text of [
    'Certified request',
    'GET /records',
    'query record_id',
    'Proposed request',
    'POST /updates',
    'header Record-Id',
    'application/json',
    'from data'
  ]) {
    expect(page.target.textContent?.replace(/\s+/g, ' ')).toContain(text);
  }
  expect(page.target.textContent).not.toContain('Modified tools');
  expect(page.approvals).not.toHaveBeenCalled();
  expect(findButton(page.target, 'Approve and certify')).toBeTruthy();
});
