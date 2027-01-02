import { afterEach, expect, it, vi } from 'vitest';
import type { beforeNavigate } from '$app/navigation';
import { toasts } from '#lib/components/toasts.svelte.js';
import { unsavedChangesPrompt } from '#lib/editing/unsavedChangesPrompt.svelte.js';
import { json, managerMembership, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import type { MCPServer } from '#lib/features/agents/servers/serverApi.js';
import { mcpServer } from '#lib/features/agents/test/fixtures.js';

type BeforeNavigate = Parameters<Parameters<typeof beforeNavigate>[0]>[0];
const navGuards = vi.hoisted(() => [] as ((event: BeforeNavigate) => void)[]);
vi.mock('$app/navigation', () => ({
  beforeNavigate: (guard: (event: BeforeNavigate) => void) => navGuards.push(guard),
  goto: vi.fn(() => Promise.resolve())
}));

const { default: GrantsPage } = await import('./GrantsPage.svelte');

afterEach(() => {
  unsavedChangesPrompt.current?.finish(false);
  navGuards.length = 0;
});

function attemptNavigation(to: string) {
  const cancel = vi.fn();
  const event = {
    type: 'link',
    shallow: false,
    from: { url: new URL('/agents/grants', 'http://console.test') },
    to: { url: new URL(to, 'http://console.test') },
    cancel
  } as unknown as BeforeNavigate;
  navGuards.forEach((guard) => guard(event));
  return cancel;
}

const serverA: MCPServer = mcpServer({
  id: 'server-a',
  name: 'Alpha Server',
  etag: 'etag-a-1',
  oauth: {
    client_id: 'client-a',
    audience: 'audience-a',
    scopes: ['read', 'write'],
    authorization_endpoint: 'https://auth.example.test/authorize',
    token_endpoint: 'https://auth.example.test/token'
  }
});

const serverB: MCPServer = mcpServer({
  id: 'server-b',
  name: 'Beta Server',
  etag: 'etag-b-1',
  oauth: {
    client_id: 'client-b',
    audience: 'audience-b',
    scopes: ['admin'],
    authorization_endpoint: 'https://beta.example.test/authorize',
    token_endpoint: 'https://beta.example.test/token'
  }
});

const fullScopes = ['read', 'configure', 'keys', 'self'] as const;

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function serverAuthSection(target: HTMLElement): HTMLElement {
  const heading = [...target.querySelectorAll('h2')].find((el) => el.textContent?.trim() === 'Server authorization');
  const section = heading?.closest('section');
  if (!section) throw new Error('Missing Server authorization section');
  return section;
}

it('shows loading skeleton and retryable error state when the server list is pending or fails', async () => {
  const pendingList = deferred<Response>();
  let listCalls = 0;
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/mcp-servers') {
        listCalls += 1;
        if (listCalls === 1) return pendingList.promise;
        return json({ items: [serverA, serverB] });
      }
      if (path === '/api/v1/project-memberships') return json(managerMembership['GET /api/v1/project-memberships']);
      if (path === '/api/v1/mcp-grants') return json({ items: [] });
      if (path === '/api/v1/agents') return json({ items: [] });
      return json({ items: [] });
    },
    [...fullScopes]
  );

  const { target } = mountWithState(GrantsPage, undefined, { attach: true });
  const section = serverAuthSection(target);

  // Pending state shows skeleton and no empty Registered server select
  await eventually(() => expect(section.querySelector('[role="status"]')?.textContent).toContain('Loading servers…'));
  expect(section.querySelector('select')).toBeNull();

  // Failure state shows retryable QueryError instead of an empty dropdown
  pendingList.resolve(json({ detail: 'Server list unavailable' }, 500));
  await eventually(() => {
    expect(section.textContent).toContain('Servers didn’t load');
    expect(section.textContent).toContain('Server list unavailable');
    expect(findButton(section, 'Retry')).toBeDefined();
  });
  expect(section.querySelector('select')).toBeNull();

  // Retrying loads the server dropdown
  findButton(section, 'Retry')?.click();
  await eventually(() => {
    const select = section.querySelector<HTMLSelectElement>('select');
    expect(select).not.toBeNull();
    expect(select?.querySelector('option[value="server-a"]')?.textContent).toBe('Alpha Server');
    expect(select?.querySelector('option[value="server-b"]')?.textContent).toBe('Beta Server');
  });
});

it('shows loading skeleton, retryable error state, and aborts stale requests for server detail', async () => {
  const pendingA = deferred<Response>();
  let abortedA = false;
  let serverBAttempts = 0;

  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/mcp-servers') return json({ items: [serverA, serverB] });
      if (path === '/api/v1/mcp-servers/server-a') {
        request.signal.addEventListener('abort', () => {
          abortedA = true;
        });
        return pendingA.promise;
      }
      if (path === '/api/v1/mcp-servers/server-b') {
        serverBAttempts += 1;
        if (serverBAttempts === 1) return json({ detail: 'Detail fetch failed' }, 500);
        return json(serverB);
      }
      if (path === '/api/v1/project-memberships') return json(managerMembership['GET /api/v1/project-memberships']);
      if (path === '/api/v1/mcp-grants') return json({ items: [] });
      if (path === '/api/v1/agents') return json({ items: [] });
      return json({ items: [] });
    },
    [...fullScopes]
  );

  const { target } = mountWithState(GrantsPage, undefined, { attach: true });
  const section = serverAuthSection(target);
  const select = await eventually(() => findControl(section, 'Registered server', HTMLSelectElement));

  // Selecting server A shows detail loading skeleton
  setFieldValue(select, 'server-a', 'change');
  await eventually(() => expect(section.querySelector('[role="status"]')?.textContent).toContain('Loading server…'));

  // Switching to server B aborts in-flight request for server A and shows error for server B
  setFieldValue(select, 'server-b', 'change');
  await eventually(() => {
    expect(abortedA).toBe(true);
    expect(section.textContent).toContain('Server didn’t load');
    expect(section.textContent).toContain('Detail fetch failed');
    expect(findButton(section, 'Retry')).toBeDefined();
  });

  // Retrying server B loads its authorization form
  findButton(section, 'Retry')?.click();
  await eventually(() => {
    expect(findControl(section, 'Client ID').value).toBe('client-b');
  });
});

it('guards route navigation on dirty authorization edits while ignoring keyID selection', async () => {
  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/mcp-servers': { items: [serverA] },
      'GET /api/v1/mcp-servers/server-a': serverA,
      'GET /api/v1/api-keys': { items: [{ id: 'key-1', name: 'Ops Key', project_id: 'project', scopes: ['chat'] }] }
    }),
    [...fullScopes]
  );

  const { target } = mountWithState(GrantsPage, undefined, { attach: true });
  const section = serverAuthSection(target);
  const select = await eventually(() => findControl(section, 'Registered server', HTMLSelectElement));

  // Clean before selecting any server
  expect(attemptNavigation('/providers')).not.toHaveBeenCalled();

  setFieldValue(select, 'server-a', 'change');
  const clientInput = await eventually(() => findControl(section, 'Client ID'));
  expect(clientInput.value).toBe('client-a');

  // Clean immediately after loading server
  expect(attemptNavigation('/providers')).not.toHaveBeenCalled();

  // Selecting an API key (keyID) for enrollment does NOT mark authorization settings dirty
  const apiKeyInput = await eventually(() => {
    const found = section.querySelector<HTMLInputElement>('input[role="combobox"]');
    expect(found).not.toBeNull();
    expect(found?.getAttribute('aria-busy')).toBeNull();
    return found!;
  });
  setFieldValue(apiKeyInput, 'Ops Key');
  await eventually(() => expect(section.querySelectorAll('[role="option"]')).toHaveLength(1));
  apiKeyInput.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));
  expect(attemptNavigation('/providers')).not.toHaveBeenCalled();

  // Editing an authorization field triggers route navigation guard
  setFieldValue(clientInput, 'client-a-edited');
  const cancel = attemptNavigation('/providers');
  expect(cancel).toHaveBeenCalledOnce();
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');
  unsavedChangesPrompt.current!.finish(false);

  // Reverting the edit clears dirty state
  setFieldValue(clientInput, 'client-a');
  expect(attemptNavigation('/providers')).not.toHaveBeenCalled();

  // Entering a write-only signing key triggers dirty state
  const signingKeyInput = findControl(section, 'PKCS8 Ed25519 signing key', HTMLTextAreaElement);
  setFieldValue(signingKeyInput, '-----BEGIN PRIVATE KEY-----');
  expect(attemptNavigation('/providers')).toHaveBeenCalledOnce();
  unsavedChangesPrompt.current!.finish(false);

  // Clearing signing key clears dirty state
  setFieldValue(signingKeyInput, '');
  expect(attemptNavigation('/providers')).not.toHaveBeenCalled();
});

it('prompts before switching or clearing servers when dirty and restores dropdown on cancel', async () => {
  const detailRequests: string[] = [];
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/mcp-servers') return json({ items: [serverA, serverB] });
      if (path === '/api/v1/mcp-servers/server-a') {
        detailRequests.push('server-a');
        return json(serverA);
      }
      if (path === '/api/v1/mcp-servers/server-b') {
        detailRequests.push('server-b');
        return json(serverB);
      }
      if (path === '/api/v1/project-memberships') return json(managerMembership['GET /api/v1/project-memberships']);
      if (path === '/api/v1/mcp-grants') return json({ items: [] });
      if (path === '/api/v1/agents') return json({ items: [] });
      return json({ items: [] });
    },
    [...fullScopes]
  );

  const { target } = mountWithState(GrantsPage, undefined, { attach: true });
  const section = serverAuthSection(target);
  const select = await eventually(() => findControl(section, 'Registered server', HTMLSelectElement));

  setFieldValue(select, 'server-a', 'change');
  const clientInput = await eventually(() => findControl(section, 'Client ID'));
  const secretInput = findControl(section, 'Middle-tier client secret');
  setFieldValue(clientInput, 'edited-client');
  setFieldValue(secretInput, 'top-secret-value');

  // Switching to server B prompts; canceling restores selection and preserves edits
  setFieldValue(select, 'server-b', 'change');
  await eventually(() => expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?'));
  unsavedChangesPrompt.current!.finish(false);
  await eventually(() => expect(select.value).toBe('server-a'));
  expect(findControl(section, 'Client ID').value).toBe('edited-client');
  expect(findControl(section, 'Middle-tier client secret').value).toBe('top-secret-value');
  expect(detailRequests).not.toContain('server-b');

  // Clearing selection to empty placeholder also prompts and restores on cancel
  setFieldValue(select, '', 'change');
  await eventually(() => expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?'));
  unsavedChangesPrompt.current!.finish(false);
  await eventually(() => expect(select.value).toBe('server-a'));
  expect(findControl(section, 'Client ID').value).toBe('edited-client');

  // Confirming switch to server B loads server B
  setFieldValue(select, 'server-b', 'change');
  await eventually(() => expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?'));
  unsavedChangesPrompt.current!.finish(true);
  await eventually(() => {
    expect(select.value).toBe('server-b');
    expect(findControl(section, 'Client ID').value).toBe('client-b');
    expect(findControl(section, 'Middle-tier client secret').value).toBe('');
  });
});

it('updates baseline on save, clears unchanged write-only secrets, and preserves all in-flight edits', async () => {
  const savedServerA: MCPServer = {
    ...serverA,
    etag: 'etag-a-2',
    oauth: { ...serverA.oauth!, client_id: 'client-a-saved' }
  };
  let currentServerA = serverA;
  let pendingSave: ReturnType<typeof deferred<Response>> | null = null;

  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/mcp-servers') return json({ items: [currentServerA] });
      if (path === '/api/v1/mcp-servers/server-a' && request.method === 'GET') return json(currentServerA);
      if (path === '/api/v1/mcp-servers/server-a' && request.method === 'PUT') {
        if (pendingSave) return pendingSave.promise;
        currentServerA = savedServerA;
        return json(savedServerA);
      }
      if (path === '/api/v1/project-memberships') return json(managerMembership['GET /api/v1/project-memberships']);
      if (path === '/api/v1/mcp-grants') return json({ items: [] });
      if (path === '/api/v1/agents') return json({ items: [] });
      return json({ items: [] });
    },
    [...fullScopes]
  );

  const { target } = mountWithState(GrantsPage, undefined, { attach: true });
  const section = serverAuthSection(target);
  const select = await eventually(() => findControl(section, 'Registered server', HTMLSelectElement));

  setFieldValue(select, 'server-a', 'change');
  const clientInput = await eventually(() => findControl(section, 'Client ID'));
  const secretInput = findControl(section, 'Middle-tier client secret');
  const signingKeyInput = findControl(section, 'PKCS8 Ed25519 signing key', HTMLTextAreaElement);

  // Edit fields with surrounding whitespace + write-only secrets, then save
  setFieldValue(clientInput, '  client-a-saved  ');
  setFieldValue(secretInput, 'initial-secret');
  setFieldValue(signingKeyInput, 'initial-signing-key');
  expect(attemptNavigation('/providers')).toHaveBeenCalledOnce();
  unsavedChangesPrompt.current!.finish(false);

  const form = findButton(section, 'Save authorization settings')?.closest('form');
  if (!form) throw new Error('Missing authorization form');
  form.requestSubmit();

  await eventually(() =>
    expect(toasts.items.map((toast) => toast.message)).toContain('Personal authorization configuration saved')
  );
  await eventually(() => {
    expect(findControl(section, 'Client ID').value).toBe('client-a-saved');
    expect(findControl(section, 'Middle-tier client secret').value).toBe('');
    expect(findControl(section, 'PKCS8 Ed25519 signing key', HTMLTextAreaElement).value).toBe('');
  });
  // Baseline updated cleanly: no false dirty prompt after save
  expect(attemptNavigation('/providers')).not.toHaveBeenCalled();

  // Now test editing a write-only secret while save is in flight
  pendingSave = deferred<Response>();
  setFieldValue(findControl(section, 'Middle-tier client secret'), 'submitted-secret');
  form.requestSubmit();

  // Operator types a newer secret while save is still in flight
  setFieldValue(findControl(section, 'Middle-tier client secret'), 'newer-in-flight-secret');
  setFieldValue(findControl(section, 'Client ID'), 'edited-during-save');
  setFieldValue(findControl(section, 'Audience'), 'new-audience');
  const thirdRevision: MCPServer = { ...savedServerA, etag: 'etag-a-3' };
  currentServerA = thirdRevision;
  pendingSave.resolve(json(thirdRevision));

  await eventually(() => {
    expect(toasts.items.filter((item) => item.message === 'Personal authorization configuration saved')).toHaveLength(
      2
    );
    expect(findControl(section, 'Middle-tier client secret').value).toBe('newer-in-flight-secret');
    expect(findControl(section, 'Client ID').value).toBe('edited-during-save');
    expect(findControl(section, 'Audience').value).toBe('new-audience');
  });
  // Even after clearing the secret, the new ordinary fields are unsaved.
  setFieldValue(findControl(section, 'Middle-tier client secret'), '');
  expect(attemptNavigation('/providers')).toHaveBeenCalledOnce();
  unsavedChangesPrompt.current!.finish(false);
});

it('keeps both enrollment actions unavailable until an API key is chosen', async () => {
  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/mcp-servers': { items: [serverA] },
      'GET /api/v1/mcp-servers/server-a': serverA,
      'GET /api/v1/agents': { items: [{ id: 'agent-a', name: 'Helper', revision_id: 'rev-a', retired: false }] },
      'GET /api/v1/api-keys': { items: [{ id: 'key-1', name: 'Ops Key', project_id: 'project', scopes: ['chat'] }] }
    }),
    [...fullScopes]
  );

  const { target } = mountWithState(GrantsPage, undefined, { attach: true });
  const section = serverAuthSection(target);
  const server = await eventually(() => findControl(section, 'Registered server', HTMLSelectElement));
  setFieldValue(server, 'server-a', 'change');
  const agent = await eventually(() => {
    const select = findControl(target, 'Published agent', HTMLSelectElement);
    expect(select.querySelector('option[value="agent-a"]')).not.toBeNull();
    return select;
  });
  setFieldValue(agent, 'agent-a', 'change');

  for (const [label, action] of [
    ['API key', 'Start key enrollment'],
    ['Agent API key', 'Start agent key enrollment']
  ]) {
    const picker = await eventually(() => findControl(target, label));
    expect(findButton(target, action)?.disabled).toBe(true);
    picker.focus();
    const option = await eventually(() => {
      const found = picker.closest('.entity-picker')?.querySelector<HTMLElement>('[role="option"]');
      expect(found).toBeTruthy();
      return found!;
    });
    option.click();
    await eventually(() => expect(findButton(target, action)?.disabled).toBe(false));
  }
});
