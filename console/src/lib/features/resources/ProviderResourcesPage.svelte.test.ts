import { webcrypto } from 'node:crypto';
import { flushSync } from 'svelte';
import { beforeEach, expect, it, onTestFinished, vi } from 'vitest';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue, submitForm } from '#test/mount.js';
import ProviderResourcesPage from './ProviderResourcesPage.svelte';
import { resourceSessionKey } from './sessionKey.svelte.js';
import { nativeEndpoint, providerResource } from './test/fixtures';

const retained = providerResource({ created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z' });
const agentRow = providerResource({
  id: 'agent_resource_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',
  kind: 'agent_resource',
  provider_name: 'Google Gemini',
  route: 'prod-gemini-agents',
  upstream_model: 'gemini-2.5-pro',
  retained_settlement: undefined
});

beforeEach(() => {
  resourceSessionKey.clear();
});

it('blocks settlement writes on resources from the previous filters', async () => {
  Object.defineProperty(Element.prototype, 'scrollIntoView', { configurable: true, value: () => {} });
  onTestFinished(() => {
    Reflect.deleteProperty(Element.prototype, 'scrollIntoView');
  });
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname !== '/api/v1/provider-resources') return json({ items: [] });
      return url.searchParams.has('route') ? new Promise<Response>(() => {}) : json({ items: [retained] });
    },
    ['read', 'configure', 'settings']
  );
  const { target } = mountWithState(ProviderResourcesPage, undefined, { attach: true });
  await eventually(() => expect(findButton(target, 'Settlement controls')?.disabled).toBe(false));
  clickButton(target, 'Settlement controls');
  await eventually(() => expect(findButton(target, 'Reconcile')?.disabled).toBe(false));

  const filters = target.querySelector<HTMLFormElement>('form[aria-label="Provider resource filters"]')!;
  setFieldValue(findControl(filters, 'Route'), 'other');
  filters.requestSubmit();

  await eventually(() => {
    expect(findButton(target, 'Settlement controls')?.disabled).toBe(true);
    expect(findButton(target, 'Reconcile')?.disabled).toBe(true);
  });
});

it('suggests lifecycle states and accepts provider-specific resource filters', async () => {
  const seenUrls: URL[] = [];
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/provider-resources') {
        seenUrls.push(url);
        return json({ items: [agentRow] });
      }
      return json({ items: [] });
    },
    ['read']
  );

  const { target } = mountWithState(ProviderResourcesPage, undefined, { attach: true });
  await eventually(() => expect(target.textContent).toContain(agentRow.id));

  // No stacked consoles or raw JSON textareas on initial inventory load
  expect(target.querySelector('textarea')).toBeNull();
  expect(target.textContent).not.toContain('Cloud retrieval bindings');
  expect(target.textContent).not.toContain('Native resources');

  const filters = target.querySelector<HTMLFormElement>('form[aria-label="Provider resource filters"]')!;
  const stateInput = findControl(filters, 'State', HTMLInputElement);
  const states = [...filters.querySelectorAll<HTMLOptionElement>('datalist#resource-states option')].map(
    (opt) => opt.value
  );
  expect(states).toEqual(expect.arrayContaining(['active', 'uncertain', 'conflict']));
  expect(stateInput.getAttribute('list')).toBe('resource-states');
  setFieldValue(stateInput, ' upstream_pending ');
  filters.requestSubmit();

  await eventually(() =>
    expect(seenUrls.some((url) => url.searchParams.get('state') === 'upstream_pending')).toBe(true)
  );
});

it('opens row drawer pre-filled, persists session key across agent and native rows, and clears on principal change', async () => {
  const authHeadersByPath = new Map<string, string>();

  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/provider-resources') {
        return json({ items: [agentRow, retained] });
      }
      if (url.pathname === '/api/v1/provider-resource-contracts') {
        return json({
          endpoints: [
            nativeEndpoint({
              operation: 'context_cache',
              surface: 'gemini',
              kind: 'context_cache',
              action: 'get',
              method: 'GET',
              pattern: '/gemini/v1beta/cachedContents/{id}',
              metered: false
            })
          ]
        });
      }
      if (url.pathname === '/api/v1/routes') {
        return json({ items: [] });
      }
      authHeadersByPath.set(url.pathname, request.headers.get('Authorization') ?? '');
      return json({ id: url.pathname.split('/').pop(), state: 'active', model: 'gemini-2.5-pro' });
    },
    ['read']
  );

  const { target } = mountWithState(ProviderResourcesPage, undefined, { attach: true });
  await eventually(() => expect(target.textContent).toContain(agentRow.id));

  const rows = [...target.querySelectorAll('tbody tr')];
  expect(rows).toHaveLength(2);

  // Open Inspect drawer for agent row
  clickButton(rows[0], 'Inspect');
  flushSync();

  const dialog = target.querySelector('dialog')!;
  expect(dialog).not.toBeNull();
  expect(dialog.textContent).toContain(agentRow.id);
  expect(dialog.textContent).toContain('prod-gemini-agents');
  // Never asks the operator to type the resource ID
  expect([...dialog.querySelectorAll('label')].some((label) => label.textContent?.includes('Agent resource ID'))).toBe(
    false
  );

  const keyInput = findControl(dialog, 'Inference API key');
  setFieldValue(keyInput, 'olp_session_secret');
  clickButton(dialog, 'Inspect resource');

  const agentPath = `/gemini/v1beta/agents/${agentRow.id}`;
  await eventually(() => expect(authHeadersByPath.has(agentPath)).toBe(true));
  expect(authHeadersByPath.get(agentPath)).toBe('Bearer olp_session_secret');
  // Structured summary visible; Raw JSON response collapsed by default
  let rawDisclosure: HTMLDetailsElement | undefined;
  await eventually(() => {
    rawDisclosure = [...dialog.querySelectorAll('details')].find((el) =>
      el.querySelector('summary')?.textContent?.includes('Raw JSON response')
    );
    expect(rawDisclosure).toBeDefined();
  });
  expect(rawDisclosure?.open).toBe(false);
  expect(dialog.textContent).toContain('gemini-2.5-pro');

  // Switch to native row; session key is preserved without re-entering
  clickButton(rows[1], 'Inspect');
  flushSync();

  const nativeDialog = target.querySelector('dialog')!;
  expect(findControl(nativeDialog, 'Inference API key').value).toBe('olp_session_secret');
  clickButton(nativeDialog, 'Inspect resource');
  const nativePath = `/gemini/v1beta/cachedContents/${retained.id}`;
  await eventually(() => expect(authHeadersByPath.has(nativePath)).toBe(true));
  expect(authHeadersByPath.get(nativePath)).toBe('Bearer olp_session_secret');

  // Principal change clears the session key automatically
  authLifecycle.markProtectedBoundaryChecking();
  flushSync();
  expect(findControl(nativeDialog, 'Inference API key').value).toBe('');
});

it('opens Create resource drawer with structured managed-agent fields and collapsed Edit as JSON', async () => {
  let createdBody: Record<string, unknown> | undefined;
  serve(
    async (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/provider-resources') return json({ items: [] });
      if (url.pathname === '/api/v1/provider-resource-contracts') return json({ endpoints: [] });
      if (url.pathname === '/api/v1/routes') {
        return json({
          items: [
            {
              id: 'route-1',
              slug: 'prod-gemini-agents',
              state: 'active',
              latest_revision: { operations: ['agent_resource'] }
            }
          ]
        });
      }
      if (url.pathname === '/gemini/v1beta/agents' && request.method === 'POST') {
        createdBody = (await request.json()) as Record<string, unknown>;
        return json({
          id: 'agent_resource_cccccccccccccccccccccccccccccccc',
          state: 'active',
          description: createdBody.description
        });
      }
      return json({});
    },
    ['read']
  );

  const { target } = mountWithState(ProviderResourcesPage, undefined, { attach: true });
  await eventually(() => expect(findButton(target, 'Create resource')).toBeDefined());

  clickButton(target, 'Create resource');
  flushSync();

  const dialog = target.querySelector('dialog')!;
  await eventually(() => expect(dialog.querySelector('option[value="prod-gemini-agents"]')).not.toBeNull());

  const editJsonDisclosure = [...dialog.querySelectorAll('details')].find((el) =>
    el.querySelector('summary')?.textContent?.includes('Edit as JSON')
  );
  expect(editJsonDisclosure?.open).toBe(false);

  setFieldValue(findControl(dialog, 'Inference API key'), 'olp_create_key');
  setFieldValue(findControl(dialog, 'Published route', HTMLSelectElement), 'prod-gemini-agents');
  setFieldValue(findControl(dialog, 'Description'), 'Release triage agent');
  setFieldValue(findControl(dialog, 'System instruction', HTMLTextAreaElement), 'Summarize incidents clearly.');

  clickButton(dialog, 'Create agent');

  await eventually(() => expect(createdBody).toBeDefined());
  expect(createdBody).toEqual({
    description: 'Release triage agent',
    system_instruction: 'Summarize incidents clearly.'
  });
  await eventually(() => expect(dialog.textContent).toContain('agent_resource_cccccccccccccccccccccccccccccccc'));
});

it('forgets the key between sessions even when no drawer is mounted and the user signs back in', () => {
  serve(() => json({ items: [] }), ['read']);
  resourceSessionKey.value = 'olp_temporary_key';
  authLifecycle.markProtectedBoundaryChecking();
  serve(() => json({ items: [] }), ['read']);
  expect(resourceSessionKey.value).toBe('');
});

it('keeps provider listing and managed-agent pagination available from the inventory menu', async () => {
  const pages: string[] = [];
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/provider-resource-contracts')
        return json({
          endpoints: [nativeEndpoint(), nativeEndpoint({ action: 'list', method: 'GET', metered: false })]
        });
      if (url.pathname.startsWith('/api/')) return json({ items: [] });
      expect(request.headers.get('authorization')).toBe('Bearer olp_listing');
      expect(request.method).toBe('GET');
      pages.push(url.pathname + url.search);
      if (url.pathname === '/gemini/v1beta/agents')
        return json({ agents: [], next_page_token: url.search ? '' : 'page+2' });
      return json({ data: [{ id: 'fine_tuning_job_1' }] });
    },
    ['read']
  );
  const { target } = mountWithState(ProviderResourcesPage, undefined, { attach: true });
  clickButton(target, 'List and manage agents');
  const dialog = target.querySelector('dialog')!;
  expect(dialog.querySelectorAll('input[type=password]')).toHaveLength(1);
  setFieldValue(findControl(dialog, 'Inference API key'), 'olp_listing');
  clickButton(dialog, 'List my agents');
  await eventually(() => expect(findButton(dialog, 'Next page')).toBeDefined());
  clickButton(dialog, 'Next page');
  await eventually(() => expect(findButton(dialog, 'Next page')).toBeUndefined());
  dialog.querySelector<HTMLButtonElement>('button[aria-label=Close]')!.click();
  await eventually(() => expect(target.querySelector('dialog')).toBeNull());
  clickButton(target, 'List and manage native resources');
  const native = target.querySelector('dialog')!;
  await eventually(() => expect(findButton(native, 'List resource')).toBeDefined());
  expect(findControl(native, 'Inference API key').value).toBe('olp_listing');
  clickButton(native, 'List resource');
  await eventually(() => expect(native.textContent).toContain('fine_tuning_job_1'));
  expect(pages).toEqual(['/gemini/v1beta/agents', '/gemini/v1beta/agents?page_token=page%2B2', '/v1/fine_tuning/jobs']);
  clickButton(native, 'Clear');
  expect(findControl(native, 'Inference API key').value).toBe('');
  expect(native.textContent).not.toContain('fine_tuning_job_1');
});

function stubWebCrypto() {
  vi.stubGlobal('crypto', {
    randomUUID: () => webcrypto.randomUUID(),
    subtle: {
      digest: (algorithm: AlgorithmIdentifier, data: BufferSource) =>
        webcrypto.subtle.digest(
          algorithm,
          ArrayBuffer.isView(data)
            ? new Uint8Array(data.buffer, data.byteOffset, data.byteLength)
            : new Uint8Array(data as ArrayBuffer)
        )
    }
  });
}

it('rotates idempotency keys in ResourceDrawer only after a definitive mutation rejection', async () => {
  stubWebCrypto();
  const submissionKeys: (string | null)[] = [];
  const failures = [
    new Response('Unconfirmed rejection', { status: 400 }),
    new Response('Definitive rejection', { status: 400, headers: { 'X-OLP-Mutation-Status': 'not_accepted' } }),
    new Response('Provider outage', { status: 503 }),
    new Response('Conflict after outage', { status: 409 })
  ];
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/provider-resources') return json({ items: [retained] });
      if (url.pathname === '/api/v1/provider-resource-contracts') {
        return json({
          endpoints: [
            nativeEndpoint({
              operation: 'context_cache',
              surface: 'gemini',
              kind: 'context_cache',
              action: 'patch',
              method: 'PATCH',
              pattern: '/gemini/v1beta/cachedContents/{id}',
              metered: true
            })
          ]
        });
      }
      if (url.pathname === '/api/v1/routes') return json({ items: [] });
      expect(url.pathname).toBe(`/gemini/v1beta/cachedContents/${retained.id}`);
      expect(request.method).toBe('PATCH');
      const response = failures[submissionKeys.length];
      submissionKeys.push(request.headers.get('Idempotency-Key'));
      return response;
    },
    ['read']
  );

  const { target } = mountWithState(ProviderResourcesPage, undefined, { attach: true });
  await eventually(() => expect(target.textContent).toContain(retained.id));

  clickButton(target.querySelector('tbody tr')!, 'Inspect');
  flushSync();

  const dialog = target.querySelector('dialog')!;
  await eventually(() => expect(dialog.querySelector('input[type="radio"][value="action"]')).not.toBeNull());
  const runActionRadio = dialog.querySelector<HTMLInputElement>('input[type="radio"][value="action"]')!;
  runActionRadio.click();
  flushSync();

  await eventually(() => expect(findButton(dialog, 'Patch resource')).toBeDefined());
  setFieldValue(findControl(dialog, 'Inference API key'), 'olp_drawer_key');
  setFieldValue(findControl(dialog, 'Request body (native JSON)', HTMLTextAreaElement), '{"ttl":"3600s"}');

  for (const failure of failures) {
    const text = await failure.clone().text();
    submitForm(dialog);
    await eventually(() => expect(dialog.querySelector('[role="alert"]')?.textContent).toContain(text));
  }

  const [first, refused, retried, repeated] = submissionKeys;
  expect(first).toBeTruthy();
  expect(refused).toBe(first);
  expect(retried).toBeTruthy();
  expect(retried).not.toBe(refused);
  expect(repeated).toBe(retried);
});

it('supports skill and container_file multipart uploads in ResourceDrawer create mode', async () => {
  stubWebCrypto();
  let capturedFormData: FormData | undefined;
  let capturedPath = '';
  const hex32 = (digit: string) => digit.repeat(32);
  const skillEndpoint = nativeEndpoint({
    operation: 'skill',
    surface: 'anthropic',
    kind: 'skill',
    action: 'create',
    method: 'POST',
    pattern: '/anthropic/v1/skills',
    metered: false
  });
  const containerFileEndpoint = nativeEndpoint({
    operation: 'container_file',
    surface: 'openai',
    kind: 'container_file',
    action: 'create',
    method: 'POST',
    pattern: '/v1/containers/{parent0}/files',
    ancestors: ['container'],
    metered: false
  });
  const skillRoute = {
    id: 'route-skill',
    slug: 'skills-route',
    state: 'active',
    latest_revision: { operations: ['skill'] }
  };

  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/provider-resources') return json({ items: [] });
      if (url.pathname === '/api/v1/provider-resource-contracts') {
        return json({ endpoints: [skillEndpoint, containerFileEndpoint] });
      }
      if (url.pathname === '/api/v1/routes') return json({ items: [skillRoute] });
      return json({});
    },
    ['read']
  );

  const baseFetch = globalThis.fetch;
  globalThis.fetch = ((input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.body instanceof FormData) {
      capturedPath = typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url;
      capturedFormData = init.body;
      return Promise.resolve(json({ id: `skill_${hex32('a')}` }));
    }
    return baseFetch(input, init);
  }) as typeof fetch;

  const { target } = mountWithState(ProviderResourcesPage, undefined, { attach: true });
  await eventually(() => expect(findButton(target, 'Create resource')).toBeDefined());

  clickButton(target, 'Create resource');
  flushSync();

  const dialog = target.querySelector('dialog')!;
  await eventually(() => expect(dialog.querySelector('option[value="skill"]')).not.toBeNull());

  // Skill multipart upload
  setFieldValue(findControl(dialog, 'Inference API key'), 'olp_upload_key');
  setFieldValue(findControl(dialog, 'Resource family', HTMLSelectElement), 'skill');
  await eventually(() => {
    expect(dialog.textContent).toContain('Multipart text fields');
    expect(
      findControl(dialog, 'Published route', HTMLSelectElement).querySelector('option[value="skills-route"]')
    ).not.toBeNull();
  });
  setFieldValue(findControl(dialog, 'Published route', HTMLSelectElement), 'skills-route');

  clickButton(dialog, 'Add field');
  const multipartCard = [...dialog.querySelectorAll('fieldset.kv-card')].find((el) =>
    el.querySelector('legend')?.textContent?.includes('Multipart text fields')
  );
  expect(multipartCard).toBeDefined();
  const kvInputs = [...multipartCard!.querySelectorAll<HTMLInputElement>('input')];
  setFieldValue(kvInputs[0], 'display_title');
  setFieldValue(kvInputs[1], 'Drawer skill');

  const skillFileInput = dialog.querySelector<HTMLInputElement>('input[type="file"]')!;
  const skillFile = new File(['export default 1;'], 'skill.js', { type: 'text/javascript' });
  Object.defineProperty(skillFileInput, 'files', { value: [skillFile], configurable: true });
  skillFileInput.dispatchEvent(new Event('change', { bubbles: true }));
  flushSync();

  submitForm(dialog);
  await eventually(() => {
    expect(dialog.querySelector('[role="alert"]')?.textContent).toBeUndefined();
    expect(capturedFormData).toBeDefined();
  });
  expect(capturedPath).toBe('/anthropic/v1/skills');
  expect(capturedFormData?.get('display_title')).toBe('Drawer skill');
  expect(capturedFormData?.getAll('files[]')).toHaveLength(1);

  // Switch to container_file: Parameters shown initially; upload toggle resets stale body and hides Parameters
  capturedFormData = undefined;
  capturedPath = '';
  setFieldValue(findControl(dialog, 'Resource family', HTMLSelectElement), 'container_file');
  await eventually(() => expect(findControl(dialog, 'container parent ID')).toBeDefined());

  setFieldValue(findControl(dialog, 'Request body (native JSON)', HTMLTextAreaElement), '{"file_id":"file_stale"}');
  const uploadCheckbox = findControl(dialog, 'Upload a file instead of referencing an existing file');
  uploadCheckbox.checked = true;
  uploadCheckbox.dispatchEvent(new Event('change', { bubbles: true }));
  flushSync();

  expect(dialog.textContent).not.toContain('Multipart text fields');
  expect(dialog.querySelector('textarea')).toBeNull();

  const parentId = `container_${hex32('2')}`;
  setFieldValue(findControl(dialog, 'container parent ID'), parentId);
  const containerFileInput = dialog.querySelector<HTMLInputElement>('input[type="file"]')!;
  const containerFile = new File(['hello'], 'notes.txt', { type: 'text/plain' });
  Object.defineProperty(containerFileInput, 'files', { value: [containerFile], configurable: true });
  containerFileInput.dispatchEvent(new Event('change', { bubbles: true }));
  flushSync();

  submitForm(dialog);
  await eventually(() => expect(capturedFormData).toBeDefined());
  expect(capturedPath).toBe(`/v1/containers/${parentId}/files`);
  expect((capturedFormData as FormData | undefined)?.getAll('file')).toHaveLength(1);
});
