import type { beforeNavigate } from '$app/navigation';
import { flushSync, onDestroy } from 'svelte';
import { SvelteURL } from 'svelte/reactivity';
import { afterEach, expect, it, vi } from 'vitest';
import { unsavedChangesPrompt } from '#lib/editing/unsavedChangesPrompt.svelte.js';
import { json, managerMembership, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, reportedError, setFieldValue, submitForm } from '#test/mount.js';
import { agentKeys } from '#lib/features/agents/queries.js';
import type { MCPServer } from './serverApi.js';
import { mcpCatalogPreview, mcpServer } from '#lib/features/agents/test/fixtures.js';
import MCPExecutables from './MCPExecutables.svelte';
import MCPServerDetailPage from './MCPServerDetailPage.svelte';
import MCPServerEditor from './MCPServerEditor.svelte';
import MCPServersPage from './MCPServersPage.svelte';

const baseUrl = 'http://localhost/mcp-servers/server';

type BeforeNavigate = Parameters<Parameters<typeof beforeNavigate>[0]>[0];

const nav = vi.hoisted(() => ({ guards: new Set<(event: BeforeNavigate) => void>() }));

const currentUrl = new SvelteURL(baseUrl);

vi.mock('$app/state', () => ({
  page: {
    get url() {
      return currentUrl;
    }
  }
}));

vi.mock('$app/navigation', () => ({
  goto: vi.fn(async (destination: string | URL) => {
    currentUrl.href = new URL(String(destination), baseUrl).href;
    flushSync();
  }),
  beforeNavigate: (guard: (event: BeforeNavigate) => void) => {
    nav.guards.add(guard);
    onDestroy(() => nav.guards.delete(guard));
  }
}));

vi.mock('$app/paths', () => ({ resolve: (path: string) => (path.startsWith('/') ? path : `/${path}`) }));

afterEach(() => {
  unsavedChangesPrompt.current?.finish(false);
  nav.guards.clear();
  currentUrl.href = baseUrl;
});

function navigateTo(destination: string): boolean {
  let cancelled = false;
  const from = new URL(currentUrl.href);
  const to = new URL(destination, baseUrl);
  const event = {
    type: 'link',
    shallow: false,
    from: { url: from },
    to: { url: to },
    cancel: () => {
      cancelled = true;
    }
  } as unknown as BeforeNavigate;
  for (const guard of [...nav.guards]) guard(event);
  if (!cancelled) {
    currentUrl.href = to.href;
    flushSync();
  }
  return cancelled;
}

const server = mcpServer();

const reviewedServer = mcpServer({
  name: 'Tools',
  etag: 'reviewed',
  revision_id: 'revision-1',
  certified_at: '2026-10-22T00:00:00Z',
  catalog: { protocol_version: '2025-11-25', digest: 'saved', tools: [] }
});

const preview = mcpCatalogPreview({ added: [{ name: 'search', description: 'Search', input_schema: {} }] });

function renderCatalogApproval(approve: () => Response | Promise<Response>, previewReply: unknown = preview) {
  const approvals = vi.fn(approve);
  const reads = vi.fn(() => reviewedServer);
  currentUrl.href = `${baseUrl}?tab=catalog`;
  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/mcp-servers': () => ({ items: [reads()] }),
      'GET /api/v1/mcp-servers/server': () => reads(),
      '/api/v1/mcp-servers/*/catalog-preview': () =>
        typeof previewReply === 'function' ? previewReply() : previewReply,
      '/api/v1/mcp-servers/*/catalog-approval': () => approvals()
    }),
    ['configure']
  );
  const { target } = mountWithState(MCPServerDetailPage, { serverId: reviewedServer.id }, { attach: true });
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

it('links Edit and View row actions to the dedicated server detail page', async () => {
  serve(routes({ ...managerMembership, 'GET /api/v1/mcp-servers': () => ({ items: [server] }) }), [
    'read',
    'configure'
  ]);
  const { target } = mountWithState(MCPServersPage);
  await eventually(() => {
    const link = target.querySelector<HTMLAnchorElement>('a[href="/mcp-servers/server"]');
    expect(link).not.toBeNull();
    expect(link?.textContent).toContain('Edit');
  });

  serve(routes({ ...managerMembership, 'GET /api/v1/mcp-servers': () => ({ items: [server] }) }), ['read']);
  const readonlyView = mountWithState(MCPServersPage);
  await eventually(() => {
    const link = readonlyView.target.querySelector<HTMLAnchorElement>('a[href="/mcp-servers/server"]');
    expect(link).not.toBeNull();
    expect(link?.textContent).toContain('View');
  });
});

it('opens the server detail page directly on Configuration without stacking tool tester or catalog review', async () => {
  serve(routes({ ...managerMembership, 'GET /api/v1/mcp-servers/server': () => server }), ['read', 'configure']);
  const { target } = mountWithState(MCPServerDetailPage, { serverId: server.id }, { attach: true });
  await eventually(() => expect(findControl(target, 'Name').value).toBe('Original'));

  const tabLinks = [...target.querySelectorAll<HTMLAnchorElement>('nav[aria-label="Server sections"] a')];
  expect(tabLinks.map((a) => a.textContent?.trim())).toEqual([
    'Configuration',
    'Certified tools',
    'Live catalog',
    'Connect'
  ]);
  expect(target.textContent).not.toContain('Live catalog review');
  expect(target.textContent).not.toContain('Raw certified catalog JSON');
});

it('hides Live catalog tab for stdio servers, retired servers, and read-only roles', async () => {
  const stdioServer = mcpServer({
    transport: 'stdio',
    endpoint: undefined,
    stdio: { executable: 'local-mcp', digest: 'a'.repeat(64) }
  });
  serve(routes({ ...managerMembership, 'GET /api/v1/mcp-servers/server': () => stdioServer }), ['read', 'configure']);
  const stdioView = mountWithState(MCPServerDetailPage, { serverId: stdioServer.id });
  await eventually(() => expect(findControl(stdioView.target, 'Name').value).toBe('Original'));
  expect(
    [...stdioView.target.querySelectorAll('nav[aria-label="Server sections"] a')].map((a) => a.textContent?.trim())
  ).toEqual(['Configuration', 'Certified tools', 'Connect']);

  const retiredServer = mcpServer({ retired_at: '2026-01-02T00:00:00Z' });
  serve(routes({ ...managerMembership, 'GET /api/v1/mcp-servers/server': () => retiredServer }), ['read', 'configure']);
  const retiredView = mountWithState(MCPServerDetailPage, { serverId: retiredServer.id });
  await eventually(() => expect(retiredView.target.textContent).toContain('Server retired'));
  expect(retiredView.target.querySelector('form')).toBeNull();
  expect(
    [...retiredView.target.querySelectorAll('nav[aria-label="Server sections"] a')].map((a) => a.textContent?.trim())
  ).toEqual(['Configuration', 'Certified tools']);

  serve(routes({ ...managerMembership, 'GET /api/v1/mcp-servers/server': () => server }), ['read']);
  const readOnlyView = mountWithState(MCPServerDetailPage, { serverId: server.id });
  await eventually(() => expect(readOnlyView.target.textContent).toContain('Read-only access'));
  expect(readOnlyView.target.querySelector('form')).toBeNull();
  expect(
    [...readOnlyView.target.querySelectorAll('nav[aria-label="Server sections"] a')].map((a) => a.textContent?.trim())
  ).toEqual(['Configuration', 'Certified tools', 'Connect']);
});

it('keeps a refused approval visible after the server reloads', async () => {
  const page = renderCatalogApproval(() => {
    page.reads.mockReturnValue({ ...reviewedServer, etag: 'edited' });
    return problem(
      412,
      'The MCP server changed. Preview the live catalog again.',
      'https://openllmproxy.dev/problems/etag_mismatch'
    );
  });
  await page.click('Preview live catalog');
  await page.click('Approve and certify');
  await eventually(() => expect(page.reads).toHaveBeenCalledTimes(2));
  await eventually(() =>
    expect(page.target.textContent).toContain('The MCP server changed. Preview the live catalog again.')
  );
  expect(page.target.textContent).not.toContain('Approve and certify');
});

it('guards tab switches when Configuration has unsaved edits', async () => {
  serve(routes({ ...managerMembership, 'GET /api/v1/mcp-servers/server': () => server }), ['read', 'configure']);
  const { target } = mountWithState(MCPServerDetailPage, { serverId: server.id }, { attach: true });
  const name = await eventually(() => findControl(target, 'Name'));
  expect(findButton(target, 'Retire server')?.disabled).toBe(false);
  setFieldValue(name, 'Renamed');
  expect(findButton(target, 'Retire server')?.disabled).toBe(true);

  const cancelled = navigateTo(`${baseUrl}?tab=tools`);
  expect(cancelled).toBe(true);
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');
  unsavedChangesPrompt.current!.finish(false);
  await Promise.resolve();
  expect(currentUrl.searchParams.get('tab')).toBeNull();
  expect(name.value).toBe('Renamed');
});

it('guards tab switches while a Live catalog preview request is in flight', async () => {
  const pendingPreview = Promise.withResolvers<Response>();
  const page = renderCatalogApproval(
    () => json(reviewedServer),
    () => pendingPreview.promise
  );
  await page.click('Preview live catalog');

  const cancelled = navigateTo(baseUrl);
  expect(cancelled).toBe(true);
  expect(unsavedChangesPrompt.current?.title).toBe('Leave while catalog request is running?');
  unsavedChangesPrompt.current!.finish(false);
  await Promise.resolve();

  pendingPreview.resolve(json(preview));
  await eventually(() => expect(page.target.textContent).toContain('Approve and certify'));
});

it('guards tab switches while a Certified tools test request is in flight', async () => {
  const pendingTest = Promise.withResolvers<Response>();
  const testedServer = mcpServer({
    catalog: {
      protocol_version: '2025-11-25',
      digest: 'docs-digest',
      tools: [{ name: 'ping', description: 'Check health', input_schema: { type: 'object', properties: {} } }]
    }
  });
  currentUrl.href = `${baseUrl}?tab=tools`;
  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/mcp-servers/server': () => testedServer,
      'POST /api/v1/mcp-servers/server/tool-tests': () => pendingTest.promise
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(MCPServerDetailPage, { serverId: testedServer.id }, { attach: true });
  await eventually(() => expect(findButton(target, 'Inspect ping')).toBeDefined());
  findButton(target, 'Inspect ping')!.click();
  flushSync();
  findButton(target, 'Validate arguments')!.click();
  flushSync();

  const cancelled = navigateTo(baseUrl);
  expect(cancelled).toBe(true);
  expect(unsavedChangesPrompt.current?.title).toBe('Leave while tool test is running?');
  unsavedChangesPrompt.current!.finish(false);
  await Promise.resolve();

  pendingTest.resolve(
    json({
      server_id: testedServer.id,
      revision_id: testedServer.revision_id,
      revision: testedServer.revision,
      tool_name: 'ping',
      mode: 'validate',
      valid: true,
      validation_errors: [],
      executed: false,
      status: 'valid',
      latency_ms: 0,
      is_error: false,
      content: []
    })
  );
  await eventually(() => expect(target.textContent).toContain('Arguments valid'));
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
    const { target, client } = mountWithState(MCPServerDetailPage, { serverId: server.id });
    const button = (name: string) => findButton(target, name);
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

it('populates Approved executable and Executable SHA256 from installed executables with manual fallback', async () => {
  const digest = '0123456789abcdef'.repeat(4);
  serve(
    routes({
      'GET /api/v1/mcp-executables': () => ({
        enabled: true,
        items: [{ name: 'support-mcp', digest, size_bytes: 2048 }]
      })
    }),
    ['read', 'configure', 'manage_plugins']
  );
  const { target } = mountEditor(null, { projects: [{ id: 'project', name: 'Project' }], attach: true });
  setFieldValue(findControl(target, 'Transport', HTMLSelectElement), 'stdio');

  const selector = await eventually(() => findControl(target, 'Installed executable', HTMLSelectElement));
  setFieldValue(selector, 'support-mcp');

  expect(findControl(target, 'Approved executable').value).toBe('support-mcp');
  expect(findControl(target, 'Executable SHA256').value).toBe(digest);

  // Manual override remains available
  setFieldValue(findControl(target, 'Approved executable'), 'custom-mcp');
  expect(findControl(target, 'Approved executable').value).toBe('custom-mcp');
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

it('offers projects that loaded before the new server form opened without stacking tool tester or catalog review', async () => {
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
  expect(target.textContent).not.toContain('Certified tools');
  expect(target.textContent).not.toContain('Live catalog review');
});

it('shows loading and retryable error states on the server detail page when detail fails', async () => {
  const firstLoad = Promise.withResolvers<Response>();
  let attempts = 0;
  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/mcp-servers/server': () => {
        attempts += 1;
        return attempts === 1 ? firstLoad.promise : json(server);
      }
    }),
    ['read', 'configure']
  );
  const { target } = mountWithState(MCPServerDetailPage, { serverId: server.id }, { attach: true });

  expect(target.textContent).toContain('Loading server…');

  firstLoad.resolve(problem(503, 'Server detail unavailable'));
  await eventually(() =>
    expect(target.querySelector('[role="alert"]')?.textContent).toContain('Server detail unavailable')
  );

  const retry = findButton(target, 'Retry');
  expect(retry).toBeDefined();
  retry?.click();
  flushSync();

  await eventually(() => expect(findControl(target, 'Name').value).toBe('Original'));
  expect(target.querySelector('[role="alert"]')).toBeNull();
});

it('blocks Close and Escape on the New server side drawer while MCPServerEditor save is in flight', async () => {
  const pendingSave = Promise.withResolvers<Response>();
  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/mcp-servers': () => ({ items: [] }),
      'POST /api/v1/mcp-servers': () => pendingSave.promise
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(MCPServersPage, {}, { attach: true });
  await eventually(() => expect(findButton(target, 'New server')?.disabled).toBe(false));
  findButton(target, 'New server')!.click();
  flushSync();

  setFieldValue(findControl(target, 'Name'), 'Created server');
  setFieldValue(findControl(target, 'Project', HTMLSelectElement), 'project');
  setFieldValue(findControl(target, 'Endpoint'), 'https://tools.example.test/mcp');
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
  pendingSave.resolve(json({ ...server, name: 'Created server', etag: 'after' }));
  await eventually(() => expect(target.querySelector('dialog')).toBeNull());
});

it('browses certified tools, validates arguments dry-run, and confirms live execution without raw isError badges', async () => {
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
  currentUrl.href = `${baseUrl}?tab=tools`;
  serve(
    routes({
      ...managerMembership,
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

  const { target } = mountWithState(MCPServerDetailPage, { serverId: testedServer.id }, { attach: true });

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

  // Live test requires explicit confirmation and renders structured output with plain-language badges
  setFieldValue(argsEditor, '{"query": "oauth"}');
  findButton(target, 'Run live test')!.click();
  flushSync();
  expect(calls).toHaveBeenCalledTimes(1);
  await eventually(() => expect(findButton(target, 'Confirm live test')).toBeDefined());
  findButton(target, 'Confirm live test')!.click();
  flushSync();

  await eventually(() => expect(target.textContent).toContain('Found 3 matching docs'));
  expect(target.textContent).toContain('Succeeded');
  expect(target.textContent).toContain('Live call');
  expect(target.textContent).toContain('84 ms');
  expect(target.textContent).not.toContain('isError: false');
  expect(target.textContent).not.toContain('isError: true');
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
  currentUrl.href = `${baseUrl}?tab=tools`;
  serve(
    routes({
      ...managerMembership,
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

  const { target } = mountWithState(MCPServerDetailPage, { serverId: testedServer.id }, { attach: true });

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
  expect(target.textContent).toContain('Tool returned error');
  expect(target.textContent).not.toContain('isError: true');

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
  currentUrl.href = `${baseUrl}?tab=tools`;
  serve(routes({ ...managerMembership, 'GET /api/v1/mcp-servers/server': () => catalogServer }), ['read']);

  const { target } = mountWithState(MCPServerDetailPage, { serverId: catalogServer.id }, { attach: true });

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
  currentUrl.href = `${baseUrl}?tab=tools`;
  serve(routes({ ...managerMembership, 'GET /api/v1/mcp-servers/server': () => oauthServer }), ['read', 'configure']);

  const { target } = mountWithState(MCPServerDetailPage, { serverId: oauthServer.id }, { attach: true });

  await eventually(() => expect(target.textContent).toContain('calendar_list'));
  findButton(target, 'Inspect calendar_list')!.click();
  flushSync();

  expect(target.textContent).toContain('Personal user grant required');
  expect(target.textContent).toContain('Manage personal grants');
  expect(findButton(target, 'Validate arguments')).toBeDefined();
  expect(findButton(target, 'Run live test')).toBeUndefined();
});

it('requires confirmation before revoking a permitted native MCP executable', async () => {
  const digest = 'fedcba9876543210'.repeat(4);
  const revocations = vi.fn();
  let permitted = true;
  serve(
    routes({
      'GET /api/v1/mcp-executables': () => ({
        enabled: true,
        items: [{ name: 'fixture-mcp', digest, size_bytes: 1024 }]
      }),
      'POST /api/v1/mcp-executables/fixture-mcp/review': () => ({
        name: 'fixture-mcp',
        digest,
        size_bytes: 1024,
        permitted
      }),
      [`DELETE /api/v1/mcp-executables/fixture-mcp/permissions/${digest}`]: () => {
        revocations();
        permitted = false;
        return new Response(null, { status: 204 });
      }
    }),
    ['read', 'configure', 'manage_plugins']
  );

  const { target } = mountWithState(MCPExecutables, {}, { attach: true });
  await eventually(() => expect(findButton(target, 'Review MCP executable fixture-mcp')).toBeDefined());
  findButton(target, 'Review MCP executable fixture-mcp')!.click();
  flushSync();

  await eventually(() => expect(findButton(target, 'Revoke MCP permission')).toBeDefined());
  findButton(target, 'Revoke MCP permission')!.click();
  flushSync();

  // Confirmation dialog opens without calling revoke yet
  expect(revocations).not.toHaveBeenCalled();
  await eventually(() => expect(findButton(target, 'Confirm revoke mcp permission')).toBeDefined());

  // Confirming triggers the DELETE request and refreshes state
  findButton(target, 'Confirm revoke mcp permission')!.click();
  flushSync();
  await eventually(() => expect(revocations).toHaveBeenCalledOnce());
  await eventually(() => expect(findButton(target, 'Permit MCP executable')).toBeDefined());
});

it('announces catalog preview and restores focus after approval finishes', async () => {
  const page = renderCatalogApproval(() => json(reviewedServer));
  await page.click('Preview live catalog');
  await eventually(() =>
    expect(page.target.querySelector('.inline-status[role=status]')?.textContent).toContain('Certified revision')
  );
  findButton(page.target, 'Approve and certify')!.focus();
  await page.click('Approve and certify');
  await eventually(() => expect(document.activeElement).toBe(findButton(page.target, 'Preview live catalog')));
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

it('protects a pending OpenAPI preview and changed selection in the configuration tab', async () => {
  const pending = Promise.withResolvers<Response>();
  const operation = { tool_name: 'lookup', method: 'GET' as const, path: '/lookup', input_schema: { type: 'object' } };
  const api = mcpServer({
    transport: 'openapi',
    endpoint: 'https://api.example.test',
    openapi: {
      spec_url: 'https://api.example.test/spec.json',
      base_url: 'https://api.example.test',
      operations: [operation]
    }
  });
  const seen: Request[] = [];
  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/mcp-servers/server': () => api,
      'POST /api/v1/mcp-servers/openapi-preview': (req: Request) => {
        seen.push(req);
        return pending.promise;
      }
    }),
    ['read', 'configure']
  );
  const { target } = mountWithState(MCPServerDetailPage, { serverId: api.id }, { attach: true });
  await eventually(() => expect(findButton(target, 'Retire server')?.disabled).toBe(false));
  findButton(target, 'Fetch spec')!.click();
  await eventually(() => expect(seen).toHaveLength(1));
  expect(findButton(target, 'Retire server')?.disabled).toBe(true);
  expect(findButton(target, 'Save and certify')?.disabled).toBe(true);
  expect(navigateTo(`${baseUrl}?tab=tools`)).toBe(true);
  unsavedChangesPrompt.current!.finish(false);
  pending.resolve(json({ base_url: api.endpoint, operations: [operation] }));
  await eventually(() => expect(findButton(target, 'Retire server')?.disabled).toBe(false));
  setChecked(findControl(target, 'GET /lookup → lookup'), false);
  expect(findButton(target, 'Retire server')?.disabled).toBe(true);
  expect(navigateTo(`${baseUrl}?tab=catalog`)).toBe(true);
  unsavedChangesPrompt.current!.finish(false);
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

it('renders a Connect tab on MCPServerDetailPage with matching published toolsets and federated /mcp fallback', async () => {
  currentUrl.href = `${baseUrl}?tab=connect`;
  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/mcp-servers/server': reviewedServer,
      'GET /api/v1/toolsets': {
        items: [
          {
            id: 'ts-match',
            project_id: reviewedServer.project_id,
            kind: 'toolset',
            name: 'engineering-tools',
            etag: 'etag-1',
            revision_id: 'rev-1',
            retired: false
          },
          {
            id: 'ts-other',
            project_id: reviewedServer.project_id,
            kind: 'toolset',
            name: 'unrelated-tools',
            etag: 'etag-2',
            revision_id: 'rev-2',
            retired: false
          }
        ]
      },
      'GET /api/v1/toolsets/ts-match/revisions/rev-1': {
        id: 'rev-1',
        publication_id: 'ts-match',
        project_id: reviewedServer.project_id,
        kind: 'toolset',
        digest: 'a'.repeat(64),
        current: true,
        labels: [],
        definition: {
          project_id: reviewedServer.project_id,
          name: 'engineering-tools',
          toolset: {
            tools: [
              {
                server_id: reviewedServer.id,
                revision_id: 'revision-1',
                catalog_digest: 'a'.repeat(64),
                name: 'search',
                alias: 't_1'
              }
            ]
          }
        }
      },
      'GET /api/v1/toolsets/ts-other/revisions/rev-2': {
        id: 'rev-2',
        publication_id: 'ts-other',
        project_id: reviewedServer.project_id,
        kind: 'toolset',
        digest: 'b'.repeat(64),
        current: true,
        labels: [],
        definition: {
          project_id: reviewedServer.project_id,
          name: 'unrelated-tools',
          toolset: {
            tools: [
              {
                server_id: 'other-server',
                revision_id: 'revision-9',
                catalog_digest: 'b'.repeat(64),
                name: 'ping',
                alias: 't_2'
              }
            ]
          }
        }
      }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(MCPServerDetailPage, { serverId: reviewedServer.id }, { attach: true });

  await eventually(() => {
    expect(target.textContent).toContain('Connect MCP clients');
    const select = findControl(target, 'Endpoint scope', HTMLSelectElement);
    expect(select.value).toBe('ts-match');
  });

  const select = findControl(target, 'Endpoint scope', HTMLSelectElement);
  expect([...select.options].map((option) => option.value)).toEqual(['ts-match', '']);
  expect(target.querySelector('.gateway-url-row code')?.textContent).toContain('/mcp?toolset_id=ts-match');

  setFieldValue(select, '');
  expect(target.querySelector('.gateway-url-row code')?.textContent).toMatch(/\/mcp$/);
});

const sampleCatalog = {
  version: '1',
  items: [
    {
      slug: 'github',
      display_name: 'GitHub',
      description: 'Repositories, pull requests, issues, and code search.',
      category: 'Developer tools',
      transport: 'streamable_http',
      endpoint: 'https://api.githubcopilot.com/mcp/',
      auth_mode: 'oauth',
      oauth: {
        authorization_endpoint: 'https://github.com/login/oauth/authorize',
        token_endpoint: 'https://github.com/login/oauth/access_token',
        device_authorization_endpoint: 'https://github.com/login/device/code',
        audience: 'https://api.githubcopilot.com/mcp/',
        default_scopes: ['repo', 'read:user']
      },
      documentation_url: 'https://github.com/github/github-mcp-server'
    },
    {
      slug: 'stripe',
      display_name: 'Stripe',
      description: 'Payments, subscriptions, invoices, and customer records.',
      category: 'Payments',
      transport: 'streamable_http',
      endpoint: 'https://mcp.stripe.com',
      auth_mode: 'bearer',
      documentation_url: 'https://docs.stripe.com/mcp'
    }
  ]
};

it('browses the embedded catalog, filters by category and search, and pre-fills MCPServerEditor with dirty tracking', async () => {
  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/mcp-servers': () => ({ items: [] }),
      'GET /api/v1/mcp-servers/catalog': () => sampleCatalog
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(MCPServersPage, {}, { attach: true });
  await eventually(() => expect(findButton(target, 'Browse catalog')?.disabled).toBe(false));
  expect(findButton(target, 'Import mcp.json')?.disabled).toBe(false);

  findButton(target, 'Browse catalog')!.click();
  flushSync();

  await eventually(() => expect(target.textContent).toContain('GitHub'));
  expect(target.textContent).toContain('Stripe');

  // Filter by category
  findButton(target, 'Payments')!.click();
  flushSync();
  expect(target.textContent).toContain('Stripe');
  expect(target.textContent).not.toContain('Repositories, pull requests');

  // Reset category and search
  findButton(target, 'All')!.click();
  flushSync();
  setFieldValue(findControl(target, 'Search servers by name or category'), 'git');
  expect(target.textContent).toContain('GitHub');
  expect(target.textContent).not.toContain('Payments, subscriptions');

  // Select GitHub template -> opens MCPServerEditor pre-filled with OAuth metadata
  findButton(target, 'Use template GitHub')!.click();
  flushSync();

  await eventually(() => expect(findControl(target, 'Name').value).toBe('GitHub'));
  expect(findControl(target, 'Transport', HTMLSelectElement).value).toBe('streamable_http');
  expect(findControl(target, 'Endpoint').value).toBe('https://api.githubcopilot.com/mcp/');
  expect(findControl(target, 'Require individual grants').checked).toBe(true);
  expect(findControl(target, 'Authorization endpoint').value).toBe('https://github.com/login/oauth/authorize');
  expect(findControl(target, 'Token endpoint').value).toBe('https://github.com/login/oauth/access_token');
  expect(findControl(target, 'Scopes separated by spaces').value).toBe('repo read:user');

  // Closing the pre-filled editor prompts to discard unsaved changes (isDirty() === true)
  const closeButton = target.querySelector<HTMLButtonElement>('dialog button[aria-label="Close"]')!;
  closeButton.click();
  flushSync();
  expect(target.textContent).toContain('Discard unsaved changes?');
});

it('imports remote mcp.json entries, flags stdio servers, reports partial failures, and refreshes server list', async () => {
  let listCalls = 0;
  const createdPayloads: Record<string, unknown>[] = [];
  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/mcp-servers': () => {
        listCalls += 1;
        return { items: [] };
      },
      'POST /api/v1/mcp-servers': async (request) => {
        const body = (await request.json()) as Record<string, unknown>;
        createdPayloads.push(body);
        if (body.name === 'broken-remote') {
          return problem(409, 'A server with that name already exists.');
        }
        return mcpServer({ id: `srv-${createdPayloads.length}`, name: String(body.name) });
      }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(MCPServersPage, {}, { attach: true });
  await eventually(() => expect(findButton(target, 'Import mcp.json')?.disabled).toBe(false));
  const initialListCalls = listCalls;

  findButton(target, 'Import mcp.json')!.click();
  flushSync();

  setFieldValue(findControl(target, 'Project', HTMLSelectElement), 'project');
  setFieldValue(
    findControl(target, 'mcp.json contents', HTMLTextAreaElement),
    JSON.stringify({
      mcpServers: {
        'github-remote': {
          url: 'https://api.githubcopilot.com/mcp/',
          headers: { Authorization: 'Bearer super-secret-token' }
        },
        'broken-remote': { url: 'https://broken.example.test/mcp' },
        'local-db': { command: 'npx', args: ['-y', '@modelcontextprotocol/server-postgres'] }
      }
    })
  );

  await eventually(() => expect(target.textContent).toContain('Remote HTTP servers (2)'));
  expect(target.textContent).toContain('Local stdio servers skipped (1)');
  expect(target.textContent).toContain('SHA256');
  expect(target.textContent).toContain('Authorization header token was stripped for security');
  expect(target.textContent).not.toContain('super-secret-token');
  expect(findControl(target, 'mcp.json contents', HTMLTextAreaElement).value).toBe('');

  findButton(target, 'Import 2 servers')!.click();
  flushSync();

  await eventually(() => expect(target.textContent).toContain('Partial import completed'));
  expect(target.textContent).toContain('A server with that name already exists.');
  expect(createdPayloads).toHaveLength(2);
  expect(createdPayloads[0]).toMatchObject({
    name: 'github-remote',
    project_id: 'project',
    transport: 'streamable_http',
    endpoint: 'https://api.githubcopilot.com/mcp/'
  });
  expect(createdPayloads[0]).not.toHaveProperty('credential');
  await eventually(() => expect(listCalls).toBeGreaterThan(initialListCalls));
});

it('hides Browse catalog and Import mcp.json actions for read-only roles', async () => {
  serve(routes({ ...managerMembership, 'GET /api/v1/mcp-servers': () => ({ items: [] }) }), ['read']);
  const { target } = mountWithState(MCPServersPage);
  await eventually(() => expect(target.textContent).toContain('No MCP servers yet'));
  expect(findButton(target, 'Browse catalog')).toBeUndefined();
  expect(findButton(target, 'Import mcp.json')).toBeUndefined();
  expect(findButton(target, 'New server')).toBeUndefined();
});
